package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// BrokerClient only speaks structured calls; it never opens the AT device.
// This client is NOT a production authorization boundary: no deployed broker
// provides the required atomic lease operations yet. IPC responses are treated
// as uncertain on transport failure, timeout, oversized input or bad schema.
type BrokerClient struct {
	path    string
	next    atomic.Uint64
	timeout time.Duration
	peerUID uint32
	peerPID int32
	local   func(context.Context, []byte) (json.RawMessage, error)
}

// NewLocalBrokerClient uses the same typed results and lease client as the
// legacy socket path, without another process or transport owner.
func NewLocalBrokerClient(timeout time.Duration, dispatch func(context.Context, []byte) (json.RawMessage, error)) *BrokerClient {
	return &BrokerClient{timeout: timeout, local: dispatch}
}

func NewBrokerClient(path string, timeout time.Duration) (*BrokerClient, error) {
	return NewBrokerClientForUID(path, timeout, uint32(os.Geteuid()))
}

// NewBrokerClientForUID expects the connected broker to have this effective
// UID. Unix credentials do not prove executable identity or lease ownership.
func NewBrokerClientForUID(path string, timeout time.Duration, uid uint32) (*BrokerClient, error) {
	return newBrokerClient(path, timeout, uid, 0)
}

// NewBrokerClientForProcess additionally pins a previously established local
// process ID. PID reuse is possible: callers still need generation/lease checks.
func NewBrokerClientForProcess(path string, timeout time.Duration, uid uint32, pid int32) (*BrokerClient, error) {
	if pid <= 0 {
		return nil, errors.New("invalid broker pid")
	}
	return newBrokerClient(path, timeout, uid, pid)
}
func newBrokerClient(path string, timeout time.Duration, uid uint32, pid int32) (*BrokerClient, error) {
	if !strings.HasPrefix(path, "/") || timeout <= 0 || timeout > 10*time.Second {
		return nil, errors.New("invalid broker path or timeout")
	}
	return &BrokerClient{path: path, timeout: timeout, peerUID: uid, peerPID: pid}, nil
}

// BrokerStatus reports only transport-level status from the experimental
// broker. Connected does not mean a modem call is idle or safe to dial.
type BrokerStatus struct {
	Connected       bool
	Ambiguous       bool
	Generation      string
	LeasePresent    bool
	UncertainReason string
	// FailureReason is the broker's own fail-closed stop reason (for example
	// "unclassified modem response"). It is a fixed identifier, never modem text.
	FailureReason string
}

// IncomingCall is the broker's latest normalized incoming-call snapshot.
// Caller is validated dialable-style text or empty; keep it out of logs.
type IncomingCall struct {
	EventID    string
	State      string
	Caller     string
	Generation string
}

// CallLease identifies a broker-owned cellular call and its device generation.
type CallLease struct {
	Token      string
	Generation string
}

func stringPointer(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// IncomingCall reads the broker's latest read-only URC snapshot. It does not
// answer, reserve or otherwise change modem call state.
func (b *BrokerClient) IncomingCall(ctx context.Context) (IncomingCall, error) {
	res, err := b.request(ctx, "call.incoming", "")
	if err != nil {
		return IncomingCall{}, err
	}
	if res.Final != "" || res.Calls != nil || res.Lines != nil || res.Lease != "" || res.LeaseReleased || res.DialPending ||
		res.UncertainReason != nil || res.Connected != nil || res.Ambiguous != nil || res.LeasePresent != nil ||
		res.EventID == nil || res.EventState == nil || res.Caller == nil || res.Generation == "" || res.CallEnded {
		return IncomingCall{}, errors.Join(ErrBrokerOutcomeUncertain, errors.New("invalid incoming-call snapshot"))
	}
	event := IncomingCall{EventID: *res.EventID, State: *res.EventState, Caller: *res.Caller, Generation: res.Generation}
	switch event.State {
	case "none", "busy":
		if event.EventID != "" || event.Caller != "" {
			return IncomingCall{}, errors.Join(ErrBrokerOutcomeUncertain, errors.New("invalid empty incoming-call snapshot"))
		}
	case "ringing", "ended":
		if !incomingEventIDPattern.MatchString(event.EventID) || (event.Caller != "" && !allowedNumber.MatchString(event.Caller)) {
			return IncomingCall{}, errors.Join(ErrBrokerOutcomeUncertain, errors.New("invalid incoming-call identity"))
		}
	default:
		return IncomingCall{}, errors.Join(ErrBrokerOutcomeUncertain, errors.New("invalid incoming-call state"))
	}
	return event, nil
}

var (
	incomingEventIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	callLeasePattern       = regexp.MustCompile(`^[0-9a-f]{24}$`)
)

// RejectIncoming rejects exactly the still-ringing event snapshot. A schema,
// transport, or broker failure is uncertain; do not blindly repeat CHUP.
func (b *BrokerClient) RejectIncoming(ctx context.Context, eventID string) (string, error) {
	if !incomingEventIDPattern.MatchString(eventID) {
		return "", errors.New("invalid incoming event ID")
	}
	res, err := b.requestWithEvent(ctx, "call.reject", "", "", "", eventID)
	if err != nil {
		return "", err
	}
	if res.Final != "OK" || res.Calls == nil || len(res.Calls) != 0 || res.Lease != "" || res.Generation == "" ||
		res.LeaseReleased || res.DialPending || res.IncomingEnded || res.CallEnded || res.Lines != nil || res.UncertainReason != nil ||
		res.Connected != nil || res.Ambiguous != nil || res.LeasePresent != nil || res.EventID != nil ||
		res.EventState != nil || res.Caller != nil {
		return "", errors.Join(ErrBrokerOutcomeUncertain, errors.New("incoming reject result unexpected"))
	}
	return res.Generation, nil
}

// AnswerIncoming answers exactly the still-ringing event snapshot and returns
// its broker lease. The result is uncertain on transport or schema failure;
// never blindly retry ATA after such an error.
func (b *BrokerClient) AnswerIncoming(ctx context.Context, eventID string) (CallLease, error) {
	if !incomingEventIDPattern.MatchString(eventID) {
		return CallLease{}, errors.New("invalid incoming event ID")
	}
	res, err := b.requestWithEvent(ctx, "call.answer", "", "", "", eventID)
	if err != nil {
		return CallLease{}, err
	}
	if res.Final != "OK" || res.Calls == nil || len(res.Calls) != 1 || !callLeasePattern.MatchString(res.Lease) ||
		res.Generation == "" || res.LeaseReleased || res.DialPending || res.IncomingEnded || res.CallEnded || res.Lines != nil ||
		res.Connected != nil || res.Ambiguous != nil || res.LeasePresent != nil || res.EventID != nil ||
		res.EventState != nil || res.Caller != nil {
		return CallLease{}, errors.Join(ErrBrokerOutcomeUncertain, errors.New("incoming answer result unexpected"))
	}
	calls, err := parseCalls(res.Calls)
	if err != nil || len(calls) != 1 || calls[0].dir != 1 || calls[0].state != 0 || calls[0].mode != 0 || calls[0].multiparty != 0 {
		return CallLease{}, errors.Join(ErrBrokerOutcomeUncertain, errors.New("incoming call not confirmed active"))
	}
	return CallLease{Token: res.Lease, Generation: res.Generation}, nil
}

func (b *BrokerClient) Status(ctx context.Context) (BrokerStatus, error) {
	res, err := b.request(ctx, "modem.status", "")
	if err != nil {
		return BrokerStatus{}, err
	}
	if res.Connected == nil || res.Ambiguous == nil || res.LeasePresent == nil || res.Generation == "" || res.Final != "" || res.Calls != nil {
		return BrokerStatus{}, errors.Join(ErrBrokerOutcomeUncertain, errors.New("invalid broker status"))
	}
	return BrokerStatus{Connected: *res.Connected, Ambiguous: *res.Ambiguous, Generation: res.Generation,
		LeasePresent: *res.LeasePresent, UncertainReason: stringPointer(res.UncertainReason),
		FailureReason: stringPointer(res.FailureReason)}, nil
}

type brokerRequest struct {
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Number  string `json:"number,omitempty"`
	Command string `json:"command,omitempty"`
	Lease   string `json:"lease,omitempty"`
	EventID string `json:"event_id,omitempty"`
}
type brokerResult struct {
	Final           string   `json:"final"`
	Calls           []string `json:"calls"`
	Lines           []string `json:"lines"`
	Lease           string   `json:"lease"`
	Generation      string   `json:"generation"`
	LeaseReleased   bool     `json:"lease_released"`
	DialPending     bool     `json:"dial_pending"`
	IncomingEnded   bool     `json:"incoming_ended,omitempty"`
	CallEnded       bool     `json:"call_ended,omitempty"`
	UncertainReason *string  `json:"uncertain_reason,omitempty"`
	Connected       *bool    `json:"connected,omitempty"`
	Ambiguous       *bool    `json:"ambiguous,omitempty"`
	LeasePresent    *bool    `json:"lease_present,omitempty"`
	FailureReason   *string  `json:"failure_reason,omitempty"`
	EventID         *string  `json:"event_id"`
	EventState      *string  `json:"state"`
	Caller          *string  `json:"caller"`
}
type brokerResponse struct {
	ID     uint64        `json:"id"`
	Result *brokerResult `json:"result"`
	Error  string        `json:"error"`
	// Reason is the broker's machine-readable cause (clcc_identity_rule, ...).
	// It carries no subscriber data.
	Reason string `json:"reason"`
}

// ErrBrokerOutcomeUncertain means a request may have reached the broker but
// no trustworthy result was obtained. Never retry a side-effecting operation
// solely because of this error; reconcile against an authenticated lease.
var ErrBrokerOutcomeUncertain = errors.New("broker operation outcome uncertain")

func (b *BrokerClient) request(ctx context.Context, method, number string) (brokerResult, error) {
	return b.requestWith(ctx, method, number, "", "")
}

// queryPattern mirrors the broker-side read-only allowlist. AT*REGRW keeps its
// case-sensitive operation letter, so the client must not upper-case commands.
var queryPattern = regexp.MustCompile(`^AT\+(?:CGMR|CSQ|COPS\?|CREG\?|CEREG\?|CGATT\?|CGDCONT\?)$`)

var verifiedRAMAddresses = map[string]bool{
	"802B06A8": true, "802EE5B4": true, "802EE5B8": true, "802EE5BC": true,
	"802B06AC": true, "802B06B0": true, "8030F2B8": true, "8030EA0C": true,
	"8030F2D4": true, "802B0EFC": true, "802B0F04": true, "802B111C": true, "802B1124": true,
	"7E40645C": true, "7E4064A8": true, "7E4064AC": true, "7E4064F8": true,
}

// reasonSafe accepts only our broker's machine-readable reason tokens, never
// free-form text that could carry subscriber data.
var reasonSafePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func reasonSafe(s string) bool { return reasonSafePattern.MatchString(s) }

func queryAllowed(command string) bool {
	if queryPattern.MatchString(command) {
		return true
	}
	const prefix = "AT*REGRW=r,"
	return strings.HasPrefix(command, prefix) && len(command) == len(prefix)+8 && verifiedRAMAddresses[strings.ToUpper(command[len(prefix):])]
}

// Query performs a bounded read-only AT round trip through the broker. It is
// deliberately not marked uncertain on transport failure: the modem state does
// not change, so the caller may retry or fail closed. Replies are upper-case
// ASCII lines already bounded by the broker.
func (b *BrokerClient) Query(ctx context.Context, command string) ([]string, error) {
	if !queryAllowed(command) {
		return nil, errors.New("query not permitted by client policy")
	}
	res, err := b.requestWith(ctx, "at.query", "", command, "")
	if err != nil {
		return nil, err
	}
	if res.Final != "OK" || res.Calls != nil || res.Connected != nil || res.Ambiguous != nil || res.Lines == nil {
		return nil, errors.New("query result schema unexpected")
	}
	if len(res.Lines) > 32 {
		return nil, errors.New("query reply too many lines")
	}
	for _, l := range res.Lines {
		if len(l) > 256 {
			return nil, errors.New("query line too long")
		}
	}
	return res.Lines, nil
}
func (b *BrokerClient) requestWith(ctx context.Context, method, number, command, lease string) (brokerResult, error) {
	return b.requestWithEvent(ctx, method, number, command, lease, "")
}

func (b *BrokerClient) requestWithEvent(ctx context.Context, method, number, command, lease, eventID string) (brokerResult, error) {
	var empty brokerResult
	uncertain := func(err error) (brokerResult, error) { return empty, errors.Join(ErrBrokerOutcomeUncertain, err) }
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	if b.local != nil {
		data, err := json.Marshal(brokerRequest{ID: b.next.Add(1), Method: method, Number: number, Command: command, Lease: lease, EventID: eventID})
		if err != nil {
			return empty, err
		}
		result, err := b.local(ctx, data)
		if err != nil {
			return empty, err
		}
		if err = json.Unmarshal(result, &empty); err != nil {
			return uncertain(errors.New("local broker returned invalid JSON"))
		}
		return empty, nil
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", b.path)
	if err != nil {
		return empty, err
	}
	defer conn.Close()
	if err = verifyBrokerPeer(conn, b.peerUID, b.peerPID); err != nil {
		return empty, fmt.Errorf("untrusted broker peer: %w", err)
	}
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return empty, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	id := b.next.Add(1)
	data, err := json.Marshal(brokerRequest{ID: id, Method: method, Number: number, Command: command, Lease: lease, EventID: eventID})
	if err != nil {
		return empty, err
	}
	data = append(data, '\n')
	if n, writeErr := conn.Write(data); writeErr != nil || n != len(data) {
		if writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		return uncertain(fmt.Errorf("broker request write: %w", writeErr))
	}
	reader := bufio.NewReaderSize(conn, 4096)
	line, prefix, err := reader.ReadLine()
	if err != nil {
		return uncertain(fmt.Errorf("broker reply: %w", err))
	}
	if prefix || len(line) > 4096 {
		return uncertain(errors.New("broker reply oversized"))
	}
	var res brokerResponse
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&res); err != nil {
		return uncertain(fmt.Errorf("malformed broker response: %w", err))
	}
	if err = dec.Decode(new(any)); err != io.EOF {
		return uncertain(errors.New("broker response trailing data"))
	}
	if res.ID != id {
		return uncertain(errors.New("broker response id mismatch"))
	}
	if res.Error != "" {
		if res.Result != nil {
			return uncertain(errors.New("broker response has both result and error"))
		}
		// A generic broker error does not state whether an AT write occurred.
		// The broker's free-form wording is not trusted; only a strict reason
		// token defined by our own broker is surfaced.
		if reasonSafe(res.Reason) {
			return uncertain(fmt.Errorf("broker rejected or failed request (%s)", res.Reason))
		}
		return uncertain(errors.New("broker rejected or failed request"))
	}
	if res.Result == nil {
		return uncertain(errors.New("broker result missing"))
	}
	return *res.Result, nil
}

// SocketInfo checks only local filesystem metadata. Connected peer UID is
// checked independently; neither check proves executable or lease identity.
func (b *BrokerClient) SocketInfo() error {
	info, e := os.Lstat(b.path)
	if e != nil {
		return e
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("broker path is not a socket")
	}
	return nil
}
