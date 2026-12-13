package atbroker

import (
	"context"
	"errors"
)

// inboundReconcileResult intentionally contains only counters and completion
// state. A scan failure never schedules another scan.
type inboundReconcileResult struct {
	Replayed     int
	Saved        int
	Scan         HistoryImportResult
	ReceiveUsed  int
	ReceiveTotal int
}

// ReconcileStoredInbound is an explicitly authorized single scan for the
// displayed generation. It never runs automatically or deletes/sends SMS.
func (h *Hub) ReconcileStoredInbound(ctx context.Context, generation string) error {
	if generation == "" || !h.inboundSync {
		return ErrOffline
	}
	_, err := h.reconcileInboundPinned(ctx, h.inboundProfile, true, generation)
	return err
}

func (h *Hub) reconcileInbound(ctx context.Context, profile string, allowScan bool) (inboundReconcileResult, error) {
	return h.reconcileInboundPinned(ctx, profile, allowScan, "")
}

func (h *Hub) reconcileInboundPinned(ctx context.Context, profile string, allowScan bool, expected string) (out inboundReconcileResult, err error) {
	if ctx == nil || !allowScan {
		return out, errors.New("inbound scan requires explicit authorization")
	}
	if !h.inboundRecoveryMu.TryLock() {
		return out, ErrBusy
	}
	defer h.inboundRecoveryMu.Unlock()
	s := h.session(expected)
	if s == nil || s.store == nil || s.inboundProfile == "" || s.inboundProfile != profile {
		return out, ErrOffline
	}
	generation := s.generation
	if s.inboundSync {
		needs, epoch, e := s.store.InboundSyncState(ctx, profile)
		if e != nil {
			return out, e
		}
		if !needs || epoch != s.inboundEpoch {
			return out, ErrOffline
		}
	}
	var cursor int64
	for {
		if h.ReadyGeneration() != generation {
			return out, ErrOffline
		}
		page, e := s.store.ReplayInboundPage(ctx, profile, cursor, 100)
		if e != nil {
			return out, e
		}
		out.Replayed += page.Examined
		out.Saved += page.Saved
		if page.Next == 0 {
			break
		}
		cursor = page.Next
	}
	if h.ReadyGeneration() != generation {
		return out, ErrOffline
	}
	preflight, err := s.checkInboundPreflight(ctx)
	if err != nil {
		return out, err
	}
	out.ReceiveUsed, out.ReceiveTotal = preflight.ReceiveUsed, preflight.ReceiveTotal
	if h.ReadyGeneration() != generation {
		return out, ErrOffline
	}
	out.Scan, err = h.importHistory(ctx, profile, true, generation)
	if err != nil || !s.inboundSync {
		return out, err
	}
	// All URCs up to the CMGL final have been dispatched to the normal
	// queue. This barrier runs after their work, and does not clear the gap
	// if any preceding job failed and fenced this generation.
	err = s.queue.do(ctx, false, func(ctx context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.ready != s || !s.engine.Available() || s.ctx.Err() != nil || s.controller.available() != nil {
			return ErrOffline
		}
		return s.store.CompleteInboundScan(ctx, profile, s.inboundEpoch, out.Scan.Job, generation)
	})
	return out, err
}
