//go:build linux || darwin

package smsstore

import (
	"context"
	"errors"
)

type Conversation struct {
	Peer   string `json:"peer"`
	Label  string `json:"label"`
	Unread int    `json:"unread"`
	LastID int64  `json:"last_id"`
}
type Contact struct {
	Peer  string `json:"peer"`
	Label string `json:"label"`
}

func (s *Store) MarkRead(ctx context.Context, id int64) error {
	if id <= 0 {
		return errors.New("invalid message id")
	}
	row, err := s.db.ExecContext(ctx, `UPDATE messages SET unread=0 WHERE id=? AND direction='in' AND unread=1`, id)
	if err != nil {
		return err
	}
	n, err := row.RowsAffected()
	if err == nil && n != 0 {
		s.revision.Add(1)
	}
	return err
}

func (s *Store) Conversations(ctx context.Context, before int64, limit int) ([]Conversation, error) {
	if before < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("invalid conversation page")
	}
	r, err := s.db.QueryContext(ctx, `SELECT m.peer,COALESCE(c.label,''),sum(m.unread),max(m.id) FROM messages m LEFT JOIN contacts c ON c.peer=m.peer GROUP BY m.peer HAVING ?=0 OR max(m.id)<? ORDER BY max(m.id) DESC LIMIT ?`, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	items := make([]Conversation, 0, limit)
	for r.Next() {
		var item Conversation
		if err = r.Scan(&item.Peer, &item.Label, &item.Unread, &item.LastID); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, r.Err()
}

func (s *Store) Contacts(ctx context.Context) ([]Contact, error) {
	r, err := s.db.QueryContext(ctx, `SELECT peer,label FROM contacts ORDER BY label,peer LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	items := []Contact{}
	for r.Next() {
		var c Contact
		if err = r.Scan(&c.Peer, &c.Label); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, r.Err()
}

func (s *Store) SaveContact(ctx context.Context, c Contact) error {
	if !peerPattern.MatchString(c.Peer) || len(c.Label) == 0 || len(c.Label) > 128 {
		return errors.New("invalid contact")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO contacts(peer,label) VALUES(?,?) ON CONFLICT(peer) DO UPDATE SET label=excluded.label`, c.Peer, c.Label)
	if err == nil {
		s.revision.Add(1)
	}
	return err
}
