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

// Documents the existing unsafe window. Production configuration remains
// disabled until a test can instead assert that slot 2 was never committed.
func TestAuditEpochChangeCurrentlyPermitsStaleRawWrite(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.PrepareInboundSync(context.Background()); err != nil {
		t.Fatal(err)
	}
	profile := strings.Repeat("a", 64)
	hold := make(chan struct{})
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{streamingPDU, streamingPDU}, CMGLPauseAfter: 1, CMGLPause: hold})
	h := &Hub{Store: db, inboundProfile: profile, inboundSync: true}
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	result := make(chan error, 1)
	go func() { result <- h.ReconcileStoredInbound(ctx, h.ReadyGeneration()) }()
	eventually(t, func() bool {
		ok, e := db.HasHistoryRecord(context.Background(), profile, "SM", 1, streamingPDU)
		return e == nil && ok
	})
	if _, err = db.MarkInboundGap(ctx, profile); err != nil {
		t.Fatal(err)
	}
	close(hold)
	if err = <-result; err == nil {
		t.Fatal("stale epoch unexpectedly completed")
	}
	ok, err := db.HasHistoryRecord(context.Background(), profile, "SM", 2, streamingPDU)
	if err != nil || !ok {
		t.Fatal("expected audit finding changed; re-evaluate production gate", err)
	}
	if !slices.Contains(m.Commands(), "AT+CMGL=4") {
		t.Fatal("scan not exercised")
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("fake modem did not close")
	}
}
