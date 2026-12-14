//go:build linux || darwin

package smsstore

import (
	"context"
	"strings"
	"testing"

	"example.com/usb4g/diago-gateway/internal/sms"
)

func TestLiveAlertOnlyForNewCompleteCommittedMessages(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, DBPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	calls := 0
	s.SetLiveAlert(func() {
		calls++
		n, e := s.UnreadCount(ctx)
		if e != nil || n != 3 {
			t.Fatalf("must run after commit: %d %v", n, e)
		}
	})
	profile := strings.Repeat("c", 64)
	const past = "00000A9121436587090008421020304050230463A56536"
	if ok, e := s.SaveHistoryDelivery(ctx, profile, past, "SM:1"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if err := s.RecordInboundRaw(ctx, profile, "SM", sms.HistoryRecord{Index: 2, Raw: past}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplayInboundPage(ctx, profile, 0, 20); err != nil {
		t.Fatal(err)
	}
	const first = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	second := strings.Replace(first, "050003300201", "050003300202", 1)
	if ok, e := s.SaveLiveHistoryDelivery(ctx, profile, first, "SM:3"); ok || e != nil {
		t.Fatal(ok, e)
	}
	if calls != 0 {
		t.Fatal("historical or partial delivery alerted")
	}
	if ok, e := s.SaveLiveHistoryDelivery(ctx, profile, second, "SM:4"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := s.SaveLiveHistoryDelivery(ctx, profile, second, "SM:4"); ok || e != nil {
		t.Fatal(ok, e)
	}
	if calls != 1 {
		t.Fatal("dedup did not cover live event")
	}
}
