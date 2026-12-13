package gateway

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	ErrMediaAuthority = errors.New("media session lost its call authority")
	ErrMediaRecovery  = errors.New("media recovery requires independent verification")
	ErrMediaBusy      = errors.New("another media operation owns the line")
)

// ManagedMedia deliberately separates restoration (which can write) from
// abort (which must only cancel I/O and release host-side resources). Restore
// must honor ctx, recheck authority before device writes, and release on
// success. Abort must be bounded and safe after partial startup/restoration.
type ManagedMedia interface {
	Capture(context.Context, []int16) (int, error)
	Inject(context.Context, []int16) error
	Restore(context.Context, func() bool) error
	Abort() error
}

// MediaGuard serializes per-line ownership and latches unknown outcomes. It
// is currently wired only to fake media; do not treat an in-memory latch as a
// durable hardware recovery record or bypass underlying transport fencing.
type MediaGuard struct {
	mu            sync.Mutex
	busy, blocked bool
}

// Recover clears the latch only after caller-supplied independent evidence.
// No recovery is attempted automatically, including on generation change.
func (g *MediaGuard) Recover(ctx context.Context, verify func(context.Context) error) error {
	if ctx == nil || verify == nil {
		return ErrMediaRecovery
	}
	g.mu.Lock()
	if g.busy {
		g.mu.Unlock()
		return ErrMediaBusy
	}
	if !g.blocked {
		g.mu.Unlock()
		return nil
	}
	g.busy = true
	g.mu.Unlock()
	proof, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := proof.Err()
	if err == nil {
		err = errors.Join(verify(proof), proof.Err())
	}
	g.finish(err != nil)
	if err != nil {
		return errors.Join(ErrMediaRecovery, err)
	}
	return nil
}

func (g *MediaGuard) finish(blocked bool) {
	g.mu.Lock()
	g.busy = false
	g.blocked = blocked
	g.mu.Unlock()
}

// Open requires an authority predicate bound to a specific call and USB
// generation. The predicate must be non-blocking and must not issue AT.
// The factory must honor cancellation and report any partial handle.
func (g *MediaGuard) Open(ctx context.Context, valid func() bool, open func(context.Context) (ManagedMedia, error)) (ModemAudio, error) {
	return g.open(ctx, valid, nil, open)
}

// MediaInterlock must durably arm before startup and retain the marker until
// independently verified. The caller must hold exclusive ownership until all
// media and restoration I/O ends. Neither Close nor Recover clears it here.
type MediaInterlock interface{ Arm() error }

// OpenFenced is the integration seam for a future hardware backend, not a
// hardware enable switch. An uncertain or failed arm never calls the factory.
func (g *MediaGuard) OpenFenced(ctx context.Context, valid func() bool, fence MediaInterlock, open func(context.Context) (ManagedMedia, error)) (ModemAudio, error) {
	if fence == nil {
		return nil, ErrMediaRecovery
	}
	return g.open(ctx, valid, fence, open)
}

func (g *MediaGuard) open(ctx context.Context, valid func() bool, fence MediaInterlock, open func(context.Context) (ManagedMedia, error)) (ModemAudio, error) {
	if ctx == nil || valid == nil || open == nil {
		return nil, ErrMediaAuthority
	}
	g.mu.Lock()
	if g.busy {
		g.mu.Unlock()
		return nil, ErrMediaBusy
	}
	if g.blocked {
		g.mu.Unlock()
		return nil, ErrMediaRecovery
	}
	g.busy = true
	g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		g.finish(false)
		return nil, err
	}
	if !valid() {
		g.finish(false)
		return nil, ErrMediaAuthority
	}
	if fence != nil {
		if err := fence.Arm(); err != nil {
			g.finish(false)
			return nil, errors.Join(ErrMediaRecovery, err)
		}
		if err := ctx.Err(); err != nil {
			g.finish(true)
			return nil, errors.Join(ErrMediaRecovery, err)
		}
		if !valid() {
			g.finish(true)
			return nil, errors.Join(ErrMediaRecovery, ErrMediaAuthority)
		}
	}
	run, stop := context.WithCancel(ctx)
	s := &guardedMedia{guard: g, valid: valid, run: run, stop: stop}
	// Monitor during startup as well as streaming; no auto-reopen on fault.
	ready := make(chan struct{})
	go s.watch(ready)
	backend, err := open(run)
	s.backend = backend
	if err != nil || backend == nil || run.Err() != nil || !valid() {
		s.fail()
		close(ready)
		return nil, errors.Join(ErrMediaRecovery, err, run.Err(), s.Close())
	}
	close(ready)
	return s, nil
}

type guardedMedia struct {
	guard          *MediaGuard
	valid          func() bool
	backend        ManagedMedia
	run            context.Context
	stop           context.CancelFunc
	mu             sync.Mutex
	fault, closing bool
	active         sync.WaitGroup
	once           sync.Once
	result         error
}

func (s *guardedMedia) fail()        { s.mu.Lock(); s.fault = true; s.mu.Unlock(); s.stop() }
func (s *guardedMedia) failed() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.fault }
func (s *guardedMedia) watch(ready <-chan struct{}) {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.run.Done():
			<-ready
			_ = s.Close()
			return
		case <-ticker.C:
			if !s.valid() {
				s.fail()
			}
		}
	}
}

func (s *guardedMedia) operation(ctx context.Context, f func(context.Context) error) error {
	if !s.valid() {
		s.fail()
		return ErrMediaAuthority
	}
	if err := s.run.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return ErrAudioClosed
	}
	s.active.Add(1)
	s.mu.Unlock()
	defer s.active.Done()
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	unbind := context.AfterFunc(s.run, cancel)
	defer unbind()
	err := f(call)
	if !s.valid() {
		s.fail()
		return errors.Join(ErrMediaAuthority, err)
	}
	// Transport-reported uncertainty wins over a concurrent cancellation;
	// treating it as a clean stop could cause further restore writes.
	priorRunErr := s.run.Err()
	var outcome interface{ UncertainMediaOutcome() bool }
	uncertain := errors.As(err, &outcome) && outcome.UncertainMediaOutcome()
	if uncertain || (err != nil && priorRunErr == nil && ctx.Err() == nil) {
		s.fail()
		return errors.Join(err, priorRunErr, ctx.Err())
	}
	return errors.Join(err, priorRunErr, ctx.Err())
}
func (s *guardedMedia) Capture(ctx context.Context, dst []int16) (n int, err error) {
	err = s.operation(ctx, func(c context.Context) error { var e error; n, e = s.backend.Capture(c, dst); return e })
	if err != nil {
		return 0, err
	}
	return n, nil
}
func (s *guardedMedia) Inject(ctx context.Context, src []int16) error {
	return s.operation(ctx, func(c context.Context) error { return s.backend.Inject(c, src) })
}
func (s *guardedMedia) Close() error {
	s.once.Do(func() {
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		s.stop()
		s.active.Wait()
		blocked := s.failed() || !s.valid()
		if !blocked && s.backend != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			watchDone := make(chan struct{})
			go func() {
				defer close(watchDone)
				ticker := time.NewTicker(25 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						if !s.valid() {
							s.fail()
							cancel()
							return
						}
					}
				}
			}()
			s.result = errors.Join(s.backend.Restore(ctx, s.valid), ctx.Err())
			cancel()
			<-watchDone
			blocked = s.result != nil || !s.valid() || s.failed()
		}
		if blocked {
			s.result = errors.Join(ErrMediaRecovery, s.result)
			if s.backend != nil {
				s.result = errors.Join(s.result, s.backend.Abort())
			}
		}
		s.guard.finish(blocked)
	})
	return s.result
}
