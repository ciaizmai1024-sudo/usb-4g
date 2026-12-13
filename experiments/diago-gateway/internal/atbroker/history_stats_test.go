package atbroker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"example.com/usb4g/diago-gateway/internal/sms"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func TestHistoryEncodingAndIncompleteMultipartReport(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const ucs = "00000A9121436587090008421020304050230463A56536"
	const gsm = "00000A91214365870900004210203040502305E8329BFD06"
	const binary = "00000A91214365870900044210203040502303AABBCC"
	const partial = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	for _, pdu := range []string{ucs, gsm, binary, partial} {
		if _, err := sms.ParsePDU(pdu); err != nil {
			t.Fatal("synthetic fixture", err)
		}
	}
	h := &Hub{Store: db}
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{ucs, gsm, binary, partial}})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	report, err := h.ImportHistory(ctx, strings.Repeat("b", 64), true)
	if err != nil || report.Records != 4 || report.GSM7 != 1 || report.UCS2 != 2 || report.Binary != 1 || report.ChineseMessages != 1 || report.LongTotal != 1 || report.LongComplete != 0 || report.LongIncomplete != 1 || report.Unread != 4 {
		t.Fatalf("bad report: %+v error=%v", report, err)
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("generation stayed active")
	}
}
