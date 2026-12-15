//go:build linux || darwin

package smsweb

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"example.com/usb4g/diago-gateway/internal/smspush"
	"example.com/usb4g/diago-gateway/internal/smsstore"
	webpush "github.com/SherClockHolmes/webpush-go"
)

//go:embed assets/*
var files embed.FS

const cookie = "usb4gd_session"
const rounds = 310000

type access struct {
	token  string
	expiry time.Time
}
type Web struct {
	store               *smsstore.Store
	allowSend           bool
	salt, hash          []byte
	static              http.Handler
	mu                  sync.Mutex
	sessions            map[string]access
	nextLogin, nextSend time.Time
	listeners           chan struct{}
	modemStatus         func() any // assigned before the HTTP server starts
	recoverLine         func(string) bool
	historyImport       func(context.Context) (any, error)
	syncInbound         func(context.Context, string) error
	push                *smspush.Service
}

// SetModemStatus attaches an in-memory snapshot provider, never an AT command.
func (web *Web) SetModemStatus(f func() any)         { web.modemStatus = f }
func (web *Web) SetLineRecovery(f func(string) bool) { web.recoverLine = f }

// SetHistoryImport is enabled only by explicit local configuration.
func (web *Web) SetHistoryImport(f func(context.Context) (any, error)) { web.historyImport = f }

// SetInboundSync attaches one explicitly confirmed, generation-bound scan.
func (web *Web) SetInboundSync(f func(context.Context, string) error) { web.syncInbound = f }

// SetPush attaches the optional privately configured sender before serving.
func (web *Web) SetPush(service *smspush.Service) { web.push = service }

func Verifier(password string) (string, error) {
	// The minimum is a floor against empty/trivial secrets, not a strength
	// guarantee: a 9-byte password is brute-forceable, so prefer longer.
	if len(password) < 9 || len(password) > 256 {
		return "", errors.New("web password must be 9–256 bytes")
	}
	salt := make([]byte, 24)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash, err := pbkdf2.Key(sha256.New, password, salt, rounds, 32)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(salt) + ":" + hex.EncodeToString(hash), nil
}

func New(store *smsstore.Store, privateVerifier string, allowSend bool) (*Web, error) {
	info, err := os.Lstat(privateVerifier)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 200 {
		return nil, errors.New("invalid private web verifier file")
	}
	raw, err := os.ReadFile(privateVerifier)
	if err != nil {
		return nil, err
	}
	a, b, ok := strings.Cut(strings.TrimSpace(string(raw)), ":")
	salt, e1 := hex.DecodeString(a)
	hash, e2 := hex.DecodeString(b)
	if !ok || e1 != nil || e2 != nil || len(salt) != 24 || len(hash) != 32 {
		return nil, errors.New("invalid web verifier")
	}
	f, err := fs.Sub(files, "assets")
	if err != nil {
		return nil, err
	}
	return &Web{store: store, allowSend: allowSend, salt: salt, hash: hash, static: http.FileServer(http.FS(f)), sessions: map[string]access{}, listeners: make(chan struct{}, 4)}, nil
}

func (web *Web) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host != "localhost" && host != "127.0.0.1" && host != "::1" && host != "[::1]" {
		fail(w, 403, "loopback_only")
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
		fail(w, 403, "origin")
		return
	}
	if r.URL.Path == "/api/v1/login" && r.Method == http.MethodPost {
		web.login(w, r)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		if r.Method != http.MethodGet || !staticPath(r.URL.Path) {
			fail(w, 404, "not_found")
			return
		}
		switch r.URL.Path {
		case "/manifest.webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json")
		case "/pwa.js", "/sw.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		}
		web.static.ServeHTTP(w, r)
		return
	}
	c, err := r.Cookie(cookie)
	if err != nil {
		fail(w, 401, "login_required")
		return
	}
	web.mu.Lock()
	a, ok := web.sessions[c.Value]
	web.mu.Unlock()
	if !ok || !time.Now().Before(a.expiry) {
		fail(w, 401, "login_required")
		return
	}
	if r.Method != http.MethodGet && subtle.ConstantTimeCompare([]byte(a.token), []byte(r.Header.Get("X-CSRF-Token"))) != 1 {
		fail(w, 403, "csrf")
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sms/history-import":
		if web.historyImport == nil {
			fail(w, 403, "history_import_disabled")
			return
		}
		var in struct {
			Acknowledge string `json:"acknowledge"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Acknowledge != "read_sm_may_mark_read" {
			fail(w, 400, "acknowledgement_required")
			return
		}
		if !web.budget(true) {
			fail(w, 429, "rate_limited")
			return
		}
		result, err := web.historyImport(r.Context())
		if err != nil {
			fail(w, 503, "history_import_incomplete")
			return
		}
		respond(w, 200, result)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sms/reconcile":
		if web.syncInbound == nil {
			fail(w, 403, "sms_reconcile_disabled")
			return
		}
		var in struct {
			Generation  string `json:"generation"`
			Acknowledge string `json:"acknowledge"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Generation == "" || in.Acknowledge != "read_sm_may_mark_read" {
			fail(w, 400, "acknowledgement_required")
			return
		}
		if !web.budget(true) {
			fail(w, 429, "rate_limited")
			return
		}
		// A browser closing cannot interrupt an admitted AT exchange. The
		// independent bound still fences uncertain or stalled transactions.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
		defer cancel()
		if err := web.syncInbound(ctx, in.Generation); err != nil {
			fail(w, 503, "sms_reconcile_incomplete")
			return
		}
		respond(w, 200, map[string]bool{"complete": true})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/calls/recover":
		if web.recoverLine == nil {
			fail(w, 403, "recovery_disabled")
			return
		}
		var in struct {
			Generation string `json:"generation"`
			BothEnded  bool   `json:"both_ended"`
		}
		if !decode(w, r, &in) {
			return
		}
		if !in.BothEnded || in.Generation == "" {
			fail(w, 400, "confirmation_required")
			return
		}
		if !web.recoverLine(in.Generation) {
			fail(w, 409, "recovery_unavailable")
			return
		}
		respond(w, 202, map[string]bool{"pending": true})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/modem/status":
		if web.modemStatus == nil {
			respond(w, 200, nil)
		} else {
			respond(w, 200, web.modemStatus())
		}
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/session":
		respond(w, 200, map[string]any{"csrf": a.token, "send_enabled": web.allowSend})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/push":
		if web.push == nil {
			respond(w, 200, map[string]bool{"enabled": false})
			return
		}
		unread, err := web.store.UnreadCount(r.Context())
		if err != nil {
			fail(w, 503, "push_unavailable")
			return
		}
		respond(w, 200, map[string]any{"enabled": true, "public_key": web.push.PublicKey(), "unread": unread, "device_revision": web.push.Revision()})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/push/register":
		if web.push == nil {
			fail(w, 404, "push_disabled")
			return
		}
		var subscription webpush.Subscription
		if !decode(w, r, &subscription) {
			return
		}
		device, err := web.push.RegisterDevice(subscription)
		if err != nil {
			fail(w, 400, "push_registration_failed")
			return
		}
		respond(w, 200, map[string]any{"ok": true, "device": device})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/push/devices":
		if web.push == nil {
			fail(w, 404, "push_disabled")
			return
		}
		respond(w, 200, web.push.Devices())
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/push/check-in":
		if web.push == nil {
			fail(w, 404, "push_disabled")
			return
		}
		var sub webpush.Subscription
		if !decode(w, r, &sub) {
			return
		}
		device, err := web.push.CheckIn(sub)
		if err != nil {
			fail(w, 400, "push_check_in_failed")
			return
		}
		respond(w, 200, map[string]any{"device": device})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/push/devices/revoke":
		if web.push == nil {
			fail(w, 404, "push_disabled")
			return
		}
		var in struct {
			ID string `json:"id"`
		}
		if !decode(w, r, &in) {
			return
		}
		if err := web.push.Revoke(in.ID); err != nil {
			fail(w, 400, "push_removal_failed")
			return
		}
		respond(w, 200, map[string]bool{"ok": true})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/push/remove":
		if web.push == nil {
			fail(w, 404, "push_disabled")
			return
		}
		var subscription struct {
			Endpoint string `json:"endpoint"`
		}
		if !decode(w, r, &subscription) {
			return
		}
		if err := web.push.Remove(subscription.Endpoint); err != nil {
			fail(w, 400, "push_removal_failed")
			return
		}
		respond(w, 200, map[string]bool{"ok": true})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sms/messages":
		var before int64
		if raw := r.URL.Query().Get("before"); raw != "" {
			before, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || before <= 0 {
				fail(w, 400, "invalid_page")
				return
			}
		}
		q := r.URL.Query()
		direction, peer, search := q.Get("direction"), q.Get("peer"), q.Get("q")
		if (direction != "" && direction != "in" && direction != "out") || len(peer) > 128 || len(search) > 128 {
			fail(w, 400, "invalid_filter")
			return
		}
		rows, err := web.store.FindMessages(r.Context(), before, 30, peer, direction, search)
		if err != nil {
			fail(w, 503, "storage_unavailable")
			return
		}
		respond(w, 200, rows)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sms/conversations":
		var before int64
		if raw := r.URL.Query().Get("before"); raw != "" {
			before, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || before <= 0 {
				fail(w, 400, "invalid_page")
				return
			}
		}
		items, err := web.store.Conversations(r.Context(), before, 30)
		if err != nil {
			fail(w, 503, "storage_unavailable")
			return
		}
		respond(w, 200, items)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/contacts":
		items, err := web.store.Contacts(r.Context())
		if err != nil {
			fail(w, 503, "storage_unavailable")
			return
		}
		respond(w, 200, items)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/calls":
		var before int64
		if raw := r.URL.Query().Get("before"); raw != "" {
			before, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || before <= 0 {
				fail(w, 400, "invalid_page")
				return
			}
		}
		items, err := web.store.Calls(r.Context(), before, 50)
		if err != nil {
			fail(w, 503, "storage_unavailable")
			return
		}
		respond(w, 200, items)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/contacts":
		var c smsstore.Contact
		if !decode(w, r, &c) {
			return
		}
		if err := web.store.SaveContact(r.Context(), c); err != nil {
			fail(w, 400, "contact_not_saved")
			return
		}
		respond(w, 200, map[string]bool{"ok": true})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sms/messages/read":
		var in struct {
			ID int64 `json:"id"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.ID <= 0 {
			fail(w, 400, "invalid_message_id")
			return
		}
		if err := web.store.MarkRead(r.Context(), in.ID); err != nil {
			fail(w, 503, "storage_unavailable")
			return
		}
		respond(w, 200, map[string]bool{"ok": true})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/health":
		respond(w, 200, map[string]any{"ready": true, "send_enabled": web.allowSend})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sms/send":
		web.send(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/events":
		web.events(w, r, a.expiry)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/logout":
		web.mu.Lock()
		delete(web.sessions, c.Value)
		web.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: cookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		respond(w, 200, map[string]bool{"ok": true})
	default:
		fail(w, 404, "not_found")
	}
}
func staticPath(p string) bool {
	switch p {
	case "/", "/app.js", "/style.css", "/manifest.webmanifest", "/icon.svg",
		"/pwa.js", "/sw.js", "/apple-touch-icon.png", "/icon-192.png", "/icon-512.png", "/icon-maskable-512.png":
		return true
	}
	return false
}
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		fail(w, 415, "json_required")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, 400, "invalid_json")
		return false
	}
	return true
}
func respond(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, code int, label string) {
	respond(w, code, map[string]string{"error": label})
}
func (web *Web) budget(send bool) bool {
	web.mu.Lock()
	defer web.mu.Unlock()
	next := &web.nextLogin
	if send {
		next = &web.nextSend
	}
	now := time.Now()
	if now.Before(*next) {
		return false
	}
	*next = now.Add(time.Second)
	return true
}
func (web *Web) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Password) > 256 {
		fail(w, 401, "login_failed")
		return
	}
	if !web.budget(false) {
		fail(w, 429, "rate_limited")
		return
	}
	hash, err := pbkdf2.Key(sha256.New, in.Password, web.salt, rounds, 32)
	if err != nil || subtle.ConstantTimeCompare(hash, web.hash) != 1 {
		fail(w, 401, "login_failed")
		return
	}
	var secret [48]byte
	if _, err = rand.Read(secret[:]); err != nil {
		fail(w, 503, "session_unavailable")
		return
	}
	id := hex.EncodeToString(secret[:24])
	a := access{token: hex.EncodeToString(secret[24:]), expiry: time.Now().Add(30 * time.Minute)}
	web.mu.Lock()
	for k, v := range web.sessions {
		if time.Now().After(v.expiry) {
			delete(web.sessions, k)
		}
	}
	if len(web.sessions) >= 32 {
		web.mu.Unlock()
		fail(w, 503, "session_limit")
		return
	}
	web.sessions[id] = a
	web.mu.Unlock()
	// Deliberately restricted to plain HTTP loopback. Before enabling a remote
	// origin, terminate HTTPS and require Secure cookies with an explicit origin.
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: id, Path: "/", MaxAge: 1800, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	respond(w, 200, map[string]any{"csrf": a.token, "send_enabled": web.allowSend})
}
func (web *Web) send(w http.ResponseWriter, r *http.Request) {
	if !web.allowSend {
		fail(w, 403, "send_disabled")
		return
	}
	var in struct {
		Number string `json:"number"`
		Text   string `json:"text"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !web.budget(true) {
		fail(w, 429, "rate_limited")
		return
	}
	id, err := web.store.Enqueue(r.Context(), r.Header.Get("Idempotency-Key"), in.Number, in.Text)
	if errors.Is(err, smsstore.ErrConflict) {
		fail(w, 409, "idempotency_conflict")
		return
	}
	if err != nil {
		fail(w, 400, "enqueue_failed")
		return
	}
	respond(w, 202, map[string]int64{"id": id})
}
func (web *Web) events(w http.ResponseWriter, r *http.Request, expiry time.Time) {
	select {
	case web.listeners <- struct{}{}:
		defer func() { <-web.listeners }()
	default:
		fail(w, 503, "listener_limit")
		return
	}
	ctl := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	if _, ok := w.(http.Flusher); !ok {
		fail(w, 503, "stream_unavailable")
		return
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	c, _ := r.Cookie(cookie)
	write := func(text string) bool {
		if ctl.SetWriteDeadline(time.Now().Add(2*time.Second)) != nil {
			return false
		}
		_, err := fmt.Fprint(w, text)
		return err == nil && ctl.Flush() == nil
	}
	last := web.store.Revision()
	var lastPush uint64
	if web.push != nil {
		lastPush = web.push.Revision()
	}
	var lastModem string
	if web.modemStatus != nil {
		data, _ := json.Marshal(web.modemStatus())
		lastModem = string(data)
	}
	if !write("event: refresh\ndata: {}\n\n") {
		return
	}
	beats := 0
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			web.mu.Lock()
			_, active := web.sessions[c.Value]
			web.mu.Unlock()
			if !active || time.Now().After(expiry) {
				return
			}
			n := web.store.Revision()
			modemChanged := false
			if web.modemStatus != nil {
				data, _ := json.Marshal(web.modemStatus())
				next := string(data)
				modemChanged = next != lastModem
				lastModem = next
			}
			beats++
			pushChanged := false
			if web.push != nil {
				next := web.push.Revision()
				pushChanged = next != lastPush
				lastPush = next
			}
			if n != last || modemChanged || pushChanged {
				if !write("event: refresh\ndata: {}\n\n") {
					return
				}
				last = n
				beats = 0
			} else if beats >= 15 {
				if !write(": keepalive\n\n") {
					return
				}
				beats = 0
			}
		}
	}
}
