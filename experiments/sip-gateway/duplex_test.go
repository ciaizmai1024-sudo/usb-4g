package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakePCM struct {
	in     chan []int16
	mu     sync.Mutex
	out    [][]int16
	closes int
}

func (f *fakePCM) Start(context.Context) (<-chan []int16, error) { return f.in, nil }
func (f *fakePCM) Write4k(v []int16) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.out = append(f.out, append([]int16(nil), v...))
	return nil
}
func (f *fakePCM) Close() error { f.mu.Lock(); defer f.mu.Unlock(); f.closes++; return nil }
func TestAdapterConcurrentDuplexAndCleanup(t *testing.T) {
	f := &fakePCM{in: make(chan []int16, 5)}
	p := newPCMAdapter(f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, e := p.Start(ctx)
	if e != nil {
		t.Fatal(e)
	}
	up := make([]int16, 160)
	for i := range up {
		up[i] = 1000
	}
	down := make([]int16, 320)
	for i := range down {
		down[i] = 2000
	}
	f.in <- down
	if e = p.Write(up); e != nil {
		t.Fatal(e)
	}
	select {
	case frame := <-out:
		if len(frame) != 160 {
			t.Fatal("downlink length")
		}
	case <-time.After(time.Second):
		t.Fatal("no downlink")
	}
	if len(f.out) != 1 || len(f.out[0]) != 80 {
		t.Fatal("uplink length")
	}
	if e = p.Close(); e != nil {
		t.Fatal(e)
	}
	_ = p.Close()
	if f.closes != 1 {
		t.Fatal("not closed once")
	}
}
func TestAdapterDeviceFailure(t *testing.T) {
	f := &fakePCM{in: make(chan []int16, 1)}
	p := newPCMAdapter(f)
	out, e := p.Start(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	f.in <- []int16{1}
	select {
	case _, ok := <-out:
		if ok {
			t.Fatal("unexpected audio")
		}
	case <-time.After(time.Second):
		t.Fatal("invalid frame did not terminate")
	}
	if e = p.Write(make([]int16, 160)); e == nil {
		t.Fatal("failed stream still accepted writes")
	}
	if !errors.Is(p.Close(), p.failure()) {
		t.Fatal("failure lost")
	}
}
