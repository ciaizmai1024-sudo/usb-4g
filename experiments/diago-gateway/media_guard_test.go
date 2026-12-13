package gateway

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

type managedFake struct {
	restores, aborts atomic.Int32
	capture          func(context.Context) error
	restore          func(context.Context) error
}

func (f *managedFake) Capture(ctx context.Context, b []int16) (int, error) {
	if f.capture != nil {
		if err := f.capture(ctx); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}
func (f *managedFake) Inject(context.Context, []int16) error { return nil }
func (f *managedFake) Restore(ctx context.Context, valid func() bool) error {
	if !valid() {
		return ErrMediaAuthority
	}
	f.restores.Add(1)
	if f.restore != nil {
		return f.restore(ctx)
	}
	return nil
}
func (f *managedFake) Abort() error { f.aborts.Add(1); return nil }
func fakeOpen(f *managedFake) func(context.Context) (ManagedMedia, error) {
	return func(context.Context) (ManagedMedia, error) { return f, nil }
}

func TestMediaGuardSingleOwnerAndCleanClose(t *testing.T) {
	var g MediaGuard
	f := new(managedFake)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	valid := func() bool { return true }
	m, err := g.Open(ctx, valid, fakeOpen(f))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = g.Open(ctx, valid, fakeOpen(f)); !errors.Is(err, ErrMediaBusy) {
		t.Fatal(err)
	}
	if err = m.Inject(ctx, make([]int16, 80)); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Capture(ctx, make([]int16, 640)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if f.restores.Load() != 1 || f.aborts.Load() != 0 {
		t.Fatal("did not cleanly restore once")
	}
	n, err := g.Open(context.Background(), valid, fakeOpen(new(managedFake)))
	if err != nil {
		t.Fatal(err)
	}
	_ = n.Close()
}

func TestMediaGuardGenerationLossAbortsWithoutRestore(t *testing.T) {
	var g MediaGuard
	var valid atomic.Bool
	valid.Store(true)
	started := make(chan struct{})
	f := &managedFake{capture: func(c context.Context) error { close(started); <-c.Done(); return c.Err() }}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	m, err := g.Open(ctx, valid.Load, fakeOpen(f))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := m.Capture(ctx, nil); done <- err }()
	<-started
	valid.Store(false)
	select {
	case err = <-done:
		if !errors.Is(err, ErrMediaAuthority) {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("generation loss did not cancel I/O")
	}
	if !errors.Is(m.Close(), ErrMediaRecovery) || f.restores.Load() != 0 || f.aborts.Load() != 1 {
		t.Fatal("lost generation attempted restore or failed to latch")
	}
	valid.Store(true)
	if _, err = g.Open(ctx, valid.Load, fakeOpen(f)); !errors.Is(err, ErrMediaRecovery) {
		t.Fatal("new generation bypassed latch", err)
	}
	if err = g.Recover(ctx, func(context.Context) error { return io.ErrUnexpectedEOF }); !errors.Is(err, ErrMediaRecovery) {
		t.Fatal(err)
	}
	if err = g.Recover(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	n, err := g.Open(ctx, valid.Load, fakeOpen(new(managedFake)))
	if err != nil {
		t.Fatal(err)
	}
	_ = n.Close()
}

func TestMediaGuardCancelsRestoreOnAuthorityLoss(t *testing.T) {
	var g MediaGuard
	var valid atomic.Bool
	valid.Store(true)
	restoring := make(chan struct{})
	f := &managedFake{restore: func(ctx context.Context) error { close(restoring); <-ctx.Done(); return ctx.Err() }}
	m, err := g.Open(context.Background(), valid.Load, fakeOpen(f))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- m.Close() }()
	<-restoring
	valid.Store(false)
	select {
	case err := <-done:
		if !errors.Is(err, ErrMediaRecovery) || f.aborts.Load() != 1 {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("restore was not canceled")
	}
}

func TestMediaGuardRestoreFailureAndPartialStartup(t *testing.T) {
	for _, startup := range []bool{false, true} {
		var g MediaGuard
		f := &managedFake{restore: func(context.Context) error { return io.ErrUnexpectedEOF }}
		hook := fakeOpen(f)
		if startup {
			hook = func(context.Context) (ManagedMedia, error) { return f, io.ErrUnexpectedEOF }
		}
		m, err := g.Open(context.Background(), func() bool { return true }, hook)
		if !startup {
			if err != nil {
				t.Fatal(err)
			}
			err = m.Close()
		}
		if !errors.Is(err, ErrMediaRecovery) || f.aborts.Load() != 1 {
			t.Fatal("unknown outcome did not close and latch", err)
		}
		if _, err = g.Open(context.Background(), func() bool { return true }, fakeOpen(f)); !errors.Is(err, ErrMediaRecovery) {
			t.Fatal(err)
		}
	}
}
