package gateway

import (
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"time"

	diago "github.com/emiago/diago"
	"github.com/emiago/diago/audio"
	"github.com/emiago/diago/media"
)

// NegotiatedPCMU adapts v0.42.2's returned DialogMedia, not a legacy
// dialog-owned media accessor. AudioReader/AudioWriter carry encoded G.711;
// decoding and encoding are explicit. The caller owns and closes DialogMedia.
type NegotiatedPCMU struct {
	Reader io.Reader
	Writer io.Writer
	// rx and tx count packets at the RTP session layer, before/after the audio
	// reader's jitter buffer. Comparing them with the bridge's own counters shows
	// whether a direction starves on the network or inside this process.
	rx, tx atomic.Uint64
}

// RTPStats reports session level packet counts.
func (n *NegotiatedPCMU) RTPStats() (rx, tx uint64) {
	if n == nil {
		return 0, 0
	}
	return n.rx.Load(), n.tx.Load()
}

func NewNegotiatedPCMU(m *diago.DialogMedia) (*NegotiatedPCMU, error) {
	return newNegotiatedPCMU(m, true)
}

// NewModemPCMU bypasses the fixed RTP playout window on the real modem audio
// path. The modem already paces and bounds its uplink queue, and a forward RTP
// sequence jump must not starve that queue behind another playout clock.
func NewModemPCMU(m *diago.DialogMedia) (*NegotiatedPCMU, error) {
	return newNegotiatedPCMU(m, false)
}

func newNegotiatedPCMU(m *diago.DialogMedia, reorder bool) (*NegotiatedPCMU, error) {
	if m == nil {
		return nil, errors.New("nil DialogMedia")
	}
	out := &NegotiatedPCMU{}
	var rp, wp diago.MediaProps
	var readerOptions []diago.AudioReaderOption
	if reorder {
		readerOptions = append(readerOptions, diago.WithAudioReaderJitterBuffer(media.RTPJitterBufferOptions{DelayPackets: 3, MaxPackets: 10}))
	}
	readerOptions = append(readerOptions, diago.WithAudioReaderMediaProps(&rp),
		diago.WithAudioReaderRTPStats(func(s media.RTPReadStats) { out.rx.Store(s.PacketsCount) }))
	r, err := m.AudioReader(readerOptions...)
	if err != nil {
		return nil, err
	}
	w, err := m.AudioWriter(diago.WithAudioWriterMediaProps(&wp),
		diago.WithAudioWriterRTPStats(func(s media.RTPWriteStats) { out.tx.Store(s.PacketsCount) }))
	if err != nil {
		return nil, err
	}
	if !supportedPCMU(rp.Codec) || !supportedPCMU(wp.Codec) {
		return nil, errors.New("only 20ms mono PCMU is supported")
	}
	if r == nil || w == nil {
		return nil, errors.New("media stream unavailable")
	}
	out.Reader, out.Writer = r, w
	return out, nil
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
