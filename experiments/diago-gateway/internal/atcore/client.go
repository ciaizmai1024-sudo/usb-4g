// Package atcore provides a single-owner, fail-closed AT transaction engine.
// It is transport-agnostic and is not wired to the production gateway or modem.
package atcore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"example.com/usb4g/diago-gateway/internal/serialport"
)

var (
	ErrClosed      = errors.New("AT engine is closed")
	ErrUncertain   = errors.New("AT transaction outcome is uncertain; engine locked")
	ErrUnavailable = errors.New("AT engine is unavailable")
)

// Transport is a single byte stream. ReadContext must stop on context cancel,
// and Close must unblock it; writes must report partial counts accurately.
type Transport interface {
	ReadContext(context.Context, []byte) (int, error)
	WriteContext(context.Context, []byte) (int, error)
	Close() error
}

type Config struct {
	MaxLineBytes     int
	MaxResponseLines int
	MaxResponseBytes int
	MaxURCs          int
}

type Request struct {
	Command string
	// ExpectPrompt models commands such as AT+CMGS. PromptData is written only
	// after the modem emits '>'; it is never sent automatically by the engine.
	ExpectPrompt bool
	PromptData   []byte
	SendCtrlZ    bool
	// URCFinals selects ambiguous call-state lines that should not end a
	// different transaction such as AT+CLCC. Only known terminal URCs are valid.
	URCFinals []string
	// AllowPostConnectOK is restricted to voice ATD callers which have evidence
	// that this modem may emit one immediate duplicate OK after CONNECT.
	AllowPostConnectOK bool
	// AllowCMGSWithoutOK handles ML307A PDU-mode firmware that terminates
	// AT+CMGS with "+CMGS: <mr>" without emitting a trailing OK, while still
	// draining an optional trailing OK within 600ms so it cannot leak.
	AllowCMGSWithoutOK bool
	// OnResponseLine runs in the command goroutine, outside reader locks.
	// Already received lines are drained before returning a transport error.
	OnResponseLine func(string) error
}

type Response struct {
	Command     string
	Lines       []string
	Final       string
	PromptSent  bool
	URCSequence uint64 // successfully queued URC lines before this final
}

type transaction struct {
	command            string
	expectPrompt       bool
	promptSeen         bool
	done               bool
	final              string
	lines              []string
	lineBytes          int
	urcSequence        uint64
	err                error
	allowPostConnectOK bool
	allowCMGSWithoutOK bool
	urcFinals          map[string]struct{}
	wake               chan struct{}
	streamAck          chan struct{} // bounded backpressure for streamed lines
}

type Engine struct {
	transport Transport
	config    Config
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	commands  chan struct{}
	urcs      chan string

	feedMu         sync.Mutex // lets a complete read batch drain before next transaction
	mu             sync.Mutex
	active         *transaction
	failed         error
	closed         bool
	line           []byte
	pendingURCData bool
	urcSequence    uint64
	tailOKUntil    time.Time
	tailOK         chan struct{}
}

func New(transport Transport, config Config) (*Engine, error) {
	if transport == nil {
		return nil, errors.New("AT transport is required")
	}
	if config.MaxLineBytes == 0 {
		config.MaxLineBytes = 1024
	}
	if config.MaxResponseLines == 0 {
		config.MaxResponseLines = 64
	}
	if config.MaxResponseBytes == 0 {
		config.MaxResponseBytes = 16 * 1024
	}
	if config.MaxURCs == 0 {
		config.MaxURCs = 128
	}
	if config.MaxLineBytes < 64 || config.MaxLineBytes > 64*1024 || config.MaxResponseLines < 1 || config.MaxResponseLines > 4096 || config.MaxResponseBytes < config.MaxLineBytes || config.MaxURCs < 1 || config.MaxURCs > 4096 {
		return nil, errors.New("invalid AT engine bounds")
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{transport: transport, config: config, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), commands: make(chan struct{}, 1), urcs: make(chan string, config.MaxURCs),
		tailOK: make(chan struct{}, 1)}
	go e.readLoop()
	return e, nil
}

// Exchange executes one ordinary command. A timeout, partial write or protocol
// violation permanently locks this engine instance; callers must reopen and
// reconcile device identity before issuing another command.
func (e *Engine) Exchange(ctx context.Context, command string) (Response, error) {
	return e.Execute(ctx, Request{Command: command})
}

// Execute performs one bounded command and optionally a prompt/data exchange.
// Prompt payloads require the caller to opt in with ExpectPrompt; the engine
// never interprets a normal command as permission to send payload bytes.
func (e *Engine) Execute(ctx context.Context, request Request) (Response, error) {
	if ctx == nil {
		return Response{}, errors.New("AT command context is required")
	}
	if err := validateCommand(request.Command); err != nil {
		return Response{}, err
	}
	if len(request.PromptData) > 4096 {
		return Response{}, errors.New("prompt payload exceeds limit")
	}
	if request.OnResponseLine != nil && request.ExpectPrompt {
		return Response{}, errors.New("streaming prompt transactions are unsupported")
	}
	if request.SendCtrlZ && !request.ExpectPrompt {
		return Response{}, errors.New("Ctrl-Z requires an explicit prompt command")
	}
	if request.SendCtrlZ && strings.ContainsRune(string(request.PromptData), '\x1a') {
		return Response{}, errors.New("prompt payload contains an embedded Ctrl-Z")
	}
	if request.AllowCMGSWithoutOK && (!request.ExpectPrompt || !strings.HasPrefix(strings.ToUpper(request.Command), "AT+CMGS=")) {
		return Response{}, errors.New("AllowCMGSWithoutOK requires an AT+CMGS prompt transaction")
	}
	urcFinals, err := validateURCFinals(request.URCFinals)
	if err != nil {
		return Response{}, err
	}
	select {
	case e.commands <- struct{}{}:
		defer func() { <-e.commands }()
	case <-ctx.Done():
		return Response{}, ctx.Err()
	case <-e.done:
		return Response{}, e.unavailable()
	}
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	tx := &transaction{command: request.Command, expectPrompt: request.ExpectPrompt,
		allowPostConnectOK: request.AllowPostConnectOK, allowCMGSWithoutOK: request.AllowCMGSWithoutOK,
		urcFinals: urcFinals, wake: make(chan struct{}, 1)}
	if request.OnResponseLine != nil {
		tx.streamAck = make(chan struct{}, 1)
	}
	e.feedMu.Lock()
	e.mu.Lock()
	if e.closed || e.failed != nil {
		err := e.unavailableLocked()
		e.mu.Unlock()
		e.feedMu.Unlock()
		return Response{}, err
	}
	if err := ctx.Err(); err != nil {
		e.mu.Unlock()
		e.feedMu.Unlock()
		return Response{}, err
	}
	if e.active != nil {
		e.mu.Unlock()
		e.feedMu.Unlock()
		return Response{}, e.lockUncertain(errors.New("concurrent active AT transaction"))
	}
	e.tailOKUntil = time.Time{}
	select {
	case <-e.tailOK:
	default:
	}
	e.active = tx
	e.mu.Unlock()
	e.feedMu.Unlock()

	wire := []byte(request.Command + "\r")
	written, err := e.writeAll(ctx, wire)
	if err != nil {
		return Response{}, e.abort(tx, fmt.Errorf("write command (%d/%d bytes): %w", written, len(wire), err))
	}

	promptSent := false
	if request.ExpectPrompt {
		prompt, response, err := e.waitPromptOrFinal(ctx, tx)
		if err != nil {
			return Response{}, e.abort(tx, err)
		}
		if !prompt {
			return response, nil
		}
		e.feedMu.Lock()
		e.mu.Lock()
		premature := tx.done || e.failed != nil || e.closed
		tx.expectPrompt = false
		e.mu.Unlock()
		e.feedMu.Unlock()
		if premature {
			return Response{}, e.abort(tx, errors.New("prompt transaction ended before payload"))
		}
		payload := append([]byte(nil), request.PromptData...)
		if request.SendCtrlZ {
			payload = append(payload, 0x1a)
		}
		if len(payload) > 0 {
			if _, err := e.writeAll(ctx, payload); err != nil {
				return Response{}, e.abort(tx, fmt.Errorf("write prompt payload: %w", err))
			}
		}
		promptSent = true
	}
	response, err := e.waitFinal(ctx, tx, request.OnResponseLine)
	if err != nil {
		failure := e.abort(tx, err)
		e.mu.Lock()
		partial := e.responseLocked(tx)
		e.mu.Unlock()
		partial.PromptSent = promptSent
		return partial, failure // retain evidence, never treat it as a confirmed final
	}
	response.PromptSent = promptSent
	if (response.Final == "CONNECT" || response.Final == "NO CARRIER") && request.AllowPostConnectOK {
		if err := e.drainTailOK(ctx, 300*time.Millisecond); err != nil {
			return Response{}, e.abort(tx, err)
		}
	} else if response.Final == "OK" && request.AllowCMGSWithoutOK && promptSent {
		if err := e.drainTailOK(ctx, 600*time.Millisecond); err != nil {
			return Response{}, e.abort(tx, err)
		}
	}
	return response, nil
}

func (e *Engine) waitPromptOrFinal(ctx context.Context, tx *transaction) (bool, Response, error) {
	for {
		e.mu.Lock()
		if tx.err != nil {
			err := tx.err
			e.mu.Unlock()
			return false, Response{}, err
		}
		if tx.promptSeen {
			if tx.done {
				e.mu.Unlock()
				return false, Response{}, errors.New("final arrived before prompt payload")
			}
			tx.promptSeen = false
			e.mu.Unlock()
			return true, Response{}, nil
		}
		if tx.done {
			response := e.responseLocked(tx)
			e.mu.Unlock()
			return false, response, nil
		}
		e.mu.Unlock()
		select {
		case <-tx.wake:
		case <-ctx.Done():
			return false, Response{}, ctx.Err()
		case <-e.done:
			return false, Response{}, e.unavailable()
		}
	}
}

func (e *Engine) waitFinal(ctx context.Context, tx *transaction, onLine func(string) error) (Response, error) {
	consumed := 0
	var stopped error
	for {
		e.mu.Lock()
		if onLine != nil && consumed < len(tx.lines) {
			line := tx.lines[consumed]
			consumed++
			e.mu.Unlock()
			if err := onLine(line); err != nil {
				return Response{}, err
			}
			tx.streamAck <- struct{}{}
			continue
		}
		if tx.err != nil {
			err := tx.err
			e.mu.Unlock()
			return Response{}, err
		}
		if stopped != nil {
			e.mu.Unlock()
			return Response{}, stopped
		}
		if tx.done {
			response := e.responseLocked(tx)
			e.mu.Unlock()
			return response, nil
		}
		e.mu.Unlock()
		select {
		case <-tx.wake:
		case <-ctx.Done():
			stopped = ctx.Err()
		case <-e.done:
			stopped = e.unavailable()
		}
	}
}

func (e *Engine) responseLocked(tx *transaction) Response {
	return Response{Command: tx.command, Lines: append([]string(nil), tx.lines...), Final: tx.final, URCSequence: tx.urcSequence}
}

func (e *Engine) writeAll(ctx context.Context, data []byte) (int, error) {
	written := 0
	for written < len(data) {
		n, err := e.transport.WriteContext(ctx, data[written:])
		if n < 0 || n > len(data)-written {
			return written, errors.New("transport returned invalid write count")
		}
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrNoProgress
		}
	}
	return written, nil
}

func (e *Engine) readLoop() {
	defer close(e.done)
	defer close(e.urcs)
	buf := make([]byte, 512)
	for {
		n, err := e.transport.ReadContext(e.ctx, buf)
		if n > 0 {
			e.feed(buf[:n])
		}
		if err != nil {
			if e.ctx.Err() != nil {
				return
			}
			e.fail(fmt.Errorf("AT transport read: %w", err))
			return
		}
		if n == 0 {
			select {
			case <-e.ctx.Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
}

func (e *Engine) feed(data []byte) {
	e.feedMu.Lock()
	defer e.feedMu.Unlock()
	for _, b := range data {
		e.mu.Lock()
		if e.closed || e.failed != nil {
			e.mu.Unlock()
			return
		}
		if b == '>' {
			if tx := e.active; tx != nil && len(strings.TrimSpace(string(e.line))) == 0 {
				if tx.expectPrompt {
					e.line = e.line[:0]
					tx.promptSeen = true
					signal(tx.wake)
					e.mu.Unlock()
					continue
				}
				e.failLocked(errors.New("unexpected modem prompt"))
				e.mu.Unlock()
				return
			}
		}
		if b == '\n' {
			line := strings.TrimSpace(strings.TrimSuffix(string(e.line), "\r"))
			e.line = e.line[:0]
			e.mu.Unlock()
			if line != "" {
				e.dispatch(line)
			}
			continue
		}
		if len(e.line) >= e.config.MaxLineBytes {
			e.mu.Unlock()
			e.fail(errors.New("AT line exceeds configured limit"))
			return
		}
		e.line = append(e.line, b)
		e.mu.Unlock()
	}
}

func (e *Engine) dispatch(line string) {
	e.mu.Lock()
	if e.closed || e.failed != nil {
		e.mu.Unlock()
		return
	}
	tx := e.active
	if e.pendingURCData && isHexBlob(line) {
		e.pendingURCData = false
		if err := e.publishURCLocked(line); err != nil {
			e.failLocked(err)
		}
		e.mu.Unlock()
		return
	}
	if tx == nil {
		if strings.EqualFold(line, "OK") && time.Now().Before(e.tailOKUntil) {
			e.tailOKUntil = time.Time{}
			signal(e.tailOK)
			e.mu.Unlock()
			return
		}
		if isOrphanFinal(line) {
			e.failLocked(errors.New("orphan AT final"))
			e.mu.Unlock()
			return
		}
		e.dispatchURCLocked(line)
		e.mu.Unlock()
		return
	}
	if strings.EqualFold(line, tx.command) {
		e.mu.Unlock()
		return
	}
	if tx.expectPrompt && strings.TrimSpace(line) == ">" {
		tx.promptSeen = true
		signal(tx.wake)
		e.mu.Unlock()
		return
	}
	if tx.done {
		e.failLocked(errors.New("modem line after transaction final"))
		e.mu.Unlock()
		return
	}
	if _, isCallURC := tx.urcFinals[strings.ToUpper(line)]; isCallURC || (isCallProgress(line) && !isVoiceAction(tx.command)) {
		if err := e.publishURCLocked(line); err != nil {
			e.failLocked(err)
		}
		e.mu.Unlock()
		return
	}
	if e.pendingURCData && !isURC(line) {
		e.failLocked(errors.New("missing unsolicited PDU continuation"))
		e.mu.Unlock()
		return
	}
	if isCommandResponse(line, tx.command) {
		e.addResponseLocked(tx, line)
		if tx.allowCMGSWithoutOK && !tx.expectPrompt && e.failed == nil && strings.HasPrefix(strings.ToUpper(line), "+CMGS:") {
			tx.final = "OK"
			tx.urcSequence = e.urcSequence
			tx.done = true
			e.tailOKUntil = time.Now().Add(600 * time.Millisecond)
			e.active = nil
			signal(tx.wake)
		}
		e.mu.Unlock()
		e.waitStreamAck(tx)
		return
	}
	if isFinal(line) {
		tx.final = line
		tx.urcSequence = e.urcSequence
		tx.done = true
		if (strings.EqualFold(line, "CONNECT") || strings.EqualFold(line, "NO CARRIER")) && tx.allowPostConnectOK {
			e.tailOKUntil = time.Now().Add(300 * time.Millisecond)
		}
		e.active = nil
		signal(tx.wake)
		e.mu.Unlock()
		return
	}
	if isURC(line) {
		e.dispatchURCLocked(line)
		e.mu.Unlock()
		return
	}
	e.addResponseLocked(tx, line)
	e.mu.Unlock()
	e.waitStreamAck(tx)
}

func (e *Engine) waitStreamAck(tx *transaction) {
	if tx.streamAck == nil {
		return
	}
	select {
	case <-tx.streamAck:
	case <-e.ctx.Done():
	}
}

func (e *Engine) addResponseLocked(tx *transaction, line string) {
	if len(tx.lines) >= e.config.MaxResponseLines || tx.lineBytes+len(line) > e.config.MaxResponseBytes {
		e.failLocked(errors.New("AT response exceeds configured limit"))
		return
	}
	tx.lines = append(tx.lines, line)
	tx.lineBytes += len(line)
	signal(tx.wake)
}

func (e *Engine) dispatchURCLocked(line string) {
	if expectsURCData(line) {
		if e.pendingURCData {
			e.failLocked(errors.New("overlapping unsolicited PDU headers"))
			return
		}
		e.pendingURCData = true
	}
	if err := e.publishURCLocked(line); err != nil {
		e.failLocked(err)
	}
}

func (e *Engine) publishURCLocked(line string) error {
	select {
	case e.urcs <- line:
		e.urcSequence++
		return nil
	default:
		return errors.New("AT unsolicited queue overflow")
	}
}

func (e *Engine) failLocked(cause error) {
	if e.failed == nil {
		e.failed = errors.Join(ErrUncertain, cause)
		e.cancel()
	}
	if e.active != nil {
		e.active.err = e.failed
		signal(e.active.wake)
		e.active = nil
	}
}

func (e *Engine) fail(cause error) {
	e.mu.Lock()
	e.failLocked(cause)
	e.mu.Unlock()
}

func (e *Engine) abort(tx *transaction, cause error) error {
	err := errors.Join(ErrUncertain, cause)
	e.mu.Lock()
	if e.active == tx {
		e.active = nil
	}
	if e.failed == nil {
		e.failed = err
		e.cancel()
	}
	tx.err = e.failed
	signal(tx.wake)
	e.mu.Unlock()
	return err
}

func (e *Engine) lockUncertain(cause error) error {
	err := errors.Join(ErrUncertain, cause)
	e.mu.Lock()
	e.failLocked(cause)
	e.mu.Unlock()
	return err
}

func (e *Engine) unavailableLocked() error {
	if e.failed != nil {
		return errors.Join(ErrUnavailable, e.failed)
	}
	return ErrClosed
}

func (e *Engine) unavailable() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.unavailableLocked()
}

// Done closes when the single reader has stopped. Failure invalidates the engine.
func (e *Engine) Done() <-chan struct{} { return e.done }

func (e *Engine) Failure() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.failed
}

// Available reports whether this engine remains open and synchronized. It
// exposes no raw transport or failure text.
func (e *Engine) Available() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.closed && e.failed == nil
}

// NextURC waits for a line classified as an unsolicited result. Its queue is
// bounded; overflow locks the engine rather than silently dropping modem state.
func (e *Engine) NextURC(ctx context.Context) (string, error) {
	if ctx == nil {
		return "", errors.New("URC context is required")
	}
	select {
	case line, ok := <-e.urcs:
		if !ok {
			return "", e.unavailable()
		}
		return line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-e.done:
		select {
		case line, ok := <-e.urcs:
			if ok {
				return line, nil
			}
		default:
		}
		return "", e.unavailable()
	}
}

// Close cancels context-bounded reads, closes the transport, and waits for the
// reader goroutine. It is safe to call repeatedly.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	if e.active != nil {
		e.active.err = errors.Join(ErrUncertain, ErrClosed)
		signal(e.active.wake)
		e.active = nil
	}
	e.cancel()
	e.mu.Unlock()
	closeErr := e.transport.Close()
	<-e.done
	return closeErr
}

func validateCommand(command string) error {
	if len(command) < 2 || len(command) > 256 || !strings.HasPrefix(strings.ToUpper(command), "AT") {
		return errors.New("invalid AT command length or prefix")
	}
	for _, b := range []byte(command) {
		if b < 0x20 || b > 0x7e {
			return errors.New("AT command must be printable ASCII without line breaks")
		}
	}
	return nil
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

var urcPrefixes = []string{
	"+CMTI", "+CMT", "+CDS", "+CDSI", "+CBM", "+CBS", "+CLIP", "+CLCC", "+CGEV", "+CPIN", "+CREG",
	"+CGREG", "+CEREG", "+C5GREG", "+CEND", "+NMI", "+WIND", "+QIND", "+IND",
	"RING", "+CRING", "NO CARRIER", "BUSY", "NO ANSWER", "VOICE",
	"+SYSINFO", "^SYSINFO", "+MDPI", "+MDEVT", "+MSMSGRPT", "+MMIW",
}

func isURC(line string) bool {
	upper := strings.ToUpper(line)
	for _, prefix := range urcPrefixes {
		if upper == prefix || strings.HasPrefix(upper, prefix+":") || strings.HasPrefix(upper, prefix+" ") {
			return true
		}
	}
	return strings.HasPrefix(line, "\x00")
}

func validateURCFinals(lines []string) (map[string]struct{}, error) {
	allowed := map[string]bool{"CONNECT": true, "NO CARRIER": true, "BUSY": true, "NO ANSWER": true, "NO DIALTONE": true}
	result := make(map[string]struct{}, len(lines))
	for _, line := range lines {
		upper := strings.ToUpper(strings.TrimSpace(line))
		if !allowed[upper] {
			return nil, errors.New("unsupported terminal URC override")
		}
		result[upper] = struct{}{}
	}
	return result, nil
}

func isFinal(line string) bool {
	upper := strings.ToUpper(line)
	switch upper {
	case "OK", "ERROR", "CONNECT", "NO CARRIER", "BUSY", "NO ANSWER", "NO DIALTONE":
		return true
	}
	for _, prefix := range []string{"+CME ERROR", "+CMS ERROR", "+ERR", "+MSM ERROR"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

func isCallProgress(line string) bool {
	switch strings.ToUpper(line) {
	case "CONNECT", "NO CARRIER", "BUSY", "NO ANSWER", "NO DIALTONE":
		return true
	}
	return false
}

func isVoiceAction(command string) bool {
	command = strings.ToUpper(command)
	return strings.HasPrefix(command, "ATD") || command == "ATA" || command == "ATH" || command == "AT+CHUP"
}

func isOrphanFinal(line string) bool {
	upper := strings.ToUpper(line)
	if upper == "NO CARRIER" || upper == "BUSY" || upper == "NO ANSWER" || upper == "NO DIALTONE" || upper == "CONNECT" {
		return false // These may be unsolicited call-state reports while idle.
	}
	return isFinal(line)
}

func isCommandResponse(line, command string) bool {
	upper := strings.ToUpper(strings.TrimSpace(command))
	if !strings.HasPrefix(upper, "AT+") {
		return false
	}
	name := upper[3:]
	end := len(name)
	for i, r := range name {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			end = i
			break
		}
	}
	if end == 0 {
		return false
	}
	return strings.HasPrefix(strings.ToUpper(line), "+"+name[:end]+":")
}

func expectsURCData(line string) bool {
	upper := strings.ToUpper(line)
	for _, prefix := range []string{"+CMT", "+CDS", "+CBM", "+CBS"} {
		if strings.HasPrefix(upper, prefix+":") {
			payload := ""
			if i := strings.IndexByte(upper, ':'); i >= 0 {
				payload = strings.TrimSpace(upper[i+1:])
			}
			return !isHexBlob(payload)
		}
	}
	return false
}

func isHexBlob(value string) bool {
	if len(value) < 8 {
		return false
	}
	for _, r := range strings.ToUpper(value) {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

func (e *Engine) drainTailOK(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-e.tailOK:
		return nil
	case <-timer.C:
		e.mu.Lock()
		e.tailOKUntil = time.Time{}
		select {
		case <-e.tailOK:
		default:
		}
		e.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-e.done:
		return e.unavailable()
	}
}

var _ Transport = (serialport.Port)(nil)
