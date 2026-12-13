//go:build linux || darwin

package smsstore

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"
)

func TestMigrateV2ToV3PreservesDataAndRecordsCalls(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(schema + `; PRAGMA application_id=1429489491; ` + schemaV2 + `; INSERT INTO contacts(peer,label) VALUES('10086','移动客服')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	t0 := time.UnixMilli(1700000000000)
	revBefore := s.Revision()
	if _, err = s.RecordCall(ctx, "out", "answered", "10086", t0, 17363*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecordCall(ctx, "in", "missed", "", t0.Add(time.Minute), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecordCall(ctx, "in", "rejected", "+8613800138000", t0.Add(2*time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	if s.Revision() <= revBefore {
		t.Fatal("RecordCall must bump store revision for SSE refresh")
	}
	if _, err = s.RecordCall(ctx, "bad", "answered", "10086", t0, 0); err == nil {
		t.Fatal("invalid direction accepted")
	}
	if _, err = s.RecordCall(ctx, "in", "answered", "10086;DROP", t0, 0); err == nil {
		t.Fatal("invalid peer accepted")
	}

	calls, err := s.Calls(ctx, 0, 10)
	if err != nil || len(calls) != 3 {
		t.Fatalf("calls = %#v, err = %v", calls, err)
	}
	if calls[0].Status != "rejected" || calls[0].Peer != "+8613800138000" || calls[0].DurationMS != 0 {
		t.Fatalf("calls[0] = %#v", calls[0])
	}
	if calls[1].Status != "missed" || calls[1].Peer != "" || calls[1].DurationMS != 0 {
		t.Fatalf("calls[1] = %#v", calls[1])
	}
	if calls[2].Direction != "out" || calls[2].Status != "answered" || calls[2].Label != "移动客服" || calls[2].DurationMS != 17363 {
		t.Fatalf("calls[2] = %#v", calls[2])
	}

	page, err := s.Calls(ctx, calls[0].ID, 10)
	if err != nil || len(page) != 2 || page[0].ID != calls[1].ID {
		t.Fatalf("paged calls = %#v, err = %v", page, err)
	}
}
