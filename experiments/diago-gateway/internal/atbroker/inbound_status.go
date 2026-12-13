package atbroker

import (
	"context"
	"time"
)

// InboundReceiveStatus reports only coarse state, never profile or SMS data.
// Monitoring does not imply network delivery, SIM free space or complete SMS.
// The experimental path is explicitly opt-in and has not passed hardware acceptance.
func (h *Hub) InboundReceiveStatus() string {
	if !h.inboundSync {
		return "disabled"
	}
	s := h.session("")
	if s == nil || s.ctx.Err() != nil || !s.engine.Available() {
		return "offline"
	}
	if s.store == nil || s.inboundProfile == "" || !s.inboundSync {
		return "unknown"
	}
	ctx, cancel := context.WithTimeout(s.ctx, 500*time.Millisecond)
	defer cancel()
	needs, _, err := s.store.InboundSyncState(ctx, s.inboundProfile)
	if err != nil || h.ReadyGeneration() != s.generation {
		return "unknown"
	}
	if needs {
		return "needs_scan"
	}
	return "monitoring"
}
