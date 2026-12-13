package voice

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
	"time"
)

// NewSimulatedDiagnostic returns a synthetic transport that models only the
// fixed RAM words this package touches. It is for offline tests of callers; it
// is not evidence about real firmware.
func NewSimulatedDiagnostic() *SimulatedDiagnostic { return newSimulatedDiagnostic() }

type simulatedDiagnostic struct {
	mu          sync.Mutex
	memory      map[uint32]uint32
	input       chan []byte
	seq         uint16
	closed      bool
	dirtyAtBind bool
	published   chan uint32
	dropWrites  int
	writeCount  int
	wrongValue  bool
}

func newSimulatedDiagnostic() *simulatedDiagnostic {
	f := &simulatedDiagnostic{memory: map[uint32]uint32{halRate: 8000, halTest + 0x34: 1, halTest + 0x38: 1}, input: make(chan []byte, 1024), published: make(chan uint32, 32)}
	f.input <- f.record(65535, 0, append([]byte("0x00004aed"), 0))
	return f
}
func (f *simulatedDiagnostic) record(typ, sub uint16, p []byte) []byte {
	b := make([]byte, 16+len(p))
	binary.LittleEndian.PutUint32(b, uint32(len(b)))
	binary.LittleEndian.PutUint16(b[6:], f.seq)
	f.seq++
	binary.LittleEndian.PutUint16(b[8:], typ)
	binary.LittleEndian.PutUint16(b[10:], sub)
	copy(b[16:], p)
	return b
}
func (f *simulatedDiagnostic) WriteContext(ctx context.Context, b []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := f.write(b); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (f *simulatedDiagnostic) write(b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return io.ErrClosedPipe
	}
	cmd := binary.LittleEndian.Uint32(b[8:])
	p := b[16:]
	var sub uint16
	var a, v uint32
	switch cmd {
	case 666:
		a = binary.LittleEndian.Uint32(p)
		v = f.memory[a]
		sub = 9320
	case 668:
		f.writeCount++
		a = binary.LittleEndian.Uint32(p)
		v = binary.LittleEndian.Uint32(p[4:])
		f.memory[a] = v
		sub = 9322
		if a == halBridge {
			select {
			case f.published <- v:
			default:
			}
		}
	case 532:
		f.memory[halTest+0x38]++
		if f.memory[halBridge] == 0 {
			f.memory[halBridge] = 0x7e100000
			for i := uint32(0); i < 320; i += 4 {
				f.memory[0x7e100000+i] = 0xfeedface
			}
		}
		if f.memory[halTest+0x38]%2 == 0 {
			f.memory[hal] = 256
		} else {
			f.memory[hal] = 0
		}
	case 530:
		f.memory[halTest+0x34]++
		if f.memory[halTest+0x34]%2 == 0 {
			for i := uint32(0); i < 320; i += 4 {
				if f.memory[f.memory[halBridge]+i] != 0 {
					f.dirtyAtBind = true
				}
			}
			f.memory[hal+0x4c] = 1
			f.memory[hal] = 256
		} else {
			f.memory[hal+0x4c] = 0
			f.memory[hal] = 0
		}
	default:
		return fmt.Errorf("unexpected native command %d", cmd)
	}
	if sub != 0 {
		p := make([]byte, 8)
		binary.LittleEndian.PutUint32(p, a)
		binary.LittleEndian.PutUint32(p[4:], v)
		if cmd == 668 && f.dropWrites > 0 {
			_ = f.record(42, sub, p)
			f.dropWrites--
			return nil
		}
		if cmd == 668 && f.wrongValue {
			wrong := append([]byte(nil), p...)
			binary.LittleEndian.PutUint32(wrong[4:], v+1)
			f.input <- f.record(42, sub, wrong)
		}
		f.input <- f.record(42, sub, p)
	}
	return nil
}
func (f *simulatedDiagnostic) ReadContext(ctx context.Context, b []byte) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case p := <-f.input:
		return copy(b, p), nil
	case <-time.After(time.Millisecond):
		return 0, nil
	}
}
func (f *simulatedDiagnostic) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}
func (f *simulatedDiagnostic) value(a uint32) uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.memory[a]
}

// SimulatedDiagnostic exposes counters for offline lifecycle tests.
type SimulatedDiagnostic = simulatedDiagnostic

// Word returns a modeled RAM word.
func (f *simulatedDiagnostic) Word(a uint32) uint32 { return f.value(a) }

// Writes returns the number of modeled RAM write commands received.
func (f *simulatedDiagnostic) Writes() int { f.mu.Lock(); defer f.mu.Unlock(); return f.writeCount }

// IsClosed reports whether the host transport was released.
func (f *simulatedDiagnostic) IsClosed() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.closed }
