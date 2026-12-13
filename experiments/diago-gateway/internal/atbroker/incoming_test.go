package atbroker

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func waitIncomingEvent(t *testing.T, controller *Controller, want string) string {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		controller.mu.Lock()
		state, eventID := controller.incoming.State, controller.incoming.EventID
		controller.mu.Unlock()
		if state == want && eventID != "" {
			return eventID
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("incoming URC did not produce expected event")
	return ""
}

const incomingRingingCLCC = "\r\n+CLCC: 1,1,4,0,0,\"1234567890\",145\r\nOK\r\n"
const incomingActiveCLCC = "\r\n+CLCC: 1,1,0,0,0,\"1234567890\",145\r\nOK\r\n"

func TestControllerIncomingActionsRequireExplicitOptIn(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true})
	stream.inject("\r\nRING\r\n")
	eventID := waitIncomingEvent(t, controller, "ringing")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, method := range []string{"call.answer", "call.reject"} {
		if _, err := controller.Handle(ctx, peer, Request{ID: json.RawMessage("9"), Method: method, EventID: eventID}); err == nil {
			t.Errorf("%s succeeded without AllowIncomingActions", method)
		}
	}
	select {
	case command := <-stream.writes:
		t.Fatalf("incoming action sent AT command without opt-in: %q", command)
	default:
	}
}

func TestControllerIncomingAnswerIsEventBoundAndLeaseProtected(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true, AllowIncomingActions: true})
	stream.inject("\r\nRING\r\n+CLIP: \"1234567890\",145\r\n")
	eventID := waitIncomingEvent(t, controller, "ringing")

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	_, err := controller.Handle(ctx, peer, Request{ID: json.RawMessage("1"), Method: "call.answer", EventID: "ffffffffffffffffffffffffffffffff"})
	cancel()
	if err == nil {
		t.Fatal("answer for a different incoming event accepted")
	}
	select {
	case command := <-stream.writes:
		t.Fatalf("wrong peer issued AT command %q", command)
	default:
	}

	result := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer,
		Request{ID: json.RawMessage("2"), Method: "call.answer", EventID: eventID}, []struct{ command, response string }{
			{"AT+CLCC\r", incomingRingingCLCC},
			{"AT+ATA\r", "\r\nOK\r\n"},
			{"AT+CLCC\r", incomingActiveCLCC},
		}))
	lease, ok := result["lease"].(string)
	if !ok || lease == "" || result["final"] != "OK" || len(result["calls"].([]any)) != 1 {
		t.Fatalf("incoming answer result = %#v", result)
	}
	controller.mu.Lock()
	if controller.incoming.EventID != eventID || controller.incoming.State != "answered" || controller.leaseEventID != eventID {
		controller.mu.Unlock()
		t.Fatal("answer did not retain the event-bound lease")
	}
	controller.mu.Unlock()

	stream.inject("\r\nNO CARRIER\r\n")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		_, ended, _, _ := controller.book.Snapshot()
		if ended {
			break
		}
		time.Sleep(time.Millisecond)
	}
	statusRaw := runControllerRequest(t, controller, stream, peer,
		Request{ID: json.RawMessage("3"), Method: "call.status", Lease: lease}, []struct{ command, response string }{
			{"AT+CLCC\r", "\r\nOK\r\n"},
		})
	status := decodeControllerResult(t, statusRaw)
	if status["incoming_ended"] != true || len(status["calls"].([]any)) != 0 {
		t.Fatalf("incoming remote-end status = %#v", status)
	}
	hangupRaw := runControllerRequest(t, controller, stream, peer,
		Request{ID: json.RawMessage("4"), Method: "call.hangup", Lease: lease}, []struct{ command, response string }{
			{"AT+CLCC\r", "\r\nOK\r\n"},
		})
	hangup := decodeControllerResult(t, hangupRaw)
	if hangup["final"] != "OK" || len(hangup["calls"].([]any)) != 0 {
		t.Fatalf("incoming cleanup = %#v", hangup)
	}
	idleRequest := Request{ID: json.RawMessage("5"), Method: "call.status", Lease: lease}
	idle := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer, idleRequest,
		[]struct{ command, response string }{{"AT+CLCC\r", "\r\nOK\r\n"}}))
	if idle["lease_released"] != true {
		t.Fatalf("incoming lease release = %#v", idle)
	}
	if err := controller.CommitResponse(peer, idleRequest, json.RawMessage(idleRaw(idle))); err != nil {
		t.Fatal(err)
	}
}

func TestControllerIncomingRejectConfirmsRingingBeforeCHUP(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true, AllowIncomingActions: true})
	stream.inject("\r\nRING\r\n")
	eventID := waitIncomingEvent(t, controller, "ringing")
	resultRaw := runControllerRequest(t, controller, stream, peer,
		Request{ID: json.RawMessage("6"), Method: "call.reject", EventID: eventID}, []struct{ command, response string }{
			{"AT+CLCC\r", incomingRingingCLCC},
			{"AT+CHUP\r", "\r\nNO CARRIER\r\n"},
			{"AT+CLCC\r", "\r\nOK\r\n"},
		})
	result := decodeControllerResult(t, resultRaw)
	if result["final"] != "OK" || len(result["calls"].([]any)) != 0 || result["lease"] != nil {
		t.Fatalf("incoming reject result = %#v", result)
	}
	controller.mu.Lock()
	state := controller.incoming.State
	controller.mu.Unlock()
	if state != "ended" {
		t.Fatalf("rejected event state = %q", state)
	}
}

func TestControllerIncomingExtractsCallerFromCLCCURC(t *testing.T) {
	controller, stream, _ := newTestController(t, DialPolicy{AllowAnyNumber: true, AllowIncomingActions: true})
	stream.inject("\r\n+CLCC: 1,1,4,0,0,\"13800138000\",129\r\nRING\r\n")
	_ = waitIncomingEvent(t, controller, "ringing")
	raw, err := controller.Handle(context.Background(), PeerIdentity{}, Request{ID: json.RawMessage("7"), Method: "call.incoming"})
	if err != nil {
		t.Fatal(err)
	}
	result := decodeControllerResult(t, raw)
	if result["caller"] != "13800138000" {
		t.Fatalf("caller from +CLCC URC = %#v", result["caller"])
	}
}
