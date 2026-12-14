//go:build linux || darwin

// Package smsstore owns the private SQLite database. No method opens an AT channel.
package smsstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

var ErrConflict = errors.New("SMS state or idempotency conflict")

const applicationID = 0x55344753 // U4GS

const schema = `
CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY);
CREATE TABLE messages (
 id INTEGER PRIMARY KEY, direction TEXT NOT NULL CHECK(direction IN ('in','out')),
 peer TEXT NOT NULL, body TEXT NOT NULL, raw_pdu TEXT NOT NULL DEFAULT '', encoding TEXT NOT NULL DEFAULT '',
 source TEXT NOT NULL, created_ms INTEGER NOT NULL, event_ms INTEGER NOT NULL,
 unread INTEGER NOT NULL DEFAULT 0 CHECK(unread IN (0,1)), dedup TEXT UNIQUE, legacy_state TEXT NOT NULL DEFAULT ''
);
CREATE INDEX messages_peer_id ON messages(peer,id DESC);
CREATE TABLE outbox (
 message_id INTEGER PRIMARY KEY REFERENCES messages(id), idem TEXT NOT NULL UNIQUE,
 request_hash TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('queued','sending','submitted','delivered','failed','unknown')),
 updated_ms INTEGER NOT NULL, generation TEXT NOT NULL DEFAULT '', parts INTEGER NOT NULL DEFAULT 0,
 accepted INTEGER NOT NULL DEFAULT 0, refs TEXT NOT NULL DEFAULT '[]', provisional INTEGER
);
CREATE INDEX outbox_state_id ON outbox(state,message_id);
CREATE TABLE assemblies (
 id INTEGER PRIMARY KEY, group_key TEXT NOT NULL, first_ms INTEGER NOT NULL,
 completed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX assemblies_group ON assemblies(group_key,completed,first_ms);
CREATE TABLE sms_segments (
 fingerprint TEXT PRIMARY KEY, assembly INTEGER NOT NULL REFERENCES assemblies(id),
 seq INTEGER NOT NULL, pdu TEXT NOT NULL, UNIQUE(assembly,seq)
);
CREATE TABLE delivery_reports (
 message_id INTEGER NOT NULL REFERENCES messages(id), mr INTEGER NOT NULL, pdu TEXT NOT NULL, received_ms INTEGER NOT NULL,
 PRIMARY KEY(message_id,mr)
);
CREATE TABLE contacts (peer TEXT PRIMARY KEY, label TEXT NOT NULL);
INSERT INTO schema_migrations VALUES (1);`

const schemaV2 = `
CREATE TABLE history_jobs (
 id INTEGER PRIMARY KEY, profile TEXT NOT NULL, storage TEXT NOT NULL CHECK(storage IN ('SM','ME')),
 generation TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('running','incomplete','complete')),
 started_ms INTEGER NOT NULL, checkpoint_index INTEGER, records INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE history_records (
 id INTEGER PRIMARY KEY, profile TEXT NOT NULL, storage TEXT NOT NULL CHECK(storage IN ('SM','ME')),
 slot INTEGER NOT NULL, fingerprint TEXT NOT NULL, raw_pdu TEXT NOT NULL,
 modem_status INTEGER NOT NULL, decode_state TEXT NOT NULL CHECK(decode_state IN ('decoded','decode_error')),
 first_seen_ms INTEGER NOT NULL, last_seen_ms INTEGER NOT NULL,
 UNIQUE(profile,storage,slot,fingerprint)
);
CREATE TABLE history_observations (
 job_id INTEGER NOT NULL REFERENCES history_jobs(id), slot INTEGER NOT NULL,
 record_id INTEGER NOT NULL REFERENCES history_records(id), observed_ms INTEGER NOT NULL,
 PRIMARY KEY(job_id,slot)
);
INSERT INTO schema_migrations VALUES(2);
PRAGMA user_version=2;`

const schemaV3 = `
CREATE TABLE call_records (
 id INTEGER PRIMARY KEY,
 direction TEXT NOT NULL CHECK(direction IN ('in','out')),
 status TEXT NOT NULL CHECK(status IN ('answered','missed','rejected','failed')),
 peer TEXT NOT NULL DEFAULT '',
 started_ms INTEGER NOT NULL,
 duration_ms INTEGER NOT NULL DEFAULT 0 CHECK(duration_ms >= 0)
);
CREATE INDEX call_records_id ON call_records(id DESC);
INSERT INTO schema_migrations VALUES(3);
PRAGMA user_version=3;`

type Store struct {
	db        *sql.DB
	lock      *os.File
	closeOnce sync.Once
	closeErr  error
	revision  atomic.Uint64
	liveAlert func() // configured before SMS ingestion starts
}

// Open takes a single-process lock and refuses a writable/shared directory or
// an unrelated database. Journal mode remains DELETE until target FS testing.
func Open(ctx context.Context, path string) (*Store, error) {
	return openStore(ctx, path, false)
}

// OpenExistingV3ForUpgrade takes the normal exclusive process lock but neither
// creates a database nor runs migrations or startup recovery before backup.
func OpenExistingV3ForUpgrade(ctx context.Context, path string) (*Store, error) {
	return openStore(ctx, path, true)
}

func openStore(ctx context.Context, path string, upgrade bool) (*Store, error) {
	if err := privatePath(path); err != nil {
		return nil, err
	}
	lock, err := privateFile(path + ".lock")
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, errors.New("SMS database already locked or lock unavailable")
	}
	var f *os.File
	if upgrade {
		f, err = privateExistingFile(path)
	} else {
		f, err = privateFile(path)
	}
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	if err = f.Close(); err != nil {
		_ = lock.Close()
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=busy_timeout(3000)&_pragma=foreign_keys(ON)&_pragma=synchronous(FULL)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := &Store{db: db, lock: lock}
	if upgrade {
		var app, version int
		if err = db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err == nil {
			err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
		}
		if err == nil && (app != applicationID || version != 3) {
			err = errors.New("offline upgrade requires an existing schema v3 gateway database")
		}
		if err == nil {
			err = s.Check(ctx)
		}
	} else {
		err = s.migrate(ctx)
	}
	if err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("SMS database schema or recovery: %w", err)
	}
	return s, nil
}

func privatePath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("SMS database needs a clean absolute path")
	}
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("SMS database parent must be a private directory (0700)")
	}
	return nil
}

func privateFile(path string) (*os.File, error) {
	return openPrivateFile(path, unix.O_RDWR|unix.O_CREAT)
}

func privateExistingFile(path string) (*os.File, error) {
	return openPrivateFile(path, unix.O_RDWR)
}

func openPrivateFile(path string, flags int) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		_ = f.Close()
		return nil, errors.New("SMS database files must be regular and private (0600)")
	}
	return f, nil
}

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var app, v int
	if err = tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if app == 0 && v == 0 {
		var existing int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'").Scan(&existing); err != nil {
			return err
		}
		if existing != 0 {
			return errors.New("refusing to modify an unrelated SQLite database")
		}
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id=%d; PRAGMA user_version=1", applicationID)); err != nil {
			return err
		}
		v = 1
	} else if app != applicationID || (v != 1 && v != 2 && v != 3 && v != 4) {
		return errors.New("unsupported SMS database schema")
	}
	if v == 1 {
		if _, err = tx.ExecContext(ctx, schemaV2); err != nil {
			return err
		}
		v = 2
	}
	if v == 2 {
		if _, err = tx.ExecContext(ctx, schemaV3); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE history_jobs SET state='incomplete' WHERE state='running'`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE outbox SET state='unknown',updated_ms=unixepoch()*1000 WHERE state='sending'`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Close() error {
	s.closeOnce.Do(func() { s.closeErr = errors.Join(s.db.Close(), s.lock.Close()) })
	return s.closeErr
}

func (s *Store) Revision() uint64 { return s.revision.Load() }

// EnableWAL changes the SQLite journal mode and confirms it was accepted.
func (s *Store) EnableWAL(ctx context.Context) error {
	var mode string
	if err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return errors.New("SQLite WAL mode unavailable")
	}
	return nil
}

func (s *Store) Check(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var result string
		if err = rows.Scan(&result); err != nil {
			return err
		}
		if result != "ok" {
			return errors.New("SMS database integrity check failed")
		}
	}
	return rows.Err()
}

// Backup takes a consistent SQLite snapshot; destination must be new and in a
// private directory. Use a separate persistent filesystem for disaster recovery.
func (s *Store) Backup(ctx context.Context, path string) error {
	if err := privatePath(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	if _, err = s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		_ = os.Remove(path)
		return err
	}
	f, err = os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
