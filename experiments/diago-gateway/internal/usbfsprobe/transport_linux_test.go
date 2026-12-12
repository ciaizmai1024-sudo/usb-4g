//go:build linux

package usbfsprobe

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"example.com/usb4g/diago-gateway/internal/atcore"
	"golang.org/x/sys/unix"
)

var _ atcore.Transport = (*USBFSTransport)(nil)

func fakeTransport(t *testing.T, backend ioctlFunc) *USBFSTransport {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "fake-usbfs")
	if err != nil {
		t.Fatal(err)
	}
	h := newTransport(f, backend, 2, 0x81, 0x0a, 512)
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("file left open: %v", err)
		}
	})
	return h
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not return")
		var zero T
		return zero
	}
}

func TestParallelBulkAndCloseDrainsBothDirections(t *testing.T) {
	in, out := make(chan struct{}), make(chan struct{})
	released := make(chan struct{})
	permitIN, permitOUT := make(chan struct{}), make(chan struct{})
	var releases atomic.Int32
	h := fakeTransport(t, func(fd, req uintptr, arg unsafe.Pointer) (uintptr, error) {
		if req == releaseRequest {
			if releases.Add(1) == 1 {
				close(released)
			}
			return 0, nil
		}
		x := (*bulkTransfer)(arg)
		if x.Endpoint == 0x81 {
			close(in)
			<-permitIN
		} else {
			close(out)
			<-permitOUT
		}
		var st unix.Stat_t
		if err := unix.Fstat(int(fd), &st); err != nil {
			t.Errorf("fd closed during ioctl: %v", err)
		}
		if x.Endpoint == 0x81 {
			return 0, unix.ETIMEDOUT
		}
		return uintptr(x.Length), nil
	})
	var inOnce, outOnce sync.Once
	allowIn := func() { inOnce.Do(func() { close(permitIN) }) }
	allowOut := func() { outOnce.Do(func() { close(permitOUT) }) }
	defer allowIn()
	defer allowOut()

	rd, wr := make(chan error, 1), make(chan error, 1)
	go func() { _, err := h.ReadContext(context.Background(), make([]byte, 8)); rd <- err }()
	receive(t, in)
	go func() { _, err := h.WriteContext(context.Background(), []byte("AT\r")); wr <- err }()
	receive(t, out) // Must enter the OUT ioctl before IN returns.

	queued := make(chan error, 2)
	go func() { _, err := h.ReadContext(context.Background(), make([]byte, 8)); queued <- err }()
	go func() { _, err := h.WriteContext(context.Background(), []byte("AT\r")); queued <- err }()
	closed := make(chan error, 2)
	go func() { closed <- h.Close() }()
	go func() { closed <- h.Close() }()
	receive(t, h.stopped)
	for i := 0; i < 2; i++ {
		if err := receive(t, queued); !errors.Is(err, ErrClosed) || errors.Is(err, ErrUnknownOutcome) {
			t.Fatalf("queued operation: %v", err)
		}
	}
	allowIn()
	if err := receive(t, rd); !errors.Is(err, ErrClosed) {
		t.Fatalf("in-flight idle read: %v", err)
	}
	select {
	case <-released:
		t.Fatal("released before OUT ioctl returned")
	default:
	}
	allowOut()
	if err := receive(t, wr); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := receive(t, closed); err != nil {
			t.Fatal(err)
		}
	}
	if releases.Load() != 1 {
		t.Fatalf("releases=%d", releases.Load())
	}
}

func TestTransportContextAndFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name  string
		errno error
		want  error
	}{
		{"timeout", unix.ETIMEDOUT, ErrTimeout}, {"disconnect", unix.ENODEV, ErrDisconnected},
		{"stall", unix.EPIPE, ErrEndpointStall}, {"other", unix.EIO, ErrTransfer}, {"short", nil, io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			h := fakeTransport(t, func(_, req uintptr, arg unsafe.Pointer) (uintptr, error) {
				if req == releaseRequest {
					return 0, unix.ENODEV // Safe if the kernel has already dropped the claim.
				}
				calls++
				return 1, tc.errno
			})
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if n, err := h.WriteContext(ctx, []byte("AT\r")); n != 0 || !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnknownOutcome) || calls != 0 {
				t.Fatalf("cancel before ioctl: %d, %v (calls=%d)", n, err, calls)
			}
			n, err := h.WriteContext(context.Background(), []byte("AT\r"))
			if (tc.errno == nil && n != 1) || (tc.errno != nil && n != 0) || !errors.Is(err, tc.want) || !errors.Is(err, ErrUnknownOutcome) || !errors.Is(err, ErrTransfer) || calls != 1 {
				t.Fatalf("OUT result: %d, %v (calls=%d)", n, err, calls)
			}
			if tc.want == ErrDisconnected {
				if _, err := h.ReadContext(context.Background(), make([]byte, 1)); !errors.Is(err, ErrDisconnected) || calls != 1 {
					t.Fatalf("old session was reused: %v (calls=%d)", err, calls)
				}
			}
		})
	}
}

func TestCancelAndCloseIdleReadWithinKernelSliceBudget(t *testing.T) {
	for _, closeSession := range []bool{false, true} {
		entered := make(chan struct{}, 1)
		h := fakeTransport(t, func(_, req uintptr, arg unsafe.Pointer) (uintptr, error) {
			if req == releaseRequest {
				return 0, nil
			}
			x := (*bulkTransfer)(arg)
			select {
			case entered <- struct{}{}:
			default:
			}
			time.Sleep(time.Duration(x.Timeout) * time.Millisecond)
			return 0, unix.ETIMEDOUT
		})
		ctx, cancel := context.WithCancel(context.Background())
		readDone := make(chan error, 1)
		go func() { _, err := h.ReadContext(ctx, make([]byte, 1)); readDone <- err }()
		receive(t, entered)
		start := time.Now()
		want := error(context.Canceled)
		if closeSession {
			want = ErrClosed
			closed := make(chan error, 1)
			go func() { closed <- h.Close() }()
			if err := receive(t, closed); err != nil {
				t.Fatal(err)
			}
		} else {
			cancel()
		}
		if err := receive(t, readDone); !errors.Is(err, want) || time.Since(start) > 750*time.Millisecond {
			t.Errorf("idle read did not stop promptly: %v (%v)", err, time.Since(start))
		}
		cancel()
	}
}

func TestSameEndpointSerialization(t *testing.T) {
	const parallel = 24
	var reads, writes atomic.Int32
	var logMu sync.Mutex
	var outLog []byte
	h := fakeTransport(t, func(_, req uintptr, arg unsafe.Pointer) (uintptr, error) {
		if req == releaseRequest {
			return 0, nil
		}
		x := (*bulkTransfer)(arg)
		counter := &reads
		if x.Endpoint == 0x0a {
			counter = &writes
			logMu.Lock()
			outLog = append(outLog, *(*byte)(x.Data))
			logMu.Unlock()
		}
		if counter.Add(1) != 1 {
			t.Errorf("concurrent operations on endpoint 0x%x", x.Endpoint)
		}
		time.Sleep(100 * time.Microsecond)
		counter.Add(-1)
		return uintptr(x.Length), nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, parallel*2)
	for i := 0; i < parallel; i++ {
		go func(id byte) {
			p := make([]byte, 2*bulkLimit+1)
			for n := range p {
				p[n] = id
			}
			_, err := h.WriteContext(ctx, p)
			done <- err
		}(byte(i))
		go func() { _, err := h.ReadContext(ctx, make([]byte, 512)); done <- err }()
	}
	for i := 0; i < 2*parallel; i++ {
		if err := receive(t, done); err != nil {
			t.Fatal(err)
		}
	}
	if len(outLog) != parallel*3 {
		t.Fatal(outLog)
	}
	for i := 0; i < len(outLog); i += 3 {
		if outLog[i] != outLog[i+1] || outLog[i] != outLog[i+2] {
			t.Fatalf("interleaved write chunks: %v", outLog)
		}
	}
}

func TestReadPreservesFullPacketAcrossSmallBuffers(t *testing.T) {
	var reads int
	h := fakeTransport(t, func(_, req uintptr, arg unsafe.Pointer) (uintptr, error) {
		if req == releaseRequest {
			return 0, nil
		}
		reads++
		x := (*bulkTransfer)(arg)
		if x.Length != 512 || reads != 1 {
			return 0, unix.EIO
		}
		for i := range unsafe.Slice((*byte)(x.Data), int(x.Length)) {
			unsafe.Slice((*byte)(x.Data), int(x.Length))[i] = byte(i)
		}
		return uintptr(x.Length), nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for i := 0; i < 512; i++ {
		var b [1]byte
		if n, err := h.ReadContext(ctx, b[:]); n != 1 || err != nil || b[0] != byte(i) {
			t.Fatalf("read byte %d: %d, %v, %v", i, n, b, err)
		}
	}
	if reads != 1 {
		t.Fatalf("bulk reads=%d", reads)
	}
}

func TestConcurrentRegisterReadWriteCloseStress(t *testing.T) {
	for round := 0; round < 30; round++ {
		var active, releases atomic.Int32
		h := fakeTransport(t, func(fd, req uintptr, arg unsafe.Pointer) (uintptr, error) {
			if req == releaseRequest {
				if active.Load() != 0 || releases.Add(1) != 1 {
					t.Error("release overlapped active ioctl or ran twice")
				}
				return 0, nil
			}
			active.Add(1)
			defer active.Add(-1)
			var st unix.Stat_t
			if releases.Load() != 0 || unix.Fstat(int(fd), &st) != nil {
				t.Error("operation ran after release or fd close")
			}
			return uintptr((*bulkTransfer)(arg).Length), nil
		})
		const workers = 96
		start := make(chan struct{})
		done := make(chan struct{}, workers)
		for i := 0; i < workers; i++ {
			go func(i int) {
				<-start
				var err error
				switch i % 3 {
				case 0:
					_, err = h.ReadContext(context.Background(), make([]byte, 1))
				case 1:
					_, err = h.WriteContext(context.Background(), []byte("AT\r"))
				case 2:
					err = h.Close()
				}
				if err != nil && !errors.Is(err, ErrClosed) {
					t.Errorf("unexpected error: %v", err)
				}
				done <- struct{}{}
			}(i)
		}
		close(start)
		for i := 0; i < workers; i++ {
			receive(t, done)
		}
		if releases.Load() != 1 {
			t.Fatal("no release")
		}
		if _, err := h.file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("fd leak: %v", err)
		}
	}
}
