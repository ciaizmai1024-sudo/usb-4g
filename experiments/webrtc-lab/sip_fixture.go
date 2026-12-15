package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

const mockSIPUser = "usb4g-lab-caller"
const mockSIPTarget = "usb4g-local-fake-echo"
const mockSIPRealm = "usb4g-mock-only"

var localIPv4 = net.IPv4(127, 0, 0, 1)
var errMockSIP = errors.New("mock SIP call did not complete")

type mockSIP struct {
	socket       *net.UDPConn
	ua           *sipgo.UserAgent
	password     string
	nonce        string
	closing      chan struct{}
	active       atomic.Bool
	registration registeredMock
	inStats      incomingStats
	stats        struct {
		challenges, answered, received, returned, hangups atomic.Uint64
	}
}

func quietSIPUA(user string) (*sipgo.UserAgent, error) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return sipgo.NewUA(sipgo.WithUserAgent(user), sipgo.WithUserAgentHostname("127.0.0.1"),
		sipgo.WithUserAgentTransportLayerOptions(sip.WithTransportLayerLogger(logger)),
		sipgo.WithUserAgentTransactionLayerOptions(sip.WithTransactionLayerLogger(logger)))
}
func newMockSIP() (*mockSIP, error) {
	socket, err := loopUDP()
	if err != nil {
		return nil, err
	}
	ua, err := quietSIPUA("usb4g-synthetic-echo")
	if err != nil {
		socket.Close()
		return nil, err
	}
	f := &mockSIP{ua: ua, socket: socket, closing: make(chan struct{})}
	var entropy [32]byte
	fail := true
	defer func() {
		if fail {
			_ = ua.Close()
			_ = socket.Close()
		}
	}()
	if _, err = rand.Read(entropy[:]); err != nil {
		return nil, err
	}
	f.password = hex.EncodeToString(entropy[:16])
	f.nonce = hex.EncodeToString(entropy[16:])
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client, err := sipgo.NewClient(ua, sipgo.WithClientLogger(log), sipgo.WithClientAddr(socket.LocalAddr().String()), sipgo.WithClientConnectionAddr("127.0.0.1:0"))
	if err != nil {
		return nil, err
	}
	server, err := sipgo.NewServer(ua, sipgo.WithServerLogger(log))
	if err != nil {
		return nil, err
	}
	dialogs := sipgo.NewDialogServerCache(client, sip.ContactHeader{Address: sip.Uri{User: mockSIPTarget, Host: "127.0.0.1", Port: socket.LocalAddr().(*net.UDPAddr).Port}})
	server.OnRegister(f.receiveRegister)
	server.OnInvite(func(r *sip.Request, tx sip.ServerTransaction) { f.invite(dialogs, r, tx) })
	server.OnAck(func(r *sip.Request, tx sip.ServerTransaction) { _ = dialogs.ReadAck(r, tx) })
	server.OnBye(func(r *sip.Request, tx sip.ServerTransaction) {
		if err := dialogs.ReadBye(r, tx); err == nil {
			f.stats.hangups.Add(1)
		}
	})
	fail = false
	go func() { _ = server.ServeUDP(socket); close(f.closing) }()
	return f, nil
}
func (f *mockSIP) close() {
	_ = f.ua.Close()
	_ = f.socket.Close()
	<-f.closing
}
func loopUDP() (*net.UDPConn, error) { return net.ListenUDP("udp4", &net.UDPAddr{IP: localIPv4}) }
func (f *mockSIP) invite(dialogs *sipgo.DialogServerCache, r *sip.Request, tx sip.ServerTransaction) {
	reply := func(code int, label string, header sip.Header) {
		res := sip.NewResponseFromRequest(r, code, label, nil)
		if header != nil {
			res.AppendHeader(header)
		}
		_ = tx.Respond(res)
	}
	source, _, err := net.SplitHostPort(r.Source())
	if err != nil || source != "127.0.0.1" || r.Recipient.User != mockSIPTarget || r.Recipient.Host != "127.0.0.1" || r.From() == nil || r.From().Address.User != mockSIPUser {
		reply(403, "Mock Identity Required", nil)
		return
	}
	challenge := &digest.Challenge{Realm: mockSIPRealm, Nonce: f.nonce, Algorithm: "SHA-256", QOP: []string{"auth"}}
	authorized := false
	if h := r.GetHeader("Authorization"); h != nil {
		c, e := digest.ParseCredentials(h.Value())
		if e == nil && c.Username == mockSIPUser && c.Realm == mockSIPRealm && c.Nonce == f.nonce && c.URI == r.Recipient.String() && c.QOP == "auth" && c.Nc == 1 && c.Cnonce != "" {
			wanted, e := digest.Digest(challenge, digest.Options{Username: mockSIPUser, Password: f.password, Method: "INVITE", URI: c.URI, Count: c.Nc, Cnonce: c.Cnonce})
			authorized = e == nil && subtle.ConstantTimeCompare([]byte(c.Response), []byte(wanted.Response)) == 1
		}
	}
	if !authorized {
		f.stats.challenges.Add(1)
		reply(401, "Mock Digest Required", sip.NewHeader("WWW-Authenticate", challenge.String()))
		return
	}
	target, err := readLocalSDP(r.Body())
	if err != nil {
		reply(488, "Only Local PCMU", nil)
		return
	}
	if !f.active.CompareAndSwap(false, true) {
		reply(486, "Mock Line Busy", nil)
		return
	}
	defer f.active.Store(false)
	media, err := loopUDP()
	if err != nil {
		reply(500, "Mock Media Unavailable", nil)
		return
	}
	defer media.Close()
	d, err := dialogs.ReadInvite(r, tx)
	if err != nil {
		reply(400, "Bad Mock Dialog", nil)
		return
	}
	defer d.Close()
	if err = d.RespondSDP(localSDP(media.LocalAddr().(*net.UDPAddr).Port)); err != nil {
		return
	}
	f.stats.answered.Add(1)
	until, cancel := context.WithTimeout(d.Context(), maxCall+2*time.Second)
	defer cancel()
	f.echoLocalRTP(until, media, target, &f.stats.received, &f.stats.returned)
}
func (f *mockSIP) echoLocalRTP(until context.Context, media *net.UDPConn, target *net.UDPAddr, rx, tx *atomic.Uint64) {
	stopRead := context.AfterFunc(until, func() { _ = media.Close() })
	defer stopRead()
	buffer := make([]byte, 512)
	for {
		n, from, e := media.ReadFromUDP(buffer)
		if e != nil {
			return
		}
		if !target.IP.Equal(from.IP) || target.Port != from.Port {
			continue
		}
		var packet rtp.Packet
		if packet.Unmarshal(buffer[:n]) != nil || packet.Version != 2 || packet.PayloadType != 0 || len(packet.Payload) != 160 {
			continue
		}
		rx.Add(1)
		if _, e = media.WriteToUDP(buffer[:n], target); e != nil {
			return
		}
		tx.Add(1)
	}
}

func localSDP(port int) []byte {
	return []byte(fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=usb4g-local-fake\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=ptime:20\r\na=sendrecv\r\n", port))
}
func readLocalSDP(raw []byte) (*net.UDPAddr, error) {
	var doc sdp.SessionDescription
	if len(raw) > 1024 || doc.Unmarshal(raw) != nil || len(doc.MediaDescriptions) != 1 {
		return nil, errMockSIP
	}
	media := doc.MediaDescriptions[0]
	c := media.ConnectionInformation
	if c == nil {
		c = doc.ConnectionInformation
	}
	p := media.MediaName.Port.Value
	if media.MediaName.Media != "audio" || strings.Join(media.MediaName.Protos, "/") != "RTP/AVP" || strings.Join(media.MediaName.Formats, " ") != "0" ||
		p < 1024 || p > 65535 || c == nil || c.Address == nil || c.Address.Address != "127.0.0.1" || c.AddressType != "IP4" {
		return nil, errMockSIP
	}
	for _, attr := range media.Attributes {
		if attr.Key == "rtpmap" && !strings.EqualFold(attr.Value, "0 PCMU/8000") || attr.Key == "ptime" && attr.Value != "20" ||
			attr.Key == "inactive" || attr.Key == "sendonly" || attr.Key == "recvonly" {
			return nil, errMockSIP
		}
	}
	return &net.UDPAddr{IP: localIPv4, Port: p}, nil
}
func (f *mockSIP) bindCall(ctx context.Context, in *webrtc.TrackRemote, out *webrtc.TrackLocalStaticRTP) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	signal, err := loopUDP()
	if err != nil {
		return err
	}
	defer signal.Close()
	media, err := loopUDP()
	if err != nil {
		return err
	}
	defer media.Close()
	ua, err := quietSIPUA(mockSIPUser)
	if err != nil {
		return err
	}
	defer ua.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cli, err := sipgo.NewClient(ua, sipgo.WithClientLogger(log), sipgo.WithClientAddr(signal.LocalAddr().String()), sipgo.WithClientConnectionAddr("127.0.0.1:0"))
	if err != nil {
		return err
	}
	srv, err := sipgo.NewServer(ua, sipgo.WithServerLogger(log))
	if err != nil {
		return err
	}
	dialogs := sipgo.NewDialogClientCache(cli, sip.ContactHeader{Address: sip.Uri{User: mockSIPUser, Host: "127.0.0.1", Port: signal.LocalAddr().(*net.UDPAddr).Port}})
	srv.OnBye(func(r *sip.Request, tx sip.ServerTransaction) { _ = dialogs.ReadBye(r, tx) })
	go func() { _ = srv.ServeUDP(signal) }()
	port := f.socket.LocalAddr().(*net.UDPAddr).Port
	target := sip.Uri{User: mockSIPTarget, Host: "127.0.0.1", Port: port}
	setup, stopSetup := context.WithTimeout(ctx, 4*time.Second)
	defer stopSetup()
	// sipgo's normal CANCEL exchange can wait on a broken transaction. The
	// synthetic-only transport is force-closed if it cannot settle on time.
	bound := time.AfterFunc(6*time.Second, func() { _ = ua.Close(); _ = signal.Close() })
	defer bound.Stop()
	d, err := dialogs.Invite(setup, target, localSDP(media.LocalAddr().(*net.UDPAddr).Port), sip.NewHeader("Content-Type", "application/sdp"))
	if err != nil {
		return errMockSIP
	}
	defer d.Close()
	var other *net.UDPAddr
	if err = d.WaitAnswer(setup, sipgo.AnswerOptions{Username: mockSIPUser, Password: f.password, OnResponse: func(res *sip.Response) error {
		if len(res.GetHeaders("Record-Route")) != 0 {
			return errMockSIP
		}
		if res.IsSuccess() {
			c := res.Contact()
			if c == nil || c.Address.User != mockSIPTarget || c.Address.Host != "127.0.0.1" || c.Address.Port != port {
				return errMockSIP
			}
			var e error
			other, e = readLocalSDP(res.Body())
			return e
		}
		return nil
	}}); err != nil {
		return errMockSIP
	}
	// A late 200 still needs ACK then BYE even if the browser just disconnected.
	ackCtx, ackCancel := context.WithTimeout(context.Background(), time.Second)
	err = d.Ack(ackCtx)
	ackCancel()
	if err != nil {
		return errMockSIP
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = d.Bye(cleanup)
	}()
	bound.Stop()
	return relaySIP(ctx, d.Context(), media, other, in, out)
}
func relaySIP(ctx, remote context.Context, media *net.UDPConn, other *net.UDPAddr, in *webrtc.TrackRemote, out *webrtc.TrackLocalStaticRTP) error {
	run, stop := context.WithCancel(ctx)
	defer stop()
	remoteEnded := context.AfterFunc(remote, stop)
	defer remoteEnded()
	finishRTP := context.AfterFunc(run, func() { _ = media.Close(); _ = in.SetReadDeadline(time.Now()) })
	defer finishRTP()
	go func() {
		for {
			packet, _, e := in.ReadRTP()
			if e != nil {
				stop()
				return
			}
			if len(packet.Payload) != 160 {
				continue
			}
			packet.PayloadType = 0
			data, e := packet.Marshal()
			if e == nil {
				if _, e = media.WriteToUDP(data, other); e != nil {
					stop()
					return
				}
			}
		}
	}()
	buffer := make([]byte, 512)
	for {
		n, from, e := media.ReadFromUDP(buffer)
		if e != nil {
			return run.Err()
		}
		if from.IP.String() != "127.0.0.1" || from.Port != other.Port {
			continue
		}
		var pkt rtp.Packet
		if pkt.Unmarshal(buffer[:n]) != nil || pkt.Version != 2 || pkt.PayloadType != 0 || len(pkt.Payload) != 160 {
			continue
		}
		if out.WriteRTP(&pkt) != nil {
			return errMockSIP
		}
	}
}
