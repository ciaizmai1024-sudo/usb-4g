package atbroker

import (
	"context"
	"errors"
	"sync/atomic"
)

var (
	ErrBusy    = errors.New("AT broker queue full")
	ErrOffline = errors.New("AT generation unavailable")
)

type job struct {
	ctx   context.Context
	run   func(context.Context) error
	done  chan error
	state atomic.Uint32 // queued, executing, canceled
}

type scheduler struct {
	ctx          context.Context
	high, normal chan *job
	done         chan struct{}
}

func newScheduler(ctx context.Context) *scheduler {
	s := &scheduler{ctx: ctx, high: make(chan *job, 8), normal: make(chan *job, 16), done: make(chan struct{})}
	go s.loop()
	return s
}

func (s *scheduler) enqueue(ctx context.Context, high bool, run func(context.Context) error) (*job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.ctx.Err() != nil {
		return nil, ErrOffline
	}
	j := &job{ctx: ctx, run: run, done: make(chan error, 1)}
	q := s.normal
	if high {
		q = s.high
	}
	select {
	case q <- j:
		return j, nil
	default:
		return nil, ErrBusy
	}
}

func (s *scheduler) do(ctx context.Context, high bool, run func(context.Context) error) error {
	j, err := s.enqueue(ctx, high, run)
	if err != nil {
		return err
	}
	select {
	case err := <-j.done:
		return err
	case <-ctx.Done():
		if j.state.CompareAndSwap(0, 2) {
			return ctx.Err()
		}
	case <-s.ctx.Done():
		if j.state.CompareAndSwap(0, 2) {
			return ErrOffline
		}
	}
	// Once executing, the worker classifies completion/uncertainty. It is
	// canceled through the operation context; don't race its result.
	return <-j.done
}

func (s *scheduler) loop() {
	defer close(s.done)
	burst := 0
	for s.ctx.Err() == nil {
		var j *job
		if burst >= 4 {
			select {
			case j = <-s.normal:
				burst = 0
			default:
			}
		}
		if j == nil {
			select {
			case j = <-s.high:
				burst++
			default:
			}
		}
		if j == nil {
			select {
			case <-s.ctx.Done():
				return
			case j = <-s.high:
				burst++
			case j = <-s.normal:
				burst = 0
			}
		}
		if !j.state.CompareAndSwap(0, 1) {
			continue
		}
		ctx, cancel := context.WithCancel(j.ctx)
		stop := context.AfterFunc(s.ctx, cancel)
		if s.ctx.Err() != nil {
			cancel()
		}
		err := ctx.Err()
		if err == nil {
			err = j.run(ctx)
		}
		stop()
		cancel()
		j.done <- err
	}
}
