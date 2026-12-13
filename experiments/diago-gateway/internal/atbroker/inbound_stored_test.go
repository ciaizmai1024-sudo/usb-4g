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
