package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed index.html app.js
var assets embed.FS

type labHTTP struct {
	host     string
	httpKey  [32]byte
	password [32]byte
	media    *lab
}

const cookieName = "usb4g_rtc_lab"

func run() error {
	listen := flag.String("listen", "127.0.0.1:18989", "literal IPv4 loopback host:port")
	passwordFile := flag.String("password-file", "", "regular private 0600 file containing a lab password of at least 16 characters")
	mockMode := flag.Bool("mock-sip", false, "route audio through the built-in synthetic SIP/RTP echo; never dials a real destination")
	flag.Parse()
	host, port, err := net.SplitHostPort(*listen)
	n, parseErr := strconv.Atoi(port)
	if err != nil || parseErr != nil || host != "127.0.0.1" || n < 1024 || n > 65535 {
		return errors.New("listen must be literal 127.0.0.1 with an unprivileged port")
	}
	pw, err := readPassword(*passwordFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	media, err := newLab(ctx)
	if err != nil {
		return err
	}
	if *mockMode {
		fixture, err := newMockSIP()
		if err != nil {
			return errors.New("cannot start synthetic SIP fixture")
		}
		defer fixture.close()
		media.mock = fixture
		incoming, err := newIncoming(media, fixture)
		if err != nil {
			return errors.New("mock SIP REGISTER failed")
		}
		defer incoming.close()
		media.incoming = incoming
	}
	defer media.close()
	handler, err := newLabHTTP(*listen, pw, media)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", *listen)
	if err != nil {
		return err
	}
	server := http.Server{Handler: handler, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Printf("mock-only WebRTC lab URL http://%s (no modem or telephone calls)", *listen)
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		ctx, end := context.WithTimeout(context.Background(), 2*time.Second)
		defer end()
		return server.Shutdown(ctx)
	}
}
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func readPassword(path string) (string, error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0077 != 0 {
		return "", errors.New("provide a regular private lab password file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("cannot open lab password file")
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) || after.Mode().Perm()&0077 != 0 {
		return "", errors.New("lab password file changed")
	}
	b, err := io.ReadAll(io.LimitReader(file, 257))
	value := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if err != nil || len(value) < 16 || len(b) > 256 || strings.ContainsAny(value, "\r\n\x00") {
		return "", errors.New("lab password must be a single line of at least 16 characters")
	}
	return value, nil
}
func newLabHTTP(host, password string, media *lab) (*labHTTP, error) {
	h := &labHTTP{host: host, password: sha256.Sum256([]byte(password)), media: media}
	if _, err := rand.Read(h.httpKey[:]); err != nil {
		return nil, err
	}
	return h, nil
}
func (h *labHTTP) mac(purpose, value string) string {
	mac := hmac.New(sha256.New, h.httpKey[:])
	_, _ = io.WriteString(mac, purpose+"\x00"+value)
	return hex.EncodeToString(mac.Sum(nil))
}
func (h *labHTTP) owner(r *http.Request) string {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	owner, sig, ok := strings.Cut(cookie.Value, ".")
	if !ok || len(owner) != 32 || len(sig) != 64 || !hmac.Equal([]byte(sig), []byte(h.mac("session", owner))) {
		return ""
	}
	return owner
}
func (h *labHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	w.Header().Set("Permissions-Policy", "microphone=(self), camera=()")
	peer, _, e := net.SplitHostPort(r.RemoteAddr)
	if e != nil || peer != "127.0.0.1" || r.Host != h.host || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Forwarded-For") != "" {
		result(w, 403, map[string]string{"error": "loopback_only"})
		return
	}
	user, pw, ok := r.BasicAuth()
	candidate := sha256.Sum256([]byte(pw))
	if !ok || user != "lab" || subtle.ConstantTimeCompare(h.password[:], candidate[:]) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="USB4G local mock lab"`)
		result(w, 401, map[string]string{"error": "authentication_required"})
		return
	}
	origin := "http://" + h.host
	presented := r.Header.Get("Origin")
	if presented != "" && presented != origin || r.Method == "POST" && presented != origin {
		result(w, 403, map[string]string{"error": "wrong_origin"})
		return
	}
	if r.Method == "GET" && (r.URL.Path == "/" || r.URL.Path == "/app.js") {
		path, kind := "index.html", "text/html; charset=utf-8"
		if r.URL.Path == "/app.js" {
			path, kind = "app.js", "text/javascript; charset=utf-8"
		}
		content, err := assets.ReadFile(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", kind)
		_, _ = w.Write(content)
		return
	}
	owner := h.owner(r)
	if r.Method == "GET" && r.URL.Path == "/api/session" {
		if owner == "" {
			var id [16]byte
			if _, err := rand.Read(id[:]); err != nil {
				result(w, 503, map[string]string{"error": "unavailable"})
				return
			}
			owner = hex.EncodeToString(id[:])
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: owner + "." + h.mac("session", owner), Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		}
		result(w, 200, map[string]any{"csrf": h.mac("csrf", owner), "mock_sip": h.media.mock != nil})
		return
	}
	if h.media.incoming != nil && r.Method == "GET" && r.URL.Path == "/api/ring" {
		if owner == "" {
			result(w, 403, map[string]string{"error": "session"})
			return
		}
		result(w, 200, map[string]string{"id": h.media.pending(owner)})
		return
	}
	if r.Method != "POST" || (r.URL.Path != "/api/offer" && r.URL.Path != "/api/end" && r.URL.Path != "/api/ring" && r.URL.Path != "/api/reject" && r.URL.Path != "/api/answer") {
		http.NotFound(w, r)
		return
	}
	if owner == "" || !hmac.Equal([]byte(r.Header.Get("X-CSRF-Token")), []byte(h.mac("csrf", owner))) {
		result(w, 403, map[string]string{"error": "csrf"})
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		result(w, 415, map[string]string{"error": "json_required"})
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	request, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if r.URL.Path == "/api/ring" || r.URL.Path == "/api/reject" || r.URL.Path == "/api/answer" {
		if h.media.incoming == nil {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/api/ring":
			var empty struct{}
			if dec.Decode(&empty) != nil || dec.Decode(new(any)) != io.EOF {
				result(w, 400, map[string]string{"error": "invalid_input"})
				return
			}
			ring, err := h.media.simulateIncoming(request, owner, defaultRing)
			if err != nil {
				mockRingError(w, err)
				return
			}
			result(w, 200, map[string]string{"id": ring.id})
		case "/api/reject":
			var in struct {
				ID string `json:"id"`
			}
			if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || len(in.ID) != 32 {
				result(w, 400, map[string]string{"error": "invalid_id"})
				return
			}
			if err := h.media.rejectIncoming(owner, in.ID); err != nil {
				mockRingError(w, err)
				return
			}
			result(w, 200, map[string]bool{"ok": true})
		case "/api/answer":
			var in struct {
				ID  string `json:"id"`
				SDP string `json:"sdp"`
			}
			if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || len(in.ID) != 32 {
				result(w, 400, map[string]string{"error": "invalid_input"})
				return
			}
			answer, err := h.media.offerIncoming(request, owner, in.ID, in.SDP)
			if err != nil {
				mockRingError(w, err)
				return
			}
			result(w, 200, answer)
		}
		return
	}
	if r.URL.Path == "/api/offer" {
		var offer struct {
			SDP string `json:"sdp"`
		}
		if dec.Decode(&offer) != nil || dec.Decode(new(any)) != io.EOF {
			result(w, 400, map[string]string{"error": "invalid_input"})
			return
		}
		answer, err := h.media.offer(request, owner, offer.SDP)
		switch {
		case errors.Is(err, errBusy):
			result(w, 409, map[string]string{"error": "busy"})
		case err != nil:
			result(w, 400, map[string]string{"error": "invalid_audio_offer"})
		default:
			result(w, 200, answer)
		}
		return
	}
	var end struct {
		ID string `json:"id"`
	}
	if dec.Decode(&end) != nil || dec.Decode(new(any)) != io.EOF || len(end.ID) != 32 {
		result(w, 400, map[string]string{"error": "invalid_id"})
		return
	}
	if err := h.media.end(owner, end.ID); err != nil {
		result(w, 404, map[string]string{"error": "not_found"})
		return
	}
	result(w, 200, map[string]bool{"ok": true})
}
func result(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func mockRingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errBusy):
		result(w, 409, map[string]string{"error": "busy"})
	case errors.Is(err, errNotFound):
		result(w, 404, map[string]string{"error": "not_found"})
	default:
		result(w, 400, map[string]string{"error": "mock_ring_unavailable"})
	}
}
