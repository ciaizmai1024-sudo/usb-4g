package voice

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestScopedDuplexStartAndVerifiedRestore(t *testing.T) {
	f := newSimulatedDiagnostic()
	var valid atomic.Bool
	valid.Store(true)
	d, err := StartScopedDuplex(context.Background(), f, valid.Load)
	if err != nil {
		d.Abort()
		t.Fatal(err)
	}
	if f.value(hal+0x4c) != 1 || f.value(halRate) != 4000 {
		t.Fatal("scoped startup did not reach playback state")
	}
	if err = d.RestoreScoped(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.value(halRate) != 8000 || f.value(hal+0x4c) != 0 || f.value(hal+0x50) != 0 {
		t.Fatal("restore not read back")
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestScopedDuplexAuthorityLossStopsWritesAndRefusesRestore(t *testing.T) {
	f := newSimulatedDiagnostic()
	var valid atomic.Bool
	valid.Store(true)
	d, err := StartScopedDuplex(context.Background(), f, valid.Load)
	if err != nil {
		d.Abort()
		t.Fatal(err)
	}
	valid.Store(false)
	time.Sleep(60 * time.Millisecond) // writer observes loss
	f.mu.Lock()
	before := f.writeCount
	f.mu.Unlock()
	if err = d.RestoreScoped(context.Background()); !errors.Is(err, ErrScopedAuthority) {
		t.Fatal(err)
	}
	f.mu.Lock()
	after, closed := f.writeCount, f.closed
	f.mu.Unlock()
	if after != before || !closed {
		t.Fatalf("writes after authority loss: %d->%d closed=%v", before, after, closed)
	}
}

func TestScopedDuplexDeadlineExpiryAllowsCleanRestore(t *testing.T) {
	f := newSimulatedDiagnostic()
	var valid atomic.Bool
	valid.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 220*time.Millisecond)
	defer cancel()
	d, err := StartScopedDuplex(ctx, f, valid.Load)
	if err != nil {
		d.Abort()
		t.Fatal(err)
	}
	<-ctx.Done()
	time.Sleep(20 * time.Millisecond)
	if err = d.RestoreScoped(context.Background()); err != nil {
		t.Fatalf("RestoreScoped after call deadline failed: %v", err)
	}
	if f.value(halRate) != 8000 || f.value(hal+0x4c) != 0 || f.value(hal+0x50) != 0 {
		t.Fatal("restore not read back after deadline")
	}
}
