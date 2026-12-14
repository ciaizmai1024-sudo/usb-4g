// SPDX-License-Identifier: AGPL-3.0-or-later
// This adapter links to the AGPL-licensed smspub voice package; see
// internal/smspubvoice/UPSTREAM.md. It is not integrated into a gateway.
package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	voice "example.com/usb4g/diago-gateway/internal/smspubvoice"
)

var ErrAudioClosed = errors.New("modem audio closed")

// verifiedStream matches smspub Duplex. Its Read returns raw diagnostic bytes,
// not PCM. Enqueue copies at most ten frames, and Close restores runtime state.
type verifiedStream interface {
	Read(context.Context, []byte) (int, error)
	Enqueue(uint64, []byte) error
	Err() error
	Close() error
}
type diagAudio struct {
	stream              verifiedStream
	decoder             voice.Decoder
	extractor           voice.Extractor
	raw                 [65536]byte
	captureMu, injectMu sync.Mutex
	pending             []int16
	pendingSizes        []int
	seq                 uint64
	seqExhausted        bool
	lifecycle           sync.Mutex
	closed              bool
	done                chan struct{}
	stop                context.CancelFunc
	run                 context.Context
	closeOnce           sync.Once
	closeErr            error
}

// AudioPermit is deliberately explicit. Callers MUST additionally guarantee a
// broker-issued lease on the same active call and diagnostic device. These flags
// are not a security boundary and this constructor is not wired into any service.
type AudioPermit struct{ RuntimeRAMWritesAccepted, ActiveCallConfirmed bool }

// OpenVerifiedAudio writes diagnostic management and runtime RAM commands. The
// exclusive AT owner must provide the narrow, serialized fixed-address query;
// this adapter never opens AT. The upstream API lacks context-aware ATQuery, so
// query MUST enforce its own bounded timeout. No operation is safe across a USB
// loss; Close reports failed restoration. No production integration exists yet.
func OpenVerifiedAudio(ctx context.Context, atDevice string, query func(string) (string, error), permit AudioPermit) (ModemAudio, error) {
	if !permit.RuntimeRAMWritesAccepted || !permit.ActiveCallConfirmed || atDevice == "" || query == nil {
		return nil, errors.New("explicit audio and active-call authorization required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before, err := voice.Resolve(atDevice)
	if err != nil {
		return nil, fmt.Errorf("resolve diagnostic USB generation: %w", err)
	}
	stream, err := voice.OpenDuplex(ctx, atDevice, query)
	if err != nil {
		return nil, err
	}
	after, err := voice.Resolve(atDevice)
	if err != nil || before != after {
		// Lost identity is not permission to issue any restore writes.
		return nil, errors.Join(ErrMediaAuthority, ErrMediaRecovery, err, stream.Abort())
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, stream.Close())
	}
	d := newDiagAudio(stream)
	go func() {
		select {
		case <-ctx.Done():
			d.stop()
		case <-d.done:
		}
	}()
	return d, nil
}
func newDiagAudio(stream verifiedStream) *diagAudio {
	ctx, cancel := context.WithCancel(context.Background())
	return &diagAudio{stream: stream, extractor: voice.Extractor{Channel: "stereo"}, done: make(chan struct{}), run: ctx, stop: cancel}
}

// Capture returns exactly one 20ms, 16kHz interleaved stereo frame. A single
// capture consumer is supported. When no PCM is present, the underlying read
// blocks/polls; context or Close terminates the operation. Incomplete records
// remain in the bounded upstream decoder, never in an unbounded PCM queue.
func (d *diagAudio) Capture(ctx context.Context, dst []int16) (int, error) {
	if len(dst) != 640 {
		return 0, errors.New("capture buffer must hold 640 interleaved samples")
	}
	d.captureMu.Lock()
	defer d.captureMu.Unlock()
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(d.run, cancel)
	defer stop()
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if err := d.run.Err(); err != nil {
			return 0, err
		}
		if err := readCtx.Err(); err != nil {
			return 0, err
		}
		select {
		case <-d.done:
			return 0, ErrAudioClosed
		default:
		}
		nextSize := 640
		if len(d.pendingSizes) > 0 {
			nextSize = d.pendingSizes[0]
		}
		if len(d.pending) >= nextSize {
			copy(dst, d.pending[:nextSize])
			d.pending = d.pending[nextSize:]
			if len(d.pendingSizes) > 0 {
				d.pendingSizes = d.pendingSizes[1:]
			}
			return nextSize, nil
		}
		n, err := d.stream.Read(readCtx, d.raw[:])
		if err != nil {
			return 0, err
		}
		if n < 0 || n > len(d.raw) {
			return 0, errors.New("invalid diagnostic read size")
		}
		if n == 0 {
			// Upstream normally blocks up to 200ms. Protect against a
			// pathological stream returning immediately without data.
			timer := time.NewTimer(10 * time.Millisecond)
			select {
			case <-readCtx.Done():
				timer.Stop()
				return 0, readCtx.Err()
			case <-timer.C:
			}
			continue
		}
		for _, record := range d.decoder.Feed(d.raw[:n]) {
			b := d.extractor.PCM(record)
			if len(b) == 0 {
				continue
			}
			if len(b) != 1280 && len(b) != 640 {
				return 0, errors.New("invalid diagnostic PCM frame")
			}
			samples := len(b) / 2
			if len(d.pending)+samples > 640*16 {
				return 0, errors.New("capture queue overflow")
			}
			for i := 0; i < len(b); i += 2 {
				d.pending = append(d.pending, int16(binary.LittleEndian.Uint16(b[i:])))
			}
			d.pendingSizes = append(d.pendingSizes, samples)
		}
	}
}
func (d *diagAudio) Inject(ctx context.Context, src []int16) error {
	if len(src) != 80 {
		return errors.New("inject frame must contain 80 mono samples")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.injectMu.Lock()
	defer d.injectMu.Unlock()
	d.lifecycle.Lock()
	defer d.lifecycle.Unlock()
	if d.closed {
		return ErrAudioClosed
	}
	if err := d.run.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.stream.Err(); err != nil {
		return err
	}
	if d.seqExhausted {
		return errors.New("diagnostic uplink sequence exhausted")
	}
	var b [160]byte
	for i, s := range src {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(s))
	}
	if err := d.stream.Enqueue(d.seq, b[:]); err != nil {
		return err
	}
	if d.seq == ^uint64(0) {
		d.seqExhausted = true
	} else {
		d.seq++
	}
	return nil
}
func (d *diagAudio) Close() error {
	d.closeOnce.Do(func() {
		d.lifecycle.Lock()
		d.closed = true
		close(d.done)
		d.stop()
		d.lifecycle.Unlock()
		// Wait for the capture reader to exit before upstream closes its transport.
		d.captureMu.Lock()
		defer d.captureMu.Unlock()
		d.closeErr = d.stream.Close()
	})
	if d.closeErr != nil {
		return fmt.Errorf("diagnostic audio restoration unconfirmed: %w", d.closeErr)
	}
	return nil
}

var _ ModemAudio = (*diagAudio)(nil)
