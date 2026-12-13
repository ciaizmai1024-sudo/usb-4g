//go:build linux

package usbfsprobe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"
)

// Manager owns a succession of AT interface 2 sessions, one at a time.
// It does not buffer or replay any bytes or commands across sessions.
type Manager struct {
	topology string
	interval time.Duration
	scan     func() ([]Device, error)
	open     func(Device) (*USBFSTransport, error)
	running  atomic.Bool
	// RecoverParked is optional and must be set before Run. Only called after
	// successful Close and a fresh scan of the exact same enumeration. It must
	// consume a single explicit operator request, never a standing permission.
	RecoverParked func() bool
}

func NewManager(topology string) *Manager {
	return &Manager{topology: topology, interval: 500 * time.Millisecond,
		scan: func() ([]Device, error) { return Discover("/sys", "/dev/bus/usb") },
		open: func(d Device) (*USBFSTransport, error) { return OpenAT(d, 2) }}
}

// Run synchronously hands each new transport to serve, then closes it before
// waiting for removal/re-enumeration. A nil result can indicate that the caller
// has finished a one-shot operation and wants to wait with no interface claimed.
// ErrDisconnected also advances to the next enumeration; other errors stop Run.
// serve must honor ctx and finish all use of the transport before returning.
// removed, if non-nil, is called after Close and after sysfs confirms the change.
func (m *Manager) Run(ctx context.Context, serve func(context.Context, Device, *USBFSTransport) error, removed func(Device)) error {
	if ctx == nil || serve == nil {
		return errors.New("USB manager requires a context and session handler")
	}
	if !m.running.CompareAndSwap(false, true) {
		return ErrBusy
	}
	defer m.running.Store(false)
	topology := m.topology
	var previous *Device
	for {
		d, h, err := m.waitOpen(ctx, topology, previous)
		if err != nil {
			return err
		}
		// Once found, do not silently switch to a different physical port.
		topology = d.Topology
		err = serve(ctx, d, h)
		if closeErr := h.Close(); closeErr != nil {
			return errors.Join(err, closeErr)
		}
		if err != nil && !errors.Is(err, ErrDisconnected) {
			return err
		}
		if waitErr := m.waitRemoval(ctx, d, err == nil); waitErr != nil {
			if errors.Is(waitErr, errOperatorRecovery) {
				previous = nil
				continue
			}
			return waitErr
		}
		if removed != nil {
			removed(d)
		}
		previous = &d
	}
}

func (m *Manager) waitOpen(ctx context.Context, topology string, previous *Device) (Device, *USBFSTransport, error) {
	for ctx.Err() == nil {
		list, err := m.scan()
		if err != nil {
			return Device{}, nil, err
		}
		d, err := Select(list, topology)
		if err == nil && previous != nil && sameEnumeration(d, *previous) {
			// A transient scan miss is not permission to probe the old session again.
			err = ErrNotFound
		}
		if err == nil {
			h, err := m.open(d)
			if err == nil {
				if ctx.Err() != nil {
					return Device{}, nil, errors.Join(ctx.Err(), h.Close())
				}
				return d, h, nil
			}
			if !errors.Is(err, ErrDisconnected) {
				return Device{}, nil, fmt.Errorf("claim interface 2: %w", err)
			}
		} else if !errors.Is(err, ErrNotFound) {
			return Device{}, nil, err
		}
		if err := m.pause(ctx); err != nil {
			return Device{}, nil, err
		}
	}
	return Device{}, nil, ctx.Err()
}

var errOperatorRecovery = errors.New("operator requested AT reconciliation")

func (m *Manager) waitRemoval(ctx context.Context, old Device, parked bool) error {
	for ctx.Err() == nil {
		list, err := m.scan()
		if err != nil {
			return err
		}
		d, err := Select(list, old.Topology)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !sameEnumeration(d, old) {
			return nil
		}
		if parked && m.RecoverParked != nil && m.RecoverParked() {
			return errOperatorRecovery
		}
		if err := m.pause(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func sameEnumeration(a, b Device) bool {
	return a.Bus == b.Bus && a.Number == b.Number && os.SameFile(a.enumeration, b.enumeration)
}

func (m *Manager) pause(ctx context.Context) error {
	timer := time.NewTimer(m.interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
