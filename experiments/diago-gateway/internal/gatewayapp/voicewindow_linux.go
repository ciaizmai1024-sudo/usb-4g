//go:build linux

package gatewayapp

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"example.com/usb4g/diago-gateway/internal/mediafence"
	voice "example.com/usb4g/diago-gateway/internal/smspubvoice"
	"example.com/usb4g/diago-gateway/internal/usbfsprobe"
)

// openVoiceFence opens the durable media fence. The directory must already
// exist, be private, and share a filesystem with the database whose mount and
// UUID the caller has verified. It is never created or substituted.
func (r *gatewayRuntime) openVoiceFence() error {
	dir := r.cfg.VoiceWindow.FenceDir
	var a, b syscall.Stat_t
	if err := syscall.Stat(dir, &a); err != nil {
		return err
	}
	if err := syscall.Stat(filepath.Dir(r.cfg.DatabasePath), &b); err != nil {
		return err
	}
	if a.Dev != b.Dev {
		return errors.New("voice fence directory is not on the database filesystem")
	}
	if info, err := os.Lstat(dir); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("voice fence directory must not be a symlink")
	}
	f, err := mediafence.Open(dir)
	if err != nil {
		return err
	}
	r.voice.mu.Lock()
	r.voice.fence = f
	r.voice.mu.Unlock()
	return nil
}

func (r *gatewayRuntime) closeVoiceFence() {
	r.voice.mu.Lock()
	f := r.voice.fence
	r.voice.fence = nil
	r.voice.mu.Unlock()
	if f != nil {
		_ = f.Close()
	}
}

// usbOpener binds Interface 4 claims to this enumeration's Interface 2 owner.
func usbOpener(t *usbfsprobe.USBFSTransport) diagnosticOpener {
	return func(valid func() bool) (voice.DiagnosticTransport, error) {
		s, err := t.ScopedDiagnostic(valid)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
}
