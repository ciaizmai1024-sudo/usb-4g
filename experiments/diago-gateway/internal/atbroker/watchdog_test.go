//go:build linux

package atbroker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func startWatchdogModem(stream *controllerStream) (context.CancelFunc, <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		active := false
		for {
			select {
			case <-ctx.Done():
				return
			case command := <-stream.writes:
				var response string
				switch strings.TrimSpace(string(command)) {
				case "AT+CLCC":
					if active {
						response = "\r\n+CLCC: 1,0,0,0,0,\"10010\",129\r\nOK\r\n"
					} else {
						response = "\r\nOK\r\n"
					}
				case "ATD10010;":
					active = true
					response = "\r\nCONNECT\r\nOK\r\n"
				case "AT+CHUP":
					active = false
					response = "\r\nOK\r\n"
				default:
					response = "\r\nERROR\r\n"
				}
				stream.inject(response)
			}
		}
	}()
	return cancel, done
}

func watchdogRequest(t *testing.T, controller *Controller, peer PeerIdentity, request Request) json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result, err := controller.Handle(ctx, peer, request)
	if err != nil {
		t.Fatalf("controller %s: %v", request.Method, err)
	}
	return result
}

func decodeWatchdogResult(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestWatchdogCleansLeaseAfterOwnerProcessDisappears(t *testing.T) {
	controller, stream, _ := newTestController(t, DialPolicy{AllowAnyNumber: true})
	defer controller.Close()
	owner := PeerIdentity{PID: 2147483647, UID: 1000, GID: 1000, StartToken: "not-a-live-process"}
	stopModem, modemDone := startWatchdogModem(stream)
	defer func() { stopModem(); <-modemDone }()

	dial := decodeWatchdogResult(t, watchdogRequest(t, controller, owner, Request{ID: json.RawMessage("1"), Method: "call.dial", Number: "10010"}))
	lease, ok := dial["lease"].(string)
	if !ok || lease == "" || dial["final"] != "CONNECT" {
		t.Fatalf("dial result = %#v", dial)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		controller.mu.Lock()
		leasePresent := controller.lease != nil
		failed := controller.failed
		controller.mu.Unlock()
		if !leasePresent {
			if failed {
				t.Fatal("controller failed during confirmed owner-death cleanup")
			}
			_, _, _, broken := controller.book.Snapshot()
			if broken {
				t.Fatal("lease book remained uncertain after cleanup")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("owner-death watchdog did not release the confirmed idle lease")
}

func TestWatchdogDeadlineEndsCallButRetainsLiveOwnerLeaseForAck(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true})
	defer controller.Close()
	stopModem, modemDone := startWatchdogModem(stream)
	defer func() { stopModem(); <-modemDone }()

	dial := decodeWatchdogResult(t, watchdogRequest(t, controller, peer, Request{ID: json.RawMessage("1"), Method: "call.dial", Number: "10010"}))
	lease, ok := dial["lease"].(string)
	if !ok || lease == "" {
		t.Fatalf("dial result = %#v", dial)
	}
	controller.mu.Lock()
	controller.callDeadline = time.Now().Add(-time.Millisecond)
	controller.mu.Unlock()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		controller.mu.Lock()
		cleaned, expired := controller.watchdogCleaned, controller.watchdogExpired
		controller.mu.Unlock()
		if cleaned && expired {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	controller.mu.Lock()
	cleaned, expired, leasePresent := controller.watchdogCleaned, controller.watchdogExpired, controller.lease != nil
	controller.mu.Unlock()
	if !cleaned || !expired || !leasePresent {
		t.Fatal("deadline watchdog did not clean the call while preserving its live owner's lease")
	}

	statusRequest := Request{ID: json.RawMessage("2"), Method: "call.status", Lease: lease}
	status := decodeWatchdogResult(t, watchdogRequest(t, controller, peer, statusRequest))
	if status["call_ended"] != true || status["lease_released"] == true || len(status["calls"].([]any)) != 0 {
		t.Fatalf("deadline status = %#v", status)
	}
	hangup := decodeWatchdogResult(t, watchdogRequest(t, controller, peer, Request{ID: json.RawMessage("3"), Method: "call.hangup", Lease: lease}))
	if hangup["final"] != "OK" || len(hangup["calls"].([]any)) != 0 {
		t.Fatalf("deadline hangup acknowledgement = %#v", hangup)
	}
	idleRequest := Request{ID: json.RawMessage("4"), Method: "call.status", Lease: lease}
	idle := watchdogRequest(t, controller, peer, idleRequest)
	if result := decodeWatchdogResult(t, idle); result["lease_released"] != true {
		t.Fatalf("deadline idle acknowledgement = %#v", result)
	}
	if err := controller.CommitResponse(peer, idleRequest, idle); err != nil {
		t.Fatal(err)
	}
}
