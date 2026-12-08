package registrar

import (
	"errors"
	"testing"
	"time"
)

func newTestStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	s, err := New(120*time.Second, 2)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	return s, &now
}

func TestRegisterStoresMultipleContactsAndClampsExpiry(t *testing.T) {
	s, now := newTestStore(t)
	bindings, err := s.Register(RegisterRequest{AOR: "alice@example.com", CallID: "call-1", CSeq: 1, ExpiresSeconds: 600, Contacts: []ContactUpdate{
		{URI: "sip:alice@192.0.2.10:5062", Received: "192.0.2.10:5062"},
		{URI: "sip:alice@192.0.2.11:5062", Received: "192.0.2.11:5062", ExpiresSet: true, ExpiresSeconds: 30},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 2 || !bindings[0].ExpiresAt.Equal(now.Add(120*time.Second)) || !bindings[1].ExpiresAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("unexpected bindings: %#v", bindings)
	}
	if got := s.Lookup("alice@example.com"); len(got) != 2 {
		t.Fatalf("Lookup returned %d contacts", len(got))
	}
}

func TestLookupUserReturnsContactsAcrossAORHostsDeterministically(t *testing.T) {
	s, _ := newTestStore(t)
	for _, aor := range []string{"alice@example.test", "alice@other.test", "bob@example.test"} {
		_, err := s.Register(RegisterRequest{AOR: aor, CallID: aor, CSeq: 1, ExpiresSeconds: 60,
			Contacts: []ContactUpdate{{URI: "sip:" + aor + ".device@192.0.2.10:5060"}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	got := s.LookupUser("alice")
	if len(got) != 2 || got[0].AOR != "alice@example.test" || got[1].AOR != "alice@other.test" {
		t.Fatalf("LookupUser returned unexpected contacts: %#v", got)
	}
	if got := s.LookupUser("alice@example.test"); len(got) != 0 {
		t.Fatalf("invalid user matched contacts: %#v", got)
	}
}

func TestRegisterRefreshRemoveAndExpireBindings(t *testing.T) {
	s, now := newTestStore(t)
	aor := "alice@example.com"
	uri := "sip:alice@192.0.2.10:5062"
	_, err := s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 1, ExpiresSeconds: 60,
		Contacts: []ContactUpdate{{URI: uri, Received: "192.0.2.10:5062"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 2, ExpiresSeconds: 90,
		Contacts: []ContactUpdate{{URI: uri, Received: "192.0.2.10:5062"}}})
	if err != nil || !s.Lookup(aor)[0].ExpiresAt.Equal(now.Add(90*time.Second)) {
		t.Fatalf("refresh failed: %v", err)
	}
	_, err = s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 3, ExpiresSeconds: 0,
		Contacts: []ContactUpdate{{URI: uri}}})
	if err != nil || len(s.Lookup(aor)) != 0 {
		t.Fatalf("unregister failed: %v", err)
	}

	_, err = s.Register(RegisterRequest{AOR: aor, CallID: "call-2", CSeq: 1, ExpiresSeconds: 10,
		Contacts: []ContactUpdate{{URI: uri}}})
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(11 * time.Second)
	if got := s.Lookup(aor); len(got) != 0 {
		t.Fatalf("expired contact retained: %#v", got)
	}
}

func TestRegisterRejectsStaleCSeqAndUpdatesAtomically(t *testing.T) {
	s, _ := newTestStore(t)
	aor := "alice@example.com"
	first := "sip:alice@192.0.2.10"
	_, err := s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 5, ExpiresSeconds: 60,
		Contacts: []ContactUpdate{{URI: first}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 5, ExpiresSeconds: 60,
		Contacts: []ContactUpdate{{URI: "sip:alice@192.0.2.11"}}})
	if !errors.Is(err, ErrStaleCSeq) {
		t.Fatalf("stale CSeq error=%v", err)
	}
	if got := s.Lookup(aor); len(got) != 1 || got[0].URI != first {
		t.Fatalf("stale update changed bindings: %#v", got)
	}
}

func TestRegisterWildcardRequiresExpiresZeroAndRemovesAll(t *testing.T) {
	s, _ := newTestStore(t)
	aor := "alice@example.com"
	_, err := s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 1, ExpiresSeconds: 60,
		Contacts: []ContactUpdate{{URI: "sip:alice@192.0.2.10"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 2, ExpiresSeconds: 30, Wildcard: true})
	if !errors.Is(err, ErrInvalidRegistration) {
		t.Fatalf("wildcard with nonzero expiry accepted: %v", err)
	}
	_, err = s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 2, ExpiresSeconds: 0, Wildcard: true})
	if err != nil || len(s.Lookup(aor)) != 0 {
		t.Fatalf("wildcard removal failed: %v", err)
	}
}

func TestRegisterContactLimitDoesNotPartiallyApply(t *testing.T) {
	s, _ := newTestStore(t)
	aor := "alice@example.com"
	contacts := []ContactUpdate{{URI: "sip:alice@192.0.2.10"}, {URI: "sip:alice@192.0.2.11"}}
	if _, err := s.Register(RegisterRequest{AOR: aor, CallID: "call-1", CSeq: 1, ExpiresSeconds: 60, Contacts: contacts}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Register(RegisterRequest{AOR: aor, CallID: "call-2", CSeq: 1, ExpiresSeconds: 60,
		Contacts: []ContactUpdate{{URI: "sip:alice@192.0.2.12"}}})
	if !errors.Is(err, ErrTooManyContacts) {
		t.Fatalf("contact limit error=%v", err)
	}
	if got := s.Lookup(aor); len(got) != 2 {
		t.Fatalf("failed update partially changed state: %#v", got)
	}
}

func TestNormalizeAORHostCaseAndInvalidValues(t *testing.T) {
	got, err := NormalizeAOR("alice", "Example.COM")
	if err != nil || got != "alice@example.com" {
		t.Fatalf("AOR=%q err=%v", got, err)
	}
	if _, err := NormalizeAOR("", "example.com"); !errors.Is(err, ErrInvalidRegistration) {
		t.Fatalf("invalid AOR accepted: %v", err)
	}
}
