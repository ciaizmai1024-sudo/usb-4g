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

// IncomingCallController provides broker-owned inbound answer/reject and a
// lease-bound remote-end observation. Implementations must fail closed when
// modem identity or generation cannot be confirmed.
type IncomingCallController interface {
	AnswerIncoming(context.Context, IncomingCall) error
	RejectIncoming(context.Context, IncomingCall) error
	IncomingEnded(context.Context) (bool, error)
}

// OutgoingCallMonitor reports a confirmed remote end of an owned outgoing
// cellular call. It must return true only after generation/lease-bound CLCC
// evidence, never from a bare terminal URC alone.
type OutgoingCallMonitor interface {
	OutgoingEnded(context.Context) (bool, error)
}

type BrokerCellController interface {
	CellController
	IncomingCallController
}
type oneShotPolicy struct {
	mu     sync.Mutex
	number string
	open   bool
	used   bool
}

var allowedNumber = regexp.MustCompile(`^\+?[0-9]{3,15}$`)

// newOneShotPolicy pins one destination. An empty number selects the open
// destination policy: any dialable number, repeated use allowed. That policy is
// for a trusted LAN only; the broker keeps its own dial authorization.
func newOneShotPolicy(n string) (*oneShotPolicy, error) {
	if n == "" {
		return &oneShotPolicy{open: true}, nil
	}
	if !allowedNumber.MatchString(n) {
		return nil, errors.New("explicit destination required")
	}
	return &oneShotPolicy{number: n}, nil
}
func (p *oneShotPolicy) consume(n string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open {
		if !allowedNumber.MatchString(n) {
			return errors.New("destination denied: not a dialable number")
		}
		return nil
	}
	if p.used || n != p.number {
		return errors.New("destination denied or authorization consumed")
	}
	p.used = true
	return nil
}

// rearm re-opens the one-shot authorization between retry attempts. It never
// changes the destination, and only RunRetry (which has proven the previous
// attempt never connected) may call it.
func (p *oneShotPolicy) rearm() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open {
		return nil
	}
	if !p.used {
		return errors.New("authorization was not consumed")
	}
	p.used = false
	return nil
}

type OutboundCoordinator struct {
	machine        *CallMachine
	policy         *oneShotPolicy
	cell           CellController
	max            time.Duration
	runMu          sync.Mutex
	cleanupTimeout time.Duration

	// OnAttempt, when set, is called before each cellular dial attempt while the
	// line lock is held. The gateway uses it to refresh SIP 180 Ringing so a
	// softphone keeps waiting across retries. It must not block.
	OnAttempt func(attempt int)
	// AnswerTimeout bounds only outgoing alerting, not connected media.
	AnswerTimeout time.Duration
	// OnRemoteEnd stops SIP ringback before potentially slow lease cleanup.
	// It is only invoked for a broker-confirmed release before answer.
	OnRemoteEnd func()

	// Per-attempt evidence, valid only while runMu is held. RunRetry uses it to
	// decide whether another attempt is safe.
	attemptDial   bool
	attemptActive bool
	attemptCount  int
	// attemptsInRun counts only the attempts made by the most recent RunRetry, so
	// diagnostics do not blend separate SIP dialogs into one call sequence.
	attemptsInRun int
}

func NewOutboundCoordinator(number string, max time.Duration, cell CellController) (*OutboundCoordinator, error) {
	// max == 0 removes the gateway-side per-call limit. The broker still guards
	// the line so a stuck gateway cannot hold it forever.
	if cell == nil || (max != 0 && (max < 15*time.Second || max > maxControlledCallDuration)) {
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
	c.attemptDial = false
	c.attemptActive = false
	c.attemptCount++
	c.attemptsInRun++
	if c.OnAttempt != nil {
		c.OnAttempt(c.attemptCount)
	}
	token, err := c.machine.Begin(false, time.Now(), c.max)
	if err != nil {
		return err
	}
	if err = c.policy.consume(number); err != nil {
		_ = c.machine.Transition(token, CallEnding)
		_ = c.machine.Transition(token, CallIdle)
		return err
	}
	run, cancel := context.WithCancel(ctx)
	if c.max > 0 {
		run, cancel = context.WithTimeout(ctx, c.max)
	}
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
	c.attemptDial = true
	if err = c.cell.Dial(run, number); err != nil {
		return fmt.Errorf("dial unconfirmed: %w", err)
	}
	wait := run
	if c.AnswerTimeout > 0 {
		var endWait context.CancelFunc
		wait, endWait = context.WithTimeout(run, c.AnswerTimeout)
		defer endWait()
	}
	if err = c.cell.WaitActive(wait); err != nil {
		if errors.Is(err, ErrRemoteBeforeAnswer) && c.OnRemoteEnd != nil {
			c.OnRemoteEnd()
		}
		return fmt.Errorf("active state unconfirmed: %w", err)
	}
	if err = run.Err(); err != nil {
		return err
	}
	if err = c.machine.Transition(token, CallActive); err != nil {
		return err
	}
	c.attemptActive = true
	return media(run)
}

// RunRetry repeats the call while every attempt ends before the cellular side
// is confirmed active: unanswered, busy or a network rejection. It never
// redials when an outcome is uncertain (a live call may exist), when the
// attempt never reached the dial, or after a call that was answered. The
// destination stays the single authorized number and each attempt keeps its own
// bounded duration; ctx bounds the whole sequence.
func (c *OutboundCoordinator) RunRetry(ctx context.Context, number string, attempts int, gap time.Duration, media func(context.Context) error) error {
	// A dial error or timeout does not prove non-answer or release. The broker
	// also permits only one dial. Disable redial until a generation-bound,
	// explicitly verified release and a typed unanswered result exist.
	if attempts != 1 {
		return errors.New("automatic redial disabled: call release is not verified")
	}
	if gap < 0 {
		gap = 0
	}
	var last error
	c.attemptsInRun = 0
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-time.After(gap):
			case <-ctx.Done():
				return errors.Join(last, ctx.Err())
			}
			if err := c.policy.rearm(); err != nil {
				return errors.Join(last, err)
			}
		}
		c.attemptDial = false
		c.attemptActive = false
		err := c.Run(ctx, number, media)
		if err == nil {
			return nil
		}
		last = err
		if errors.Is(err, ErrBrokerOutcomeUncertain) || !c.attemptDial || c.attemptActive || ctx.Err() != nil {
			return err
		}
	}
	return last
}

// Attempts reports how many call attempts the last RunRetry made.
func (c *OutboundCoordinator) Attempts() int {
	c.runMu.Lock()
	defer c.runMu.Unlock()
	return c.attemptsInRun
}

// TotalAttempts reports every attempt made by this coordinator since startup.
// The gateway keeps the one-shot destination per process, so the total is the
// number of dial authorisations that were consumed.
func (c *OutboundCoordinator) TotalAttempts() int {
	c.runMu.Lock()
	defer c.runMu.Unlock()
	return c.attemptCount
}
