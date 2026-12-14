//go:build linux || darwin

package smsweb

import (
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPWAPublicAssetsKeepPrivateAPIsUnauthenticated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "verifier")
	verifier, err := Verifier("pwa-synthetic-test-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(verifier), 0600); err != nil {
		t.Fatal(err)
	}
	web, err := New(nil, path, false)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path, contentType string, status int) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		web.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil))
		if res.Code != status || !strings.HasPrefix(res.Header().Get("Content-Type"), contentType) {
			t.Fatalf("%s: status=%d content-type=%q", path, res.Code, res.Header().Get("Content-Type"))
		}
		if res.Header().Get("Cache-Control") != "no-store" || res.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s: privacy or MIME guard missing: %v", path, res.Header())
		}
		return res
	}
	page := get("/", "text/html", http.StatusOK).Body.String()
	for _, link := range []string{`href="/manifest.webmanifest"`, `href="/apple-touch-icon.png"`, `src="/pwa.js"`} {
		if !strings.Contains(page, link) {
			t.Errorf("install page missing %s", link)
		}
	}
	manifestRes := get("/manifest.webmanifest", "application/manifest+json", http.StatusOK)
	var manifest struct {
		ID       string                                       `json:"id"`
		Scope    string                                       `json:"scope"`
		StartURL string                                       `json:"start_url"`
		Display  string                                       `json:"display"`
		Icons    []struct{ Src, Sizes, Purpose, Type string } `json:"icons"`
	}
	if err := json.Unmarshal(manifestRes.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ID != "/" || manifest.Scope != "/" || manifest.StartURL != "/" || manifest.Display != "standalone" {
		t.Fatalf("bad install manifest: %+v", manifest)
	}
	want := map[string]struct {
		size    string
		purpose string
	}{
		"/icon-192.png":          {"192x192", "any"},
		"/icon-512.png":          {"512x512", "any"},
		"/icon-maskable-512.png": {"512x512", "maskable"},
	}
	for _, icon := range manifest.Icons {
		entry, ok := want[icon.Src]
		if !ok || icon.Type != "image/png" || icon.Sizes != entry.size || icon.Purpose != entry.purpose {
			t.Fatalf("bad manifest icon: %+v", icon)
		}
		res := get(icon.Src, "image/png", http.StatusOK)
		conf, err := png.DecodeConfig(res.Body)
		if err != nil || (entry.size == "192x192" && (conf.Width != 192 || conf.Height != 192)) ||
			(entry.size == "512x512" && (conf.Width != 512 || conf.Height != 512)) {
			t.Fatalf("%s: bad PNG size %dx%d (%v)", icon.Src, conf.Width, conf.Height, err)
		}
		delete(want, icon.Src)
	}
	if len(want) != 0 {
		t.Fatalf("missing manifest icons: %v", want)
	}
	touch := get("/apple-touch-icon.png", "image/png", http.StatusOK)
	if conf, err := png.DecodeConfig(touch.Body); err != nil || conf.Width != 180 || conf.Height != 180 {
		t.Fatalf("bad home screen icon size %dx%d (%v)", conf.Width, conf.Height, err)
	}
	get("/sw.js", "text/javascript", http.StatusOK)
	get("/pwa.js", "text/javascript", http.StatusOK)
	for _, path := range []string{"/api/v1/session", "/api/v1/sms/messages", "/api/v1/contacts", "/api/v1/calls", "/api/v1/events"} {
		get(path, "application/json", http.StatusUnauthorized)
	}
	get("/pwa.test.cjs", "application/json", http.StatusNotFound)
}
