package gateway

import (
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLANDigestValidationAndReplay(t *testing.T) {
	a, e := newLANDigest("iphone", "12345678901234567890", "test-lan")
	if e != nil {
		t.Fatal(e)
	}
	now := time.Unix(1800000000, 0)
	a.now = func() time.Time { return now }
	ip := net.ParseIP("127.0.0.1")
	chal, e := a.challenge(ip)
	if e != nil {
		t.Fatal(e)
	}
	makeReq := func(uri string, count int, password string) *sip.Request {
		r := sip.NewRequest(sip.INVITE, sip.Uri{User: uri, Host: "127.0.0.1"})
		c, e := digest.Digest(&chal, digest.Options{Method: "INVITE", URI: r.Recipient.String(), Username: "iphone", Password: password, Cnonce: "abc", Count: count})
		if e != nil {
			t.Fatal(e)
		}
		r.AppendHeader(sip.NewHeader("Authorization", c.String()))
		return r
	}
	r := makeReq("10010", 1, "12345678901234567890")
	if a.verify(r, net.ParseIP("127.0.0.2")) {
		t.Fatal("wrong source")
	}
	if !a.verify(r, ip) {
		t.Fatal("valid rejected")
	}
	if a.verify(r, ip) {
		t.Fatal("replay accepted")
	}
	if a.verify(makeReq("10010", 2, "wrong-password"), ip) {
		t.Fatal("wrong password")
	}
	r = makeReq("10010", 2, "12345678901234567890")
	r.Recipient.User = "10086"
	if a.verify(r, ip) {
		t.Fatal("URI not bound")
	}
	r = makeReq("10010", 2, "12345678901234567890")
	r.Method = sip.REGISTER
	if a.verify(r, ip) {
		t.Fatal("method not bound")
	}
	if !a.verify(makeReq("10010", 2, "12345678901234567890"), ip) {
		t.Fatal("next nc rejected")
	}
	now = now.Add(121 * time.Second)
	if a.verify(makeReq("10010", 3, "12345678901234567890"), ip) {
		t.Fatal("expired nonce")
	}
}
func TestLANDigestRechecksExpiryAfterReplayLock(t *testing.T) {
	a, e := newLANDigest("user", "12345678901234567890", "realm")
	if e != nil {
		t.Fatal(e)
	}
	base := time.Unix(1800000000, 0)
	var calls atomic.Int32
	a.now = func() time.Time {
		if calls.Add(1) <= 2 {
			return base
		}
		return base.Add(121 * time.Second)
	}
	ip := net.ParseIP("127.0.0.1")
	chal, e := a.challenge(ip)
	if e != nil {
		t.Fatal(e)
	}
	req := sip.NewRequest(sip.INVITE, sip.Uri{User: "10010", Host: "127.0.0.1"})
	c, e := digest.Digest(&chal, digest.Options{Method: "INVITE", URI: req.Recipient.String(), Username: "user", Password: "12345678901234567890", Cnonce: "nonce", Count: 1})
	if e != nil {
		t.Fatal(e)
	}
	req.AppendHeader(sip.NewHeader("Authorization", c.String()))
	if a.verify(req, ip) {
		t.Fatal("expired during verification accepted")
	}
}
func TestLANDigestReplayKeysAreUnambiguous(t *testing.T) {
	a := digestReplayKey{nonce: "nonce", user: "u|v", cnonce: "w"}
	b := digestReplayKey{nonce: "nonce", user: "u", cnonce: "v|w"}
	if a == b {
		t.Fatal("replay keys collide")
	}
}
func TestLANDigestConcurrentReplay(t *testing.T) {
	a, e := newLANDigest("user", "12345678901234567890", "realm")
	if e != nil {
		t.Fatal(e)
	}
	ip := net.ParseIP("127.0.0.1")
	chal, e := a.challenge(ip)
	if e != nil {
		t.Fatal(e)
	}
	r := sip.NewRequest(sip.INVITE, sip.Uri{User: "10010", Host: "127.0.0.1"})
	c, e := digest.Digest(&chal, digest.Options{Method: "INVITE", URI: r.Recipient.String(), Username: "user", Password: "12345678901234567890", Cnonce: "unique", Count: 1})
	if e != nil {
		t.Fatal(e)
	}
	r.AppendHeader(sip.NewHeader("Authorization", c.String()))
	var n atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if a.verify(r, ip) {
				n.Add(1)
			}
		}()
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("replay accepted %d times", n.Load())
	}
}
func TestLANDigestRejectsMalformedConfig(t *testing.T) {
	if _, e := newLANDigest("u", "short", "r"); e == nil {
		t.Fatal("short secret")
	}
	if _, e := newLANDigest("x\ny", "12345678901234567890", "r"); e == nil {
		t.Fatal("unsafe username")
	}
}
