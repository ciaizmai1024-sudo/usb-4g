package gateway

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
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

// brokerCell is currently usable only with the isolated PTY broker. The broker
// simulates dial/hangup but cannot release a post-hangup lease, so cleanup
// remains uncertain. Integration requires a generation-bound call lease;
// CLCC-to-Dial races incoming calls and must never run on a live device.
type brokerCell struct {
	client *BrokerClient
	poll   time.Duration
}

func newBrokerCell(c *BrokerClient) *brokerCell {
	return &brokerCell{client: c, poll: 300 * time.Millisecond}
}

// NewBrokerCell returns the broker-backed cellular controller used by the
// experimental gateway binary. Dialing and hangup remain gated by the broker's
// one-shot authorization, owner binding and call-identity latches.
func NewBrokerCell(c *BrokerClient) CellController { return newBrokerCell(c) }
func (b *brokerCell) calls(ctx context.Context) ([]cellCall, error) {
	r, e := b.client.request(ctx, "call.status", "")
	if e != nil {
		return nil, e
	}
	if r.Final != "OK" || r.Calls == nil || r.Connected != nil || r.Ambiguous != nil {
		return nil, errors.Join(ErrBrokerOutcomeUncertain, errors.New("invalid CLCC result"))
	}
	calls, err := parseCalls(r.Calls)
	if err != nil {
		return nil, errors.Join(ErrBrokerOutcomeUncertain, err)
	}
	return calls, nil
}
func (b *brokerCell) ConfirmIdle(ctx context.Context) error {
	c, e := b.calls(ctx)
	if e != nil {
		return e
	}
	if len(c) != 0 {
		return errors.New("cell not idle")
	}
	return nil
}
func (b *brokerCell) Dial(ctx context.Context, n string) error {
	if !allowedNumber.MatchString(n) {
		return errors.New("invalid number")
	}
	r, e := b.client.request(ctx, "call.dial", n)
	if e != nil {
		return e
	}
	if r.Final != "OK" || r.Calls == nil || len(r.Calls) != 0 || r.Connected != nil || r.Ambiguous != nil {
		return errors.Join(ErrBrokerOutcomeUncertain, errors.New("dial not confirmed"))
	}
	return nil
}
func (b *brokerCell) WaitActive(ctx context.Context) error {
	timer := time.NewTicker(b.poll)
	defer timer.Stop()
	for {
		calls, e := b.calls(ctx)
		if e != nil {
			return e
		}
		if len(calls) > 1 {
			return errors.New("multiple calls unsupported")
		}
		if len(calls) == 0 {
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
	r, e := b.client.request(ctx, "call.hangup", "")
	if e != nil {
		return e
	}
	if r.Final != "OK" || r.Calls == nil || len(r.Calls) != 0 || r.Connected != nil || r.Ambiguous != nil {
		return errors.Join(ErrBrokerOutcomeUncertain, errors.New("hangup not confirmed"))
	}
	return nil
}
func (b *brokerCell) ConfirmIdleAfterHangup(ctx context.Context) error { return b.ConfirmIdle(ctx) }

var _ CellController = (*brokerCell)(nil)
