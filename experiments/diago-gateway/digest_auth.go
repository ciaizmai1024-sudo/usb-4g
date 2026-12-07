package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
)

// lanDigest is an isolated prototype, not permission to expose SIP. Digest MD5
// authenticates but does not encrypt signalling or audio. SIP transaction
// retransmissions must be handled by the transaction layer before middleware.
type digestReplayKey struct{ nonce, user, cnonce string }

type lanDigest struct {
	user, password, realm string
	key                   [32]byte
	mu                    sync.Mutex
	seen                  map[digestReplayKey]nonceUse
	now                   func() time.Time
}
type nonceUse struct {
	count   int
	expires int64
}

func newLANDigest(user, password, realm string) (*lanDigest, error) {
	if len(user) < 1 || len(user) > 64 || len(password) < 20 || len(password) > 256 || len(realm) < 1 || len(realm) > 64 || strings.ContainsAny(user+realm, "\r\n\x00\"\\") || strings.ContainsAny(password, "\r\n\x00") {
		return nil, errors.New("invalid digest configuration")
	}
	a := &lanDigest{user: user, password: password, realm: realm, seen: make(map[digestReplayKey]nonceUse), now: time.Now}
	if _, e := rand.Read(a.key[:]); e != nil {
		return nil, e
	}
	return a, nil
}
func (a *lanDigest) mac(prefix string, ip net.IP) string {
	h := hmac.New(sha256.New, a.key[:])
	fmt.Fprintf(h, "%s|%s", prefix, ip.String())
	return hex.EncodeToString(h.Sum(nil))
}

// Authenticator is the exported name of the LAN digest boundary used by the
// gateway binary. It is still the same prototype: MD5 digest authenticates but
// does not encrypt SIP signalling or RTP, and it must stay inside the LAN.
type Authenticator = lanDigest

// NewAuthenticator builds the digest challenge/verifier. The password is never
// logged and the returned value keeps no copy of it beyond the local struct.
func NewAuthenticator(user, password, realm string) (*Authenticator, error) {
	return newLANDigest(user, password, realm)
}

// Challenge issues a fresh nonce bound to the peer address.
func (a *lanDigest) Challenge(ip net.IP) (digest.Challenge, error) { return a.challenge(ip) }

// Verify checks one request against the expected username, URI, method, qop,
// nonce age and replay state for that peer address.
func (a *lanDigest) Verify(req *sip.Request, ip net.IP) bool { return a.verify(req, ip) }
func (a *lanDigest) challenge(ip net.IP) (digest.Challenge, error) {
	if ip == nil || ip.To16() == nil {
		return digest.Challenge{}, errors.New("invalid peer IP")
	}
	var nonce [16]byte
	if _, e := rand.Read(nonce[:]); e != nil {
		return digest.Challenge{}, e
	}
	prefix := strconv.FormatInt(a.now().Unix(), 10) + "." + hex.EncodeToString(nonce[:])
	return digest.Challenge{Realm: a.realm, Nonce: prefix + "." + a.mac(prefix, ip), Algorithm: "MD5", QOP: []string{"auth"}}, nil
}
func (a *lanDigest) verify(req *sip.Request, ip net.IP) bool {
	if req == nil || ip == nil || ip.To16() == nil {
		return false
	}
	headers := req.GetHeaders("Authorization")
	if len(headers) != 1 || len(headers[0].Value()) > 4096 {
		return false
	}
	c, e := digest.ParseCredentials(headers[0].Value())
	if e != nil {
		return false
	}
	if c.Username != a.user || c.Realm != a.realm || c.URI != req.Recipient.String() || (!strings.EqualFold(c.Algorithm, "MD5") && c.Algorithm != "") || c.QOP != "auth" || c.Userhash || c.Nc < 1 || c.Cnonce == "" || len(c.Cnonce) > 128 || len(c.Nonce) > 128 || len(c.URI) > 2048 {
		return false
	}
	parts := strings.Split(c.Nonce, ".")
	if len(parts) != 3 || len(parts[1]) != 32 || len(parts[2]) != 64 {
		return false
	}
	if _, e = hex.DecodeString(parts[1]); e != nil {
		return false
	}
	ts, e := strconv.ParseInt(parts[0], 10, 64)
	now := a.now().Unix()
	if e != nil || ts < 0 || now < 0 || ts > now || now-ts > 120 {
		return false
	}
	if !hmac.Equal([]byte(parts[2]), []byte(a.mac(parts[0]+"."+parts[1], ip))) {
		return false
	}
	chal := digest.Challenge{Realm: a.realm, Nonce: c.Nonce, Algorithm: "MD5", QOP: []string{"auth"}}
	want, e := digest.Digest(&chal, digest.Options{Method: string(req.Method), URI: c.URI, Username: a.user, Password: a.password, Cnonce: c.Cnonce, Count: c.Nc})
	if e != nil || subtle.ConstantTimeCompare([]byte(want.Response), []byte(c.Response)) != 1 {
		return false
	}
	key := digestReplayKey{nonce: c.Nonce, user: c.Username, cnonce: c.Cnonce}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Recheck after acquiring the replay lock: a delayed verifier must not
	// accept an expired nonce or reinsert an entry already pruned by another.
	lockedNow := a.now().Unix()
	if lockedNow < 0 || ts > lockedNow || lockedNow-ts > 120 {
		return false
	}
	for k, v := range a.seen {
		if v.expires < lockedNow {
			delete(a.seen, k)
		}
	}
	if v, ok := a.seen[key]; ok && v.count >= c.Nc {
		return false
	}
	if _, ok := a.seen[key]; !ok && len(a.seen) >= 2048 {
		return false
	}
	a.seen[key] = nonceUse{c.Nc, ts + 120}
	return true
}
