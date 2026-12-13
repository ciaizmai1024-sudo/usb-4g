package atbroker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"example.com/usb4g/diago-gateway/internal/atcore"
)

// A CLCC has reached the wire, but its final has not arrived yet.
type delayedStatus struct {
	*fakemodem.Modem
	armed atomic.Bool
	sent  chan struct{}
}

func (m *delayedStatus) WriteContext(ctx context.Context, b []byte) (int, error) {
	if string(b) == "AT+CLCC\r" && m.armed.Swap(false) {
		close(m.sent)
		return len(b), nil
	}
	return m.Modem.WriteContext(ctx, b)
}
func TestStatusCancelDrainsFinalBeforeCleanup(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "late-final"
		if lost {
			name = "missing-final"
		}
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(context.Background(), 8*time.Second)
			defer stop()
			m := &delayedStatus{Modem: fakemodem.New(fakemodem.Options{}), sent: make(chan struct{})}
			h := new(Hub)
			done := make(chan error, 1)
			go func() { done <- h.Serve(ctx, m, true, DialPolicy{AllowAnyNumber: true}) }()
			defer func() {
				stop()
				select {
				case <-done:
				case <-time.After(4 * time.Second):
					t.Error("session failed to exit")
				}
			}()
			eventually(t, func() bool { return h.ReadyGeneration() != "" })
			gen := h.ReadyGeneration()
			d, err := hubRequest(ctx, h, gen, Request{Method: "call.dial", Number: "10002"})
			if err != nil || d.Lease == "" {
				t.Fatal("mock dial failed", err)
			}
			m.armed.Store(true)
			poll, cancel := context.WithCancel(ctx)
			defer cancel()
			result := make(chan error, 1)
			status := Request{Method: "call.status", Lease: d.Lease}
			go func() { _, e := hubRequest(poll, h, gen, status); result <- e }()
			select {
			case <-m.sent:
			case <-time.After(time.Second):
				t.Fatal("status not dispatched")
			}
			cancel()
			select {
			case e := <-result:
				t.Fatal("poll abandoned before final", e)
			case <-time.After(20 * time.Millisecond):
			}
			if lost {
				if e := <-result; !errors.Is(e, atcore.ErrUncertain) {
					t.Fatal("missing final not fenced", e)
				}
				eventually(t, func() bool { return h.ReadyGeneration() == "" })
				return
			}
			if e := m.Inject(ctx, "\r\n+CLCC: 1,0,0,0,0,\"10002\",129\r\nOK\r\n"); e != nil {
				t.Fatal(e)
			}
			if e := <-result; !errors.Is(e, context.Canceled) || errors.Is(e, atcore.ErrUncertain) {
				t.Fatal("cancel was not clean", e)
			}
			if _, e := hubRequest(ctx, h, gen, Request{Method: "call.hangup", Lease: d.Lease}); e != nil {
				t.Fatal(e)
			}
			idle, e := hubRequest(ctx, h, gen, status)
			if e != nil || !idle.Released || h.Health().LeasePresent || h.ReadyGeneration() != gen {
				t.Fatal("line did not recover", e)
			}
			if _, e = hubRequest(ctx, h, gen, Request{Method: "call.status"}); e != nil {
				t.Fatal("next status failed", e)
			}
			dials := 0
			for _, cmd := range m.Commands() {
				if cmd == "ATD10002;" {
					dials++
				}
			}
			if dials != 1 {
				t.Fatal("unexpected dial count", dials)
			}
		})
	}
}
