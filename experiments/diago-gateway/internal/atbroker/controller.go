package atbroker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

var controllerCLCC = regexp.MustCompile(`^\+CLCC:\s*([0-9]{1,3})\s*,\s*([01])\s*,\s*([0-5])\s*,\s*([0-9]{1,2})\s*,\s*([01])(?:\s*,([ -~]{0,128}))?\s*$`)
var controllerCaller = regexp.MustCompile(`^\+CLIP:\s*"(\+?[0-9]{3,15})"`)
var clccAddressCaller = regexp.MustCompile(`^\s*"(\+?[0-9]{3,15})"`)

// DialPolicy is an explicit PTY-broker policy. It does not change production
// config and must be selected by the caller of NewController.
type DialPolicy struct {
	AuthorizedNumber     string
	AllowAnyNumber       bool
	AllowIncomingActions bool
	// MaxCallSeconds triggers autonomous CLCC-verified cleanup; a live owner
	// retains the lease until it acknowledges the ended call. Linux also checks
	// process start identity for owner-death cleanup.
	MaxCallSeconds     int
	verifyBeforeHangup bool // enabled for unified sessions
	// HardwareCalls lifts the unified hardware monitor-only gate for dial,
	// answer, reject and hangup, and allows the fixed read-only AT*REGRW
	// verifier queries. It is only set by an explicit, time-boxed voice window.
	HardwareCalls bool
	// NotAfter, when set, refuses new dials and answers after that instant.
	// Hangup, status and reject are never refused so a call can always end.
	NotAfter time.Time
}

func (p DialPolicy) windowClosed() bool {
	return !p.NotAfter.IsZero() && !time.Now().Before(p.NotAfter)
}

type incomingSnapshot struct {
	EventID string
	State   string
	Caller  string
	EndedAt time.Time
}

// Controller connects the strict IPC scaffold to the Go AT core and lease
// primitives. It is an un-deployed prototype; incoming ATA/CHUP requires the
// explicit AllowIncomingActions opt-in. Watchdog behavior is covered by fake
// transports only; hardware and full Python parity remain unverified.
type Controller struct {
	setup           setupTrace
	engine          *atcore.Engine
	book            *LeaseBook
	generation      string
	policy          DialPolicy
	ctx             context.Context
	cancel          context.CancelFunc
	done            chan struct{}
	watchDone       chan struct{}
	gate            chan struct{}
	mu              sync.Mutex
	lease           *CallLease
	leaseEventID    string
	callDeadline    time.Time
	watchdogExpired bool
	watchdogCleaned bool
	incoming        incomingSnapshot
	pendingCaller   string
	dialUsed        bool
	failed          bool
	closed          bool
	onURC           func(string)
	urcSeen         uint64
	urcWake         chan struct{}
}

func NewController(engine *atcore.Engine, generation string, policy DialPolicy) (*Controller, error) {
	return newController(engine, generation, policy, nil)
}

func newController(engine *atcore.Engine, generation string, policy DialPolicy, onURC func(string)) (*Controller, error) {
	if engine == nil || generation == "" {
		return nil, errors.New("AT engine and device generation are required")
	}
	if policy.AuthorizedNumber != "" && !dialNumberPattern.MatchString(policy.AuthorizedNumber) {
		return nil, errors.New("invalid authorized destination")
	}
	if policy.MaxCallSeconds == 0 {
		policy.MaxCallSeconds = 3600
	}
	if policy.MaxCallSeconds < 1 || policy.MaxCallSeconds > 7200 {
		return nil, errors.New("call watchdog must be between 1 and 7200 seconds")
	}
	book, err := NewLeaseBook(generation)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Controller{engine: engine, book: book, generation: generation, policy: policy,
		ctx: ctx, cancel: cancel, done: make(chan struct{}), watchDone: make(chan struct{}), gate: make(chan struct{}, 1),
		incoming: incomingSnapshot{State: "none"}, onURC: onURC, urcWake: make(chan struct{}, 1)}
	go c.readURCs()
	go c.watchCalls()
	return c, nil
}

func (c *Controller) Handle(ctx context.Context, peer PeerIdentity, request Request) (json.RawMessage, error) {
	if ctx == nil {
		return nil, errors.New("request context is required")
	}
	switch request.Method {
	case "modem.status":
		return c.modemStatus()
	case "call.incoming":
		return c.callIncoming()
	}
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.ctx.Done():
		return nil, errors.New("broker controller is closed")
	}
	if err := c.available(); err != nil {
		return nil, err
	}
	switch request.Method {
	case "at.query":
		return c.query(ctx, request.Command)
	case "call.status":
		return c.callStatus(ctx, peer, request.Lease)
	case "call.dial":
		if c.policy.windowClosed() {
			return nil, errors.New("voice window closed")
		}
		return c.dial(ctx, peer, request.Number)
	case "call.hangup":
		return c.hangup(ctx, peer, request.Lease, false)
	case "call.answer":
		if !c.policy.AllowIncomingActions {
			return nil, errors.New("incoming cellular actions are disabled")
		}
		if c.policy.windowClosed() {
			return nil, errors.New("voice window closed")
		}
		return c.answerIncoming(ctx, peer, request.EventID)
	case "call.reject":
		if !c.policy.AllowIncomingActions {
			return nil, errors.New("incoming cellular actions are disabled")
		}
		return c.rejectIncoming(ctx, peer, request.EventID)
	default:
		return nil, errors.New("unsupported broker method")
	}
}

func (c *Controller) modemStatus() (json.RawMessage, error) {
	c.mu.Lock()
	leasePresent, failed, closed := c.lease != nil, c.failed, c.closed
	c.mu.Unlock()
	connected := !failed && !closed && c.engine.Available()
	ambiguous := !connected
	return marshalResult(map[string]any{
		"connected": connected, "ambiguous": ambiguous, "lease_present": leasePresent,
		"generation":       c.generation,
		"uncertain_reason": optionalReason(failed, "controller_state_uncertain"),
		"failure_reason":   optionalReason(!c.engine.Available(), "at_engine_unavailable"),
	})
}

func (c *Controller) callIncoming() (json.RawMessage, error) {
	c.mu.Lock()
	if c.incoming.State == "ended" && !c.incoming.EndedAt.IsZero() && time.Since(c.incoming.EndedAt) > 30*time.Second {
		c.incoming = incomingSnapshot{State: "none"}
	}
	snapshot := c.incoming
	busy := c.lease != nil || c.failed || c.closed
	c.mu.Unlock()
	if busy {
		snapshot = incomingSnapshot{State: "busy"}
	}
	return marshalResult(map[string]any{
		"event_id": snapshot.EventID, "state": snapshot.State, "caller": snapshot.Caller,
		"generation": c.generation,
	})
}

func optionalReason(yes bool, value string) any {
	if yes {
		return value
	}
	return nil
}

func (c *Controller) query(ctx context.Context, command string) (json.RawMessage, error) {
	if !queryAllowed(command) {
		return nil, errors.New("AT query is outside the read-only allowlist")
	}
	response, err := c.execute(ctx, atcore.Request{Command: command})
	if err != nil {
		return nil, err
	}
	if response.Final != "OK" {
		return nil, errors.New("AT query did not finish with OK")
	}
	lines := response.Lines
	if lines == nil {
		lines = []string{}
	}
	return marshalResult(map[string]any{"final": response.Final, "lines": lines})
}

func (c *Controller) callStatus(ctx context.Context, peer PeerIdentity, token string) (json.RawMessage, error) {
	c.mu.Lock()
	lease := c.lease
	c.mu.Unlock()
	if lease != nil {
		if err := c.book.VerifyCall(peer, c.generation, token, lease.Record); err != nil {
			return nil, err
		}
		c.mu.Lock()
		deadline := c.callDeadline
		c.mu.Unlock()
		_, _, hangupPending, _ := c.book.Snapshot()
		if !deadline.IsZero() && !time.Now().Before(deadline) && !hangupPending {
			c.mu.Lock()
			c.watchdogExpired = true
			c.mu.Unlock()
			if _, err := c.hangup(ctx, peer, token, true); err != nil {
				c.latchFailure()
				return nil, err
			}
			c.mu.Lock()
			c.watchdogCleaned = true
			c.mu.Unlock()
		}
	} else if token != "" {
		return nil, errors.New("no lease is held")
	}
	// A SIP CANCEL/BYE can arrive while the modem is returning CLCC. Once
	// admitted, finish this read-only poll under the controller lifetime,
	// holding the same gate through the final and preceding URCs. Otherwise
	// a late OK could cross into hangup, forcing retirement of the AT engine.
	// Do not detach dial, answer, hangup, SMS or the watchdog above.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	poll, stop := context.WithTimeout(c.ctx, 3*time.Second)
	defer stop()
	calls, err := c.readCLCC(poll)
	if err != nil {
		return nil, err
	}
	if lease != nil && lease.Record.Direction == 0 && ctx.Err() != nil {
		c.setup.add("poll_canceled")
	}
	result := map[string]any{"final": "OK", "calls": formatCalls(calls), "generation": c.generation}
	if lease != nil {
		result["lease"] = lease.Token
		if len(calls) == 0 {
			_, remoteEnded, hangupPending, _ := c.book.Snapshot()
			c.mu.Lock()
			watchdogExpired := c.watchdogExpired
			c.mu.Unlock()
			if remoteEnded || watchdogExpired {
				c.mu.Lock()
				incomingLease := c.leaseEventID != "" && lease.Record.Direction == 1
				c.mu.Unlock()
				if incomingLease {
					result["incoming_ended"] = true
				} else {
					result["call_ended"] = true
				}
			}
			if hangupPending && !watchdogExpired {
				result["lease_released"] = true
			}
		} else if len(calls) == 1 {
			if err := c.book.VerifyCall(peer, c.generation, token, calls[0]); err != nil {
				c.latchFailure()
				return nil, err
			}
		} else {
			c.latchFailure()
			return nil, errors.New("multiple cellular calls are not supported")
		}
	}
	if lease != nil && lease.Record.Direction == 0 && len(calls) == 1 && calls[0].State == 0 && ctx.Err() == nil {
		c.setup.add("active_confirmed")
	}
	// Never promote a canceled active-state poll into permission to start
	// media. A confirmed release still needs CommitResponse to retire it.
	// For pre-dial idle checks, return the verified snapshot; the coordinator
	// checks its own context again before dialing.
	if err := ctx.Err(); err != nil && lease != nil && result["lease_released"] != true {
		return nil, err
	}
	return marshalResult(result)
}

func (c *Controller) dial(ctx context.Context, peer PeerIdentity, number string) (json.RawMessage, error) {
	if !dialNumberPattern.MatchString(number) {
		return nil, errors.New("invalid dial destination")
	}
	c.mu.Lock()
	if c.lease != nil {
		c.mu.Unlock()
		return nil, errors.New("a cellular call lease already exists")
	}
	openAllowed := c.policy.AllowAnyNumber && dialNumberPattern.MatchString(number)
	pinnedAllowed := c.policy.AuthorizedNumber != "" && number == c.policy.AuthorizedNumber && !c.dialUsed
	if !openAllowed && !pinnedAllowed {
		c.mu.Unlock()
		return nil, errors.New("dial destination denied by broker policy")
	}
	c.mu.Unlock()
	idle, err := c.readCLCC(ctx)
	if err != nil {
		return nil, err
	}
	if len(idle) != 0 {
		return nil, errors.New("cellular line is not idle")
	}
	c.mu.Lock()
	if pinnedAllowed {
		c.dialUsed = true
	}
	c.mu.Unlock()
	c.setup.begin()
	response, err := c.execute(ctx, atcore.Request{Command: "ATD" + number + ";", AllowPostConnectOK: true})
	if err != nil {
		c.latchFailure()
		return nil, err
	}
	if response.Final != "OK" && response.Final != "CONNECT" {
		c.setup.add("dial_failed")
		return nil, errors.New("dial command was not accepted")
	}
	c.setup.add("dial_accepted")
	calls, err := c.readCLCC(ctx)
	if err != nil {
		c.latchFailure()
		return nil, err
	}
	if len(calls) != 1 || calls[0].Direction != 0 || !validActiveRecord(calls[0]) {
		c.latchFailure()
		return nil, errors.New("dialed call identity was not confirmed by CLCC")
	}
	lease, err := c.book.Grant(peer, calls[0])
	if err != nil {
		c.latchFailure()
		return nil, err
	}
	c.mu.Lock()
	c.lease = &lease
	c.leaseEventID = ""
	c.callDeadline = time.Now().Add(time.Duration(c.policy.MaxCallSeconds) * time.Second)
	c.watchdogExpired = false
	c.watchdogCleaned = false
	c.incoming = incomingSnapshot{State: "busy"}
	c.mu.Unlock()
	// Match the deployed IPC contract: dial acceptance returns no CLCC records;
	// callers must perform a lease-bound status query before treating the call
	// as active.
	return marshalResult(map[string]any{
		"final": response.Final, "calls": []string{}, "lease": lease.Token,
		"generation": c.generation,
	})
}

func (c *Controller) hangup(ctx context.Context, peer PeerIdentity, token string, watchdog bool) (json.RawMessage, error) {
	c.mu.Lock()
	lease := c.lease
	c.mu.Unlock()
	if lease == nil {
		return nil, errors.New("no call lease is held")
	}
	if lease.Record.Direction == 0 {
		c.setup.add("cleanup")
	}
	if c.policy.verifyBeforeHangup {
		if err := c.book.VerifyCall(peer, c.generation, token, lease.Record); err != nil {
			return nil, err
		}
		calls, err := c.readCLCC(ctx)
		if err != nil {
			return nil, err
		}
		switch len(calls) {
		case 0:
			if err := c.book.MarkRemoteEnd(peer, c.generation, token); err != nil {
				return nil, err
			}
		case 1:
			if err := c.book.VerifyCall(peer, c.generation, token, calls[0]); err != nil {
				return nil, c.clccFailure("call identity changed before hangup")
			}
		default:
			return nil, c.clccFailure("multiple calls before hangup")
		}
	}
	command, err := c.book.HangupPlan(peer, c.generation, token)
	if err != nil {
		return nil, err
	}
	if command == "AT+CHUP" {
		response, err := c.execute(ctx, atcore.Request{Command: command, AllowPostConnectOK: true})
		if err != nil || (response.Final != "OK" && response.Final != "NO CARRIER") {
			c.latchFailure()
			return nil, errors.New("cellular hangup was not confirmed")
		}
	}
	calls, err := c.readCLCC(ctx)
	if err != nil {
		c.latchFailure()
		return nil, err
	}
	if len(calls) != 0 {
		if len(calls) == 1 {
			if verifyErr := c.book.VerifyCall(peer, c.generation, token, calls[0]); verifyErr == nil {
				return nil, errors.New("cellular call remains active after hangup")
			}
		}
		c.latchFailure()
		return nil, errors.New("cellular call identity changed during hangup")
	}
	c.mu.Lock()
	if lease.Record.Direction == 1 && c.leaseEventID != "" && c.incoming.EventID == c.leaseEventID && c.incoming.State == "answered" {
		c.incoming.State = "ended"
		c.incoming.EndedAt = time.Now()
	}
	if !watchdog {
		c.watchdogExpired = false
		c.watchdogCleaned = true
	}
	c.mu.Unlock()
	return marshalResult(map[string]any{"final": "OK", "calls": []string{}, "lease": lease.Token, "generation": c.generation})
}

func (c *Controller) readCLCC(ctx context.Context) ([]CallRecord, error) {
	response, err := c.execute(ctx, atcore.Request{Command: "AT+CLCC", URCFinals: []string{"CONNECT", "NO CARRIER", "BUSY", "NO ANSWER", "NO DIALTONE"}})
	if err != nil {
		return nil, err
	}
	if response.Final != "OK" {
		return nil, c.clccFailure("CLCC query did not finish with OK")
	}
	if err := c.waitURCs(ctx, response.URCSequence); err != nil {
		return nil, err
	}
	if len(response.Lines) > 16 {
		return nil, c.clccFailure("too many CLCC records")
	}
	calls := make([]CallRecord, 0, len(response.Lines))
	seen := make(map[int]int, len(response.Lines))
	for _, line := range response.Lines {
		match := controllerCLCC.FindStringSubmatch(line)
		if match == nil {
			return nil, c.clccFailure("malformed CLCC record")
		}
		var call CallRecord
		if _, err := fmt.Sscanf(strings.Join(match[1:6], ","), "%d,%d,%d,%d,%d", &call.Index, &call.Direction, &call.State, &call.Mode, &call.Multiparty); err != nil {
			return nil, c.clccFailure("malformed CLCC fields")
		}
		if strings.Count(match[6], `"`)%2 != 0 {
			return nil, c.clccFailure("unbalanced CLCC address field")
		}
		call.Tag = CallTag([]byte(match[6]))
		if call.Direction == 1 && call.State == 4 {
			if m := clccAddressCaller.FindStringSubmatch(match[6]); m != nil {
				c.mu.Lock()
				if c.incoming.State == "ringing" && c.incoming.Caller == "" {
					c.incoming.Caller = m[1]
				}
				c.mu.Unlock()
			}
		}
		if prev, duplicate := seen[call.Index]; duplicate {
			// Some modems emit a URC +CLCC alongside AT+CLCC; keep the latest state.
			calls[prev] = call
			continue
		}
		seen[call.Index] = len(calls)
		calls = append(calls, call)
	}
	switch len(calls) {
	case 0:
		c.setup.add("clcc_empty")
	case 1:
		switch calls[0].State {
		case 0:
			c.setup.add("clcc_active")
		case 2:
			c.setup.add("clcc_dialing")
		case 3:
			c.setup.add("clcc_alerting")
		default:
			c.setup.add("clcc_other")
		}
	default:
		c.setup.add("clcc_multiple")
	}
	return calls, nil
}

func (c *Controller) clccFailure(message string) error {
	c.latchFailure()
	return errors.New(message)
}

func formatCalls(calls []CallRecord) []string {
	out := make([]string, len(calls))
	for i, call := range calls {
		out[i] = fmt.Sprintf("+CLCC: %d,%d,%d,%d,%d", call.Index, call.Direction, call.State, call.Mode, call.Multiparty)
	}
	return out
}

func (c *Controller) execute(ctx context.Context, request atcore.Request) (atcore.Response, error) {
	commandCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.engine.Execute(commandCtx, request)
}

func (c *Controller) waitURCs(ctx context.Context, through uint64) error {
	for {
		c.mu.Lock()
		seen := c.urcSeen
		c.mu.Unlock()
		if seen >= through {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return atcore.ErrUnavailable
		case <-c.urcWake:
		}
	}
}

func (c *Controller) readURCs() {
	defer close(c.done)
	for {
		line, err := c.engine.NextURC(c.ctx)
		if err != nil {
			if c.ctx.Err() == nil {
				c.latchFailure()
			}
			return
		}
		c.handleURC(line)
		if c.onURC != nil {
			c.onURC(line)
		}
		c.mu.Lock()
		c.urcSeen++
		c.mu.Unlock()
		select {
		case c.urcWake <- struct{}{}:
		default:
		}
	}
}

func (c *Controller) handleURC(line string) {
	c.setup.urc(line)
	upper := strings.ToUpper(strings.TrimSpace(line))
	if upper == "RING" || strings.HasPrefix(upper, "+CRING:") {
		var event [16]byte
		if _, err := rand.Read(event[:]); err != nil {
			c.latchFailure()
			return
		}
		c.mu.Lock()
		if c.lease == nil && !c.failed && !c.closed && c.incoming.State != "ringing" {
			c.incoming = incomingSnapshot{EventID: hex.EncodeToString(event[:]), State: "ringing", Caller: c.pendingCaller}
			c.pendingCaller = ""
		}
		c.mu.Unlock()
		return
	}
	if match := controllerCLCC.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
		if match[2] == "1" && match[3] == "4" {
			if cm := clccAddressCaller.FindStringSubmatch(match[6]); cm != nil {
				c.mu.Lock()
				if c.incoming.State == "ringing" {
					if c.incoming.Caller == "" {
						c.incoming.Caller = cm[1]
					}
				} else if c.lease == nil && !c.failed && !c.closed {
					c.pendingCaller = cm[1]
				}
				c.mu.Unlock()
			}
		}
		return
	}
	if match := controllerCaller.FindStringSubmatch(line); match != nil {
		c.mu.Lock()
		if c.incoming.State == "ringing" {
			c.incoming.Caller = match[1]
		}
		c.mu.Unlock()
		return
	}
	if upper == "NO CARRIER" || upper == "BUSY" || upper == "NO ANSWER" || upper == "NO DIALTONE" || strings.HasPrefix(upper, "+CEND:") {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.lease != nil {
			if err := c.book.MarkRemoteEnd(c.lease.Owner, c.generation, c.lease.Token); err != nil {
				c.failed = true
			}
			if c.lease.Record.Direction == 1 && c.leaseEventID != "" && c.incoming.EventID == c.leaseEventID && c.incoming.State == "answered" {
				c.incoming.State = "ended"
				c.incoming.EndedAt = time.Now()
			}
		} else if c.incoming.State == "ringing" {
			c.incoming.State = "ended"
			c.incoming.EndedAt = time.Now()
		}
		c.pendingCaller = ""
	}
}

func (c *Controller) CommitResponse(peer PeerIdentity, _ Request, result json.RawMessage) error {
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-c.ctx.Done():
		return errors.New("controller closed before response commit")
	}
	var confirmation struct {
		LeaseReleased bool   `json:"lease_released"`
		Lease         string `json:"lease"`
		Generation    string `json:"generation"`
	}
	if err := json.Unmarshal(result, &confirmation); err != nil || !confirmation.LeaseReleased {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	lease := c.lease
	if lease == nil || lease.Token != confirmation.Lease || confirmation.Generation != c.generation {
		c.failed = true
		return errors.New("lease release acknowledgement mismatch")
	}
	released, err := c.book.ConfirmIdle(peer, c.generation, lease.Token, nil)
	if err != nil || !released {
		c.failed = true
		return errors.New("lease idle acknowledgement failed")
	}
	c.lease = nil
	c.leaseEventID = ""
	c.callDeadline = time.Time{}
	c.watchdogExpired = false
	c.watchdogCleaned = false
	c.incoming = incomingSnapshot{State: "none"}
	return nil
}

func (c *Controller) available() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.failed || !c.engine.Available() {
		return errors.New("AT broker state is unavailable")
	}
	return nil
}

func (c *Controller) busyForSMS() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lease != nil || c.incoming.State == "ringing"
}

func (c *Controller) latchFailure() {
	c.mu.Lock()
	c.failed = true
	c.mu.Unlock()
}

func (c *Controller) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.cancel()
	c.mu.Unlock()
	err := c.engine.Close()
	<-c.done
	<-c.watchDone
	return err
}

func marshalResult(value any) (json.RawMessage, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, errors.New("cannot encode broker result")
	}
	return encoded, nil
}
