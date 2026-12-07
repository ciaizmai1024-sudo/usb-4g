package main

import (
	"context"
	"errors"
	"testing"
)

type fakeIncoming struct {
	token              string
	incoming, active   bool
	answerErr, hangErr error
	answers, hangups   int
}

func (f *fakeIncoming) MatchIncoming(_ context.Context, token string) (bool, error) {
	return f.incoming && token == f.token, nil
}
func (f *fakeIncoming) Answer(_ context.Context, token string) error {
	if token != f.token {
		return errors.New("stale call")
	}
	f.answers++
	return f.answerErr
}
func (f *fakeIncoming) Active(_ context.Context, token string) (bool, error) {
	return f.active && token == f.token, nil
}
func (f *fakeIncoming) Hangup(_ context.Context, token string) error {
	if token != f.token {
		return errors.New("stale call")
	}
	f.hangups++
	return f.hangErr
}
func TestIncomingNeedsStillRinging(t *testing.T) {
	f := &fakeIncoming{token: "call-1"}
	if _, e := acceptIncoming(context.Background(), f, "call-1"); e == nil || f.answers != 0 || f.hangups != 0 {
		t.Fatal("answered stale call")
	}
}
func TestIncomingAnswerAndCloseOnce(t *testing.T) {
	f := &fakeIncoming{token: "call-1", incoming: true, active: true}
	s, e := acceptIncoming(context.Background(), f, "call-1")
	if e != nil {
		t.Fatal(e)
	}
	_ = s.Close()
	_ = s.Close()
	if f.answers != 1 || f.hangups != 1 {
		t.Fatal(f)
	}
}
func TestIncomingUncertainAnswerCleansUp(t *testing.T) {
	f := &fakeIncoming{token: "call-1", incoming: true, answerErr: errors.New("lost response"), hangErr: errors.New("disconnected")}
	_, e := acceptIncoming(context.Background(), f, "call-1")
	if e == nil || f.hangups != 1 {
		t.Fatal("cleanup missing")
	}
}
func TestIncomingCancellationBeforeAnswer(t *testing.T) {
	f := &fakeIncoming{token: "call-1", incoming: true}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := acceptIncoming(ctx, f, "call-1"); e == nil || f.answers != 0 {
		t.Fatal("answered canceled session")
	}
}
func TestIncomingDoesNotAnswerReplacement(t *testing.T) {
	f := &fakeIncoming{token: "call-2", incoming: true, active: true}
	if _, e := acceptIncoming(context.Background(), f, "call-1"); e == nil || f.answers != 0 || f.hangups != 0 {
		t.Fatal("acted on replacement call")
	}
}
func TestIncomingRejectsEmptyToken(t *testing.T) {
	f := &fakeIncoming{incoming: true, active: true}
	if _, e := acceptIncoming(context.Background(), f, ""); e == nil || f.answers != 0 {
		t.Fatal("accepted empty call token")
	}
}
