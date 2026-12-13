package gatewayapp

import (
	"context"
	"errors"
	"testing"
	"time"

	gateway "example.com/usb4g/diago-gateway"
	"github.com/emiago/sipgo/sip"
)

func TestIncomingIdentityHeaders(t *testing.T) {
	for _, tc := range []struct {
		input, want string
		count       int
	}{{"123456789", "123456789", 2}, {"", "anonymous", 1}, {"123\r\nX: injected", "anonymous", 1}} {
		h := incomingIdentityHeaders(tc.input, "172.22.22.1")
		if len(h) != tc.count {
			t.Fatal("header count", len(h))
		}
		f, ok := h[0].(*sip.FromHeader)
		if !ok || f.Address.User != tc.want || f.DisplayName == "Usb4g-Lan-Gateway/0.1" {
			t.Fatal("unexpected from header")
		}
		if _, ok = f.Params.Get("tag"); !ok {
			t.Fatal("missing dialog tag")
		}
	}
}

func TestAwaitIncomingCallerTracksEvent(t *testing.T) {
	event := gateway.IncomingCall{Generation: "g", EventID: "a", State: "ringing"}
	n := 0
	peer, err := awaitIncomingCaller(context.Background(), event, func(context.Context) (gateway.IncomingCall, error) {
		n++
		e := event
		if n == 2 {
			e.Caller = "123456789"
		}
		return e, nil
	})
	if err != nil || peer != "123456789" {
		t.Fatal(peer, err)
	}
	_, err = awaitIncomingCaller(context.Background(), event, func(context.Context) (gateway.IncomingCall, error) {
		return gateway.IncomingCall{Generation: "g", EventID: "other", State: "ringing", Caller: "987654321"}, nil
	})
	if !errors.Is(err, errIncomingEventChanged) {
		t.Fatal("accepted another event", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = awaitIncomingCaller(ctx, event, func(context.Context) (gateway.IncomingCall, error) { return event, nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("caller cancellation ignored", err)
	}
}
