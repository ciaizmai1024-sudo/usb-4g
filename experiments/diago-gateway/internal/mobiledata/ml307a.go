package mobiledata

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"

	"example.com/usb4g/diago-gateway/internal/atcore"
	"example.com/usb4g/diago-gateway/internal/serialport"
)

const ml307aContextID = 1

// ML307A implements the ML307A RNDIS/ECM AT data-session commands. The module's
// USB mode and APN are intentionally left untouched; configure those separately
// when needed, then explicitly call Connect.
type ML307A struct {
	at        ATCommander
	mu        sync.Mutex
	closeFn   func() error
	closeOnce sync.Once
	closeErr  error
}

func NewML307A(at ATCommander) (*ML307A, error) {
	if at == nil {
		return nil, errors.New("AT commander is required")
	}
	return &ML307A{at: at}, nil
}

func newML307ADriver(config DriverConfig) (Modem, error) {
	if strings.TrimSpace(config.ControlDevice) == "" {
		return nil, errors.New("ML307A AT control device is required")
	}
	port, err := serialport.Open(config.ControlDevice, serialport.Options{BaudRate: config.BaudRate})
	if err != nil {
		return nil, fmt.Errorf("open ML307A AT device: %w", err)
	}
	engine, err := atcore.New(port, atcore.Config{})
	if err != nil {
		_ = port.Close()
		return nil, fmt.Errorf("start ML307A AT engine: %w", err)
	}
	modem, err := NewML307A(engine)
	if err != nil {
		_ = engine.Close()
		return nil, err
	}
	modem.closeFn = engine.Close
	return modem, nil
}

func (m *ML307A) Close() error {
	m.closeOnce.Do(func() {
		if m.closeFn != nil {
			m.closeErr = m.closeFn()
		}
	})
	return m.closeErr
}

func (m *ML307A) Connect(ctx context.Context) (Session, error) {
	if ctx == nil {
		return Session{}, errors.New("context is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, err := m.query(ctx)
	if err != nil {
		return Session{}, err
	}
	if current.Connected {
		return current, nil
	}
	response, err := m.at.Exchange(ctx, "AT+MDIALUP=1,1")
	if err != nil {
		return Session{}, fmt.Errorf("start ML307A data session: %w", err)
	}
	if !strings.EqualFold(response.Final, "OK") {
		return Session{}, fmt.Errorf("ML307A data dial finished with %q", response.Final)
	}
	connected, err := m.query(ctx)
	if err != nil {
		return Session{}, err
	}
	if !connected.Connected {
		return Session{}, errors.New("ML307A reported success but data session is not active")
	}
	return connected, nil
}

func (m *ML307A) Status(ctx context.Context) (Session, error) {
	if ctx == nil {
		return Session{}, errors.New("context is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.query(ctx)
}

func (m *ML307A) Disconnect(ctx context.Context) error {
	if ctx == nil {
		return errors.New("context is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, err := m.query(ctx)
	if err != nil {
		return err
	}
	if !current.Connected {
		return nil
	}
	response, err := m.at.Exchange(ctx, "AT+MDIALUP=1,0")
	if err != nil {
		return fmt.Errorf("stop ML307A data session: %w", err)
	}
	if !strings.EqualFold(response.Final, "OK") {
		return fmt.Errorf("ML307A disconnect finished with %q", response.Final)
	}
	final, err := m.query(ctx)
	if err != nil {
		return err
	}
	if final.Connected {
		return errors.New("ML307A data session remains active after disconnect")
	}
	return nil
}

func (m *ML307A) query(ctx context.Context) (Session, error) {
	response, err := m.at.Exchange(ctx, "AT+MDIALUP?")
	if err != nil {
		return Session{}, fmt.Errorf("query ML307A data session: %w", err)
	}
	if !strings.EqualFold(response.Final, "OK") {
		return Session{}, fmt.Errorf("ML307A status query finished with %q", response.Final)
	}
	session, err := ParseML307AStatus(response.Lines)
	if err != nil {
		return Session{}, fmt.Errorf("parse ML307A status records %q: %w", response.Lines, err)
	}
	return session, nil
}

// ParseML307AStatus parses AT+MDIALUP? response records. It is exported so
// vendor responses can be checked offline without touching a modem.
func ParseML307AStatus(lines []string) (Session, error) {
	var result Session
	if len(lines) == 0 {
		// Some ML307A firmware revisions return bare OK while the PDP context is
		// inactive, and include +MDIALUP records only for an active session.
		return Session{ContextID: ml307aContextID}, nil
	}
	seen := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToUpper(line), "+MDIALUP:") {
			continue
		}
		seen = true
		payload := strings.TrimSpace(line[len("+MDIALUP:"):])
		reader := csv.NewReader(strings.NewReader(payload))
		reader.TrimLeadingSpace = true
		reader.FieldsPerRecord = -1
		fields, err := reader.Read()
		if err != nil || len(fields) < 2 || len(fields) > 6 {
			return Session{}, errors.New("malformed +MDIALUP status record")
		}
		contextID, err := strconv.Atoi(strings.TrimSpace(fields[0]))
		if err != nil || contextID < 1 || contextID > 16 {
			return Session{}, errors.New("invalid +MDIALUP context id")
		}
		active, err := strconv.Atoi(strings.TrimSpace(fields[1]))
		if err != nil || (active != 0 && active != 1) {
			return Session{}, errors.New("invalid +MDIALUP connection state")
		}
		if contextID != ml307aContextID {
			continue
		}
		result.ContextID = contextID
		if active == 0 {
			continue
		}
		result.Connected = true
		values := make([]string, 4)
		for i := 0; i < 4 && i+2 < len(fields); i++ {
			values[i] = strings.TrimSpace(fields[i+2])
		}
		if values[0] != "" {
			ip := net.ParseIP(values[0])
			if ip == nil {
				return Session{}, errors.New("invalid IP address in +MDIALUP record")
			}
			if ip.To4() != nil {
				result.IPv4 = values[0]
			} else {
				result.IPv6 = values[0]
			}
		}
		if values[1] != "" {
			ip := net.ParseIP(values[1])
			if ip == nil {
				return Session{}, errors.New("invalid gateway address in +MDIALUP record")
			}
			if ip.To4() != nil {
				result.IPv4GW = values[1]
			} else {
				result.IPv6GW = values[1]
			}
		}
		for _, dns := range values[2:] {
			if dns == "" {
				continue
			}
			ip := net.ParseIP(dns)
			if ip == nil {
				return Session{}, errors.New("invalid DNS address in +MDIALUP record")
			}
			if ip.To4() != nil {
				result.IPv4DNS = appendUnique(result.IPv4DNS, dns)
			} else {
				result.IPv6DNS = appendUnique(result.IPv6DNS, dns)
			}
		}
	}
	if !seen || result.ContextID == 0 {
		return Session{}, errors.New("+MDIALUP status did not include PDP context 1")
	}
	return result, nil
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
