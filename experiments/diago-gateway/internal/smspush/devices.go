//go:build linux || darwin

package smspush

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const seenInterval = 15 * time.Minute

// The embedded fields preserve the shape read by Phase 3/4 binaries.
// Older writers may discard metadata, but still retain working subscriptions.
type enrollment struct {
	webpush.Subscription
	ID         string `json:"id,omitempty"`
	LastSeenMS int64  `json:"last_seen_ms,omitempty"`
}

type Device struct {
	ID         string `json:"id"`
	LastSeenMS int64  `json:"last_seen_ms"`
}

func (e enrollment) summary() Device { return Device{ID: e.ID, LastSeenMS: e.LastSeenMS} }
func (e enrollment) sameDelivery(other enrollment) bool {
	return e.ID == other.ID && e.Subscription == other.Subscription
}

func validDeviceID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func newDeviceID(existing []enrollment) (string, error) {
	for attempt := 0; attempt < 4; attempt++ {
		var bytes [16]byte
		if _, err := rand.Read(bytes[:]); err != nil {
			return "", err
		}
		id, unique := hex.EncodeToString(bytes[:]), true
		for _, device := range existing {
			if device.ID == id {
				unique = false
				break
			}
		}
		if unique {
			return id, nil
		}
	}
	return "", errors.New("cannot assign unique Web Push device ID")
}

// Open invokes this before serving. Legacy subscriptions are retained and
// get stable IDs; their last-seen time remains unknown until check-in.
func (s *Service) migrateDevices() error {
	next, changed := s.state, false
	next.Devices = append([]enrollment(nil), s.state.Devices...)
	for i := range next.Devices {
		if next.Devices[i].ID != "" {
			continue
		}
		id, err := newDeviceID(next.Devices)
		if err != nil {
			return err
		}
		next.Devices[i].ID, changed = id, true
	}
	if changed {
		return s.persist(next)
	}
	return nil
}

func (s *Service) Devices() []Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Device, 0, len(s.state.Devices))
	for _, e := range s.state.Devices {
		out = append(out, e.summary())
	}
	return out
}

func (s *Service) Revision() uint64 { return s.revision.Load() }

func (s *Service) Register(sub webpush.Subscription) error {
	_, err := s.RegisterDevice(sub)
	return err
}

func (s *Service) RegisterDevice(sub webpush.Subscription) (Device, error) {
	if err := validateSubscription(sub); err != nil {
		return Device{}, err
	}
	now := time.Now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.Devices = append([]enrollment(nil), next.Devices...)
	for i, prev := range next.Devices {
		if prev.Endpoint != sub.Endpoint {
			continue
		}
		if prev.Subscription == sub && prev.LastSeenMS > now-seenInterval.Milliseconds() {
			return prev.summary(), nil
		}
		next.Devices[i].Subscription = sub
		next.Devices[i].LastSeenMS = now
		if err := s.persist(next); err != nil {
			return Device{}, err
		}
		if prev.Subscription != sub {
			s.cancelDeliveryLocked(prev)
		}
		return next.Devices[i].summary(), nil
	}
	if len(next.Devices) >= maxDevices {
		return Device{}, errors.New("Web Push device limit reached")
	}
	id, err := newDeviceID(next.Devices)
	if err != nil {
		return Device{}, err
	}
	added := enrollment{Subscription: sub, ID: id, LastSeenMS: now}
	next.Devices = append(next.Devices, added)
	if err := s.persist(next); err != nil {
		return Device{}, err
	}
	return added.summary(), nil
}

// CheckIn never adds or re-enables an enrollment. Equality includes keys so
// another or stale browser registration cannot refresh this device record.
func (s *Service) CheckIn(sub webpush.Subscription) (*Device, error) {
	if err := validateSubscription(sub); err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, e := range s.state.Devices {
		if e.Subscription != sub {
			continue
		}
		if e.LastSeenMS <= now-seenInterval.Milliseconds() {
			e.LastSeenMS = now
			next := s.state
			next.Devices = append([]enrollment(nil), next.Devices...)
			next.Devices[i] = e
			if err := s.persist(next); err != nil {
				return nil, err
			}
		}
		view := e.summary()
		return &view, nil
	}
	return nil, nil
}

func (s *Service) Revoke(id string) error {
	if !validDeviceID(id) {
		return errors.New("invalid Web Push device ID")
	}
	return s.removeMatching(func(e enrollment) bool { return e.ID == id })
}

// Remove preserves the legacy browser opt-out route.
func (s *Service) Remove(endpoint string) error {
	if _, err := endpointURL(endpoint); err != nil {
		return err
	}
	return s.removeMatching(func(e enrollment) bool { return e.Endpoint == endpoint })
}

func (s *Service) removeMatching(match func(enrollment) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, e := range s.state.Devices {
		if !match(e) {
			continue
		}
		next := s.state
		next.Devices = append([]enrollment(nil), s.state.Devices[:i]...)
		next.Devices = append(next.Devices, s.state.Devices[i+1:]...)
		if err := s.persist(next); err != nil {
			return err
		}
		s.cancelDeliveryLocked(e)
		return nil
	}
	return nil
}

func (s *Service) isActiveLocked(device enrollment) bool {
	for _, current := range s.state.Devices {
		if current.sameDelivery(device) {
			return true
		}
	}
	return false
}
func (s *Service) isActive(device enrollment) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isActiveLocked(device)
}

type deliveryLease struct{ cancel context.CancelFunc }

func (s *Service) cancelDeliveryLocked(device enrollment) {
	for lease, current := range s.leases {
		if current.sameDelivery(device) {
			lease.cancel()
		}
	}
}

var errDeviceRevoked = errors.New("Web Push enrollment revoked")

type dispatchClient struct {
	service *Service
	device  enrollment
}

// Recheck at the HTTP boundary, after encryption. Revocation is serialized
// with request admission, but never waits on a network lock. An admitted
// request is canceled when possible and cannot undo a provider receipt.
func (c dispatchClient) Do(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	s := c.service
	lease := &deliveryLease{cancel: cancel}
	s.mu.Lock()
	if !s.isActiveLocked(c.device) || ctx.Err() != nil {
		s.mu.Unlock()
		return nil, errDeviceRevoked
	}
	s.leases[lease] = c.device
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.leases, lease)
		s.mu.Unlock()
	}()
	if ctx.Err() != nil {
		return nil, errDeviceRevoked
	}
	return s.client.Do(req.WithContext(ctx))
}
