package gatewayapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	gateway "example.com/usb4g/diago-gateway"
	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/sip/registrar"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

type testCallPush struct {
	rings, misses int
	onMiss        func()
}

func (p *testCallPush) NotifyRing(context.Context) { p.rings++ }
func (p *testCallPush) NotifyMissedCall() {
	p.misses++
	if p.onMiss != nil {
		p.onMiss()
	}
}

func TestIncomingCallAlertTransitionAndDedup(t *testing.T) {
	original := gateway.IncomingCall{Generation: "g1", EventID: "e1", State: "ringing"}
	for _, tc := range []struct {
		current gateway.IncomingCall
		ended   bool
		changed bool
	}{
		{original, false, false},
		{gateway.IncomingCall{Generation: "g1", EventID: "e1", State: "ended"}, true, true},
		{gateway.IncomingCall{Generation: "g2", EventID: "e1", State: "ended"}, false, true},
		{gateway.IncomingCall{Generation: "g1", EventID: "e2", State: "ended"}, false, true},
		{gateway.IncomingCall{Generation: "g1", State: "busy"}, false, true},
	} {
		err := incomingEventTransition(original, tc.current)
		if errors.Is(err, errIncomingEventEnded) != tc.ended || errors.Is(err, errIncomingEventChanged) != tc.changed {
			t.Fatalf("snapshot %+v misclassified: %v", tc.current, err)
		}
	}

	push := &testCallPush{}
	cfg := &Config{}
	r := &gatewayRuntime{cfg: cfg, callPush: push}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if r.startCallAlert(ctx) != nil || (r.callAlertUntilMS() > 0) || push.rings != 0 {
		t.Fatal("alerts should be off by default")
	}
	cfg.CallWebPush = true
	active := r.startCallAlert(ctx)
	if active == nil || r.startCallAlert(ctx) != nil || !(r.callAlertUntilMS() > 0) || push.rings != 1 {
		t.Fatal("multiple alerts for one active route")
	}
	stop()
	if (r.callAlertUntilMS() > 0) || r.startCallAlert(ctx) != nil {
		t.Fatal("expired route remains alertable")
	}
	r.clearCallAlert(active)
}

func TestMissedCallPushRequiresCommittedConfirmedIncomingRecord(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := smsstore.Open(context.Background(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	push := &testCallPush{}
	r := &gatewayRuntime{cfg: &Config{CallWebPush: true}, hub: &atbroker.Hub{Store: db}, callPush: push,
		log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	now := time.Now()
	// Rejection, answer, and ambiguous or early-route outcomes never notify.
	r.recordIncomingHistory("rejected", "", now, 0, false)
	r.recordIncomingHistory("answered", "", now, time.Second, false)
	r.recordIncomingHistory("missed", "", now, 0, false)
	r.recordIncomingHistory("missed", "invalid", now, 0, true)
	if push.misses != 0 {
		t.Fatal("unconfirmed or uncommitted outcome sent a notification")
	}
	push.onMiss = func() {
		calls, err := db.Calls(context.Background(), 0, 1)
		if err != nil || len(calls) != 1 || calls[0].Status != "missed" || calls[0].Direction != "in" {
			t.Fatal("missed notification preceded the durable inbound row")
		}
	}
	r.recordIncomingHistory("missed", "", now, 0, true)
	if push.misses != 1 {
		t.Fatalf("confirmed record yielded %d notifications", push.misses)
	}
}

func TestNoSIPContactRetainsRejectedHistoryWithoutPush(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := smsstore.Open(context.Background(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	contacts, err := registrar.New(time.Minute, 8)
	if err != nil {
		t.Fatal(err)
	}
	push, cell := &testCallPush{}, &incomingPolicyCell{}
	r := &gatewayRuntime{cfg: &Config{Mode: modeMockModem, CallWebPush: true},
		incomingUser: "iphone", registrations: contacts, cell: cell,
		hub: &atbroker.Hub{Store: db}, callPush: push, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r.handleIncoming(context.Background(), gateway.IncomingCall{EventID: "e1", State: "ringing", Generation: "g1"})
	calls, err := db.Calls(context.Background(), 0, 1)
	if err != nil || len(calls) != 1 || calls[0].Status != "rejected" || cell.rejected != 1 || push.rings != 0 || push.misses != 0 {
		t.Fatalf("no-contact behavior changed: calls=%+v reject=%d pushes=%+v err=%v", calls, cell.rejected, push, err)
	}
}

func TestCallAlertWatcherNeverSendsForStaleGeneration(t *testing.T) {
	event := gateway.IncomingCall{Generation: "g1", EventID: "0123456789abcdef0123456789abcdef", State: "ringing"}
	for _, tc := range []struct {
		name      string
		snapshots []gateway.IncomingCall
		rings     int
		end       error
	}{
		{"same generation ends", []gateway.IncomingCall{
			event, event, {Generation: event.Generation, EventID: event.EventID, State: "ended"},
		}, 1, errIncomingEventEnded},
		{"replaced generation", []gateway.IncomingCall{
			{Generation: "g2", EventID: event.EventID, State: "ringing"},
		}, 0, errIncomingEventChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			broker := gateway.NewLocalBrokerClient(time.Second, func(_ context.Context, raw []byte) (json.RawMessage, error) {
				var req struct {
					Method string `json:"method"`
				}
				if err := json.Unmarshal(raw, &req); err != nil || req.Method != "call.incoming" || n >= len(tc.snapshots) {
					return nil, errors.New("unexpected broker request")
				}
				s := tc.snapshots[n]
				n++
				return json.Marshal(map[string]string{"generation": s.Generation, "event_id": s.EventID, "state": s.State, "caller": ""})
			})
			spy := &testCallPush{}
			r := &gatewayRuntime{cfg: &Config{CallWebPush: true}, broker: broker, callPush: spy}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			result := <-r.watchIncomingEvent(ctx, event, nil, cancel)
			if !errors.Is(result, tc.end) || errors.Is(result, errIncomingEventEnded) != (tc.rings == 1) ||
				spy.rings != tc.rings || r.callAlertUntilMS() != 0 {
				t.Fatalf("watcher unexpected end=%v rings=%d until=%d", result, spy.rings, r.callAlertUntilMS())
			}
		})
	}
}
