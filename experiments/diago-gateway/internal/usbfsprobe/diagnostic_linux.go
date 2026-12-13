//go:build linux

package usbfsprobe

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

const diagnosticInterface = 4

// WithDiagnosticClaim temporarily holds Interface 4 without exposing its
// bytes or fd. The caller may verify AT interoperability via Interface 2.
// A failed release does not allow re-claim in the same enumeration.
func (h *USBFSTransport) WithDiagnosticClaim(check func() error) (result error) {
	if check == nil {
		return ErrProtocol
	}
	child, err := h.openDiagnostic()
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, h.releaseDiagnostic(child)) }()
	return check()
}

func (h *USBFSTransport) releaseDiagnostic(child *USBFSTransport) error {
	h.childMu.Lock()
	defer h.childMu.Unlock()
	if child != h.diagnostic || child == nil {
		return ErrProtocol
	}
	if err := child.Close(); err != nil {
		return err
	}
	h.diagnostic = nil
	return nil
}

type selectionVerifier func(Device, *os.File, int) (byte, byte, int, error)

// openDiagnostic is intentionally not exposed or wired to the gateway. A future
// hardware phase must authorize the claim and separately enable protocol I/O.
// It reuses the existing AT owner's open file description. A separate open and
// flock would contend with this process's own device-wide exclusive lock.
func (h *USBFSTransport) openDiagnostic() (*USBFSTransport, error) {
	return h.claimDiagnostic(verifySelection)
}

func (h *USBFSTransport) claimDiagnostic(verify selectionVerifier) (*USBFSTransport, error) {
	h.childMu.Lock()
	defer h.childMu.Unlock()
	if h.iface != 2 || h.device.enumeration == nil || h.device.Vendor != vendor || h.device.Product != product || verify == nil {
		return nil, errors.Join(ErrClaim, ErrProtocol)
	}
	if err := h.stoppedErr(); err != nil {
		return nil, err
	}
	// One claim per enumeration in this offline scaffold. In particular, do not
	// re-claim if a previous release failed and ownership remains ambiguous.
	if h.diagnostic != nil {
		return nil, errors.Join(ErrClaim, errors.New("diagnostic claim already used for this enumeration"))
	}
	fd, err := unix.FcntlInt(h.fd, unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Join(ErrClaim, classify(err))
	}
	f := os.NewFile(uintptr(fd), "usbfs-diagnostic")
	in, out, packet, err := verify(h.device, f, diagnosticInterface)
	if err != nil {
		return nil, errors.Join(ErrClaim, classify(err), f.Close())
	}
	if in != 0x82 || out != 0x0b || packet != 512 {
		return nil, errors.Join(ErrClaim, ErrProtocol, f.Close())
	}
	if err = h.stoppedErr(); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	child, err := claimAT(f, h.ioctl, diagnosticInterface, in, out, packet)
	if err != nil {
		return nil, err
	}
	h.diagnostic = child
	if err = h.stoppedErr(); err != nil {
		return nil, errors.Join(err, child.Close())
	}
	go func() {
		select {
		case <-h.stopped:
			child.stop(h.stoppedErr())
		case <-child.stopped:
		}
		_ = child.Close()
	}()
	return child, nil
}
