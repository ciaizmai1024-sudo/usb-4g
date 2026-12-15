//go:build linux || darwin

package smspush

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

func TestLegacyEnrollmentsKeepKeysAndMigrateOpaqueIDs(t *testing.T) {
	s, path := newPush(t)
	legacy := struct {
		PublicKey  string                 `json:"public"`
		PrivateKey string                 `json:"private"`
		Devices    []webpush.Subscription `json:"devices"`
	}{s.state.PublicKey, s.state.PrivateKey, []webpush.Subscription{device(t, "legacy-opaque-endpoint")}}
	key := s.PublicKey()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path, "owner@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	views := s.Devices()
	if len(views) != 1 || !validDeviceID(views[0].ID) || views[0].LastSeenMS != 0 || s.PublicKey() != key {
		t.Fatalf("migrated views=%+v", views)
	}
	id := views[0].ID
	view, err := s.CheckIn(legacy.Devices[0])
	if err != nil || view == nil || view.ID != id || view.LastSeenMS <= 0 {
		t.Fatalf("check-in=%+v err=%v", view, err)
	}
	revision := s.Revision()
	if _, err = s.CheckIn(legacy.Devices[0]); err != nil || s.Revision() != revision {
		t.Fatal("activity was not throttled")
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var oldDecoder struct {
		Devices []webpush.Subscription `json:"devices"`
	}
	if err = json.Unmarshal(blob, &oldDecoder); err != nil || len(oldDecoder.Devices) != 1 || oldDecoder.Devices[0] != legacy.Devices[0] {
		t.Fatal("old binary cannot read subscription", err)
	}
	if info, e := os.Stat(path); e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("sidecar not private", e)
	}
	if info, e := os.Stat(filepath.Dir(path)); e != nil || info.Mode().Perm() != 0700 {
		t.Fatal("sidecar parent not private", e)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path, "owner@example.test", nil)
	if err != nil || len(s.Devices()) != 1 || s.Devices()[0].ID != id {
		t.Fatal("ID changed after restart", err)
	}
}

func TestRevokeDropsQueuedAndStaleEnrollmentAfterRestart(t *testing.T) {
	s, path := newPush(t)
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	first := device(t, "first-device")
	second := device(t, "second-device")
	a, err := s.RegisterDevice(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RegisterDevice(second); err != nil {
		t.Fatal(err)
	}
	stale := s.state.Devices[0]
	s.Notify() // There is pending work, but revocation must win before dispatch.
	if err = s.Revoke(a.ID); err != nil {
		t.Fatal(err)
	}
	if view, e := s.CheckIn(first); e != nil || view != nil {
		t.Fatal("check-in silently restored revoked device", e)
	}
	var queuedTargets []string
	s.client = fakeTransport(func(req *http.Request) (*http.Response, error) {
		queuedTargets = append(queuedTargets, req.URL.String())
		return &http.Response{StatusCode: 201, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	select {
	case <-s.pending:
		s.deliver(context.Background(), func(context.Context) (int, error) { return 1, nil })
	default:
		t.Fatal("expected synthetic queued event")
	}
	if len(queuedTargets) != 1 || queuedTargets[0] != second.Endpoint {
		t.Fatal("queued event targeted revoked device")
	}
	s.Notify() // A pending event is also not replayed when the service restarts.
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path, "owner@example.test", nil)
	if err != nil || len(s.Devices()) != 1 || s.Devices()[0].ID == a.ID {
		t.Fatal("revocation lost on reopen", err)
	}
	select {
	case <-s.pending:
		t.Fatal("old notification reappeared on restart")
	default:
	}
	var requests []string
	s.client = fakeTransport(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.String())
		return &http.Response{StatusCode: 201, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	s.deliver(context.Background(), func(context.Context) (int, error) { return 1, nil })
	if len(requests) != 1 || requests[0] != second.Endpoint {
		t.Fatal("revoked device received new push")
	}
	newA, err := s.RegisterDevice(first)
	if err != nil || newA.ID == a.ID {
		t.Fatal("new enrollment reused revoked ID", err)
	}
	s.send(context.Background(), []byte("{}"), s.state, stale, deliveryOptions{topic: "test", ttl: 2, urgency: webpush.UrgencyNormal})
	if len(requests) != 1 {
		t.Fatal("queued snapshot admitted after revoke/re-enroll")
	}
	// Idempotent repeated revokes by stale device ID are no-ops.
	if err = s.Revoke(a.ID); err != nil || len(s.Devices()) != 2 {
		t.Fatal("old ID could revoke a new enrollment", err)
	}
}

func TestRevokeDoesNotWaitOnProviderAndCancelsAdmittedRequest(t *testing.T) {
	s, _ := newPush(t)
	defer s.Close()
	first := device(t, "in-flight")
	view, err := s.RegisterDevice(first)
	if err != nil {
		t.Fatal(err)
	}
	admitted := make(chan struct{})
	cancelled := make(chan struct{})
	providerRelease := make(chan struct{})
	s.client = fakeTransport(func(req *http.Request) (*http.Response, error) {
		close(admitted)
		select {
		case <-req.Context().Done():
			close(cancelled)
			<-providerRelease
			return nil, req.Context().Err()
		case <-providerRelease:
			return nil, context.Canceled
		}
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.deliver(context.Background(), func(context.Context) (int, error) { return 1, nil })
	}()
	defer func() { close(providerRelease); <-done }()
	select {
	case <-admitted:
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not start")
	}
	revoked := make(chan error, 1)
	go func() { revoked <- s.Revoke(view.ID) }()
	select {
	case err := <-revoked:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("revocation blocked behind provider")
	}
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("provider context not cancelled")
	}
}
