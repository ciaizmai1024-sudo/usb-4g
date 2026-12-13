package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestUnifiedRemoteEndBeforeAnswer(t *testing.T) {
	for _, hint := range []bool{true, false} {
		client := NewLocalBrokerClient(time.Second, func(ctx context.Context, b []byte) (json.RawMessage, error) {
			return json.Marshal(map[string]any{"generation": "g", "lease": "l", "calls": []string{}, "final": "OK", "call_ended": hint})
		})
		cell := newBrokerCell(client)
		cell.lease = "l"
		cell.generation = "g"
		if err := cell.WaitActive(context.Background()); !errors.Is(err, ErrRemoteBeforeAnswer) {
			t.Fatal(err)
		}
	}
}

type ringingCell struct{ fakeController }

func (c *ringingCell) WaitActive(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func TestBoundedAlertAndRemoteEndSignal(t *testing.T) {
	for _, remote := range []bool{false, true} {
		f := &fakeController{activeErr: ErrRemoteBeforeAnswer}
		var controller CellController = f
		if !remote {
			r := new(ringingCell)
			controller = r
			f = &r.fakeController
		}
		c, err := NewOutboundCoordinator("", 30*time.Minute, controller)
		if err != nil {
			t.Fatal(err)
		}
		c.AnswerTimeout = 10 * time.Millisecond
		sent := 0
		c.OnRemoteEnd = func() {
			if f.hangs != 0 {
				t.Fatal("ringback continued through cleanup")
			}
			sent++
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err = c.Run(ctx, "10002", func(context.Context) error { t.Fatal("unexpected media"); return nil })
		cancel()
		if remote && (!errors.Is(err, ErrRemoteBeforeAnswer) || sent != 1) {
			t.Fatal(err, sent)
		}
		if !remote && (!errors.Is(err, context.DeadlineExceeded) || sent != 0) {
			t.Fatal(err, sent)
		}
		if f.dials != 1 || f.hangs != 1 {
			t.Fatal("unexpected retry or missing cleanup")
		}
	}
}
