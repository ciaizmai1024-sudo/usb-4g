//go:build linux || darwin

package smsstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

func TestFencedRawSerializesAgainstEpochWriterWAL(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.EnableWAL(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareInboundSync(ctx); err != nil {
		t.Fatal(err)
	}
	profile := strings.Repeat("a", 64)
	epoch, err := s.MarkInboundGap(ctx, profile)
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.BeginHistory(ctx, profile, "SM", "generation")
	if err != nil {
		t.Fatal(err)
	}
	record := sms.HistoryRecord{Index: 1, Raw: "AABBCC"}
	if err = s.RecordHistoryRawFenced(ctx, job, "generation", epoch, record); err != nil {
		t.Fatal(err)
	}
	ext, err := sql.Open("sqlite", "file:"+path+"?mode=rw&_pragma=busy_timeout(3000)")
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	tx, err := ext.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE inbound_sync SET epoch=epoch+1 WHERE profile=?`, profile); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	record.Index = 2
	go func() { done <- s.RecordHistoryRawFenced(ctx, job, "generation", epoch, record) }()
	select {
	case e := <-done:
		t.Fatalf("write passed locked epoch: %v", e)
	case <-time.After(50 * time.Millisecond):
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = <-done; !errors.Is(err, ErrConflict) {
		t.Fatal("stale epoch did not conflict", err)
	}
	exists, err := s.HasHistoryRecord(ctx, profile, "SM", 1, record.Raw)
	if err != nil || !exists {
		t.Fatal("earlier committed record lost", err)
	}
	exists, err = s.HasHistoryRecord(ctx, profile, "SM", 2, record.Raw)
	if err != nil || exists {
		t.Fatal("stale record persisted", err)
	}
}
