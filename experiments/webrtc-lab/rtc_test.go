package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestMockPeerSendsAndReceivesPCMU(t *testing.T)  { testMockPeer(t, false, false, false) }
func TestMockSIPDigestPCMUAndBye(t *testing.T)       { testMockPeer(t, true, false, false) }
func TestMockSIPPeerDisconnectCleansUp(t *testing.T) { testMockPeer(t, true, true, false) }
func TestMockRegisteredIncomingBrowserAnswersOneCall(t *testing.T) {
	testMockPeer(t, true, false, true)
}
func testMockPeer(t *testing.T, viaSIP, dropPeer, inbound bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	l, e := newLab(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if viaSIP {
		fixture, e := newMockSIP()
		if e != nil {
			t.Fatal(e)
		}
		defer fixture.close()
		l.mock = fixture
	}
	if inbound {
		fixture, e := newIncoming(l, l.mock)
		if e != nil {
			t.Fatal(e)
		}
		defer fixture.close()
		l.incoming = fixture
		if l.mock.registration.count.Load() != 1 {
			t.Fatal("synthetic SIP REGISTER not completed")
		}
	}
	defer l.close()
	api, e := rtcAPI(false)
	if e != nil {
		t.Fatal(e)
	}
	pc, e := api.NewPeerConnection(webrtc.Configuration{})
	if e != nil {
		t.Fatal(e)
	}
	defer pc.Close()
	tr, e := webrtc.NewTrackLocalStaticRTP(pcmu().RTPCodecCapability, "fake-mic", "test")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pc.AddTrack(tr); e != nil {
		t.Fatal(e)
	}
	receiving := make(chan []byte, 1)
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		packet, _, err := track.ReadRTP()
		if err == nil {
			receiving <- packet.Payload
		}
	})
	gathered := webrtc.GatheringCompletePromise(pc)
	desc, e := pc.CreateOffer(nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = pc.SetLocalDescription(desc); e != nil {
		t.Fatal(e)
	}
	select {
	case <-gathered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var answer offerAnswer
	if inbound {
		ring, err := l.simulateIncoming(ctx, "browser-a", defaultRing)
		if err != nil {
			t.Fatal(err)
		}
		if l.pending("browser-a") != ring.id || l.pending("browser-b") != "" {
			t.Fatal("pending call owner mismatch")
		}
		if _, err = l.offerIncoming(ctx, "browser-b", ring.id, pc.LocalDescription().SDP); err != errNotFound {
			t.Fatal("foreign answer allowed", err)
		}
		if _, err = l.offer(ctx, "browser-b", pc.LocalDescription().SDP); err != errBusy {
			t.Fatal("outbound bypassed pending ring reservation", err)
		}
		type result struct {
			answer offerAnswer
			err    error
		}
		results := make(chan result, 2)
		start := make(chan struct{})
		offer := pc.LocalDescription().SDP
		for i := 0; i < 2; i++ {
			go func() {
				<-start
				a, err := l.offerIncoming(ctx, "browser-a", ring.id, offer)
				results <- result{a, err}
			}()
		}
		close(start)
		won, lost := 0, 0
		for i := 0; i < 2; i++ {
			result := <-results
			if result.err == nil {
				answer = result.answer
				won++
			} else if result.err == errBusy {
				lost++
			} else {
				t.Fatal(result.err)
			}
		}
		if won != 1 || lost != 1 {
			t.Fatal("expected exactly one accept", won, lost)
		}
	} else {
		answer, e = l.offer(ctx, "browser-a", pc.LocalDescription().SDP)
	}
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(answer.SDP, "a=candidate:") || !strings.Contains(answer.SDP, "127.0.0.1") {
		t.Fatal("server did not negotiate local ICE candidate")
	}
	if _, e = l.offer(ctx, "browser-b", pc.LocalDescription().SDP); e != errBusy {
		t.Fatal("second session did not lose", e)
	}
	if e = l.end("browser-b", answer.ID); e != errNotFound {
		t.Fatal("wrong session ended media", e)
	}
	if inbound && l.mock.inStats.accepted.Load() != 0 {
		t.Fatal("SIP answered before WebRTC media")
	}
	if viaSIP && l.mock.stats.challenges.Load() != 0 {
		t.Fatal("SIP signaling preceded browser media")
	}
	l.mu.Lock()
	done := l.active.done
	l.mu.Unlock()
	if e = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}); e != nil {
		t.Fatal(e)
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	wave := bytes.Repeat([]byte{0xe6, 0x95}, 80)
	next := uint16(0)
	for {
		select {
		case packet := <-receiving:
			if !bytes.Equal(packet, wave) {
				t.Fatal("echo bytes changed")
			}
			if dropPeer {
				if e = pc.Close(); e != nil {
					t.Fatal(e)
				}
			} else if e = l.end("browser-a", answer.ID); e != nil {
				t.Fatal(e)
			}
			select {
			case <-done:
				if inbound {
					st := &l.mock.inStats
					until := time.Now().Add(time.Second)
					for st.hangups.Load() == 0 && time.Now().Before(until) {
						time.Sleep(time.Millisecond)
					}
					if st.ringing.Load() != 1 || st.accepted.Load() != 1 || st.received.Load() == 0 || st.returned.Load() == 0 || st.hangups.Load() != 1 {
						t.Fatalf("wanted one incoming SIP answer and BYE plus two-way RTP: %d %d %d %d %d", st.ringing.Load(), st.accepted.Load(), st.received.Load(), st.returned.Load(), st.hangups.Load())
					}
				} else if viaSIP {
					st := &l.mock.stats
					until := time.Now().Add(time.Second)
					for st.hangups.Load() == 0 && time.Now().Before(until) {
						time.Sleep(5 * time.Millisecond)
					}
					if st.challenges.Load() != 1 || st.answered.Load() != 1 || st.received.Load() == 0 || st.returned.Load() == 0 || st.hangups.Load() != 1 {
						t.Fatalf("expected exactly one Digest/authenticated SIP dialog, RTP both ways and BYE; got %d %d %d %d %d", st.challenges.Load(), st.answered.Load(), st.received.Load(), st.returned.Load(), st.hangups.Load())
					}
				}
				return
			case <-ctx.Done():
				t.Fatal("cleanup did not finish")
			}
		case <-ticker.C:
			if pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
				continue
			}
			next++
			p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: next, Timestamp: uint32(next) * 160, SSRC: 1}, Payload: wave}
			if e = tr.WriteRTP(&p); e != nil {
				t.Fatal(e)
			}
		case <-ctx.Done():
			t.Fatalf("no echo (state %s): %v", pc.ConnectionState(), ctx.Err())
		}
	}
}
func TestLocalOfferFiltersUnsupportedMedia(t *testing.T) {
	const fixture = "v=0\r\no=- 123 1 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 0\r\na=rtpmap:0 PCMU/8000\r\na=sendrecv\r\na=candidate:1 1 udp 100 127.0.0.1 9999 typ host\r\na=candidate:2 1 udp 100 external.local 9999 typ host\r\n"
	clean, e := localOffer(fixture)
	if e != nil || strings.Contains(clean, "external.local") || !strings.Contains(clean, "typ host") {
		t.Fatal("offer filtering failed", e)
	}
	for _, bad := range []string{
		strings.ReplaceAll(fixture, "m=audio", "m=video"),
		strings.ReplaceAll(fixture, "a=sendrecv", "a=recvonly"),
		strings.ReplaceAll(fixture, "PCMU/8000", "OPUS/48000"),
		fixture + "m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n",
		strings.Repeat("A", maxOffer+1),
	} {
		if _, e = localOffer(bad); e != errOffer {
			t.Fatal("invalid media accepted")
		}
	}
}
func TestLabHTTPRejectsUntrustedSignaling(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l, e := newLab(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer l.close()
	h, e := newLabHTTP("127.0.0.1:18989", "synthetic-lab-password", l)
	if e != nil {
		t.Fatal(e)
	}
	call := func(method, url, origin, csrf string, cookie *http.Cookie, login bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, url, strings.NewReader(`{"sdp":"fake"}`))
		r.RemoteAddr = "127.0.0.1:1234"
		if login {
			r.SetBasicAuth("lab", "synthetic-lab-password")
		}
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const root = "http://127.0.0.1:18989"
	if w := call("GET", root+"/api/session", "", "", nil, false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := call("GET", "http://not-loopback.test/api/session", "", "", nil, true); w.Code != 403 {
		t.Fatal(w.Code)
	}
	w := call("GET", root+"/api/session", "", "", nil, true)
	var result struct {
		CSRF string `json:"csrf"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &result); e != nil || w.Code != 200 || result.CSRF == "" {
		t.Fatal(w.Code, e)
	}
	c := w.Result().Cookies()[0]
	if w := call("POST", root+"/api/offer", "https://elsewhere.test", result.CSRF, c, true); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := call("POST", root+"/api/offer", root, "", c, true); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := call("POST", root+"/api/offer", root, result.CSRF, c, true); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_audio_offer") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestSyntheticSIPRejectsExternalAndWrongCodec(t *testing.T) {
	fixture := string(localSDP(12345))
	if _, err := readLocalSDP([]byte(fixture)); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		strings.Replace(fixture, "c=IN IP4 127.0.0.1", "c=IN IP4 192.0.2.5", 1),
		strings.Replace(fixture, "RTP/AVP 0", "RTP/AVP 8", 1),
		strings.Replace(fixture, "ptime:20", "ptime:60", 1),
	} {
		if _, err := readLocalSDP([]byte(s)); err == nil {
			t.Fatal("mock routed unsupported SDP")
		}
	}
}

func TestRegisteredMockIncomingRejectionCancellationAndExpiry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	l, e := newLab(ctx)
	if e != nil {
		t.Fatal(e)
	}
	f, e := newMockSIP()
	if e != nil {
		t.Fatal(e)
	}
	defer f.close()
	l.mock = f
	fixture, e := newIncoming(l, f)
	if e != nil {
		t.Fatal(e)
	}
	defer fixture.close()
	l.incoming = fixture
	defer l.close()
	ring, e := l.simulateIncoming(ctx, "owner", defaultRing)
	if e != nil {
		t.Fatal(e)
	}
	if e = l.rejectIncoming("other", ring.id); e != errNotFound {
		t.Fatal(e)
	}
	if e = l.rejectIncoming("owner", ring.id); e != nil {
		t.Fatal(e)
	}
	waitRing(t, ctx, ring)
	if f.inStats.rejected.Load() != 1 || f.inStats.accepted.Load() != 0 {
		t.Fatal("rejection did not send one final without accepting")
	}
	ring, e = l.simulateIncoming(ctx, "owner", defaultRing)
	if e != nil {
		t.Fatal(e)
	}
	ring.cancel()
	waitRing(t, ctx, ring)
	until := time.Now().Add(time.Second)
	for f.inStats.cancelled.Load() == 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if f.inStats.cancelled.Load() != 1 || f.inStats.accepted.Load() != 0 {
		t.Fatal("CANCEL did not retire ringing call")
	}
	ring, e = l.simulateIncoming(ctx, "owner", 200*time.Millisecond)
	if e != nil {
		t.Fatal(e)
	}
	waitRing(t, ctx, ring)
	if f.inStats.expired.Load() != 1 || f.inStats.accepted.Load() != 0 || l.pending("owner") != "" {
		t.Fatal("expiry did not retire ringing call")
	}
}
func waitRing(t *testing.T, ctx context.Context, ring *ringingCall) {
	t.Helper()
	select {
	case <-ring.done:
	case <-ctx.Done():
		t.Fatal("ring did not release", ctx.Err())
	}
}

func TestIncomingHTTPRequiresOwnerAndCSRF(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l, e := newLab(ctx)
	if e != nil {
		t.Fatal(e)
	}
	f, e := newMockSIP()
	if e != nil {
		t.Fatal(e)
	}
	defer f.close()
	l.mock = f
	in, e := newIncoming(l, f)
	if e != nil {
		t.Fatal(e)
	}
	defer in.close()
	l.incoming = in
	defer l.close()
	const origin = "http://127.0.0.1:18989"
	h, e := newLabHTTP("127.0.0.1:18989", "synthetic-incoming-test", l)
	if e != nil {
		t.Fatal(e)
	}
	call := func(method, path, body, remoteOrigin, csrf string, c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+"/api/"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:10000"
		req.SetBasicAuth("lab", "synthetic-incoming-test")
		if c != nil {
			req.AddCookie(c)
		}
		if method == "POST" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", remoteOrigin)
			req.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	value := func(w *httptest.ResponseRecorder, name string) string {
		t.Helper()
		var m map[string]json.RawMessage
		if e := json.Unmarshal(w.Body.Bytes(), &m); e != nil {
			t.Fatal(e)
		}
		var v string
		if e := json.Unmarshal(m[name], &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	first := call("GET", "session", "", "", "", nil)
	second := call("GET", "session", "", "", "", nil)
	c1, c2 := first.Result().Cookies()[0], second.Result().Cookies()[0]
	x1, x2 := value(first, "csrf"), value(second, "csrf")
	if w := call("POST", "ring", "{}", origin, "", c1); w.Code != 403 {
		t.Fatal("missing CSRF allowed", w.Code)
	}
	if w := call("POST", "ring", "{}", "http://example.test", x1, c1); w.Code != 403 {
		t.Fatal("cross-origin allowed", w.Code)
	}
	result := call("POST", "ring", "{}", origin, x1, c1)
	token := value(result, "id")
	if result.Code != 200 || len(token) != 32 {
		t.Fatal("mock ring did not initialize", result.Code)
	}
	if w := call("GET", "ring", "", "", "", c2); w.Code != 200 || value(w, "id") != "" {
		t.Fatal("foreign session saw ring", w.Code)
	}
	if w := call("POST", "answer", `{"id":"`+token+`","sdp":"invalid"}`, origin, x2, c2); w.Code != 404 {
		t.Fatal("foreign browser reached answer negotiation", w.Code)
	}
	if w := call("POST", "reject", `{"id":"`+token+`"}`, origin, x1, c1); w.Code != 200 {
		t.Fatal("owner could not reject", w.Code)
	}
}
