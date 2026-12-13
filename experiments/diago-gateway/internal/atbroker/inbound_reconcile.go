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

// reconcileInbound is experimental and has no production entry point. A
// caller must explicitly authorize one scan; each invocation operates only on
// the initially observed generation. It does not delete or send SMS.
func (h *Hub) reconcileInbound(ctx context.Context, profile string, allowScan bool) (out inboundReconcileResult, err error) {
	if ctx == nil || !allowScan {
		return out, errors.New("inbound scan requires explicit authorization")
	}
	if !h.inboundRecoveryMu.TryLock() {
		return out, ErrBusy
	}
	defer h.inboundRecoveryMu.Unlock()
	s := h.session("")
	if s == nil || s.store == nil || s.inboundProfile == "" || s.inboundProfile != profile {
		return out, ErrOffline
	}
	generation := s.generation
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
		if h.ReadyGeneration() != generation || s.controller.available() != nil {
			return ErrOffline
		}
		return s.store.CompleteInboundScan(ctx, profile, s.inboundEpoch, out.Scan.Job, generation)
	})
	return out, err
}
