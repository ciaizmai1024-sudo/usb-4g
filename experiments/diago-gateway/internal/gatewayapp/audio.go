package gatewayapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gateway "example.com/usb4g/diago-gateway"
)

// pacingModem is the mock-modem audio device. It paces one 20 ms stereo frame
// at a time like the diagnostic capture does, but carries only silence. It is
// not evidence about hardware audio, channel direction or latency.
type pacingModem struct {
	run      context.Context
	stop     context.CancelFunc
	closed   atomic.Bool
	closedMu sync.Mutex
	closeErr error
	ticks    atomic.Uint64
	injected atomic.Uint64
	once     sync.Once
}

func newPacingModem(ctx context.Context) *pacingModem {
	run, cancel := context.WithCancel(ctx)
	return &pacingModem{run: run, stop: cancel}
}
func (m *pacingModem) Capture(ctx context.Context, dst []int16) (int, error) {
	if len(dst) != gateway.DiagnosticCapture.SamplesPerFrame*gateway.DiagnosticCapture.Channels {
		return 0, errors.New("capture buffer must be one full stereo frame")
	}
	timer := time.NewTicker(gateway.FrameDuration)
	defer timer.Stop()
	select {
	case <-m.run.Done():
		return 0, m.run.Err()
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-timer.C:
	}
	if m.closed.Load() {
		return 0, errors.New("mock modem audio closed")
	}
	for i := range dst {
		dst[i] = 0
	}
	m.ticks.Add(1)
	return len(dst), nil
}
func (m *pacingModem) Inject(ctx context.Context, src []int16) error {
	if len(src) != gateway.DiagnosticInject.SamplesPerFrame*gateway.DiagnosticInject.Channels {
		return errors.New("inject buffer must be one mono 4 kHz frame")
	}
	if m.closed.Load() {
		return errors.New("mock modem audio closed")
	}
	select {
	case <-m.run.Done():
		return m.run.Err()
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(gateway.FrameDuration):
	}
	m.injected.Add(1)
	return nil
}
func (m *pacingModem) Close() error {
	var err error
	m.once.Do(func() {
		m.closed.Store(true)
		m.stop()
		m.closedMu.Lock()
		err = m.closeErr
		m.closedMu.Unlock()
	})
	return err
}
func (m *pacingModem) Restore(ctx context.Context, valid func() bool) error {
	if !valid() {
		return gateway.ErrMediaAuthority
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.Close()
}
func (m *pacingModem) Abort() error { return m.Close() }

func (m *pacingModem) Stats() (framesCaptured, framesInjected uint64) {
	return m.ticks.Load(), m.injected.Load()
}

// atLinesToText adapts broker query replies to the upstream ATQuery shape.
// Only the two query kinds the audio verifier issues are mapped; anything else
// is refused rather than guessed.
func atLinesToText(command string, lines []string) (string, error) {
	echo, err := atEcho(command)
	if err != nil {
		return "", err
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, echo) {
			continue
		}
		if echo[0] == '*' {
			// AT*REGRW reads parse "*REGRW: addr, value" themselves; hand them
			// the line unchanged instead of reformatting it.
			return strings.TrimSpace(line), nil
		}
		// The upstream verifier compares the bare firmware string.
		return strings.TrimSpace(line[len(echo):]), nil
	}
	// This firmware answers AT+CGMR with the revision on its own line, without
	// any "+CGMR:" prefix. Only a single unlabelled payload line counts; result
	// codes and unrelated +URC style lines are ignored.
	if echo[0] != '+' {
		return "", fmt.Errorf("no %s response line", echo)
	}
	bare := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		up := strings.ToUpper(trimmed)
		if trimmed == "" || strings.HasPrefix(up, "AT") || strings.HasPrefix(trimmed, "+") ||
			up == "OK" || up == "ERROR" || strings.HasPrefix(up, "+CME ERROR") {
			continue
		}
		if bare == "" {
			bare = trimmed
		}
	}
	if bare != "" {
		return bare, nil
	}
	return "", fmt.Errorf("no %s response line", echo)
}
func atEcho(command string) (string, error) {
	if !strings.HasPrefix(command, "AT") {
		return "", errors.New("command is not AT")
	}
	rest := command[2:]
	prefix := ""
	switch rest[0] {
	case '+', '*':
		prefix = string(rest[0])
		rest = rest[1:]
	}
	name := rest
	if i := strings.IndexAny(name, "=?"); i >= 0 {
		name = name[:i]
	}
	if name == "" {
		return "", errors.New("cannot derive response prefix")
	}
	return prefix + name + ":", nil
}

// audioGenerationMatches binds the private audio device to the exact AT device
// generation the broker reported at startup, so audio cannot be opened against
// a modem that was re-enumerated after the broker took the port. The broker's
// real-mode generation is "nonce;rdev-hex;usb-topology".
func audioGenerationMatches(generation, atDevice string) error {
	parts := strings.Split(generation, ";")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return errors.New("broker generation cannot bind audio")
	}
	if parts[1] == "fake" {
		return errors.New("fake broker cannot authorize real audio")
	}
	want, err := strconv.ParseUint(parts[1], 16, 64)
	if err != nil {
		return errors.New("broker generation rdev unreadable")
	}
	target, err := filepath.EvalSymlinks(atDevice)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return errors.New("audio at_device is not a character device")
	}
	got, ok := fileRdev(info)
	if !ok {
		return errors.New("device generation unreadable on this platform")
	}
	if got != want {
		return errors.New("audio device generation differs from the broker AT device")
	}
	return nil
}

// newBrokerATQuery binds a bounded read-only AT channel to the run context.
// The upstream audio verifier has no context-aware ATQuery, so this closure
// must enforce its own deadline on every call.
func newBrokerATQuery(client *gateway.BrokerClient, ctx context.Context, timeout time.Duration) func(string) (string, error) {
	return func(command string) (string, error) {
		// AT*REGRW is case sensitive, so the command is sent exactly as the
		// upstream verifier wrote it; only surrounding space is trimmed.
		call, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		lines, err := client.Query(call, strings.TrimSpace(command))
		if err != nil {
			return "", err
		}
		return atLinesToText(strings.TrimSpace(command), lines)
	}
}

// firmwareConfirmed reads the firmware revision through the broker and returns
// only a boolean; callers must log the boolean, never the revision.
func firmwareConfirmed(client *gateway.BrokerClient, ctx context.Context, expected string) (bool, error) {
	if expected == "" {
		return false, errors.New("expected firmware missing")
	}
	lines, err := client.Query(ctx, "AT+CGMR")
	if err != nil {
		return false, err
	}
	value, err := atLinesToText("AT+CGMR", lines)
	if err != nil {
		return false, err
	}
	return value == expected, nil
}
