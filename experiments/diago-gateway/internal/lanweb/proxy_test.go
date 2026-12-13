package lanweb

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestSecurityBoundary(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=Strict")
		w.Header().Set("X-Upstream-Origin", r.Header.Get("Origin"))
		w.WriteHeader(200)
	}))
	defer backend.Close()
	h, err := New("192.168.7.1:8443", netip.MustParsePrefix("192.168.7.0/24"), strings.TrimPrefix(backend.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	req := func(host, remote, origin, method, path string, tlsOn bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://192.168.7.1:8443"+path, strings.NewReader(""))
		r.Host = host
		r.RemoteAddr = remote
		if !tlsOn {
			r.TLS = nil
		} else {
			r.TLS = &tls.ConnectionState{}
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	good := req("192.168.7.1:8443", "192.168.7.2:1234", "https://192.168.7.1:8443", "POST", "/api/v1/login", true)
	if good.Code != 200 || !strings.Contains(good.Header().Get("Set-Cookie"), "; Secure") || good.Header().Get("X-Upstream-Origin") != "http://"+strings.TrimPrefix(backend.URL, "http://") {
		t.Fatal("valid request rejected", good.Code, good.Header())
	}
	for _, w := range []*httptest.ResponseRecorder{req("evil:8443", "192.168.7.2:1", "", "GET", "/", true), req("192.168.7.1:8443", "8.8.8.8:1", "", "GET", "/", true), req("192.168.7.1:8443", "192.168.7.2:1", "https://evil", "POST", "/api/v1/login", true), req("192.168.7.1:8443", "192.168.7.2:1", "", "POST", "/api/v1/login", true), req("192.168.7.1:8443", "192.168.7.2:1", "", "GET", "/", false), req("192.168.7.1:8443", "192.168.7.2:1", "https://192.168.7.1:8443", "POST", "/api/v1/sms/history-import", true)} {
		if w.Code != 403 {
			b, _ := io.ReadAll(w.Result().Body)
			t.Fatal("boundary failed", w.Code, string(b))
		}
	}
}
func TestInvalidConfig(t *testing.T) {
	for _, tc := range []struct{ front, cidr, back string }{{"0.0.0.0:443", "10.0.0.0/8", "127.0.0.1:1"}, {"8.8.8.8:443", "8.0.0.0/8", "127.0.0.1:1"}, {"192.168.1.1:443", "0.0.0.0/0", "127.0.0.1:1"}, {"192.168.1.1:443", "192.168.1.0/24", "192.168.1.2:1"}} {
		if _, e := New(tc.front, netip.MustParsePrefix(tc.cidr), tc.back); e == nil {
			t.Fatal("accepted invalid config", tc)
		}
	}
}
