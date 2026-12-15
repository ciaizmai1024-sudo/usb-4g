package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/pion/webrtc/v4"
)

const browserIdentity = "usb4g-lab-browser"
const fixtureCaller = "usb4g-lab-incoming"
const registerRealm = "usb4g-local-registrar"
const ringHeader = "X-USB4G-Lab-Ring"
const proofHeader = "X-USB4G-Lab-Proof"
const defaultRing = 15 * time.Second

type registeredMock struct {
	mu           sync.Mutex
	expectedPort int
	address      sip.Uri
	count        atomic.Uint64
}
type incomingStats struct {
	ringing, accepted, rejected, expired, cancelled, received, returned, hangups atomic.Uint64
}
type localIncoming struct {
	lab          *lab
	fixture      *mockSIP
	ua           *sipgo.UserAgent
	socket       *net.UDPConn
	dialogs      *sipgo.DialogServerCache
	listenerDone chan struct{}
}
type ringingCall struct {
	owner, id           string
	ctx                 context.Context
	cancel              context.CancelFunc
	decision            chan incomingDecision
	alerted             chan struct{}
	done                chan struct{}
	timeout             time.Duration
	claimed, dispatched bool // lab.mu
}
type incomingDecision struct {
	ctx      context.Context
	audioIn  *webrtc.TrackRemote
	audioOut *webrtc.TrackLocalStaticRTP
	finished chan struct{}
}

func localhostClient(ua *sipgo.UserAgent, addr string) (*sipgo.Client, error) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return sipgo.NewClient(ua, sipgo.WithClientLogger(log), sipgo.WithClientAddr(addr), sipgo.WithClientConnectionAddr("127.0.0.1:0"))
}

func (f *mockSIP) receiveRegister(req *sip.Request, tx sip.ServerTransaction) {
	send := func(code int, reason string, header sip.Header) {
		res := sip.NewResponseFromRequest(req, code, reason, nil)
		if header != nil {
			res.AppendHeader(header)
		}
		_ = tx.Respond(res)
	}
	peer, _, err := net.SplitHostPort(req.Source())
	contact := req.Contact()
	f.registration.mu.Lock()
	port := f.registration.expectedPort
	f.registration.mu.Unlock()
	if err != nil || peer != "127.0.0.1" || port < 1024 || req.Recipient.Host != "127.0.0.1" || req.Recipient.User != "" ||
		req.From() == nil || req.To() == nil || req.From().Address.User != browserIdentity || req.To().Address.User != browserIdentity ||
		contact == nil || contact.Address.Host != "127.0.0.1" || contact.Address.Port != port || contact.Address.User != browserIdentity {
		send(403, "Mock Registration Forbidden", nil)
		return
	}
	chal := &digest.Challenge{Realm: registerRealm, Nonce: f.nonce, Algorithm: "SHA-256", QOP: []string{"auth"}}
	ok := false
	if h := req.GetHeader("Authorization"); h != nil {
		c, e := digest.ParseCredentials(h.Value())
		if e == nil && c.Username == browserIdentity && c.Realm == registerRealm && c.Nonce == f.nonce && c.URI == req.Recipient.String() && c.QOP == "auth" && c.Nc == 1 && c.Cnonce != "" {
			want, e := digest.Digest(chal, digest.Options{Username: browserIdentity, Password: f.password, Method: "REGISTER", URI: c.URI, Count: c.Nc, Cnonce: c.Cnonce})
			ok = e == nil && subtle.ConstantTimeCompare([]byte(c.Response), []byte(want.Response)) == 1
		}
	}
	if !ok {
		send(401, "Mock Registration Requires Digest", sip.NewHeader("WWW-Authenticate", chal.String()))
		return
	}
	f.registration.mu.Lock()
	f.registration.address = contact.Address
	f.registration.mu.Unlock()
	f.registration.count.Add(1)
	send(200, "Mock Contact Registered", nil)
}

func newIncoming(l *lab, f *mockSIP) (_ *localIncoming, err error) {
	socket, err := loopUDP()
	if err != nil {
		return nil, err
	}
	ua, err := quietSIPUA(browserIdentity)
	if err != nil {
		socket.Close()
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = ua.Close()
			_ = socket.Close()
		}
	}()
	client, err := localhostClient(ua, socket.LocalAddr().String())
	if err != nil {
		return nil, err
	}
	srv, err := sipgo.NewServer(ua, sipgo.WithServerLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		return nil, err
	}
	port := socket.LocalAddr().(*net.UDPAddr).Port
	contact := sip.ContactHeader{Address: sip.Uri{User: browserIdentity, Host: "127.0.0.1", Port: port}}
	in := &localIncoming{lab: l, fixture: f, ua: ua, socket: socket, listenerDone: make(chan struct{}), dialogs: sipgo.NewDialogServerCache(client, contact)}
	srv.OnInvite(in.handleInvite)
	srv.OnAck(func(req *sip.Request, tx sip.ServerTransaction) { _ = in.dialogs.ReadAck(req, tx) })
	srv.OnBye(func(req *sip.Request, tx sip.ServerTransaction) { _ = in.dialogs.ReadBye(req, tx) })
	go func() { _ = srv.ServeUDP(socket); close(in.listenerDone) }()
	f.registration.mu.Lock()
	f.registration.expectedPort = port
	f.registration.mu.Unlock()
	ctx, cancel := context.WithTimeout(l.app, 3*time.Second)
	defer cancel()
	req := sip.NewRequest(sip.REGISTER, sip.Uri{User: browserIdentity, Host: "127.0.0.1", Port: f.socket.LocalAddr().(*net.UDPAddr).Port})
	req.AppendHeader(&contact)
	res, err := client.Do(ctx, req, sipgo.ClientRequestRegisterBuild)
	if err != nil || res.StatusCode != 401 {
		return nil, errMockSIP
	}
	res, err = client.DoDigestAuth(ctx, req, res, sipgo.DigestAuth{Username: browserIdentity, Password: f.password})
	if err != nil || res.StatusCode != 200 {
		return nil, errMockSIP
	}
	cleanup = false
	return in, nil
}
func (in *localIncoming) close() { _ = in.ua.Close(); _ = in.socket.Close(); <-in.listenerDone }

func (l *lab) simulateIncoming(ctx context.Context, owner string, deadline time.Duration) (*ringingCall, error) {
	if ctx.Err() != nil || owner == "" || l.incoming == nil {
		return nil, errNotFound
	}
	if deadline <= 0 || deadline > defaultRing {
		return nil, errOffer
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, errOffer
	}
	l.mu.Lock()
	if l.stopping || l.app.Err() != nil || l.active != nil || l.ringing != nil {
		l.mu.Unlock()
		return nil, errBusy
	}
	offerCtx, cancel := context.WithCancel(l.app)
	ring := &ringingCall{owner: owner, id: hex.EncodeToString(token[:]), ctx: offerCtx, cancel: cancel,
		decision: make(chan incomingDecision, 1), alerted: make(chan struct{}), done: make(chan struct{}), timeout: deadline}
	l.ringing = ring
	l.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			l.mu.Lock()
			if l.ringing == ring {
				l.ringing = nil
			}
			close(ring.done)
			l.mu.Unlock()
		}()
		l.incoming.fixture.dialRegisteredMock(ring)
	}()
	select {
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case <-ring.done:
		return nil, errMockSIP
	case <-ring.alerted:
		return ring, nil
	}
}
func (l *lab) pending(owner string) (id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ringing != nil && l.ringing.owner == owner && !l.ringing.claimed {
		select {
		case <-l.ringing.alerted:
			return l.ringing.id
		default:
		}
	}
	return ""
}
func (l *lab) getRinging(owner, id string) (*ringingCall, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.ringing
	if r == nil || r.owner != owner || r.id != id {
		return nil, errNotFound
	}
	if r.claimed {
		return nil, errBusy
	}
	select {
	case <-r.alerted:
		return r, nil
	default:
		return nil, errBusy
	}
}
func (l *lab) rejectIncoming(owner, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.ringing
	if r == nil || r.owner != owner || r.id != id {
		return errNotFound
	}
	if r.claimed {
		return errBusy
	}
	r.claimed = true
	r.decision <- incomingDecision{}
	return nil
}

// The browser never receives this proof or the synthetic SIP credential.
func (f *mockSIP) incomingProof(ring string, contactPort, mediaPort int) string {
	sum := hmac.New(sha256.New, []byte(f.password))
	_, _ = fmt.Fprintf(sum, "incoming-sip\x00%s\x00%d\x00%d", ring, contactPort, mediaPort)
	return hex.EncodeToString(sum.Sum(nil))
}

func (in *localIncoming) handleInvite(req *sip.Request, tx sip.ServerTransaction) {
	reply := func(code int, label string) { _ = tx.Respond(sip.NewResponseFromRequest(req, code, label, nil)) }
	addr, _, err := net.SplitHostPort(req.Source())
	tagged := req.GetHeader(ringHeader)
	contact := req.Contact()
	if err != nil || addr != "127.0.0.1" || req.Recipient.Host != "127.0.0.1" || req.Recipient.User != browserIdentity ||
		req.From() == nil || req.From().Address.User != fixtureCaller || contact == nil || contact.Address.Host != "127.0.0.1" ||
		contact.Address.User != fixtureCaller || contact.Address.Port < 1024 || len(req.GetHeaders("Record-Route")) != 0 || tagged == nil {
		reply(403, "Synthetic Caller Required")
		return
	}
	other, err := readLocalSDP(req.Body())
	if err != nil {
		reply(488, "Local PCMU only")
		return
	}
	proof := req.GetHeader(proofHeader)
	if proof == nil || !hmac.Equal([]byte(proof.Value()), []byte(in.fixture.incomingProof(tagged.Value(), contact.Address.Port, other.Port))) {
		reply(403, "Mock Caller Proof Required")
		return
	}
	in.lab.mu.Lock()
	ring := in.lab.ringing
	match := ring != nil && ring.id == tagged.Value() && !ring.dispatched
	if match {
		ring.dispatched = true
	}
	in.lab.mu.Unlock()
	if !match {
		reply(481, "No matching synthetic call")
		return
	}
	d, err := in.dialogs.ReadInvite(req, tx)
	if err != nil {
		reply(400, "Invalid mock invite")
		return
	}
	defer d.Close()
	if err = d.Respond(180, "Ringing", nil); err != nil {
		return
	}
	in.fixture.inStats.ringing.Add(1)
	close(ring.alerted)
	timer := time.NewTimer(ring.timeout)
	defer timer.Stop()
	var decision incomingDecision
	select {
	case <-d.Context().Done():
		in.fixture.inStats.cancelled.Add(1)
		return
	case <-timer.C:
		in.fixture.inStats.expired.Add(1)
		_ = d.Respond(480, "Mock ring expired", nil)
		return
	case decision = <-ring.decision:
	}
	if decision.audioIn == nil {
		in.fixture.inStats.rejected.Add(1)
		_ = d.Respond(486, "Mock browser rejected", nil)
		return
	}
	defer close(decision.finished)
	if decision.ctx.Err() != nil || d.Context().Err() != nil {
		_ = d.Respond(480, "Mock media canceled", nil)
		return
	}
	media, err := loopUDP()
	if err != nil {
		_ = d.Respond(503, "Local media unavailable", nil)
		return
	}
	defer media.Close()
	if err = d.RespondSDP(localSDP(media.LocalAddr().(*net.UDPAddr).Port)); err != nil {
		return
	}
	in.fixture.inStats.accepted.Add(1)
	defer func() {
		bye, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		reqBye := sip.NewRequest(sip.BYE, contact.Address)
		reqBye.SetTransport("UDP")
		reqBye.Laddr = sip.Addr{IP: localIPv4, Hostname: "127.0.0.1"}
		_ = d.WriteBye(bye, reqBye)
	}()
	_ = relaySIP(decision.ctx, d.Context(), media, other, decision.audioIn, decision.audioOut)
}

// Only a vetted ephemeral REGISTER contact from this fixture can be used.
func (f *mockSIP) dialRegisteredMock(ring *ringingCall) {
	if ring.ctx.Err() != nil {
		return
	}
	f.registration.mu.Lock()
	target := f.registration.address
	f.registration.mu.Unlock()
	if target.Host != "127.0.0.1" || target.User != browserIdentity || target.Port < 1024 {
		return
	}
	signal, err := loopUDP()
	if err != nil {
		return
	}
	defer signal.Close()
	media, err := loopUDP()
	if err != nil {
		return
	}
	defer media.Close()
	ua, err := quietSIPUA(fixtureCaller)
	if err != nil {
		return
	}
	defer ua.Close()
	cli, err := localhostClient(ua, signal.LocalAddr().String())
	if err != nil {
		return
	}
	srv, err := sipgo.NewServer(ua, sipgo.WithServerLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		return
	}
	dialogs := sipgo.NewDialogClientCache(cli, sip.ContactHeader{Address: sip.Uri{User: fixtureCaller, Host: "127.0.0.1", Port: signal.LocalAddr().(*net.UDPAddr).Port}})
	// sipgo marks the dialog ended before it writes the BYE response.
	// Keep the fixture UAC socket open until the handler has acknowledged it.
	byeStarted, byeFinished := make(chan struct{}), make(chan struct{})
	var byeOnce sync.Once
	srv.OnBye(func(req *sip.Request, tx sip.ServerTransaction) {
		matched, e := dialogs.MatchRequestDialog(req)
		if e != nil {
			return
		}
		byeOnce.Do(func() {
			close(byeStarted)
			defer close(byeFinished)
			if matched.ReadBye(req, tx) == nil {
				f.inStats.hangups.Add(1)
			}
		})
	})
	defer func() {
		select {
		case <-byeStarted:
			select {
			case <-byeFinished:
			case <-time.After(time.Second):
			}
		default:
		}
	}()
	go func() { _ = srv.ServeUDP(signal) }()
	d, err := dialogs.Invite(ring.ctx, target, localSDP(media.LocalAddr().(*net.UDPAddr).Port),
		sip.NewHeader("Content-Type", "application/sdp"), sip.NewHeader(ringHeader, ring.id),
		sip.NewHeader(proofHeader, f.incomingProof(ring.id, signal.LocalAddr().(*net.UDPAddr).Port, media.LocalAddr().(*net.UDPAddr).Port)))
	if err != nil {
		return
	}
	defer d.Close()
	safetyTimer := time.AfterFunc(ring.timeout+4*time.Second, func() { _ = ua.Close(); _ = signal.Close() })
	defer safetyTimer.Stop()
	var other *net.UDPAddr
	err = d.WaitAnswer(ring.ctx, sipgo.AnswerOptions{OnResponse: func(res *sip.Response) error {
		if res.IsSuccess() {
			c := res.Contact()
			if c == nil || c.Address.Host != target.Host || c.Address.User != target.User || c.Address.Port != target.Port || len(res.GetHeaders("Record-Route")) != 0 {
				return errMockSIP
			}
			var err error
			other, err = readLocalSDP(res.Body())
			return err
		}
		return nil
	}})
	if err != nil {
		return
	}
	ack, done := context.WithTimeout(context.Background(), time.Second)
	err = d.Ack(ack)
	done()
	if err != nil {
		return
	}
	safetyTimer.Stop()
	call, stop := context.WithTimeout(ring.ctx, maxCall+3*time.Second)
	defer stop()
	byeDone := context.AfterFunc(d.Context(), stop)
	defer byeDone()
	defer func() {
		if d.Context().Err() != nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = d.Bye(cleanup)
	}()
	f.echoLocalRTP(call, media, other, &f.inStats.received, &f.inStats.returned)
}
