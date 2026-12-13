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

func TestStoredInboundExplicitOptInAndFakeDelivery(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile := strings.Repeat("a", 64)
	h := &Hub{Store: db}
	if err = h.ConfigureStoredInbound(context.Background(), profile); err == nil {
		t.Fatal("unprepared v3 accepted")
	}
	if err = db.PrepareInboundSync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = h.ConfigureStoredInbound(context.Background(), profile); err != nil {
		t.Fatal(err)
	}
	const pdu = "00000A9121436587090008421020304050230463A56536"
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, CMGRPDU: pdu})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	if h.InboundReceiveStatus() != "needs_scan" {
		t.Fatal("initial gap omitted")
	}
	if err = h.ConfigureStoredInbound(ctx, profile); err == nil {
		t.Fatal("active reconfiguration accepted")
	}
	revision := db.Revision()
	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",1\r\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return h.Health().SMSReads == 1 })
	messages, err := db.Messages(ctx, 0, 10)
	if err != nil || len(messages) != 1 || db.Revision() <= revision {
		t.Fatal("delivery not persisted or refresh revision unchanged", err)
	}
	if h.InboundReceiveStatus() != "needs_scan" {
		t.Fatal("notification incorrectly cleared gap")
	}
	for _, cmd := range m.Commands() {
		if strings.HasPrefix(cmd, "AT+CMGL") || strings.HasPrefix(cmd, "AT+CMGD") || strings.HasPrefix(cmd, "AT+CMGS") || strings.HasPrefix(cmd, "AT+CNMI=") {
			t.Fatal("unexpected scan, delete, send or configuration write")
		}
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("hub did not stop")
	}
}
