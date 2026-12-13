//go:build linux || darwin

package smsstore

import (
	"context"
	"errors"
	"strings"
	"time"
)

type CallEntry struct {
	ID         int64  `json:"id"`
	Direction  string `json:"direction"`
	Status     string `json:"status"`
	Peer       string `json:"peer"`
	Label      string `json:"label"`
	StartedMS  int64  `json:"started_ms"`
	DurationMS int64  `json:"duration_ms"`
}

func validCallDirection(d string) bool {
	return d == "in" || d == "out"
}

func validCallStatus(s string) bool {
	return s == "answered" || s == "missed" || s == "rejected" || s == "failed"
}

// RecordCall persists a finished or rejected voice call event. Peer may be
// empty when an incoming caller's CLI was withheld by the network.
func (s *Store) RecordCall(ctx context.Context, direction, status, peer string, started time.Time, duration time.Duration) (int64, error) {
	if s == nil {
		return 0, errors.New("call store unavailable")
	}
	peer = strings.TrimSpace(peer)
	if !validCallDirection(direction) || !validCallStatus(status) {
		return 0, errors.New("invalid call direction or status")
	}
	if peer != "" && !peerPattern.MatchString(peer) {
		return 0, errors.New("invalid call peer")
	}
	if started.IsZero() {
		started = time.Now()
	}
	durMS := duration.Milliseconds()
	if durMS < 0 {
		durMS = 0
	}
	if status != "answered" {
		durMS = 0
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO call_records(direction,status,peer,started_ms,duration_ms) VALUES(?,?,?,?,?)`,
		direction, status, peer, started.UnixMilli(), durMS)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	s.revision.Add(1)
	return id, nil
}

// Calls returns call history in reverse chronological order with optional
// cursor pagination and contact label enrichment.
func (s *Store) Calls(ctx context.Context, before int64, limit int) ([]CallEntry, error) {
	if before < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("invalid call history page")
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.direction, r.status, r.peer, COALESCE(c.label, ''), r.started_ms, r.duration_ms
		FROM call_records r
		LEFT JOIN contacts c ON c.peer = r.peer
		WHERE (? = 0 OR r.id < ?)
		ORDER BY r.id DESC
		LIMIT ?`, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]CallEntry, 0, limit)
	for rows.Next() {
		var e CallEntry
		if err = rows.Scan(&e.ID, &e.Direction, &e.Status, &e.Peer, &e.Label, &e.StartedMS, &e.DurationMS); err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return items, rows.Err()
}
