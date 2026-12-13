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

// InterruptHistory marks an unfinished job incomplete without replaying it.
func (s *Store) InterruptHistory(ctx context.Context, job int64, generation string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE history_jobs SET state='incomplete' WHERE id=? AND generation=? AND state='running'`, job, generation)
	return err
}

// MarkHistoryDecoded updates the decode state only after raw bytes were committed.
func (s *Store) MarkHistoryDecoded(ctx context.Context, profile, storage string, slot int, raw string) error {
	fingerprint, _, err := historyFingerprint(raw)
	if err != nil {
		return err
	}
	r, err := s.db.ExecContext(ctx, `UPDATE history_records SET decode_state='decoded' WHERE profile=? AND storage=? AND slot=? AND fingerprint=?`, profile, storage, slot, fingerprint)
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
	fingerprint, _, err := historyFingerprint(raw)
	if err != nil {
		return false, err
	}
	var exists int
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM history_records WHERE profile=? AND storage=? AND slot=? AND fingerprint=?)`, profile, storage, slot, fingerprint).Scan(&exists)
	return exists != 0, err
}

// RecordHistory atomically stores raw PDU, position observation, and checkpoint.
// Repeated bytes at different positions are separate records. An identical PDU
// observed again at the same position is treated as the same observation but
// cannot prove it is the same physical message after an unobserved replacement.
// No result from this API permits deletion.
func (s *Store) RecordHistory(ctx context.Context, job int64, generation string, record sms.HistoryRecord) error {
	return s.recordHistory(ctx, job, generation, record, true, 0)
}

// RecordHistoryRaw commits a complete raw response record before any decoding.
func (s *Store) RecordHistoryRaw(ctx context.Context, job int64, generation string, record sms.HistoryRecord) error {
	return s.recordHistory(ctx, job, generation, record, false, 0)
}

// RecordHistoryRawFenced serializes the epoch check and raw observation in a
// single SQLite write transaction. It is not a replacement for generation
// publication fencing or for fencing subsequent decoded-message writes.
func (s *Store) RecordHistoryRawFenced(ctx context.Context, job int64, generation string, epoch int64, record sms.HistoryRecord) error {
	if epoch <= 0 {
		return ErrConflict
	}
	return s.recordHistory(ctx, job, generation, record, false, epoch)
}

// RecordInboundRaw preserves a single stored-message observation before decode.
// It shares the history identity so a later scan does not duplicate the same
// slot and PDU. It does not imply that the modem transaction completed, nor
// does it authorize deleting the message or mark a full scan complete.
func (s *Store) RecordInboundRaw(ctx context.Context, profile, storage string, record sms.HistoryRecord) error {
	profileBytes, err := hex.DecodeString(profile)
	if err != nil || len(profileBytes) != 32 || profile != strings.ToLower(profile) || (storage != "SM" && storage != "ME") || record.Index < 0 || record.Index > 65535 || record.Status < 0 || record.Status > 4 {
		return errors.New("invalid inbound observation")
	}
	fingerprint, raw, err := historyFingerprint(record.Raw)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	_, err = s.db.ExecContext(ctx, `INSERT INTO history_records(profile,storage,slot,fingerprint,raw_pdu,modem_status,decode_state,first_seen_ms,last_seen_ms)
 VALUES(?,?,?,?,?,?,'decode_error',?,?) ON CONFLICT(profile,storage,slot,fingerprint) DO UPDATE SET last_seen_ms=excluded.last_seen_ms`,
		profile, storage, record.Index, fingerprint, raw, record.Status, now, now)
	if err != nil {
		return err
	}
	s.revision.Add(1)
	return nil
}

func historyFingerprint(raw string) (string, string, error) {
	if raw == "" || len(raw) > 1024 {
		return "", "", errors.New("invalid history PDU size")
	}
	wire, err := hex.DecodeString(raw)
	canonical := strings.ToUpper(raw)
	if err != nil {
		wire = append([]byte("invalid-hex\x00"), []byte(raw)...)
		canonical = raw
	}
	sum := sha256.Sum256(wire)
	return hex.EncodeToString(sum[:]), canonical, nil
}

func (s *Store) recordHistory(ctx context.Context, job int64, generation string, record sms.HistoryRecord, decode bool, epoch int64) error {
	if job <= 0 || record.Index < 0 || record.Index > 65535 || record.Status < 0 || record.Status > 4 || len(record.Raw) > 1024 {
		return errors.New("invalid history record")
	}
	fingerprint, pdu, err := historyFingerprint(record.Raw)
	if err != nil {
		return err
	}
	state := "decode_error"
	if decode {
		if _, e := sms.ParsePDU(pdu); e == nil {
			state = "decoded"
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if epoch != 0 {
		// This conditional write obtains the SQLite writer lock before any
		// observation is read or written, serializing against MarkInboundGap.
		r, e := tx.ExecContext(ctx, `UPDATE inbound_sync SET epoch=epoch WHERE epoch=? AND needs_scan=1 AND profile=(SELECT profile FROM history_jobs WHERE id=? AND generation=? AND state='running')`, epoch, job, generation)
		if e != nil {
			return e
		}
		n, e := r.RowsAffected()
		if e != nil {
			return e
		}
		if n != 1 {
			return ErrConflict
		}
	}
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
