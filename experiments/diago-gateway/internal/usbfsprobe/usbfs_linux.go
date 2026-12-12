//go:build linux

// Package usbfsprobe is an isolated, read-only ML307A USBFS experiment.
// It never detaches kernel drivers, changes USB configuration, or accesses RNDIS.
package usbfsprobe

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

var (
	ErrNotFound     = errors.New("USB device not found")
	ErrAmbiguous    = errors.New("multiple matching USB devices; use topology")
	ErrDisconnected = errors.New("USB device disconnected")
	ErrBusy         = errors.New("USB device or interface busy")
	ErrPermission   = errors.New("permission denied accessing USB device")
	ErrProtocol     = errors.New("unexpected USB descriptor or response")
	ErrClosed       = errors.New("USB device closed")
)

const vendor = 0x2ecc
const product = 0x3012

type Endpoint struct {
	Address    byte
	Attributes byte
	MaxPacket  uint16
}
type Interface struct {
	Number, Alternate, Class, Subclass, Protocol byte
	Endpoints                                    []Endpoint
}
type Device struct {
	Topology, Path  string
	Bus, Number     int
	Vendor, Product uint16
	Interfaces      []Interface
}

// ParseDescriptors accepts a USB device descriptor followed by configuration
// descriptors, including unrelated class-specific descriptors, with strict bounds.
func ParseDescriptors(b []byte) (uint16, uint16, []Interface, error) {
	if len(b) < 18 || b[0] < 18 || b[1] != 1 || int(b[0]) > len(b) {
		return 0, 0, nil, ErrProtocol
	}
	vid, pid := binary.LittleEndian.Uint16(b[8:]), binary.LittleEndian.Uint16(b[10:])
	var out []Interface
	for off := int(b[0]); off < len(b); {
		if len(b)-off < 2 {
			return 0, 0, nil, ErrProtocol
		}
		n := int(b[off])
		typ := b[off+1]
		if n < 2 || n > len(b)-off {
			return 0, 0, nil, ErrProtocol
		}
		switch typ {
		case 4:
			if n < 9 {
				return 0, 0, nil, ErrProtocol
			}
			out = append(out, Interface{Number: b[off+2], Alternate: b[off+3], Class: b[off+5], Subclass: b[off+6], Protocol: b[off+7]})
		case 5:
			if n < 7 || len(out) == 0 {
				return 0, 0, nil, ErrProtocol
			}
			i := len(out) - 1
			out[i].Endpoints = append(out[i].Endpoints, Endpoint{b[off+2], b[off+3], binary.LittleEndian.Uint16(b[off+4:])})
		}
		off += n
	}
	return vid, pid, out, nil
}

// Discover reads sysfs descriptors; it never opens or claims a USB interface.
func Discover(sysroot, devroot string) ([]Device, error) {
	entries, err := os.ReadDir(filepath.Join(sysroot, "bus/usb/devices"))
	if err != nil {
		return nil, err
	}
	var found []Device
	for _, e := range entries {
		dir := filepath.Join(sysroot, "bus/usb/devices", e.Name())
		read := func(name string) (string, error) {
			b, err := os.ReadFile(filepath.Join(dir, name))
			return strings.TrimSpace(string(b)), err
		}
		vs, e1 := read("idVendor")
		ps, e2 := read("idProduct")
		if e1 != nil || e2 != nil || !strings.EqualFold(vs, "2ecc") || !strings.EqualFold(ps, "3012") {
			continue
		}
		bs, e1 := read("busnum")
		ds, e2 := read("devnum")
		bus, e3 := strconv.Atoi(bs)
		num, e4 := strconv.Atoi(ds)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || bus < 1 || bus > 999 || num < 1 || num > 999 {
			continue
		}
		desc, err := os.ReadFile(filepath.Join(dir, "descriptors"))
		if err != nil {
			return nil, fmt.Errorf("read descriptors %s: %w", e.Name(), err)
		}
		vid, pid, ifs, err := ParseDescriptors(desc)
		if err != nil {
			return nil, fmt.Errorf("descriptors %s: %w", e.Name(), err)
		}
		if vid != vendor || pid != product {
			return nil, ErrProtocol
		}
		found = append(found, Device{e.Name(), filepath.Join(devroot, fmt.Sprintf("%03d/%03d", bus, num)), bus, num, vid, pid, ifs})
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Topology < found[j].Topology })
	return found, nil
}
func Select(devices []Device, topology string) (Device, error) {
	var matches []Device
	for _, d := range devices {
		if topology == "" || d.Topology == topology {
			matches = append(matches, d)
		}
	}
	if len(matches) == 0 {
		return Device{}, ErrNotFound
	}
	if len(matches) > 1 {
		return Device{}, ErrAmbiguous
	}
	return matches[0], nil
}

// ioctl functions are injectable for deterministic tests. USBDEVFS_BULK's
// size includes a native pointer: its ioctl encoding differs on 32-bit Linux.
type bulkTransfer struct {
	Endpoint uint32
	Length   uint32
	Timeout  uint32
	Data     unsafe.Pointer
}
type ioctlFunc func(fd uintptr, request uintptr, arg unsafe.Pointer) (uintptr, error)

func realIOCTL(fd, req uintptr, arg unsafe.Pointer) (uintptr, error) {
	r, _, e := unix.Syscall(unix.SYS_IOCTL, fd, req, uintptr(arg))
	if e != 0 {
		return r, e
	}
	return r, nil
}
func bulkRequest() uintptr {
	return uintptr(3<<30 | uint32(unsafe.Sizeof(bulkTransfer{}))<<16 | 'U'<<8 | 2)
}

const claimRequest uintptr = 0x8004550f
const releaseRequest uintptr = 0x80045510

func classify(err error) error {
	switch {
	case errors.Is(err, unix.ENODEV), errors.Is(err, unix.ESHUTDOWN), errors.Is(err, unix.ENOENT):
		return fmt.Errorf("%w: %v", ErrDisconnected, err)
	case errors.Is(err, unix.EBUSY):
		return fmt.Errorf("%w: %v", ErrBusy, err)
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return fmt.Errorf("%w: %v", ErrPermission, err)
	default:
		return err
	}
}

type Handle struct {
	f       *os.File
	ioctl   ioctlFunc
	number  int
	in, out byte
	mu      sync.Mutex
	closed  bool
}

func endpoints(d Device, number int) (byte, byte, error) {
	var wantIn, wantOut byte
	switch number {
	case 2:
		wantIn, wantOut = 0x81, 0x0a
	case 3:
		wantIn, wantOut = 0x86, 0x0f
	default:
		return 0, 0, errors.New("only AT interfaces 2 and 3 are permitted")
	}
	for _, it := range d.Interfaces {
		if int(it.Number) != number || it.Alternate != 0 {
			continue
		}
		var in, out bool
		for _, e := range it.Endpoints {
			if e.Attributes&3 != 2 {
				continue
			}
			if e.Address == wantIn {
				in = true
			}
			if e.Address == wantOut {
				out = true
			}
		}
		if in && out {
			return wantIn, wantOut, nil
		}
	}
	return 0, 0, fmt.Errorf("AT endpoints not present: %w", ErrProtocol)
}

// OpenAT claims exactly one verified AT interface; it never disconnects drivers.
func OpenAT(d Device, number int) (*Handle, error) {
	in, out, err := endpoints(d, number)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(d.Path, os.O_RDWR, 0)
	if err != nil {
		return nil, classify(err)
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, classify(err)
	}
	// Confirm the node still has the VID/PID that was discovered, before claim.
	var head [18]byte
	n, err := f.ReadAt(head[:], 0)
	if err != nil && err != io.EOF {
		f.Close()
		return nil, classify(err)
	}
	if n != 18 || head[1] != 1 || binary.LittleEndian.Uint16(head[8:]) != vendor || binary.LittleEndian.Uint16(head[10:]) != product {
		f.Close()
		return nil, fmt.Errorf("USB identity changed: %w", ErrDisconnected)
	}
	h := &Handle{f: f, ioctl: realIOCTL, number: number, in: in, out: out}
	v := uint32(number)
	if _, err = h.ioctl(f.Fd(), claimRequest, unsafe.Pointer(&v)); err != nil {
		f.Close()
		return nil, classify(err)
	}
	return h, nil
}
func (h *Handle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	v := uint32(h.number)
	_, err := h.ioctl(h.f.Fd(), releaseRequest, unsafe.Pointer(&v))
	cerr := h.f.Close()
	return errors.Join(classify(err), cerr)
}
func (h *Handle) transfer(ctx context.Context, endpoint byte, b []byte, read bool) (int, error) {
	if len(b) == 0 || len(b) > 4096 {
		return 0, errors.New("invalid USB transfer length")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, ErrClosed
	}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		timeout := 100 * time.Millisecond
		if deadline, ok := ctx.Deadline(); ok {
			left := time.Until(deadline)
			if left <= 0 {
				return 0, context.DeadlineExceeded
			}
			if left < timeout {
				timeout = left
			}
		}
		ms := uint32((timeout + time.Millisecond - 1) / time.Millisecond)
		x := bulkTransfer{uint32(endpoint), uint32(len(b)), ms, unsafe.Pointer(&b[0])}
		r, err := h.ioctl(h.f.Fd(), bulkRequest(), unsafe.Pointer(&x))
		runtime.KeepAlive(b)
		if err == nil {
			if r > uintptr(len(b)) {
				return 0, ErrProtocol
			}
			return int(r), nil
		}
		if errors.Is(err, unix.ETIMEDOUT) && read {
			continue
		}
		return 0, classify(err)
	}
}

// Probe sends exactly AT\r once. The read loop is bounded by context and 4096 bytes.
func (h *Handle) Probe(ctx context.Context) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("AT probe requires a context deadline")
	}
	n, err := h.transfer(ctx, h.out, []byte("AT\r"), false)
	if err != nil {
		return nil, fmt.Errorf("AT write outcome uncertain: %w", err)
	}
	if n != 3 {
		return nil, io.ErrShortWrite
	}
	buf := make([]byte, 512)
	var result []byte
	for len(result) < 4096 {
		remaining := 4096 - len(result)
		chunk := buf[:]
		if remaining < len(chunk) {
			chunk = chunk[:remaining]
		}
		n, err = h.transfer(ctx, h.in, chunk, true)
		if n > 0 {
			result = append(result, buf[:n]...)
			lines := strings.Split(string(result), "\n")
			for _, line := range lines[:len(lines)-1] {
				if strings.TrimSpace(line) == "OK" {
					return result, nil
				}
				if strings.TrimSpace(line) == "ERROR" {
					return result, ErrProtocol
				}
			}
		}
		if err != nil {
			return result, err
		}
		if n == 0 {
			select {
			case <-ctx.Done():
				return result, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	return result, fmt.Errorf("AT response exceeds limit: %w", ErrProtocol)
}
