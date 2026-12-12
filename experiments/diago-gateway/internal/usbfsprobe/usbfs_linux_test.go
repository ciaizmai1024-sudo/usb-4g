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
	if _, _, e = endpoints(got[0], 0); e == nil {
		t.Fatal("RNDIS allowed")
	}
	if _, _, e = endpoints(got[0], 4); e == nil {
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

// The fake ioctl directly exercises the exact Linux bulk ABI, including timeout
// retries, short writes and release. It never opens a hardware device.
func TestATProbeFakeIOCTL(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "usb")
	if err != nil {
		t.Fatal(err)
	}
	writes, reads, releases := 0, 0, 0
	h := &Handle{f: f, number: 2, in: 0x81, out: 0x0a}
	h.ioctl = func(_ uintptr, req uintptr, arg unsafe.Pointer) (uintptr, error) {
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
		return uintptr(copy(b, []byte("\r\nOK\r\n"))), nil
	}
	if _, err := h.Probe(context.Background()); err == nil || writes != 0 {
		t.Fatal("probe without deadline must fail before writing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	b, e := h.Probe(ctx)
	if e != nil || string(b) != "\r\nOK\r\n" || writes != 1 || reads != 2 {
		t.Fatal(string(b), e, writes, reads)
	}
	if e = h.Close(); e != nil || releases != 1 {
		t.Fatal(e, releases)
	}
	if e = h.Close(); e != nil || releases != 1 {
		t.Fatal(e, releases)
	}
}
func TestCancelAndClassify(t *testing.T) {
	f, e := os.CreateTemp(t.TempDir(), "usb")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	h := &Handle{f: f, in: 0x81, ioctl: func(_, _ uintptr, _ unsafe.Pointer) (uintptr, error) {
		time.Sleep(time.Millisecond)
		return 0, unix.ETIMEDOUT
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	_, e = h.transfer(ctx, 0x81, make([]byte, 4), true)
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
