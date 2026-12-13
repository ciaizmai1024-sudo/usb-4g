//go:build linux

package atbroker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"example.com/usb4g/diago-gateway/internal/atcore"
	"example.com/usb4g/diago-gateway/internal/sms"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for !cond() {
		select {
		case <-ticker.C:
		case <-timer.C:
			t.Fatal("condition timed out")
		}
	}
}

func startHub(t *testing.T, hub *Hub, modem *fakemodem.Modem, mock bool) (context.Context, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- hub.Serve(ctx, modem, mock, DialPolicy{AllowAnyNumber: true, AllowIncomingActions: true})
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("session workers did not stop")
		}
	})
	return ctx, done
}

type localResult struct {
	Generation string `json:"generation"`
	EventID    string `json:"event_id"`
	Caller     string `json:"caller"`
	Lease      string `json:"lease"`
	State      string `json:"state"`
	Released   bool   `json:"lease_released"`
}

func hubRequest(ctx context.Context, h *Hub, gen string, req Request) (localResult, error) {
	var out localResult
	raw, err := h.Handle(ctx, gen, req)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

func TestUnifiedSMSAndDialNeverInterleave(t *testing.T) {
	pause := make(chan struct{})
	m := fakemodem.New(fakemodem.Options{PauseSubmit: pause})
	h := new(Hub)
	ctx, _ := startHub(t, h, m, true)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	g := h.ReadyGeneration()
	id, err := h.EnqueueSMS("+1234567890", "你好")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return slices.Contains(m.Commands(), "PDU+CTRL-Z") })
	// Ensure a high-priority dial is pending while the complete SMS transaction
	// still owns the line. A second request will encounter the first lease.
	call := func() (localResult, error) {
		return hubRequest(ctx, h, g, Request{Method: "call.dial", Number: "10002"})
	}
	type result struct {
		r   localResult
		err error
	}
	dial := make(chan result, 2)
	for range 2 {
		go func() { r, e := call(); dial <- result{r, e} }()
	}
	eventually(t, func() bool { return len(h.session(g).queue.high) == 2 })
	if slices.Contains(m.Commands(), "ATD10002;") {
		t.Fatal("dial crossed SMS boundary")
	}
	close(pause)
	first, second := <-dial, <-dial
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || second.err == nil || first.r.Lease == "" {
		t.Fatalf("lease results: %+v %+v", first, second)
	}
	cmds := m.Commands()
	if slices.Index(cmds, "AT+CMGF=1") > slices.Index(cmds, "ATD10002;") || slices.Index(cmds, "AT+CMGF=1") == -1 {
		t.Fatalf("SMS mode not restored before dial: %v", cmds)
	}
	if st, _ := h.SMSStatus(id); st.State != SMSSubmitted {
		t.Fatal(st)
	}
	if err := m.Inject(ctx, "\r\n+CMTI: \"SM\",7\r\n+CREG: 1\r\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return h.Health().SMSReads == 1 && h.Health().NetworkEvents == 1 })
	if !slices.Contains(m.Commands(), "AT+CMGR=7") {
		t.Fatal("no stored SMS read during mock call")
	}
	if _, err := hubRequest(ctx, h, g, Request{Method: "call.hangup", Lease: first.r.Lease}); err != nil {
		t.Fatal(err)
	}
	st, err := hubRequest(ctx, h, g, Request{Method: "call.status", Lease: first.r.Lease})
	if err != nil || !st.Released {
		t.Fatalf("release: %+v %v", st, err)
	}
}

func TestUnifiedRingAndPDUWhileSending(t *testing.T) {
	pause := make(chan struct{})
	m := fakemodem.New(fakemodem.Options{PauseSubmit: pause})
	h := new(Hub)
	ctx, _ := startHub(t, h, m, true)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	g := h.ReadyGeneration()
	id, err := h.EnqueueSMS("+1234567890", "AT test")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return slices.Contains(m.Commands(), "PDU+CTRL-Z") })
	if err = m.Ring(ctx); err != nil {
		t.Fatal(err)
	}
	if err = m.Inject(ctx, "\r\n+CMT: ,28\r\n+CGREG: 1\r\n00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5\r\n"); err != nil {
		t.Fatal(err)
	}
	var event localResult
	eventually(t, func() bool {
		event, _ = hubRequest(ctx, h, g, Request{Method: "call.incoming"})
		return event.State == "ringing" && event.Caller == "10001"
	})
	result := make(chan localResult, 1)
	failure := make(chan error, 1)
	go func() {
		r, e := hubRequest(ctx, h, g, Request{Method: "call.answer", EventID: event.EventID})
		result <- r
		failure <- e
	}()
	eventually(t, func() bool { return len(h.session(g).queue.high) == 1 })
	close(pause)
	answer, err := <-result, <-failure
	if err != nil || answer.Lease == "" {
		t.Fatalf("answer: %+v %v", answer, err)
	}
	eventually(t, func() bool { return h.Health().SMSReads == 1 && h.Health().NetworkEvents == 1 })
	if s, _ := h.SMSStatus(id); s.State != SMSSubmitted {
		t.Fatal(s)
	}
	if err = m.End(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = hubRequest(ctx, h, g, Request{Method: "call.hangup", Lease: answer.Lease}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(m.Commands(), "AT+CHUP") {
		t.Fatal("hangup written after remote call ended")
	}
}

func TestUnifiedLostResultsAndNewGeneration(t *testing.T) {
	for _, smsFault := range []bool{true, false} {
		name := "dial"
		if smsFault {
			name = "sms"
		}
		t.Run(name, func(t *testing.T) {
			h := &Hub{mockSMSTimeout: 120 * time.Millisecond}
			m := fakemodem.New(fakemodem.Options{DropSMSFinal: smsFault, DropDialFinal: !smsFault})
			ctx, done := startHub(t, h, m, true)
			eventually(t, func() bool { return h.ReadyGeneration() != "" })
			old := h.ReadyGeneration()
			var id uint64
			if smsFault {
				var err error
				id, err = h.EnqueueSMS("+1234567890", "test")
				if err != nil {
					t.Fatal(err)
				}
			} else {
				dialCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
				defer cancel()
				if _, err := hubRequest(dialCtx, h, old, Request{Method: "call.dial", Number: "10002"}); !errors.Is(err, atcore.ErrUncertain) {
					t.Fatalf("dial outcome: %v", err)
				}
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("failed generation stayed alive")
			}
			if smsFault {
				if st, _ := h.SMSStatus(id); st.State != SMSUnknown || !st.ReferenceSeen || st.AcceptedParts != 0 {
					t.Fatal(st)
				}
			}
			next := fakemodem.New(fakemodem.Options{})
			if err := next.Ring(ctx); err != nil {
				t.Fatal(err)
			} // unowned call already present
			ctx2, _ := startHub(t, h, next, true)
			eventually(t, func() bool { return slices.Contains(next.Commands(), "AT+CLCC") })
			if h.ReadyGeneration() != "" {
				t.Fatal("published unreconciled generation")
			}
			if err := next.End(ctx2); err != nil {
				t.Fatal(err)
			}
			eventually(t, func() bool { return h.ReadyGeneration() != "" })
			if h.ReadyGeneration() == old || h.Health().GenerationChanges != 1 {
				t.Fatal(h.Health())
			}
			if _, err := hubRequest(ctx2, h, old, Request{Method: "call.dial", Number: "10002"}); !errors.Is(err, ErrOffline) {
				t.Fatalf("old transaction: %v", err)
			}
			for _, cmd := range next.Commands() {
				if strings.HasPrefix(cmd, "ATD") || strings.HasPrefix(cmd, "AT+CMGS") || cmd == "AT+CHUP" {
					t.Fatalf("replayed side effect: %s", cmd)
				}
			}
		})
	}
}

func TestUnifiedQueueOverflowAndDisconnect(t *testing.T) {
	pause := make(chan struct{})
	h := new(Hub)
	m := fakemodem.New(fakemodem.Options{PauseSubmit: pause})
	ctx, done := startHub(t, h, m, true)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	first, err := h.EnqueueSMS("10000", "test")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return slices.Contains(m.Commands(), "PDU+CTRL-Z") })
	for range 16 {
		if _, err = h.EnqueueSMS("10000", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = h.EnqueueSMS("10000", "test"); !errors.Is(err, ErrBusy) {
		t.Fatalf("unbounded queue: %v", err)
	}
	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",3\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("overflow did not end generation")
	}
	if !h.Health().ResyncRequired {
		t.Fatal(h.Health())
	}
	if state, _ := h.SMSStatus(first); state.State != SMSUnknown {
		t.Fatal(state)
	}
	if state, _ := h.SMSStatus(first + 1); state.State != SMSFailed {
		t.Fatal(state)
	}
}

func TestUnifiedCanceledQueuedDialDoesNotWriteAndHighWins(t *testing.T) {
	pause := make(chan struct{})
	h := new(Hub)
	m := fakemodem.New(fakemodem.Options{PauseSubmit: pause})
	ctx, _ := startHub(t, h, m, true)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	g := h.ReadyGeneration()
	if _, err := h.EnqueueSMS("10001", "test"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return slices.Contains(m.Commands(), "PDU+CTRL-Z") })
	normal, err := h.EnqueueSMS("10001", "next")
	if err != nil {
		t.Fatal(err)
	}
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	canceled := make(chan error, 1)
	go func() {
		_, err := hubRequest(callCtx, h, g, Request{Method: "call.dial", Number: "10002"})
		canceled <- err
	}()
	eventually(t, func() bool { return len(h.session(g).queue.high) == 1 })
	cancel()
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Fatalf("queued CANCEL: %v", err)
	}
	live := make(chan error, 1)
	go func() { _, err := hubRequest(ctx, h, g, Request{Method: "call.dial", Number: "10003"}); live <- err }()
	eventually(t, func() bool { return len(h.session(g).queue.high) == 2 })
	close(pause)
	if err := <-live; err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { s, _ := h.SMSStatus(normal); return s.State == SMSSubmitted })
	cmds := m.Commands()
	dialIndex := slices.Index(cmds, "ATD10003;")
	if slices.Contains(cmds, "ATD10002;") || dialIndex < 0 || !slices.Contains(cmds[dialIndex:], "PDU+CTRL-Z") {
		t.Fatal(cmds)
	}
}

func TestUnifiedHardwareModeRefusesSideEffects(t *testing.T) {
	h := new(Hub)
	m := fakemodem.New(fakemodem.Options{})
	ctx, _ := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	if _, err := h.EnqueueSMS("10000", "test"); err == nil {
		t.Fatal("hardware SMS enabled")
	}
	if _, err := hubRequest(ctx, h, "", Request{Method: "call.dial", Number: "10002"}); err == nil {
		t.Fatal("hardware dialing enabled")
	}
	if !slices.Equal(m.Commands(), []string{"AT", "AT+CLCC"}) {
		t.Fatal(m.Commands())
	}
}

// Hardware mode must not consume a persisted queue or read a notified SMS
// until separate real-device authorization is implemented and enabled.
func TestCapabilityProbeUsesFixedReadOnlyCommands(t *testing.T) {
	h := new(Hub)
	m := fakemodem.New(fakemodem.Options{})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	report, err := h.ProbeCapabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.Generation != h.ReadyGeneration() || len(report.Results) != len(capabilityQueries) {
		t.Fatal("invalid report")
	}
	sawSignal, sawUnsupported := false, false
	for _, r := range report.Results {
		if r.Command == "AT+CSQ" && r.Outcome == "ok" && slices.Equal(r.Lines, []string{"+CSQ: 18,99"}) {
			sawSignal = true
		}
		if r.Outcome == "error" {
			sawUnsupported = true
		}
	}
	if !sawSignal || !sawUnsupported {
		t.Fatal("expected supported and optional unsupported results")
	}
	snapshot := h.Capabilities()
	if snapshot == nil || snapshot.Generation != report.Generation {
		t.Fatal("missing snapshot")
	}
	report.Results[0].Outcome = "modified"
	snapshot.Results[0].Outcome = "modified"
	if h.Capabilities().Results[0].Outcome == "modified" {
		t.Fatal("snapshot alias")
	}
	expected := append([]string{"AT", "AT+CLCC"}, capabilityQueries...)
	if _, err = h.RefreshModemStatus(ctx); err != nil {
		t.Fatal(err)
	}
	expected = append(expected, dynamicQueries...)
	if !slices.Equal(m.Commands(), expected) {
		t.Fatal("unexpected command sequence")
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("generation stayed active")
	}
	if h.Capabilities() != nil {
		t.Fatal("stale disconnected snapshot")
	}
	if _, err = h.ProbeCapabilities(ctx); !errors.Is(err, ErrOffline) {
		t.Fatal("disconnected probe succeeded")
	}
}

func TestHardwareDurableSMSRemainsDisabled(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := &Hub{Store: store}
	m := fakemodem.New(fakemodem.Options{})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	id, err := store.Enqueue(ctx, "hardware-gate-test", "10001", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.DispatchOutbox(ctx); !errors.Is(err, ErrOffline) {
		t.Fatalf("dispatch: %v", err)
	}
	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",7\r\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return h.Health().SMSNotices == 1 })
	page, err := store.Messages(ctx, 0, 10)
	if err != nil || len(page) != 1 || page[0].ID != id || page[0].State != "queued" {
		t.Fatalf("queue changed: %v", err)
	}
	if !slices.Equal(m.Commands(), []string{"AT", "AT+CLCC"}) {
		t.Fatal("hardware SMS command issued")
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("generation stayed active")
	}
}

func TestDurableMockDispatchAndReceiver(t *testing.T) {
	path := t.TempDir()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := smsstore.Open(context.Background(), filepath.Join(path, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := &Hub{Store: s}
	m := fakemodem.New(fakemodem.Options{DropSMSFinal: true})
	ctx, done := startHub(t, h, m, true)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	if err = m.Inject(ctx, "\r\n+CMTI: \"SM\",7\r\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return h.Health().SMSReads == 1 })
	id, err := s.Enqueue(ctx, "durable-mock-test", "10001", "测试")
	if err != nil {
		t.Fatal(err)
	}
	job, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	if err = h.DispatchOutbox(job); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("failed transport not closed")
	}
	page, err := s.Messages(ctx, 0, 10)
	if err != nil || len(page) != 1 || page[0].ID != id || page[0].State != "unknown" {
		t.Fatal(page, err)
	}
	if _, err = s.ClaimNext(ctx, "other"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("unknown was requeued", err)
	}
	for _, cmd := range m.Commands() {
		if strings.HasPrefix(cmd, "AT+CMGD") {
			t.Fatal("SMS was deleted")
		}
	}
}

func TestHistoryImportFakeModemExplicitAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const single = "00000A9121436587090008421020304050230463A56536"
	if _, err = sms.ParsePDU(single); err != nil {
		t.Fatal(err)
	}
	const part = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	m := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: []string{single, single, "FFFFFFFFFFFF", strings.Replace(part, "050003300201", "050003300202", 1), part}})
	h := &Hub{Store: store}
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	profile := strings.Repeat("a", 64)
	if _, err = h.ImportHistory(ctx, profile, false); err == nil {
		t.Fatal("unauthorized import accepted")
	}
	if !slices.Equal(m.Commands(), []string{"AT", "AT+CLCC"}) {
		t.Fatal("unauthorized request issued AT")
	}
	first, err := h.ImportHistory(ctx, profile, true)
	if err != nil {
		t.Fatal(err)
	}
	if first.Records != 5 || first.DecodeFailed != 1 || first.SavedMessages != 3 || first.NewRecords != 5 || first.Duplicates != 0 || first.UCS2 != 4 || first.ChineseMessages != 3 || first.LongTotal != 1 || first.LongComplete != 1 || first.LongIncomplete != 0 || first.Unread != 5 {
		t.Fatalf("unexpected import counts: %+v", first)
	}
	rows, err := store.Messages(ctx, 0, 10)
	if err != nil || len(rows) != 3 {
		t.Fatal("inbox not imported", len(rows), err)
	}
	again, err := h.ImportHistory(ctx, profile, true)
	if err != nil || again.Records != 5 || again.SavedMessages != 0 || again.NewRecords != 0 || again.Duplicates != 5 {
		t.Fatal("repeat not idempotent", again, err)
	}
	for _, cmd := range m.Commands() {
		if strings.HasPrefix(cmd, "AT+CMGD") || strings.HasPrefix(cmd, "AT+CMGF=") || strings.HasPrefix(cmd, "AT+CPMS=") {
			t.Fatal("unexpected modifying command")
		}
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("generation stayed active")
	}
}

func TestHistoryImportFullSMAndModeGate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const pdu = "00000A9121436587090008421020304050230463A56536"
	h := &Hub{Store: store}
	m := fakemodem.New(fakemodem.Options{Stored: []string{pdu}})
	ctx, done := startHub(t, h, m, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	if _, err = h.ImportHistory(ctx, strings.Repeat("a", 64), true); err == nil {
		t.Fatal("text mode was accepted")
	}
	if slices.Contains(m.Commands(), "AT+CMGL=4") || slices.Contains(m.Commands(), "AT+CMGF=0") {
		t.Fatal("text mode was changed or read")
	}
	_ = m.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("generation stayed active")
	}
	full := make([]string, 50)
	for i := range full {
		full[i] = pdu
	}
	m2 := fakemodem.New(fakemodem.Options{InitialPDU: true, Stored: full})
	ctx2, done2 := startHub(t, h, m2, false)
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	got, err := h.ImportHistory(ctx2, strings.Repeat("a", 64), true)
	if err != nil || got.Records != 50 || got.SavedMessages != 50 {
		t.Fatal("full import", got, err)
	}
	rows, err := store.Messages(ctx2, 0, 100)
	if err != nil || len(rows) != 50 {
		t.Fatal("position dedup failure", len(rows), err)
	}
	if err = store.Check(ctx2); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.db")
	if err = store.Backup(ctx2, backup); err != nil {
		t.Fatal(err)
	}
	_ = m2.Close()
	select {
	case <-done2:
	case <-time.After(3 * time.Second):
		t.Fatal("generation stayed active")
	}
}

func TestDurableMockStartupAndRescan(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const pdu = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	parts := []string{pdu, strings.Replace(pdu, "050003300201", "050003300202", 1)}
	h := &Hub{Store: store}
	for cycle := 0; cycle < 2; cycle++ {
		m := fakemodem.New(fakemodem.Options{Stored: parts})
		ctx, done := startHub(t, h, m, true)
		eventually(t, func() bool { return h.ReadyGeneration() != "" })
		page, err := store.Messages(ctx, 0, 10)
		if err != nil || len(page) != 1 || !page[0].Unread {
			t.Fatal(page, err)
		}
		if !slices.Contains(m.Commands(), "AT+CMGL=4") {
			t.Fatal("no startup/reconnect scan")
		}
		_ = m.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("generation stayed active")
		}
	}
}

func TestDeliveryRequiresUniqueMatchingReportForEveryPart(t *testing.T) {
	now := time.Now()
	r := &smsRecord{view: SMSStatus{State: SMSSubmitted}, generation: "a", number: "+1234567890", started: now, refs: []int{41, 42}, delivered: map[int]bool{}}
	s := &session{generation: "a", history: &smsHistory{jobs: map[uint64]*smsRecord{1: r}}}
	p := sms.ReceivedPDU{Type: sms.PDUTypeStatusReport, HasMessageRef: true, HasStatus: true, Recipient: r.number, Timestamp: now.Add(-time.Hour), MessageRef: 41}
	s.received(p)
	if len(r.delivered) != 0 {
		t.Fatal("matched stale receipt")
	}
	p.Timestamp = now
	s.received(p)
	if r.view.State != SMSSubmitted {
		t.Fatal(r.view)
	}
	p.MessageRef = 42
	s.received(p)
	if r.view.State != SMSDelivered {
		t.Fatal(r.view)
	}
}
