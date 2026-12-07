package gateway

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/emiago/diago/media"
)

func TestAudioFormatAndChannelSelection(t *testing.T) {
	if DiagnosticCapture.SampleRate != 16000 || DiagnosticCapture.Bits != 16 || DiagnosticCapture.SamplesPerFrame != 320 || DiagnosticInject.SampleRate != 4000 || DiagnosticInject.SamplesPerFrame != 80 {
		t.Fatal("wrong format")
	}
	src := make([]int16, 640)
	for i := 0; i < 320; i++ {
		src[2*i] = int16(i)
		src[2*i+1] = int16(-i)
	}
	dst := make([]int16, 320)
	if SelectCaptureChannel(dst, src, 1) != nil || dst[123] != -123 {
		t.Fatal("channel extraction")
	}
	if SelectCaptureChannel(dst, src, -1) == nil {
		t.Fatal("automatic channel selection")
	}
}
func TestPCMUCodec(t *testing.T) {
	in := make([]byte, 320)
	for i := 0; i < 160; i++ {
		binary.LittleEndian.PutUint16(in[2*i:], uint16(int16((i-80)*200)))
	}
	enc := make([]byte, 160)
	out := make([]byte, 320)
	if err := EncodePCMU(enc, in); err != nil {
		t.Fatal(err)
	}
	if err := DecodePCMU(out, enc); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 160; i++ {
		x := int(int16(binary.LittleEndian.Uint16(in[2*i:])))
		y := int(int16(binary.LittleEndian.Uint16(out[2*i:])))
		if x-y > 600 || y-x > 600 {
			t.Fatalf("sample %d: %d -> %d", i, x, y)
		}
	}
	if EncodePCMU(enc[:159], in) == nil || DecodePCMU(out, enc[:159]) == nil {
		t.Fatal("accepted truncated frame")
	}
}
func TestOnlyPCMU(t *testing.T) {
	if !supportedPCMU(media.CodecAudioUlaw) {
		t.Fatal("PCMU rejected")
	}
	if supportedPCMU(media.CodecAudioAlaw) {
		t.Fatal("PCMA accepted")
	}
	c := media.CodecAudioUlaw
	c.SampleDur = 30 * time.Millisecond
	if supportedPCMU(c) {
		t.Fatal("invalid packet duration accepted")
	}
	if _, e := NewNegotiatedPCMU(nil); e == nil {
		t.Fatal("nil accepted")
	}
}
func BenchmarkPCMUEncodeDecode(b *testing.B) {
	pcm, encoded, decoded := make([]byte, 320), make([]byte, 160), make([]byte, 320)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := EncodePCMU(encoded, pcm); err != nil {
			b.Fatal(err)
		}
		if err := DecodePCMU(decoded, encoded); err != nil {
			b.Fatal(err)
		}
	}
}
