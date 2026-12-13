package gateway

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var clccPrefix = regexp.MustCompile(`^\+CLCC:\s*([0-9]+)\s*,\s*([01])\s*,\s*([0-5])\s*,\s*([0-9]+)\s*,\s*([01])\s*$`)

type cellCall struct{ id, dir, state, mode, multiparty int }

func parseCalls(lines []string) ([]cellCall, error) {
	calls := make([]cellCall, 0, len(lines))
	seen := map[int]bool{}
	for _, line := range lines {
		m := clccPrefix.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			return nil, errors.New("malformed CLCC")
		}
		var c cellCall
		fields := []*int{&c.id, &c.dir, &c.state, &c.mode, &c.multiparty}
		for i, p := range fields {
			n, e := strconv.Atoi(m[i+1])
			if e != nil {
				return nil, e
			}
			*p = n
		}
		if c.id < 1 || c.id > 255 || seen[c.id] {
			return nil, errors.New("invalid CLCC index")
		}
		seen[c.id] = true
		calls = append(calls, c)
	}
	return calls, nil
}

// brokerCell talks to the isolated AT broker. Every response must carry the
// broker's generation (its start plus, for a real device, the USB generation),
// and a dial must yield a lease that this controller then presents for hangup
// and for the idle acknowledgement. A generation change or a lease it does not
// hold is never repaired by retry: the line stays locked until reconciliation.
type brokerCell struct {
	client *BrokerClient
	poll   time.Duration

	mu         sync.Mutex
	generation string
	lease      string
	broken     string
	answering  bool
}

func newBrokerCell(c *BrokerClient) *brokerCell {
	return &brokerCell{client: c, poll: 300 * time.Millisecond}
}

// NewBrokerCell returns the broker-backed cellular controller used by the
// gateway command. Dialing and hangup remain gated by the broker's one-shot
// authorization, owner binding, call-identity latches and call lease.
func NewBrokerCell(c *BrokerClient) BrokerCellController { return newBrokerCell(c) }

func (b *brokerCell) fail(format string, args ...any) error {
	reason := fmt.Sprintf(format, args...)
	b.mu.Lock()
	b.broken = reason
	b.mu.Unlock()
	return errors.Join(ErrBrokerOutcomeUncertain, errors.New(reason))
}
func (b *brokerCell) locked() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.broken != "" {
		return errors.Join(ErrBrokerOutcomeUncertain, errors.New("line locked: "+b.broken))
	}
	if b.answering {
		return errors.New("incoming call answer is in progress")
	}
	return nil
}

// status returns a validated call-status result.
func (b *brokerCell) status(ctx context.Context, lease string) (brokerResult, error) {
	if err := b.locked(); err != nil {
		return brokerResult{}, err
	}
	r, e := b.client.requestWith(ctx, "call.status", "", "", lease)
	if e != nil {
		return brokerResult{}, e
	}
	if r.Final != "OK" || r.Calls == nil || r.Connected != nil || r.Ambiguous != nil || r.Generation == "" {
		return brokerResult{}, b.fail("invalid CLCC result")
	}
	b.mu.Lock()
	held := b.generation
	b.mu.Unlock()
	if held == "" {
		b.mu.Lock()
		b.generation = r.Generation
		b.mu.Unlock()
	} else if held != r.Generation {
		return brokerResult{}, b.fail("broker or device generation changed")
	}
	return r, nil
}
func (b *brokerCell) calls(ctx context.Context, lease string) ([]cellCall, bool, error) {
	r, err := b.status(ctx, lease)
	if err != nil {
		return nil, false, err
	}
	calls, err := parseCalls(r.Calls)
	if err != nil {
		return nil, false, b.join("malformed call list")
	}
	// DialPending means the broker accepted our dial but the network has not
	// listed it in CLCC yet. That is a bounded wait, never a licence to redial.
	return calls, r.DialPending, nil
}

// join marks an ambiguous outcome without discarding an existing lock reason.
func (b *brokerCell) join(format string, args ...any) error {
	reason := fmt.Sprintf(format, args...)
	b.mu.Lock()
	if b.broken == "" {
		b.broken = reason
	}
	b.mu.Unlock()
	return errors.Join(ErrBrokerOutcomeUncertain, errors.New(reason))
}
func (b *brokerCell) ConfirmIdle(ctx context.Context) error {
	calls, _, e := b.calls(ctx, "")
	if e != nil {
		return e
	}
	if len(calls) != 0 {
		return errors.New("cell not idle")
	}
	b.mu.Lock()
	held, lease := b.generation, b.lease
	b.mu.Unlock()
	if held == "" {
		return b.fail("broker generation missing")
	}
	if lease != "" {
		return b.fail("an unreleased call lease exists; reconcile before dialing")
	}
	return nil
}

// RejectIncoming discards a ringing event only if its generation matches the
// controller and the broker confirms CHUP plus an empty CLCC. Any uncertainty
// locks the line rather than allowing a blind reject retry.
func (b *brokerCell) IncomingEnded(ctx context.Context) (bool, error) {
	b.mu.Lock()
	lease := b.lease
	b.mu.Unlock()
	if lease == "" {
		return false, b.fail("no incoming call lease to monitor")
	}
	r, err := b.status(ctx, lease)
	if err != nil {
		return false, err
	}
	if r.Lease != lease {
		return false, b.join("incoming status lease mismatch")
	}
	calls, err := parseCalls(r.Calls)
	if err != nil {
		return false, b.join("malformed incoming call status")
	}
	if r.IncomingEnded {
		if len(calls) != 0 {
			return false, b.join("ended incoming call still listed")
		}
		return true, nil
	}
	if len(calls) != 1 || calls[0].dir != 1 || calls[0].mode != 0 || calls[0].multiparty != 0 ||
		(calls[0].state != 0 && calls[0].state != 2 && calls[0].state != 3) {
		return false, b.join("incoming call identity unconfirmed")
	}
	return false, nil
}

// OutgoingEnded confirms a network-side release of the current outgoing lease.
// The terminal URC only records a hint; an empty CLCC from the same broker
// generation and presented lease is required before the gateway stops media.
func (b *brokerCell) OutgoingEnded(ctx context.Context) (bool, error) {
	b.mu.Lock()
	lease := b.lease
	b.mu.Unlock()
	if lease == "" {
		return false, b.fail("no outgoing call lease to monitor")
	}
	r, err := b.status(ctx, lease)
	if err != nil {
		return false, err
	}
	if r.Lease != lease {
		return false, b.join("outgoing status lease mismatch")
	}
	calls, err := parseCalls(r.Calls)
	if err != nil {
		return false, b.join("malformed outgoing call status")
	}
	if r.CallEnded {
		if len(calls) != 0 {
			return false, b.join("ended outgoing call still listed")
		}
		return true, nil
	}
	if len(calls) == 0 && r.DialPending {
		return false, nil
	}
	if len(calls) != 1 || calls[0].dir != 0 || calls[0].mode != 0 || calls[0].multiparty != 0 ||
		(calls[0].state != 0 && calls[0].state != 2 && calls[0].state != 3) {
		return false, b.join("outgoing call identity unconfirmed")
	}
	return false, nil
}

func (b *brokerCell) RejectIncoming(ctx context.Context, event IncomingCall) error {
	if event.State != "ringing" || !incomingEventIDPattern.MatchString(event.EventID) || event.Generation == "" {
		return errors.New("invalid incoming call event")
	}
	if err := b.locked(); err != nil {
		return err
	}
	b.mu.Lock()
	if b.lease != "" || b.answering {
		b.mu.Unlock()
		return errors.New("cellular call already active or answering")
	}
	if b.generation != "" && b.generation != event.Generation {
		b.mu.Unlock()
		return b.fail("incoming event generation changed")
	}
	b.answering = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.answering = false
		b.mu.Unlock()
	}()

	generation, err := b.client.RejectIncoming(ctx, event.EventID)
	if err != nil {
		return b.fail("incoming reject outcome uncertain")
	}
	if generation != event.Generation {
		return b.fail("incoming reject generation mismatch")
	}
	b.mu.Lock()
	if b.broken != "" {
		b.mu.Unlock()
		return b.fail("incoming reject conflicts with controller state")
	}
	if b.generation == "" {
		b.generation = generation
	}
	b.mu.Unlock()
	return nil
}

// AnswerIncoming obtains a broker lease only after the broker independently
// confirms the same ringing event before and after ATA. Any uncertain answer
// result locks this controller; callers must not retry blindly.
func (b *brokerCell) AnswerIncoming(ctx context.Context, event IncomingCall) error {
	if event.State != "ringing" || !incomingEventIDPattern.MatchString(event.EventID) || event.Generation == "" {
		return errors.New("invalid incoming call event")
	}
	if err := b.locked(); err != nil {
		return err
	}
	b.mu.Lock()
	if b.lease != "" || b.answering {
		b.mu.Unlock()
		return errors.New("cellular call already active or answering")
	}
	if b.generation != "" && b.generation != event.Generation {
		b.mu.Unlock()
		return b.fail("incoming event generation changed")
	}
	b.answering = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.answering = false
		b.mu.Unlock()
	}()

	lease, err := b.client.AnswerIncoming(ctx, event.EventID)
	if err != nil {
		return b.fail("incoming answer outcome uncertain: %v", err)
	}
	if lease.Generation != event.Generation || lease.Token == "" {
		return b.fail("incoming answer lease generation mismatch")
	}
	b.mu.Lock()
	if b.lease != "" || b.broken != "" {
		b.mu.Unlock()
		return b.fail("incoming answer lease conflicts with controller state")
	}
	if b.generation == "" {
		b.generation = lease.Generation
	}
	b.lease = lease.Token
	b.mu.Unlock()
	return nil
}

func (b *brokerCell) Dial(ctx context.Context, n string) error {
	if !allowedNumber.MatchString(n) {
		return errors.New("invalid number")
	}
	if err := b.locked(); err != nil {
		return err
	}
	r, e := b.client.requestWith(ctx, "call.dial", n, "", "")
	if e != nil {
		return e
	}
	// A voice-domain dial may legitimately be answered with CONNECT instead of
	// OK on this firmware. Both prove ATD was accepted; only the CLCC check
	// below decides whether a call actually exists.
	if (r.Final != "OK" && r.Final != "CONNECT") || r.Calls == nil || len(r.Calls) != 0 || r.Connected != nil || r.Ambiguous != nil ||
		r.Generation == "" || r.Lease == "" || len(r.Lease) > 64 {
		return b.fail("dial not confirmed")
	}
	b.mu.Lock()
	if b.generation == "" {
		b.generation = r.Generation
	}
	b.lease = r.Lease
	b.mu.Unlock()
	return nil
}

// isTransientQueryInvalidation recognises the broker's typed reason for "this
// read-only query was disturbed by call progress". The line state stays
// unknown, so only a small number of immediate re-reads is allowed, and a
// disturbed query is never read as proof that the call disappeared.
func isTransientQueryInvalidation(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	for _, reason := range []string{"(call_progress_during_query)", "(query_state_changed)"} {
		if strings.Contains(text, reason) {
			return true
		}
	}
	return false
}

var ErrRemoteBeforeAnswer = errors.New("cellular call ended before answer")

func (b *brokerCell) WaitActive(ctx context.Context) error {
	timer := time.NewTicker(b.poll)
	defer timer.Stop()
	transient := 0
	for {
		b.mu.Lock()
		lease := b.lease
		b.mu.Unlock()
		status, e := b.status(ctx, lease)
		if e != nil {
			if isTransientQueryInvalidation(e) && transient < 3 {
				transient++
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-timer.C:
				}
				continue
			}
			return e
		}
		calls, e := parseCalls(status.Calls)
		if e != nil {
			return b.join("malformed call list")
		}
		if len(calls) > 1 {
			return errors.New("multiple calls unsupported")
		}
		if status.CallEnded {
			if lease == "" || status.Lease != lease || len(calls) != 0 {
				return b.join("inconsistent remote end before answer")
			}
			return ErrRemoteBeforeAnswer
		}
		if len(calls) == 0 {
			if status.DialPending {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-timer.C:
				}
				continue
			}
			// Unified dial only grants a lease after the call has appeared
			// in CLCC. An empty same-lease snapshot ends ringback even when
			// the network omitted the terminal URC. Cleanup rechecks idle.
			if lease != "" && status.Lease == lease && b.client.local != nil {
				return ErrRemoteBeforeAnswer
			}
			return errors.New("call not present; state unconfirmed")
		}
		if len(calls) == 1 {
			c := calls[0]
			if c.dir != 0 || c.mode != 0 || c.multiparty != 0 {
				return errors.New("unexpected call")
			}
			switch c.state {
			case 0:
				return nil
			case 2, 3:
			default:
				return errors.New("outgoing call ended or state unexpected")
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
}
func (b *brokerCell) Hangup(ctx context.Context) error {
	b.mu.Lock()
	lease := b.lease
	b.mu.Unlock()
	if lease == "" {
		return b.fail("no call lease to present for hangup")
	}
	r, e := b.client.requestWith(ctx, "call.hangup", "", "", lease)
	if e != nil {
		return e
	}
	if r.Final != "OK" || r.Calls == nil || len(r.Calls) != 0 || r.Connected != nil || r.Ambiguous != nil ||
		r.Generation == "" || r.Lease == "" {
		return b.join("hangup not confirmed")
	}
	return nil
}

// ConfirmIdleAfterHangup closes the lease. The broker only reports the release
// after the idle reply has left it, so this is the boundary that makes a
// finished call verifiable instead of permanently uncertain.
func (b *brokerCell) ConfirmIdleAfterHangup(ctx context.Context) error {
	b.mu.Lock()
	lease := b.lease
	b.mu.Unlock()
	if lease == "" {
		return b.fail("no call lease to acknowledge")
	}
	r, e := b.status(ctx, lease)
	if e != nil {
		return e
	}
	if r.Final != "OK" || r.Calls == nil || len(r.Calls) != 0 || !r.LeaseReleased || r.Lease != lease {
		return b.join("idle not acknowledged against the call lease")
	}
	b.mu.Lock()
	b.lease = ""
	b.mu.Unlock()
	return nil
}

var _ CellController = (*brokerCell)(nil)
