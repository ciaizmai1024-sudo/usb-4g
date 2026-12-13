package atbroker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func TestInboundBarrierDoesNotClearOnQueuedReadFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.PrepareInboundSync(context.Background()); err != nil {
		t.Fatal(err)
	}
	profile := strings.Repeat("d", 64)
	hold := make(chan struct{})
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{streamingPDU}, CMGLPauseAfter: 1, CMGLPause: hold, CMGRPDU: "NOTHEX"})
	h := &Hub{Store: store, inboundProfile: profile, inboundSync: true}
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	finished := make(chan error, 1)
	go func() { _, e := h.reconcileInbound(ctx, profile, true); finished <- e }()
	eventually(t, func() bool { return slices.Contains(m.Commands(), "AT+CMGL=4") })
	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",1\r\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return h.Health().SMSNotices == 1 })
	close(hold)
	if err = <-finished; err == nil {
		t.Fatal("failed queued read marked sync complete")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("failed generation remained active")
	}
	needs, _, err := store.InboundSyncState(context.Background(), profile)
	if err != nil || !needs {
		t.Fatal("gap cleared after failure", err)
	}
	ok, err := store.HasHistoryRecord(context.Background(), profile, "SM", 1, "NOTHEX")
	if err != nil || !ok {
		t.Fatal("failed read raw not saved", err)
	}
}
