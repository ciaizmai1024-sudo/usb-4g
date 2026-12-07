package main

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/pion/rtp"
)

func TestSIPRegisterEchoHangupOverUDP(t *testing.T) {
	ip := net.ParseIP("127.0.0.1")
	tmp, e := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if e != nil {
		t.Fatal(e)
	}
	port := tmp.LocalAddr().(*net.UDPAddr).Port
	tmp.Close()
	ua, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer ua.Close()
	server, e := sipgo.NewServer(ua)
	if e != nil {
		t.Fatal(e)
	}
	cli, e := sipgo.NewClient(ua, sipgo.WithClientHostname("127.0.0.1"), sipgo.WithClientPort(port))
	if e != nil {
		t.Fatal(e)
	}
	auth, e := newAuth("usb4g", "unit-test-password-123")
	if e != nil {
		t.Fatal(e)
	}
	_, network, _ := net.ParseCIDR("127.0.0.0/8")
	cache := sipgo.NewDialogServerCache(cli, sip.ContactHeader{Address: sip.Uri{User: "echo", Host: "127.0.0.1", Port: port}})
	g := &gateway{bind: ip, allowed: network, auth: auth, server: server, dialogs: cache}
	server.OnRegister(g.register)
	server.OnInvite(g.invite)
	server.OnAck(g.ack)
	server.OnBye(g.bye)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errch := make(chan error, 1)
	go func() { errch <- server.ListenAndServe(ctx, "udp", fmt.Sprintf("127.0.0.1:%d", port)) }()
	time.Sleep(100 * time.Millisecond)
	conn, e := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	dst := &net.UDPAddr{IP: ip, Port: port}
	local := conn.LocalAddr().(*net.UDPAddr).Port
	request := func(method, uri, id, branch, to string, cseq int, body, authorization string) string {
		via := fmt.Sprintf("SIP/2.0/UDP 127.0.0.1:%d;branch=z9hG4bK%s;rport", local, branch)
		headers := fmt.Sprintf("%s %s SIP/2.0\r\nVia: %s\r\nMax-Forwards: 70\r\nFrom: <sip:usb4g@127.0.0.1>;tag=caller\r\nTo: %s\r\nCall-ID: %s\r\nCSeq: %d %s\r\nContact: <sip:usb4g@127.0.0.1:%d>\r\n", method, uri, via, to, id, cseq, method, local)
		if authorization != "" {
			headers += "Authorization: " + authorization + "\r\n"
		}
		if body != "" {
			headers += "Content-Type: application/sdp\r\n"
		}
		return headers + fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	send := func(s string) {
		t.Helper()
		if _, e := conn.WriteToUDP([]byte(s), dst); e != nil {
			t.Fatal(e)
		}
	}
	recv := func(want int) *sip.Response {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for {
			conn.SetReadDeadline(deadline)
			b := make([]byte, 8192)
			n, _, e := conn.ReadFromUDP(b)
			if e != nil {
				t.Fatal(e)
			}
			m, e := sip.ParseMessage(b[:n])
			if e != nil {
				t.Fatal(e)
			}
			r, ok := m.(*sip.Response)
			if ok && r.StatusCode == want {
				return r
			}
			if ok && r.StatusCode >= 300 {
				t.Fatalf("unexpected response %d while expecting %d", r.StatusCode, want)
			}
		}
	}
	authFor := func(ch *sip.Response, method, uri string, count int) string {
		t.Helper()
		h := ch.GetHeader("WWW-Authenticate")
		if h == nil {
			t.Fatal("missing challenge")
		}
		c, e := digest.ParseChallenge(h.Value())
		if e != nil {
			t.Fatal(e)
		}
		cred, e := digest.Digest(c, digest.Options{Method: method, URI: uri, Username: "usb4g", Password: "unit-test-password-123", Count: count, Cnonce: "integration"})
		if e != nil {
			t.Fatal(e)
		}
		return cred.String()
	}
	regURI := fmt.Sprintf("sip:127.0.0.1:%d", port)
	to := "<sip:usb4g@127.0.0.1>"
	send(request("REGISTER", regURI, "reg-1", "reg1", to, 1, "", ""))
	challenge := recv(401)
	send(request("REGISTER", regURI, "reg-1", "reg2", to, 2, "", authFor(challenge, "REGISTER", regURI, 1)))
	recv(200)
	media, e := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if e != nil {
		t.Fatal(e)
	}
	defer media.Close()
	body := strings.ReplaceAll(exampleSDP, "12000", fmt.Sprint(media.LocalAddr().(*net.UDPAddr).Port))
	invURI := fmt.Sprintf("sip:echo@127.0.0.1:%d", port)
	invTo := "<sip:echo@127.0.0.1>"
	send(request("INVITE", invURI, "call-1", "inv1", invTo, 1, body, ""))
	challenge = recv(401)
	send(request("ACK", invURI, "call-1", "inv1", challenge.To().Value(), 1, "", ""))
	send(request("INVITE", invURI, "call-1", "inv2", invTo, 2, body, authFor(challenge, "INVITE", invURI, 1)))
	ok := recv(200)
	send(request("ACK", invURI, "call-1", "ack1", ok.To().Value(), 2, "", ""))
	peer, e := parseOffer(ok.Body(), ip)
	if e != nil {
		t.Fatal(e)
	}
	p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: 1, SSRC: 42}, Payload: make([]byte, 160)}
	for i := range p.Payload {
		p.Payload[i] = pcmToUlaw(12000)
	}
	raw, _ := p.Marshal()
	media.WriteToUDP(raw, peer)
	found := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		media.SetReadDeadline(deadline)
		b := make([]byte, 2048)
		n, _, e := media.ReadFromUDP(b)
		if e != nil {
			break
		}
		var r rtp.Packet
		if r.Unmarshal(b[:n]) == nil && len(r.Payload) == 160 && r.Payload[0] != 0xff {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("no echo RTP")
	}
	send(request("BYE", invURI, "call-1", "bye1", ok.To().Value(), 3, "", ""))
	recv(200)
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		busy := g.busy
		g.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("call slot not released")
}
