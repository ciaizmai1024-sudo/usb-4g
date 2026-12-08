package gateway

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type channelMedia struct {
	in     chan []byte
	out    chan []byte
	closed chan struct{}
	once   sync.Once
}

func (m *channelMedia) Read(p []byte) (int, error) {
	select {
	case <-m.closed:
		return 0, io.EOF
	case x := <-m.in:
		return copy(p, x), nil
	}
}
func (m *channelMedia) Write(p []byte) (int, error) {
	x := append([]byte(nil), p...)
	select {
	case <-m.closed:
		return 0, io.EOF
	case m.out <- x:
		return len(x), nil
	}
}
func (m *channelMedia) Close() error { m.once.Do(func() { close(m.closed) }); return nil }

type channelModem struct {
	capture  chan []int16
	inject   chan []int16
	closed   chan struct{}
	once     sync.Once
	closeErr error
}

func (m *channelModem) Capture(ctx context.Context, p []int16) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-m.closed:
		return 0, io.EOF
	case x := <-m.capture:
		return copy(p, x), nil
	}
}
func (m *channelModem) Inject(ctx context.Context, p []int16) error {
	x := append([]int16(nil), p...)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.closed:
		return io.EOF
	case m.inject <- x:
		return nil
	}
}
func (m *channelModem) Close() error { m.once.Do(func() { close(m.closed) }); return m.closeErr }
func TestAudioBridgeDuplexAndCancel(t *testing.T) {
	media := &channelMedia{in: make(chan []byte, 1), out: make(chan []byte, 1), closed: make(chan struct{})}
	modem := &channelModem{capture: make(chan []int16, 1), inject: make(chan []int16, 1), closed: make(chan struct{})}
	b, e := NewAudioBridge(&NegotiatedPCMU{Reader: media, Writer: media}, modem, 1, media.Close)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	media.in <- make([]byte, 160)
	modem.capture <- make([]int16, 640)
	select {
	case x := <-modem.inject:
		if len(x) != 80 {
			t.Fatal(len(x))
		}
	case <-time.After(time.Second):
		t.Fatal("uplink stalled")
	}
	select {
	case x := <-media.out:
		if len(x) != 160 {
			t.Fatal(len(x))
		}
	case <-time.After(time.Second):
		t.Fatal("downlink stalled")
	}
	cancel()
	select {
	case e := <-done:
		if !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel stalled")
	}
	stats := b.Stats()
	if stats.PacketsIn != 1 || stats.PacketsOut != 1 {
		t.Fatal(stats)
	}
	if b.Run(context.Background()) == nil {
		t.Fatal("reused")
	}
}
func TestAudioBridgeLongDuplexBoundedFake(t *testing.T) {
	media := &channelMedia{in: make(chan []byte, 4), out: make(chan []byte, 4), closed: make(chan struct{})}
	modem := &channelModem{capture: make(chan []int16, 4), inject: make(chan []int16, 4), closed: make(chan struct{})}
	b, e := NewAudioBridge(&NegotiatedPCMU{Reader: media, Writer: media}, modem, 0, media.Close)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	const frames = 500
	for i := 0; i < frames; i++ {
		packet := make([]byte, 160)
		for j := range packet {
			packet[j] = byte(i + j)
		}
		stereo := make([]int16, 640)
		for j := range stereo {
			stereo[j] = int16(i + j)
		}
		select {
		case media.in <- packet:
		case <-ctx.Done():
			t.Fatal("uplink enqueue timeout")
		}
		select {
		case modem.capture <- stereo:
		case <-ctx.Done():
			t.Fatal("downlink enqueue timeout")
		}
		select {
		case frame := <-modem.inject:
			if len(frame) != 80 {
				t.Fatal("uplink frame size")
			}
		case <-ctx.Done():
			t.Fatal("uplink timeout")
		}
		select {
		case frame := <-media.out:
			if len(frame) != 160 {
				t.Fatal("downlink frame size")
			}
		case <-ctx.Done():
			t.Fatal("downlink timeout")
		}
	}
	cancel()
	select {
	case e = <-done:
		if !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("cleanup timeout")
	}
	if s := b.Stats(); s.PacketsIn != frames || s.PacketsOut != frames {
		t.Fatal(s)
	}
}
func TestAudioBridgeRejectsMalformedInputAndRestores(t *testing.T) {
	for _, bad := range []string{"pcmu", "pcm"} {
		t.Run(bad, func(t *testing.T) {
			media := &channelMedia{in: make(chan []byte, 1), out: make(chan []byte, 1), closed: make(chan struct{})}
			modem := &channelModem{capture: make(chan []int16, 1), inject: make(chan []int16, 1), closed: make(chan struct{})}
			b, e := NewAudioBridge(&NegotiatedPCMU{Reader: media, Writer: media}, modem, 0, media.Close)
			if e != nil {
				t.Fatal(e)
			}
			done := make(chan error, 1)
			go func() { done <- b.Run(context.Background()) }()
			if bad == "pcmu" {
				media.in <- make([]byte, 159)
			} else {
				modem.capture <- make([]int16, 639)
			}
			select {
			case e = <-done:
				if e == nil {
					t.Fatal("malformed audio accepted")
				}
			case <-time.After(time.Second):
				t.Fatal("bridge did not stop")
			}
			select {
			case <-media.closed:
			default:
				t.Error("media left open")
			}
			select {
			case <-modem.closed:
			default:
				t.Error("modem left open")
			}
		})
	}
}
func TestAudioBridgeCleanupError(t *testing.T) {
	media := &channelMedia{in: make(chan []byte, 1), out: make(chan []byte, 1), closed: make(chan struct{})}
	restoreErr := errors.New("restore failed")
	modem := &channelModem{capture: make(chan []int16), inject: make(chan []int16), closed: make(chan struct{}), closeErr: restoreErr}
	b, _ := NewAudioBridge(&NegotiatedPCMU{Reader: media, Writer: media}, modem, 0, media.Close)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e := b.Run(ctx); e == nil || !errors.Is(e, context.Canceled) || !errors.Is(e, restoreErr) {
		t.Fatal(e)
	}
}
