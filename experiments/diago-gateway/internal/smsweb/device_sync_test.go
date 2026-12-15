//go:build linux || darwin

package smsweb

import (
	"bufio"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/smspush"
	"example.com/usb4g/diago-gateway/internal/smsstore"
	webpush "github.com/SherClockHolmes/webpush-go"
)

func TestTwoSessionsShareReadStateAndManageIndependentDevices(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	db, err := smsstore.Open(ctx, filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	verifier, err := Verifier("synthetic-device-password")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "verifier")
	if err = os.WriteFile(path, []byte(verifier), 0600); err != nil {
		t.Fatal(err)
	}
	web, err := New(db, path, true)
	if err != nil {
		t.Fatal(err)
	}
	service, err := smspush.Open(filepath.Join(dir, "push.json"), "owner@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	web.SetPush(service)
	web.sessions["device-a"] = access{token: "csrf-a", expiry: time.Now().Add(time.Minute)}
	web.sessions["device-b"] = access{token: "csrf-b", expiry: time.Now().Add(time.Minute)}

	srv := httptest.NewServer(web)
	defer srv.Close()
	client := srv.Client()
	request := func(method, path, body, session, csrf, idem string) *http.Response {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+"/api/v1/"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if session != "" {
			r.AddCookie(&http.Cookie{Name: cookie, Value: session})
		}
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", idem)
		r.Header.Set("Content-Type", "application/json")
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	get := func(res *http.Response, want int) []byte {
		t.Helper()
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("status=%d want=%d body=%s err=%v", res.StatusCode, want, body, err)
		}
		if res.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("device/session response can be cached")
		}
		return body
	}
	encode := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	subscription := func(suffix string) webpush.Subscription {
		private, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return webpush.Subscription{Endpoint: "https://web.push.apple.com/" + suffix, Keys: webpush.Keys{
			Auth:   base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
			P256dh: base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())}}
	}
	a, b := subscription("synthetic-a"), subscription("synthetic-b")
	get(request("GET", "push/devices", "", "", "", ""), 401)
	get(request("POST", "push/check-in", encode(a), "device-a", "", ""), 403)
	for i, test := range []struct {
		s         webpush.Subscription
		sid, csrf string
	}{{a, "device-a", "csrf-a"}, {b, "device-b", "csrf-b"}} {
		res := get(request("POST", "push/register", encode(test.s), test.sid, test.csrf, ""), 200)
		if strings.Contains(string(res), test.s.Endpoint) || strings.Contains(string(res), test.s.Keys.P256dh) {
			t.Fatalf("registration %d leaked subscription", i)
		}
	}
	readDevices := func() []smspush.Device {
		payload := get(request("GET", "push/devices", "", "device-a", "", ""), 200)
		for _, secret := range []string{a.Endpoint, b.Endpoint, a.Keys.P256dh, b.Keys.P256dh, a.Keys.Auth, service.PublicKey()} {
			if strings.Contains(string(payload), secret) {
				t.Fatal("device list returned subscriber capabilities")
			}
		}
		var views []smspush.Device
		if err := json.Unmarshal(payload, &views); err != nil {
			t.Fatal(err)
		}
		return views
	}
	views := readDevices()
	if len(views) != 2 || views[0].ID == views[1].ID || len(views[0].ID) != 32 || views[0].LastSeenMS <= 0 {
		t.Fatalf("invalid views: %+v", views)
	}

	// Start a genuine SSE listener for device B, then change read state in A.
	// Distinguish the initial SSE event from notifications after A's mutation.
	const inbound = "00000A9121436587090008421020304050230463A56536"
	if _, err = db.SaveDelivery(ctx, "synthetic", inbound); err != nil {
		t.Fatal(err)
	}
	readMessages := func(sid string) []smsstore.Message {
		var msgs []smsstore.Message
		if err := json.Unmarshal(get(request("GET", "sms/messages", "", sid, "", ""), 200), &msgs); err != nil {
			t.Fatal(err)
		}
		return msgs
	}
	msgs := readMessages("device-a")
	if len(msgs) != 1 || !msgs[0].Unread {
		t.Fatal("inbound fixture did not persist unread")
	}
	stream := request("GET", "events", "", "device-b", "", "")
	defer stream.Body.Close()
	if stream.StatusCode != 200 {
		t.Fatal("SSE failed", stream.StatusCode)
	}
	reader := bufio.NewReader(stream.Body)
	readRefresh := func() {
		t.Helper()
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal("device B did not receive refresh", err)
			}
			if line == "event: refresh\n" {
				return
			}
		}
	}
	readRefresh()
	get(request("POST", "sms/messages/read", encode(map[string]int64{"id": msgs[0].ID}), "device-a", "csrf-a", ""), 200)
	readRefresh()
	if msgs = readMessages("device-b"); len(msgs) != 1 || msgs[0].Unread {
		t.Fatal("B did not observe shared read state")
	}
	_ = stream.Body.Close()
	// Reconnect uses the same durable read state; no local per-device source.
	if msgs = readMessages("device-b"); len(msgs) != 1 || msgs[0].Unread {
		t.Fatal("read state lost after reconnect")
	}

	const idem = "shared-idempotency-key"
	send := encode(map[string]string{"number": "13800138000", "text": "synthetic draft"})
	get(request("POST", "sms/send", send, "device-a", "csrf-a", idem), 202)
	// Existing queue rate limit is deliberately owner-global.
	time.Sleep(1100 * time.Millisecond)
	get(request("POST", "sms/send", send, "device-b", "csrf-b", idem), 202)
	msgs = readMessages("device-b")
	if len(msgs) != 2 || msgs[0].Direction != "out" {
		t.Fatal("idempotent retry created a second outgoing record")
	}
	if _, err = db.ClaimNext(ctx, "synthetic-generation"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ClaimNext(ctx, "synthetic-generation"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("idempotent retry queued another task", err)
	}

	// Revoke by ID only; no device keys are needed or returned. Device B
	// still has an authenticated session, but its check-in cannot resurrect push.
	revoke := encode(map[string]string{"id": views[1].ID})
	get(request("POST", "push/devices/revoke", revoke, "device-a", "", ""), 403)
	get(request("POST", "push/devices/revoke", revoke, "device-a", "csrf-a", ""), 200)
	got := get(request("POST", "push/check-in", encode(b), "device-b", "csrf-b", ""), 200)
	if !strings.Contains(string(got), `"device":null`) {
		t.Fatal("revoked B was re-enrolled")
	}
	if views = readDevices(); len(views) != 1 {
		t.Fatal("revoked device still listed")
	}
	get(request("GET", "session", "", "device-b", "", ""), 200)
}
