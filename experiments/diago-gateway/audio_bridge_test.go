package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync"
	"sync/atomic"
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

// The energy telemetry must separate "no packets" from "packets that are
// digital silence", because that distinction decides whether the fault is in
// the modem audio path or in the RTP path.
func TestAudioBridgeEnergyTelemetry(t *testing.T) {
	m := &channelMedia{in: make(chan []byte, 4), out: make(chan []byte, 4), closed: make(chan struct{})}
	modem := &channelModem{capture: make(chan []int16, 4), inject: make(chan []int16, 4), closed: make(chan struct{})}
	b, e := NewAudioBridge(&NegotiatedPCMU{Reader: m, Writer: m}, modem, 0, m.Close)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()

	// A silent frame in each direction.
	silentPacket := make([]byte, 160)
	for i := range silentPacket {
		silentPacket[i] = 0xff // PCMU zero sample
	}
	select {
	case m.in <- silentPacket:
	case <-ctx.Done():
		t.Fatal("uplink enqueue timeout")
	}
	select {
	case <-modem.inject:
	case <-ctx.Done():
		t.Fatal("uplink timeout")
	}
	select {
	case modem.capture <- make([]int16, 640):
	case <-ctx.Done():
		t.Fatal("downlink enqueue timeout")
	}
	select {
	case <-m.out:
	case <-ctx.Done():
		t.Fatal("downlink timeout")
	}
	if s := b.Stats(); s.UpPeak != 0 || s.UpSilentFrames != 1 || s.DownPeak != 0 || s.DownSilentFrames != 1 {
		t.Fatalf("silent frames not classified: %+v", s)
	}

	// A loud frame in each direction.
	// A 400 Hz tone, not a Nyquist-alternating square: the uplink path decimates
	// 8 kHz to 4 kHz, and a Nyquist signal would decimate away to nothing.
	pcm := make([]byte, 320)
	for i := 0; i < 160; i++ {
		sample := int16(9000 * math.Sin(2*math.Pi*400*float64(i)/8000))
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(sample))
	}
	loudPacket := make([]byte, 160)
	if err := EncodePCMU(loudPacket, pcm); err != nil {
		t.Fatal(err)
	}
	select {
	case m.in <- loudPacket:
	case <-ctx.Done():
		t.Fatal("loud uplink enqueue timeout")
	}
	select {
	case frame := <-modem.inject:
		if len(frame) != 80 {
			t.Fatal("uplink frame size")
		}
	case <-ctx.Done():
		t.Fatal("loud uplink timeout")
	}
	loudCapture := make([]int16, 640)
	for i := range loudCapture {
		loudCapture[i] = 5000
	}
	select {
	case modem.capture <- loudCapture:
	case <-ctx.Done():
		t.Fatal("loud downlink enqueue timeout")
	}
	select {
	case <-m.out:
	case <-ctx.Done():
		t.Fatal("loud downlink timeout")
	}
	s := b.Stats()
	if s.UpFrames != 2 || s.DownFrames != 2 {
		t.Fatalf("frame counts: %+v", s)
	}
	if s.UpSilentFrames != 1 || s.DownSilentFrames != 1 {
		t.Fatalf("loud frames classified as silent: %+v", s)
	}
	if s.UpPeak < 4000 || s.DownPeak < 4000 {
		t.Fatalf("peaks not tracked: %+v", s)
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
}

type failingInjectModem struct {
	*channelModem
	mu       sync.Mutex
	attempts uint64
}

func (m *failingInjectModem) Inject(context.Context, []int16) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts++
	return errors.New("diagnostic write timed out")
}

func (m *failingInjectModem) attemptsSeen() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.attempts
}

func TestAudioBridgeKeepsCallAliveAfterInjectFailures(t *testing.T) {
	wire := &channelMedia{in: make(chan []byte, 24), out: make(chan []byte, 24), closed: make(chan struct{})}
	inner := &channelModem{capture: make(chan []int16, 24), inject: make(chan []int16, 1), closed: make(chan struct{})}
	modem := &failingInjectModem{channelModem: inner}
	for range 20 {
		wire.in <- make([]byte, 160)
	}
	b, err := NewAudioBridge(&NegotiatedPCMU{Reader: wire, Writer: wire}, modem, 0, wire.Close)
	if err != nil {
		t.Fatal(err)
	}
	var hooks atomic.Uint64
	muted := make(chan struct{})
	b.SetInjectFailureHook(func(_ error, total uint64) {
		hooks.Add(1)
		if total == InjectMuteThreshold {
			close(muted)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	select {
	case <-muted:
	case <-time.After(3 * time.Second):
		t.Fatalf("injection failure threshold not reached: attempts=%d", modem.attemptsSeen())
	}
	// Only now send downlink frames: the assertion must exercise media
	// after the uplink mute, not depend on scheduling between two goroutines.
	for range 20 {
		inner.capture <- make([]int16, 640)
	}
	deadline := time.After(3 * time.Second)
	for i := 0; i < 20; i++ {
		select {
		case <-wire.out:
		case <-deadline:
			t.Fatalf("only %d packets delivered, inject attempts %d", i, modem.attemptsSeen())
		}
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("bridge ended with %v", err)
	}
	if got := modem.attemptsSeen(); got != InjectMuteThreshold {
		t.Fatalf("inject attempts = %d, want %d", got, InjectMuteThreshold)
	}
	if got := b.Stats().InjectErrors; got != InjectMuteThreshold || hooks.Load() != InjectMuteThreshold {
		t.Fatalf("stats = %+v hooks = %d", b.Stats(), hooks.Load())
	}
}

func TestAudioBridgePassesNarrowband8kHzWithoutDoublePitchDecimation(t *testing.T) {
	wire := &channelMedia{in: make(chan []byte, 4), out: make(chan []byte, 4), closed: make(chan struct{})}
	modem := &channelModem{capture: make(chan []int16, 4), inject: make(chan []int16, 4), closed: make(chan struct{})}
	b, err := NewAudioBridge(&NegotiatedPCMU{Reader: wire, Writer: wire}, modem, 0, wire.Close)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	defer func() { cancel(); <-done }()

	// 160 interleaved stereo pairs (320 samples) representing one 20ms 8kHz narrowband frame.
	narrow := make([]int16, 320)
	for i := 0; i < 160; i++ {
		narrow[2*i] = int16(math.Round(8000 * math.Sin(2*math.Pi*1000*float64(i)/8000)))
		narrow[2*i+1] = 0
	}
	modem.capture <- narrow
	var pkt []byte
	select {
	case pkt = <-wire.out:
	case <-time.After(time.Second):
		t.Fatal("narrowband downlink timeout")
	}
	var pcm [320]byte
	if err := DecodePCMU(pcm[:], pkt); err != nil {
		t.Fatal(err)
	}
	var re1k, im1k, re2k, im2k float64
	for i := 0; i < 160; i++ {
		s := float64(int16(binary.LittleEndian.Uint16(pcm[2*i:])))
		t1 := 2 * math.Pi * 1000 * float64(i) / 8000
		t2 := 2 * math.Pi * 2000 * float64(i) / 8000
		re1k += s * math.Cos(t1)
		im1k += s * math.Sin(t1)
		re2k += s * math.Cos(t2)
		im2k += s * math.Sin(t2)
	}
	mag1k := math.Hypot(re1k, im1k) / 80
	mag2k := math.Hypot(re2k, im2k) / 80
	if mag1k < 7000 || mag2k > 300 {
		t.Fatalf("narrowband 1kHz tone distorted: mag1k=%.1f mag2k=%.1f", mag1k, mag2k)
	}
	if s := b.Stats(); s.NarrowFrames != 1 || s.WideFrames != 0 {
		t.Fatalf("stats = %+v", s)
	}
}
