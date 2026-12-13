//go:build linux || darwin

package smsstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"example.com/usb4g/diago-gateway/internal/sms"
)

func TestMigrateV1PreservesExistingData(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(schema + `; PRAGMA application_id=1429489491; PRAGMA user_version=1; INSERT INTO contacts(peer,label) VALUES('10001','fixture')`); err != nil {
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
	var version int
	var label string
	if err = s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 2 {
		t.Fatal(version, err)
	}
	if err = s.db.QueryRow(`SELECT label FROM contacts WHERE peer='10001'`).Scan(&label); err != nil || label != "fixture" {
		t.Fatal(label, err)
	}
}

func TestHistoryWALBackupRestoresRawRecords(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mode string
	if err = s.db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatal(mode, err)
	}
	job, err := s.BeginHistory(ctx, strings.Repeat("b", 64), "SM", "synthetic-generation")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordHistory(ctx, job, "synthetic-generation", sms.HistoryRecord{Index: 4, Raw: "FFFFFFFFFFFF"}); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(filepath.Dir(path), "wal-backup.db")
	sum, err := s.OnlineBackup(ctx, dest)
	if err != nil || len(sum) != 64 {
		t.Fatal("online backup", err)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(raw)
	if fmt.Sprintf("%x", hash) != sum {
		t.Fatal("incorrect backup SHA-256")
	}
	again, err := os.ReadFile(dest)
	if err != nil || sha256.Sum256(again) != hash {
		t.Fatal("backup checksum mismatch", err)
	}
	corrupt := filepath.Join(filepath.Dir(path), "corrupt.db")
	raw[0] ^= 0xff
	if err = os.WriteFile(corrupt, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open(ctx, corrupt); err == nil {
		bad.Close()
		t.Fatal("corrupt backup accepted")
	}
	restored, err := Open(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	var pdu string
	if err = restored.db.QueryRow(`SELECT raw_pdu FROM history_records WHERE slot=4`).Scan(&pdu); err != nil || pdu != "FFFFFFFFFFFF" {
		t.Fatal("backup data mismatch", err)
	}
	if err = restored.Check(ctx); err != nil {
		t.Fatal(err)
	}
	restored.Close()
}

func TestHistoryLedgerAtomicResumeAndBackup(t *testing.T) {
	ctx := context.Background()
	path := DBPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	const pdu = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	profile := strings.Repeat("a", 64)
	job, err := s.BeginHistory(ctx, profile, "SM", "generation-a")
	if err != nil {
		t.Fatal(err)
	}
	rec := sms.HistoryRecord{Index: 1, Status: 0, Raw: pdu}
	if err = s.RecordHistory(ctx, job, "generation-a", rec); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordHistory(ctx, job, "generation-a", rec); err != nil {
		t.Fatal(err)
	}
	rec.Index = 2
	if err = s.RecordHistory(ctx, job, "generation-a", rec); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow(`SELECT count(*) FROM history_records`).Scan(&count); err != nil || count != 2 {
		t.Fatal("same PDU at distinct locations collapsed", count, err)
	}
	_, err = s.db.Exec(`CREATE TRIGGER fail_checkpoint BEFORE UPDATE ON history_jobs BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	rec.Index = 3
	rec.Raw = "FFFFFFFFFFFF"
	if err = s.RecordHistory(ctx, job, "generation-a", rec); err == nil {
		t.Fatal("write failure accepted")
	}
	if err = s.db.QueryRow(`SELECT count(*) FROM history_records`).Scan(&count); err != nil || count != 2 {
		t.Fatal("rollback failed", count, err)
	}
	if _, err = s.db.Exec(`DROP TRIGGER fail_checkpoint`); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordHistory(ctx, job, "other-generation", rec); !errors.Is(err, ErrConflict) {
		t.Fatal("generation not pinned", err)
	}
	if err = s.RecordHistory(ctx, job, "generation-a", rec); err != nil {
		t.Fatal(err)
	}
	var decode string
	if err = s.db.QueryRow(`SELECT decode_state FROM history_records WHERE slot=3`).Scan(&decode); err != nil || decode != "decode_error" {
		t.Fatal(decode, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.RecordHistory(ctx, job, "generation-a", rec); !errors.Is(err, ErrConflict) {
		t.Fatal("old job resumed without verification", err)
	}
	next, err := s.BeginHistory(ctx, profile, "SM", "generation-b")
	if err != nil {
		t.Fatal(err)
	}
	rec.Index = 1
	rec.Raw = "FFFFFFFFFFFF"
	if err = s.RecordHistory(ctx, next, "generation-b", rec); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT count(*) FROM history_records WHERE slot=1`).Scan(&count); err != nil || count != 2 {
		t.Fatal("reused index lost version", count, err)
	}
	backup := filepath.Join(filepath.Dir(path), "snapshot.db")
	if err = s.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(ctx, backup)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if err = recovered.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err = recovered.db.QueryRow(`SELECT count(*) FROM history_records`).Scan(&count); err != nil || count != 4 {
		t.Fatal("backup missing history", count, err)
	}
	var checkpoint sql.NullInt64
	if err = recovered.db.QueryRow(`SELECT checkpoint_index FROM history_jobs WHERE id=?`, next).Scan(&checkpoint); err != nil || !checkpoint.Valid || checkpoint.Int64 != 1 {
		t.Fatal("missing checkpoint", err)
	}
}
