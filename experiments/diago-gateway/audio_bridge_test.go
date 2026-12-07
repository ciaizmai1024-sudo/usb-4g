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
func TestAudioBridgeCleanupError(t *testing.T) {
	media := &channelMedia{in: make(chan []byte, 1), out: make(chan []byte, 1), closed: make(chan struct{})}
	modem := &channelModem{capture: make(chan []int16), inject: make(chan []int16), closed: make(chan struct{}), closeErr: errors.New("restore failed")}
	b, _ := NewAudioBridge(&NegotiatedPCMU{Reader: media, Writer: media}, modem, 0, media.Close)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e := b.Run(ctx); e == nil || !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
