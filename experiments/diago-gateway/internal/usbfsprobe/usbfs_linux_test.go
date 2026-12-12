//go:build linux

package usbfsprobe

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func descriptors() []byte {
	return []byte{18, 1, 0, 2, 0, 0, 0, 64, 0xcc, 0x2e, 0x12, 0x30, 0, 0, 0, 0, 0, 1, 9, 2, 32, 0, 1, 1, 0, 0x80, 50, 9, 4, 2, 0, 2, 0xff, 0, 0, 0, 7, 5, 0x81, 2, 0, 2, 0, 7, 5, 0x0a, 2, 0, 2, 0}
}
func TestParseAndDiscover(t *testing.T) {
	vid, pid, ifs, err := ParseDescriptors(descriptors())
	if err != nil || vid != vendor || pid != product || len(ifs) != 1 || len(ifs[0].Endpoints) != 2 {
		t.Fatal(vid, pid, ifs, err)
	}
	for _, b := range [][]byte{nil, descriptors()[:10], append(descriptors(), 1)} {
		if _, _, _, e := ParseDescriptors(b); e == nil {
			t.Fatal("bad descriptor accepted")
		}
	}
	root := t.TempDir()
	d := filepath.Join(root, "sys/bus/usb/devices/1-7")
	if e := os.MkdirAll(d, 0700); e != nil {
		t.Fatal(e)
	}
	for n, v := range map[string][]byte{"idVendor": []byte("2ecc\n"), "idProduct": []byte("3012\n"), "busnum": []byte("2\n"), "devnum": []byte("37\n"), "descriptors": descriptors()} {
		if e := os.WriteFile(filepath.Join(d, n), v, 0600); e != nil {
			t.Fatal(e)
		}
	}
	got, e := Discover(filepath.Join(root, "sys"), "/dev/bus/usb")
	if e != nil || len(got) != 1 || got[0].Path != "/dev/bus/usb/002/037" {
		t.Fatal(got, e)
	}
	if _, e = Select(append(got, got...), ""); !errors.Is(e, ErrAmbiguous) {
		t.Fatal(e)
	}
	if _, e = Select(got, "1-9"); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	if _, _, _, e = endpoints(got[0], 0, 1); e == nil {
		t.Fatal("RNDIS allowed")
	}
	if _, _, _, e = endpoints(got[0], 4, 1); e == nil {
		t.Fatal("diag allowed")
	}
	// Simulate disconnect and re-enumeration with a changed device number.
	if e = os.RemoveAll(d); e != nil {
		t.Fatal(e)
	}
	got, e = Discover(filepath.Join(root, "sys"), "/dev/bus/usb")
	if e != nil || len(got) != 0 {
		t.Fatal(got, e)
	}
	if e = os.MkdirAll(d, 0700); e != nil {
		t.Fatal(e)
	}
	for n, v := range map[string][]byte{"idVendor": []byte("2ecc"), "idProduct": []byte("3012"), "busnum": []byte("2"), "devnum": []byte("38"), "descriptors": descriptors()} {
		if e = os.WriteFile(filepath.Join(d, n), v, 0600); e != nil {
			t.Fatal(e)
		}
	}
	got, e = Discover(filepath.Join(root, "sys"), "/dev/bus/usb")
	if e != nil || len(got) != 1 || got[0].Path != "/dev/bus/usb/002/038" {
		t.Fatal(got, e)
	}
}

// This fake drives idle timeout, a fragmented response and one release.
func TestATProbeFakeIOCTL(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "usb")
	if err != nil {
		t.Fatal(err)
	}
	writes, reads, releases := 0, 0, 0
	h := newTransport(f, func(_ uintptr, req uintptr, arg unsafe.Pointer) (uintptr, error) {
		if req == releaseRequest {
			releases++
			if *(*uint32)(unsafe.Pointer(arg)) != 2 {
				t.Fatal("wrong release")
			}
			return 0, nil
		}
		if req != bulkRequest() {
			t.Fatalf("unexpected ioctl %x", req)
		}
		x := (*bulkTransfer)(unsafe.Pointer(arg))
		b := unsafe.Slice((*byte)(unsafe.Pointer(x.Data)), int(x.Length))
		if x.Timeout == 0 || x.Timeout > 100 {
			t.Fatalf("timeout %d", x.Timeout)
		}
		if x.Endpoint == 0x0a {
			writes++
			if string(b) != "AT\r" {
				t.Fatal("unexpected write")
			}
			return 3, nil
		}
		if x.Endpoint != 0x81 {
			t.Fatal("unexpected endpoint")
		}
		reads++
		if reads == 1 {
			return 0, unix.ETIMEDOUT
		}
		if reads == 2 {
			return uintptr(copy(b, "\r\nO")), nil
		}
		return uintptr(copy(b, "K\r\n")), nil
	}, 2, 0x81, 0x0a, 512)
	t.Cleanup(func() { _ = h.Close() })
	if _, err := h.Probe(context.Background()); err == nil || writes != 0 {
		t.Fatal("probe without deadline must fail before writing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	b, e := h.Probe(ctx)
	if e != nil || string(b) != "\r\nOK\r\n" || writes != 1 || reads != 3 {
		t.Fatal(string(b), e, writes, reads)
	}
	if e = h.Close(); e != nil || releases != 1 {
		t.Fatal(e, releases)
	}
	if e = h.Close(); e != nil || releases != 1 {
		t.Fatal(e, releases)
	}
}
func TestClaimCleanupAndConfigurationIsolation(t *testing.T) {
	b := descriptors()
	other := append([]byte(nil), b[18:]...)
	other[5], other[9+2] = 2, 0 // active config 2 has no AT interface
	b[17] = 2
	_, _, interfaces, err := ParseDescriptors(append(b, other...))
	if err != nil {
		t.Fatal(err)
	}
	d := Device{Interfaces: interfaces}
	if in, out, maxIN, err := endpoints(d, 2, 1); err != nil || in != 0x81 || out != 0x0a || maxIN != 512 {
		t.Fatalf("valid config not selected: %x/%x %d, %v", in, out, maxIN, err)
	}
	if _, _, _, err := endpoints(d, 2, 2); !errors.Is(err, ErrProtocol) {
		t.Fatalf("endpoints leaked across configs: %v", err)
	}
	for _, busy := range []bool{false, true} {
		f, err := os.CreateTemp(t.TempDir(), "usb")
		if err != nil {
			t.Fatal(err)
		}
		var requests []uintptr
		h, err := claimAT(f, func(_, req uintptr, arg unsafe.Pointer) (uintptr, error) {
			requests = append(requests, req)
			if *(*uint32)(arg) != 2 {
				t.Fatal("unexpected interface")
			}
			if req == claimRequest && busy {
				return 0, unix.EBUSY
			}
			return 0, nil
		}, 2, 0x81, 0x0a, 512)
		if busy {
			if h != nil || !errors.Is(err, ErrClaim) || !errors.Is(err, ErrBusy) || len(requests) != 1 {
				t.Fatalf("busy claim: %v %v %v", h != nil, err, requests)
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Close(); err != nil || len(requests) != 2 || requests[1] != releaseRequest {
				t.Fatalf("claim/release order: %v %v", requests, err)
			}
		}
		if len(requests) == 0 || requests[0] != claimRequest {
			t.Fatal(requests)
		}
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("fd left open: %v", err)
		}
	}
}

func TestCancelAndClassify(t *testing.T) {
	f, e := os.CreateTemp(t.TempDir(), "usb")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	h := newTransport(f, func(_, _ uintptr, _ unsafe.Pointer) (uintptr, error) {
		time.Sleep(time.Millisecond)
		return 0, unix.ETIMEDOUT
	}, 2, 0x81, 0x0a, 512)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	_, e = h.ReadContext(ctx, make([]byte, 4))
	if !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	if !errors.Is(classify(unix.ENODEV), ErrDisconnected) || !errors.Is(classify(unix.EBUSY), ErrBusy) || !errors.Is(classify(unix.EACCES), ErrPermission) {
		t.Fatal("classification")
	}
	if binary.Size(bulkTransfer{}) == 0 {
		t.Fatal("invalid ABI")
	}
}
