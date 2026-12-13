package gatewayapp

import (
	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/config"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLineRecoveryGates(t *testing.T) {
	r := &gatewayRuntime{cfg: &config.Config{}}
	r.cfg.Mode = config.ModeUSBFS
	r.cfg.VoiceService.Enabled = true
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	r.cfg.VoiceService.FenceDir = dir
	h := atbroker.Health{Generation: "g", State: "disconnected", ResyncRequired: true}
	r.recovery.offered = "g"
	r.recovery.since = time.Now().Add(-5 * time.Second)
	if !r.recoveryAvailable(h) {
		t.Fatal("no recovery offered")
	}
	for _, bad := range []atbroker.Health{{Generation: "g", State: "connected", ResyncRequired: true}, {Generation: "g", State: "disconnected", ResyncRequired: true, LeasePresent: true}, {Generation: "old", State: "disconnected", ResyncRequired: true}, {Generation: "g", State: "disconnected"}} {
		if r.recoveryAvailable(bad) {
			t.Fatal("unsafe recovery offered")
		}
	}
	r.recovery.pending = true
	if r.recoveryAvailable(h) {
		t.Fatal("duplicate recovery")
	}
	r.recovery.pending = false
	r.recovery.spent = "g"
	if r.recoveryAvailable(h) {
		t.Fatal("repeated recovery")
	}
	r.recovery.spent = ""
	if err := os.WriteFile(filepath.Join(dir, "restore-required"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if r.recoveryAvailable(h) {
		t.Fatal("recovery despite media marker")
	}
}
