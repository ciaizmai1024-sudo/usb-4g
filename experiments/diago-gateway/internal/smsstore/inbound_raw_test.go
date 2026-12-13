//go:build linux || darwin

package smsstore

import (
	"context"
	"strings"
	"testing"

	"example.com/usb4g/diago-gateway/internal/sms"
)

func TestInboundRawSharesHistoryIdentityAndSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	profile := strings.Repeat("a", 64)
	record := sms.HistoryRecord{Index: 4, Status: 0, Raw: "NOTHEX"}
	if err = s.RecordInboundRaw(ctx, profile, "SM", record); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordInboundRaw(ctx, profile, "SM", record); err != nil {
		t.Fatal(err)
	}
	job, err := s.BeginHistory(ctx, profile, "SM", "generation")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordHistoryRaw(ctx, job, "generation", record); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var count int
	var raw, state string
	if err = s.db.QueryRow(`SELECT count(*),min(raw_pdu),min(decode_state) FROM history_records`).Scan(&count, &raw, &state); err != nil || count != 1 || raw != "NOTHEX" || state != "decode_error" {
		t.Fatal(count, state, err)
	}
	if err = s.RecordInboundRaw(ctx, "invalid", "SM", record); err == nil {
		t.Fatal("invalid profile accepted")
	}
}
