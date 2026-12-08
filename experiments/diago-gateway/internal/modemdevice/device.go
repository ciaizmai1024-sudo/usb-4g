// Package modemdevice provides read-only modem inventory and lifecycle
// abstractions. Discovery never opens serial ports or sends modem commands.
package modemdevice

import (
	"context"
	"errors"
	"sort"
	"time"
)

type Interface struct {
	Number string `json:"number"`
	Class  string `json:"class,omitempty"`
	Driver string `json:"driver,omitempty"`
}

type Device struct {
	VID        string      `json:"vid"`
	PID        string      `json:"pid"`
	Product    string      `json:"product,omitempty"`
	Topology   string      `json:"topology"`
	Interfaces []Interface `json:"interfaces,omitempty"`
	TTY        []string    `json:"tty,omitempty"`
}

// Key is the stable USB topology key for one current inventory snapshot. It is
// not an authentication token or an open-session generation.
func (d Device) Key() string { return d.Topology }

type Scanner interface {
	Scan(context.Context) ([]Device, error)
}

type ChangeKind string

const (
	Added   ChangeKind = "added"
	Removed ChangeKind = "removed"
	Changed ChangeKind = "changed"
	ScanErr ChangeKind = "scan_error"
)

type Change struct {
	Kind   ChangeKind `json:"kind"`
	Device Device     `json:"device,omitempty"`
	Err    error      `json:"-"`
}

// SystemScanner adapts the platform-specific, read-only Scan function. An
// empty SysRoot selects the host's standard sysfs path.
type SystemScanner struct{ SysRoot string }

func (s SystemScanner) Scan(ctx context.Context) ([]Device, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root := s.SysRoot
	if root == "" {
		root = "/sys"
	}
	devices, err := Scan(root)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return devices, nil
}

// Watch emits best-effort inventory changes. It does not open devices. Missed
// short unplug/replug cycles are detected by the serial session's I/O errors
// and per-open generation, not guaranteed by polling.
func Watch(ctx context.Context, scanner Scanner, interval time.Duration) (<-chan Change, error) {
	if ctx == nil || scanner == nil || interval <= 0 {
		return nil, errors.New("watch requires context, scanner, and positive interval")
	}
	out := make(chan Change)
	go func() {
		defer close(out)
		previous := map[string]Device{}
		publish := func(change Change) bool {
			select {
			case out <- change:
				return true
			case <-ctx.Done():
				return false
			}
		}
		scan := func() bool {
			devices, err := scanner.Scan(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				return publish(Change{Kind: ScanErr, Err: err})
			}
			current := make(map[string]Device, len(devices))
			for _, device := range devices {
				key := device.Key()
				if key == "" {
					if !publish(Change{Kind: ScanErr, Err: errors.New("device has empty topology key")}) {
						return false
					}
					return true
				}
				if _, exists := current[key]; exists {
					if !publish(Change{Kind: ScanErr, Err: errors.New("duplicate device topology key")}) {
						return false
					}
					return true
				}
				device.Interfaces = append([]Interface(nil), device.Interfaces...)
				device.TTY = append([]string(nil), device.TTY...)
				sort.Slice(device.Interfaces, func(i, j int) bool { return device.Interfaces[i].Number < device.Interfaces[j].Number })
				sort.Strings(device.TTY)
				current[key] = device
			}
			keys := make([]string, 0, len(current))
			for key := range current {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				device := current[key]
				old, exists := previous[key]
				if !exists {
					if !publish(Change{Kind: Added, Device: device}) {
						return false
					}
				} else if !sameDevice(old, device) {
					if !publish(Change{Kind: Changed, Device: device}) {
						return false
					}
				}
			}
			removed := make([]string, 0)
			for key := range previous {
				if _, exists := current[key]; !exists {
					removed = append(removed, key)
				}
			}
			sort.Strings(removed)
			for _, key := range removed {
				if !publish(Change{Kind: Removed, Device: previous[key]}) {
					return false
				}
			}
			previous = current
			return true
		}
		if !scan() {
			return
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !scan() {
					return
				}
			}
		}
	}()
	return out, nil
}

func sameDevice(a, b Device) bool {
	if a.VID != b.VID || a.PID != b.PID || a.Product != b.Product || a.Topology != b.Topology || len(a.TTY) != len(b.TTY) || len(a.Interfaces) != len(b.Interfaces) {
		return false
	}
	for i := range a.TTY {
		if a.TTY[i] != b.TTY[i] {
			return false
		}
	}
	for i := range a.Interfaces {
		if a.Interfaces[i] != b.Interfaces[i] {
			return false
		}
	}
	return true
}
