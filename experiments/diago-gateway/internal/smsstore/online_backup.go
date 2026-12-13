//go:build linux || darwin

package smsstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"os"

	"modernc.org/sqlite"
)

// OnlineBackup uses SQLite's online backup API, validates the resulting
// snapshot and returns its SHA-256. The destination must not already exist.
func (s *Store) OnlineBackup(ctx context.Context, path string) (sum string, err error) {
	if err = privatePath(path); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	if err = f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	defer func() {
		if err != nil {
			os.Remove(path)
		}
	}()
	c, err := s.db.Conn(ctx)
	if err != nil {
		return "", err
	}
	err = c.Raw(func(driver any) error {
		source, ok := driver.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite online backup unavailable")
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw"}
		b, e := source.NewBackup(u.String())
		if e != nil {
			return e
		}
		for {
			if e = ctx.Err(); e != nil {
				_ = b.Finish()
				return e
			}
			more, stepErr := b.Step(128)
			if stepErr != nil {
				_ = b.Finish()
				return stepErr
			}
			if !more {
				break
			}
		}
		return b.Finish()
	})
	closeErr := c.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	check, err := sql.Open("sqlite", u.String())
	if err != nil {
		return "", err
	}
	var result string
	err = check.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result)
	ce := check.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return "", err
	}
	if result != "ok" {
		return "", errors.New("backup integrity check failed")
	}
	f, err = os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err = f.Sync(); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
