package modemdevice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type mutableScanner struct {
	mu      sync.Mutex
	devices []Device
	err     error
}

func (s *mutableScanner) Scan(ctx context.Context) ([]Device, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		err := s.err
		s.err = nil
		return nil, err
	}
	return append([]Device(nil), s.devices...), nil
}
func (s *mutableScanner) set(devices []Device, err error) {
	s.mu.Lock()
	s.devices, s.err = devices, err
	s.mu.Unlock()
}

func receiveChange(t *testing.T, events <-chan Change) Change {
	t.Helper()
	select {
	case event, ok := <-events:
		if !ok {
			t.Fatal("watch closed before expected event")
		}
		return event
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for inventory event")
		return Change{}
	}
}

func TestWatchReportsAddedChangedRemovedAndStops(t *testing.T) {
	device := Device{VID: "2ecc", PID: "3012", Topology: "1-2", TTY: []string{"/dev/ttyUSB1"}}
	scanner := &mutableScanner{devices: []Device{device}}
	ctx, cancel := context.WithCancel(context.Background())
	events, err := Watch(ctx, scanner, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if event := receiveChange(t, events); event.Kind != Added || event.Device.Topology != "1-2" {
		t.Fatalf("initial event = %+v", event)
	}

	changed := device
	changed.TTY = []string{"/dev/ttyUSB2"}
	scanner.set([]Device{changed}, nil)
	if event := receiveChange(t, events); event.Kind != Changed || event.Device.TTY[0] != "/dev/ttyUSB2" {
		t.Fatalf("change event = %+v", event)
	}

	scanner.set(nil, nil)
	if event := receiveChange(t, events); event.Kind != Removed || event.Device.Topology != "1-2" {
		t.Fatalf("remove event = %+v", event)
	}
	cancel()
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("unexpected inventory event after removal")
		}
	case <-time.After(time.Second):
		t.Fatal("watch did not stop after cancellation")
	}
}

func TestWatchErrorsDoNotConvertSnapshotToRemovals(t *testing.T) {
	device := Device{VID: "2ecc", PID: "3012", Topology: "1-2"}
	scanner := &mutableScanner{devices: []Device{device}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := Watch(ctx, scanner, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if event := receiveChange(t, events); event.Kind != Added {
		t.Fatalf("initial event = %+v", event)
	}
	scanner.set(nil, errors.New("temporary sysfs failure"))
	if event := receiveChange(t, events); event.Kind != ScanErr || event.Err == nil {
		t.Fatalf("scan error event = %+v", event)
	}
	scanner.set([]Device{device}, nil)
	select {
	case event := <-events:
		t.Fatalf("scan error incorrectly changed snapshot: %+v", event)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestWatchRejectsInvalidArguments(t *testing.T) {
	if _, err := Watch(context.Background(), nil, time.Second); err == nil {
		t.Fatal("nil scanner accepted")
	}
	if _, err := Watch(context.Background(), &mutableScanner{}, 0); err == nil {
		t.Fatal("zero interval accepted")
	}
}
