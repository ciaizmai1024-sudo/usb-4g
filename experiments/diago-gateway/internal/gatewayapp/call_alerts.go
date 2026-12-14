package gatewayapp

import (
	"context"
	"errors"
	"time"

	gateway "example.com/usb4g/diago-gateway"
)

type callPushNotifier interface {
	NotifyRing(context.Context)
	NotifyMissedCall()
}

type ringAlert struct{ ctx context.Context }

// Preserve legacy route/history state, but distinguish a confirmed end of
// this exact unanswered event from a generation change or unknown outcome.
var errIncomingEventEnded = errors.Join(errIncomingEventChanged, errors.New("same incoming event ended"))

func incomingEventTransition(original, current gateway.IncomingCall) error {
	if original.EventID == "" || original.Generation == "" ||
		current.EventID != original.EventID || current.Generation != original.Generation {
		return errIncomingEventChanged
	}
	if current.State == "ended" {
		return errIncomingEventEnded
	}
	if current.State != "ringing" {
		return errIncomingEventChanged
	}
	return nil
}

// Called once per existing SIP route only after the watcher confirms that
// the same event is ringing. The invite context ends on its answer,
// failure, caller hang-up, or deadline; no number enters this alert path.
func (r *gatewayRuntime) startCallAlert(ctx context.Context) *ringAlert {
	if !r.cfg.CallWebPush || ctx.Err() != nil {
		return nil
	}
	alert := &ringAlert{ctx: ctx}
	if !r.callAlert.CompareAndSwap(nil, alert) {
		return nil
	}
	if r.callPush != nil {
		r.callPush.NotifyRing(ctx)
	}
	return alert
}

func (r *gatewayRuntime) clearCallAlert(alert *ringAlert) {
	if alert != nil {
		r.callAlert.CompareAndSwap(alert, nil)
	}
}

func (r *gatewayRuntime) callAlertUntilMS() int64 {
	active := r.callAlert.Load()
	if active != nil && active.ctx.Err() == nil {
		if deadline, ok := active.ctx.Deadline(); ok {
			return deadline.UnixMilli()
		}
	}
	return 0
}

func (r *gatewayRuntime) recordIncomingHistory(status, peer string, started time.Time, duration time.Duration, confirmedMissed bool) {
	if saved := r.recordCallHistory("in", status, peer, started, duration); saved &&
		status == "missed" && confirmedMissed && r.cfg.CallWebPush && r.callPush != nil {
		r.callPush.NotifyMissedCall()
	}
}
