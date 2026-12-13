//go:build linux

// Package usbfsprobe implements the Linux ML307A AT transport and standalone probe.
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
	"sort"
	"strconv"
	"strings"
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
	configuration                                byte
}
type Device struct {
	Topology, Path  string
	Bus, Number     int
	Vendor, Product uint16
	Interfaces      []Interface
	sysPath         string
	enumeration     os.FileInfo
}

// ParseDescriptors accepts a USB device descriptor followed by configuration
// descriptors, including unrelated class-specific descriptors, with strict bounds.
func ParseDescriptors(b []byte) (uint16, uint16, []Interface, error) {
	if len(b) < 18 || b[0] < 18 || b[1] != 1 || int(b[0]) > len(b) {
		return 0, 0, nil, ErrProtocol
	}
	vid, pid := binary.LittleEndian.Uint16(b[8:]), binary.LittleEndian.Uint16(b[10:])
	var out []Interface
	var configuration byte
	configEnd, current := int(b[0]), -1
	for off := int(b[0]); off < len(b); {
		if len(b)-off < 2 {
			return 0, 0, nil, ErrProtocol
		}
		n := int(b[off])
		typ := b[off+1]
		if n < 2 || n > len(b)-off {
			return 0, 0, nil, ErrProtocol
		}
		if off == configEnd {
			if typ != 2 || n < 9 {
				return 0, 0, nil, ErrProtocol
			}
			configEnd = off + int(binary.LittleEndian.Uint16(b[off+2:]))
			configuration = b[off+5]
			current = -1
			if configuration == 0 || configEnd > len(b) {
				return 0, 0, nil, ErrProtocol
			}
		} else if typ == 2 {
			return 0, 0, nil, ErrProtocol
		}
		if off+n > configEnd {
			return 0, 0, nil, ErrProtocol
		}
		switch typ {
		case 4:
			if n < 9 {
				return 0, 0, nil, ErrProtocol
			}
			current = len(out)
			out = append(out, Interface{Number: b[off+2], Alternate: b[off+3], Class: b[off+5], Subclass: b[off+6], Protocol: b[off+7], configuration: configuration})
		case 5:
			if n < 7 || current < 0 {
				return 0, 0, nil, ErrProtocol
			}
			out[current].Endpoints = append(out[current].Endpoints, Endpoint{b[off+2], b[off+3], binary.LittleEndian.Uint16(b[off+4:])})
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
		enumeration, err := os.Stat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		bs, e1 := read("busnum")
		ds, e2 := read("devnum")
		bus, e3 := strconv.Atoi(bs)
		num, e4 := strconv.Atoi(ds)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || bus < 1 || bus > 999 || num < 1 || num > 999 {
			continue
		}
		desc, err := os.ReadFile(filepath.Join(dir, "descriptors"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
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
		found = append(found, Device{Topology: e.Name(), Path: filepath.Join(devroot, fmt.Sprintf("%03d/%03d", bus, num)),
			Bus: bus, Number: num, Vendor: vid, Product: pid, Interfaces: ifs, sysPath: dir, enumeration: enumeration})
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
		return fmt.Errorf("%w: %w", ErrDisconnected, err)
	case errors.Is(err, unix.EBUSY), errors.Is(err, unix.EWOULDBLOCK):
		return fmt.Errorf("%w: %w", ErrBusy, err)
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return fmt.Errorf("%w: %w", ErrPermission, err)
	case errors.Is(err, unix.ETIMEDOUT):
		return errors.Join(ErrTimeout, err)
	case errors.Is(err, unix.EPIPE):
		return errors.Join(ErrEndpointStall, err)
	default:
		return err
	}
}

func endpoints(d Device, number int, configuration byte) (inEP, outEP byte, maxIN int, err error) {
	var wantIn, wantOut byte
	switch number {
	case 2:
		wantIn, wantOut = 0x81, 0x0a
	case 3:
		wantIn, wantOut = 0x86, 0x0f
	case 4:
		wantIn, wantOut = 0x82, 0x0b
	default:
		return 0, 0, 0, errors.New("unsupported USB interface")
	}
	matched := false
	for _, it := range d.Interfaces {
		if int(it.Number) != number || it.Alternate != 0 || it.configuration != configuration {
			continue
		}
		if matched {
			return 0, 0, 0, fmt.Errorf("duplicate USB interface: %w", ErrProtocol)
		}
		matched = true
		var in, out bool
		validPacket := func(n uint16) bool { return n > 0 && n <= 1024 && (number != 4 || n == 512) }
		for _, e := range it.Endpoints {
			if e.Attributes&3 != 2 {
				continue
			}
			if e.Address == wantIn {
				if in || !validPacket(e.MaxPacket) {
					return 0, 0, 0, ErrProtocol
				}
				in, maxIN = true, int(e.MaxPacket)
			}
			if e.Address == wantOut {
				if out || !validPacket(e.MaxPacket) {
					return 0, 0, 0, ErrProtocol
				}
				out = true
			}
		}
		if !in || !out {
			return 0, 0, 0, fmt.Errorf("USB endpoints not present: %w", ErrProtocol)
		}
	}
	if !matched {
		return 0, 0, 0, fmt.Errorf("USB interface not present: %w", ErrProtocol)
	}
	return wantIn, wantOut, maxIN, nil
}

// OpenAT claims exactly one verified AT interface; it never disconnects drivers.
// Interface 3 remains available only for explicit standalone probe use. The
// session manager always opens interface 2.
func OpenAT(d Device, number int) (*USBFSTransport, error) {
	if d.enumeration == nil || d.Vendor != vendor || d.Product != product || (number != 2 && number != 3) {
		return nil, errors.Join(ErrClaim, ErrProtocol)
	}
	f, err := os.OpenFile(d.Path, os.O_RDWR, 0)
	if err != nil {
		return nil, errors.Join(ErrClaim, classify(err))
	}
	fail := func(err error) (*USBFSTransport, error) {
		return nil, errors.Join(ErrClaim, classify(err), f.Close())
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fail(err)
	}
	var head [18]byte
	n, err := f.ReadAt(head[:], 0)
	if err != nil && err != io.EOF {
		return fail(err)
	}
	if n != len(head) || head[1] != 1 || binary.LittleEndian.Uint16(head[8:]) != vendor || binary.LittleEndian.Uint16(head[10:]) != product {
		return fail(fmt.Errorf("USB identity changed: %w", ErrDisconnected))
	}
	in, out, maxIN, err := verifySelection(d, f, number)
	if err != nil {
		return fail(err)
	}
	h, err := claimAT(f, realIOCTL, number, in, out, maxIN)
	if err == nil {
		h.device = d
	}
	return h, err
}

// claimAT takes ownership of f even when the kernel refuses the claim.
func claimAT(f *os.File, ioctl ioctlFunc, number int, in, out byte, maxIN int) (*USBFSTransport, error) {
	v := uint32(number)
	if _, err := ioctl(f.Fd(), claimRequest, unsafe.Pointer(&v)); err != nil {
		return nil, errors.Join(ErrClaim, classify(err), f.Close())
	}
	return newTransport(f, ioctl, number, in, out, maxIN), nil
}

func verifySelection(d Device, f *os.File, number int) (byte, byte, int, error) {
	attr := func(dir, name string) (int, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return 0, err
		}
		v, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			return 0, fmt.Errorf("invalid %s: %w", name, ErrProtocol)
		}
		return v, nil
	}
	bus, err := attr(d.sysPath, "busnum")
	if err != nil {
		return 0, 0, 0, err
	}
	dev, err := attr(d.sysPath, "devnum")
	if err != nil {
		return 0, 0, 0, err
	}
	config, err := attr(d.sysPath, "bConfigurationValue")
	if err != nil {
		return 0, 0, 0, err
	}
	if config < 1 || config > 255 {
		return 0, 0, 0, ErrProtocol
	}
	in, out, maxIN, err := endpoints(d, number, byte(config))
	if err != nil {
		return 0, 0, 0, err
	}
	alt, err := attr(fmt.Sprintf("%s:%d.%d", d.sysPath, config, number), "bAlternateSetting")
	if err != nil {
		return 0, 0, 0, err
	}
	devAttr, err := os.ReadFile(filepath.Join(d.sysPath, "dev"))
	if err != nil {
		return 0, 0, 0, err
	}
	fresh, err := os.Stat(d.sysPath)
	if err != nil {
		return 0, 0, 0, err
	}
	node, err := os.Stat(d.Path)
	if err != nil {
		return 0, 0, 0, err
	}
	opened, err := f.Stat()
	if err != nil {
		return 0, 0, 0, err
	}
	if bus != d.Bus || dev != d.Number || !os.SameFile(d.enumeration, fresh) || !os.SameFile(node, opened) {
		return 0, 0, 0, ErrDisconnected
	}
	if alt != 0 || opened.Mode()&os.ModeCharDevice == 0 {
		return 0, 0, 0, ErrProtocol
	}
	var stat unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &stat); err != nil {
		return 0, 0, 0, err
	}
	rdev := uint64(stat.Rdev)
	if strings.TrimSpace(string(devAttr)) != fmt.Sprintf("%d:%d", unix.Major(rdev), unix.Minor(rdev)) {
		return 0, 0, 0, ErrDisconnected
	}
	return in, out, maxIN, nil
}

// Probe sends exactly AT\r once. Use on an exclusively owned probe session,
// not concurrently with another consumer of the AT stream.
func (h *USBFSTransport) Probe(ctx context.Context) ([]byte, error) {
	if h.iface != 2 && h.iface != 3 {
		return nil, ErrProtocol
	}
	if ctx == nil {
		return nil, errors.New("AT probe requires a context")
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("AT probe requires a context deadline")
	}
	n, err := h.WriteContext(ctx, []byte("AT\r"))
	if err != nil {
		return nil, fmt.Errorf("AT write: %w", err)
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
		n, err = h.ReadContext(ctx, chunk)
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
			return result, errors.Join(ErrUnknownOutcome, err)
		}
	}
	return result, errors.Join(ErrUnknownOutcome, fmt.Errorf("AT response exceeds limit: %w", ErrProtocol))
}
