//go:build linux || darwin

package smsstore

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

func DBPath(t *testing.T) string {
	t.Helper()
	p := t.TempDir()
	if err := os.Chmod(p, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(p, "sms.db")
}

func TestSQLiteRecoveryBackupAndIdempotency(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("concurrent process lock not enforced")
	}
	id, err := s.Enqueue(ctx, "idempotency-key-A", "10001", "你好")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Enqueue(ctx, "idempotency-key-A", "10001", "你好"); err != nil || again != id {
		t.Fatalf("%d %v", again, err)
	}
	if _, err = s.Enqueue(ctx, "idempotency-key-A", "10001", "别的文本"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	next, err := s.Enqueue(ctx, "idempotency-key-B", "10001", "待发送")
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.ClaimNext(ctx, "old")
	if err != nil || task.ID != id {
		t.Fatal(task, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if task, err = s.ClaimNext(ctx, "new"); err != nil || task.ID != next {
		t.Fatal(task, err)
	}
	if err = s.Finish(ctx, "old", next, Outcome{State: "failed"}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, "new", next, Outcome{State: "unknown", Parts: 2, Accepted: 1, References: []int{42}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimNext(ctx, "new"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("unknown was retried", err)
	}
	if err = s.Check(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(filepath.Dir(path), "backup.db")
	if err = s.Backup(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if err = s.Backup(ctx, snapshot); err == nil {
		t.Fatal("backup overwrote destination")
	}
	restore, err := Open(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer restore.Close()
	page, err := restore.Messages(ctx, 0, 10)
	if err != nil || len(page) != 2 || page[0].State != "unknown" || page[1].State != "unknown" || page[1].Body != "你好" {
		t.Fatal(page, err)
	}
}

func TestSQLiteOutOfOrderRestartAndDedup(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	const first = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	second := strings.Replace(first, "050003300201", "050003300202", 1)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if saved, err := s.SaveDelivery(ctx, "sim-A", second); err != nil || saved {
		t.Fatal(saved, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := s.SaveDelivery(ctx, "sim-A", first); err != nil || !saved {
		t.Fatal(saved, err)
	}
	if saved, err := s.SaveDelivery(ctx, "sim-A", second); err != nil || saved {
		t.Fatal(saved, err)
	}
	if saved, err := s.SaveDelivery(ctx, "sim-B", first); err != nil || saved {
		t.Fatal(saved, err)
	}
	list, err := s.Messages(ctx, 0, 10)
	if err != nil || len(list) != 1 || !list[0].Unread || list[0].Body == "" {
		t.Fatal(list, err)
	}
}

func TestLegacyFixtureImportsHistoryWithoutQueuing(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	source := filepath.Join(filepath.Dir(path), "legacy.db")
	d, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Exec(`PRAGMA user_version=3;
CREATE TABLE messages(id INTEGER PRIMARY KEY,kind INTEGER, number TEXT,content TEXT,occurred_at TEXT,is_read INTEGER,raw TEXT,slot_id INTEGER,send_status INTEGER);
CREATE TABLE contacts(id INTEGER PRIMARY KEY, number TEXT,name TEXT);
INSERT INTO messages VALUES(1,0,'10001','测试','2026-01-02T03:04:05+00:00',0,'',0,0),(2,0,'10002','待发送','2026-01-02T03:04:05+00:00',1,'[sent]',0,1),(3,1,'10003','call','2026-01-02T03:04:05+00:00',0,'',0,0);
INSERT INTO contacts VALUES(1,'10001','联系人');`)
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	count, err := s.ImportV3(ctx, source, "fixture-profile-01")
	if err != nil || count != 2 {
		t.Fatal(count, err)
	}
	count, err = s.ImportV3(ctx, source, "fixture-profile-01")
	if err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err = s.ClaimNext(ctx, "new"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("imported history was queued", err)
	}
	page, err := s.Messages(ctx, 0, 10)
	if err != nil || len(page) != 2 || page[0].State != "unknown" || !page[1].Unread {
		t.Fatal(page, err)
	}
	after, err := os.ReadFile(source)
	if err != nil || string(before) != string(after) {
		t.Fatal("source modified", err)
	}
}

func TestDurableReportsRequireEveryPart(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, DBPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.Enqueue(ctx, "fixture-report-01", "+1234567890", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimNext(ctx, "gen1"); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, "gen1", id, Outcome{State: "submitted", Parts: 2, Accepted: 2, References: []int{7, 8}}); err != nil {
		t.Fatal(err)
	}
	p := sms.ReceivedPDU{Type: sms.PDUTypeStatusReport, Recipient: "+1234567890", HasMessageRef: true, MessageRef: 7, HasStatus: true, Timestamp: time.Now(), Raw: "fixture"}
	if err = s.ApplyReport(ctx, "gen1", p); err != nil {
		t.Fatal(err)
	}
	p.MessageRef = 8
	if err = s.ApplyReport(ctx, "other", p); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.Messages(ctx, 0, 1); err != nil || rows[0].State != "submitted" {
		t.Fatal(rows, err)
	}
	if err = s.ApplyReport(ctx, "gen1", p); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.Messages(ctx, 0, 1); err != nil || rows[0].State != "delivered" {
		t.Fatal(rows, err)
	}
}

func TestRefuseForeignAndCorruptDatabases(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	if err := os.WriteFile(path, []byte("this is not a database"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("corrupt database accepted")
	}
	path = DBPath(t)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Exec(`CREATE TABLE messages(original TEXT)`)
	_ = d.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Open(ctx, path); err == nil {
		t.Fatal("foreign DB migrated in place")
	}
}
