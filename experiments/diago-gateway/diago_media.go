package gateway

import (
	"errors"
	"io"
	"strings"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/audio"
	"github.com/emiago/diago/media"
)

// NegotiatedPCMU adapts v0.42.2's returned DialogMedia, not a legacy
// dialog-owned media accessor. AudioReader/AudioWriter carry encoded G.711;
// decoding and encoding are explicit. The caller owns and closes DialogMedia.
type NegotiatedPCMU struct {
	Reader io.Reader
	Writer io.Writer
}

func NewNegotiatedPCMU(m *diago.DialogMedia) (*NegotiatedPCMU, error) {
	if m == nil {
		return nil, errors.New("nil DialogMedia")
	}
	var rp, wp diago.MediaProps
	// Explicit bounded jitter: do not rely on upstream defaults (which vary
	// across versions). Loss is currently handled by the modem stream's
	// timed silence when no input frame is queued.
	r, err := m.AudioReader(diago.WithAudioReaderJitterBuffer(media.RTPJitterBufferOptions{DelayPackets: 3, MaxPackets: 10}), diago.WithAudioReaderMediaProps(&rp))
	if err != nil {
		return nil, err
	}
	w, err := m.AudioWriter(diago.WithAudioWriterMediaProps(&wp))
	if err != nil {
		return nil, err
	}
	if !supportedPCMU(rp.Codec) || !supportedPCMU(wp.Codec) {
		return nil, errors.New("only 20ms mono PCMU is supported")
	}
	if r == nil || w == nil {
		return nil, errors.New("media stream unavailable")
	}
	return &NegotiatedPCMU{Reader: r, Writer: w}, nil
}
func supportedPCMU(c media.Codec) bool {
	return strings.EqualFold(c.Name, "pcmu") && c.SampleRate == 8000 && c.NumChannels == 1 && c.SampleDur == 20*time.Millisecond && c.PayloadType == 0 && c.PayloadTypeRecv() == 0
}

// EncodePCMU and DecodePCMU use Diago's actual PCM16LE codec implementation.
// Exact frame lengths avoid accidental truncation or variable timing.
func EncodePCMU(dst, pcm16le []byte) error {
	if len(dst) != 160 || len(pcm16le) != 320 {
		return errors.New("expected one 20ms PCMU frame")
	}
	n, e := audio.EncodeUlawTo(dst, pcm16le)
	if e != nil {
		return e
	}
	if n != len(dst) {
		return io.ErrShortWrite
	}
	return nil
}
func DecodePCMU(dst, encoded []byte) error {
	if len(dst) != 320 || len(encoded) != 160 {
		return errors.New("expected one 20ms PCMU frame")
	}
	n, e := audio.DecodeUlawTo(dst, encoded)
	if e != nil {
		return e
	}
	if n != len(dst) {
		return io.ErrShortWrite
	}
	return nil
}
