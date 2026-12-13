//go:build linux || darwin

package smsstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

// BeginHistory starts an incomplete-by-default observation. profile must be
// an opaque stable profile identifier; never an IMSI or phone number.
// This API performs no modem I/O and is not authorization to read a SIM.
func (s *Store) BeginHistory(ctx context.Context, profile, storage, generation string) (int64, error) {
	raw, err := hex.DecodeString(profile)
	if err != nil || len(raw) != 32 || profile != strings.ToLower(profile) || (storage != "SM" && storage != "ME") || len(generation) < 1 || len(generation) > 128 {
		return 0, errors.New("invalid history identity")
	}
	r, err := s.db.ExecContext(ctx, `INSERT INTO history_jobs(profile,storage,generation,state,started_ms) VALUES(?,?,?,'running',?)`, profile, storage, generation, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// FinishHistory records successful completion of a full scan and processing.
// An interrupted scan is left running and becomes incomplete on reopen.
func (s *Store) FinishHistory(ctx context.Context, job int64, generation string) error {
	r, err := s.db.ExecContext(ctx, `UPDATE history_jobs SET state='complete' WHERE id=? AND generation=? AND state='running'`, job, generation)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

// HasHistoryRecord checks exact position and PDU fingerprint without exposing PDU.
func (s *Store) HasHistoryRecord(ctx context.Context, profile, storage string, slot int, raw string) (bool, error) {
	wire, err := hex.DecodeString(raw)
	if err != nil {
		return false, errors.New("invalid history PDU")
	}
	sum := sha256.Sum256(wire)
	var exists int
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM history_records WHERE profile=? AND storage=? AND slot=? AND fingerprint=?)`, profile, storage, slot, hex.EncodeToString(sum[:])).Scan(&exists)
	return exists != 0, err
}

// RecordHistory atomically stores raw PDU, position observation, and checkpoint.
// Repeated bytes at different positions are separate records. An identical PDU
// observed again at the same position is treated as the same observation but
// cannot prove it is the same physical message after an unobserved replacement.
// No result from this API permits deletion.
func (s *Store) RecordHistory(ctx context.Context, job int64, generation string, record sms.HistoryRecord) error {
	if job <= 0 || record.Index < 0 || record.Index > 65535 || record.Status < 0 || record.Status > 4 || len(record.Raw) > 1024 {
		return errors.New("invalid history record")
	}
	wire, err := hex.DecodeString(record.Raw)
	if err != nil || len(wire) == 0 {
		return errors.New("invalid history PDU framing")
	}
	pdu := strings.ToUpper(record.Raw)
	digest := sha256.Sum256(wire)
	fingerprint := hex.EncodeToString(digest[:])
	state := "decoded"
	if _, err = sms.ParsePDU(pdu); err != nil {
		state = "decode_error"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var profile, storage string
	if err = tx.QueryRowContext(ctx, `SELECT profile,storage FROM history_jobs WHERE id=? AND generation=? AND state='running'`, job, generation).Scan(&profile, &storage); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		return err
	}
	now := time.Now().UnixMilli()
	_, err = tx.ExecContext(ctx, `INSERT INTO history_records(profile,storage,slot,fingerprint,raw_pdu,modem_status,decode_state,first_seen_ms,last_seen_ms)
 VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(profile,storage,slot,fingerprint) DO UPDATE SET last_seen_ms=excluded.last_seen_ms`, profile, storage, record.Index, fingerprint, pdu, record.Status, state, now, now)
	if err != nil {
		return err
	}
	var recordID int64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM history_records WHERE profile=? AND storage=? AND slot=? AND fingerprint=?`, profile, storage, record.Index, fingerprint).Scan(&recordID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO history_observations(job_id,slot,record_id,observed_ms) VALUES(?,?,?,?) ON CONFLICT(job_id,slot) DO NOTHING`, job, record.Index, recordID, now)
	if err != nil {
		return err
	}
	var observed int64
	if err = tx.QueryRowContext(ctx, `SELECT record_id FROM history_observations WHERE job_id=? AND slot=?`, job, record.Index).Scan(&observed); err != nil {
		return err
	}
	if observed != recordID {
		return ErrConflict
	}
	_, err = tx.ExecContext(ctx, `UPDATE history_jobs SET checkpoint_index=?, records=(SELECT count(*) FROM history_observations WHERE job_id=?) WHERE id=?`, record.Index, job, job)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.revision.Add(1)
	return nil
}
