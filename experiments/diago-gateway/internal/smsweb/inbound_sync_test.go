//go:build linux || darwin

package smsweb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInboundSyncRequiresSessionCSRFAndExplicitConfirmation(t *testing.T) {
	calls := 0
	web := &Web{sessions: map[string]access{"cookie": {token: "csrf", expiry: time.Now().Add(time.Hour)}}, syncInbound: func(ctx context.Context, g string) error {
		calls++
		if g != "generation" || ctx.Err() != nil {
			t.Fatal("invalid callback")
		}
		return nil
	}}
	do := func(body string, session, csrf bool) int {
		r := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/sms/reconcile", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if session {
			r.AddCookie(&http.Cookie{Name: cookie, Value: "cookie"})
		}
		if csrf {
			r.Header.Set("X-CSRF-Token", "csrf")
		}
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		return w.Code
	}
	valid := `{"generation":"generation","acknowledge":"read_sm_may_mark_read"}`
	if got := do(valid, false, false); got != 401 {
		t.Fatal(got)
	}
	if got := do(valid, true, false); got != 403 {
		t.Fatal(got)
	}
	if got := do(`{"generation":"generation"}`, true, true); got != 400 {
		t.Fatal(got)
	}
	if got := do(`{"generation":"generation","acknowledge":"read_sm_may_mark_read","extra":1}`, true, true); got != 400 {
		t.Fatal(got)
	}
	if calls != 0 {
		t.Fatal("callback reached without confirmation")
	}
	if got := do(valid, true, true); got != 200 || calls != 1 {
		t.Fatal(got, calls)
	}
	if got := do(valid, true, true); got != 429 || calls != 1 {
		t.Fatal("rate limit failed", got, calls)
	}
}
