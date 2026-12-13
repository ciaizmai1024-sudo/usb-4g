package atbroker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func experimentalInbound(t *testing.T, opts fakemodem.Options) (*Hub, *fakemodem.Modem, *smsstore.Store, context.Context, <-chan error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	h := &Hub{Store: store, inboundProfile: strings.Repeat("a", 64)}
	m := fakemodem.New(opts)
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	return h, m, store, ctx, done
}
func awaitInboundFence(t *testing.T, h *Hub, done <-chan error) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("unsafe generation remained available")
	}
	if !h.Health().ResyncRequired {
		t.Fatal("reconciliation requirement not recorded")
	}
}
func TestInboundDirectHeaderFencesWithoutContinuation(t *testing.T) {
	for _, notice := range []string{"+CMT: ,28", "+CDS: 28", "+CMTI: \"ME\",1"} {
		t.Run(notice, func(t *testing.T) {
			h, m, _, ctx, done := experimentalInbound(t, fakemodem.Options{InitialPDU: true})
			if err := m.Inject(ctx, "\r\n"+notice+"\r\n"); err != nil {
				t.Fatal(err)
			}
			awaitInboundFence(t, h, done)
			for _, cmd := range m.Commands() {
				if strings.HasPrefix(cmd, "AT+CMGR") || strings.HasPrefix(cmd, "AT+CMGL") || strings.HasPrefix(cmd, "AT+CMGD") {
					t.Fatal("unexpected SMS command")
				}
			}
		})
	}
}
func TestInboundBadPDUIsDurableAndFenced(t *testing.T) {
	h, m, store, ctx, done := experimentalInbound(t, fakemodem.Options{InitialPDU: true, CMGRPDU: "NOTHEX"})
	if err := m.Inject(ctx, "\r\n+CMTI: \"SM\",7\r\n"); err != nil {
		t.Fatal(err)
	}
	awaitInboundFence(t, h, done)
	ok, err := store.HasHistoryRecord(context.Background(), strings.Repeat("a", 64), "SM", 7, "NOTHEX")
	if err != nil || !ok {
		t.Fatal("raw record not preserved", err)
	}
}
func TestInboundQueueOverflowFences(t *testing.T) {
	h, m, _, ctx, done := experimentalInbound(t, fakemodem.Options{InitialPDU: true})
	s := h.session("")
	started := make(chan struct{})
	_, err := s.queue.enqueue(ctx, false, func(ctx context.Context) error { close(started); <-ctx.Done(); return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	<-started
	for range 16 {
		if _, err = s.queue.enqueue(ctx, false, func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",7\r\n"); err != nil {
		t.Fatal(err)
	}
	awaitInboundFence(t, h, done)
	for _, cmd := range m.Commands() {
		if strings.HasPrefix(cmd, "AT+CMGR") || strings.HasPrefix(cmd, "AT+CMGL") {
			t.Fatal("unexpected SMS read")
		}
	}
}
