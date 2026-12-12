//go:build linux

package usbfsprobe

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"golang.org/x/sys/unix"
)

func TestUnifiedBrokerUSBFSLostSubmissionAndReenumeration(t *testing.T) {
	root := t.TempDir()
	stat, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	var enumeration atomic.Int32
	enumeration.Store(3)
	m := NewManager("1-1")
	m.interval = 2 * time.Millisecond
	m.scan = func() ([]Device, error) {
		n := int(enumeration.Load())
		if n == 0 {
			return nil, nil
		}
		return []Device{{Topology: "1-1", Bus: 1, Number: n, enumeration: stat}}, nil
	}
	first := fakemodem.New(fakemodem.Options{DropSMSFinal: true})
	second := fakemodem.New(fakemodem.Options{})
	var releases, idleTimeouts atomic.Int32
	m.open = func(d Device) (*USBFSTransport, error) {
		f, err := os.CreateTemp(root, "usb")
		if err != nil {
			return nil, err
		}
		modem := first
		if d.Number != 3 {
			modem = second
		}
		return claimAT(f, func(_, request uintptr, arg unsafe.Pointer) (uintptr, error) {
			switch request {
			case claimRequest:
				return 0, nil
			case releaseRequest:
				releases.Add(1)
				return 0, nil
			}
			x := (*bulkTransfer)(arg)
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(x.Timeout)*time.Millisecond)
			defer cancel()
			p := unsafe.Slice((*byte)(x.Data), int(x.Length))
			var n int
			var err error
			if x.Endpoint == 0x81 {
				n, err = modem.ReadContext(ctx, p)
			} else {
				n, err = modem.WriteContext(ctx, p)
			}
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				idleTimeouts.Add(1)
				return 0, unix.ETIMEDOUT
			case errors.Is(err, io.EOF), errors.Is(err, io.ErrClosedPipe):
				return 0, unix.ENODEV
			default:
				return uintptr(n), err
			}
		}, 2, 0x81, 0x0a, 512)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	h := new(atbroker.Hub)
	removed := make(chan Device, 1)
	done := make(chan error, 1)
	go func() {
		done <- m.Run(ctx, func(ctx context.Context, _ Device, t *USBFSTransport) error {
			return h.Serve(ctx, t, true, atbroker.DialPolicy{AllowAnyNumber: true}) // fake ioctl only
		}, func(d Device) { removed <- d })
	}()
	poll := func(f func() bool) {
		t.Helper()
		for !f() {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
	}
	poll(func() bool { return h.ReadyGeneration() != "" && idleTimeouts.Load() > 0 })
	old := h.ReadyGeneration()
	id, err := h.EnqueueSMS("10000", "test")
	if err != nil {
		t.Fatal(err)
	}
	poll(func() bool { return slices.Contains(first.Commands(), "PDU+CTRL-Z") })
	enumeration.Store(0)
	_ = first.Close()
	if d := receive(t, removed); d.Number != 3 {
		t.Fatal(d.Number)
	}
	if s, _ := h.SMSStatus(id); s.State != atbroker.SMSUnknown {
		t.Fatal(s)
	}
	enumeration.Store(7)
	poll(func() bool { return h.ReadyGeneration() != "" })
	if h.ReadyGeneration() == old || !slices.Equal(second.Commands(), []string{"AT", "AT+CLCC"}) {
		t.Fatal(h.Health(), second.Commands())
	}
	if _, err = h.Handle(ctx, old, atbroker.Request{Method: "call.dial", Number: "10001"}); !errors.Is(err, atbroker.ErrOffline) {
		t.Fatal(err)
	}
	cancel()
	_ = receive(t, done)
	if releases.Load() != 2 {
		t.Fatal(releases.Load())
	}
	matches, err := filepath.Glob(filepath.Join(root, "usb*"))
	if err != nil || len(matches) != 2 {
		t.Fatal(matches, err)
	}
}
