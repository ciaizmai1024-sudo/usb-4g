package mobiledata

import (
	"context"
	"reflect"
	"testing"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

type scriptedAT struct {
	t     *testing.T
	steps []struct {
		command string
		lines   []string
		final   string
	}
	position int
}

func (s *scriptedAT) Exchange(_ context.Context, command string) (atcore.Response, error) {
	s.t.Helper()
	if s.position >= len(s.steps) {
		s.t.Fatalf("unexpected AT command %q", command)
	}
	step := s.steps[s.position]
	s.position++
	if command != step.command {
		s.t.Fatalf("AT command %q, want %q", command, step.command)
	}
	return atcore.Response{Command: command, Lines: step.lines, Final: step.final}, nil
}

func (s *scriptedAT) assertDone() {
	s.t.Helper()
	if s.position != len(s.steps) {
		s.t.Fatalf("used %d of %d scripted AT commands", s.position, len(s.steps))
	}
}

func TestParseML307AStatusIPv4AndIPv6(t *testing.T) {
	got, err := ParseML307AStatus([]string{
		`+MDIALUP: 1,1,"10.43.159.12","10.43.159.1","183.230.126.225","183.230.126.224"`,
		`+MDIALUP: 1,1,"2409:8961:2a03:8797::1","2409:8961:2a03:8797::1","2409:8060:20ea:201::1","2409:8060:20ea:101::1"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Session{
		Connected: true, ContextID: 1,
		IPv4: "10.43.159.12", IPv4GW: "10.43.159.1", IPv4DNS: []string{"183.230.126.225", "183.230.126.224"},
		IPv6: "2409:8961:2a03:8797::1", IPv6GW: "2409:8961:2a03:8797::1", IPv6DNS: []string{"2409:8060:20ea:201::1", "2409:8060:20ea:101::1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("session = %#v, want %#v", got, want)
	}
}

func TestParseML307AStatusDisconnected(t *testing.T) {
	for _, lines := range [][]string{nil, {`+MDIALUP: 1,0`}} {
		got, err := ParseML307AStatus(lines)
		if err != nil {
			t.Fatal(err)
		}
		if got.Connected || got.ContextID != 1 {
			t.Fatalf("disconnected session for %#v = %#v", lines, got)
		}
	}
}

func TestParseML307AStatusRejectsMalformedOrMissingContext(t *testing.T) {
	for _, lines := range [][]string{
		{`+MDIALUP: 1,2`},
		{`+MDIALUP: 1,1,"not-an-ip","","",""`},
		{`+MDIALUP: 2,0`},
		{`+MDIALUP: garbage`},
	} {
		if _, err := ParseML307AStatus(lines); err == nil {
			t.Errorf("accepted invalid response %#v", lines)
		}
	}
}

func TestML307AConnectIsIdempotentAndVerifiesSession(t *testing.T) {
	at := &scriptedAT{t: t, steps: []struct {
		command string
		lines   []string
		final   string
	}{
		{command: "AT+MDIALUP?", lines: []string{`+MDIALUP: 1,0`}, final: "OK"},
		{command: "AT+MDIALUP=1,1", final: "OK"},
		{command: "AT+MDIALUP?", lines: []string{`+MDIALUP: 1,1,"10.42.18.188","","183.230.126.225","183.230.126.224"`}, final: "OK"},
	}}
	modem, err := NewML307A(at)
	if err != nil {
		t.Fatal(err)
	}
	session, err := modem.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !session.Connected || session.IPv4 != "10.42.18.188" || len(session.IPv4DNS) != 2 {
		t.Fatalf("connected session = %#v", session)
	}
	at.assertDone()
}

func TestML307AConnectDoesNotRedialActiveSession(t *testing.T) {
	at := &scriptedAT{t: t, steps: []struct {
		command string
		lines   []string
		final   string
	}{{command: "AT+MDIALUP?", lines: []string{`+MDIALUP: 1,1,"10.42.18.188","","",""`}, final: "OK"}}}
	modem, err := NewML307A(at)
	if err != nil {
		t.Fatal(err)
	}
	session, err := modem.Connect(context.Background())
	if err != nil || !session.Connected {
		t.Fatalf("idempotent connect = %#v, %v", session, err)
	}
	at.assertDone()
}

func TestML307ADisconnectConfirmsSessionEnded(t *testing.T) {
	at := &scriptedAT{t: t, steps: []struct {
		command string
		lines   []string
		final   string
	}{
		{command: "AT+MDIALUP?", lines: []string{`+MDIALUP: 1,1,"10.42.18.188","","",""`}, final: "OK"},
		{command: "AT+MDIALUP=1,0", final: "OK"},
		{command: "AT+MDIALUP?", lines: []string{`+MDIALUP: 1,0`}, final: "OK"},
	}}
	modem, err := NewML307A(at)
	if err != nil {
		t.Fatal(err)
	}
	if err := modem.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	at.assertDone()
}

func TestML307ACloseClosesOwnedResourcesOnce(t *testing.T) {
	modem, err := NewML307A(&scriptedAT{t: t})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	modem.closeFn = func() error {
		calls++
		return nil
	}
	if err := modem.Close(); err != nil {
		t.Fatal(err)
	}
	if err := modem.Close(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("owned device close count = %d, want 1", calls)
	}
}
