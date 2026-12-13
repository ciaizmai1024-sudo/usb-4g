//go:build linux

package usbfsprobe

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"
	"unsafe"

	voice "example.com/usb4g/diago-gateway/internal/smspubvoice"
	"golang.org/x/sys/unix"
)

func diagFixture(t *testing.T, ioctl ioctlFunc) *USBFSTransport {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "fake-usbfs")
	if err != nil {
		t.Fatal(err)
	}
	stat, err := f.Stat()
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	h := newTransport(f, ioctl, 2, 0x81, 0x0a, 512)
	h.device = Device{Vendor: vendor, Product: product, enumeration: stat, Interfaces: []Interface{{Number: 4, configuration: 1, Endpoints: []Endpoint{{Address: 0x82, Attributes: 2, MaxPacket: 512}, {Address: 0x0b, Attributes: 2, MaxPacket: 512}}}}}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	return h
}

func fakeDiagSelection(d Device, _ *os.File, iface int) (byte, byte, int, error) {
	return endpoints(d, iface, 1)
}

func TestDiagnosticSharesEnumerationAndDecodesFragmentedMedia(t *testing.T) {
	// Two synthetic records run back-to-back, not aligned with USB or caller reads.
	record := func(seq uint16) []byte {
		p := make([]byte, 3216)
		binary.LittleEndian.PutUint32(p, uint32(len(p)))
		binary.LittleEndian.PutUint16(p[6:], seq)
		binary.LittleEndian.PutUint16(p[8:], 0x19)
		binary.LittleEndian.PutUint16(p[10:], 0xa6c)
		binary.LittleEndian.PutUint32(p[12:], uint32(seq)*656)
		p[16] = byte(seq)
		return p
	}
	data := append(record(1), record(2)...)
	var releases []uint32
	claims, diagWrites, atWrites := 0, 0, 0
	var mu sync.Mutex
	h := diagFixture(t, func(_ uintptr, request uintptr, arg unsafe.Pointer) (uintptr, error) {
		mu.Lock()
		defer mu.Unlock()
		switch request {
		case claimRequest:
			if *(*uint32)(arg) != 4 {
				t.Error("wrong claim")
			}
			claims++
			return 0, nil
		case releaseRequest:
			releases = append(releases, *(*uint32)(arg))
			return 0, nil
		case bulkRequest():
			x := (*bulkTransfer)(arg)
			switch x.Endpoint {
			case 0x82:
				n := copy(unsafe.Slice((*byte)(x.Data), int(x.Length)), data)
				data = data[n:]
				return uintptr(n), nil
			case 0x0b:
				diagWrites++
				return uintptr(x.Length), nil
			case 0x0a:
				atWrites++
				return uintptr(x.Length), nil
			}
		}
		return 0, unix.EINVAL
	})
	d, err := h.claimDiagnosticScoped(fakeDiagSelection, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.claimDiagnostic(fakeDiagSelection); !errors.Is(err, ErrClaim) {
		t.Fatal("duplicate claim", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := d.Probe(ctx); !errors.Is(err, ErrProtocol) {
		t.Fatal("AT probe crossed onto diagnostic interface", err)
	}
	var dec voice.Decoder
	var ext voice.Extractor
	var got []byte
	atDone := make(chan error, 1)
	go func() { _, err := h.WriteContext(ctx, []byte{1}); atDone <- err }()
	if _, err = d.WriteContext(ctx, []byte{2}); err != nil {
		t.Fatal(err)
	}
	for len(got) < 2 {
		var chunk [193]byte
		n, err := d.ReadContext(ctx, chunk[:])
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range dec.Feed(chunk[:n]) {
			if pcm := ext.PCM(r); len(pcm) > 0 {
				got = append(got, pcm[0])
			}
		}
	}
	if !reflect.DeepEqual(got, []byte{1, 2}) {
		t.Fatal(got)
	}
	if err = <-atDone; err != nil {
		t.Fatal(err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = d.WriteContext(ctx, []byte{3}); !errors.Is(err, ErrClosed) {
		t.Fatal("stale child usable", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(releases, []uint32{4, 2}) || claims != 1 || diagWrites != 1 || atWrites != 1 {
		t.Fatal(releases, claims, diagWrites, atWrites)
	}
}

func TestClaimOnlyThreeCyclesWithoutDiagnosticIO(t *testing.T) {
	var claims, releases int
	h := diagFixture(t, func(_ uintptr, req uintptr, arg unsafe.Pointer) (uintptr, error) {
		switch req {
		case claimRequest:
			if *(*uint32)(arg) == 4 {
				claims++
			}
		case releaseRequest:
			if *(*uint32)(arg) == 4 {
				releases++
			}
		default:
			t.Fatal("claim-only test sent data")
		}
		return 0, nil
	})
	for range 3 {
		c, err := h.claimDiagnostic(fakeDiagSelection)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := c.ReadContext(context.Background(), make([]byte, 1)); n != 0 || !errors.Is(err, ErrDiagnosticAuthority) {
			t.Fatal("claim-only read accepted", n, err)
		}
		if n, err := c.WriteContext(context.Background(), []byte{1}); n != 0 || !errors.Is(err, ErrDiagnosticAuthority) {
			t.Fatal("claim-only write accepted", n, err)
		}
		if err = h.releaseDiagnostic(c); err != nil {
			t.Fatal(err)
		}
	}
	if claims != 3 || releases != 3 {
		t.Fatal(claims, releases)
	}
}

func TestDiagnosticTimeoutDisconnectAndReplacement(t *testing.T) {
	var mu sync.Mutex
	removed := false
	fake := func(_ uintptr, request uintptr, arg unsafe.Pointer) (uintptr, error) {
		if request == claimRequest || request == releaseRequest {
			return 0, nil
		}
		mu.Lock()
		defer mu.Unlock()
		if removed {
			return 0, unix.ENODEV
		}
		return 0, unix.ETIMEDOUT
	}
	old := diagFixture(t, fake)
	if _, err := old.claimDiagnostic(func(Device, *os.File, int) (byte, byte, int, error) { return 0x82, 0x0b, 64, nil }); !errors.Is(err, ErrProtocol) {
		t.Fatal("bad max packet accepted", err)
	}
	child, err := old.claimDiagnosticScoped(fakeDiagSelection, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, err = child.ReadContext(ctx, make([]byte, 1)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("read not bounded", err)
	}
	if _, err = child.WriteContext(context.Background(), []byte{1}); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatal("unexpected write outcome", err)
	}
	mu.Lock()
	removed = true
	mu.Unlock()
	if _, err = old.ReadContext(context.Background(), make([]byte, 1)); !errors.Is(err, ErrDisconnected) {
		t.Fatal(err)
	}
	select {
	case <-child.stopped:
	case <-time.After(time.Second):
		t.Fatal("diagnostic child not canceled")
	}
	if _, err = old.claimDiagnostic(fakeDiagSelection); !errors.Is(err, ErrDisconnected) {
		t.Fatal("old enumeration reclaimed", err)
	}
	replacement := diagFixture(t, func(uintptr, uintptr, unsafe.Pointer) (uintptr, error) { return 0, nil })
	if _, err = replacement.claimDiagnostic(fakeDiagSelection); err != nil {
		t.Fatal("new enumeration rejected", err)
	}
}
