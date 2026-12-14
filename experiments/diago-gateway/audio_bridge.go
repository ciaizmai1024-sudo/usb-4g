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
	// Energy telemetry, not audio storage: the highest absolute sample seen in
	// each direction plus how many frames carried anything above a low voice
	// floor. It separates "no packets" from "packets that are digital silence"
	// without recording or logging speech.
	downPeak, upPeak       atomic.Int64
	downFrames, downSilent atomic.Uint64
	wideFrames             atomic.Uint64
	narrowFrames           atomic.Uint64
	downFills, downDrops   atomic.Uint64
	bufferedDownlink       bool
	upFrames, upSilent     atomic.Uint64
	injectErrors           atomic.Uint64
	injectFailureHook      func(error, uint64)
	once                   sync.Once
	errMu                  sync.Mutex
	result                 error
}

// silenceFrameFloor is deliberately low: it only distinguishes a bit-exact
// quiet stream from anything that resembles speech or tone.
const silenceFrameFloor = 120

// InjectMuteThreshold bounds consecutive injection failures before muting
// uplink instead of dropping an otherwise working call.
const InjectMuteThreshold = 5

type BridgeStats struct {
	PacketsIn, PacketsOut uint64
	DownPeak              int64
	DownFrames            uint64
	DownSilentFrames      uint64
	WideFrames            uint64
	NarrowFrames          uint64
	DownFillPackets       uint64
	DownDropPackets       uint64
	UpPeak                int64
	UpFrames              uint64
	UpSilentFrames        uint64
	InjectErrors          uint64
}

func observePeak(peak *atomic.Int64, frames, silent *atomic.Uint64, samples []int16) {
	var max int64
	for _, s := range samples {
		v := int64(s)
		if v < 0 {
			v = -v
		}
		if v > max {
			max = v
		}
	}
	frames.Add(1)
	if max < silenceFrameFloor {
		silent.Add(1)
	}
	for {
		old := peak.Load()
		if max <= old || peak.CompareAndSwap(old, max) {
			return
		}
	}
}

func NewAudioBridge(m *NegotiatedPCMU, d ModemAudio, channel int, closeMedia func() error) (*AudioBridge, error) {
	if m == nil || m.Reader == nil || m.Writer == nil || d == nil || closeMedia == nil || channel < 0 || channel > 1 {
		return nil, errors.New("invalid media, modem, channel or close callback")
	}
	return &AudioBridge{media: m, modem: d, channel: channel, closeMedia: closeMedia, up: newDecimator(8000), down: newDecimator(16000)}, nil
}
func (b *AudioBridge) Stats() BridgeStats {
	return BridgeStats{PacketsIn: b.packetsIn.Load(), PacketsOut: b.packetsOut.Load(),
		DownPeak: b.downPeak.Load(), DownFrames: b.downFrames.Load(), DownSilentFrames: b.downSilent.Load(),
		WideFrames: b.wideFrames.Load(), NarrowFrames: b.narrowFrames.Load(),
		DownFillPackets: b.downFills.Load(), DownDropPackets: b.downDrops.Load(),
		UpPeak: b.upPeak.Load(), UpFrames: b.upFrames.Load(), UpSilentFrames: b.upSilent.Load(),
		InjectErrors: b.injectErrors.Load()}
}

// SetBufferedDownlink separates bursty modem capture from the paced RTP writer.
// Enable only for a writer that supplies its own 20ms clock. Call before Run.
func (b *AudioBridge) SetBufferedDownlink(enabled bool) {
	b.bufferedDownlink = enabled
}

// SetInjectFailureHook receives every injection failure together with the
// running total. After InjectMuteThreshold consecutive errors, uplink mutes.
func (b *AudioBridge) SetInjectFailureHook(hook func(err error, total uint64)) {
	b.injectFailureHook = hook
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
	errs := make(chan error, 3)
	go func() { errs <- b.uplink(run) }()
	remaining := 2
	if b.bufferedDownlink {
		q := newDownlinkQueue()
		go func() {
			errs <- b.captureDownlink(run, func(frame downlinkFrame) error {
				if q.push(frame) {
					b.downDrops.Add(1)
				}
				return nil
			})
		}()
		go func() { errs <- b.playDownlink(run, q) }()
		remaining++
	} else {
		go func() {
			errs <- b.captureDownlink(run, func(frame downlinkFrame) error { return b.sendDownlink(run, frame) })
		}()
	}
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
	muted, consecutive := false, uint64(0)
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
		if !muted {
			observePeak(&b.upPeak, &b.upFrames, &b.upSilent, inject[:])
			if injectErr := b.modem.Inject(ctx, inject[:]); injectErr != nil {
				if ctx.Err() != nil {
					return nil
				}
				consecutive++
				total := b.injectErrors.Add(1)
				if b.injectFailureHook != nil {
					b.injectFailureHook(injectErr, total)
				}
				if consecutive >= InjectMuteThreshold {
					muted = true
				}
				continue
			}
			consecutive = 0
		}
	}
}

type downlinkFrame [160]int16

func (b *AudioBridge) captureDownlink(ctx context.Context, emit func(downlinkFrame) error) error {
	var stereo [640]int16
	var mono [320]int16
	var samples downlinkFrame
	wasNarrow := false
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
		switch n {
		case 640:
			b.wideFrames.Add(1)
			if wasNarrow {
				b.down = newDecimator(16000)
				wasNarrow = false
			}
			if err = SelectCaptureChannel(mono[:], stereo[:], b.channel); err != nil {
				return err
			}
			observePeak(&b.downPeak, &b.downFrames, &b.downSilent, mono[:])
			if !b.down.process(samples[:], mono[:]) {
				return errors.New("invalid downlink conversion")
			}
		case 320:
			// 8 kHz narrowband frame (1600-byte diagnostic record: 160 samples
			// per 20ms tap). Already at G.711 8 kHz rate — do not decimate 2:1.
			b.narrowFrames.Add(1)
			wasNarrow = true
			for i := range samples {
				samples[i] = stereo[i*2+b.channel]
			}
			observePeak(&b.downPeak, &b.downFrames, &b.downSilent, samples[:])
		default:
			return errors.New("invalid modem capture frame")
		}
		if err := emit(samples); err != nil {
			return err
		}
	}
}

func (b *AudioBridge) sendDownlink(ctx context.Context, samples downlinkFrame) error {
	var pcm [320]byte
	var packet [160]byte
	for i, s := range samples {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
	}
	if err := EncodePCMU(packet[:], pcm[:]); err != nil {
		return err
	}
	n, err := b.media.Writer.Write(packet[:])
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
	return nil
}
