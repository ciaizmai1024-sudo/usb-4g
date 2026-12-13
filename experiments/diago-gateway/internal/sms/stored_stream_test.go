package sms

import (
	"context"
	"errors"
	"testing"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

type streamingAT struct {
	lines   []string
	final   string
	failure error
	command string
}

func (a *streamingAT) Available() bool { return true }
func (a *streamingAT) Exchange(context.Context, string) (atcore.Response, error) {
	panic("unexpected exchange")
}
func (a *streamingAT) Execute(_ context.Context, r atcore.Request) (atcore.Response, error) {
	a.command = r.Command
	for _, line := range a.lines {
		if err := r.OnResponseLine(line); err != nil {
			return atcore.Response{}, err
		}
	}
	return atcore.Response{Final: a.final}, a.failure
}
func TestStreamStoredRaw(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lines   []string
		final   string
		failure error
		want    int
		ok      bool
	}{
		{"ok", []string{"+CMGR: 0,,28", "not-decoded"}, "OK", nil, 1, true},
		{"missing final", []string{"+CMGR: 1,,28", "not-decoded"}, "", errors.New("uncertain"), 1, false},
		{"missing pdu", []string{"+CMGR: 0,,28"}, "OK", nil, 0, false},
		{"bad header", []string{"+CMGR: 5,,28", "not-decoded"}, "OK", nil, 0, false},
		{"extra", []string{"+CMGR: 0,,28", "not-decoded", "extra"}, "OK", nil, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &streamingAT{lines: tc.lines, final: tc.final, failure: tc.failure}
			m, _ := NewATModem(a)
			count := 0
			err := m.StreamStoredRaw(context.Background(), 4, func(r HistoryRecord) error {
				count++
				if r.Index != 4 || r.Raw != "not-decoded" {
					t.Fatal("unexpected record")
				}
				return nil
			})
			if (err == nil) != tc.ok || count != tc.want || a.command != "AT+CMGR=4" {
				t.Fatal(err, count, a.command)
			}
		})
	}
}
func TestStreamStoredRawPersistenceFailure(t *testing.T) {
	a := &streamingAT{lines: []string{"+CMGR: 0,,28", "abc"}, final: "OK"}
	m, _ := NewATModem(a)
	sentinel := errors.New("storage failure")
	if err := m.StreamStoredRaw(context.Background(), 1, func(HistoryRecord) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
}
