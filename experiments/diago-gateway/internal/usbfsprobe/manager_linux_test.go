//go:build linux

package usbfsprobe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestManagerRecreatesSessionAfterReenumeration(t *testing.T) {
	root := t.TempDir()
	sysUSB := filepath.Join(root, "bus/usb/devices")
	if err := os.MkdirAll(sysUSB, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(sysUSB, "1-1")
	attach := func(devnum string) {
		t.Helper()
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string][]byte{"idVendor": []byte("2ecc"), "idProduct": []byte("3012"),
			"busnum": []byte("1"), "devnum": []byte(devnum), "descriptors": descriptors()} {
			if err := os.WriteFile(filepath.Join(dir, k), v, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	attach("3")
	m := NewManager("1-1")
	m.interval = 2 * time.Millisecond
	var scansAfterClose, releaseCount atomic.Int32
	m.scan = func() ([]Device, error) {
		if releaseCount.Load() == 1 {
			scansAfterClose.Add(1)
		}
		return Discover(root, filepath.Join(root, "dev"))
	}
	m.open = func(d Device) (*USBFSTransport, error) {
		f, err := os.CreateTemp(root, "handle")
		if err != nil {
			return nil, err
		}
		return newTransport(f, func(_, req uintptr, arg unsafe.Pointer) (uintptr, error) {
			if req == releaseRequest {
				releaseCount.Add(1)
				return 0, nil
			}
			x := (*bulkTransfer)(arg)
			if x.Endpoint == 0x81 {
				if d.Number == 3 {
					return 0, unix.ENODEV // Device vanished after successful OUT.
				}
				return uintptr(copy(unsafe.Slice((*byte)(x.Data), int(x.Length)), "\r\nOK\r\n")), nil
			}
			return uintptr(x.Length), nil
		}, 2, 0x81, 0x0a, 512), nil
	}
	type session struct {
		d Device
		h *USBFSTransport
	}
	sessions := make(chan session, 2)
	removed := make(chan Device, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- m.Run(ctx, func(ctx context.Context, d Device, h *USBFSTransport) error {
			select {
			case sessions <- session{d, h}:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err := h.Probe(ctx)
			if d.Number == 3 && (!errors.Is(err, ErrUnknownOutcome) || !errors.Is(err, ErrDisconnected)) {
				t.Errorf("disconnect after OUT did not preserve unknown status: %v", err)
			}
			return err
		}, func(d Device) { removed <- d })
	}()
	first := receive(t, sessions)
	if first.d.Number != 3 {
		t.Fatal(first.d.Path)
	}
	if err := m.Run(ctx, func(context.Context, Device, *USBFSTransport) error { return nil }, nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent manager: %v", err)
	}
	// Keep the sysfs entry around after ENODEV until the manager has tried
	// several scans. It must close the old fd but not reopen that enumeration.
	deadline := time.After(2 * time.Second)
	for scansAfterClose.Load() < 3 {
		select {
		case extra := <-sessions:
			t.Fatalf("stale enumeration reopened: %s", extra.d.Path)
		case <-deadline:
			t.Fatal("manager did not close and rescan")
		case <-time.After(time.Millisecond):
		}
	}
	if _, err := first.h.file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("old fd leak: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, removed); got.Number != 3 {
		t.Fatal(got.Path)
	}
	attach("7")
	second := receive(t, sessions)
	if second.d.Number != 7 || second.h == first.h || second.d.Path == first.d.Path {
		t.Fatalf("unexpected replacement: %s", second.d.Path)
	}
	if _, err := first.h.WriteContext(ctx, []byte("AT\r")); !errors.Is(err, ErrDisconnected) || errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("write on invalid old session: %v", err)
	}
	// The new enumeration must be usable before cancellation.
	deadline = time.After(2 * time.Second)
	for releaseCount.Load() < 2 {
		select {
		case err := <-done:
			t.Fatalf("second probe did not finish: %v", err)
		case <-deadline:
			t.Fatal("second probe did not release")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	if err := receive(t, done); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if releaseCount.Load() != 2 {
		t.Fatalf("releases=%d", releaseCount.Load())
	}
	if _, err := second.h.file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("replacement fd leak: %v", err)
	}
}
