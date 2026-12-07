package main

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"
)

type fakeCell struct {
	mu               sync.Mutex
	idle             bool
	dialErr, hangErr error
	states           []cellState
	dialed, hangups  int
}

func (f *fakeCell) Idle(context.Context) (bool, error) { return f.idle, nil }
func (f *fakeCell) Dial(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialed++
	return f.dialErr
}
func (f *fakeCell) State(context.Context) (cellState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.states) == 0 {
		return cellActive, nil
	}
	s := f.states[0]
	f.states = f.states[1:]
	return s, nil
}
func (f *fakeCell) Hangup(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hangups++
	return f.hangErr
}
func TestCellOneShotAndHangup(t *testing.T) {
	p, _ := newCallPolicy("123456789", 30*time.Second)
	f := &fakeCell{idle: true, states: []cellState{cellDialing, cellActive}}
	s, e := establish(context.Background(), p, f, "123456789")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	_ = s.Close()
	if f.dialed != 1 || f.hangups != 1 {
		t.Fatal(f)
	}
	if _, e = establish(context.Background(), p, f, "123456789"); e == nil {
		t.Fatal("one-shot reused")
	}
}
func TestCellDenyAndUncertainDialCleanup(t *testing.T) {
	p, _ := newCallPolicy("123456789", 30*time.Second)
	f := &fakeCell{idle: true, dialErr: errors.New("timeout"), hangErr: errors.New("USB lost")}
	if _, e := establish(context.Background(), p, f, "987654321"); e == nil || f.dialed != 0 {
		t.Fatal("unauthorized number dialed")
	}
	_, e := establish(context.Background(), p, f, "123456789")
	if e == nil || f.hangups != 1 {
		t.Fatal("uncertain dial not cleaned up")
	}
}
func TestCellCancelCleansUp(t *testing.T) {
	p, _ := newCallPolicy("123456789", 30*time.Second)
	f := &fakeCell{idle: true, states: []cellState{cellDialing, cellDialing}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, e := establish(ctx, p, f, "123456789"); e == nil || f.hangups != 1 {
		t.Fatal("cancel did not clean up")
	}
}
func rms(v []int16) float64 {
	x := 0.0
	for _, s := range v {
		x += float64(s) * float64(s)
	}
	return math.Sqrt(x / float64(len(v)))
}
func TestResampleFramesAndAliasRejection(t *testing.T) {
	for _, rate := range []int{8000, 16000} {
		makeTone := func(hz float64) []int16 {
			v := make([]int16, rate)
			for i := range v {
				v[i] = int16(10000 * math.Sin(2*math.Pi*hz*float64(i)/float64(rate)))
			}
			return v
		}
		d := newDecimator(rate, 2)
		low := d.process(makeTone(700))
		if len(low) != rate/2 {
			t.Fatal("bad sample count")
		}
		d = newDecimator(rate, 2)
		freq := float64(rate)/2 - 700
		high := d.process(makeTone(freq))
		if rms(high[100:]) > rms(low[100:])*.1 {
			t.Fatalf("insufficient anti-alias filtering %d", rate)
		}
	}
}
