package atbroker

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"regexp"
	"sync"
)

var callTagPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// CallRecord is the bounded CLCC identity used by the Go broker lease layer.
// Tag must be a truncated SHA-256 of the opaque modem address field; raw phone
// numbers are never stored in the lease book.
type CallRecord struct {
	Index      int    `json:"index"`
	Direction  int    `json:"direction"`
	State      int    `json:"state"`
	Mode       int    `json:"mode"`
	Multiparty int    `json:"multiparty"`
	Tag        string `json:"tag"`
}

// CallLease binds one confirmed CLCC record to a process identity and device
// generation. Token is opaque and safe to return over the authenticated socket.
type CallLease struct {
	Token      string
	Generation string
	Owner      PeerIdentity
	Record     CallRecord
}

type LeaseBook struct {
	mu            sync.Mutex
	generation    string
	lease         *CallLease
	remoteEnded   bool
	hangupPending bool
	broken        bool
}

func NewLeaseBook(generation string) (*LeaseBook, error) {
	if generation == "" || len(generation) > 128 {
		return nil, errors.New("invalid modem generation")
	}
	return &LeaseBook{generation: generation}, nil
}

// Grant is called only after the AT layer has confirmed one owned call via
// CLCC. It atomically creates a generation- and process-bound lease.
func (b *LeaseBook) Grant(owner PeerIdentity, record CallRecord) (CallLease, error) {
	if err := validateOwner(owner); err != nil {
		return CallLease{}, err
	}
	if !validActiveRecord(record) {
		return CallLease{}, errors.New("call record is not leaseable")
	}
	var tokenBytes [12]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		return CallLease{}, errors.New("cannot create call lease token")
	}
	lease := CallLease{Token: hex.EncodeToString(tokenBytes[:]), Generation: b.generation, Owner: owner, Record: record}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.broken {
		return CallLease{}, errors.New("lease book is locked")
	}
	if b.lease != nil {
		return CallLease{}, errors.New("a call lease already exists")
	}
	b.lease = &lease
	b.remoteEnded = false
	b.hangupPending = false
	return lease, nil
}

// VerifyCall checks a fresh CLCC record against the lease-bound identity.
// Allowed state transitions (active/dialing/held) may change; index, direction,
// mode, multiparty, and opaque address tag may not.
func (b *LeaseBook) VerifyCall(owner PeerIdentity, generation, token string, record CallRecord) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.verifyLocked(owner, generation, token); err != nil {
		return err
	}
	if !validActiveRecord(record) || !sameCall(b.lease.Record, record) {
		b.broken = true
		return errors.New("call identity changed during status query")
	}
	return nil
}

// MarkRemoteEnd records an authenticated terminal URC as a hint. It does not
// release the lease; HangupPlan returns read-only CLCC and ConfirmIdle must
// still observe an empty list before release.
func (b *LeaseBook) MarkRemoteEnd(owner PeerIdentity, generation, token string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.verifyLocked(owner, generation, token); err != nil {
		return err
	}
	b.remoteEnded = true
	return nil
}

// HangupPlan returns the only allowed next command for the owner. After a
// remote-end hint or an earlier hangup attempt it selects CLCC (never CHUP);
// otherwise it returns CHUP. Repeated requests are read-only and idempotent.
func (b *LeaseBook) HangupPlan(owner PeerIdentity, generation, token string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.verifyLocked(owner, generation, token); err != nil {
		return "", err
	}
	if b.hangupPending {
		return "AT+CLCC", nil
	}
	b.hangupPending = true
	if b.remoteEnded {
		return "AT+CLCC", nil
	}
	return "AT+CHUP", nil
}

// ConfirmIdle closes the lease only after the owner has requested hangup and a
// same-generation CLCC is empty. A still-owned active record permits polling;
// foreign, duplicate, or unmodelled records latch the book fail-closed.
func (b *LeaseBook) ConfirmIdle(owner PeerIdentity, generation, token string, calls []CallRecord) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.verifyLocked(owner, generation, token); err != nil {
		return false, err
	}
	if !b.hangupPending {
		return false, errors.New("idle confirmation without a hangup plan")
	}
	if len(calls) == 0 {
		b.lease = nil
		b.remoteEnded = false
		b.hangupPending = false
		return true, nil
	}
	if len(calls) != 1 || !sameCall(b.lease.Record, calls[0]) || !validActiveRecord(calls[0]) {
		b.broken = true
		return false, errors.New("call identity changed during idle confirmation")
	}
	return false, nil
}

// Snapshot returns only non-secret lease metadata; callers needing the token
// must already have received it from Grant.
func (b *LeaseBook) Snapshot() (present, remoteEnded, hangupPending, broken bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lease != nil, b.remoteEnded, b.hangupPending, b.broken
}

func (b *LeaseBook) verifyLocked(owner PeerIdentity, generation, token string) error {
	if b.broken {
		return errors.New("lease book is locked")
	}
	lease := b.lease
	if lease == nil || generation != b.generation || generation != lease.Generation || !sameOwner(owner, lease.Owner) ||
		len(token) != len(lease.Token) || subtle.ConstantTimeCompare([]byte(token), []byte(lease.Token)) != 1 {
		return errors.New("call lease identity mismatch")
	}
	return nil
}

func validateOwner(owner PeerIdentity) error {
	if owner.PID <= 0 || owner.StartToken == "" {
		return errors.New("incomplete peer process identity")
	}
	return nil
}

func validActiveRecord(record CallRecord) bool {
	return record.Index >= 1 && record.Index <= 255 && (record.Direction == 0 || record.Direction == 1) &&
		(record.State == 0 || record.State == 2 || record.State == 3) && record.Mode == 0 && record.Multiparty == 0 &&
		callTagPattern.MatchString(record.Tag)
}

func sameOwner(a, b PeerIdentity) bool {
	return a.PID == b.PID && a.UID == b.UID && a.GID == b.GID && a.StartToken == b.StartToken
}

func sameCall(a, b CallRecord) bool {
	return a.Index == b.Index && a.Direction == b.Direction && a.Mode == b.Mode && a.Multiparty == b.Multiparty &&
		subtle.ConstantTimeCompare([]byte(a.Tag), []byte(b.Tag)) == 1
}

// CallTag hashes the opaque raw quoted address bytes from a CLCC line. The
// caller must discard raw after parsing; only the first eight digest bytes are
// retained for index-reuse detection.
func CallTag(rawAddress []byte) string {
	digest := sha256.Sum256(rawAddress)
	return hex.EncodeToString(digest[:8])
}
