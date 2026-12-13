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

	"example.com/usb4g/diago-gateway/internal/smsstore"
)

func TestHistoryAPIRequiresAuthenticationCSRFAndAcknowledgement(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := smsstore.Open(context.Background(), filepath.Join(dir, "sms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	verify, err := Verifier("synthetic-password-example")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "verifier")
	if err = os.WriteFile(path, []byte(verify), 0600); err != nil {
		t.Fatal(err)
	}
	web, err := New(store, path, false)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	web.SetHistoryImport(func(context.Context) (any, error) { calls++; return map[string]int{"records": 5}, nil })
	request := func(path, body, csrf string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://localhost"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		return w
	}
	const ack = `{"acknowledge":"read_sm_may_mark_read"}`
	if w := request("/api/v1/sms/history-import", ack, "", nil); w.Code != 401 || calls != 0 {
		t.Fatal("unauthenticated import")
	}
	login := request("/api/v1/login", `{"password":"synthetic-password-example"}`, "", nil)
	var session struct {
		CSRF string `json:"csrf"`
	}
	if err = json.Unmarshal(login.Body.Bytes(), &session); err != nil || login.Code != 200 {
		t.Fatal("login", err)
	}
	cookie := login.Result().Cookies()[0]
	if w := request("/api/v1/sms/history-import", ack, "", cookie); w.Code != 403 || calls != 0 {
		t.Fatal("missing CSRF")
	}
	if w := request("/api/v1/sms/history-import", `{}`, session.CSRF, cookie); w.Code != 400 || calls != 0 {
		t.Fatal("missing acknowledgement")
	}
	if w := request("/api/v1/sms/history-import", ack, session.CSRF, cookie); w.Code != 200 || calls != 1 {
		t.Fatal("authorized import did not run")
	}
}
