package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeInSIP struct {
	answerErr, closeErr error
	done                chan struct{}
	closed              int
	wait                func(context.Context) error
}

func (f *fakeInSIP) WaitAnswer(c context.Context) error {
	if f.wait != nil {
		return f.wait(c)
	}
	return f.answerErr
}
func (f *fakeInSIP) Done() <-chan struct{}       { return f.done }
func (f *fakeInSIP) Close(context.Context) error { f.closed++; return f.closeErr }

type fakeInMedia struct {
	startErr, closeErr, err error
	done                    chan struct{}
	started, closed         int
}

func (f *fakeInMedia) Start(context.Context) error { f.started++; return f.startErr }
func (f *fakeInMedia) Done() <-chan struct{}       { return f.done }
func (f *fakeInMedia) Err() error                  { return f.err }
func (f *fakeInMedia) Close() error                { f.closed++; return f.closeErr }
func newBridgeFakes() (*fakeIncoming, *fakeInSIP, *fakeInMedia, chan struct{}) {
	return &fakeIncoming{token: "c", incoming: true, active: true}, &fakeInSIP{done: make(chan struct{})}, &fakeInMedia{done: make(chan struct{})}, make(chan struct{})
}
func TestBridgeSIPDeclineNeverAnswersCell(t *testing.T) {
	c, s, m, end := newBridgeFakes()
	s.answerErr = errors.New("declined")
	e := bridgeIncoming(context.Background(), "c", c, end, s, m, time.Second)
	if e == nil || c.answers != 0 || m.started != 0 || s.closed != 1 {
		t.Fatal(e, c, s, m)
	}
}
func TestBridgeCallerGoneBeforeSIPAnswer(t *testing.T) {
	c, s, m, end := newBridgeFakes()
	close(end)
	e := bridgeIncoming(context.Background(), "c", c, end, s, m, time.Second)
	if e == nil || c.answers != 0 || m.started != 0 || s.closed != 1 {
		t.Fatal(e, c, s, m)
	}
}
func TestBridgeSIPByeCleansEverything(t *testing.T) {
	c, s, m, end := newBridgeFakes()
	close(s.done)
	e := bridgeIncoming(context.Background(), "c", c, end, s, m, time.Second)
	if e == nil || c.answers != 1 || c.hangups != 1 || m.started != 0 || s.closed != 1 {
		t.Fatal(e, c, s, m)
	}
}
func TestBridgeAudioFailureSurfacesAllCleanup(t *testing.T) {
	c, s, m, end := newBridgeFakes()
	m.startErr = errors.New("audio start")
	m.closeErr = errors.New("restore failed")
	c.hangErr = errors.New("USB lost")
	s.closeErr = errors.New("BYE failed")
	e := bridgeIncoming(context.Background(), "c", c, end, s, m, time.Second)
	if e == nil || !strings.Contains(e.Error(), "restore failed") || !strings.Contains(e.Error(), "USB lost") || !strings.Contains(e.Error(), "BYE failed") || m.closed != 1 || c.hangups != 1 {
		t.Fatal(e)
	}
}
func TestBridgeTimeoutCancelsUnansweredSIP(t *testing.T) {
	c, s, m, end := newBridgeFakes()
	s.wait = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	e := bridgeIncoming(context.Background(), "c", c, end, s, m, 20*time.Millisecond)
	if e == nil || c.answers != 0 || s.closed != 1 || m.started != 0 {
		t.Fatal(e)
	}
}
func TestBridgeCellEndAfterStart(t *testing.T) {
	c, s, m, end := newBridgeFakes()
	close(m.done)
	m.err = errors.New("USB lost")
	e := bridgeIncoming(context.Background(), "c", c, end, s, m, time.Second)
	if e == nil || !strings.Contains(e.Error(), "USB lost") || m.started != 1 || m.closed != 1 || c.hangups != 1 || s.closed != 1 {
		t.Fatal(e)
	}
}
