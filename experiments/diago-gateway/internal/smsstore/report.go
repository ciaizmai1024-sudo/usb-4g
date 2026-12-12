//go:build linux || darwin

package smsstore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

// ApplyReport accepts only a successful, uniquely attributable receipt in the
// same generation. It never upgrades unknown or matches a wrapped MR guess.
func (s *Store) ApplyReport(ctx context.Context, generation string, pdu sms.ReceivedPDU) error {
	if pdu.Type != sms.PDUTypeStatusReport || !pdu.HasMessageRef || !pdu.HasStatus || pdu.Status != 0 || pdu.Timestamp.IsZero() {
		return nil
	}
	if generation == "" || pdu.Timestamp.After(time.Now().Add(time.Minute)) {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT o.message_id,o.refs,o.state FROM outbox o JOIN messages m ON m.id=o.message_id
 WHERE o.generation=? AND o.state IN('submitted','delivered') AND m.peer=? AND o.updated_ms>=? AND m.event_ms<=?`, generation, pdu.Recipient, time.Now().Add(-30*time.Minute).UnixMilli(), pdu.Timestamp.Add(time.Minute).UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	var match int64
	var needed int
	var eligible bool
	for rows.Next() {
		var id int64
		var raw, state string
		if err = rows.Scan(&id, &raw, &state); err != nil {
			return err
		}
		var refs []int
		if err = json.Unmarshal([]byte(raw), &refs); err != nil {
			return errors.New("invalid persisted message references")
		}
		if !slices.Contains(refs, int(pdu.MessageRef)) {
			continue
		}
		uniq := make(map[int]struct{}, len(refs))
		for _, ref := range refs {
			uniq[ref] = struct{}{}
		}
		if match != 0 || len(uniq) != len(refs) {
			return nil
		}
		match, needed, eligible = id, len(refs), state == "submitted"
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if match == 0 || !eligible {
		return nil
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO delivery_reports(message_id,mr,pdu,received_ms) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, match, int(pdu.MessageRef), pdu.Raw, time.Now().UnixMilli()); err != nil {
		return err
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM delivery_reports WHERE message_id=?`, match).Scan(&count); err != nil {
		return err
	}
	if count == needed {
		if _, err = tx.ExecContext(ctx, `UPDATE outbox SET state='delivered',updated_ms=? WHERE message_id=? AND state='submitted'`, time.Now().UnixMilli(), match); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if count == needed {
		s.revision.Add(1)
	}
	return nil
}
