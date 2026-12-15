package gatewayapp

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	gateway "example.com/usb4g/diago-gateway"
)

type fakeIncomingLifecycle struct {
	calls                         []string
	answerErr, hangupErr, idleErr error
	sawGeneration                 string
}

func (c *fakeIncomingLifecycle) AnswerIncoming(_ context.Context, event gateway.IncomingCall) error {
	c.calls = append(c.calls, "answer")
	c.sawGeneration = event.Generation
	return c.answerErr
}
func (c *fakeIncomingLifecycle) Hangup(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		panic("unbounded cleanup")
	}
	c.calls = append(c.calls, "hangup")
	return c.hangupErr
}
func (c *fakeIncomingLifecycle) ConfirmIdleAfterHangup(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.calls = append(c.calls, "idle")
	return c.idleErr
}

func TestOwnedIncomingPreservesLeaseOrdering(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cell := &fakeIncomingLifecycle{}
	claim, err := answerOwnedIncoming(ctx, cell, gateway.IncomingCall{Generation: "synthetic-generation"})
	if err != nil || cell.sawGeneration != "synthetic-generation" {
		t.Fatal(err, cell.sawGeneration)
	}
	cancel()
	if err := claim.finish(); err != nil {
		t.Fatal(err)
	}
	if err := claim.finish(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cell.calls, []string{"answer", "hangup", "idle"}) {
		t.Fatal(cell.calls)
	}
}
func TestOwnedIncomingRetainsUncertainErrors(t *testing.T) {
	want := errors.New("synthetic uncertainty")
	cell := &fakeIncomingLifecycle{answerErr: want}
	if claim, err := answerOwnedIncoming(context.Background(), cell, gateway.IncomingCall{}); claim != nil || err != want {
		t.Fatal(claim, err)
	}
	if !reflect.DeepEqual(cell.calls, []string{"answer"}) {
		t.Fatal(cell.calls)
	}
	cell = &fakeIncomingLifecycle{hangupErr: want}
	claim, err := answerOwnedIncoming(context.Background(), cell, gateway.IncomingCall{})
	if err != nil {
		t.Fatal(err)
	}
	if err = claim.finish(); err != want || !reflect.DeepEqual(cell.calls, []string{"answer", "hangup"}) {
		t.Fatal(err, cell.calls)
	}
	cell = &fakeIncomingLifecycle{idleErr: want}
	claim, err = answerOwnedIncoming(context.Background(), cell, gateway.IncomingCall{})
	if err != nil {
		t.Fatal(err)
	}
	if err = claim.finish(); err != want || !reflect.DeepEqual(cell.calls, []string{"answer", "hangup", "idle"}) {
		t.Fatal(err, cell.calls)
	}
}

func TestOwnedMediaEndWaitsForFakeCleanupAndPreservesDirection(t *testing.T) {
	bridgeError := errors.New("synthetic media cleanup error")
	monitorError := errors.New("synthetic broker error")
	for _, tc := range []struct {
		name          string
		policy        remoteBridgeEnd
		monitor, want error
	}{
		{"outgoing returns media result", returnBridgeResult, nil, bridgeError},
		{"incoming remote clean end remains quiet", quietRemoteEnd, nil, nil},
		{"uncertain monitor wins", quietRemoteEnd, monitorError, monitorError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			mediaStopped := make(chan struct{})
			got := runOwnedVoiceBridge(ctx, ctx, cancel, func(ctx context.Context) error {
				<-ctx.Done()
				close(mediaStopped)
				return bridgeError
			}, func(ctx context.Context) (bool, error) {
				if _, has := ctx.Deadline(); !has {
					t.Error("missing monitor deadline")
				}
				return true, tc.monitor
			}, time.Millisecond, 200*time.Millisecond, tc.policy)
			if got != tc.want {
				t.Fatal(got, tc.want)
			}
			select {
			case <-mediaStopped:
			default:
				t.Fatal("line returned before media cleanup")
			}
		})
	}
}
