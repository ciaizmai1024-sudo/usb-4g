package gateway

import (
	"bytes"
	"context"
	"io"
	"math"
	"testing"
	"time"
)

type gatedRTPWriter struct {
	*channelMedia
	tick chan struct{}
}

func (w gatedRTPWriter) Write(p []byte) (int, error) {
	n, err := w.channelMedia.Write(p)
	if err != nil {
		return n, err
	}
	select {
	case <-w.tick:
		return n, nil
	case <-w.closed:
		return n, io.ErrClosedPipe
	}
}

func TestBufferedDownlinkReadsUSBWhileRTPWriterIsBlocked(t *testing.T) {
	wire := &channelMedia{in: make(chan []byte), out: make(chan []byte), closed: make(chan struct{})}
	writer := gatedRTPWriter{wire, make(chan struct{})}
	source := &channelModem{capture: make(chan []int16), closed: make(chan struct{})}
	b, err := NewAudioBridge(&NegotiatedPCMU{Reader: wire, Writer: writer}, source, 0, wire.Close)
	if err != nil {
		t.Fatal(err)
	}
	b.SetBufferedDownlink(true)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	defer func() { cancel(); <-done }()
	push := func(value int16) {
		var frame [640]int16
		for i := range frame {
			frame[i] = value
		}
		select {
		case source.capture <- frame[:]:
		case <-ctx.Done():
			t.Fatal("USB capture blocked behind RTP writer")
		}
	}
	recv := func() []byte {
		select {
		case p := <-wire.out:
			return p
		case <-ctx.Done():
			t.Fatal("missing RTP packet")
			return nil
		}
	}
	tick := func() {
		select {
		case writer.tick <- struct{}{}:
		case <-ctx.Done():
			t.Fatal("writer missed clock tick")
		}
	}
	push(2000)
	first := recv()
	for range downlinkQueueFrames + 3 {
		push(4000)
	}
	wait := time.NewTicker(time.Millisecond)
	defer wait.Stop()
	for b.Stats().DownDropPackets != 3 {
		select {
		case <-wait.C:
		case <-ctx.Done():
			t.Fatalf("bounded buffer drops = %d, want 3", b.Stats().DownDropPackets)
		}
	}
	for range downlinkQueueFrames {
		tick()
		p := recv()
		if bytes.Equal(p, first) || p[len(p)-1] == 0xff {
			t.Fatal("buffered audio was replaced with replay or silence")
		}
	}
	tick()
	fade := recv()
	if fade[0] == 0xff || fade[159] != 0xff {
		t.Fatal("first underflow did not fade to silence")
	}
	tick()
	if !bytes.Equal(recv(), bytes.Repeat([]byte{0xff}, 160)) {
		t.Fatal("continued underflow was not silence")
	}
	if got := b.Stats().DownFillPackets; got != 1 {
		t.Fatalf("completed underflow packets = %d, want 1", got)
	}
}

func TestDownlinkResamplingPreservesPitchAndVoiceBandwidth(t *testing.T) {
	for _, tc := range []struct {
		hz       float64
		min, max float64
	}{{1000, 6500, 7500}, {2800, 6500, 7500}, {5200, 0, 100}} {
		d := newDecimator(16000)
		var input [320]int16
		var out [160]int16
		for i := range input {
			input[i] = int16(math.Round(10000 * math.Sin(2*math.Pi*tc.hz*float64(i)/16000)))
		}
		d.process(out[:], input[:])
		d.process(out[:], input[:])
		var power, re, im float64
		for i, s := range out {
			x := float64(s)
			theta := 2 * math.Pi * tc.hz * float64(i) / 8000
			power += x * x
			re += x * math.Cos(theta)
			im += x * math.Sin(theta)
		}
		rms := math.Sqrt(power / 160)
		if rms < tc.min || rms > tc.max {
			t.Fatalf("%.0fHz -> RMS %.1f, want %.1f..%.1f", tc.hz, rms, tc.min, tc.max)
		}
		if tc.min != 0 && math.Hypot(re, im)/80 < 1.39*rms {
			t.Fatalf("%.0fHz tone changed frequency", tc.hz)
		}
	}
}
