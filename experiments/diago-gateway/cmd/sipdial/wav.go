package main

import (
	"encoding/binary"
	"errors"
	"io"
)

const wavFrameBytes = 320 // 20 ms of 8 kHz, signed 16-bit mono PCM

// openVoiceWAV validates the RIFF and chunk boundaries before any SIP call.
func openVoiceWAV(r interface {
	io.ReadSeeker
	io.ReaderAt
}) (*io.SectionReader, error) {
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var header [12]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	end := int64(le.Uint32(header[4:8])) + 8
	if string(header[:4]) != "RIFF" || string(header[8:]) != "WAVE" || end < 12 || end > size {
		return nil, errors.New("invalid RIFF/WAVE header or size")
	}
	var fmtSeen bool
	for pos := int64(12); end-pos >= 8; {
		var chunk [8]byte
		if _, err := io.ReadFull(r, chunk[:]); err != nil {
			return nil, err
		}
		length := int64(le.Uint32(chunk[4:]))
		start := pos + 8
		next := start + length + length%2
		if next > end {
			return nil, errors.New("truncated WAV chunk")
		}
		switch string(chunk[:4]) {
		case "fmt ":
			var format [16]byte
			if fmtSeen || length < int64(len(format)) {
				return nil, errors.New("invalid WAV format chunk")
			}
			if _, err := io.ReadFull(r, format[:]); err != nil {
				return nil, err
			}
			if le.Uint16(format[0:2]) != 1 || le.Uint16(format[2:4]) != 1 ||
				le.Uint32(format[4:8]) != 8000 || le.Uint32(format[8:12]) != 16000 ||
				le.Uint16(format[12:14]) != 2 || le.Uint16(format[14:16]) != 16 {
				return nil, errors.New("WAV must be 8 kHz mono signed 16-bit PCM")
			}
			fmtSeen = true
		case "data":
			if !fmtSeen || length == 0 || length%2 != 0 {
				return nil, errors.New("invalid WAV sample data")
			}
			// Limit reads to the samples, including when metadata follows data.
			return io.NewSectionReader(r, start, length), nil
		}
		if _, err := r.Seek(next, io.SeekStart); err != nil {
			return nil, err
		}
		pos = next
	}
	return nil, errors.New("WAV data chunk missing")
}

// nextVoiceFrame pads the last partial frame and supplies silence after EOF.
func nextVoiceFrame(r *io.SectionReader, pcm *[wavFrameBytes]byte) error {
	clear(pcm[:])
	pos, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	want := min(int64(len(pcm)), r.Size()-pos)
	if want == 0 {
		return nil
	}
	_, err = io.ReadFull(r, pcm[:want])
	return err
}
