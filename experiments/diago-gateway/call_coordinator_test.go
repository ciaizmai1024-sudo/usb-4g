package gateway

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeController struct {
	mu                                             sync.Mutex
	idleErr, dialErr, activeErr, hangErr, afterErr error
	dials, hangs                                   int
}

func (f *fakeController) ConfirmIdle(context.Context) error { return f.idleErr }
func (f *fakeController) Dial(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dials++
	return f.dialErr
}
func (f *fakeController) WaitActive(context.Context) error { return f.activeErr }
func (f *fakeController) Hangup(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hangs++
	return f.hangErr
}
func (f *fakeController) ConfirmIdleAfterHangup(context.Context) error { return f.afterErr }
func TestCoordinatorOneShotAndCleanup(t *testing.T) {
	f := &fakeController{}
	c, _ := NewOutboundCoordinator("123456789", 30*time.Second, f)
	ran := false
	err := c.Run(context.Background(), "123456789", func(context.Context) error { ran = true; return nil })
	if err != nil || !ran || f.dials != 1 || f.hangs != 1 {
		t.Fatal(err, f)
	}
	if c.Run(context.Background(), "123456789", func(context.Context) error { return nil }) == nil {
		t.Fatal("reused authorization")
	}
}
func TestCoordinatorDialUncertainLocks(t *testing.T) {
	f := &fakeController{dialErr: errors.New("timeout"), hangErr: errors.New("USB lost")}
	c, _ := NewOutboundCoordinator("123456789", 30*time.Second, f)
	e := c.Run(context.Background(), "123456789", func(context.Context) error { t.Error("media started"); return nil })
	if e == nil || f.hangs != 1 {
		t.Fatal(e)
	}
	phase, _ := c.machine.State()
	if phase != CallUncertain {
		t.Fatal(phase)
	}
}
func TestCoordinatorDeniesNumberAndCancellation(t *testing.T) {
	f := &fakeController{}
	c, _ := NewOutboundCoordinator("123456789", 30*time.Second, f)
	if c.Run(context.Background(), "987654321", func(context.Context) error { return nil }) == nil || f.dials != 0 {
		t.Fatal("unauthorized dial")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c.Run(ctx, "123456789", func(context.Context) error { return nil }) == nil || f.dials != 0 {
		t.Fatal("canceled dial")
	}
}
func TestCoordinatorIdleUnknownLocksLine(t *testing.T) {
	f := &fakeController{idleErr: errors.New("USB lost")}
	c, _ := NewOutboundCoordinator("123456789", 30*time.Second, f)
	if c.Run(context.Background(), "123456789", func(context.Context) error { return nil }) == nil {
		t.Fatal("idle failure ignored")
	}
	phase, _ := c.machine.State()
	if phase != CallUncertain || f.dials != 0 {
		t.Fatal("unknown state incorrectly cleared", phase)
	}
}

type cancelController struct {
	entered       chan struct{}
	hangs         int
	cleanupCtxErr error
}

func (f *cancelController) ConfirmIdle(context.Context) error { return nil }
func (f *cancelController) Dial(ctx context.Context, _ string) error {
	close(f.entered)
	<-ctx.Done()
	return ctx.Err()
}
func (f *cancelController) WaitActive(context.Context) error { return errors.New("unexpected") }
func (f *cancelController) Hangup(ctx context.Context) error {
	f.hangs++
	f.cleanupCtxErr = ctx.Err()
	return nil
}
func (f *cancelController) ConfirmIdleAfterHangup(ctx context.Context) error { return ctx.Err() }
func TestCoordinatorCancellationDuringDialStillCleansUp(t *testing.T) {
	f := &cancelController{entered: make(chan struct{})}
	c, _ := NewOutboundCoordinator("123456789", 30*time.Second, f)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- c.Run(ctx, "123456789", func(context.Context) error { t.Error("media started"); return nil })
	}()
	<-f.entered
	cancel()
	select {
	case err := <-done:
		if err == nil || f.hangs != 1 || f.cleanupCtxErr != nil {
			t.Fatal(err, f.hangs, f.cleanupCtxErr)
		}
	case <-time.After(time.Second):
		t.Fatal("cleanup did not finish")
	}
	phase, _ := c.machine.State()
	if phase != CallIdle {
		t.Fatal("confirmed cleanup not idle", phase)
	}
}

type blockingCleanupController struct{ fakeController }

func (*blockingCleanupController) Hangup(ctx context.Context) error                 { <-ctx.Done(); return ctx.Err() }
func (*blockingCleanupController) ConfirmIdleAfterHangup(ctx context.Context) error { return ctx.Err() }
func TestCoordinatorCleanupDeadlineLocksUncertain(t *testing.T) {
	f := &blockingCleanupController{}
	c, _ := NewOutboundCoordinator("123456789", 30*time.Second, f)
	c.cleanupTimeout = 25 * time.Millisecond
	start := time.Now()
	err := c.Run(context.Background(), "123456789", func(context.Context) error { return nil })
	if err == nil || time.Since(start) > time.Second {
		t.Fatal("cleanup timeout not enforced", err)
	}
	phase, _ := c.machine.State()
	if phase != CallUncertain {
		t.Fatal("timed out cleanup marked idle", phase)
	}
}
func TestCoordinatorConcurrentCallDenied(t *testing.T) {
	f := &fakeController{}
	c, _ := NewOutboundCoordinator("123456789", 30*time.Second, f)
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- c.Run(context.Background(), "123456789", func(context.Context) error { close(started); <-release; return nil })
	}()
	<-started
	if c.Run(context.Background(), "123456789", func(context.Context) error { return nil }) == nil {
		t.Fatal("second call accepted")
	}
	close(release)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
}
