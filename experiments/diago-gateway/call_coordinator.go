package gateway

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// CellController is intentionally not implemented for hardware: a production
// implementation needs an exclusive AT broker, call generation and recovery.
// Methods must respect ctx and return failure when state cannot be confirmed.
type CellController interface {
	ConfirmIdle(context.Context) error
	Dial(context.Context, string) error
	WaitActive(context.Context) error
	Hangup(context.Context) error
	ConfirmIdleAfterHangup(context.Context) error
}
type oneShotPolicy struct {
	mu     sync.Mutex
	number string
	used   bool
}

var allowedNumber = regexp.MustCompile(`^\+?[0-9]{3,15}$`)

func newOneShotPolicy(n string) (*oneShotPolicy, error) {
	if !allowedNumber.MatchString(n) {
		return nil, errors.New("explicit destination required")
	}
	return &oneShotPolicy{number: n}, nil
}
func (p *oneShotPolicy) consume(n string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.used || n != p.number {
		return errors.New("destination denied or authorization consumed")
	}
	p.used = true
	return nil
}

type OutboundCoordinator struct {
	machine        *CallMachine
	policy         *oneShotPolicy
	cell           CellController
	max            time.Duration
	runMu          sync.Mutex
	cleanupTimeout time.Duration
}

func NewOutboundCoordinator(number string, max time.Duration, cell CellController) (*OutboundCoordinator, error) {
	if cell == nil || max < 15*time.Second || max > 2*time.Minute {
		return nil, errors.New("invalid cell controller or call limit")
	}
	p, e := newOneShotPolicy(number)
	if e != nil {
		return nil, e
	}
	return &OutboundCoordinator{machine: NewCallMachine(), policy: p, cell: cell, max: max, cleanupTimeout: 5 * time.Second}, nil
}

// Run controls a single outgoing call. media is invoked only after the cell
// controller independently confirms active. caller must cancel ctx on SIP
// CANCEL/BYE and implement dialog teardown. Both setup and call count against
// max. Dial errors are treated as possibly sent and require hangup. Cleanup is
// attempted with an independent deadline. Any failure locks the line in
// uncertain state. No number is logged.
func (c *OutboundCoordinator) Run(ctx context.Context, number string, media func(context.Context) error) (result error) {
	if media == nil {
		return errors.New("media callback required")
	}
	if !c.runMu.TryLock() {
		return errors.New("line busy")
	}
	defer c.runMu.Unlock()
	token, err := c.machine.Begin(false, time.Now(), c.max)
	if err != nil {
		return err
	}
	if err = c.policy.consume(number); err != nil {
		_ = c.machine.Transition(token, CallEnding)
		_ = c.machine.Transition(token, CallIdle)
		return err
	}
	run, cancel := context.WithTimeout(ctx, c.max)
	defer cancel()
	// If no dial was attempted the line remains unused, but authorization is
	// consumed to avoid reuse after races/cancellations.
	dialAttempted := false
	defer func() {
		if !dialAttempted {
			phase, _ := c.machine.State()
			if phase != CallUncertain {
				_ = c.machine.Transition(token, CallEnding)
				_ = c.machine.Transition(token, CallIdle)
			}
			return
		}
		_ = c.machine.Transition(token, CallEnding)
		cleanup, stop := context.WithTimeout(context.Background(), c.cleanupTimeout)
		defer stop()
		h := c.cell.Hangup(cleanup)
		idle := c.cell.ConfirmIdleAfterHangup(cleanup)
		if h != nil || idle != nil {
			_ = c.machine.Transition(token, CallUncertain)
			result = errors.Join(result, fmt.Errorf("cell hangup not confirmed: %w", errors.Join(h, idle)))
			return
		}
		_ = c.machine.Transition(token, CallIdle)
	}()
	if err = c.cell.ConfirmIdle(run); err != nil {
		_ = c.machine.Transition(token, CallUncertain)
		return fmt.Errorf("cell idle not confirmed: %w", err)
	}
	if err = run.Err(); err != nil {
		return err
	}
	dialAttempted = true
	if err = c.cell.Dial(run, number); err != nil {
		return fmt.Errorf("dial unconfirmed: %w", err)
	}
	if err = c.cell.WaitActive(run); err != nil {
		return fmt.Errorf("active state unconfirmed: %w", err)
	}
	if err = run.Err(); err != nil {
		return err
	}
	if err = c.machine.Transition(token, CallActive); err != nil {
		return err
	}
	return media(run)
}
