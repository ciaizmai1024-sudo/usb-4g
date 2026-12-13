// Package lanweb exposes the loopback-only UI through a restricted TLS proxy.
package lanweb

import (
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
)

// New requires a literal IP:port frontend, a specific client subnet, and a
// literal loopback backend. It never trusts forwarded headers from clients.
func New(frontend string, network netip.Prefix, backend string) (http.Handler, error) {
	host, port, err := net.SplitHostPort(frontend)
	if err != nil || port == "" {
		return nil, errors.New("frontend must be IP:port")
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() || !ip.IsPrivate() {
		return nil, errors.New("frontend must be a private IPv4 address")
	}
	if !network.IsValid() || !network.Addr().Is4() || !network.Contains(ip) {
		return nil, errors.New("invalid client subnet")
	}
	private := false
	for _, block := range []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16")} {
		if network.Bits() >= block.Bits() && block.Contains(network.Masked().Addr()) {
			private = true
		}
	}
	if !private {
		return nil, errors.New("client subnet must be private")
	}
	bh, bp, err := net.SplitHostPort(backend)
	if err != nil || bh != "127.0.0.1" || bp == "" {
		return nil, errors.New("backend must be IPv4 loopback")
	}
	target := &url.URL{Scheme: "http", Host: backend}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Director = func(r *http.Request) {
		r.URL.Scheme = "http"
		r.URL.Host = backend
		r.Host = backend
		r.Header.Del("Forwarded")
		r.Header.Del("X-Forwarded-Host")
		r.Header.Del("X-Forwarded-Proto")
		r.Header.Del("X-Forwarded-For")
		if r.Header.Get("Origin") != "" {
			r.Header.Set("Origin", "http://"+backend)
		}
	}
	proxy.ModifyResponse = func(r *http.Response) error {
		cookies := r.Header.Values("Set-Cookie")
		if len(cookies) > 0 {
			r.Header.Del("Set-Cookie")
			for _, c := range cookies {
				if !strings.Contains(strings.ToLower(c), "; secure") {
					c += "; Secure"
				}
				r.Header.Add("Set-Cookie", c)
			}
		}
		r.Header.Set("Strict-Transport-Security", "max-age=86400")
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, e error) {
		http.Error(w, "服务不可用", http.StatusBadGateway)
	}
	origin := "https://" + frontend
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, "forbidden", 403)
			return
		}
		peer, err := netip.ParseAddr(remote)
		if err != nil || !network.Contains(peer.Unmap()) || r.TLS == nil || r.Host != frontend {
			http.Error(w, "forbidden", 403)
			return
		}
		if r.Method != "GET" && r.Method != "POST" {
			http.Error(w, "method", 405)
			return
		}
		o := r.Header.Get("Origin")
		if (o != "" && o != origin) || (r.Method == "POST" && o != origin) {
			http.Error(w, "origin", 403)
			return
		}
		if r.Header.Get("Upgrade") != "" || r.URL.Path == "/api/v1/sms/history-import" {
			http.Error(w, "forbidden", 403)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		proxy.ServeHTTP(w, r)
	}), nil
}
