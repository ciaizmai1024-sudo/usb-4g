package atbroker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

type controllerStream struct {
	reads   chan []byte
	writes  chan []byte
	closed  chan struct{}
	pending []byte
}

func newControllerStream() *controllerStream {
	return &controllerStream{reads: make(chan []byte, 32), writes: make(chan []byte, 32), closed: make(chan struct{})}
}
func (s *controllerStream) ReadContext(ctx context.Context, dst []byte) (int, error) {
	if len(s.pending) > 0 {
		n := copy(dst, s.pending)
		s.pending = s.pending[n:]
		return n, nil
	}
	select {
	case data := <-s.reads:
		n := copy(dst, data)
		s.pending = append(s.pending[:0], data[n:]...)
		return n, nil
	case <-s.closed:
		return 0, io.EOF
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
func (s *controllerStream) WriteContext(ctx context.Context, data []byte) (int, error) {
	copyData := append([]byte(nil), data...)
	select {
	case s.writes <- copyData:
		return len(copyData), nil
	case <-s.closed:
		return 0, io.ErrClosedPipe
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
func (s *controllerStream) Close() error {
	select {
	case <-s.closed:
	default:
		close(s.closed)
	}
	return nil
}
func (s *controllerStream) inject(data string) { s.reads <- []byte(data) }

func controllerWrite(t *testing.T, stream *controllerStream, want string) {
	t.Helper()
	select {
	case got := <-stream.writes:
		if string(got) != want {
			t.Fatalf("AT write = %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for AT write %q", want)
	}
}

func runControllerRequest(t *testing.T, controller *Controller, stream *controllerStream, peer PeerIdentity, request Request, commands []struct{ command, response string }) json.RawMessage {
	t.Helper()
	type result struct {
		value json.RawMessage
		err   error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		value, err := controller.Handle(ctx, peer, request)
		done <- result{value, err}
	}()
	for _, step := range commands {
		controllerWrite(t, stream, step.command)
		stream.inject(step.response)
	}
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("broker request %s failed: %v", request.Method, got.err)
		}
		return got.value
	case <-time.After(3 * time.Second):
		t.Fatalf("broker request %s timed out", request.Method)
		return nil
	}
}

func decodeControllerResult(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func newTestController(t *testing.T, policy DialPolicy) (*Controller, *controllerStream, PeerIdentity) {
	t.Helper()
	stream := newControllerStream()
	engine, err := atcore.New(stream, atcore.Config{})
	if err != nil {
		t.Fatal(err)
	}
	controller, err := NewController(engine, "pty-generation-1", policy)
	if err != nil {
		_ = engine.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	return controller, stream, testPeer()
}

const activeOutgoingCLCC = "\r\n+CLCC: 1,0,0,0,0,\"opaque\",129\r\nOK\r\n"

func dialTestCall(t *testing.T, controller *Controller, stream *controllerStream, peer PeerIdentity) string {
	t.Helper()
	request := Request{ID: json.RawMessage("1"), Method: "call.dial", Number: "10010"}
	result := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer, request, []struct{ command, response string }{
		{"AT+CLCC\r", "\r\nOK\r\n"},
		{"ATD10010;\r", "\r\nCONNECT\r\nOK\r\n"},
		{"AT+CLCC\r", activeOutgoingCLCC},
	}))
	lease, _ := result["lease"].(string)
	calls, callsOK := result["calls"].([]any)
	if lease == "" || result["final"] != "CONNECT" || !callsOK || len(calls) != 0 {
		t.Fatalf("dial response = %#v", result)
	}
	return lease
}

func TestControllerPTYCallLeaseRoundTripAndWriteAcknowledgement(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true})
	lease := dialTestCall(t, controller, stream, peer)

	status := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer,
		Request{ID: json.RawMessage("2"), Method: "call.status", Lease: lease}, []struct{ command, response string }{
			{"AT+CLCC\r", activeOutgoingCLCC},
		}))
	if status["final"] != "OK" || len(status["calls"].([]any)) != 1 {
		t.Fatalf("active status = %#v", status)
	}

	hangup := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer,
		Request{ID: json.RawMessage("3"), Method: "call.hangup", Lease: lease}, []struct{ command, response string }{
			{"AT+CHUP\r", "\r\nOK\r\n"},
			{"AT+CLCC\r", "\r\nOK\r\n"},
		}))
	if hangup["final"] != "OK" || len(hangup["calls"].([]any)) != 0 {
		t.Fatalf("hangup = %#v", hangup)
	}

	idleRequest := Request{ID: json.RawMessage("4"), Method: "call.status", Lease: lease}
	idle := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer, idleRequest,
		[]struct{ command, response string }{{"AT+CLCC\r", "\r\nOK\r\n"}}))
	if idle["lease_released"] != true {
		t.Fatalf("idle result did not request lease acknowledgement: %#v", idle)
	}
	present, _, pending, _ := controller.book.Snapshot()
	if !present || !pending {
		t.Fatal("lease released before response write acknowledgement")
	}
	if err := controller.CommitResponse(peer, idleRequest, json.RawMessage(idleRaw(idle))); err != nil {
		t.Fatal(err)
	}
	present, _, _, broken := controller.book.Snapshot()
	if present || broken {
		t.Fatalf("lease state after acknowledgement: present=%v broken=%v", present, broken)
	}
}

func idleRaw(value map[string]any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestControllerRemoteEndUsesCLCCNotCHUP(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true})
	lease := dialTestCall(t, controller, stream, peer)
	stream.inject("\r\nNO CARRIER\r\n")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		_, remoteEnded, _, _ := controller.book.Snapshot()
		if remoteEnded {
			break
		}
		time.Sleep(time.Millisecond)
	}
	_, remoteEnded, _, _ := controller.book.Snapshot()
	if !remoteEnded {
		t.Fatal("owned NO CARRIER was not recorded as a remote-end hint")
	}

	status := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer,
		Request{ID: json.RawMessage("5"), Method: "call.status", Lease: lease}, []struct{ command, response string }{
			{"AT+CLCC\r", "\r\nOK\r\n"},
		}))
	if status["call_ended"] != true || len(status["calls"].([]any)) != 0 {
		t.Fatalf("remote end status = %#v", status)
	}
	hangup := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer,
		Request{ID: json.RawMessage("6"), Method: "call.hangup", Lease: lease}, []struct{ command, response string }{
			{"AT+CLCC\r", "\r\nOK\r\n"},
		}))
	if hangup["final"] != "OK" || len(hangup["calls"].([]any)) != 0 {
		t.Fatalf("remote hangup cleanup = %#v", hangup)
	}
}

func TestControllerRejectsOwnerMismatchWithoutATWrite(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true})
	lease := dialTestCall(t, controller, stream, peer)
	wrong := peer
	wrong.PID++
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := controller.Handle(ctx, wrong, Request{ID: json.RawMessage("7"), Method: "call.hangup", Lease: lease})
	if err == nil {
		t.Fatal("wrong process owner accepted")
	}
	select {
	case command := <-stream.writes:
		t.Fatalf("owner mismatch issued AT command %q", command)
	default:
	}
}

func TestControllerHardCallLimitHangsUpOnStatusPoll(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true, MaxCallSeconds: 1})
	lease := dialTestCall(t, controller, stream, peer)
	controller.mu.Lock()
	controller.callDeadline = time.Now().Add(-time.Millisecond)
	controller.watchdogCleaned = true // exercise the synchronous status-poll path
	controller.mu.Unlock()
	request := Request{ID: json.RawMessage("8"), Method: "call.status", Lease: lease}
	result := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer, request, []struct{ command, response string }{
		{"AT+CHUP\r", "\r\nOK\r\n"},
		{"AT+CLCC\r", "\r\nOK\r\n"},
		{"AT+CLCC\r", "\r\nOK\r\n"},
	}))
	if result["call_ended"] != true || result["lease_released"] == true {
		t.Fatalf("watchdog status = %#v", result)
	}
	manualHangup := Request{ID: json.RawMessage("9"), Method: "call.hangup", Lease: lease}
	runControllerRequest(t, controller, stream, peer, manualHangup,
		[]struct{ command, response string }{{"AT+CLCC\r", "\r\nOK\r\n"}})
	idleRequest := Request{ID: json.RawMessage("10"), Method: "call.status", Lease: lease}
	idle := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer, idleRequest,
		[]struct{ command, response string }{{"AT+CLCC\r", "\r\nOK\r\n"}}))
	if idle["lease_released"] != true {
		t.Fatalf("watchdog idle confirmation = %#v", idle)
	}
	if err := controller.CommitResponse(peer, idleRequest, json.RawMessage(idleRaw(idle))); err != nil {
		t.Fatal(err)
	}
}

func TestControllerHangupDrainsPostNoCarrierOK(t *testing.T) {
	controller, stream, peer := newTestController(t, DialPolicy{AllowAnyNumber: true, verifyBeforeHangup: true})
	lease := dialTestCall(t, controller, stream, peer)
	hangup := Request{ID: json.RawMessage("11"), Method: "call.hangup", Lease: lease}
	result := decodeControllerResult(t, runControllerRequest(t, controller, stream, peer, hangup, []struct{ command, response string }{
		{"AT+CLCC\r", activeOutgoingCLCC},
		{"AT+CHUP\r", "\r\nNO CARRIER\r\n\r\nOK\r\n"},
		{"AT+CLCC\r", "\r\nOK\r\n"},
	}))
	if result["final"] != "OK" {
		t.Fatalf("hangup result = %#v", result)
	}
	if err := controller.available(); err != nil {
		t.Fatalf("controller locked after NO CARRIER + OK: %v", err)
	}
}

func TestControllerCloseCancelsURCReader(t *testing.T) {
	controller, _, _ := newTestController(t, DialPolicy{AllowAnyNumber: true})
	if err := controller.Close(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
