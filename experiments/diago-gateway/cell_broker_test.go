package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseCLCCStrict(t *testing.T) {
	cases := []struct {
		line string
		ok   bool
	}{{"+CLCC: 1,0,0,0,0", true}, {"+CLCC: 2,1,4,0,0,\"123456\",129", false}, {"+CLCC: 1,0,9,0,0", false}, {"+CLCC: 0,0,0,0,0", false}, {"+CLCC: 1,0,0,0,0 EVIL", false}, {"secret SMS", false}}
	for _, x := range cases {
		_, e := parseCalls([]string{x.line})
		if (e == nil) != x.ok {
			t.Fatalf("%q %v", x.line, e)
		}
	}
	if _, e := parseCalls([]string{"+CLCC: 1,0,0,0,0", "+CLCC: 1,0,0,0,0"}); e == nil {
		t.Fatal("duplicate")
	}
}
func TestBrokerCellAnswersOnlyAgainstTheEventGeneration(t *testing.T) {
	const eventID = "0123456789abcdef0123456789abcdef"
	const lease = "0123456789abcdef01234567"
	requestCh := make(chan brokerRequest, 1)
	path := fakeBroker(t, func(r brokerRequest) string {
		requestCh <- r
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 2,1,0,0,0"],"lease":%q,"generation":"g1"}}`, r.ID, lease)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	event := IncomingCall{EventID: eventID, State: "ringing", Caller: "+12025550123", Generation: "g1"}
	if err := cell.AnswerIncoming(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	request := <-requestCh
	if request.Method != "call.answer" || request.EventID != eventID {
		t.Fatalf("answer not tied to broker event: %#v", request)
	}
	if cell.lease != lease || cell.generation != "g1" || cell.answering {
		t.Fatalf("answer lease not owned: lease=%q generation=%q answering=%v", cell.lease, cell.generation, cell.answering)
	}
}

func TestBrokerCellReportsConfirmedIncomingRemoteEnd(t *testing.T) {
	const eventID = "0123456789abcdef0123456789abcdef"
	const lease = "0123456789abcdef01234567"
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.answer":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 1,1,0,0,0"],"lease":%q,"generation":"g1"}}`, r.ID, lease)
		case "call.status":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"incoming_ended":true,"lease":%q,"generation":"g1"}}`, r.ID, lease)
		default:
			return fmt.Sprintf(`{"id":%d,"error":"unexpected"}`, r.ID)
		}
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	event := IncomingCall{EventID: eventID, State: "ringing", Generation: "g1"}
	if err := cell.AnswerIncoming(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	ended, err := cell.IncomingEnded(context.Background())
	if err != nil || !ended {
		t.Fatalf("IncomingEnded() = %v, %v", ended, err)
	}
}

func TestBrokerCellRejectsAndChecksGeneration(t *testing.T) {
	const eventID = "0123456789abcdef0123456789abcdef"
	var requests atomic.Int32
	path := fakeBroker(t, func(r brokerRequest) string {
		requests.Add(1)
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"generation":"g1"}}`, r.ID)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	event := IncomingCall{EventID: eventID, State: "ringing", Generation: "g1"}
	if err := cell.RejectIncoming(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if cell.generation != "g1" || cell.answering {
		t.Fatalf("reject did not preserve generation: %+v", cell)
	}

	mismatch := newBrokerCell(client)
	mismatch.generation = "g2"
	if err := mismatch.RejectIncoming(context.Background(), event); !errors.Is(err, ErrBrokerOutcomeUncertain) {
		t.Fatalf("generation mismatch was not rejected: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("mismatched event reached broker: %d requests", requests.Load())
	}
}

func TestBrokerCellAnswerUncertaintyLocksLine(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"error":"ambiguous"}`, r.ID) })
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	event := IncomingCall{EventID: "0123456789abcdef0123456789abcdef", State: "ringing", Generation: "g1"}
	if err := cell.AnswerIncoming(context.Background(), event); !errors.Is(err, ErrBrokerOutcomeUncertain) {
		t.Fatalf("uncertain ATA result accepted: %v", err)
	}
	if err := cell.locked(); !errors.Is(err, ErrBrokerOutcomeUncertain) {
		t.Fatalf("uncertain answer did not lock line: %v", err)
	}
}

func TestBrokerCellRejectsMissingOrConflictingCallList(t *testing.T) {
	for _, result := range []string{`{"final":"OK"}`, `{"final":"OK","calls":null}`, `{"final":"OK","calls":[],"connected":true}`, `{"final":"OK","calls":[],"generation":""}`} {
		t.Run(result, func(t *testing.T) {
			path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":%s}`, r.ID, result) })
			client, _ := NewBrokerClient(path, time.Second)
			cell := newBrokerCell(client)
			if e := cell.ConfirmIdle(context.Background()); !errors.Is(e, ErrBrokerOutcomeUncertain) {
				t.Fatalf("malformed result accepted as idle: %v", e)
			}
		})
	}
}
func TestBrokerCellRejectsMissingDialResultList(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":{"final":"OK"}}`, r.ID) })
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	if e := cell.Dial(context.Background(), "10010"); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatal("missing result list accepted", e)
	}
}
func TestBrokerCellWaitsForAFreshDialToAppear(t *testing.T) {
	var statuses atomic.Int32
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.dial":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"l1","generation":"g1"}}`, r.ID)
		case "call.status":
			if statuses.Add(1) == 1 {
				return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"dial_pending":true,"lease":"l1","generation":"g1"}}`, r.ID)
			}
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 1,0,0,0,0"],"lease":"l1","generation":"g1"}}`, r.ID)
		}
		return fmt.Sprintf(`{"id":%d,"error":"disabled"}`, r.ID)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cell.Dial(ctx, "10010"); err != nil {
		t.Fatal(err)
	}
	if err := cell.WaitActive(ctx); err != nil {
		t.Fatalf("the pending dial window was not tolerated: %v", err)
	}
	if got := statuses.Load(); got < 2 {
		t.Fatalf("statuses observed: %d", got)
	}
}

func TestBrokerCellStillFailsOnEmptyCallListWithoutPending(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.dial":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"l1","generation":"g1"}}`, r.ID)
		case "call.status":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"l1","generation":"g1"}}`, r.ID)
		}
		return fmt.Sprintf(`{"id":%d,"error":"disabled"}`, r.ID)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := cell.Dial(ctx, "10010"); err != nil {
		t.Fatal(err)
	}
	if err := cell.WaitActive(ctx); err == nil || errors.Is(err, ErrBrokerOutcomeUncertain) {
		t.Fatalf("an empty call list must end the wait with a definite error, got %v", err)
	}
}

func TestBrokerCellStateAndSafety(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.status":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 1,0,0,0,0"],"generation":"g1"}}`, r.ID)
		default:
			return fmt.Sprintf(`{"id":%d,"error":"disabled"}`, r.ID)
		}
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	if e := cell.WaitActive(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := cell.ConfirmIdle(context.Background()); e == nil {
		t.Fatal("active treated idle")
	}
	if e := cell.Dial(context.Background(), "123;AT+CMGD=1"); e == nil {
		t.Fatal("unsafe number")
	}
	if e := cell.Dial(context.Background(), "10010"); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatal("fake broker allowed dial", e)
	}
}

func TestBrokerCellLeaseLifecycle(t *testing.T) {
	var sawLease, sawHangupLease, sawAckLease string
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.status":
			sawLease = r.Lease
			if r.Lease == "L1" {
				return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"L1","lease_released":true,"generation":"g1"}}`, r.ID)
			}
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"generation":"g1"}}`, r.ID)
		case "call.dial":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"L1","generation":"g1"}}`, r.ID)
		case "call.hangup":
			sawHangupLease = r.Lease
			if r.Lease == "" {
				return fmt.Sprintf(`{"id":%d,"error":"call lease mismatch"}`, r.ID)
			}
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"L1","generation":"g1"}}`, r.ID)
		}
		return fmt.Sprintf(`{"id":%d,"error":"disabled"}`, r.ID)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	if e := cell.ConfirmIdle(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := cell.Dial(context.Background(), "10010"); e != nil {
		t.Fatal(e)
	}
	if e := cell.Hangup(context.Background()); e != nil {
		t.Fatal(e)
	}
	if sawHangupLease != "L1" {
		t.Fatalf("hangup presented lease %q", sawHangupLease)
	}
	if e := cell.ConfirmIdleAfterHangup(context.Background()); e != nil {
		t.Fatal(e)
	}
	if sawAckLease != "L1" && sawLease != "L1" {
		t.Fatalf("idle acknowledgement did not carry the lease: %q", sawLease)
	}
	// The lease is closed, so the line may be used again by policy alone.
	if e := cell.ConfirmIdle(context.Background()); e != nil {
		t.Fatal(e)
	}
}

func TestBrokerCellIdleWithoutLeaseAckStaysUncertain(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.dial":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"L9","generation":"g1"}}`, r.ID)
		case "call.hangup":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"L9","generation":"g1"}}`, r.ID)
		case "call.status":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":"L9","generation":"g1"}}`, r.ID)
		}
		return fmt.Sprintf(`{"id":%d,"error":"disabled"}`, r.ID)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	if e := cell.Dial(context.Background(), "10010"); e != nil {
		t.Fatal(e)
	}
	if e := cell.Hangup(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := cell.ConfirmIdleAfterHangup(context.Background()); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatalf("lease without release flag accepted: %v", e)
	}
	if e := cell.ConfirmIdle(context.Background()); e == nil {
		t.Fatal("locked line accepted new work")
	}
}

func TestBrokerCellGenerationChangeLocksLine(t *testing.T) {
	calls := 0
	path := fakeBroker(t, func(r brokerRequest) string {
		calls++
		gen := "g1"
		if calls > 1 {
			gen = "g2"
		}
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"generation":%q}}`, r.ID, gen)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	if e := cell.ConfirmIdle(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := cell.ConfirmIdle(context.Background()); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatalf("generation change accepted: %v", e)
	}
	if e := cell.Dial(context.Background(), "10010"); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatalf("dial after generation change accepted: %v", e)
	}
}

func TestBrokerCellDialRequiresLease(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string {
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"generation":"g1"}}`, r.ID)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	if e := cell.Dial(context.Background(), "10010"); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatalf("dial without lease accepted: %v", e)
	}
	if e := cell.Hangup(context.Background()); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatalf("hangup without lease accepted: %v", e)
	}
}

// A voice-domain dial may be answered with CONNECT rather than OK. That is
// still proof ATD was accepted; the CLCC read below decides whether a call
// exists, so the lease must be taken without locking the line.
func TestBrokerCellAcceptsConnectDialFinal(t *testing.T) {
	const lease = "0123456789abcdef01234567"
	path := fakeBroker(t, func(r brokerRequest) string {
		if r.Method != "call.dial" || r.Number != "10010" {
			return fmt.Sprintf(`{"id":%d,"error":"unexpected"}`, r.ID)
		}
		return fmt.Sprintf(`{"id":%d,"result":{"final":"CONNECT","calls":[],"lease":%q,"generation":"g1"}}`, r.ID, lease)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	if err := cell.Dial(context.Background(), "10010"); err != nil {
		t.Fatalf("CONNECT dial final rejected: %v", err)
	}
	if cell.lease != lease || cell.broken != "" {
		t.Fatalf("dial state: lease=%q broken=%q", cell.lease, cell.broken)
	}
}

// A query disturbed by call progress is a bounded retry, and it must never be
// read as evidence that the call disappeared.
func TestBrokerCellRetriesQueryDisturbedByCallProgress(t *testing.T) {
	const lease = "0123456789abcdef01234567"
	var queries atomic.Int32
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.dial":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"CONNECT","calls":[],"lease":%q,"generation":"g1"}}`, r.ID, lease)
		case "call.status":
			if queries.Add(1) <= 2 {
				return fmt.Sprintf(`{"id":%d,"error":"call state changed during query","reason":"call_progress_during_query"}`, r.ID)
			}
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 1,0,0,0,0"],"lease":%q,"generation":"g1"}}`, r.ID, lease)
		default:
			return fmt.Sprintf(`{"id":%d,"error":"unexpected"}`, r.ID)
		}
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	cell.poll = 5 * time.Millisecond
	if err := cell.Dial(context.Background(), "10010"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := cell.WaitActive(ctx); err != nil {
		t.Fatalf("disturbed queries not tolerated: %v (queries=%d)", err, queries.Load())
	}
	if queries.Load() < 3 {
		t.Fatalf("expected at least three status queries, got %d", queries.Load())
	}
	if cell.broken != "" {
		t.Fatalf("line must stay unlocked: %q", cell.broken)
	}
}

// The retry allowance is bounded: a persistently disturbed query still ends in
// an uncertain line rather than an endless poll.
func TestBrokerCellBoundsQueryInvalidationRetries(t *testing.T) {
	const lease = "0123456789abcdef01234567"
	path := fakeBroker(t, func(r brokerRequest) string {
		if r.Method == "call.dial" {
			return fmt.Sprintf(`{"id":%d,"result":{"final":"CONNECT","calls":[],"lease":%q,"generation":"g1"}}`, r.ID, lease)
		}
		return fmt.Sprintf(`{"id":%d,"error":"call state changed during query","reason":"call_progress_during_query"}`, r.ID)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	cell.poll = time.Millisecond
	if err := cell.Dial(context.Background(), "10010"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := cell.WaitActive(ctx); err == nil {
		t.Fatal("a permanently disturbed query sequence must not report active")
	}
}

func TestBrokerCellReportsConfirmedOutgoingRemoteEnd(t *testing.T) {
	const lease = "0123456789abcdef01234567"
	var statusCalls atomic.Int32
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.status":
			statusCalls.Add(1)
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"call_ended":true,"lease":%q,"generation":"g1"}}`, r.ID, lease)
		default:
			return fmt.Sprintf(`{"id":%d,"error":"unexpected"}`, r.ID)
		}
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	cell.generation = "g1"
	cell.lease = lease
	ended, err := cell.OutgoingEnded(context.Background())
	if err != nil || !ended {
		t.Fatalf("outgoing remote end = %v, %v", ended, err)
	}
	if statusCalls.Load() != 1 {
		t.Fatalf("status calls=%d want=1", statusCalls.Load())
	}
}

func TestBrokerCellRejectsUnconfirmedEmptyOutgoingStatus(t *testing.T) {
	const lease = "0123456789abcdef01234567"
	path := fakeBroker(t, func(r brokerRequest) string {
		return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[],"lease":%q,"generation":"g1"}}`, r.ID, lease)
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	cell.generation = "g1"
	cell.lease = lease
	ended, err := cell.OutgoingEnded(context.Background())
	if err == nil || ended {
		t.Fatalf("unconfirmed empty status returned %v, %v", ended, err)
	}
	if cell.broken == "" {
		t.Fatal("unconfirmed call end must lock the controller")
	}
}
