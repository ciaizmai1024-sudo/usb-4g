// Package gateway is a non-deployable Diago migration experiment. It never
// dials, registers or starts a listener. OpenVerifiedAudio can write to a
// diagnostic device and must not be called without explicit authorization.
package gateway

import (
	"context"
	"errors"
	"time"
)

const FrameDuration = 20 * time.Millisecond

// PCMFormat documents a physical interface, not a claim of call audibility.
type PCMFormat struct {
	SampleRate, Bits, Channels, SamplesPerFrame int
	ByteOrder                                   string
}

var DiagnosticCapture = PCMFormat{16000, 16, 2, 320, "little"}
var DiagnosticInject = PCMFormat{4000, 16, 1, 80, "little"}

// ModemAudio frames are signed 16-bit PCM represented as int16; capture
// channels are interleaved. The hardware adapter is not verified. Methods
// must honor ctx; Close must unblock pending I/O and report uncertain restore.
// A production implementation needs exclusive diagnostic ownership, a verified
// firmware match, a valid active call and narrowly scoped runtime RAM writes.
type ModemAudio interface {
	Capture(context.Context, []int16) (int, error)
	Inject(context.Context, []int16) error
	Close() error
}

// SelectCaptureChannel requires an explicit channel. Channel direction has not
// yet been established; mixing channels can create echo or disclose local audio.
func SelectCaptureChannel(dst, src []int16, channel int) error {
	if channel < 0 || channel >= DiagnosticCapture.Channels {
		return errors.New("capture channel must be explicitly selected")
	}
	if len(src) != DiagnosticCapture.SamplesPerFrame*DiagnosticCapture.Channels || len(dst) != DiagnosticCapture.SamplesPerFrame {
		return errors.New("invalid capture frame length")
	}
	for i := range dst {
		dst[i] = src[i*DiagnosticCapture.Channels+channel]
	}
	return nil
}
