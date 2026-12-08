// Package registrar provides an in-memory SIP registrar binding store.
// It contains no network or modem side effects; callers authenticate and
// validate REGISTER transactions before applying updates.
package registrar

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrInvalidRegistration = errors.New("invalid registration")
	ErrStaleCSeq           = errors.New("stale REGISTER CSeq")
	ErrTooManyContacts     = errors.New("registrar contact limit exceeded")
)

type ContactUpdate struct {
	URI            string
	Received       string
	ExpiresSeconds int
	ExpiresSet     bool
	Instance       string
	RegID          string
}

type RegisterRequest struct {
	AOR            string
	CallID         string
	CSeq           uint32
	ExpiresSeconds int
	Wildcard       bool
	Contacts       []ContactUpdate
}

type Binding struct {
	AOR       string
	URI       string
	Received  string
	CallID    string
	CSeq      uint32
	ExpiresAt time.Time
	Instance  string
	RegID     string
}

type callSequence struct {
	seq       uint32
	expiresAt time.Time
}

type Store struct {
	mu          sync.Mutex
	contacts    map[string]map[string]Binding
	sequences   map[string]map[string]callSequence
	maxLifetime time.Duration
	maxContacts int
	now         func() time.Time
}

func New(maxLifetime time.Duration, maxContacts int) (*Store, error) {
	if maxLifetime <= 0 || maxLifetime > 24*time.Hour || maxContacts < 1 || maxContacts > 128 {
		return nil, ErrInvalidRegistration
	}
	return &Store{
		contacts: make(map[string]map[string]Binding), sequences: make(map[string]map[string]callSequence),
		maxLifetime: maxLifetime, maxContacts: maxContacts, now: time.Now,
	}, nil
}

// NormalizeAOR uses a case-sensitive user part and a case-insensitive host.
func NormalizeAOR(user, host string) (string, error) {
	if user == "" || host == "" || strings.ContainsAny(user+host, "\r\n\x00<> \t") {
		return "", ErrInvalidRegistration
	}
	return user + "@" + strings.ToLower(host), nil
}

// Register applies a full authenticated REGISTER transaction atomically.
// A per-contact expires parameter overrides the request-level Expires value.
func (s *Store) Register(req RegisterRequest) ([]Binding, error) {
	if req.AOR == "" || len(req.AOR) > 512 || strings.ContainsAny(req.AOR, "\r\n\x00") || req.CallID == "" || len(req.CallID) > 255 || strings.ContainsAny(req.CallID, "\r\n\x00") || req.CSeq == 0 || req.ExpiresSeconds < 0 {
		return nil, ErrInvalidRegistration
	}
	if req.Wildcard {
		if len(req.Contacts) != 0 || req.ExpiresSeconds != 0 {
			return nil, ErrInvalidRegistration
		}
	} else if len(req.Contacts) == 0 || len(req.Contacts) > s.maxContacts {
		return nil, ErrInvalidRegistration
	}

	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)

	seqs := s.sequences[req.AOR]
	if prior, ok := seqs[req.CallID]; ok && req.CSeq <= prior.seq {
		return nil, ErrStaleCSeq
	}

	updated := cloneBindings(s.contacts[req.AOR])
	seen := make(map[string]struct{}, len(req.Contacts))
	for _, c := range req.Contacts {
		if c.URI == "" || len(c.URI) > 1024 || len(c.Received) > 256 || strings.ContainsAny(c.URI+c.Received, "\r\n\x00") {
			return nil, ErrInvalidRegistration
		}
		if _, ok := seen[c.URI]; ok {
			return nil, ErrInvalidRegistration
		}
		seen[c.URI] = struct{}{}
		expires := req.ExpiresSeconds
		if c.ExpiresSet {
			expires = c.ExpiresSeconds
		}
		if expires < 0 {
			return nil, ErrInvalidRegistration
		}
		if expires == 0 {
			delete(updated, c.URI)
			continue
		}
		lifetime := time.Duration(expires) * time.Second
		if lifetime > s.maxLifetime {
			lifetime = s.maxLifetime
		}
		updated[c.URI] = Binding{
			AOR: req.AOR, URI: c.URI, Received: c.Received, CallID: req.CallID, CSeq: req.CSeq,
			ExpiresAt: now.Add(lifetime), Instance: c.Instance, RegID: c.RegID,
		}
	}
	if req.Wildcard {
		updated = nil
	}
	if len(updated) > s.maxContacts {
		return nil, ErrTooManyContacts
	}
	if len(updated) == 0 {
		delete(s.contacts, req.AOR)
	} else {
		s.contacts[req.AOR] = updated
	}
	if s.sequences[req.AOR] == nil {
		s.sequences[req.AOR] = make(map[string]callSequence)
	}
	sequenceExpiry := now.Add(s.maxLifetime)
	for _, b := range updated {
		if b.ExpiresAt.After(sequenceExpiry) {
			sequenceExpiry = b.ExpiresAt
		}
	}
	s.sequences[req.AOR][req.CallID] = callSequence{seq: req.CSeq, expiresAt: sequenceExpiry}
	return sortedBindings(updated), nil
}

// Lookup returns the active bindings for an address-of-record.
func (s *Store) Lookup(aor string) []Binding {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	return sortedBindings(s.contacts[aor])
}

// LookupUser returns active contacts for one authenticated account regardless
// of the host part used in its REGISTER AOR. Results are deterministic; routing
// callers must still validate every destination against their LAN policy.
func (s *Store) LookupUser(user string) []Binding {
	if user == "" || strings.ContainsAny(user, "@\r\n\x00") {
		return nil
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	prefix := user + "@"
	out := make([]Binding, 0)
	for aor, contacts := range s.contacts {
		if !strings.HasPrefix(aor, prefix) {
			continue
		}
		for _, binding := range contacts {
			out = append(out, binding)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AOR != out[j].AOR {
			return out[i].AOR < out[j].AOR
		}
		return out[i].URI < out[j].URI
	})
	return out
}

// Snapshot returns active bindings grouped by AOR; callers should avoid
// exposing received addresses or full Contact URIs in unauthenticated APIs.
func (s *Store) Snapshot() map[string][]Binding {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	out := make(map[string][]Binding, len(s.contacts))
	for aor, contacts := range s.contacts {
		out[aor] = sortedBindings(contacts)
	}
	return out
}

// Run periodically expires bindings until ctx is canceled.
func (s *Store) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			s.pruneLocked(s.now())
			s.mu.Unlock()
		}
	}
}

func (s *Store) pruneLocked(now time.Time) {
	for aor, contacts := range s.contacts {
		for uri, b := range contacts {
			if !b.ExpiresAt.After(now) {
				delete(contacts, uri)
			}
		}
		if len(contacts) == 0 {
			delete(s.contacts, aor)
		}
	}
	for aor, seqs := range s.sequences {
		for callID, seq := range seqs {
			if !seq.expiresAt.After(now) {
				delete(seqs, callID)
			}
		}
		if len(seqs) == 0 {
			delete(s.sequences, aor)
		}
	}
}

func cloneBindings(in map[string]Binding) map[string]Binding {
	out := make(map[string]Binding, len(in)+1)
	for uri, binding := range in {
		out[uri] = binding
	}
	return out
}

func sortedBindings(in map[string]Binding) []Binding {
	out := make([]Binding, 0, len(in))
	for _, binding := range in {
		out = append(out, binding)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URI < out[j].URI })
	return out
}
