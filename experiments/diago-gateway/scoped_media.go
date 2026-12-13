// SPDX-License-Identifier: AGPL-3.0-or-later
package gateway

import (
	"context"
	"errors"

	voice "example.com/usb4g/diago-gateway/internal/smspubvoice"
)

// scopedStream lends a scoped Duplex to diagAudio for PCM framing only.
// Lifecycle belongs to scopedMedia, so diagAudio's Close never restores or
// closes the transport.
type scopedStream struct{ d *voice.Duplex }

func (s scopedStream) Read(ctx context.Context, b []byte) (int, error) { return s.d.Read(ctx, b) }
func (s scopedStream) Enqueue(n uint64, p []byte) error                { return s.d.Enqueue(n, p) }
func (s scopedStream) Err() error                                      { return s.d.Err() }
func (s scopedStream) Close() error                                    { return nil }

type scopedMedia struct {
	duplex *voice.Duplex
	audio  *diagAudio
}

// NewScopedManagedMedia starts the scoped diagnostic protocol over a transport
// bound to one call lease. A partially started session is aborted, never
// restored. It performs no AT, discovery or fence handling; the caller must
// already hold the durable interlock (see MediaGuard.OpenFenced).
func NewScopedManagedMedia(ctx context.Context, t voice.DiagnosticTransport, valid func() bool) (ManagedMedia, error) {
	d, err := voice.StartScopedDuplex(ctx, t, valid)
	if err != nil {
		if d != nil {
			err = errors.Join(err, d.Abort())
		}
		return nil, err
	}
	return &scopedMedia{duplex: d, audio: newDiagAudio(scopedStream{d})}, nil
}

func (m *scopedMedia) Capture(ctx context.Context, dst []int16) (int, error) {
	return m.audio.Capture(ctx, dst)
}
func (m *scopedMedia) Inject(ctx context.Context, src []int16) error { return m.audio.Inject(ctx, src) }

// Restore waits for capture to leave the stream, then restores with readback.
func (m *scopedMedia) Restore(ctx context.Context, valid func() bool) error {
	if !valid() {
		return errors.Join(ErrMediaAuthority, m.Abort())
	}
	if err := m.audio.Close(); err != nil {
		return errors.Join(err, m.duplex.Abort())
	}
	return m.duplex.RestoreScoped(ctx)
}

func (m *scopedMedia) Abort() error {
	return errors.Join(m.audio.Close(), m.duplex.Abort())
}
