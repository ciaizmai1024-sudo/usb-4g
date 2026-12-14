//go:build linux || darwin

package smspush

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCallPushExpiryAndProviderHeaders(t *testing.T) {
	s, _ := newPush(t)
	defer s.Close()
	sub := device(t, "synthetic-call")
	if err := s.Register(sub); err != nil {
		t.Fatal(err)
	}
	var ttls []int
	var urgency []string
	s.client = fakeTransport(func(req *http.Request) (*http.Response, error) {
		ttl, err := strconv.Atoi(req.Header.Get("TTL"))
		if err != nil || req.Header.Get("Topic") != callTopic || req.Header.Get("Content-Encoding") != "aes128gcm" || ttl < 1 {
			t.Fatalf("wrong encrypted provider request: TTL=%d err=%v", ttl, err)
		}
		ttls = append(ttls, ttl)
		urgency = append(urgency, req.Header.Get("Urgency"))
		return &http.Response{StatusCode: http.StatusCreated, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	background := context.Background()
	ctx, cancel := context.WithTimeout(background, 5*time.Second)
	defer cancel()
	s.NotifyRing(ctx)
	ring := <-s.callPending
	s.deliverCall(background, ring)
	cancel()
	s.deliverCall(background, ring)
	s.deliverCall(background, callAlert{expires: time.Now().Add(-time.Second)})
	s.NotifyMissedCall()
	missed := <-s.callPending
	s.deliverCall(background, missed)
	if len(ttls) != 2 || ttls[0] > 5 || ttls[1] > int(missedTTL/time.Second) ||
		urgency[0] != "high" || urgency[1] != "normal" {
		t.Fatalf("wrong freshness/delivery results: %v %v", ttls, urgency)
	}
	for _, test := range []struct {
		alert callAlert
		kind  string
		n     int
	}{{ring, "call_ringing", 2}, {missed, "call_missed", 1}} {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(callPayload(test.alert), &payload); err != nil ||
			len(payload) != test.n || string(payload["kind"]) != strconv.Quote(test.kind) {
			t.Fatalf("unexpected call payload shape: %v err=%v", payload, err)
		}
	}
}
