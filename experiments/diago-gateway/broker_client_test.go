package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fakeBroker(t *testing.T, fn func(brokerRequest) string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s")
	l, e := net.Listen("unix", path)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			go func() {
				defer c.Close()
				var r brokerRequest
				if json.NewDecoder(bufio.NewReader(c)).Decode(&r) == nil {
					fmt.Fprintln(c, fn(r))
				}
			}()
		}
	}()
	return path
}
func TestBrokerIncomingCallSnapshotValidation(t *testing.T) {
	for i, tc := range []struct {
		result string
		want   IncomingCall
		bad    bool
	}{
		{`{"state":"none","event_id":"","caller":"","generation":"g1"}`, IncomingCall{State: "none", Generation: "g1"}, false},
		{`{"state":"ringing","event_id":"0123456789abcdef0123456789abcdef","caller":"+12025550123","generation":"g1"}`, IncomingCall{EventID: "0123456789abcdef0123456789abcdef", State: "ringing", Caller: "+12025550123", Generation: "g1"}, false},
		{`{"state":"busy","event_id":"","caller":"","generation":"g1"}`, IncomingCall{State: "busy", Generation: "g1"}, false},
		{`{"state":"ringing","event_id":"bad","caller":"+12025550123","generation":"g1"}`, IncomingCall{}, true},
		{`{"state":"ringing","event_id":"0123456789abcdef0123456789abcdef","caller":"ATD10010","generation":"g1"}`, IncomingCall{}, true},
		{`{"state":"unknown","event_id":"","caller":"","generation":"g1"}`, IncomingCall{}, true},
		{`{"state":"none","event_id":"","caller":"","generation":""}`, IncomingCall{}, true},
		{`{"state":"none","event_id":"","generation":"g1"}`, IncomingCall{}, true},
	} {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":%s}`, r.ID, tc.result) })
			client, err := NewBrokerClient(path, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			event, err := client.IncomingCall(context.Background())
			if (err != nil) != tc.bad {
				t.Fatalf("IncomingCall() = %#v, %v", event, err)
			}
			if err == nil && event != tc.want {
				t.Fatalf("IncomingCall() = %#v, want %#v", event, tc.want)
			}
		})
	}
}

func TestBrokerAnswerIncomingValidatesIdentityAndLease(t *testing.T) {
	const eventID = "0123456789abcdef0123456789abcdef"
	const lease = "0123456789abcdef01234567"
	receivedCh := make(chan brokerRequest, 1)
	path := fakeBroker(t, func(r brokerRequest) string {
		receivedCh <- r
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 2,1,0,0,0"],"lease":%q,"generation":"g1"}}`, r.ID, lease)
	})
	client, err := NewBrokerClient(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.AnswerIncoming(context.Background(), eventID)
	if err != nil || got != (CallLease{Token: lease, Generation: "g1"}) {
		t.Fatalf("AnswerIncoming() = %#v, %v", got, err)
	}
	received := <-receivedCh
	if received.Method != "call.answer" || received.EventID != eventID {
		t.Fatalf("answer request not bound to event: %#v", received)
	}

	if _, err = client.AnswerIncoming(context.Background(), "invalid"); err == nil {
		t.Fatal("invalid incoming event ID accepted")
	}
	bad := fakeBroker(t, func(r brokerRequest) string {
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 2,0,0,0,0"],"lease":%q,"generation":"g1"}}`, r.ID, lease)
	})
	badClient, _ := NewBrokerClient(bad, time.Second)
	if _, err = badClient.AnswerIncoming(context.Background(), eventID); !errors.Is(err, ErrBrokerOutcomeUncertain) {
		t.Fatalf("wrong CLCC direction accepted: %v", err)
	}
}

func TestBrokerRejectIncomingValidatesEventAndIdleConfirmation(t *testing.T) {
	const eventID = "0123456789abcdef0123456789abcdef"
	requestCh := make(chan brokerRequest, 1)
	path := fakeBroker(t, func(r brokerRequest) string {
		requestCh <- r
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"generation":"g1"}}`, r.ID)
	})
	client, err := NewBrokerClient(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := client.RejectIncoming(context.Background(), eventID)
	if err != nil || generation != "g1" {
		t.Fatalf("RejectIncoming() = %q, %v", generation, err)
	}
	request := <-requestCh
	if request.Method != "call.reject" || request.EventID != eventID {
		t.Fatalf("reject request not bound to event: %#v", request)
	}
	if _, err = client.RejectIncoming(context.Background(), "bad"); err == nil {
		t.Fatal("invalid event ID accepted")
	}

	badPath := fakeBroker(t, func(r brokerRequest) string {
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 1,1,4,0,0"],"generation":"g1"}}`, r.ID)
	})
	badClient, _ := NewBrokerClient(badPath, time.Second)
	if _, err = badClient.RejectIncoming(context.Background(), eventID); !errors.Is(err, ErrBrokerOutcomeUncertain) {
		t.Fatalf("non-idle reject accepted: %v", err)
	}
}

func TestBrokerClientStructuredAndMismatchedID(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[]}}`, r.ID) })
	b, e := NewBrokerClient(path, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.SocketInfo(); e != nil {
		t.Fatal(e)
	}
	res, e := b.request(context.Background(), "call.status", "")
	if e != nil || res.Final != "OK" {
		t.Fatal(res, e)
	}
	path2 := fakeBroker(t, func(r brokerRequest) string { return `{"id":99,"result":{"final":"OK","calls":[]}}` })
	b, _ = NewBrokerClient(path2, time.Second)
	if _, e = b.request(context.Background(), "call.status", ""); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatal("mismatched response must be uncertain", e)
	}
}
func TestBrokerClientRefusesWrongPeerBeforeSending(t *testing.T) {
	var received atomic.Bool
	path := fakeBroker(t, func(r brokerRequest) string { received.Store(true); return `{}` })
	b, e := NewBrokerClientForUID(path, time.Second, uint32(os.Geteuid())+1)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.request(context.Background(), "call.dial", "10010"); e == nil || errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatal("wrong UID must fail before request", e)
	}
	time.Sleep(30 * time.Millisecond)
	if received.Load() {
		t.Fatal("request sent before peer check")
	}
}
func TestBrokerClientPinsPeerPID(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[]}}`, r.ID) })
	uid, pid := uint32(os.Geteuid()), int32(os.Getpid())
	b, e := NewBrokerClientForProcess(path, time.Second, uid, pid)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.request(context.Background(), "call.status", ""); e != nil {
		t.Fatal(e)
	}
	b, e = NewBrokerClientForProcess(path, time.Second, uid, pid+1)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.request(context.Background(), "call.status", ""); e == nil {
		t.Fatal("wrong PID accepted")
	}
	if _, e = NewBrokerClientForProcess(path, time.Second, uid, 0); e == nil {
		t.Fatal("missing PID accepted")
	}
}
func TestBrokerStatusRequiresCompleteBooleans(t *testing.T) {
	for i, tc := range []struct {
		result      string
		wantErr     bool
		wantConnect bool
		wantFailure string
	}{{`{"connected":true,"ambiguous":false,"generation":"g1","lease_present":false}`, false, true, ""},
		{`{"connected":false,"ambiguous":false,"generation":"g1","lease_present":true,"failure_reason":"unclassified modem response"}`, false, false, "unclassified modem response"},
		{`{"connected":true,"ambiguous":false}`, true, false, ""},
		{`{"connected":true,"ambiguous":false,"generation":"g1"}`, true, false, ""},
		{`{"connected":true,"ambiguous":false,"generation":"","lease_present":false}`, true, false, ""},
		{`{"connected":true}`, true, false, ""},
		{`{"ambiguous":false}`, true, false, ""},
		{`{}`, true, false, ""},
		{`{"connected":true,"ambiguous":false,"calls":[]}`, true, false, ""}} {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":%s}`, r.ID, tc.result) })
			b, e := NewBrokerClient(path, time.Second)
			if e != nil {
				t.Fatal(e)
			}
			s, e := b.Status(context.Background())
			if (e != nil) != tc.wantErr {
				t.Fatal(s, e)
			}
			if e == nil && (s.Connected != tc.wantConnect || s.Ambiguous || s.Generation != "g1") {
				t.Fatal(s)
			}
			if e == nil && tc.wantFailure != s.FailureReason {
				t.Fatalf("failure reason %q want %q", s.FailureReason, tc.wantFailure)
			}
		})
	}
}
func TestBrokerErrorDoesNotLeakUntrustedText(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"error":"private data"}`, r.ID) })
	b, _ := NewBrokerClient(path, time.Second)
	_, e := b.request(context.Background(), "call.dial", "10010")
	if !errors.Is(e, ErrBrokerOutcomeUncertain) || strings.Contains(e.Error(), "private data") {
		t.Fatal("unsafe broker error", e)
	}
	// A reason token defined by our broker is allowed through.
	ok := fakeBroker(t, func(r brokerRequest) string {
		return fmt.Sprintf(`{"id":%d,"error":"x","reason":"clcc_identity_rule"}`, r.ID)
	})
	c, _ := NewBrokerClient(ok, time.Second)
	if _, e = c.request(context.Background(), "call.status", ""); e == nil || !strings.Contains(e.Error(), "clcc_identity_rule") {
		t.Fatal("reason token not surfaced", e)
	}
	// A hostile reason must not be copied.
	bad := fakeBroker(t, func(r brokerRequest) string {
		return fmt.Sprintf(`{"id":%d,"error":"x","reason":"caller 18811939349"}`, r.ID)
	})
	d, _ := NewBrokerClient(bad, time.Second)
	if _, e = d.request(context.Background(), "call.status", ""); e == nil || strings.Contains(e.Error(), "18811939349") {
		t.Fatal("hostile reason leaked", e)
	}
}
func TestBrokerClientCancel(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { time.Sleep(time.Second); return `{}` })
	b, _ := NewBrokerClient(path, 2*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, e := b.request(ctx, "call.status", ""); !errors.Is(e, ErrBrokerOutcomeUncertain) || time.Since(start) > 500*time.Millisecond {
		t.Fatal("cancellation must leave outcome uncertain", e)
	}
}
