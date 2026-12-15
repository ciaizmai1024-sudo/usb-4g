// Package fakemodem provides a bounded, hardware-free ML307A-like AT stream.
package fakemodem

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

type Options struct {
	DropSMSFinal   bool
	DropDialFinal  bool
	PauseSubmit    <-chan struct{}
	Stored         []string // synthetic PDUs returned by CMGL in PDU mode
	InitialPDU     bool
	CMGLPauseAfter int
	CMGLPause      <-chan struct{}
	CMGLDropFinal  bool
	CMGDFailures   int    // initial single-slot deletes rejected by the fake
	CMGRPDU        string // optional synthetic response body for CMGR tests
	CNMIResponse   string // optional synthetic read-only settings response
}

type Modem struct {
	writes        sync.Mutex
	mu            sync.Mutex
	queue         chan []byte
	done          chan struct{}
	once          sync.Once
	rest          []byte // read by the sole AT reader
	command, call string
	mode          string
	prompt        bool
	log           []string
	options       Options
}

func New(options Options) *Modem {
	mode := "1"
	if options.InitialPDU {
		mode = "0"
	}
	return &Modem{queue: make(chan []byte, 64), done: make(chan struct{}), mode: mode, options: options}
}

func (m *Modem) Close() error { m.once.Do(func() { close(m.done) }); return nil }

func (m *Modem) ReadContext(ctx context.Context, p []byte) (int, error) {
	if len(m.rest) == 0 {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-m.done:
			return 0, io.EOF
		case m.rest = <-m.queue:
		}
	}
	n := copy(p, m.rest)
	m.rest = m.rest[n:]
	return n, nil
}

func (m *Modem) emit(ctx context.Context, parts ...string) error {
	for _, part := range parts {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.done:
			return io.ErrClosedPipe
		case m.queue <- []byte(part):
		}
	}
	return nil
}

func (m *Modem) Inject(ctx context.Context, lines string) error { return m.emit(ctx, lines) }

func (m *Modem) Ring(ctx context.Context) error {
	m.mu.Lock()
	m.call = `+CLCC: 1,1,4,0,0,"10001",129`
	m.mu.Unlock()
	return m.emit(ctx, "\r\nRING\r\n+CRING: VOICE\r\n+CLIP: \"10001\",129\r\n")
}

func (m *Modem) End(ctx context.Context) error {
	m.mu.Lock()
	m.call = ""
	m.mu.Unlock()
	return m.emit(ctx, "\r\nNO CARRIER\r\n")
}

func (m *Modem) Commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.log...)
}

func (m *Modem) WriteContext(ctx context.Context, p []byte) (int, error) {
	m.writes.Lock()
	defer m.writes.Unlock()
	for i, b := range p {
		select {
		case <-ctx.Done():
			return i, ctx.Err()
		case <-m.done:
			return i, io.ErrClosedPipe
		default:
		}
		if m.prompt {
			if b != 0x1a {
				continue
			}
			m.prompt = false
			m.mu.Lock()
			m.record("PDU+CTRL-Z")
			m.mu.Unlock()
			if m.options.PauseSubmit != nil {
				select {
				case <-ctx.Done():
					return i + 1, ctx.Err()
				case <-m.done:
					return i + 1, io.ErrClosedPipe
				case <-m.options.PauseSubmit:
				}
			}
			final := "\r\nOK\r\n"
			if m.options.DropSMSFinal {
				final = ""
			}
			parts := []string{"\r\n+CM", "GS: 42\r\n" + final}
			if err := m.emit(ctx, parts...); err != nil {
				return i + 1, err
			}
			continue
		}
		if b != '\r' {
			if len(m.command) >= 256 {
				return i, errors.New("mock command exceeds bound")
			}
			m.command += string(b)
			continue
		}
		cmd := m.command
		m.command = ""
		if err := m.respond(ctx, cmd); err != nil {
			return i + 1, err
		}
	}
	return len(p), nil
}

func (m *Modem) record(cmd string) {
	if len(m.log) < 1024 {
		m.log = append(m.log, cmd)
	}
}

func (m *Modem) respond(ctx context.Context, cmd string) error {
	m.mu.Lock()
	m.record(cmd)
	body, final := "", "OK"
	switch {
	case cmd == "AT":
	case cmd == "AT+CLCC":
		body = m.call
	case cmd == "AT+CGMR":
		body = "mock"
	case cmd == "AT+CSQ":
		body = "+CSQ: 18,99"
	case cmd == "AT+CSCA?":
		body = `+CSCA: "",145`
	case cmd == "AT+CPMS?":
		body = fmt.Sprintf(`+CPMS: "SM",%d,50,"SM",%d,50,"SM",%d,50`, len(m.options.Stored), len(m.options.Stored), len(m.options.Stored))
	case cmd == "AT+CMGF?":
		body = "+CMGF: " + m.mode
	case cmd == "AT+CNMI?":
		body = m.options.CNMIResponse
		if body == "" {
			body = "+CNMI: 2,1,0,0,0"
		}
	case cmd == "AT+CMGF=0" || cmd == "AT+CMGF=1":
		m.mode = cmd[len(cmd)-1:]
	case strings.HasPrefix(cmd, "AT+CMGS=") && m.mode == "0":
		m.prompt = true
		m.mu.Unlock()
		return m.emit(ctx, "\r\n", "> ")
	case cmd == "AT+CMGL=4" && m.mode == "0":
		m.mu.Unlock()
		go func() {
			for i, pdu := range m.options.Stored {
				if m.emit(ctx, fmt.Sprintf("\r\n+CMGL: %d,0,,%d\r\n%s\r\n", i+1, len(pdu)/2-1, pdu)) != nil {
					return
				}
				if m.options.CMGLPauseAfter == i+1 && m.options.CMGLPause != nil {
					select {
					case <-ctx.Done():
						return
					case <-m.done:
						return
					case <-m.options.CMGLPause:
					}
				}
			}
			if !m.options.CMGLDropFinal {
				_ = m.emit(ctx, "\r\nOK\r\n")
			}
		}()
		return nil
	case strings.HasPrefix(cmd, "AT+CMGR=") && m.mode == "0":
		pdu := m.options.CMGRPDU
		if pdu == "" {
			pdu = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
		}
		body = "+CMGR: 0,,28\r\n" + pdu
	case strings.HasPrefix(cmd, "ATD") && m.call == "":
		m.call = `+CLCC: 1,0,0,0,0,"` + strings.TrimSuffix(cmd[3:], ";") + `",129`
		if m.options.DropDialFinal {
			m.mu.Unlock()
			return nil
		}
	case cmd == "ATA" && strings.HasPrefix(m.call, "+CLCC: 1,1,4"):
		m.call = strings.Replace(m.call, "1,1,4", "1,1,0", 1)
	case cmd == "ATH" || cmd == "AT+CHUP":
		m.call = ""
	case strings.HasPrefix(cmd, "AT+CMGD="):
		if m.options.CMGDFailures > 0 {
			m.options.CMGDFailures--
			final = "ERROR"
		}
	default:
		final = "ERROR"
	}
	m.mu.Unlock()
	if body != "" {
		return m.emit(ctx, "\r\n"+body+"\r\n"+final+"\r\n")
	}
	return m.emit(ctx, "\r\n", final+"\r\n")
}
