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
	"example.com/usb4g/diago-gateway/internal/sms"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func TestInboundReconcileQueuesNoticeDuringScan(t *testing.T) {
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
	profile := strings.Repeat("f", 64)
	const part = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	const earlier = "00000A9121436587090008421020304050230463A56536"
	if err = store.RecordInboundRaw(context.Background(), profile, "SM", sms.HistoryRecord{Index: 2, Raw: earlier}); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{part}, CMGLPauseAfter: 1, CMGLPause: hold})
	h := &Hub{Store: store, inboundProfile: profile, inboundSync: true}
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	if got := h.InboundReceiveStatus(); got != "needs_scan" {
		t.Fatal("wrong startup receive status", got)
	}
	needs, _, err := store.InboundSyncState(ctx, profile)
	if err != nil || !needs {
		t.Fatal("startup gap missing", err)
	}
	if _, err = h.reconcileInbound(ctx, profile, false); err == nil {
		t.Fatal("scan without consent")
	}
	if slices.Contains(m.Commands(), "AT+CMGL=4") {
		t.Fatal("unconsented scan")
	}
	if err = h.ReconcileStoredInbound(ctx, "stale-generation"); err == nil {
		t.Fatal("stale generation accepted")
	}
	generation := h.ReadyGeneration()
	finished := make(chan error, 1)
	go func() { finished <- h.ReconcileStoredInbound(ctx, generation) }()
	eventually(t, func() bool { return slices.Contains(m.Commands(), "AT+CMGL=4") })
	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",1\r\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return h.Health().SMSNotices == 1 })
	if slices.Contains(m.Commands(), "AT+CMGR=1") {
		t.Fatal("read interleaved with scan")
	}
	close(hold)
	if err = <-finished; err != nil {
		t.Fatal(err)
	}
	if h.Health().SMSReads != 1 {
		t.Fatal("scan cleared before queued notice was handled")
	}
	if err = h.ReconcileStoredInbound(ctx, generation); err == nil {
		t.Fatal("scan repeated after synchronization")
	}
	if got := h.InboundReceiveStatus(); got != "monitoring" {
		t.Fatal("wrong receive status", got)
	}
	needs, _, err = store.InboundSyncState(ctx, profile)
	if err != nil || needs {
		t.Fatal("scan gap not cleared", err)
	}
	cmds := m.Commands()
	scan := slices.Index(cmds, "AT+CMGL=4")
	read := slices.Index(cmds, "AT+CMGR=1")
	if scan < 0 || read <= scan {
		t.Fatal("unexpected command order")
	}
	page, err := store.Messages(ctx, 0, 10)
	if err != nil || len(page) != 1 {
		t.Fatal("unexpected reconstructed inbox", err)
	}
	for _, cmd := range cmds {
		if strings.HasPrefix(cmd, "AT+CMGD") {
			t.Fatal("unexpected deletion")
		}
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("hub stayed open")
	}
	if got := h.InboundReceiveStatus(); got != "offline" {
		t.Fatal("wrong offline status", got)
	}
	needs, _, err = store.InboundSyncState(context.Background(), profile)
	if err != nil || !needs {
		t.Fatal("disconnect gap missing", err)
	}
}

func TestInboundReconcileMissingFinalNeverRetries(t *testing.T) {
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
	profile := strings.Repeat("b", 64)
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{streamingPDU}, CMGLDropFinal: true})
	h := &Hub{Store: store, inboundProfile: profile, inboundSync: true}
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	limited, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	out, err := h.reconcileInbound(limited, profile, true)
	if err == nil || out.Scan.Records != 1 {
		t.Fatal("missing final not preserved")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("uncertain generation not fenced")
	}
	count := 0
	for _, cmd := range m.Commands() {
		if cmd == "AT+CMGL=4" {
			count++
		}
	}
	if count != 1 {
		t.Fatal("scan repeated", count)
	}
	needs, _, err := store.InboundSyncState(context.Background(), profile)
	if err != nil || !needs {
		t.Fatal("incomplete scan cleared gap", err)
	}
	exists, err := store.HasHistoryRecord(context.Background(), profile, "SM", 1, streamingPDU)
	if err != nil || !exists {
		t.Fatal("raw lost", err)
	}
}
