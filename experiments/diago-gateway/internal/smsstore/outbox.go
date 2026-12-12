//go:build linux || darwin

package smsstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

var peerPattern = regexp.MustCompile(`^\+?[0-9]{3,15}$`)
var keyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,100}$`)

type Task struct {
	ID         int64
	Peer, Body string
}
type Outcome struct {
	State           string
	Parts, Accepted int
	References      []int
	Provisional     *int
}

func (s *Store) Enqueue(ctx context.Context, key, peer, body string) (int64, error) {
	if !keyPattern.MatchString(key) || !peerPattern.MatchString(peer) || len(body) == 0 || len(body) > 512 {
		return 0, errors.New("invalid SMS enqueue fields")
	}
	digest := sha256.Sum256([]byte(peer + "\x00" + body))
	hash := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	var existing string
	err = tx.QueryRowContext(ctx, `SELECT message_id,request_hash FROM outbox WHERE idem=?`, key).Scan(&id, &existing)
	if err == nil {
		if existing != hash {
			return 0, ErrConflict
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	var pending int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox WHERE state IN ('queued','sending')`).Scan(&pending); err != nil {
		return 0, err
	}
	if pending >= 64 {
		return 0, errors.New("outbox full")
	}
	now := time.Now().UnixMilli()
	row, err := tx.ExecContext(ctx, `INSERT INTO messages(direction,peer,body,source,created_ms,event_ms) VALUES('out',?,?, 'local',?,?)`, peer, body, now, now)
	if err != nil {
		return 0, err
	}
	id, err = row.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO outbox(message_id,idem,request_hash,state,updated_ms) VALUES(?,?,?,'queued',?)`, id, key, hash, now); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	s.revision.Add(1)
	return id, nil
}

// ClaimNext persists sending before any caller writes to the modem. On restart
// a claimed but unfinished task is unknown, never automatically requeued.
func (s *Store) ClaimNext(ctx context.Context, generation string) (Task, error) {
	var t Task
	if generation == "" {
		return t, ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return t, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, `SELECT m.id,m.peer,m.body FROM outbox o JOIN messages m ON m.id=o.message_id WHERE o.state='queued' ORDER BY m.id LIMIT 1`).Scan(&t.ID, &t.Peer, &t.Body); err != nil {
		return t, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE outbox SET state='sending',generation=?,updated_ms=? WHERE message_id=?`, generation, time.Now().UnixMilli(), t.ID); err != nil {
		return t, err
	}
	if err = tx.Commit(); err != nil {
		return Task{}, err
	}
	s.revision.Add(1)
	return t, nil
}

func (s *Store) Finish(ctx context.Context, generation string, id int64, o Outcome) error {
	if generation == "" || o.Accepted < 0 || o.Parts < o.Accepted || len(o.References) != o.Accepted {
		return ErrConflict
	}
	for _, ref := range o.References {
		if ref < 0 || ref > 255 {
			return ErrConflict
		}
	}
	if o.Provisional != nil && (*o.Provisional < 0 || *o.Provisional > 255 || o.State != "unknown") {
		return ErrConflict
	}
	switch o.State {
	case "submitted":
		if o.Parts == 0 || o.Parts != o.Accepted {
			return ErrConflict
		}
	case "failed":
		if o.Accepted != 0 {
			return ErrConflict
		}
	case "unknown":
	default:
		return ErrConflict
	}
	if o.References == nil {
		o.References = []int{}
	}
	refs, err := json.Marshal(o.References)
	if err != nil {
		return err
	}
	row, err := s.db.ExecContext(ctx, `UPDATE outbox SET state=?,parts=?,accepted=?,refs=?,provisional=?,updated_ms=? WHERE message_id=? AND generation=? AND state='sending'`, o.State, o.Parts, o.Accepted, string(refs), o.Provisional, time.Now().UnixMilli(), id, generation)
	if err != nil {
		return err
	}
	n, err := row.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	s.revision.Add(1)
	return nil
}

type Message struct {
	ID        int64  `json:"id"`
	Direction string `json:"direction"`
	Peer      string `json:"peer"`
	Body      string `json:"body"`
	EventMS   int64  `json:"event_ms"`
	Unread    bool   `json:"unread"`
	State     string `json:"state,omitempty"`
}

func (s *Store) Messages(ctx context.Context, before int64, limit int) ([]Message, error) {
	return s.FindMessages(ctx, before, limit, "", "", "")
}

func (s *Store) FindMessages(ctx context.Context, before int64, limit int, peer, direction, search string) ([]Message, error) {
	if limit < 1 || limit > 100 || before < 0 || len(peer) > 128 || len(search) > 128 || (direction != "" && direction != "in" && direction != "out") {
		return nil, errors.New("invalid page or message filters")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.direction,m.peer,m.body,m.event_ms,m.unread,COALESCE(o.state,m.legacy_state) FROM messages m LEFT JOIN outbox o ON o.message_id=m.id
 WHERE (?=0 OR m.id<?) AND (?='' OR m.peer=?) AND (?='' OR m.direction=?) AND (?='' OR instr(m.body,?)>0 OR instr(m.peer,?)>0)
 ORDER BY m.id DESC LIMIT ?`, before, before, peer, peer, direction, direction, search, search, search, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Message, 0, limit)
	for rows.Next() {
		var m Message
		if err = rows.Scan(&m.ID, &m.Direction, &m.Peer, &m.Body, &m.EventMS, &m.Unread, &m.State); err != nil {
			return nil, err
		}
		items = append(items, m)
	}
	return items, rows.Err()
}
