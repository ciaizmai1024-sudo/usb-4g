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

func TestExperimentalInboundNotificationRawFirstAndDuplicate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := strings.Repeat("a", 64)
	h := &Hub{Store: store, inboundProfile: profile}
	m := fakemodem.New(fakemodem.Options{InitialPDU: true})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	for n := uint64(1); n <= 2; n++ {
		if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",7\r\n"); err != nil {
			t.Fatal(err)
		}
		eventually(t, func() bool { return h.Health().SMSReads == n })
	}
	const raw = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	exists, err := store.HasHistoryRecord(ctx, profile, "SM", 7, raw)
	if err != nil || !exists {
		t.Fatal("raw observation missing", err)
	}
	page, err := store.Messages(ctx, 0, 10)
	if err != nil || len(page) != 0 {
		t.Fatal("incomplete multipart should not display", err)
	}
	for _, cmd := range m.Commands() {
		if strings.HasPrefix(cmd, "AT+CMGD") || strings.HasPrefix(cmd, "AT+CMGL") {
			t.Fatal("unexpected destructive command or scan")
		}
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("hub did not stop")
	}
}

func TestExperimentalInboundRefusesWrongMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := &Hub{Store: store, inboundProfile: strings.Repeat("a", 64)}
	m := fakemodem.New(fakemodem.Options{})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",7\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("wrong mode not fenced")
	}
	for _, cmd := range m.Commands() {
		if strings.HasPrefix(cmd, "AT+CMGR") || strings.HasPrefix(cmd, "AT+CMGF=") {
			t.Fatal("unexpected read or configuration write")
		}
	}
}

func TestInboundAutoFreeSweepsStartupAndCMTIAndHardwareSend(t *testing.T) {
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
	h := &Hub{Store: store}
	if err = h.ConfigureStoredInboundOptions(context.Background(), profile, true); err != nil {
		t.Fatal(err)
	}
	h.ConfigureHardwareSend(true)
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{streamingPDU}})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.InboundReceiveStatus() == "monitoring" })

	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",3\r\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return h.Health().SMSReads == 1 })

	id, err := store.Enqueue(ctx, "test-hardware-idem-0001", "10086", "实时短信测试")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.DispatchOutbox(ctx); err != nil {
		t.Fatal("hardware DispatchOutbox failed:", err)
	}
	msgs, err := store.FindMessages(ctx, 0, 10, "10086", "out", "")
	if err != nil || len(msgs) != 1 || msgs[0].ID != id || msgs[0].State != SMSSubmitted {
		t.Fatalf("outbound message = %#v, err = %v", msgs, err)
	}

	cmds := m.Commands()
	var sawDelete1, sawDelete3, sawCMGS bool
	for _, c := range cmds {
		if c == "AT+CMGD=1" {
			sawDelete1 = true
		}
		if c == "AT+CMGD=3" {
			sawDelete3 = true
		}
		if strings.HasPrefix(c, "AT+CMGS=") {
			sawCMGS = true
		}
	}
	if !sawDelete1 || !sawDelete3 || !sawCMGS {
		t.Fatalf("expected verified AT+CMGD=1, AT+CMGD=3 and AT+CMGS=, got %v", cmds)
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("hub did not stop")
	}
}

func TestAutoFreeStartupRescansAfterDeleteRejected(t *testing.T) {
	h, store, profile := autoFreeTestHub(t)
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{streamingPDU}, CMGDFailures: 1})
	ctx, _ := startHub(t, h, m, false)
	eventually(t, func() bool { return h.InboundReceiveStatus() == "monitoring" })
	deletes, lastScan := 0, -1
	for i, cmd := range m.Commands() {
		switch cmd {
		case "AT+CMGL=4":
			lastScan = i
		case "AT+CMGD=1":
			if lastScan < 0 {
				t.Fatal("retried a cached delete without a fresh scan")
			}
			lastScan = -1
			deletes++
		}
	}
	if deletes != 2 {
		t.Fatalf("delete attempts = %d; commands: %v", deletes, m.Commands())
	}
	ok, err := store.HasHistoryRecord(ctx, profile, "SM", 1, streamingPDU)
	if err != nil || !ok {
		t.Fatalf("archived raw record not preserved: %v", err)
	}
}

func TestAutoFreeLiveDeleteRejectedFencesGeneration(t *testing.T) {
	h, store, profile := autoFreeTestHub(t)
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, CMGRPDU: streamingPDU, CMGDFailures: 1})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.InboundReceiveStatus() == "monitoring" })
	if err := m.Inject(ctx, "\r\n+CMTI: \"SM\",7\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("rejected delete was not fenced")
	}
	ok, err := store.HasHistoryRecord(ctx, profile, "SM", 7, streamingPDU)
	if err != nil || !ok {
		t.Fatalf("archived raw record not preserved: %v", err)
	}
	needs, _, err := store.InboundSyncState(ctx, profile)
	if err != nil || !needs {
		t.Fatalf("reconciliation gap not persisted: %v", err)
	}
}

func autoFreeTestHub(t *testing.T) (*Hub, *smsstore.Store, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(ctx, filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.PrepareInboundSync(ctx); err != nil {
		t.Fatal(err)
	}
	profile := strings.Repeat("c", 64)
	h := &Hub{Store: store}
	if err := h.ConfigureStoredInboundOptions(ctx, profile, true); err != nil {
		t.Fatal(err)
	}
	return h, store, profile
}
