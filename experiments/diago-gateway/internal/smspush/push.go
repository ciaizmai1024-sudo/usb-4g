//go:build linux || darwin

// Package smspush sends best-effort, generic Web Push alerts for SMS and calls.
// It never reads message bodies or controls the modem.
package smspush

import (
	"context"
	"crypto/ecdh"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"golang.org/x/sys/unix"
)

const maxDevices = 8
const maxStateSize = 32 << 10
const alertTTL = 180

type state struct {
	PublicKey  string                 `json:"public"`
	PrivateKey string                 `json:"private"`
	Devices    []webpush.Subscription `json:"devices"`
}

// Service is constructed once before web requests and modem events start.
type Service struct {
	mu            sync.Mutex
	path, contact string
	private       *os.File
	state         state
	pending       chan struct{}
	callPending   chan callAlert
	client        webpush.HTTPClient
	warn          func(string)
}

func ValidContact(value string) bool {
	if len(value) == 0 || len(value) > 254 {
		return false
	}
	address, err := mail.ParseAddress(value)
	return err == nil && address.Name == "" && address.Address == value
}

// Open stores only Web Push keys and subscriber capabilities in a sidecar;
// the SMS database schema is unchanged. The database parent must be private.
func Open(path, contact string, warn func(string)) (_ *Service, err error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !ValidContact(contact) {
		return nil, errors.New("invalid Web Push configuration")
	}
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 {
		return nil, errors.New("Web Push storage requires a private directory")
	}
	lock, err := openPrivate(path+".lock", unix.O_RDWR|unix.O_CREAT|unix.O_NONBLOCK)
	if err != nil {
		return nil, errors.New("cannot open Web Push lock")
	}
	defer func() {
		if err != nil {
			_ = lock.Close()
		}
	}()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.New("Web Push storage is already in use")
	}
	srv := &Service{path: path, contact: contact, private: lock, pending: make(chan struct{}, 1), callPending: make(chan callAlert, 16), client: providerClient(), warn: warn}
	data, err := openPrivate(path, unix.O_RDONLY|unix.O_NONBLOCK)
	if errors.Is(err, os.ErrNotExist) {
		srv.state.PrivateKey, srv.state.PublicKey, err = webpush.GenerateVAPIDKeys()
		if err == nil {
			err = srv.persist(srv.state)
		}
		if err != nil {
			return nil, errors.New("cannot initialize Web Push storage")
		}
		return srv, nil
	}
	if err != nil {
		return nil, errors.New("cannot open Web Push storage")
	}
	defer data.Close()
	raw, err := io.ReadAll(io.LimitReader(data, maxStateSize+1))
	if err != nil || len(raw) > maxStateSize || json.Unmarshal(raw, &srv.state) != nil || !validState(srv.state) {
		return nil, errors.New("invalid Web Push storage")
	}
	return srv, nil
}

func openPrivate(path string, flags int) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		_ = f.Close()
		return nil, errors.New("Web Push file must be private and regular")
	}
	return f, nil
}

func validState(s state) bool {
	key, err := base64.RawURLEncoding.DecodeString(s.PrivateKey)
	if err != nil || len(s.Devices) > maxDevices {
		return false
	}
	ecdhKey, err := ecdh.P256().NewPrivateKey(key)
	if err != nil {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(s.PublicKey), []byte(base64.RawURLEncoding.EncodeToString(ecdhKey.PublicKey().Bytes()))) != 1 {
		return false
	}
	seen := make(map[string]bool)
	for _, sub := range s.Devices {
		if validateSubscription(sub) != nil || seen[sub.Endpoint] {
			return false
		}
		seen[sub.Endpoint] = true
	}
	return true
}

func (s *Service) Close() error {
	if c, ok := s.client.(*http.Client); ok {
		c.CloseIdleConnections()
	}
	return s.private.Close()
}

func (s *Service) PublicKey() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.PublicKey
}

func (s *Service) persist(next state) error {
	f, err := os.CreateTemp(filepath.Dir(s.path), ".webpush-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(next)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), s.path); err != nil {
		return err
	}
	// Rename committed: memory must reflect the new file even if syncing its
	// directory is unsupported or fails. Log the durability warning separately.
	s.state = next
	if dir, err := os.Open(filepath.Dir(s.path)); err != nil {
		s.warning("cannot open Web Push directory for sync")
	} else {
		if err := dir.Sync(); err != nil {
			s.warning("Web Push directory sync failed")
		}
		_ = dir.Close()
	}
	return nil
}

func (s *Service) Register(sub webpush.Subscription) error {
	if err := validateSubscription(sub); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.Devices = append([]webpush.Subscription(nil), next.Devices...)
	for i, prev := range next.Devices {
		if prev.Endpoint == sub.Endpoint {
			if sub == prev {
				return nil
			}
			next.Devices[i] = sub
			return s.persist(next)
		}
	}
	if len(next.Devices) >= maxDevices {
		return errors.New("Web Push device limit reached")
	}
	next.Devices = append(next.Devices, sub)
	return s.persist(next)
}

func (s *Service) Remove(endpoint string) error {
	if _, err := endpointURL(endpoint); err != nil {
		return err
	}
	return s.remove(endpoint, nil)
}

// Remove only the stale version if an endpoint was replaced during delivery.
func (s *Service) remove(endpoint string, stale *webpush.Subscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, prev := range s.state.Devices {
		if prev.Endpoint != endpoint || stale != nil && prev != *stale {
			continue
		}
		next := s.state
		next.Devices = append([]webpush.Subscription(nil), next.Devices[:i]...)
		next.Devices = append(next.Devices, s.state.Devices[i+1:]...)
		return s.persist(next)
	}
	return nil
}

func (s *Service) warning(msg string) {
	if s.warn != nil {
		s.warn(msg)
	}
}

// Notify queues a coalescible alert only after a new live SMS is committed.
// It never waits for network or disk and cannot affect call timing.
func (s *Service) Notify() {
	select {
	case s.pending <- struct{}{}:
	default:
	}
}

func (s *Service) Run(ctx context.Context, unread func(context.Context) (int, error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.pending:
			batch, cancel := context.WithTimeout(ctx, time.Minute)
			s.deliver(batch, unread)
			cancel()
		}
	}
}

func (s *Service) deliver(ctx context.Context, unread func(context.Context) (int, error)) {
	s.mu.Lock()
	state := s.state
	state.Devices = append([]webpush.Subscription(nil), state.Devices...)
	s.mu.Unlock()
	if len(state.Devices) == 0 {
		return
	}
	count, err := unread(ctx)
	if err != nil {
		s.warning("Web Push unread count unavailable")
		return
	}
	if count < 1 {
		return
	}
	// No number, contact, SMS text, notification action or arbitrary URL.
	payload, _ := json.Marshal(struct {
		Unread int `json:"unread"`
	}{count})
	for _, subscription := range state.Devices {
		if ctx.Err() != nil {
			return
		}
		s.send(ctx, payload, state, subscription, deliveryOptions{topic: "usb4g-sms", ttl: alertTTL, urgency: webpush.UrgencyNormal})
	}
}

type deliveryOptions struct {
	topic   string
	ttl     int
	urgency webpush.Urgency
	expires time.Time
}

func (s *Service) send(ctx context.Context, payload []byte, keys state, sub webpush.Subscription, options deliveryOptions) {
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		active := false
		for _, current := range s.state.Devices {
			if current == sub {
				active = true
				break
			}
		}
		s.mu.Unlock()
		if !active {
			return
		}
		ttl := options.ttl
		if !options.expires.IsZero() {
			ttl = min(ttl, int(time.Until(options.expires)/time.Second))
			if ttl < 1 || ctx.Err() != nil {
				return
			}
		}
		res, err := webpush.SendNotificationWithContext(ctx, payload, &sub, &webpush.Options{
			HTTPClient: s.client, Subscriber: s.contact, Topic: options.topic, TTL: ttl,
			RecordSize: 256, Urgency: options.urgency,
			VAPIDPublicKey: keys.PublicKey, VAPIDPrivateKey: keys.PrivateKey,
		})
		if err != nil {
			// Unknown transport outcome: don't resend something possibly accepted.
			if ctx.Err() == nil {
				s.warning("Web Push request failed")
			}
			return
		}
		_ = res.Body.Close()
		switch {
		case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
			if err := s.remove(sub.Endpoint, &sub); err != nil {
				s.warning("expired Web Push subscription could not be removed")
			}
			return
		case res.StatusCode >= 200 && res.StatusCode < 300:
			return
		case attempt == 0 && (res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusServiceUnavailable):
			delay, ok := retryDelay(res.Header.Get("Retry-After"), time.Now())
			if ok {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
					continue
				}
			}
		}
		s.warning("Web Push provider did not accept notification")
		return
	}
}

func retryDelay(value string, now time.Time) (time.Duration, bool) {
	if value == "" {
		return 2 * time.Second, true
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 || seconds > 5 {
			return 0, false
		}
		return max(time.Duration(seconds)*time.Second, time.Second), true
	}
	until, err := http.ParseTime(value)
	if err != nil || until.Sub(now) > 5*time.Second {
		return 0, false
	}
	return max(until.Sub(now), time.Second), true
}
