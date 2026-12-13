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

func TestInboundPreflightRefusesUnsupportedModeBeforeScan(t *testing.T) {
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
	profile := strings.Repeat("c", 64)
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, CNMIResponse: "+CNMI: 2,2,0,0,0"})
	h := &Hub{Store: store, inboundProfile: profile, inboundSync: true}
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	if _, err = h.reconcileInbound(ctx, profile, true); err == nil {
		t.Fatal("direct delivery accepted")
	}
	needs, _, err := store.InboundSyncState(ctx, profile)
	if err != nil || !needs {
		t.Fatal("gap cleared", err)
	}
	for _, cmd := range m.Commands() {
		if strings.HasPrefix(cmd, "AT+CMGL") || strings.HasPrefix(cmd, "AT+CMGR") || strings.HasPrefix(cmd, "AT+CMGD") || strings.HasPrefix(cmd, "AT+CNMI=") {
			t.Fatal("unexpected scan or config write")
		}
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("hub did not stop")
	}
}
