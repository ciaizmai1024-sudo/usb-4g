//go:build linux || darwin

package smspush

import (
	"context"
	"crypto/ecdh"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

var errSubscription = errors.New("invalid Web Push subscription")

func providerHost(host string) bool {
	return host == "web.push.apple.com" ||
		strings.HasSuffix(host, ".push.apple.com") ||
		host == "fcm.googleapis.com" ||
		host == "updates.push.services.mozilla.com"
}

func endpointURL(value string) (*url.URL, error) {
	if len(value) == 0 || len(value) > 2048 || strings.ContainsAny(value, "\\?#") {
		return nil, errSubscription
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" ||
		u.Host != strings.ToLower(u.Hostname()) || !providerHost(u.Hostname()) || len(u.Path) < 2 {
		return nil, errSubscription
	}
	// All supported provider paths consist of opaque base64url-like segments.
	// Do not permit rewritten/escaped separators, dot segments, or parameters.
	for _, segment := range strings.Split(u.EscapedPath()[1:], "/") {
		if segment == "" {
			return nil, errSubscription
		}
		for _, c := range segment {
			if !('0' <= c && c <= '9' || 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || c == '-' || c == '_' || c == ':') {
				return nil, errSubscription
			}
		}
	}
	if u.Hostname() == "fcm.googleapis.com" && !strings.HasPrefix(u.Path, "/fcm/send/") ||
		u.Hostname() == "updates.push.services.mozilla.com" && !strings.HasPrefix(u.Path, "/wpush/") {
		return nil, errSubscription
	}
	return u, nil
}

func validateSubscription(s webpush.Subscription) error {
	if _, err := endpointURL(s.Endpoint); err != nil {
		return err
	}
	auth, err := base64.RawURLEncoding.DecodeString(s.Keys.Auth)
	if err != nil || len(auth) != 16 {
		return errSubscription
	}
	key, err := base64.RawURLEncoding.DecodeString(s.Keys.P256dh)
	if err != nil || len(key) != 65 {
		return errSubscription
	}
	if _, err := ecdh.P256().NewPublicKey(key); err != nil {
		return errSubscription
	}
	return nil
}

var deniedV4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

func publicV4(a netip.Addr) bool {
	if !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, block := range deniedV4 {
		if block.Contains(a) {
			return false
		}
	}
	return true
}

func providerClient() *http.Client {
	tr := &http.Transport{
		ForceAttemptHTTP2:      true,
		DisableCompression:     true,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  8 * time.Second,
		MaxResponseHeaderBytes: 32 << 10,
		IdleConnTimeout:        30 * time.Second,
		MaxIdleConns:           4,
		// No environment proxy. Resolve once, then dial only a checked literal
		// address so the connector cannot re-resolve a different host/address.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil || port != "443" || !providerHost(host) {
				return nil, errors.New("Web Push provider blocked")
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
			if err != nil {
				return nil, errors.New("Web Push DNS failed")
			}
			for _, ip := range ips {
				if !publicV4(ip.Unmap()) {
					return nil, errors.New("Web Push address blocked")
				}
			}
			dialer := &net.Dialer{Timeout: 5 * time.Second}
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, "tcp4", net.JoinHostPort(ip.Unmap().String(), "443"))
				if err == nil {
					return conn, nil
				}
			}
			return nil, errors.New("Web Push connect failed")
		},
	}
	return &http.Client{
		Transport: tr, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
