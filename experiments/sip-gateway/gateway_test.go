package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/pion/rtp"
)

const exampleSDP = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=test\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 12000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=ptime:20\r\na=sendrecv\r\n"

func TestSDPRejectsReflectionAndUnsupported(t *testing.T) {
	ip := net.ParseIP("127.0.0.1")
	if a, e := parseOffer([]byte(exampleSDP), ip); e != nil || a.Port != 12000 {
		t.Fatalf("%v %v", a, e)
	}
	for _, s := range []string{strings.ReplaceAll(exampleSDP, "127.0.0.1", "127.0.0.2"), strings.ReplaceAll(exampleSDP, "RTP/AVP 0", "RTP/AVP 8"), strings.ReplaceAll(exampleSDP, "a=sendrecv", "a=sendonly"), strings.ReplaceAll(exampleSDP, "12000", "80"), exampleSDP + "m=audio 12002 RTP/AVP 0\r\n", exampleSDP + "m=video 12002 RTP/AVP 96\r\n", strings.Replace(exampleSDP, "t=0 0\r\n", "t=0 0\r\na=recvonly\r\n", 1)} {
		if _, e := parseOffer([]byte(s), ip); e == nil {
			t.Fatalf("accepted invalid SDP %q", s)
		}
	}
}
func TestUlawSamples(t *testing.T) {
	if v := pcmToUlaw(0); v != 0xff {
		t.Fatalf("silence = %x", v)
	}
	for _, p := range []int16{-32000, -10000, -1000, -1, 0, 1, 1000, 10000, 32000} {
		x := int(ulawToPCM(pcmToUlaw(p)))
		diff := x - int(p)
		if diff < 0 {
			diff = -diff
		}
		if diff > 1100 {
			t.Fatalf("roundtrip %d => %d", p, x)
		}
	}
}
func TestDigestAuthReplayAndBinding(t *testing.T) {
	a, e := newAuth("usb4g", "long-random-password-123")
	if e != nil {
		t.Fatal(e)
	}
	ip := net.ParseIP("127.0.0.1")
	ch := a.challenge(ip.String())
	req := sip.NewRequest(sip.REGISTER, sip.Uri{Host: "127.0.0.1"})
	cred, e := digest.Digest(&ch, digest.Options{Method: "REGISTER", URI: req.Recipient.String(), Username: a.user, Password: a.password, Count: 1, Cnonce: "unit-test"})
	if e != nil {
		t.Fatal(e)
	}
	req.AppendHeader(sip.NewHeader("Authorization", cred.String()))
	if a.verify(req, net.ParseIP("127.0.0.2")) {
		t.Fatal("accepted wrong source")
	}
	if !a.verify(req, ip) {
		t.Fatal("did not accept correct auth")
	}
	if a.verify(req, ip) {
		t.Fatal("accepted replay")
	}
}
func TestSecretMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "secret")
	if e := os.WriteFile(p, []byte("long-random-password"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := readSecret(p); e == nil {
		t.Fatal("accepted world-readable secret")
	}
	os.Chmod(p, 0600)
	if _, e := readSecret(p); e != nil {
		t.Fatal(e)
	}
}
func TestRTPRealUDPWithMockEcho(t *testing.T) {
	ip := net.ParseIP("127.0.0.1")
	client, e := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, e := startMedia(ctx, ip, client.LocalAddr().(*net.UDPAddr), newEcho())
	if e != nil {
		t.Fatal(e)
	}
	defer m.close()
	// Ignored packets from any other source cannot inject audio.
	other, e := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	payload := make([]byte, 160)
	for i := range payload {
		payload[i] = pcmToUlaw(10000)
	}
	packet := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: 1, SSRC: 5}, Payload: payload}
	b, _ := packet.Marshal()
	other.WriteToUDP(b, m.conn.LocalAddr().(*net.UDPAddr))
	client.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 2048)
	n, _, e := client.ReadFromUDP(buf)
	if e != nil {
		t.Fatal(e)
	}
	var silence rtp.Packet
	if e = silence.Unmarshal(buf[:n]); e != nil {
		t.Fatal(e)
	}
	if silence.Payload[0] != 0xff {
		t.Fatal("accepted unexpected RTP source")
	}
	client.WriteToUDP(b, m.conn.LocalAddr().(*net.UDPAddr))
	deadline := time.Now().Add(time.Second)
	found := false
	for time.Now().Before(deadline) {
		client.SetReadDeadline(deadline)
		n, _, e = client.ReadFromUDP(buf)
		if e != nil {
			break
		}
		var p rtp.Packet
		if p.Unmarshal(buf[:n]) == nil && len(p.Payload) == 160 && p.Payload[0] != 0xff {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("did not receive echo")
	}
}
func TestBusyReservation(t *testing.T) {
	g := &gateway{}
	if !g.reserve() || g.reserve() {
		t.Fatal("single call not enforced")
	}
	g.release()
	if !g.reserve() {
		t.Fatal("not released")
	}
}
func TestAnswerSDP(t *testing.T) {
	s := string(answerSDP(net.ParseIP("127.0.0.1"), 30000))
	if !strings.Contains(s, "m=audio 30000 RTP/AVP 0") || !strings.Contains(s, "a=ptime:20") {
		t.Fatal(fmt.Sprint(s))
	}
}
