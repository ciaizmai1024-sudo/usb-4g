package atbroker

import (
	"context"
	"errors"
)

// ConfigureStoredInbound opts in to CMTI handling before Serve. The database
// must already be v4; this method never migrates it or scans the modem.
func (h *Hub) ConfigureStoredInbound(ctx context.Context, profile string) error {
	return h.ConfigureStoredInboundOptions(ctx, profile, false)
}

// ConfigureStoredInboundOptions enables CMTI handling and optionally deletes
// SIM slots whose exact raw PDU has been verified durable in SQLite.
func (h *Hub) ConfigureStoredInboundOptions(ctx context.Context, profile string, autoFreeArchived bool) error {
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
	h.inboundAutoFree = autoFreeArchived
	return nil
}

// ConfigureHardwareSend explicitly authorizes durable outbox dispatch on
// unified hardware sessions. Failed or uncertain submissions are never retried.
func (h *Hub) ConfigureHardwareSend(allow bool) {
	h.mu.Lock()
	h.allowHardwareSend = allow
	h.mu.Unlock()
}
