package main

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// In-memory orchestration contract only. There are deliberately no real SIP,
// AT, or diagnostic implementations of these interfaces. A future SIP adapter
// must handle late 2xx/ACK/BYE, dialog source pinning, and bounded CANCEL.
type incomingSIP interface {
	WaitAnswer(context.Context) error
	Done() <-chan struct{}
	Close(context.Context) error // CANCEL before answer, BYE after answer
}
type incomingMedia interface {
	Start(context.Context) error
	Done() <-chan struct{}
	Err() error
	Close() error
}

// bridgeIncoming requires implementations to honor context deadlines. end is
// tied to the original modem call token, not merely a global idle signal.
// The SIP and media objects are already constructed but media is not started
// until the SIP endpoint answers and the original cellular call is active.
func bridgeIncoming(ctx context.Context, token string, cell inboundCell, end <-chan struct{}, sip incomingSIP, media incomingMedia, max time.Duration) (result error) {
	if token == "" || end == nil || sip == nil || media == nil || cell == nil || max <= 0 {
		return errors.New("invalid incoming bridge arguments")
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := sip.Close(c); err != nil {
			result = errors.Join(result, fmt.Errorf("SIP cleanup: %w", err))
		}
	}()
	run, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	// The watcher only cancels; the controller below owns all side effects.
	go func() {
		select {
		case <-end:
			cancel()
		case <-run.Done():
		}
	}()
	if err := sip.WaitAnswer(run); err != nil {
		return fmt.Errorf("SIP answer: %w", err)
	}
	select {
	case <-end:
		return errors.New("cellular caller ended before answer")
	case <-run.Done():
		return run.Err()
	default:
	}
	sess, err := acceptIncoming(run, cell, token)
	if err != nil {
		return err
	}
	defer func() {
		if err := sess.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("cellular hangup unconfirmed: %w", err))
		}
	}()
	select {
	case <-end:
		return errors.New("cellular caller ended before media")
	case <-sip.Done():
		return errors.New("SIP ended before media")
	case <-run.Done():
		return run.Err()
	default:
	}
	// Close even after Start fails: hardware setup could be partial.
	defer func() {
		if err := media.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("audio cleanup unconfirmed: %w", err))
		}
	}()
	if err := media.Start(run); err != nil {
		return fmt.Errorf("audio start: %w", err)
	}
	select {
	case <-end:
		return nil
	case <-sip.Done():
		return nil
	case <-media.Done():
		if err := media.Err(); err != nil {
			return fmt.Errorf("audio failure: %w", err)
		}
		return errors.New("audio ended unexpectedly")
	case <-run.Done():
		return run.Err()
	}
}
