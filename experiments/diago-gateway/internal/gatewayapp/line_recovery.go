package gatewayapp

import (
	"os"
	"path/filepath"
	"sync"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/config"
)

// Only the USB manager may offer or consume a recovery, after the failed
// generation has relinquished its handle. No HTTP handler touches USB.
type lineRecovery struct {
	mu             sync.Mutex
	offered, spent string
	since          time.Time
	pending        bool
}

func (f *lineRecovery) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offered = ""
	f.pending = false
}

func parkedGeneration(h atbroker.Health) bool {
	return h.State == "disconnected" && h.Generation != "" && h.ResyncRequired && !h.LeasePresent
}

func (r *gatewayRuntime) recoveryAllowed(h atbroker.Health) bool {
	if !r.cfg.VoiceService.Enabled || r.cfg.Mode != config.ModeUSBFS || !parkedGeneration(h) {
		return false
	}
	dir := r.voiceFenceDir()
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return false
	}
	_, err = os.Lstat(filepath.Join(dir, "restore-required"))
	return os.IsNotExist(err)
}

func (r *gatewayRuntime) recoveryAvailable(h atbroker.Health) bool {
	if !r.recoveryAllowed(h) {
		return false
	}
	f := &r.recovery
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.offered == h.Generation && !f.pending && f.spent != h.Generation && time.Since(f.since) >= 3*time.Second
}

func (r *gatewayRuntime) requestRecovery(generation string) bool {
	if !r.line.TryLock() {
		return false
	}
	defer r.line.Unlock()
	h := r.hub.Health()
	if generation != h.Generation || !r.recoveryAvailable(h) {
		return false
	}
	f := &r.recovery
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.offered != generation || f.spent == generation || f.pending {
		return false
	}
	f.pending = true
	return true
}

func (r *gatewayRuntime) pollRecovery() bool {
	h := r.hub.Health()
	f := &r.recovery
	if !r.recoveryAllowed(h) {
		f.reset()
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.spent == h.Generation {
		return false
	}
	if f.offered != h.Generation {
		f.offered = h.Generation
		f.since = time.Now()
		f.pending = false
		return false
	}
	if !f.pending || time.Since(f.since) < 3*time.Second {
		return false
	}
	f.pending = false
	f.offered = ""
	if !r.line.TryLock() {
		return false
	}
	defer r.line.Unlock()
	if verifyDatabaseMount(r.cfg.DatabaseMount, r.cfg.DatabaseDevice, r.cfg.DatabasePath) != nil || verifyDatabaseUUID(r.cfg.DatabaseDevice, r.cfg.DatabaseUUID) != nil || !r.recoveryAllowed(h) {
		return false
	}
	f.spent = h.Generation
	r.log.Info("operator requested parked AT reconciliation")
	return true
}
