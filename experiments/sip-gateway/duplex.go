package main

import (
	"context"
	"errors"
	"sync"
)

// pcmDuplex abstracts one exclusively-owned ML307A diagnostic stream. The
// hardware implementation is intentionally absent until its AT ownership and
// failure recovery have been independently reviewed and validated.
type pcmDuplex interface {
	Start(context.Context) (<-chan []int16, error) // mono 16 kHz, 320 samples
	Write4k([]int16) error                         // mono 4 kHz, 80 samples
	Close() error
}

type pcmAdapter struct {
	dev      pcmDuplex
	up, down *decimator
	in       <-chan []int16
	out      chan []int16
	cancel   context.CancelFunc
	done     chan struct{}
	once     sync.Once
	errMu    sync.Mutex
	err      error
	closeErr error
}

func newPCMAdapter(d pcmDuplex) *pcmAdapter {
	return &pcmAdapter{dev: d, up: newDecimator(8000, 2), down: newDecimator(16000, 2), out: make(chan []int16, 5), done: make(chan struct{})}
}
func (p *pcmAdapter) Start(ctx context.Context) (<-chan []int16, error) {
	in, err := p.dev.Start(ctx)
	if err != nil {
		return nil, err
	}
	p.in = in
	run, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	go func() {
		defer close(p.done)
		defer close(p.out)
		for {
			select {
			case <-run.Done():
				return
			case frame, ok := <-p.in:
				if !ok {
					p.setErr(errors.New("diagnostic stream ended"))
					return
				}
				if len(frame) != 320 {
					p.setErr(errors.New("invalid downlink frame"))
					return
				}
				out := p.down.process(frame)
				select {
				case p.out <- out:
				default:
					select {
					case <-p.out:
					default:
					}
					select {
					case p.out <- out:
					default:
					}
				}
			}
		}
	}()
	return p.out, nil
}
func (p *pcmAdapter) setErr(e error) {
	p.errMu.Lock()
	defer p.errMu.Unlock()
	if p.err == nil {
		p.err = e
	}
}
func (p *pcmAdapter) failure() error { p.errMu.Lock(); defer p.errMu.Unlock(); return p.err }
func (p *pcmAdapter) Write(frame []int16) error {
	if len(frame) != 160 {
		return errors.New("invalid uplink frame")
	}
	if err := p.failure(); err != nil {
		return err
	}
	return p.dev.Write4k(p.up.process(frame))
}
func (p *pcmAdapter) Close() error {
	p.once.Do(func() {
		if p.cancel != nil {
			p.cancel()
			<-p.done
		}
		p.closeErr = errors.Join(p.dev.Close(), p.failure())
	})
	return p.closeErr
}
