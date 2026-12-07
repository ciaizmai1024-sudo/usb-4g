package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
)

// Credentials and nonces are never logged. This prototype uses Digest MD5 for
// softphone interoperability, not encryption; only a physically trusted LAN.
type authenticator struct {
	user, password, realm string
	key                   [32]byte
	mu                    sync.Mutex
	seen                  map[string]replayEntry
}

type replayEntry struct {
	count   int
	expires int64
}

func newAuth(user, password string) (*authenticator, error) {
	if user == "" || len(password) < 16 {
		return nil, fmt.Errorf("username and >=16 character password required")
	}
	a := &authenticator{user: user, password: password, realm: "usb4g-lan", seen: make(map[string]replayEntry)}
	_, err := rand.Read(a.key[:])
	return a, err
}
func (a *authenticator) signature(ts, src string) string {
	h := hmac.New(sha256.New, a.key[:])
	fmt.Fprintf(h, "%s|%s", ts, src)
	return hex.EncodeToString(h.Sum(nil))
}
func (a *authenticator) challenge(src string) digest.Challenge {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		panic("secure nonce generation failed")
	}
	prefix := ts + "." + hex.EncodeToString(nonce[:])
	return digest.Challenge{Realm: a.realm, Nonce: prefix + "." + a.signature(prefix, src), Algorithm: "MD5", QOP: []string{"auth"}}
}
func (a *authenticator) verify(req *sip.Request, sourceIP net.IP) bool {
	h := req.GetHeader("Authorization")
	if h == nil {
		return false
	}
	cred, err := digest.ParseCredentials(h.Value())
	if err != nil {
		return false
	}
	if cred.Username != a.user || cred.Realm != a.realm || cred.URI != req.Recipient.String() || !strings.EqualFold(cred.Algorithm, "MD5") && cred.Algorithm != "" || cred.QOP != "auth" || cred.Nc < 1 || cred.Cnonce == "" || len(cred.Cnonce) > 128 || len(cred.Nonce) > 128 || len(cred.URI) > 2048 {
		return false
	}
	parts := strings.Split(cred.Nonce, ".")
	if len(parts) != 3 || len(parts[1]) != 32 {
		return false
	}
	ts, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || time.Now().Unix()-ts < 0 || time.Now().Unix()-ts > 120 {
		return false
	}
	if !hmac.Equal([]byte(parts[2]), []byte(a.signature(parts[0]+"."+parts[1], sourceIP.String()))) {
		return false
	}
	chal := digest.Challenge{Realm: a.realm, Nonce: cred.Nonce, Algorithm: "MD5", QOP: []string{"auth"}}
	want, err := digest.Digest(&chal, digest.Options{Method: string(req.Method), URI: cred.URI, Username: a.user, Password: a.password, Cnonce: cred.Cnonce, Count: cred.Nc})
	if err != nil || subtle.ConstantTimeCompare([]byte(want.Response), []byte(cred.Response)) != 1 {
		return false
	}
	key := cred.Nonce + "|" + cred.Username + "|" + cred.Cnonce
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, entry := range a.seen {
		if entry.expires < time.Now().Unix() {
			delete(a.seen, k)
		}
	}
	if entry, exists := a.seen[key]; exists && entry.count >= cred.Nc {
		return false
	}
	if len(a.seen) >= 2048 {
		return false
	}
	a.seen[key] = replayEntry{count: cred.Nc, expires: ts + 120}
	return true
}
func (a *authenticator) require(req *sip.Request, tx sip.ServerTransaction, ip net.IP) bool {
	if a.verify(req, ip) {
		return true
	}
	res := sip.NewResponseFromRequest(req, 401, "Unauthorized", nil)
	chal := a.challenge(ip.String())
	res.AppendHeader(sip.NewHeader("WWW-Authenticate", chal.String()))
	_ = tx.Respond(res)
	return false
}
