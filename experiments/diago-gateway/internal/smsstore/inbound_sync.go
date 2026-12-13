//go:build linux || darwin

package smsstore

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
)

const schemaV4InboundSync = `
CREATE TABLE inbound_sync (
 profile TEXT PRIMARY KEY,
 epoch INTEGER NOT NULL CHECK(epoch > 0),
 needs_scan INTEGER NOT NULL CHECK(needs_scan IN (0,1)),
 after_job INTEGER NOT NULL CHECK(after_job >= 0)
);
INSERT INTO schema_migrations VALUES(4);
PRAGMA user_version=4;`

func validInboundProfile(profile string) bool {
	b, e := hex.DecodeString(profile)
	return e == nil && len(b) == 32 && profile == strings.ToLower(profile)
}

// PrepareInboundSync explicitly upgrades this database to v4. It is not called
// from Open: production must first take and verify a compatible backup. A v3
// executable cannot open v4. No modem operation is performed here.
func (s *Store) PrepareInboundSync(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 3:
		if _, err = tx.ExecContext(ctx, schemaV4InboundSync); err != nil {
			return err
		}
	case 4:
	default:
		return errors.New("inbound sync requires schema v3 or v4")
	}
	return tx.Commit()
}

// MarkInboundGap invalidates any prior scan and returns a new monotonic epoch.
// The job watermark prevents an old completed scan from clearing a new gap.
// Call before a generation is published or when SMS observation becomes unsafe.
func (s *Store) MarkInboundGap(ctx context.Context, profile string) (int64, error) {
	if !validInboundProfile(profile) {
		return 0, errors.New("invalid inbound profile")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO inbound_sync(profile,epoch,needs_scan,after_job) VALUES(?,1,1,(SELECT COALESCE(max(id),0) FROM history_jobs))
 ON CONFLICT(profile) DO UPDATE SET epoch=inbound_sync.epoch+1,needs_scan=1,after_job=excluded.after_job`, profile)
	if err != nil {
		return 0, err
	}
	var epoch int64
	if err = tx.QueryRowContext(ctx, `SELECT epoch FROM inbound_sync WHERE profile=?`, profile).Scan(&epoch); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	s.revision.Add(1)
	return epoch, nil
}

// InboundSyncState returns conservative needs-scan for a missing profile row.
func (s *Store) InboundSyncState(ctx context.Context, profile string) (needsScan bool, epoch int64, err error) {
	if !validInboundProfile(profile) {
		return true, 0, errors.New("invalid inbound profile")
	}
	var needs int
	err = s.db.QueryRowContext(ctx, `SELECT needs_scan,epoch FROM inbound_sync WHERE profile=?`, profile).Scan(&needs, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return true, 0, nil
	}
	if err != nil {
		return true, 0, err
	}
	return needs != 0, epoch, nil
}

// InboundEpochMatches verifies that profile is still in the active scan epoch.
func (s *Store) InboundEpochMatches(ctx context.Context, profile string, epoch int64) error {
	if !validInboundProfile(profile) || epoch < 1 {
		return ErrConflict
	}
	var ok int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM inbound_sync WHERE profile=? AND epoch=? AND needs_scan=1`, profile, epoch).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	return err
}

// CompleteInboundScan can clear only the exact epoch and a newer, complete,
// generation-bound SM scan. The caller must also ensure all notifications
// through the scan boundary are durably handled before invoking this method.
func (s *Store) CompleteInboundScan(ctx context.Context, profile string, epoch, job int64, generation string) error {
	if !validInboundProfile(profile) || epoch < 1 || job < 1 || len(generation) < 1 || len(generation) > 128 {
		return errors.New("invalid inbound scan completion")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE inbound_sync SET needs_scan=0 WHERE profile=? AND epoch=? AND needs_scan=1 AND ? > after_job AND EXISTS
 (SELECT 1 FROM history_jobs WHERE id=? AND profile=? AND storage='SM' AND generation=? AND state='complete')`, profile, epoch, job, job, profile, generation)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	s.revision.Add(1)
	return nil
}
