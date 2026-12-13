package atbroker

import (
	"context"
	"errors"
	"time"
)

// CheckAttention checks AT only, on a specific ready generation. It does not
// add a broker IPC method or allow the caller to supply a command.
func (h *Hub) CheckAttention(ctx context.Context, generation string) error {
	if generation == "" {
		return ErrOffline
	}
	s := h.session(generation)
	if s == nil {
		return ErrOffline
	}
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := s.queue.do(check, false, func(ctx context.Context) error {
		select {
		case s.controller.gate <- struct{}{}:
			defer func() { <-s.controller.gate }()
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := s.controller.available(); err != nil {
			return err
		}
		response, err := s.engine.Exchange(ctx, "AT")
		if err != nil {
			return err
		}
		if response.Final != "OK" || len(response.Lines) != 0 {
			return errors.New("attention check did not return bare OK")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if h.ReadyGeneration() != generation {
		return ErrOffline
	}
	return nil
}
