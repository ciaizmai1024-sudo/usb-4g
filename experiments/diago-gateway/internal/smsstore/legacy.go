//go:build linux || darwin

package smsstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// ImportV3 reads an offline SQLite backup of the SMSATBOX v4.1.0 DB. Imported
// history does not enter the outbound queue even if the legacy status was queued.
// profile identifies a backup lineage (not a device generation); reuse it for
// repeats of the same source, and never use it for two independent databases.
func (s *Store) ImportV3(ctx context.Context, path, profile string) (int64, error) {
	if !filepath.IsAbs(path) || !keyPattern.MatchString(profile) {
		return 0, errors.New("legacy backup requires an absolute path and stable 16–100 character profile")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("legacy backup must be a regular file")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			return 0, errors.New("use an offline, self-contained SQLite backup without sidecars")
		}
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	legacy, err := sql.Open("sqlite", u.String())
	if err != nil {
		return 0, err
	}
	defer legacy.Close()
	legacy.SetMaxOpenConns(1)
	var version int
	if err = legacy.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return 0, err
	}
	if version != 3 {
		return 0, errors.New("only verified SMSATBOX schema version 3 is supported")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := legacy.QueryContext(ctx, `SELECT id,number,content,occurred_at,is_read,COALESCE(raw,''),slot_id,send_status FROM messages WHERE kind=0 ORDER BY id`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var count int64
	for rows.Next() {
		var id, slot, read, send int64
		var number, body, stamp, raw string
		if err = rows.Scan(&id, &number, &body, &stamp, &read, &raw, &slot, &send); err != nil {
			return 0, err
		}
		occurred, e := time.Parse(time.RFC3339Nano, stamp)
		if e != nil {
			return 0, errors.New("invalid legacy SMS timestamp")
		}
		direction, state := "in", ""
		if raw == "[sent]" || send != 0 {
			direction = "out"
			switch send {
			case 0, 3:
				state = "submitted"
			case 4:
				state = "failed"
			case 5:
				state = "delivered"
			default:
				state = "unknown"
			}
		}
		key := fmt.Sprintf("legacy:%s:%d", profile, id)
		scope := fmt.Sprintf("legacy:%s:%d", profile, slot)
		res, e := tx.ExecContext(ctx, `INSERT INTO messages(direction,peer,body,raw_pdu,source,created_ms,event_ms,unread,dedup,legacy_state)
 VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(dedup) DO NOTHING`, direction, number, body, raw, scope, time.Now().UnixMilli(), occurred.UnixMilli(), direction == "in" && read == 0, key, state)
		if e != nil {
			return 0, e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return 0, e
		}
		count += n
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	if err = rows.Close(); err != nil {
		return 0, err
	}
	entries, err := legacy.QueryContext(ctx, `SELECT number,name FROM contacts ORDER BY id`)
	if err != nil {
		return 0, err
	}
	defer entries.Close()
	for entries.Next() {
		var peer, label string
		if err = entries.Scan(&peer, &label); err != nil {
			return 0, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO contacts(peer,label) VALUES(?,?) ON CONFLICT DO NOTHING`, peer, label); err != nil {
			return 0, err
		}
	}
	if err = entries.Err(); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	if count > 0 {
		s.revision.Add(1)
	}
	return count, nil
}
