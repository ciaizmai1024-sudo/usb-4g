package main

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Model only: no implementation connects this interface to hardware. It exists
// to test ordering and cleanup before a SIP user agent is permitted to ring.
type inboundCell interface {
	// MatchIncoming checks the original call token and atomically reserves that
	// exact call for Answer; another incoming call must never match it.
	MatchIncoming(context.Context, string) (bool, error)
	Answer(context.Context, string) error
	Active(context.Context, string) (bool, error)
	Hangup(context.Context, string) error
}
type incomingSession struct {
	cell     inboundCell
	token    string
	once     sync.Once
	closeErr error
	accepted bool
}

// acceptIncoming must only run after the authorized SIP client answers.
// Before ATA, reconfirm the same single incoming call is still present.
func acceptIncoming(ctx context.Context, c inboundCell, token string) (*incomingSession, error) {
	if token == "" {
		return nil, errors.New("empty incoming call token")
	}
	incoming, err := c.MatchIncoming(ctx, token)
	if err != nil || !incoming {
		return nil, errors.New("incoming call no longer confirmed")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	s := &incomingSession{cell: c, token: token, accepted: true}
	if err = c.Answer(ctx, token); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	active, err := c.Active(ctx, token)
	if err != nil || !active {
		return nil, errors.Join(errors.New("answered call not confirmed active"), err, s.Close())
	}
	return s, nil
}
func (s *incomingSession) Close() error {
	s.once.Do(func() {
		if !s.accepted {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.closeErr = s.cell.Hangup(ctx, s.token)
	})
	return s.closeErr
}
