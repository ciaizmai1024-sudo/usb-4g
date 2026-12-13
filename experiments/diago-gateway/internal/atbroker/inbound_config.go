package atbroker

import (
	"context"
	"errors"
)

// ConfigureStoredInbound opts in to CMTI handling before Serve. The database
// must already be v4; this method never migrates it or scans the modem.
func (h *Hub) ConfigureStoredInbound(ctx context.Context, profile string) error {
	if ctx == nil {
		return errors.New("inbound configuration requires a context")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.serving != nil || h.inboundSync {
		return ErrBusy
	}
	if h.Store == nil {
		return errors.New("inbound configuration requires a database")
	}
	if _, _, err := h.Store.InboundSyncState(ctx, profile); err != nil {
		return errors.New("inbound configuration requires a prepared v4 database and valid profile")
	}
	h.inboundProfile = profile
	h.inboundSync = true
	return nil
}
