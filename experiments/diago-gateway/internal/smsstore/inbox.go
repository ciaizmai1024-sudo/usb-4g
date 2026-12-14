//go:build linux || darwin

package smsstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

// SaveDelivery accepts a stable, local modem/SIM profile key, never a channel
// generation or SIM index. No deletion acknowledgement is provided by this API.
// Incomplete or ambiguous assemblies retain their raw segments indefinitely in
// this first schema. They do not appear as complete inbox messages.
func (s *Store) SaveDelivery(ctx context.Context, source, wire string) (bool, error) {
	return s.saveDelivery(ctx, source, wire, "")
}

// SaveHistoryDelivery keeps identical PDUs at different storage positions
// distinct while retaining the same source for multipart grouping.
func (s *Store) SaveHistoryDelivery(ctx context.Context, source, wire, positionKey string) (bool, error) {
	if positionKey == "" || len(positionKey) > 128 {
		return false, errors.New("invalid history position")
	}
	return s.saveDelivery(ctx, source, wire, positionKey)
}

// SetLiveAlert installs a nonblocking notification hook before ingestion starts.
func (s *Store) SetLiveAlert(alert func()) { s.liveAlert = alert }

// SaveLiveHistoryDelivery shares the existing inbox deduplication with
// recovery/import but alerts only on a newly committed complete live message.
func (s *Store) SaveLiveHistoryDelivery(ctx context.Context, source, wire, positionKey string) (bool, error) {
	saved, err := s.SaveHistoryDelivery(ctx, source, wire, positionKey)
	if err == nil && saved && s.liveAlert != nil {
		s.liveAlert()
	}
	return saved, err
}

func (s *Store) UnreadCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM messages WHERE direction='in' AND unread=1`).Scan(&n)
	return n, err
}

func (s *Store) saveDelivery(ctx context.Context, source, wire, positionKey string) (bool, error) {
	if source == "" || len(source) > 96 || len(wire) > 1024 {
		return false, errors.New("invalid inbound profile or PDU size")
	}
	d, err := sms.ParsePDU(wire)
	if err != nil || d.Type != sms.PDUTypeDeliver || d.Sender == "" || d.Timestamp.IsZero() {
		return false, errors.New("invalid inbound SMS-DELIVER")
	}
	identity := source + "\x00" + d.Raw
	if positionKey != "" {
		identity = source + "\x00history\x00" + positionKey + "\x00" + d.Raw
	}
	hash := sha256.Sum256([]byte(identity))
	fingerprint := hex.EncodeToString(hash[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	body, key, raw := d.Text, fingerprint, d.Raw
	if c := d.Concatenation; c != nil && c.Total > 1 {
		if c.Sequence == 0 || c.Sequence > c.Total || c.Total > 255 {
			return false, errors.New("invalid concat coordinates")
		}
		var exists int
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sms_segments WHERE fingerprint=?)`, fingerprint).Scan(&exists); err != nil || exists != 0 {
			return false, err
		}
		// Conservative: segments must agree on SMSC timestamp. Do not guess if
		// different sends reuse a reference or adjacent segments have different times.
		group := fmt.Sprintf("%q/%q/%q/%t/%d/%d/%s/%d", source, d.Sender, d.SMSC, c.WideReference, c.Reference, c.Total, d.Encoding, d.Timestamp.UnixMilli())
		var a int64
		var completed int
		err = tx.QueryRowContext(ctx, `SELECT id,completed FROM assemblies WHERE group_key=? ORDER BY id LIMIT 1`, group).Scan(&a, &completed)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			row, e := tx.ExecContext(ctx, `INSERT INTO assemblies(group_key,first_ms) VALUES(?,?)`, group, time.Now().UnixMilli())
			if e != nil {
				return false, e
			}
			a, e = row.LastInsertId()
			if e != nil {
				return false, e
			}
		case err != nil:
			return false, err
		default:
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sms_segments WHERE assembly=? AND seq=?)`, a, c.Sequence).Scan(&exists); err != nil {
				return false, err
			}
			if completed != 0 || exists != 0 {
				if completed == 0 {
					if _, err = tx.ExecContext(ctx, `UPDATE assemblies SET completed=2 WHERE id=?`, a); err != nil {
						return false, err
					}
				}
				row, e := tx.ExecContext(ctx, `INSERT INTO assemblies(group_key,first_ms,completed) VALUES(?,?,2)`, group, time.Now().UnixMilli())
				if e != nil {
					return false, e
				}
				a, e = row.LastInsertId()
				if e != nil {
					return false, e
				}
				completed = 2
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO sms_segments(fingerprint,assembly,seq,pdu) VALUES(?,?,?,?)`, fingerprint, a, c.Sequence, d.Raw); err != nil {
			return false, err
		}
		var parts int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM sms_segments WHERE assembly=?`, a).Scan(&parts); err != nil {
			return false, err
		}
		if completed != 0 || parts != int(c.Total) {
			return false, tx.Commit()
		}
		text, pdus, e := assembled(ctx, tx, a)
		if e != nil {
			return false, e
		}
		body, raw = text, pdus
		if _, err = tx.ExecContext(ctx, `UPDATE assemblies SET completed=1 WHERE id=?`, a); err != nil {
			return false, err
		}
		key = fmt.Sprintf("assembly:%d", a)
	}
	row, err := tx.ExecContext(ctx, `INSERT INTO messages(direction,peer,body,raw_pdu,encoding,source,created_ms,event_ms,unread,dedup) VALUES('in',?,?,?,?,?,?,?,1,?) ON CONFLICT(dedup) DO NOTHING`, d.Sender, body, raw, d.Encoding, source, time.Now().UnixMilli(), d.Timestamp.UnixMilli(), key)
	if err != nil {
		return false, err
	}
	n, err := row.RowsAffected()
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	if n == 1 {
		s.revision.Add(1)
	}
	return n == 1, nil
}

func assembled(ctx context.Context, tx *sql.Tx, id int64) (string, string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pdu FROM sms_segments WHERE assembly=? ORDER BY seq`, id)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	var text strings.Builder
	var parts []string
	for rows.Next() {
		var p string
		if err = rows.Scan(&p); err != nil {
			return "", "", err
		}
		d, e := sms.ParsePDU(p)
		if e != nil {
			return "", "", errors.New("stored segment could not be decoded")
		}
		text.WriteString(d.Text)
		parts = append(parts, p)
	}
	return text.String(), strings.Join(parts, "|"), rows.Err()
}
