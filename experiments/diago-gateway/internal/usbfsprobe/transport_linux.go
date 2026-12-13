//go:build linux

package usbfsprobe

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

var (
	ErrTimeout             = errors.New("USB transfer timed out")
	ErrClaim               = errors.New("USB interface claim failed")
	ErrEndpointStall       = errors.New("USB endpoint stalled")
	ErrTransfer            = errors.New("USB bulk transfer failed")
	ErrUnknownOutcome      = uncertainWriteError{}
	ErrDiagnosticAuthority = errors.New("diagnostic USB I/O lacks active authority")
)

type uncertainWriteError struct{}

func (uncertainWriteError) Error() string               { return "USB write outcome unknown; do not replay" }
func (uncertainWriteError) UncertainMediaOutcome() bool { return true }

const (
	bulkLimit = 4096
	bulkSlice = 100 * time.Millisecond
	readPause = 5 * time.Millisecond
)

// USBFSTransport owns exactly one claimed USB interface and its fd. It is an
// byte stream, not a command parser. It must not be copied or used as a zero value.
type USBFSTransport struct {
	file                *os.File
	fd                  uintptr
	ioctl               ioctlFunc
	iface               uint32
	in, out             byte
	device              Device // verified enumeration assigned by OpenAT
	childMu             sync.Mutex
	diagnostic          *USBFSTransport // only an Interface 2 owner can have this child
	diagnosticUncertain bool            // childMu; retired for this enumeration
	ioAuthority         func() error    // immutable after publishing a diagnostic child
	uncertain           atomic.Bool     // this child's OUT outcome was not confirmed

	readGate, writeGate chan struct{}
	packet              []byte // one max-size IN packet; guarded by readGate
	pending             []byte // unread suffix of packet
	stopped             chan struct{}
	mu                  sync.Mutex // guards stop reason and active.Add
	stopErr             error
	active              sync.WaitGroup
	closeOnce           sync.Once
	closeErr            error
}

func newTransport(f *os.File, ioctl ioctlFunc, number int, in, out byte, maxIN int) *USBFSTransport {
	return &USBFSTransport{file: f, fd: f.Fd(), ioctl: ioctl, iface: uint32(number), in: in, out: out,
		readGate: make(chan struct{}, 1), writeGate: make(chan struct{}, 1), stopped: make(chan struct{}), packet: make([]byte, maxIN)}
}

func (h *USBFSTransport) stoppedErr() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopErr
}

func (h *USBFSTransport) stop(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopErr == nil {
		h.stopErr = err
		close(h.stopped)
	}
}

func (h *USBFSTransport) begin(ctx context.Context, gate chan struct{}) error {
	if ctx == nil {
		return errors.New("USB transfer requires a context")
	}
	select {
	case <-h.stopped:
		return h.stoppedErr()
	case <-ctx.Done():
		return contextErr(ctx.Err())
	case gate <- struct{}{}:
	}
	// Even if select picked the gate after stopping, this lock serializes
	// registration with stop() and hence with Close's Wait.
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopErr != nil {
		<-gate
		return h.stopErr
	}
	if err := ctx.Err(); err != nil {
		<-gate
		return contextErr(err)
	}
	h.active.Add(1)
	return nil
}

func (h *USBFSTransport) end(gate chan struct{}) {
	<-gate
	h.active.Done()
}

// Close wakes gate/retry waiters, then waits for the registered operations
// before releasing the interface and closing the fd. Concurrent callers all
// wait for the same cleanup. A removed device no longer has a claim to release.
func (h *USBFSTransport) Close() error {
	h.closeOnce.Do(func() {
		h.stop(ErrClosed)
		h.active.Wait()
		h.childMu.Lock()
		var diagErr error
		if h.diagnostic != nil {
			diagErr = h.diagnostic.Close()
		}
		h.childMu.Unlock()
		iface := h.iface
		_, err := h.ioctl(h.fd, releaseRequest, unsafe.Pointer(&iface))
		err = classify(err)
		if errors.Is(err, ErrDisconnected) {
			err = nil
		}
		h.closeErr = errors.Join(diagErr, err, h.file.Close())
	})
	return h.closeErr
}

// ReadContext reads available stream bytes. Idle timeout and zero-length USB
// packets are normal; only caller cancellation/deadline or session failure
// terminate the wait. Each synchronous ioctl has a finite kernel timeout.
func (h *USBFSTransport) ReadContext(ctx context.Context, p []byte) (int, error) {
	if err := h.begin(ctx, h.readGate); err != nil {
		return 0, err
	}
	defer h.end(h.readGate)
	if len(p) == 0 {
		return 0, nil
	}
	for len(h.pending) == 0 {
		// usbfs reports only errno on timeout, not a partial byte count.
		// Request exactly one packet: a full packet completes the ioctl even
		// if no later packet follows, and short packets complete it as well.
		n, _, err := h.bulk(ctx, h.in, h.packet)
		if n > 0 {
			h.pending = h.packet[:n]
			break
		}
		if err != nil && (!errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded)) {
			return 0, err
		}
		timer := time.NewTimer(readPause)
		select {
		case <-h.stopped:
			timer.Stop()
			return 0, h.stoppedErr()
		case <-ctx.Done():
			timer.Stop()
			return 0, contextErr(ctx.Err())
		case <-timer.C:
		}
	}
	if h.ioAuthority != nil {
		// A previously buffered suffix is also scoped to the original lease.
		if err := h.ioAuthority(); err != nil {
			h.pending = nil
			return 0, err
		}
	}
	n := copy(p, h.pending)
	h.pending = h.pending[n:]
	return n, nil
}

// WriteContext serializes whole writes, even when larger than one bulk chunk.
// It never retries a failed/short OUT transfer. Once attempted, an error can
// mean bytes reached the modem without a confirmation, even with n == 0.
func (h *USBFSTransport) WriteContext(ctx context.Context, p []byte) (int, error) {
	if err := h.begin(ctx, h.writeGate); err != nil {
		return 0, err
	}
	defer h.end(h.writeGate)
	written := 0
	for written < len(p) {
		chunk := p[written : written+min(len(p)-written, bulkLimit)]
		n, attempted, err := h.bulk(ctx, h.out, chunk)
		written += n
		if err == nil && n != len(chunk) {
			err = errors.Join(ErrTransfer, io.ErrShortWrite)
		}
		if err != nil {
			if attempted || written > 0 {
				err = errors.Join(ErrUnknownOutcome, err)
				if h.iface == diagnosticInterface {
					h.uncertain.Store(true)
					h.stop(err)
				}
			}
			return written, err
		}
	}
	return written, nil
}

func contextErr(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.Join(ErrTimeout, err)
	}
	return err // context.Canceled is the cancellation classification.
}

func (h *USBFSTransport) bulk(ctx context.Context, endpoint byte, p []byte) (n int, attempted bool, err error) {
	if err := h.stoppedErr(); err != nil {
		return 0, false, err
	}
	if err := ctx.Err(); err != nil {
		return 0, false, contextErr(err)
	}
	timeout := bulkSlice
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
		if timeout <= 0 {
			return 0, false, contextErr(context.DeadlineExceeded)
		}
	}
	ms := uint32((timeout + time.Millisecond - 1) / time.Millisecond)
	x := bulkTransfer{uint32(endpoint), uint32(len(p)), ms, unsafe.Pointer(&p[0])}
	if h.ioAuthority != nil {
		if err := h.ioAuthority(); err != nil {
			return 0, false, err
		}
		if err := ctx.Err(); err != nil {
			return 0, false, contextErr(err)
		}
	}
	r, err := h.ioctl(h.fd, bulkRequest(), unsafe.Pointer(&x))
	runtime.KeepAlive(p)
	if err != nil {
		err = classify(err)
		if errors.Is(err, ErrDisconnected) {
			h.stop(err)
		}
		return 0, true, errors.Join(ErrTransfer, err)
	}
	if r > uintptr(len(p)) {
		return 0, true, errors.Join(ErrTransfer, ErrProtocol)
	}
	if h.ioAuthority != nil {
		if err := h.ioAuthority(); err != nil {
			// Suppress stale input; retain the known transferred byte count
			// for OUT, which still has an uncertain protocol outcome.
			if endpoint == h.out {
				return int(r), true, err
			}
			return 0, true, err
		}
	}
	return int(r), true, nil
}
