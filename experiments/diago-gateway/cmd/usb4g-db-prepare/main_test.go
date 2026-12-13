package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func TestPrepareBackupBeforeUpgradeAndNoStartupRecovery(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "gateway.db")
	backup := filepath.Join(dir, "backup.db")
	ctx := context.Background()
	s, err := smsstore.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enqueue(ctx, "synthetic-test-key", "10001", "synthetic"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimNext(ctx, "synthetic-generation"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err = run([]string{"-database", db, "-backup", backup}, &output); err == nil {
		t.Fatal("missing confirmation accepted")
	}
	if err = run([]string{"-database", db, "-backup", backup, "-confirm-offline-v4"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "backup_integrity=ok") || !strings.Contains(output.String(), "schema=4") {
		t.Fatal("missing status")
	}
	for _, tc := range []struct {
		path    string
		version int
	}{{db, 4}, {backup, 3}} {
		q, e := sql.Open("sqlite", "file:"+tc.path+"?mode=ro")
		if e != nil {
			t.Fatal(e)
		}
		var version int
		var state string
		if e = q.QueryRow(`PRAGMA user_version`).Scan(&version); e != nil || version != tc.version {
			t.Fatal(version, e)
		}
		if e = q.QueryRow(`SELECT state FROM outbox LIMIT 1`).Scan(&state); e != nil || state != "sending" {
			t.Fatal("backup/upgrade ran startup recovery", e)
		}
		q.Close()
	}
	if err = run([]string{"-database", db, "-backup", filepath.Join(dir, "next.db"), "-confirm-offline-v4"}, &output); err == nil {
		t.Fatal("v4 source accepted")
	}
}
func TestPrepareRejectsMissingAndExistingBackup(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "missing.db")
	backup := filepath.Join(dir, "backup.db")
	if err := run([]string{"-database", db, "-backup", backup, "-confirm-offline-v4"}, &bytes.Buffer{}); err == nil {
		t.Fatal("missing db accepted")
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("created fallback db")
	}
	s, err := smsstore.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err = run([]string{"-database", db, "-backup", backup, "-confirm-offline-v4"}, &bytes.Buffer{}); err == nil {
		t.Fatal("running database accepted")
	}
	if _, err = os.Stat(backup); !os.IsNotExist(err) {
		t.Fatal("backup made while locked")
	}
	s.Close()
	if err = os.WriteFile(backup, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = run([]string{"-database", db, "-backup", backup, "-confirm-offline-v4"}, &bytes.Buffer{}); err == nil {
		t.Fatal("existing backup overwritten")
	}
	b, err := os.ReadFile(backup)
	if err != nil || string(b) != "keep" {
		t.Fatal("backup changed", err)
	}
	q, err := sql.Open("sqlite", "file:"+db+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	var v int
	if err = q.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 3 {
		t.Fatal("upgraded without backup", v, err)
	}
}
