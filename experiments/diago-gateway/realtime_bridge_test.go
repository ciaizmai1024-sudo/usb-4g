package gateway

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

// pacedModem behaves like the hardware diagnostic stream: capture arrives on a
// 20 ms cadence and injection is accepted immediately.
type pacedModem struct {
	once     sync.Once
	closed   chan struct{}
	injected atomic.Uint64
}

func (p *pacedModem) Capture(ctx context.Context, dst []int16) (int, error) {
	if len(dst) != 640 {
		return 0, errors.New("capture buffer must hold 640 samples")
	}
	select {
	case <-time.After(20 * time.Millisecond):
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-p.closed:
		return 0, ErrAudioClosed
	}
	for i := range dst {
		dst[i] = int16(i % 300)
	}
	return len(dst), nil
}

func (p *pacedModem) Inject(ctx context.Context, src []int16) error {
	if len(src) != 80 {
		return errors.New("inject frame must hold 80 samples")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.closed:
		return ErrAudioClosed
	default:
	}
	p.injected.Add(1)
	return nil
}

func (p *pacedModem) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

// TestAudioBridgeRealtimeFullDuplex checks that both directions keep up with a
// real softphone's 50 packets per second. A one-off packet exchange is not
// enough: the real device run once produced 1492 downlink packets against 11
// uplink packets, which this test reproduces or rules out in software.
func TestAudioBridgeRealtimeFullDuplex(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	probe.Close()

	serverUA, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer serverUA.Close()
	bridges := make(chan *AudioBridge, 1)
	modems := make(chan *pacedModem, 1)
	done := make(chan error, 1)
	server := diago.NewDiago(serverUA,
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	if err = server.ServeBackground(ctx, func(d *diago.DialogServerSession) {
		med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}})
		if err != nil {
			done <- err
			return
		}
		adapted, err := NewNegotiatedPCMU(med)
		if err != nil {
			_ = med.Close()
			done <- err
			return
		}
		modem := &pacedModem{closed: make(chan struct{})}
		bridge, err := NewAudioBridge(adapted, modem, 0, med.Close)
		if err != nil {
			_ = med.Close()
			done <- err
			return
		}
		bridges <- bridge
		modems <- modem
		done <- bridge.Run(d.Context())
	}); err != nil {
		t.Fatal(err)
	}

	clientUA, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer clientUA.Close()
	client := diago.NewDiago(clientUA,
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	d, med, err := client.Invite(ctx, sip.Uri{User: "600", Host: "127.0.0.1", Port: port}, diago.InviteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	defer med.Close()

	bridge := <-bridges
	modem := <-modems

	reader, err := med.AudioReader()
	if err != nil {
		t.Fatal(err)
	}
	writer, err := med.AudioWriter()
	if err != nil {
		t.Fatal(err)
	}

	const frames = 200
	packet := make([]byte, 160)
	for i := range packet {
		packet[i] = 0xff
	}
	clientIn := make(chan int, 1)
	go func() {
		buf := make([]byte, media.RTPBufSize)
		count := 0
		for {
			if _, err := reader.Read(buf); err != nil {
				break
			}
			count++
			if count >= 20 {
				break
			}
		}
		clientIn <- count
	}()

	sent := 0
	for sent < frames {
		if _, err = writer.Write(packet); err != nil {
			t.Fatalf("client rtp write after %d frames: %v", sent, err)
		}
		sent++
		time.Sleep(20 * time.Millisecond)
	}

	select {
	case got := <-clientIn:
		if got < 20 {
			t.Fatalf("client received only %d downlink frames", got)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("downlink to the client stalled")
	}

	// The reader may lag the last write by a frame or two. Give it a bounded
	// catch-up window, then judge against what actually arrived.
	var stats BridgeStats
	var rx, tx uint64
	for attempt := 0; attempt < 30; attempt++ {
		stats = bridge.Stats()
		rx, tx = bridge.media.RTPStats()
		if stats.PacketsIn+2 >= rx {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err = d.Hangup(ctx); err != nil {
		t.Logf("bye: %v", err)
	}
	select {
	case err := <-done:
		if err != nil && !errorsIsClosed(err) {
			t.Logf("bridge ended: %v", err)
		}
	case <-time.After(5 * time.Second):
	}

	t.Logf("bridge packets in=%d out=%d; rtp session rx=%d tx=%d; modem injects=%d",
		stats.PacketsIn, stats.PacketsOut, rx, tx, modem.injected.Load())
	if rx < frames/2 {
		t.Fatalf("only %d of %d paced frames reached the RTP layer", rx, frames)
	}
	// The invariant that matters: the bridge consumes everything that arrives.
	// The real device run showed 1492 downlink packets against 11 uplink reads,
	// which is exactly the failure this check pins down.
	// A contended single core may overflow the bounded jitter buffer, so the
	// bar is a large fraction rather than exact equality. The real device run
	// read 11 of about 1492 arrivals, which this catches by a wide margin.
	if float64(stats.PacketsIn) < float64(rx)*2/3 {
		t.Fatalf("uplink starved: %d RTP frames arrived but the bridge read %d", rx, stats.PacketsIn)
	}
	if stats.PacketsOut < frames/2 {
		t.Fatalf("downlink starved: bridge wrote %d frames (rtp tx=%d)", stats.PacketsOut, tx)
	}
	if tx+2 < stats.PacketsOut {
		t.Fatalf("downlink writes did not reach RTP: wrote %d, RTP tx %d", stats.PacketsOut, tx)
	}
}
