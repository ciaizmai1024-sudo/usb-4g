package gateway

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/mediafence"
	voice "example.com/usb4g/diago-gateway/internal/smspubvoice"
)

const (
	tHal  = uint32(0x7e40645c)
	tRate = tHal + 0x80 + 0x1c
)

func scopedFixture(t *testing.T) (*mediafence.Fence, *voice.SimulatedDiagnostic, *atomic.Bool, func(context.Context) (ManagedMedia, error)) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	fence, err := mediafence.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fence.Close() })
	sim := voice.NewSimulatedDiagnostic()
	var valid atomic.Bool
	valid.Store(true)
	return fence, sim, &valid, func(ctx context.Context) (ManagedMedia, error) {
		return NewScopedManagedMedia(ctx, sim, valid.Load)
	}
}

func TestScopedMediaFencedLifecycleRestoresAndKeepsMarker(t *testing.T) {
	fence, sim, valid, open := scopedFixture(t)
	var g MediaGuard
	ctx := context.Background()
	m, err := g.OpenFenced(ctx, valid.Load, fence, open)
	if err != nil {
		t.Fatal(err)
	}
	if sim.Word(tHal+0x4c) != 1 || sim.Word(tRate) != 4000 {
		t.Fatal("playback not started")
	}
	cctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err = m.Capture(cctx, make([]int16, 640)); err == nil {
		t.Fatal("synthetic transport carries no PCM; capture must time out")
	}
	// Capture timeout is the caller's deadline, not a media fault.
	if err = m.Inject(ctx, make([]int16, 80)); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if sim.Word(tRate) != 8000 || sim.Word(tHal+0x4c) != 0 || !sim.IsClosed() {
		t.Fatal("not restored")
	}
	if err = fence.Arm(); !errors.Is(err, mediafence.ErrRecoveryRequired) {
		t.Fatal("clean close must not clear the durable marker", err)
	}
}

func TestScopedMediaAuthorityLossAbortsWithoutFurtherWrites(t *testing.T) {
	fence, sim, valid, open := scopedFixture(t)
	var g MediaGuard
	m, err := g.OpenFenced(context.Background(), valid.Load, fence, open)
	if err != nil {
		t.Fatal(err)
	}
	valid.Store(false)
	time.Sleep(80 * time.Millisecond)
	before := sim.Writes()
	if err = m.Close(); !errors.Is(err, ErrMediaRecovery) {
		t.Fatal(err)
	}
	if sim.Writes() != before || !sim.IsClosed() {
		t.Fatal("wrote after authority loss or leaked transport")
	}
	valid.Store(true)
	if _, err = g.OpenFenced(context.Background(), valid.Load, fence, open); err == nil {
		t.Fatal("latched guard reopened")
	}
}
