package usbfsprobe

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
	"unsafe"
)

func TestOperatorRecoveryReopensOnlyAfterClose(t *testing.T) {
	m := NewManager("1-1")
	m.interval = time.Millisecond
	h := diagFixture(t, func(uintptr, uintptr, unsafe.Pointer) (uintptr, error) { return 0, nil })
	d := h.device
	d.Topology = "1-1"
	m.scan = func() ([]Device, error) { return []Device{d}, nil }
	opens, checks := 0, 0
	m.open = func(Device) (*USBFSTransport, error) {
		opens++
		if opens == 1 {
			return h, nil
		}
		return diagFixture(t, func(uintptr, uintptr, unsafe.Pointer) (uintptr, error) { return 0, nil }), nil
	}
	m.RecoverParked = func() bool {
		checks++
		if _, err := h.file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatal("owner not closed")
		}
		return checks == 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := m.Run(ctx, func(context.Context, Device, *USBFSTransport) error {
		if opens == 2 {
			cancel()
		}
		return nil
	}, nil)
	if !errors.Is(err, context.Canceled) || opens != 2 || checks != 2 {
		t.Fatal(err, opens, checks)
	}
}
