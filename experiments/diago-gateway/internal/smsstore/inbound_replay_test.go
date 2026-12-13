//go:build linux || darwin

package smsstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"example.com/usb4g/diago-gateway/internal/sms"
)

func TestInboundReplayPagesCrashAndIdempotence(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, DBPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	profile := strings.Repeat("c", 64)
	other := strings.Repeat("d", 64)
	const pdu = "00000A9121436587090008421020304050230463A56536"
	for _, r := range []sms.HistoryRecord{{Index: 1, Raw: pdu}, {Index: 2, Raw: "NOTHEX"}, {Index: 3, Raw: pdu}} {
		if err = s.RecordInboundRaw(ctx, profile, "SM", r); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.RecordInboundRaw(ctx, other, "SM", sms.HistoryRecord{Index: 4, Raw: pdu}); err != nil {
		t.Fatal(err)
	}
	// Model an older crash after marking decoded but before saving the delivery.
	if err = s.MarkHistoryDecoded(ctx, profile, "SM", 1, pdu); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`CREATE TRIGGER block_mark BEFORE UPDATE OF decode_state ON history_records BEGIN SELECT RAISE(ABORT,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReplayInboundPage(ctx, profile, 0, 1); err == nil {
		t.Fatal("expected failure after save")
	}
	if _, err = s.db.Exec(`DROP TRIGGER block_mark`); err != nil {
		t.Fatal(err)
	}
	var cursor int64
	var examined, saved, invalid int
	for {
		r, e := s.ReplayInboundPage(ctx, profile, cursor, 1)
		if e != nil {
			t.Fatal(e)
		}
		examined += r.Examined
		saved += r.Saved
		invalid += r.Undecodable
		if r.Next == 0 {
			break
		}
		cursor = r.Next
	}
	if examined != 3 || saved != 1 || invalid != 1 {
		t.Fatal(examined, saved, invalid)
	}
	page, err := s.Messages(ctx, 0, 10)
	if err != nil || len(page) != 2 {
		t.Fatal("missing or duplicate messages", err)
	}
	r, err := s.ReplayInboundPage(ctx, profile, 0, 100)
	if err != nil || r.Saved != 0 || r.Examined != 3 {
		t.Fatal(r, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = s.ReplayInboundPage(canceled, profile, 0, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err = s.ReplayInboundPage(ctx, profile, -1, 1); err == nil {
		t.Fatal("invalid cursor accepted")
	}
}

func TestInboundReplayMultipartOutOfOrder(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, DBPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	profile := strings.Repeat("e", 64)
	p1 := "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	p2 := strings.Replace(p1, "050003300201", "050003300202", 1)
	for _, r := range []sms.HistoryRecord{{Index: 2, Raw: p2}, {Index: 1, Raw: p1}} {
		if err = s.RecordInboundRaw(ctx, profile, "SM", r); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.ReplayInboundPage(ctx, profile, 0, 100)
	if err != nil || r.Saved != 1 {
		t.Fatal(r, err)
	}
	page, err := s.Messages(ctx, 0, 10)
	if err != nil || len(page) != 1 {
		t.Fatal("multipart assembly missing", err)
	}
	r, err = s.ReplayInboundPage(ctx, profile, 0, 100)
	if err != nil || r.Saved != 0 {
		t.Fatal("multipart not idempotent", err)
	}
}
