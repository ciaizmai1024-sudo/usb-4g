package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// This adapter is deliberately pinned to the board firmware whose command table
// and HAL buffers were checked on hardware. None of these addresses are portable.
const (
	UplinkRate       = 4000
	UplinkFrameBytes = 160 // mono s16le, 20 ms
	hal              = uint32(0x7e40645c)
	halTest          = hal + 0x80
	halRate          = halTest + 0x1c
	halBridge        = halTest + 0x20
)

type ATQuery func(string) (string, error)

func VerifyUplink(query ATQuery) error {
	version, err := query("AT+CGMR")
	if err != nil {
		return err
	}
	if strings.TrimSpace(version) != "ML307A-DSLN-MTSH1S00" {
		return errors.New("当前固件尚未验证麦克风发送")
	}
	identity := map[uint32]uint32{
		0x802b06a8: 0x802ee5b4, 0x802ee5b4: 0x30307830, 0x802ee5b8: 0x61343030, 0x802ee5bc: 0x6465,
		0x802b06ac: 0, 0x802b06b0: 908,
		0x8030f2b8: halTest, 0x8030ea0c: hal, 0x8030f2d4: 0x7e438070,
	}
	for id, addr := range map[uint32]uint32{530: 0x8030f1cb, 532: 0x8030f355, 666: 0x80062063, 668: 0x800620ad} {
		identity[0x802b06b4+id*4] = addr
	}
	for address, expected := range identity {
		reply, err := query(fmt.Sprintf("AT*REGRW=r,%08X", address))
		if err != nil {
			return err
		}
		var a, v uint32
		if n, _ := fmt.Sscanf(strings.TrimSpace(reply), "*REGRW: %x, %x", &a, &v); n != 2 || a != address || v != expected {
			return fmt.Errorf("模组音频固件校验不匹配：%08x", address)
		}
	}
	return nil
}

// diagnosticTransport carries bytes only. Opening a device, protocol startup,
// and permission to change firmware runtime state are separate concerns.
type DiagnosticTransport interface {
	ReadContext(context.Context, []byte) (int, error)
	WriteContext(context.Context, []byte) (int, error)
	Close() error
}

var _ DiagnosticTransport = (*Stream)(nil)

var ErrScopedAuthority = errors.New("scoped diagnostic session lost authority")

type uncertainProtocol struct{ cause error }

func (e uncertainProtocol) Error() string {
	return "diagnostic command outcome unknown: " + e.cause.Error()
}
func (e uncertainProtocol) Unwrap() error               { return e.cause }
func (e uncertainProtocol) UncertainMediaOutcome() bool { return true }

type nativeReply struct {
	typ, sub uint16
	address  uint32
	value    *uint32
	result   chan Record
}

// Duplex shares a single diagnostic owner between PCM reception and bounded
// writes to the inactive audio buffer. It never writes flash or program code.
type Duplex struct {
	transport        DiagnosticTransport
	authority        func() bool // scoped path only; immutable after constructor
	pumpCancel       context.CancelFunc
	pumpDone         chan struct{}
	raw              chan []byte
	tail             []byte
	commandMu        sync.Mutex
	pendingMu        sync.Mutex
	pending          *nativeReply
	errorMu          sync.Mutex
	failure          error
	stopWriter       context.CancelFunc
	writerDone       chan struct{}
	queueMu          sync.Mutex
	queue            [][]byte
	sequence         uint64
	haveSequence     bool
	ending           bool
	base, published  uint32
	originalRate     uint32
	touched, started bool
	closed           sync.Once
	closeError       error
}

func OpenDuplex(ctx context.Context, atDevice string, query ATQuery) (*Duplex, error) {
	before, err := Resolve(atDevice)
	if err != nil {
		return nil, err
	}
	if err := VerifyUplink(query); err != nil {
		return nil, err
	}
	stream, err := Open(atDevice)
	if err != nil {
		return nil, err
	}
	if after, e := Resolve(atDevice); e != nil || after != before {
		stream.Close()
		return nil, errors.New("USB 设备已变化，请重新开启麦克风")
	}
	d := newDuplex(stream)
	if err = d.start(ctx); err != nil {
		cleanup := d.Close()
		return nil, errors.Join(err, cleanup)
	}
	d.startWriter(ctx)
	return d, nil
}

// StartScopedDuplex does not discover devices, perform AT or confer authority.
// The caller must have verified firmware, armed a durable fence and supplied a
// transport bound to the same live lease. If startup partially succeeds, the
// returned handle must be aborted; the constructor never attempts restoration.
func StartScopedDuplex(ctx context.Context, transport DiagnosticTransport, valid func() bool) (*Duplex, error) {
	if ctx == nil || transport == nil || valid == nil {
		return nil, ErrScopedAuthority
	}
	d := newDuplex(transport)
	d.authority = valid
	if err := d.start(ctx); err != nil {
		return d, err
	}
	d.startWriter(ctx)
	return d, nil
}

func (d *Duplex) startWriter(ctx context.Context) {
	writerCtx, cancel := context.WithCancel(ctx)
	d.stopWriter = cancel
	d.writerDone = make(chan struct{})
	go d.writeFrames(writerCtx)
}

func newDuplex(t DiagnosticTransport) *Duplex {
	ctx, cancel := context.WithCancel(context.Background())
	d := &Duplex{transport: t, pumpCancel: cancel, pumpDone: make(chan struct{}), raw: make(chan []byte, 16)}
	go d.pump(ctx)
	return d
}
func (d *Duplex) setError(err error) {
	d.errorMu.Lock()
	if d.failure == nil {
		d.failure = err
	}
	d.errorMu.Unlock()
}
func (d *Duplex) Err() error { d.errorMu.Lock(); defer d.errorMu.Unlock(); return d.failure }
func (d *Duplex) pump(ctx context.Context) {
	defer close(d.pumpDone)
	defer close(d.raw)
	buf := make([]byte, 65536)
	decoder := Decoder{NativeReplies: true}
	for ctx.Err() == nil {
		n, err := d.transport.ReadContext(ctx, buf)
		if err != nil {
			if ctx.Err() == nil {
				d.setError(err)
			}
			return
		}
		if n == 0 {
			continue
		}
		for _, r := range decoder.Feed(buf[:n]) {
			d.pendingMu.Lock()
			p := d.pending
			if p != nil && r.Type == p.typ && r.Sub == p.sub && len(r.Payload) == 8 && binary.LittleEndian.Uint32(r.Payload) == p.address &&
				(p.value == nil || binary.LittleEndian.Uint32(r.Payload[4:]) == *p.value) {
				select {
				case p.result <- r:
				default:
				}
				d.pending = nil
			}
			d.pendingMu.Unlock()
		}
		b := append([]byte(nil), buf[:n]...)
		// Audio may drop when the browser stalls; acknowledgements must keep flowing
		// so we can stop the player and restore its settings.
		select {
		case d.raw <- b:
		default:
		}
	}
}
func (d *Duplex) native(ctx context.Context, id uint32, params []byte, sub uint16, address uint32) (result Record, err error) {
	d.commandMu.Lock()
	defer d.commandMu.Unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if d.authority != nil {
		if !d.authority() {
			return Record{}, ErrScopedAuthority
		}
		if err := d.Err(); err != nil {
			return Record{}, err
		}
	}
	dispatched := false
	defer func() {
		if d.authority == nil || !dispatched {
			return
		}
		if err == nil && !d.authority() {
			err = ErrScopedAuthority
		}
		if err != nil {
			err = uncertainProtocol{err}
			// A deliberately stopped bounded RAM write is idempotent and is
			// rewritten and read back by restoration. Toggles stay fatal.
			if !(id == 668 && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))) {
				d.setError(err)
			}
		}
	}()
	p := &nativeReply{typ: 42, sub: sub, address: address, result: make(chan Record, 1)}
	if id == 668 && len(params) == 8 {
		v := binary.LittleEndian.Uint32(params[4:])
		p.value = &v
	}
	d.pendingMu.Lock()
	d.pending = p
	d.pendingMu.Unlock()
	defer func() {
		d.pendingMu.Lock()
		if d.pending == p {
			d.pending = nil
		}
		d.pendingMu.Unlock()
	}()
	packet := make([]byte, 16+len(params))
	binary.LittleEndian.PutUint32(packet, uint32(len(packet)))
	packet[4] = 1
	binary.LittleEndian.PutUint32(packet[8:], id)
	copy(packet[16:], params)
	// Only bounded RAM writes are idempotent. Never repeat the state toggles
	// (530/532). Keep the same waiter across retries, matching both address and
	// value so a delayed acknowledgement of an earlier frame cannot complete it.
	attempts, wait := 1, 600*time.Millisecond
	if id == 668 {
		attempts, wait = 3, 200*time.Millisecond
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return Record{}, err
		}
		if d.authority != nil && !d.authority() {
			return Record{}, ErrScopedAuthority
		}
		dispatched = true
		n, err := d.transport.WriteContext(ctx, packet)
		if err != nil {
			return Record{}, err
		}
		if n != len(packet) {
			return Record{}, io.ErrShortWrite
		}
		if sub == 0 {
			return Record{}, nil
		}
		timer := time.NewTimer(wait)
		select {
		case r := <-p.result:
			timer.Stop()
			return r, nil
		case <-ctx.Done():
			timer.Stop()
			return Record{}, ctx.Err()
		case <-d.pumpDone:
			timer.Stop()
			return Record{}, io.ErrUnexpectedEOF
		case <-timer.C:
		}
	}
	return Record{}, fmt.Errorf("USB 音频应答超时 (command=%d address=%08x attempts=%d)", id, address, attempts)
}
func (d *Duplex) readWord(ctx context.Context, address uint32) (uint32, error) {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, address)
	r, err := d.native(ctx, 666, b, 9320, address)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(r.Payload[4:]), nil
}
func (d *Duplex) writeWord(ctx context.Context, address, value uint32) error {
	// Explicitly scoped runtime audio fields, or the first two frames of the
	// 3840-byte allocation returned by the verified native testBufferInit.
	allowed := address == halRate || address == hal+0x50 || address == halBridge
	if d.base != 0 && address >= d.base && address < d.base+2*UplinkFrameBytes && address%4 == 0 {
		allowed = true
	}
	if !allowed {
		return errors.New("拒绝写入音频缓冲以外的地址")
	}
	if address == halRate && value != UplinkRate && value != d.originalRate {
		return errors.New("无效音频采样率")
	}
	if address == hal+0x50 && value > 1 {
		return errors.New("无效音频路由")
	}
	if address == halBridge && (d.base == 0 || (value != d.base && value != d.base+UplinkFrameBytes)) {
		return errors.New("无效音频缓冲指针")
	}
	b := make([]byte, 8)
	binary.LittleEndian.PutUint32(b, address)
	binary.LittleEndian.PutUint32(b[4:], value)
	r, err := d.native(ctx, 668, b, 9322, address)
	if err == nil && binary.LittleEndian.Uint32(r.Payload[4:]) != value {
		err = errors.New("音频缓冲写入校验失败")
	}
	return err
}
func (d *Duplex) toggle(ctx context.Context, id uint32) error {
	_, err := d.native(ctx, id, nil, 0, 0)
	if err != nil {
		return err
	}
	// These wrappers have no reply carrying a request identifier. Give the
	// receiver time to consume this short packet before the completion read.
	select {
	case <-ctx.Done():
		if d.authority != nil {
			err := uncertainProtocol{ctx.Err()}
			d.setError(err)
			return err
		}
		return ctx.Err()
	case <-time.After(5 * time.Millisecond):
		return nil
	}
}
func (d *Duplex) start(ctx context.Context) error {
	for _, a := range []uint32{hal, hal + 0x4c, hal + 0x50} {
		v, e := d.readWord(ctx, a)
		if e != nil {
			return e
		}
		if v != 0 {
			return errors.New("模组已有音频任务，请先停止")
		}
	}
	for _, a := range []uint32{halTest + 0x34, halTest + 0x38} {
		v, e := d.readWord(ctx, a)
		if e != nil {
			return e
		}
		if v%2 != 1 {
			return errors.New("模组音频测试状态未复位")
		}
	}
	rate, err := d.readWord(ctx, halRate)
	if err != nil {
		return err
	}
	if rate != 8000 {
		return errors.New("模组音频采样设置与预期不符")
	}
	d.originalRate = rate
	d.touched = true
	if err = d.writeWord(ctx, halRate, UplinkRate); err != nil {
		return err
	}
	// Allocate the native test buffers with the far-end route still disabled.
	// Clear them before binding so an earlier call's samples can never be replayed.
	if err = d.toggle(ctx, 532); err != nil {
		return err
	}
	if _, err = d.readWord(ctx, halTest+0x38); err != nil {
		return err
	}
	if err = d.toggle(ctx, 532); err != nil {
		return err
	}
	base, err := d.readWord(ctx, halBridge)
	if err != nil {
		return err
	}
	if base < 0x7e000000 || base > 0x7e400000-3840 || base%4 != 0 {
		return errors.New("模组未返回有效音频缓冲")
	}
	d.base, d.published = base, base
	for i := uint32(0); i < 2*UplinkFrameBytes; i += 4 {
		if err = d.writeWord(ctx, base+i, 0); err != nil {
			return err
		}
	}
	if err = d.writeWord(ctx, hal+0x50, 1); err != nil {
		return err
	}
	d.started = true
	if err = d.toggle(ctx, 530); err != nil {
		return err
	}
	// A following read is also a command-completion barrier. Multiple commands
	// concatenated in one USB request are discarded by this firmware.
	bound, err := d.readWord(ctx, hal+0x4c)
	if err != nil {
		return err
	}
	if bound != 1 {
		return errors.New("模组未开启远端内存播放")
	}
	// The test wrapper also starts an unused local record stream. Stop it before
	// publishing host buffers; the physical microphone is never our sound source.
	if err = d.toggle(ctx, 532); err != nil {
		return err
	}
	if _, err = d.readWord(ctx, halTest+0x38); err != nil {
		return err
	}
	if err = d.toggle(ctx, 532); err != nil {
		return err
	}
	state, err := d.readWord(ctx, hal)
	if err != nil {
		return err
	}
	if state&0xff00 != 0 {
		return errors.New("模组录音任务没有停止")
	}
	base, err = d.readWord(ctx, halBridge)
	if err != nil {
		return err
	}
	if base < 0x7e000000 || base > 0x7e400000-3840 || base%4 != 0 {
		return errors.New("模组未返回有效音频缓冲")
	}
	if base != d.base {
		return errors.New("模组音频缓冲意外变化")
	}
	return nil
}

// Enqueue accepts 1–10 frames per HTTP chunk. Sequence numbers prevent delayed
// requests from replaying old microphone data; the queue holds at most 200 ms.
func (d *Duplex) Enqueue(sequence uint64, pcm []byte) error {
	if len(pcm) == 0 || len(pcm) > 10*UplinkFrameBytes || len(pcm)%UplinkFrameBytes != 0 {
		return errors.New("无效麦克风音频帧")
	}
	if err := d.Err(); err != nil {
		return err
	}
	d.queueMu.Lock()
	defer d.queueMu.Unlock()
	if d.ending {
		return errors.New("麦克风连接已结束")
	}
	if d.haveSequence && sequence <= d.sequence {
		return errors.New("麦克风音频已过期")
	}
	d.sequence, d.haveSequence = sequence, true
	for i := 0; i < len(pcm); i += UplinkFrameBytes {
		d.queue = append(d.queue, append([]byte(nil), pcm[i:i+UplinkFrameBytes]...))
	}
	if len(d.queue) > 10 {
		d.queue = d.queue[len(d.queue)-10:]
	}
	return nil
}
func (d *Duplex) writeFrameWord(ctx context.Context, address, value uint32) (bool, error) {
	if ctx.Err() != nil {
		return false, nil
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < 150*time.Millisecond {
		return false, nil
	}
	wctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	return true, d.writeWord(wctx, address, value)
}

func (d *Duplex) writeFrames(ctx context.Context) {
	defer close(d.writerDone)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	silence := make([]byte, UplinkFrameBytes)
	// start() has acknowledged clearing both buffers before playback starts.
	// Only this goroutine writes the buffers until Close joins it.
	zeroed := [2]bool{true, true}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < 150*time.Millisecond {
			return
		}
		d.queueMu.Lock()
		// Keep a continuous silent stream when the browser has no speech. The
		// owning HTTP context and call-state guard end the session, not silence.
		pcm := silence
		if len(d.queue) > 0 {
			pcm = d.queue[0]
			d.queue = d.queue[1:]
		}
		d.queueMu.Unlock()
		slot := 0
		if d.published == d.base {
			slot = 1
		}
		target := d.base + uint32(slot)*UplinkFrameBytes
		isSilent := bytes.Equal(pcm, silence)
		if !(isSilent && zeroed[slot]) {
			for i := 0; i < len(pcm); i += 4 {
				sent, err := d.writeFrameWord(ctx, target+uint32(i), binary.LittleEndian.Uint32(pcm[i:]))
				if err != nil {
					if ctx.Err() == nil {
						d.setError(err)
					}
					return
				}
				if !sent {
					return
				}
			}
			zeroed[slot] = isSilent
		}
		// Atomic pointer publication keeps the audio callback away from half-written
		// frames. The callback copies each frame before the next USB command runs.
		sent, err := d.writeFrameWord(ctx, halBridge, target)
		if err != nil {
			if ctx.Err() == nil {
				d.setError(err)
			}
			return
		}
		if !sent {
			return
		}
		d.published = target
	}
}
func (d *Duplex) Read(ctx context.Context, b []byte) (int, error) {
	if err := d.Err(); err != nil {
		return 0, err
	}
	if len(d.tail) == 0 {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case x, ok := <-d.raw:
			if !ok {
				return 0, io.EOF
			}
			d.tail = x
		case <-time.After(200 * time.Millisecond):
			return 0, nil
		}
	}
	n := copy(b, d.tail)
	d.tail = d.tail[n:]
	return n, nil
}
func (d *Duplex) Close() error {
	if d.authority != nil {
		return d.Abort()
	}
	return d.finish(true)
}

// RestoreScoped verifies the modeled idle state and zeroed media buffers by
// readback before releasing the transport. It stops at the first uncertainty.
// Success is not an independent hardware attestation or permission to clear a
// persistent marker. The caller still owns that decision.
func (d *Duplex) RestoreScoped(ctx context.Context) error {
	if d.authority == nil || ctx == nil {
		return ErrScopedAuthority
	}
	d.closed.Do(func() {
		d.stopFrames()
		err := d.restoreChecked(ctx)
		d.closeError = errors.Join(err, d.closeTransport())
	})
	return d.closeError
}

func (d *Duplex) restoreChecked(ctx context.Context) error {
	if !d.authority() {
		return ErrScopedAuthority
	}
	if err := d.Err(); err != nil {
		return err
	}
	if !d.touched || !d.started || d.base == 0 {
		return errors.New("diagnostic startup was not confirmed")
	}
	for _, task := range []struct{ counter, toggle, barrier uint32 }{
		{halTest + 0x38, 532, hal}, {halTest + 0x34, 530, hal + 0x4c},
	} {
		v, err := d.readWord(ctx, task.counter)
		if err != nil {
			return err
		}
		if v%2 == 0 {
			if err = d.toggle(ctx, task.toggle); err != nil {
				return err
			}
			if _, err = d.readWord(ctx, task.barrier); err != nil {
				return err
			}
		}
	}
	for i := uint32(0); i < 2*UplinkFrameBytes; i += 4 {
		if err := d.writeWord(ctx, d.base+i, 0); err != nil {
			return err
		}
	}
	for _, field := range []struct{ address, value uint32 }{{halBridge, d.base}, {hal + 0x50, 0}, {halRate, d.originalRate}} {
		if err := d.writeWord(ctx, field.address, field.value); err != nil {
			return err
		}
	}
	for _, field := range []struct{ address, value uint32 }{{hal, 0}, {hal + 0x4c, 0}, {hal + 0x50, 0}, {halRate, d.originalRate}, {halBridge, d.base}} {
		v, err := d.readWord(ctx, field.address)
		if err != nil {
			return err
		}
		if v != field.value {
			return errors.New("diagnostic restoration readback mismatch")
		}
	}
	for _, a := range []uint32{halTest + 0x34, halTest + 0x38} {
		v, err := d.readWord(ctx, a)
		if err != nil {
			return err
		}
		if v%2 != 1 {
			return errors.New("diagnostic task still active after restoration")
		}
	}
	for i := uint32(0); i < 2*UplinkFrameBytes; i += 4 {
		v, err := d.readWord(ctx, d.base+i)
		if err != nil {
			return err
		}
		if v != 0 {
			return errors.New("diagnostic buffer was not cleared")
		}
	}
	return ctx.Err()
}

func (d *Duplex) stopFrames() {
	d.queueMu.Lock()
	d.ending = true
	d.queue = nil
	d.queueMu.Unlock()
	if d.stopWriter != nil {
		d.stopWriter()
		<-d.writerDone
	}
}

func (d *Duplex) closeTransport() error {
	d.pumpCancel()
	<-d.pumpDone
	return d.transport.Close()
}

// Abort stops media and releases the host transport without sending restore
// commands. It is not evidence that the modem's runtime state was restored.
func (d *Duplex) Abort() error { return d.finish(false) }

func (d *Duplex) finish(restore bool) error {
	d.closed.Do(func() {
		d.stopFrames()
		if !restore {
			d.closeError = d.closeTransport()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var errs []error
		if d.touched {
			counter, e := d.readWord(ctx, halTest+0x38)
			errs = append(errs, e)
			if e == nil && counter%2 == 0 {
				errs = append(errs, d.toggle(ctx, 532))
				_, e = d.readWord(ctx, hal)
				errs = append(errs, e)
			}
		}
		if d.started {
			counter, e := d.readWord(ctx, halTest+0x34)
			errs = append(errs, e)
			if e == nil && counter%2 == 0 {
				errs = append(errs, d.toggle(ctx, 530))
				_, e = d.readWord(ctx, hal+0x4c)
				errs = append(errs, e)
			}
		}
		if d.base != 0 {
			for i := uint32(0); i < 2*UplinkFrameBytes; i += 4 {
				errs = append(errs, d.writeWord(ctx, d.base+i, 0))
			}
			errs = append(errs, d.writeWord(ctx, halBridge, d.base))
		}
		if d.touched {
			errs = append(errs, d.writeWord(ctx, hal+0x50, 0), d.writeWord(ctx, halRate, d.originalRate))
		}
		errs = append(errs, d.closeTransport())
		d.closeError = errors.Join(errs...)
	})
	return d.closeError
}

// VerifyIdle reads the fixed audio words through an independent AT owner. It
// is evidence that no audio task is bound and the sample rate is the original
// 8 kHz; it cannot prove buffer contents. Read-only.
func VerifyIdle(query ATQuery) error {
	for _, w := range []struct {
		address, want uint32
	}{{hal, 0}, {hal + 0x4c, 0}, {hal + 0x50, 0}, {halRate, 8000}} {
		reply, err := query(fmt.Sprintf("AT*REGRW=r,%08X", w.address))
		if err != nil {
			return err
		}
		var a, v uint32
		if n, _ := fmt.Sscanf(strings.TrimSpace(reply), "*REGRW: %x, %x", &a, &v); n != 2 || a != w.address || v != w.want {
			return fmt.Errorf("audio idle state not confirmed: %08x", w.address)
		}
	}
	return nil
}
