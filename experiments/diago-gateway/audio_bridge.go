package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/emiago/diago/media"
)

// AudioBridge connects an already-negotiated Diago payload stream to an
// already-open ModemAudio. It does not place calls, negotiate SIP, or open
// hardware. Both stream close and ModemAudio.Close must unblock blocking IO.
// The Diago RTP writer supplies its own pacing: do not add another ticker.
// The caller must configure/validate a bounded jitter buffer on DialogMedia.
type AudioBridge struct {
	media                 *NegotiatedPCMU
	modem                 ModemAudio
	channel               int
	closeMedia            func() error
	up, down              *decimator
	packetsIn, packetsOut atomic.Uint64
	once                  sync.Once
	errMu                 sync.Mutex
	result                error
}
type BridgeStats struct{ PacketsIn, PacketsOut uint64 }

func NewAudioBridge(m *NegotiatedPCMU, d ModemAudio, channel int, closeMedia func() error) (*AudioBridge, error) {
	if m == nil || m.Reader == nil || m.Writer == nil || d == nil || closeMedia == nil || channel < 0 || channel > 1 {
		return nil, errors.New("invalid media, modem, channel or close callback")
	}
	return &AudioBridge{media: m, modem: d, channel: channel, closeMedia: closeMedia, up: newDecimator(8000), down: newDecimator(16000)}, nil
}
func (b *AudioBridge) Stats() BridgeStats {
	return BridgeStats{b.packetsIn.Load(), b.packetsOut.Load()}
}
func (b *AudioBridge) setErr(e error) {
	if e == nil {
		return
	}
	b.errMu.Lock()
	b.result = errors.Join(b.result, e)
	b.errMu.Unlock()
}
func (b *AudioBridge) failure() error { b.errMu.Lock(); defer b.errMu.Unlock(); return b.result }

// Run is single-use. On either direction ending, it cancels and closes both
// devices, waits for the other goroutine and reports restoration errors.
func (b *AudioBridge) Run(ctx context.Context) error {
	started := false
	b.once.Do(func() { started = true })
	if !started {
		return errors.New("audio bridge already used")
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, 2)
	go func() { errs <- b.uplink(run) }()
	go func() { errs <- b.downlink(run) }()
	remaining := 2
	select {
	case first := <-errs:
		b.setErr(first)
		remaining--
	case <-ctx.Done():
		b.setErr(ctx.Err())
	}
	cancel()
	// Initiate both closes concurrently: a slow diagnostic restoration must
	// not prevent RTP cleanup, and vice versa. Both callbacks must be bounded
	// and unblock their respective I/O before returning.
	cleanup := make(chan error, 2)
	go func() { cleanup <- b.closeMedia() }()
	go func() { cleanup <- b.modem.Close() }()
	for i := 0; i < 2; i++ {
		b.setErr(<-cleanup)
	}
	for i := 0; i < remaining; i++ {
		b.setErr(<-errs)
	}
	// A pre-cancelled context can race both I/O goroutines returning nil and
	// otherwise hide the caller's cancellation cause behind cleanup errors.
	if err := ctx.Err(); err != nil {
		b.setErr(err)
	}
	return b.failure()
}
func (b *AudioBridge) uplink(ctx context.Context) error {
	packet := make([]byte, media.RTPBufSize)
	var pcm [320]byte
	var samples [160]int16
	var inject [80]int16
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		n, err := b.media.Reader.Read(packet)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("RTP read: %w", err)
		}
		if n != 160 {
			return errors.New("unsupported PCMU packet size")
		}
		b.packetsIn.Add(1)
		if err = DecodePCMU(pcm[:], packet[:n]); err != nil {
			return err
		}
		for i := range samples {
			samples[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
		}
		if !b.up.process(inject[:], samples[:]) {
			return errors.New("invalid uplink conversion")
		}
		if err = b.modem.Inject(ctx, inject[:]); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("modem inject: %w", err)
		}
	}
}
func (b *AudioBridge) downlink(ctx context.Context) error {
	var stereo [640]int16
	var mono [320]int16
	var samples [160]int16
	var pcm [320]byte
	var packet [160]byte
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		n, err := b.modem.Capture(ctx, stereo[:])
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("modem capture: %w", err)
		}
		if n != 640 {
			return errors.New("invalid modem capture frame")
		}
		if err = SelectCaptureChannel(mono[:], stereo[:], b.channel); err != nil {
			return err
		}
		if !b.down.process(samples[:], mono[:]) {
			return errors.New("invalid downlink conversion")
		}
		for i, s := range samples {
			binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
		}
		if err = EncodePCMU(packet[:], pcm[:]); err != nil {
			return err
		}
		n, err = b.media.Writer.Write(packet[:])
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("RTP write: %w", err)
		}
		if n != len(packet) {
			return io.ErrShortWrite
		}
		b.packetsOut.Add(1)
	}
}
