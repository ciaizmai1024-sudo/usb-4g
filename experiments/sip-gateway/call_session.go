package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// This adapter is intentionally hardware-independent. Implementations must
// hold exclusive AT ownership; this file never opens serial or places a call.
type cellularController interface {
	Idle(context.Context) (bool, error)
	Dial(context.Context, string) error
	State(context.Context) (cellState, error)
	Hangup(context.Context) error
}
type cellState uint8

const (
	cellUnknown cellState = iota
	cellIdle
	cellDialing
	cellActive
	cellEnded
)

var phonePattern = regexp.MustCompile(`^\+?[0-9]{3,15}$`)

type callPolicy struct {
	numbers map[string]bool
	max     time.Duration
	mu      sync.Mutex
	used    bool
}

func newCallPolicy(number string, max time.Duration) (*callPolicy, error) {
	if !phonePattern.MatchString(number) || max < 15*time.Second || max > 2*time.Minute {
		return nil, errors.New("invalid explicit number or call limit")
	}
	return &callPolicy{numbers: map[string]bool{number: true}, max: max}, nil
}
func (p *callPolicy) authorize(number string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.used || !p.numbers[number] {
		return errors.New("number is not authorized or one-shot already consumed")
	}
	p.used = true
	return nil
}

// Establish returns only after active. Any failed or canceled setup after dial
// attempts a bounded hangup; cleanup failure is surfaced rather than hidden.
func establish(ctx context.Context, p *callPolicy, ctl cellularController, number string) (*cellSession, error) {
	if err := p.authorize(number); err != nil {
		return nil, err
	}
	idle, err := ctl.Idle(ctx)
	if err != nil || !idle {
		return nil, errors.New("modem not confirmed idle")
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s := &cellSession{ctl: ctl, done: make(chan struct{}), max: p.max}
	// Set before writing: a partial/timeout dial still needs cleanup.
	s.dialAttempted = true
	if err = ctl.Dial(ctx, number); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, e := ctl.State(ctx)
		if e != nil {
			return nil, errors.Join(e, s.Close())
		}
		switch state {
		case cellActive:
			time.AfterFunc(s.max, func() { _ = s.Close() })
			return s, nil
		case cellEnded, cellIdle:
			return nil, errors.Join(errors.New("call did not connect"), s.Close())
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), s.Close())
		case <-ticker.C:
		}
	}
}

type cellSession struct {
	ctl           cellularController
	dialAttempted bool
	done          chan struct{}
	once          sync.Once
	max           time.Duration
	closeErr      error
}

func (s *cellSession) Close() error {
	s.once.Do(func() {
		defer close(s.done)
		if !s.dialAttempted {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if e := s.ctl.Hangup(ctx); e != nil {
			s.closeErr = fmt.Errorf("hangup unconfirmed: %w", e)
		}
	})
	return s.closeErr
}
