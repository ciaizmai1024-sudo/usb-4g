//go:build linux || darwin

package smsstore

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"example.com/usb4g/diago-gateway/internal/sms"
)

// InboundReplayResult contains counts and an opaque local database cursor, not
// message contents. A nonzero Next requests the next bounded page.
type InboundReplayResult struct {
	Examined    int
	Saved       int
	Undecodable int
	Other       int
	Next        int64
}

type replayRecord struct {
	id      int64
	storage string
	slot    int
	raw     string
}

// ReplayInboundPage reconstructs deliver messages from previously committed raw
// observations without accessing the modem. It deliberately examines decoded
// rows too: older versions marked them decoded before committing the message.
// Identical position/PDU identities use SaveHistoryDelivery's deduplication.
// Cursor is local to this database and must be discarded when changing profile.
// A concurrent caller must not remove or replace the database during replay.
func (s *Store) ReplayInboundPage(ctx context.Context, profile string, after int64, limit int) (out InboundReplayResult, err error) {
	p, e := hex.DecodeString(profile)
	if e != nil || len(p) != 32 || profile != strings.ToLower(profile) || after < 0 || limit < 1 || limit > 100 {
		return out, errors.New("invalid inbound replay request")
	}
	rows, e := s.db.QueryContext(ctx, `SELECT id,storage,slot,raw_pdu FROM history_records WHERE profile=? AND id>? ORDER BY id LIMIT ?`, profile, after, limit)
	if e != nil {
		return out, e
	}
	records := make([]replayRecord, 0, limit)
	for rows.Next() {
		var r replayRecord
		if e = rows.Scan(&r.id, &r.storage, &r.slot, &r.raw); e != nil {
			rows.Close()
			return out, e
		}
		records = append(records, r)
	}
	e = rows.Err()
	if closeErr := rows.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return out, e
	}
	for _, r := range records {
		if err = ctx.Err(); err != nil {
			return out, err
		}
		out.Examined++
		pdu, parseErr := sms.ParsePDU(r.raw)
		if parseErr != nil {
			out.Undecodable++
			continue
		}
		if pdu.Type != sms.PDUTypeDeliver {
			out.Other++
			continue
		}
		saved, e := s.SaveHistoryDelivery(ctx, profile, r.raw, fmt.Sprintf("%s:%d", r.storage, r.slot))
		if e != nil {
			return out, e
		}
		if e = s.MarkHistoryDecoded(ctx, profile, r.storage, r.slot, r.raw); e != nil {
			return out, e
		}
		if saved {
			out.Saved++
		}
	}
	if len(records) == limit {
		out.Next = records[len(records)-1].id
	}
	return out, nil
}
