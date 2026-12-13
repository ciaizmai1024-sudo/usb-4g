package atcore

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeStream struct {
	reads   chan []byte
	writes  chan []byte
	closed  chan struct{}
	close1  sync.Once
	pending []byte
}

func newFakeStream() *fakeStream {
	return &fakeStream{reads: make(chan []byte, 16), writes: make(chan []byte, 16), closed: make(chan struct{})}
}
func (f *fakeStream) ReadContext(ctx context.Context, dst []byte) (int, error) {
	if len(f.pending) > 0 {
		n := copy(dst, f.pending)
		f.pending = f.pending[n:]
		return n, nil
	}
	select {
	case data := <-f.reads:
		n := copy(dst, data)
		f.pending = append(f.pending[:0], data[n:]...)
		return n, nil
	case <-f.closed:
		return 0, io.EOF
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
func (f *fakeStream) WriteContext(ctx context.Context, src []byte) (int, error) {
	data := append([]byte(nil), src...)
	select {
	case f.writes <- data:
		return len(data), nil
	case <-f.closed:
		return 0, io.ErrClosedPipe
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
func (f *fakeStream) Close() error       { f.close1.Do(func() { close(f.closed) }); return nil }
func (f *fakeStream) inject(data string) { f.reads <- []byte(data) }

func waitWrite(t *testing.T, f *fakeStream, want string) {
	t.Helper()
	select {
	case got := <-f.writes:
		if string(got) != want {
			t.Fatalf("write = %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for write %q", want)
	}
}

func TestEngineRoutesCommandResponseAndURCContinuation(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan struct {
		response Response
		err      error
	}, 1)
	go func() {
		response, err := engine.Exchange(ctx, "AT+CSQ")
		result <- struct {
			response Response
			err      error
		}{response, err}
	}()
	waitWrite(t, stream, "AT+CSQ\r")
	stream.inject("\r\nAT+CSQ\r\n+CMT: 3\r\n00112233445566\r\n+CSQ: 18,99\r\nOK\r\n")
	got := <-result
	if got.err != nil || got.response.Final != "OK" || len(got.response.Lines) != 1 || got.response.Lines[0] != "+CSQ: 18,99" {
		t.Fatalf("response = %+v, %v", got.response, got.err)
	}
	for _, want := range []string{"+CMT: 3", "00112233445566"} {
		if line, err := engine.NextURC(ctx); err != nil || line != want {
			t.Fatalf("URC = %q, %v; want %q", line, err, want)
		}
	}
}

func TestEngineKeepsCallProgressURCsOutOfCLCCFinalBoundary(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan struct {
		response Response
		err      error
	}, 1)
	go func() {
		response, err := engine.Execute(ctx, Request{Command: "AT+CLCC", URCFinals: []string{"NO CARRIER", "CONNECT"}})
		result <- struct {
			response Response
			err      error
		}{response, err}
	}()
	waitWrite(t, stream, "AT+CLCC\r")
	stream.inject("\r\nNO CARRIER\r\nCONNECT\r\n+CLCC: 1,0,0,0,0\r\nOK\r\n")
	got := <-result
	if got.err != nil || got.response.Final != "OK" || len(got.response.Lines) != 1 {
		t.Fatalf("CLCC response = %+v, %v", got.response, got.err)
	}
	for _, want := range []string{"NO CARRIER", "CONNECT"} {
		if line, err := engine.NextURC(ctx); err != nil || line != want {
			t.Fatalf("call URC = %q, %v; want %q", line, err, want)
		}
	}
}

func TestEnginePromptPayloadOnlyAfterPrompt(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan struct {
		response Response
		err      error
	}, 1)
	go func() {
		response, err := engine.Execute(ctx, Request{Command: "AT+CMGS=7", ExpectPrompt: true, PromptData: []byte("00112233"), SendCtrlZ: true})
		result <- struct {
			response Response
			err      error
		}{response, err}
	}()
	waitWrite(t, stream, "AT+CMGS=7\r")
	select {
	case unexpected := <-stream.writes:
		t.Fatalf("payload written before prompt: %q", unexpected)
	case <-time.After(10 * time.Millisecond):
	}
	stream.inject("\r\n> ")
	waitWrite(t, stream, "00112233\x1a")
	stream.inject("\r\n+CMGS: 9\r\nOK\r\n")
	got := <-result
	if got.err != nil || got.response.Final != "OK" || !got.response.PromptSent || len(got.response.Lines) != 1 || got.response.Lines[0] != "+CMGS: 9" {
		t.Fatalf("prompt exchange = %+v, %v", got.response, got.err)
	}
}

func TestEngineConnectDuplicateOKIsBoundedToExplicitVoiceCommand(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan struct {
		response Response
		err      error
	}, 1)
	go func() {
		response, err := engine.Execute(ctx, Request{Command: "ATD10010;", AllowPostConnectOK: true})
		result <- struct {
			response Response
			err      error
		}{response, err}
	}()
	waitWrite(t, stream, "ATD10010;\r")
	stream.inject("\r\nCONNECT\r\nOK\r\n")
	got := <-result
	if got.err != nil || got.response.Final != "CONNECT" {
		t.Fatalf("dial response = %+v, %v", got.response, got.err)
	}
	result2 := make(chan error, 1)
	go func() {
		response, err := engine.Exchange(ctx, "AT+CLCC")
		if err == nil && response.Final != "OK" {
			err = errors.New("unexpected CLCC final")
		}
		result2 <- err
	}()
	waitWrite(t, stream, "AT+CLCC\r")
	stream.inject("\r\nOK\r\n")
	if err := <-result2; err != nil {
		t.Fatal(err)
	}
}

func TestEngineRejectsUnsafeTerminalURCOverride(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if _, err := engine.Execute(context.Background(), Request{Command: "AT+CLCC", URCFinals: []string{"OK"}}); err == nil {
		t.Fatal("OK was allowed to be reclassified as an URC")
	}
	select {
	case command := <-stream.writes:
		t.Fatalf("invalid request wrote to modem: %q", command)
	default:
	}
}

func TestEngineTimeoutLocksOutLateFinalAndFurtherCommands(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := engine.Exchange(ctx, "AT+CSQ")
		result <- err
	}()
	waitWrite(t, stream, "AT+CSQ\r")
	if err := <-result; !errors.Is(err, ErrUncertain) {
		t.Fatalf("timeout error = %v", err)
	}
	stream.inject("\r\nOK\r\n")
	nextCtx, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()
	if _, err := engine.Exchange(nextCtx, "AT+CLCC"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("command after uncertain timeout = %v", err)
	}
	select {
	case write := <-stream.writes:
		t.Fatalf("late final caused another command write: %q", write)
	default:
	}
}

func TestEngineOrphanFinalAndOversizeLineFailClosed(t *testing.T) {
	t.Run("orphan", func(t *testing.T) {
		stream := newFakeStream()
		engine, _ := New(stream, Config{})
		defer engine.Close()
		stream.inject("\r\nOK\r\n")
		time.Sleep(10 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := engine.Exchange(ctx, "AT+CSQ"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("orphan final state = %v", err)
		}
	})
	t.Run("oversize", func(t *testing.T) {
		stream := newFakeStream()
		engine, err := New(stream, Config{MaxLineBytes: 64, MaxResponseBytes: 64})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := engine.Exchange(ctx, "AT+CSQ"); result <- err }()
		waitWrite(t, stream, "AT+CSQ\r")
		stream.inject("\r\n" + strings.Repeat("X", 80))
		if err := <-result; !errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrUncertain) {
			t.Fatalf("oversize line result = %v", err)
		}
	})
}

func TestEngineURCOverflowStopsReaderWithoutSubscriber(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{MaxURCs: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	stream.inject("\r\nRING\r\n+CLIP: \"10001\",129\r\n")
	select {
	case <-engine.Done():
	case <-time.After(time.Second):
		t.Fatal("blocked URC consumer stalled reader")
	}
	if engine.Available() || !errors.Is(engine.Failure(), ErrUncertain) {
		t.Fatal("overflow did not invalidate engine")
	}
}

func TestEngineCoalescedOrphanCannotFinishNextCommand(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { _, _ = engine.Exchange(ctx, "AT"); close(done) }()
	waitWrite(t, stream, "AT\r")
	stream.inject("\r\nOK\r\nOK\r\n")
	<-done
	if _, err := engine.Exchange(ctx, "AT+CSQ"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("late final was not isolated: %v", err)
	}
}

func TestEngineRoutesML307ADataStatusAsCommandResponse(t *testing.T) {
	stream := newFakeStream()
	engine, err := New(stream, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan struct {
		response Response
		err      error
	}, 1)
	go func() {
		response, err := engine.Exchange(ctx, "AT+MDIALUP?")
		result <- struct {
			response Response
			err      error
		}{response: response, err: err}
	}()
	waitWrite(t, stream, "AT+MDIALUP?\r")
	stream.inject("\r\n+MDIALUP: 1,1,\"10.42.18.188\",\"\",\"183.230.126.225\",\"183.230.126.224\"\r\nOK\r\n")
	got := <-result
	if got.err != nil || got.response.Final != "OK" || len(got.response.Lines) != 1 || !strings.HasPrefix(got.response.Lines[0], "+MDIALUP:") {
		t.Fatalf("data status response = %+v, %v", got.response, got.err)
	}
}

func TestAllowCMGSWithoutOKHandlesOmittedAndTrailingOK(t *testing.T) {
	for _, trailingOK := range []bool{false, true} {
		stream := newFakeStream()
		engine, err := New(stream, Config{})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		result := make(chan struct {
			response Response
			err      error
		}, 1)
		go func() {
			resp, err := engine.Execute(ctx, Request{
				Command:            "AT+CMGS=18",
				ExpectPrompt:       true,
				PromptData:         []byte("0001000D91683100000000F00000024120"),
				SendCtrlZ:          true,
				AllowCMGSWithoutOK: true,
			})
			result <- struct {
				response Response
				err      error
			}{response: resp, err: err}
		}()
		waitWrite(t, stream, "AT+CMGS=18\r")
		stream.inject("\r\n> ")
		waitWrite(t, stream, "0001000D91683100000000F00000024120\x1a")
		if trailingOK {
			stream.inject("\r\n+CMGS: 77\r\nOK\r\n")
		} else {
			stream.inject("\r\n+CMGS: 77\r\n")
		}
		got := <-result
		if got.err != nil || !got.response.PromptSent || got.response.Final != "OK" || len(got.response.Lines) != 1 || got.response.Lines[0] != "+CMGS: 77" {
			t.Fatalf("trailingOK=%v cmgs=%+v err=%v", trailingOK, got.response, got.err)
		}
		follow := make(chan error, 1)
		go func() {
			_, err := engine.Exchange(ctx, "AT+CSQ")
			follow <- err
		}()
		waitWrite(t, stream, "AT+CSQ\r")
		stream.inject("\r\n+CSQ: 24,99\r\nOK\r\n")
		if err := <-follow; err != nil {
			t.Fatalf("trailingOK=%v follow-up AT+CSQ err=%v", trailingOK, err)
		}
		cancel()
		_ = engine.Close()
	}
}
