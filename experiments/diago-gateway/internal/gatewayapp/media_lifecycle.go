package gatewayapp

import (
	"context"
	"sync"
	"time"

	gateway "example.com/usb4g/diago-gateway"
)

// This file owns only lifecycle after an endpoint has won the existing line
// lock and passed the existing policy checks. It never selects an endpoint,
// allocates a lease itself, dials, or opens private modem audio.
type incomingLeaseCell interface {
	AnswerIncoming(context.Context, gateway.IncomingCall) error
	Hangup(context.Context) error
	ConfirmIdleAfterHangup(context.Context) error
}

type answeredIncoming struct {
	cell incomingLeaseCell
	once sync.Once
	err  error
}

func answerOwnedIncoming(ctx context.Context, cell incomingLeaseCell, event gateway.IncomingCall) (*answeredIncoming, error) {
	if err := cell.AnswerIncoming(ctx, event); err != nil {
		return nil, err
	}
	return &answeredIncoming{cell: cell}, nil
}

func (c *answeredIncoming) finish() error {
	c.once.Do(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c.err = c.cell.Hangup(cleanup)
		if c.err == nil {
			c.err = c.cell.ConfirmIdleAfterHangup(cleanup)
		}
	})
	return c.err
}

type remoteBridgeEnd uint8

const (
	returnBridgeResult remoteBridgeEnd = iota
	quietRemoteEnd
)

// runOwnedVoiceBridge shares monitor/cleanup behavior between media legs.
// The caller still decides which existing generation-bound monitor to use.
// Upon cancellation it waits for media cleanup before returning the line.
func runOwnedVoiceBridge(
	ctx, mediaCtx context.Context, cancel context.CancelFunc,
	run func(context.Context) error, ended func(context.Context) (bool, error),
	interval, queryTimeout time.Duration, clean remoteBridgeEnd,
) error {
	done := make(chan error, 1)
	go func() { done <- run(mediaCtx) }()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return <-done
		case <-ticker.C:
			monitor, cancelMonitor := context.WithTimeout(ctx, queryTimeout)
			finished, err := ended(monitor)
			cancelMonitor()
			if err != nil {
				cancel()
				<-done
				return err
			}
			if finished {
				cancel()
				result := <-done
				if clean == quietRemoteEnd {
					return nil
				}
				return result
			}
		}
	}
}
