//go:build linux || darwin

package smsweb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/smsstore"
)

// Verifier accepts the documented 9-256 byte range and rejects both sides of
// the boundary.
func TestVerifierPasswordLengthBoundary(t *testing.T) {
	for _, tc := range []struct {
		password string
		ok       bool
	}{{strings.Repeat("a", 8), false}, {strings.Repeat("a", 9), true}, {strings.Repeat("a", 256), true}, {strings.Repeat("a", 257), false}} {
		v, err := Verifier(tc.password)
		if (err == nil) != tc.ok {
			t.Fatalf("length %d: ok=%v err=%v", len(tc.password), tc.ok, err)
		}
		if tc.ok && len(v) != 113 {
			t.Fatalf("unexpected verifier shape for length %d", len(tc.password))
		}
	}
}

func TestAuthenticatedPrivateWebAndBoundedSSE(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const pass = "synthetic-test-password"
	verify, err := Verifier(pass)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "verifier")
	if err = os.WriteFile(path, []byte(verify), 0600); err != nil {
		t.Fatal(err)
	}
	web, err := New(db, path, true)
	if err != nil {
		t.Fatal(err)
	}
	web.SetModemStatus(func() any { return map[string]string{"generation": "synthetic-generation"} })
	web.SetLineRecovery(func(g string) bool { return g == "synthetic-generation" })
	srv := httptest.NewServer(web)
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 4 * time.Second
	req := func(method, path, body, csrf, key string, cookie *http.Cookie) *http.Response {
		t.Helper()
		r, e := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/json")
		}
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", key)
		out, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	status := func(res *http.Response, want int) {
		t.Helper()
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("status=%d want=%d", res.StatusCode, want)
		}
	}
	status(req("GET", "/api/v1/sms/messages", "", "", "", nil), 401)
	status(req("GET", "/api/v1/calls", "", "", "", nil), 401)
	status(req("GET", "/api/v1/modem/status", "", "", "", nil), 401)
	status(req("POST", "/api/v1/sms/send", "{}", "", "", nil), 401)
	status(req("POST", "/api/v1/sms/history-import", "{}", "", "", nil), 401)
	login := req("POST", "/api/v1/login", `{"password":"`+pass+`"}`, "", "", nil)
	var auth struct {
		CSRF string `json:"csrf"`
	}
	if err = json.NewDecoder(login.Body).Decode(&auth); err != nil {
		t.Fatal(err)
	}
	status(login, 200)
	cookies := login.Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("bad session cookie")
	}
	c := cookies[0]
	const recovery = "/api/v1/calls/recover"
	const confirm = `{"generation":"synthetic-generation","both_ended":true}`
	status(req("POST", recovery, confirm, "", "", nil), 401)
	status(req("POST", recovery, confirm, "", "", c), 403)
	status(req("POST", recovery, `{"generation":"synthetic-generation"}`, auth.CSRF, "", c), 400)
	status(req("POST", recovery, `{"generation":"stale","both_ended":true}`, auth.CSRF, "", c), 409)
	status(req("POST", recovery, confirm, auth.CSRF, "", c), 202)
	modem := req("GET", "/api/v1/modem/status", "", "", "", c)
	var snapshot map[string]string
	if err = json.NewDecoder(modem.Body).Decode(&snapshot); err != nil || snapshot["generation"] != "synthetic-generation" {
		t.Fatal("invalid modem snapshot", err)
	}
	status(modem, 200)
	if err = db.SaveContact(context.Background(), smsstore.Contact{Peer: "10086", Label: "移动客服"}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.RecordCall(context.Background(), "in", "answered", "10086", time.UnixMilli(1700000000000), 17*time.Second); err != nil {
		t.Fatal(err)
	}
	callsRes := req("GET", "/api/v1/calls", "", "", "", c)
	var callRows []smsstore.CallEntry
	if err = json.NewDecoder(callsRes.Body).Decode(&callRows); err != nil || len(callRows) != 1 || callRows[0].Label != "移动客服" || callRows[0].DurationMS != 17000 {
		t.Fatalf("invalid /api/v1/calls response: %#v, err=%v", callRows, err)
	}
	status(callsRes, 200)
	status(req("GET", "/api/v1/calls?before=0", "", "", "", c), 400)
	status(req("POST", "/api/v1/sms/send", "{}", "", "", c), 403)
	status(req("POST", "/api/v1/sms/history-import", "{}", auth.CSRF, "", c), 403)
	r := httptest.NewRequest("POST", "http://localhost/api/v1/sms/send", nil)
	r.AddCookie(c)
	r.Header.Set("Origin", "https://not-my-gateway.example")
	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, r)
	if rec.Code != 403 {
		t.Fatal(rec.Code)
	}
	const sms = `{"number":"10001","text":"合成测试"}`
	const key = "mock-test-idempotency"
	status(req("POST", "/api/v1/sms/send", sms, auth.CSRF, key, c), 202)
	status(req("POST", "/api/v1/sms/send", sms, auth.CSRF, key, c), 429)
	var streams []*http.Response
	defer func() {
		for _, s := range streams {
			s.Body.Close()
		}
	}()
	for range 4 {
		stream := req("GET", "/api/v1/events", "", "", "", c)
		if stream.StatusCode != 200 || stream.Header.Get("Cache-Control") != "no-store" {
			t.Fatal(stream.StatusCode)
		}
		streams = append(streams, stream)
	}
	status(req("GET", "/api/v1/events", "", "", "", c), 503)
	status(req("POST", "/api/v1/logout", "{}", auth.CSRF, "", c), 200)
	status(req("GET", "/api/v1/sms/messages", "", "", "", c), 401)
}
