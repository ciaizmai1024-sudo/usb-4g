//go:build linux || darwin

package smspush

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) Do(r *http.Request) (*http.Response, error) { return f(r) }
func device(t *testing.T, path string) webpush.Subscription {
	t.Helper()
	key, e := ecdh.P256().GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	return webpush.Subscription{Endpoint: "https://web.push.apple.com/" + path, Keys: webpush.Keys{
		Auth:   base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		P256dh: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
	}}
}
func newPush(t *testing.T) (*Service, string) {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d, "state.json")
	s, e := Open(path, "owner@example.test", nil)
	if e != nil {
		t.Fatal(e)
	}
	return s, path
}
func TestProviderPolicy(t *testing.T) {
	for _, s := range []string{
		"https://web.push.apple.com/opaque_1",
		"https://fcm.googleapis.com/fcm/send/opaque:token",
		"https://updates.push.services.mozilla.com/wpush/v2/opaque-1",
	} {
		if _, e := endpointURL(s); e != nil {
			t.Fatal("valid provider rejected", s)
		}
	}
	for _, s := range []string{
		"http://web.push.apple.com/a", "https://web.push.apple.com.evil.test/a", "https://web.push.apple.com:443/a",
		"https://web.push.apple.com@elsewhere.test/a", "https://127.0.0.1/a", "https://web.push.apple.com/%2e%2e",
		"https://web.push.apple.com/a?query", "https://fcm.googleapis.com/alternate", "https://web.push.apple.com/a#fragment",
	} {
		if _, e := endpointURL(s); e == nil {
			t.Fatal("unapproved provider accepted", s)
		}
	}
	for _, address := range []string{"127.0.0.1", "192.168.0.1", "100.64.0.1", "169.254.169.254", "0.0.0.0", "240.1.2.3", "::1"} {
		if publicV4(netip.MustParseAddr(address)) {
			t.Fatal("nonpublic address accepted", address)
		}
	}
	if !publicV4(netip.MustParseAddr("1.1.1.1")) {
		t.Fatal("public address rejected")
	}
	if e := providerClient().CheckRedirect(nil, nil); e != http.ErrUseLastResponse {
		t.Fatal("redirect permitted", e)
	}
}
func TestProviderEncryptedRetryAndExpiry(t *testing.T) {
	s, path := newPush(t)
	key := s.PublicKey()
	if _, err := Open(path, "owner@example.test", nil); err == nil {
		t.Fatal("concurrent writer opened")
	}
	sub := device(t, "opaque")
	if err := s.Register(sub); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(sub); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, "owner@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.PublicKey() != key || len(s.state.Devices) != 1 {
		t.Fatal("keys or device did not persist")
	}
	requests := 0
	s.client = fakeTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		body, e := io.ReadAll(r.Body)
		if e != nil || len(body) < 100 || r.Method != "POST" || r.URL.String() != sub.Endpoint || r.Header.Get("Content-Encoding") != "aes128gcm" ||
			r.Header.Get("Topic") != "usb4g-sms" || r.Header.Get("TTL") != "180" || !strings.HasPrefix(r.Header.Get("Authorization"), "vapid ") {
			t.Fatal("incorrect encrypted provider request")
		}
		status := http.StatusGone
		if requests == 1 {
			status = http.StatusTooManyRequests
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": []string{"0"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.deliver(ctx, func(context.Context) (int, error) { return 3, nil })
	if requests != 2 || len(s.state.Devices) != 0 {
		t.Fatalf("retry/retire failed: %d / %d", requests, len(s.state.Devices))
	}
}
func TestDropRejectedAndLateRetry(t *testing.T) {
	now := time.Now()
	if _, ok := retryDelay("120", now); ok {
		t.Fatal("long backoff accepted")
	}
	if _, ok := retryDelay("invalid", now); ok {
		t.Fatal("invalid backoff accepted")
	}
	s, _ := newPush(t)
	defer s.Close()
	sub := device(t, "opaque")
	sub.Keys.Auth = "bad"
	if e := s.Register(sub); e == nil {
		t.Fatal("bad auth key accepted")
	}
	sub = device(t, "opaque")
	if e := s.Register(sub); e != nil {
		t.Fatal(e)
	}
	s.client = fakeTransport(func(*http.Request) (*http.Response, error) { t.Fatal("read SMS should not push"); return nil, nil })
	s.deliver(context.Background(), func(context.Context) (int, error) { return 0, nil })
}
