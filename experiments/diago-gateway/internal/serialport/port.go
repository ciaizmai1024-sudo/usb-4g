// Package serialport defines the platform-neutral serial transport contract.
// Opening a real device is always explicit; callers choose a path and baud rate.
package serialport

import (
	"context"
	"errors"
)

var (
	ErrUnsupported = errors.New("serial ports are unsupported on this platform")
	ErrClosed      = errors.New("serial port is closed")
)

// Identity separates a stable device fingerprint from a per-open generation.
// Generation changes on each open; Fingerprint contains path/device/sysfs data
// used to detect a different device at the same configured path.
type Identity struct {
	RequestedPath string `json:"requested_path"`
	Path          string `json:"path"`
	DeviceNumber  uint64 `json:"device_number"`
	SysfsPath     string `json:"sysfs_path,omitempty"`
	USBTopology   string `json:"usb_topology,omitempty"`
	Fingerprint   string `json:"fingerprint"`
	Generation    string `json:"generation"`
}

// Port permits context-bounded I/O and exposes the identity captured when the
// handle was opened. Implementations must serialize concurrent writes and make
// Close safe against concurrent readers/writers.
type Port interface {
	ReadContext(context.Context, []byte) (int, error)
	WriteContext(context.Context, []byte) (int, error)
	Close() error
	Identity() Identity
}

type Options struct {
	BaudRate int
	// AllowPTY is only for controlled tests. Pseudo-terminals are rejected by
	// default so a test endpoint cannot be mistaken for a real modem.
	AllowPTY bool
}
