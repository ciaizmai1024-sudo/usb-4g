package gateway

import (
	"context"
	"sync"
	"time"
)

// The modem produces bursts, while Diago's writer blocks on its 20ms clock.
// Keep at most 160ms of audio; on overflow prefer current audio over stale
// audio. No RTP write (including concealment) may hold up diagnostic reads.
const (
	downlinkQueueFrames = 8
	downlinkPrefill     = 40 * time.Millisecond
	downlinkFadeSamples = 40 // 5ms at 8kHz
)

type downlinkQueue struct {
	mu          sync.Mutex
	frames      [downlinkQueueFrames]downlinkFrame
	first       chan struct{}
	oldest, len int
}

func newDownlinkQueue() *downlinkQueue {
	return &downlinkQueue{first: make(chan struct{})}
}

func (q *downlinkQueue) push(frame downlinkFrame) (dropped bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	select {
	case <-q.first:
	default:
		close(q.first)
	}
	if q.len == len(q.frames) {
		q.oldest = (q.oldest + 1) % len(q.frames)
		q.len--
		dropped = true
	}
	q.frames[(q.oldest+q.len)%len(q.frames)] = frame
	q.len++
	return dropped
}

func (q *downlinkQueue) pop() (frame downlinkFrame, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.len == 0 {
		return frame, false
	}
	frame = q.frames[q.oldest]
	q.frames[q.oldest] = downlinkFrame{}
	q.oldest = (q.oldest + 1) % len(q.frames)
	q.len--
	return frame, true
}

func (b *AudioBridge) playDownlink(ctx context.Context, q *downlinkQueue) error {
	select {
	case <-q.first:
	case <-ctx.Done():
		return nil
	}
	timer := time.NewTimer(downlinkPrefill)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return nil
	}
	var tail int16
	starved := false
	for ctx.Err() == nil {
		frame, ok := q.pop()
		if !ok {
			// Fade from the last sample, never replay a speech frame. Additional
			// underflows are silent. Resume with a fade to avoid a hard edge.
			if !starved {
				for i := 0; i < downlinkFadeSamples; i++ {
					frame[i] = int16(int(tail) * (downlinkFadeSamples - 1 - i) / downlinkFadeSamples)
				}
			}
		} else if starved {
			for i := 0; i < downlinkFadeSamples; i++ {
				frame[i] = int16(int(frame[i]) * i / downlinkFadeSamples)
			}
		}
		if err := b.sendDownlink(ctx, frame); err != nil {
			return err
		}
		if !ok {
			b.downFills.Add(1)
		}
		tail, starved = frame[len(frame)-1], !ok
	}
	return nil
}
