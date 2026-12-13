//go:build linux

package atbroker

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

const streamingPDU = "00000A9121436587090008421020304050230463A56536"

func TestStreamingHistoryCrashRecovery(t *testing.T) {
	if path := os.Getenv("USB4G_STREAM_TEST_CHILD_DB"); path != "" {
		store, err := smsstore.Open(context.Background(), path)
		if err != nil {
			os.Exit(2)
		}
		if store.EnableWAL(context.Background()) != nil {
			os.Exit(3)
		}
		pdus := make([]string, 50)
		for i := range pdus {
			pdus[i] = streamingPDU
		}
		hold := make(chan struct{})
		m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: pdus, CMGLPauseAfter: 20, CMGLPause: hold})
		h := &Hub{Store: store}
		ctx, _ := startHub(t, h, m, false)
		eventually(t, func() bool { return h.ReadyGeneration() != "" })
		go func() { _, _ = h.ImportHistory(ctx, strings.Repeat("a", 64), true) }()
		eventually(t, func() bool {
			rows, e := store.Messages(context.Background(), 0, 100)
			return e == nil && len(rows) == 20
		})
		os.Exit(0)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sms.db")
	child := exec.Command(os.Args[0], "-test.run=^TestStreamingHistoryCrashRecovery$")
	child.Env = append(os.Environ(), "USB4G_STREAM_TEST_CHILD_DB="+path)
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("child failed: %v %s", err, out)
	}
	store, err := smsstore.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err := store.Messages(context.Background(), 0, 100)
	if err != nil || len(rows) != 20 {
		t.Fatal("crash lost committed messages", len(rows), err)
	}
	q, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	var state string
	var count int
	if err = q.QueryRow(`SELECT state,records FROM history_jobs`).Scan(&state, &count); err != nil || state != "incomplete" || count != 20 {
		t.Fatal("crash recovery state", state, count, err)
	}
}

func TestStreamingHistoryDisconnectAfter20PersistsWAL(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sms.db")
	store, err := smsstore.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.EnableWAL(context.Background()); err != nil {
		t.Fatal(err)
	}
	pdus := make([]string, 50)
	for i := range pdus {
		pdus[i] = streamingPDU
	}
	hold := make(chan struct{})
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: pdus, CMGLPauseAfter: 20, CMGLPause: hold})
	h := &Hub{Store: store}
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	type outcome struct {
		r   HistoryImportResult
		err error
	}
	result := make(chan outcome, 1)
	go func() { r, e := h.ImportHistory(ctx, strings.Repeat("a", 64), true); result <- outcome{r, e} }()
	eventually(t, func() bool {
		rows, e := store.Messages(context.Background(), 0, 100)
		return e == nil && len(rows) == 20
	})
	// Read through a second SQLite connection before disconnect: data is committed,
	// not merely held in the command goroutine or an uncommitted transaction.
	verify, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = verify.QueryRow(`SELECT count(*) FROM history_records`).Scan(&count); err != nil || count != 20 {
		t.Fatal("records not committed before disconnect", count, err)
	}
	verify.Close()
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("session did not end")
	}
	out := <-result
	if out.err == nil || out.r.Records != 20 {
		t.Fatal("disconnect incorrectly completed", out.r.Records, out.err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = smsstore.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err := store.Messages(context.Background(), 0, 100)
	if err != nil || len(rows) != 20 {
		t.Fatal("records lost on reopen", len(rows), err)
	}
	verify, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer verify.Close()
	var state string
	if err = verify.QueryRow(`SELECT state FROM history_jobs WHERE id=?`, out.r.Job).Scan(&state); err != nil || state != "incomplete" {
		t.Fatal("job not incomplete", state, err)
	}
}

func TestStreamingHistoryWriteFailureKeepsPriorRecords(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sms.db")
	store, err := smsstore.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	external, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer external.Close()
	if _, err = external.Exec(`CREATE TRIGGER fail_21 BEFORE INSERT ON history_records WHEN NEW.slot=21 BEGIN SELECT RAISE(ABORT,'synthetic error'); END`); err != nil {
		t.Fatal(err)
	}
	pdus := make([]string, 50)
	for i := range pdus {
		pdus[i] = streamingPDU
	}
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: pdus})
	h := &Hub{Store: store}
	ctx, _ := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	result, err := h.ImportHistory(ctx, strings.Repeat("c", 64), true)
	if err == nil || result.Records != 20 || result.FailureReason != "persistence_failed" {
		t.Fatal("write failure misreported", result.Records, err)
	}
	var count int
	var state string
	if err = external.QueryRow(`SELECT count(*) FROM history_records`).Scan(&count); err != nil || count != 20 {
		t.Fatal("prior records lost", count, err)
	}
	if err = external.QueryRow(`SELECT state FROM history_jobs WHERE id=?`, result.Job).Scan(&state); err != nil || state != "incomplete" {
		t.Fatal("job not incomplete", state, err)
	}
}

func TestStreamingHistoryCommitsRawBeforeDecoding(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sms.db")
	store, err := smsstore.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	q, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if _, err = q.Exec(`CREATE TRIGGER fail_decode BEFORE UPDATE OF decode_state ON history_records BEGIN SELECT RAISE(ABORT,'synthetic error'); END`); err != nil {
		t.Fatal(err)
	}
	h := &Hub{Store: store}
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{streamingPDU}})
	ctx, _ := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	result, err := h.ImportHistory(ctx, strings.Repeat("f", 64), true)
	if err == nil || result.Records != 1 {
		t.Fatal("decode write failure was hidden", err)
	}
	var state string
	var count int
	if err = q.QueryRow(`SELECT count(*) FROM history_records WHERE slot=1 AND raw_pdu=?`, streamingPDU).Scan(&count); err != nil || count != 1 {
		t.Fatal("raw record not committed", err)
	}
	if err = q.QueryRow(`SELECT state FROM history_jobs WHERE id=?`, result.Job).Scan(&state); err != nil || state != "incomplete" {
		t.Fatal("job should be incomplete", state, err)
	}
}

func TestStreamingHistoryMalformedRecordDoesNotStopBatch(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sms.db")
	store, err := smsstore.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	pdus := make([]string, 22)
	for i := range pdus {
		pdus[i] = streamingPDU
	}
	pdus[20] = "NOTHEX"
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: pdus})
	h := &Hub{Store: store}
	ctx, _ := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	result, err := h.ImportHistory(ctx, strings.Repeat("d", 64), true)
	if err != nil || result.Records != 22 || result.DecodeFailed != 1 || result.SavedMessages != 21 {
		t.Fatal("malformed batch", result, err)
	}
	q, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	var raw, state string
	if err = q.QueryRow(`SELECT raw_pdu,decode_state FROM history_records WHERE slot=21`).Scan(&raw, &state); err != nil || raw != "NOTHEX" || state != "decode_error" {
		t.Fatal("malformed record lost", err)
	}
}

func TestStreamingHistorySchedulerExclusion(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	hold := make(chan struct{})
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{streamingPDU, streamingPDU}, CMGLPauseAfter: 1, CMGLPause: hold})
	h := &Hub{Store: store}
	ctx, _ := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	imported := make(chan error, 1)
	go func() { _, err := h.ImportHistory(ctx, strings.Repeat("e", 64), true); imported <- err }()
	eventually(t, func() bool { rows, e := store.Messages(context.Background(), 0, 10); return e == nil && len(rows) == 1 })
	s := h.session("")
	high, err := s.queue.enqueue(ctx, true, func(ctx context.Context) error { _, err := s.engine.Exchange(ctx, "AT+CLCC"); return err })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-high.done:
		t.Fatal("high priority transaction interleaved")
	case <-time.After(50 * time.Millisecond):
	}
	close(hold)
	if err = <-imported; err != nil {
		t.Fatal(err)
	}
	if err = <-high.done; err != nil {
		t.Fatal(err)
	}
	cmds := m.Commands()
	if len(cmds) < 2 || cmds[len(cmds)-2] != "AT+CMGL=4" || cmds[len(cmds)-1] != "AT+CLCC" {
		t.Fatal("command ordering wrong")
	}
}

func TestStreamingHistoryMissingFinalAndDecodeFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sms.db")
	store, err := smsstore.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{streamingPDU, "NOTHEX", streamingPDU}, CMGLDropFinal: true})
	h := &Hub{Store: store}
	ctx, _ := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	q, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	out, err := h.ImportHistory(q, strings.Repeat("b", 64), true)
	if err == nil || out.Records != 3 || out.DecodeFailed != 1 {
		t.Fatal("missing final result", out, err)
	}
	verify, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer verify.Close()
	var count int
	var state string
	if err = verify.QueryRow(`SELECT count(*) FROM history_records WHERE decode_state='decode_error' AND raw_pdu='NOTHEX'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("malformed raw not stored", count, err)
	}
	if err = verify.QueryRow(`SELECT state FROM history_jobs WHERE id=?`, out.Job).Scan(&state); err != nil || state != "incomplete" {
		t.Fatal("missing final job state", state, err)
	}
}
