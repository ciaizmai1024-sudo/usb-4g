//go:build linux || darwin

package smsweb

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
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

func TestPushAPIIsOptInAuthenticatedAndCSRFProtected(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	db, e := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	verifier, e := Verifier("synthetic-password")
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "verifier")
	if e := os.WriteFile(path, []byte(verifier), 0600); e != nil {
		t.Fatal(e)
	}
	web, e := New(db, path, false)
	if e != nil {
		t.Fatal(e)
	}
	web.sessions["test"] = access{token: "csrf-test", expiry: time.Now().Add(time.Minute)}
	request := func(method, path, body, origin string, auth, csrf bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost/api/v1/push"+path, strings.NewReader(body))
		if auth {
			r.AddCookie(&http.Cookie{Name: cookie, Value: "test"})
		}
		if csrf {
			r.Header.Set("X-CSRF-Token", "csrf-test")
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "", "", "", false, false); w.Code != 401 {
		t.Fatal("exposed config", w.Code)
	}
	if w := request("GET", "", "", "", true, false); w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatal("not opt-in", w.Code, w.Body.String())
	}
	service, e := smspush.Open(filepath.Join(dir, "push.json"), "owner@example.test", nil)
	if e != nil {
		t.Fatal(e)
	}
	defer service.Close()
	web.SetPush(service)
	if w := request("GET", "", "", "", true, false); w.Code != 200 || !strings.Contains(w.Body.String(), service.PublicKey()) || !strings.Contains(w.Body.String(), `"unread":0`) {
		t.Fatal("wrong config", w.Code)
	}
	if w := request("POST", "/register", "{}", "", true, false); w.Code != 403 {
		t.Fatal("missing CSRF permitted", w.Code)
	}
	if w := request("POST", "/register", "{}", "https://other.test", true, true); w.Code != 403 {
		t.Fatal("cross-origin permitted", w.Code)
	}
	if w := request("POST", "/register", `{"endpoint":"https://127.0.0.1/internal"}`, "", true, true); w.Code != 400 {
		t.Fatal("provider denied incorrectly", w.Code)
	}
	priv, e := ecdh.P256().GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	const endpoint = "https://web.push.apple.com/example"
	sub := webpush.Subscription{Endpoint: endpoint, Keys: webpush.Keys{
		P256dh: base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		Auth:   base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
	}}
	b, e := json.Marshal(sub)
	if e != nil {
		t.Fatal(e)
	}
	if w := request("POST", "/register", string(b), "", true, true); w.Code != 200 {
		t.Fatal("registration failed", w.Code)
	}
	if w := request("GET", "", "", "", true, false); w.Code != 200 || strings.Contains(w.Body.String(), endpoint) {
		t.Fatal("device endpoint exposed", w.Code)
	}
	if w := request("POST", "/remove", `{"endpoint":"`+endpoint+`"}`, "", true, true); w.Code != 200 {
		t.Fatal("revocation failed", w.Code)
	}
}
