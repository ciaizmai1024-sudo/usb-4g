// SPDX-License-Identifier: AGPL-3.0-or-later
package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeDiag struct {
	mu       sync.Mutex
	data     chan []byte
	closed   bool
	seq      uint64
	written  []byte
	closeErr error
}

func (f *fakeDiag) Read(ctx context.Context, b []byte) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case x := <-f.data:
		return copy(b, x), nil
	}
}
func (f *fakeDiag) Enqueue(seq uint64, b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return errors.New("closed")
	}
	f.seq = seq
	f.written = append([]byte(nil), b...)
	return nil
}
func (f *fakeDiag) Err() error { return nil }
func (f *fakeDiag) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return f.closeErr
}
func record() []byte {
	p := make([]byte, 3216)
	binary.LittleEndian.PutUint32(p, 3216)
	binary.LittleEndian.PutUint16(p[8:], 0x19)
	binary.LittleEndian.PutUint16(p[10:], 0xa6c)
	binary.LittleEndian.PutUint32(p[12:], 1000)
	for i := 0; i < 320; i++ {
		binary.LittleEndian.PutUint16(p[16+i*2:], uint16(i))
		binary.LittleEndian.PutUint16(p[16+640+i*2:], uint16(1000+i))
	}
	return p
}
func TestDiagAudioFrameAndInject(t *testing.T) {
	f := &fakeDiag{data: make(chan []byte, 1)}
	d := newDiagAudio(f)
	f.data <- record()
	dst := make([]int16, 640)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	n, e := d.Capture(ctx, dst)
	if e != nil || n != 640 || dst[246] != 123 || dst[247] != 1123 {
		t.Fatal(n, e, dst[246:248])
	}
	samples := make([]int16, 80)
	samples[0] = -1234
	if e = d.Inject(ctx, samples); e != nil {
		t.Fatal(e)
	}
	if int16(binary.LittleEndian.Uint16(f.written)) != -1234 {
		t.Fatal("bad byte order")
	}
	if e = d.Close(); e != nil {
		t.Fatal(e)
	}
	if d.Inject(ctx, samples) == nil {
		t.Fatal("write after close")
	}
}
func TestDiagAudioCloseCancelsCapture(t *testing.T) {
	f := &fakeDiag{data: make(chan []byte), closeErr: errors.New("USB lost")}
	d := newDiagAudio(f)
	done := make(chan error, 1)
	go func() { _, e := d.Capture(context.Background(), make([]int16, 640)); done <- e }()
	time.Sleep(10 * time.Millisecond)
	if d.Close() == nil {
		t.Fatal("lost cleanup error")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("capture stuck")
	}
	if d.Close() == nil {
		t.Fatal("close not repeatable")
	}
}
func TestDiagAudioCancellationDiscardsPendingAndSequenceDoesNotWrap(t *testing.T) {
	f := &fakeDiag{data: make(chan []byte)}
	d := newDiagAudio(f)
	d.pending = make([]int16, 640)
	d.stop()
	if n, e := d.Capture(context.Background(), make([]int16, 640)); e == nil || n != 0 {
		t.Fatal("returned pending audio after stop", n, e)
	}
	if e := d.Close(); e != nil {
		t.Fatal(e)
	}
	// New stream solely for sequence exhaustion; no real device involved.
	f = &fakeDiag{data: make(chan []byte)}
	d = newDiagAudio(f)
	d.seq = ^uint64(0)
	frame := make([]int16, 80)
	if e := d.Inject(context.Background(), frame); e != nil {
		t.Fatal(e)
	}
	if e := d.Inject(context.Background(), frame); e == nil {
		t.Fatal("sequence wrapped")
	}
	if e := d.Close(); e != nil {
		t.Fatal(e)
	}
}
func TestRealOpenRequiresExplicitPermit(t *testing.T) {
	if _, e := OpenVerifiedAudio(context.Background(), "", nil, AudioPermit{}); e == nil {
		t.Fatal("opened without authorization")
	}
}
