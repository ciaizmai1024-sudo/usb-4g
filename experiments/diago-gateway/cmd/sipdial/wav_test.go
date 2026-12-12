package main

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func testWAV(samples []byte, sampleRate uint32) []byte {
	var chunks bytes.Buffer
	chunk := func(name string, data []byte) {
		chunks.WriteString(name)
		_ = binary.Write(&chunks, binary.LittleEndian, uint32(len(data)))
		chunks.Write(data)
		if len(data)%2 != 0 {
			chunks.WriteByte(0)
		}
	}
	fmt := []byte{1, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2, 0, 16, 0}
	binary.LittleEndian.PutUint32(fmt[4:8], sampleRate)
	binary.LittleEndian.PutUint32(fmt[8:12], sampleRate*2)
	chunk("JUNK", []byte{1})
	chunk("fmt ", fmt)
	chunk("data", samples)
	chunk("JUNK", []byte{5, 6})
	var file bytes.Buffer
	file.WriteString("RIFF")
	_ = binary.Write(&file, binary.LittleEndian, uint32(4+chunks.Len()))
	file.WriteString("WAVE")
	file.Write(chunks.Bytes())
	return file.Bytes()
}

func TestWAVFramesPadThenSilence(t *testing.T) {
	data := bytes.Repeat([]byte{0x11}, wavFrameBytes+2)
	wav, err := openVoiceWAV(bytes.NewReader(testWAV(data, 8000)))
	if err != nil {
		t.Fatal(err)
	}
	var pcm [wavFrameBytes]byte
	if err := nextVoiceFrame(wav, &pcm); err != nil || !bytes.Equal(pcm[:], data[:wavFrameBytes]) {
		t.Fatalf("first frame mismatch: %v", err)
	}
	want := [wavFrameBytes]byte{0x11, 0x11}
	if err := nextVoiceFrame(wav, &pcm); err != nil || pcm != want {
		t.Fatalf("partial frame mismatch: %v", err)
	}
	if err := nextVoiceFrame(wav, &pcm); err != nil || pcm != [wavFrameBytes]byte{} {
		t.Fatalf("expected silence: %v", err)
	}
}

func TestWAVRejectsInvalidInput(t *testing.T) {
	valid := testWAV([]byte{1, 2}, 8000)
	for name, data := range map[string][]byte{
		"short": valid[:8], "truncated": valid[:len(valid)-1],
		"sample rate":    testWAV([]byte{1, 2}, 16000),
		"partial sample": testWAV([]byte{1}, 8000), "empty data": testWAV(nil, 8000),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := openVoiceWAV(bytes.NewReader(data)); err == nil {
				t.Fatal("accepted invalid WAV")
			}
		})
	}
}
