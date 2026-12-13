package gateway

import (
	"errors"
	"sync"
	"time"
)

// CallMachine is a single-line, hardware-independent lifecycle guard. It never
// issues AT or SIP commands. The caller must use generation tokens when
// mapping actual events; unknown/ambiguous states lock the line. No verified
// recovery path is implemented, and an in-memory generation is not a lease.
// maxControlledCallDuration is the hard ceiling for the standing voice
// service. Shorter acceptance-window limits remain enforced by configuration.
const maxControlledCallDuration = 30 * time.Minute

type CallPhase string

const (
	CallIdle             CallPhase = "idle"
	CallOutgoingDialing  CallPhase = "outgoing_dialing"
	CallOutgoingAlerting CallPhase = "outgoing_alerting"
	CallIncomingRinging  CallPhase = "incoming_ringing"
	CallAnswering        CallPhase = "answering"
	CallActive           CallPhase = "active"
	CallEnding           CallPhase = "ending"
	CallUncertain        CallPhase = "uncertain"
)

type CallMachine struct {
	mu         sync.Mutex
	phase      CallPhase
	generation uint64
	deadline   time.Time
	exhausted  bool
}

func NewCallMachine() *CallMachine { return &CallMachine{phase: CallIdle} }
func (c *CallMachine) Begin(incoming bool, now time.Time, max time.Duration) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.phase != CallIdle {
		return 0, errors.New("line unavailable")
	}
	if max != 0 && (max < 15*time.Second || max > maxControlledCallDuration) {
		return 0, errors.New("invalid maximum call duration")
	}
	if c.exhausted || c.generation == ^uint64(0) {
		c.exhausted = true
		return 0, errors.New("call generation exhausted")
	}
	c.generation++
	// A zero max is the open-ended call policy: no machine deadline is set, so
	// the call ends only when its SIP or cellular leg does.
	if max == 0 {
		c.deadline = time.Time{}
	} else {
		c.deadline = now.Add(max)
	}
	if incoming {
		c.phase = CallIncomingRinging
	} else {
		c.phase = CallOutgoingDialing
	}
	return c.generation, nil
}
func (c *CallMachine) Transition(token uint64, next CallPhase) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != c.generation || c.phase == CallIdle {
		return errors.New("stale call token")
	}
	valid := false
	switch c.phase {
	case CallOutgoingDialing:
		valid = next == CallOutgoingAlerting || next == CallActive || next == CallEnding || next == CallUncertain
	case CallOutgoingAlerting:
		valid = next == CallActive || next == CallEnding || next == CallUncertain
	case CallIncomingRinging:
		valid = next == CallAnswering || next == CallEnding || next == CallUncertain
	case CallAnswering:
		valid = next == CallActive || next == CallEnding || next == CallUncertain
	case CallActive:
		valid = next == CallEnding || next == CallUncertain
	case CallEnding:
		valid = next == CallIdle || next == CallUncertain
	case CallUncertain:
		// No recovery transition exists until independent, generation-bound
		// device and idle verification is implemented.
	}
	if !valid {
		return errors.New("invalid call transition")
	}
	c.phase = next
	return nil
}
func (c *CallMachine) Expired(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase != CallIdle && !c.deadline.IsZero() && !now.Before(c.deadline)
}
func (c *CallMachine) State() (CallPhase, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase, c.generation
}
