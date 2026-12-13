//go:build linux || darwin

package gatewayapp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"example.com/usb4g/diago-gateway/internal/config"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func TestHistoryImportCreatesOnlineBackupAndReport(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "backups"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db, err := smsstore.Open(ctx, filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.EnableWAL(ctx); err != nil {
		t.Fatal(err)
	}
	const pdu = "00000A9121436587090008421020304050230463A56536"
	h := &atbroker.Hub{Store: db}
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{pdu}})
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx, m, true, atbroker.DialPolicy{}) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(3 * time.Second)
	for h.ReadyGeneration() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if h.ReadyGeneration() == "" {
		t.Fatal("broker not ready")
	}
	raw, err := importAndBackup(ctx, h, db, &config.Config{DatabasePath: filepath.Join(dir, "sms.db"), HistoryProfile: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	result := raw.(atbroker.HistoryImportResult)
	if result.Records != 1 || result.NewRecords != 1 || result.BackupStatus != "complete" || result.ReportStatus != "complete" || len(result.BackupSHA256) != 64 {
		t.Fatal("incomplete report", result)
	}
	backup, err := smsstore.Open(ctx, result.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	if err = backup.Check(ctx); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "backups", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatal("missing report", err)
	}
	info, err := os.Stat(files[0])
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("report permissions", err)
	}
}
