//go:build linux

package usbfsprobe

import (
	"context"
	"errors"
	"os"
	"sync"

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
	if child.uncertain.Load() {
		h.diagnosticUncertain = true
		return ErrUnknownOutcome
	}
	return nil
}

type selectionVerifier func(Device, *os.File, int) (byte, byte, int, error)

// openDiagnostic is claim-only. The child cannot issue bulk transfers even if
// a future internal caller accidentally retains its handle.
// It reuses the existing AT owner's open file description. A separate open and
// flock would contend with this process's own device-wide exclusive lock.
func (h *USBFSTransport) openDiagnostic() (*USBFSTransport, error) {
	return h.claimDiagnostic(verifySelection)
}

func (h *USBFSTransport) claimDiagnostic(verify selectionVerifier) (*USBFSTransport, error) {
	return h.claimDiagnosticScoped(verify, nil)
}

// claimDiagnosticScoped is an offline extension point. No production code
// supplies authority. A caller must bind a nonblocking predicate to the exact
// call lease and enumeration, and must arm a durable recovery lock first.
func (h *USBFSTransport) claimDiagnosticScoped(verify selectionVerifier, valid func() bool) (*USBFSTransport, error) {
	h.childMu.Lock()
	defer h.childMu.Unlock()
	if h.iface != 2 || h.device.enumeration == nil || h.device.Vendor != vendor || h.device.Product != product || verify == nil {
		return nil, errors.Join(ErrClaim, ErrProtocol)
	}
	if err := h.stoppedErr(); err != nil {
		return nil, err
	}
	if h.diagnosticUncertain {
		return nil, errors.Join(ErrClaim, ErrUnknownOutcome)
	}
	if h.diagnostic != nil {
		return nil, errors.Join(ErrClaim, errors.New("diagnostic claim still held or release failed"))
	}
	if valid != nil && !valid() {
		return nil, errors.Join(ErrClaim, ErrDiagnosticAuthority)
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
	if valid != nil && !valid() {
		return nil, errors.Join(ErrClaim, ErrDiagnosticAuthority, f.Close())
	}
	child, err := claimAT(f, h.ioctl, diagnosticInterface, in, out, packet)
	if err != nil {
		return nil, err
	}
	child.ioAuthority = func() error {
		if err := h.stoppedErr(); err != nil {
			return err
		}
		if valid == nil {
			return ErrDiagnosticAuthority
		}
		if !valid() {
			child.stop(ErrDiagnosticAuthority)
			return ErrDiagnosticAuthority
		}
		return nil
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

// ScopedDiagnostic is the only exported diagnostic I/O entry. It reuses this
// Interface 2 owner's enumeration, requires a non-blocking authority predicate
// bound to one call lease, and allows at most one successful claim per
// enumeration unless released cleanly. Release and Close are the same action.
func (h *USBFSTransport) ScopedDiagnostic(valid func() bool) (*ScopedStream, error) {
	if valid == nil {
		return nil, ErrDiagnosticAuthority
	}
	child, err := h.claimDiagnosticScoped(verifySelection, valid)
	if err != nil {
		return nil, err
	}
	return &ScopedStream{parent: h, child: child}, nil
}

// ScopedStream is a byte stream on Interface 4. It carries no protocol.
type ScopedStream struct {
	parent, child *USBFSTransport
	once          sync.Once
	err           error
}

func (s *ScopedStream) ReadContext(ctx context.Context, p []byte) (int, error) {
	return s.child.ReadContext(ctx, p)
}
func (s *ScopedStream) WriteContext(ctx context.Context, p []byte) (int, error) {
	return s.child.WriteContext(ctx, p)
}
func (s *ScopedStream) Close() error {
	s.once.Do(func() { s.err = s.parent.releaseDiagnostic(s.child) })
	return s.err
}
