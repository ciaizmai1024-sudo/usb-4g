package usbfsprobe

import (
	"context"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"
	"unsafe"

	gateway "example.com/usb4g/diago-gateway"
	"example.com/usb4g/diago-gateway/internal/mediafence"
)

func TestDiagnosticScopedBufferedInputDoesNotCrossLease(t *testing.T) {
	var valid atomic.Bool
	valid.Store(true)
	var reads, claims int
	h := diagFixture(t, func(_ uintptr, req uintptr, arg unsafe.Pointer) (uintptr, error) {
		switch req {
		case claimRequest:
			claims++
		case bulkRequest():
			reads++
			x := (*bulkTransfer)(arg)
			copy(unsafe.Slice((*byte)(x.Data), int(x.Length)), []byte{1, 2, 3})
			return 3, nil
		}
		return 0, nil
	})
	if _, err := h.claimDiagnosticScoped(fakeDiagSelection, func() bool { return false }); !errors.Is(err, ErrDiagnosticAuthority) || claims != 0 {
		t.Fatalf("unauthorized claim: %d %v", claims, err)
	}
	d, err := h.claimDiagnosticScoped(fakeDiagSelection, valid.Load)
	if err != nil {
		t.Fatal(err)
	}
	p := []byte{0}
	if n, err := d.ReadContext(context.Background(), p); n != 1 || err != nil || p[0] != 1 {
		t.Fatal(n, err, p)
	}
	valid.Store(false)
	p[0] = 0
	if n, err := d.ReadContext(context.Background(), p); n != 0 || !errors.Is(err, ErrDiagnosticAuthority) || p[0] != 0 || reads != 1 {
		t.Fatal(n, err, p, reads)
	}
	valid.Store(true)
	if _, err := d.WriteContext(context.Background(), []byte{1}); !errors.Is(err, ErrDiagnosticAuthority) {
		t.Fatal("stale child revived", err)
	}
	if err = h.releaseDiagnostic(d); err != nil {
		t.Fatal(err)
	}
}

// The bytes below are dummy data. This adapter exercises lifetime and refusal
// conditions, not any diagnostic protocol or PCM decoding.
type lifecycleFixture struct {
	parent, child     *USBFSTransport
	restored, aborted atomic.Int32
}

func (f *lifecycleFixture) Capture(ctx context.Context, dst []int16) (int, error) {
	var buf [1]byte
	n, err := f.child.ReadContext(ctx, buf[:])
	if n > 0 {
		dst[0] = int16(buf[0])
	}
	return n, err
}
func (f *lifecycleFixture) Inject(ctx context.Context, _ []int16) error {
	_, err := f.child.WriteContext(ctx, make([]byte, bulkLimit+1))
	return err
}
func (f *lifecycleFixture) Restore(_ context.Context, valid func() bool) error {
	f.restored.Add(1)
	if !valid() {
		return ErrDiagnosticAuthority
	}
	return f.parent.releaseDiagnostic(f.child)
}
func (f *lifecycleFixture) Abort() error {
	f.aborted.Add(1)
	return f.parent.releaseDiagnostic(f.child)
}

func TestDiagnosticScopedFencedUnknownWrite(t *testing.T) {
	for _, loss := range []bool{true, false} {
		name := "short"
		if loss {
			name = "lease lost during bulk"
		}
		t.Run(name, func(t *testing.T) {
			var valid atomic.Bool
			valid.Store(true)
			var atWrites, diagWrites, releases atomic.Int32
			ctx := context.Background()
			opCtx, cancelOp := context.WithCancel(ctx)
			defer cancelOp()
			h := diagFixture(t, func(_ uintptr, req uintptr, arg unsafe.Pointer) (uintptr, error) {
				switch req {
				case releaseRequest:
					if *(*uint32)(arg) == diagnosticInterface {
						releases.Add(1)
					}
				case bulkRequest():
					x := (*bulkTransfer)(arg)
					if x.Endpoint == 0x0b {
						diagWrites.Add(1)
						if loss {
							valid.Store(false)
							return uintptr(x.Length), nil
						}
						cancelOp()
						return uintptr(x.Length - 1), nil
					}
					if x.Endpoint == 0x0a {
						atWrites.Add(1)
						return uintptr(x.Length), nil
					}
					t.Errorf("unexpected endpoint: %#x", x.Endpoint)
				}
				return 0, nil
			})
			var g gateway.MediaGuard
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			fence, err := mediafence.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer fence.Close()
			backend := &lifecycleFixture{parent: h}
			m, err := g.OpenFenced(ctx, valid.Load, fence, func(context.Context) (gateway.ManagedMedia, error) {
				d, err := h.claimDiagnosticScoped(fakeDiagSelection, valid.Load)
				if err != nil {
					return nil, err
				}
				backend.child = d
				return backend, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			err = m.Inject(opCtx, nil)
			cause := error(io.ErrShortWrite)
			if loss {
				cause = ErrDiagnosticAuthority
			}
			if !errors.Is(err, ErrUnknownOutcome) || !errors.Is(err, cause) {
				t.Fatal(err)
			}
			if err = m.Close(); !errors.Is(err, gateway.ErrMediaRecovery) || !errors.Is(err, ErrUnknownOutcome) {
				t.Fatal(err)
			}
			if diagWrites.Load() != 1 || releases.Load() != 1 || backend.restored.Load() != 0 || backend.aborted.Load() != 1 {
				t.Fatal("uncertain media was replayed or restored")
			}
			valid.Store(true)
			if _, err = h.claimDiagnosticScoped(fakeDiagSelection, valid.Load); !errors.Is(err, ErrUnknownOutcome) {
				t.Fatal("retired enumeration allowed another diagnostic claim", err)
			}
			if err = fence.Arm(); !errors.Is(err, mediafence.ErrRecoveryRequired) {
				t.Fatal("durable marker was cleared", err)
			}
			if n, err := h.WriteContext(ctx, []byte{1}); err != nil || n != 1 || atWrites.Load() != 1 {
				t.Fatal("AT affected by diagnostic fault", n, err)
			}
		})
	}
}
