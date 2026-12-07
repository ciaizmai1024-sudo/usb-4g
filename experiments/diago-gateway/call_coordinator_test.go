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
