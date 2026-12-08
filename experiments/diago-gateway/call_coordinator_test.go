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
func TestAttemptsReportOnlyTheCurrentRun(t *testing.T) {
	f := &fakeController{activeErr: errors.New("no active state")}
	c, err := NewOutboundCoordinator("123456789", 30*time.Second, f)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.RunRetry(context.Background(), "123456789", 1, 0, func(context.Context) error { return nil }); err == nil {
		t.Fatal("first attempt unexpectedly succeeded")
	}
	if c.Attempts() != 1 || c.TotalAttempts() != 1 {
		t.Fatalf("first run: in=%d total=%d", c.Attempts(), c.TotalAttempts())
	}
	if err = c.RunRetry(context.Background(), "123456789", 1, 0, func(context.Context) error { return nil }); err == nil {
		t.Fatal("second attempt unexpectedly succeeded")
	}
	if c.Attempts() != 1 {
		t.Fatalf("a later call must not inherit the earlier count: %d", c.Attempts())
	}
	if c.TotalAttempts() != 2 {
		t.Fatalf("lifetime attempts: %d", c.TotalAttempts())
	}
}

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

// pickupController answers on the attempt after failFirst unanswered tries.
type pickupController struct {
	fakeController
	failFirst int
	seen      int
}

func (p *pickupController) WaitActive(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen++
	if p.seen <= p.failFirst {
		return errors.New("no answer")
	}
	return nil
}

func mediaOK(context.Context) error { return nil }

func TestCoordinatorRejectsMultipleAttemptsBeforeDial(t *testing.T) {
	f := &pickupController{failFirst: 2}
	c, err := NewOutboundCoordinator("13800000000", 20*time.Second, f)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.RunRetry(context.Background(), "13800000000", 5, time.Millisecond, mediaOK); err == nil {
		t.Fatal("unsafe redial accepted")
	}
	if f.dials != 0 || f.hangs != 0 {
		t.Fatalf("rejected policy caused side effects: dials=%d hangs=%d", f.dials, f.hangs)
	}
}

func TestCoordinatorNeverRedialsAfterUncertainOrMissingDial(t *testing.T) {
	uncertain := &pickupController{}
	uncertain.dialErr = ErrBrokerOutcomeUncertain
	c, _ := NewOutboundCoordinator("13800000000", 20*time.Second, uncertain)
	if err := c.RunRetry(context.Background(), "13800000000", 1, time.Millisecond, mediaOK); err == nil {
		t.Fatal("uncertain dial must be reported")
	}
	if uncertain.dials != 1 {
		t.Fatalf("redialed after an uncertain outcome: dials=%d", uncertain.dials)
	}

	notIdle := &pickupController{}
	notIdle.idleErr = errors.New("line in use")
	c2, _ := NewOutboundCoordinator("13800000000", 20*time.Second, notIdle)
	if err := c2.RunRetry(context.Background(), "13800000000", 1, time.Millisecond, mediaOK); err == nil {
		t.Fatal("idle failure must be reported")
	}
	if notIdle.dials != 0 {
		t.Fatalf("dialed without a confirmed idle line: dials=%d", notIdle.dials)
	}
}

func TestCoordinatorRetryDeniesOtherDestinations(t *testing.T) {
	f := &pickupController{failFirst: 99}
	c, _ := NewOutboundCoordinator("13800000000", 20*time.Second, f)
	if err := c.RunRetry(context.Background(), "13900000000", 1, time.Millisecond, mediaOK); err == nil {
		t.Fatal("wrong destination accepted")
	}
	if f.dials != 0 {
		t.Fatalf("dialed a number that was never authorized: %d", f.dials)
	}
}
