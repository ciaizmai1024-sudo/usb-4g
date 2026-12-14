//go:build linux || darwin

package smspush

import (
	"context"
	"encoding/json"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const ringTTL = 12 * time.Second
const missedTTL = 90 * time.Second
const callTopic = "usb4g-call"

type callAlert struct {
	ringing context.Context
	expires time.Time
}

func (s *Service) enqueueCall(alert callAlert) {
	select {
	case s.callPending <- alert:
	default:
		// Best effort only: an overloaded provider cannot block the SIP path.
	}
}

// NotifyRing is called for a currently ringing SIP route. Its context ends
// when that route answers, fails, times out, or the caller hangs up.
func (s *Service) NotifyRing(ring context.Context) {
	if ring == nil || ring.Err() != nil {
		return
	}
	expires := time.Now().Add(ringTTL)
	if deadline, ok := ring.Deadline(); ok && deadline.Before(expires) {
		expires = deadline
	}
	s.enqueueCall(callAlert{ringing: ring, expires: expires})
}

// NotifyMissedCall is used only after a confirmed missed record is committed.
// There is no history replay on startup and no durable notification outbox.
func (s *Service) NotifyMissedCall() {
	s.enqueueCall(callAlert{expires: time.Now().Add(missedTTL)})
}

// RunCalls keeps voice alerts independent of occupied SMS delivery workers.
func (s *Service) RunCalls(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case alert := <-s.callPending:
			s.deliverCall(ctx, alert)
		}
	}
}

func callPayload(alert callAlert) []byte {
	event := struct {
		Kind      string `json:"kind"`
		ExpiresMS int64  `json:"expires_ms,omitempty"`
	}{Kind: "call_missed"}
	if alert.ringing != nil {
		event.Kind = "call_ringing"
		event.ExpiresMS = alert.expires.UnixMilli()
	}
	payload, _ := json.Marshal(event)
	return payload
}

func (s *Service) deliverCall(ctx context.Context, alert callAlert) {
	if ctx.Err() != nil || time.Until(alert.expires) < time.Second || (alert.ringing != nil && alert.ringing.Err() != nil) {
		return
	}
	batch, cancel := context.WithDeadline(ctx, alert.expires)
	defer cancel()
	urgency, ttl := webpush.UrgencyNormal, int(missedTTL/time.Second)
	if alert.ringing != nil {
		stop := context.AfterFunc(alert.ringing, cancel)
		defer stop()
		if alert.ringing.Err() != nil {
			return
		}
		urgency, ttl = webpush.UrgencyHigh, int(ringTTL/time.Second)
	}
	s.mu.Lock()
	keys := s.state
	keys.Devices = append([]webpush.Subscription(nil), keys.Devices...)
	s.mu.Unlock()
	payload := callPayload(alert)
	for _, sub := range keys.Devices {
		if batch.Err() != nil || (alert.ringing != nil && alert.ringing.Err() != nil) {
			return
		}
		s.send(batch, payload, keys, sub, deliveryOptions{topic: callTopic, ttl: ttl, urgency: urgency, expires: alert.expires})
	}
}
