//go:build linux

package atbroker

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
)

func startWindowHub(t *testing.T, policy DialPolicy) (*Hub, *fakemodem.Modem, context.Context) {
	t.Helper()
	h, m := new(Hub), fakemodem.New(fakemodem.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx, m, false, policy) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("session did not stop")
		}
	})
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	return h, m, ctx
}

func TestHardwareWindowPinnedDialOnlyAndStillNoSMS(t *testing.T) {
	h, m, ctx := startWindowHub(t, DialPolicy{AuthorizedNumber: "10003", AllowIncomingActions: true, HardwareCalls: true,
		NotAfter: time.Now().Add(time.Minute)})
	g := h.ReadyGeneration()
	if _, err := h.EnqueueSMS("10000", "x"); err == nil {
		t.Fatal("window enabled hardware SMS")
	}
	if _, err := hubRequest(ctx, h, g, Request{Method: "call.dial", Number: "10002"}); err == nil {
		t.Fatal("dialed an unpinned number")
	}
	if _, err := hubRequest(ctx, h, g, Request{Method: "at.query", Command: "AT*REGRW=r,00000000"}); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("non-allowlisted read accepted: %v", err)
	}
	if _, err := hubRequest(ctx, h, g, Request{Method: "at.query", Command: "AT*REGRW=w,7E4064F8"}); err == nil {
		t.Fatal("write form accepted")
	}
	r, err := hubRequest(ctx, h, g, Request{Method: "call.dial", Number: "10003"})
	if err != nil || r.Lease == "" {
		t.Fatalf("pinned dial: %+v %v", r, err)
	}
	if !slices.Contains(m.Commands(), "ATD10003;") || slices.Contains(m.Commands(), "ATD10002;") {
		t.Fatal(m.Commands())
	}
	if !h.Health().LeasePresent {
		t.Fatal("lease missing")
	}
	if valid, err := h.BindMockMedia(g); err != nil || !valid() {
		t.Fatal("media authority unavailable in window", err)
	}
}

func TestHardwareWindowClosedRefusesDialAndAnswer(t *testing.T) {
	h, m, ctx := startWindowHub(t, DialPolicy{AuthorizedNumber: "10003", AllowIncomingActions: true, HardwareCalls: true,
		NotAfter: time.Now().Add(-time.Second)})
	g := h.ReadyGeneration()
	for _, req := range []Request{{Method: "call.dial", Number: "10003"}, {Method: "call.answer", EventID: "x"}} {
		if _, err := hubRequest(ctx, h, g, req); err == nil || !strings.Contains(err.Error(), "window closed") {
			t.Fatalf("%s after window: %v", req.Method, err)
		}
	}
	if slices.Contains(m.Commands(), "ATD10003;") || slices.Contains(m.Commands(), "ATA") {
		t.Fatal(m.Commands())
	}
}
