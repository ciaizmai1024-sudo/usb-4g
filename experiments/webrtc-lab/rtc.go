package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/sdp/v3"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

const (
	maxOffer      = 12 << 10
	connectBudget = 10 * time.Second
	maxCall       = time.Minute
)

var (
	errBusy     = errors.New("RTC mock line busy")
	errNotFound = errors.New("RTC session not found")
	errOffer    = errors.New("invalid RTC audio offer")
)

type offerAnswer struct {
	ID  string `json:"id"`
	SDP string `json:"sdp"`
}

type lab struct {
	mu       sync.Mutex
	app      context.Context
	api      *webrtc.API
	active   *probe
	mock     *mockSIP
	incoming *localIncoming
	ringing  *ringingCall
	stopping bool
}
type probe struct {
	id, owner   string
	pc          *webrtc.PeerConnection
	stop        context.CancelFunc
	done        chan struct{}
	mediaMu     sync.Mutex
	mediaClosed bool
	mockDone    chan struct{}
	ring        *ringingCall
}

// Only the known loopback address is needed. Limiting the interface
// inventory here also avoids querying any host interfaces or routes.
type loopbackNet struct{ stdnet.Net }

func localInterface() *transport.Interface {
	i := transport.NewInterface(net.Interface{Name: "loopback", Index: 1, MTU: 65536, Flags: net.FlagUp | net.FlagLoopback})
	i.AddAddress(&net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)})
	return i
}
func (*loopbackNet) Interfaces() ([]*transport.Interface, error) {
	return []*transport.Interface{localInterface()}, nil
}
func (*loopbackNet) InterfaceByName(name string) (*transport.Interface, error) {
	if name == "loopback" {
		return localInterface(), nil
	}
	return nil, transport.ErrInterfaceNotFound
}
func (*loopbackNet) InterfaceByIndex(index int) (*transport.Interface, error) {
	if index == 1 {
		return localInterface(), nil
	}
	return nil, transport.ErrInterfaceNotFound
}
func (n *loopbackNet) ListenUDP(network string, a *net.UDPAddr) (transport.UDPConn, error) {
	if (network != "udp" && network != "udp4") || a == nil || !a.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		return nil, errors.New("lab UDP requires loopback")
	}
	return n.Net.ListenUDP("udp4", a)
}
func (n *loopbackNet) ListenPacket(network, address string) (net.PacketConn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" || (network != "udp" && network != "udp4") {
		return nil, errors.New("lab packet listener requires loopback")
	}
	return n.Net.ListenPacket("udp4", address)
}

func settingsLite(lite bool) webrtc.SettingEngine {
	settings := webrtc.SettingEngine{}
	settings.SetNet(&loopbackNet{})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.Equal(net.IPv4(127, 0, 0, 1)) })
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.SetLite(lite)
	return settings
}

func rtcAPI(lite bool) (*webrtc.API, error) {
	engine := &webrtc.MediaEngine{}
	if err := engine.RegisterCodec(pcmu(), webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(settingsLite(lite)), webrtc.WithMediaEngine(engine)), nil
}

func newLab(app context.Context) (*lab, error) {
	api, err := rtcAPI(true)
	if err != nil {
		return nil, err
	}
	return &lab{app: app, api: api}, nil
}

func pcmu() webrtc.RTPCodecParameters {
	return webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypePCMU, ClockRate: 8000, Channels: 1,
	}, PayloadType: 0}
}

// A single audio m-line is mandatory; Pion independently negotiates PCMU.
// Remove remote non-loopback/mDNS/relay candidates to keep the mock local.
// ICE-lite accepts a browser's validated incoming check as peer-reflexive.
func localOffer(raw string) (string, error) {
	if len(raw) == 0 || len(raw) > maxOffer || strings.ContainsRune(raw, '\x00') {
		return "", errOffer
	}
	var offer sdp.SessionDescription
	if err := offer.UnmarshalString(raw); err != nil || len(offer.MediaDescriptions) != 1 {
		return "", errOffer
	}
	m := offer.MediaDescriptions[0]
	if m.MediaName.Media != "audio" || m.MediaName.Port.Value == 0 || strings.Join(m.MediaName.Protos, "/") != "UDP/TLS/RTP/SAVPF" {
		return "", errOffer
	}
	hasPCMU := false
	for _, format := range m.MediaName.Formats {
		if format == "0" {
			hasPCMU = true
			break
		}
	}
	if !hasPCMU {
		return "", errOffer
	}
	filter := func(attrs []sdp.Attribute) ([]sdp.Attribute, error) {
		good := attrs[:0]
		for _, attr := range attrs {
			switch attr.Key {
			case "inactive", "sendonly", "recvonly":
				return nil, errOffer
			case "rtpmap":
				if strings.HasPrefix(attr.Value, "0 ") && !strings.EqualFold(attr.Value, "0 PCMU/8000") && !strings.EqualFold(attr.Value, "0 PCMU/8000/1") {
					return nil, errOffer
				}
			case "candidate":
				fields := strings.Fields(attr.Value)
				if len(fields) < 8 || !strings.EqualFold(fields[2], "udp") || fields[4] != "127.0.0.1" || fields[6] != "typ" || fields[7] != "host" {
					continue
				}
			}
			good = append(good, attr)
		}
		return good, nil
	}
	var e error
	if offer.Attributes, e = filter(offer.Attributes); e != nil {
		return "", e
	}
	if m.Attributes, e = filter(m.Attributes); e != nil {
		return "", e
	}
	rawOffer, e := offer.Marshal()
	if e != nil {
		return "", errOffer
	}
	return string(rawOffer), nil
}

func (l *lab) offer(request context.Context, owner, raw string) (offerAnswer, error) {
	return l.offerMedia(request, owner, raw, nil)
}
func (l *lab) offerIncoming(request context.Context, owner, id, raw string) (offerAnswer, error) {
	ring, err := l.getRinging(owner, id)
	if err != nil {
		return offerAnswer{}, err
	}
	return l.offerMedia(request, owner, raw, ring)
}
func (l *lab) offerMedia(request context.Context, owner, raw string, ring *ringingCall) (answer offerAnswer, err error) {
	offer, e := localOffer(raw)
	if request.Err() != nil || owner == "" || e != nil {
		return answer, errOffer
	}
	l.mu.Lock()
	if l.stopping || l.app.Err() != nil || l.active != nil || l.ringing != ring || ring != nil && (ring.claimed || ring.ctx.Err() != nil) {
		l.mu.Unlock()
		return answer, errBusy
	}
	var token [16]byte
	if _, e = rand.Read(token[:]); e != nil {
		l.mu.Unlock()
		return answer, errOffer
	}
	media, e := l.api.NewPeerConnection(webrtc.Configuration{})
	if e != nil {
		l.mu.Unlock()
		return answer, errOffer
	}
	run, stop := context.WithTimeout(l.app, maxCall)
	p := &probe{id: hex.EncodeToString(token[:]), owner: owner, pc: media, stop: stop, done: make(chan struct{})}
	l.active = p
	if ring != nil {
		ring.claimed = true
		p.ring = ring
	}
	l.mu.Unlock()
	connected := make(chan struct{})
	var once sync.Once
	media.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			once.Do(func() { close(connected) })
		case webrtc.PeerConnectionStateDisconnected, webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			stop()
		}
	})
	if ring != nil {
		detachRing := context.AfterFunc(ring.ctx, stop)
		context.AfterFunc(run, func() { detachRing() })
	}
	go l.lifecycle(run, connected, p)
	detachRequest := context.AfterFunc(request, stop)
	defer func() {
		if !detachRequest() || err != nil {
			stop()
		}
	}()
	dest, e := webrtc.NewTrackLocalStaticRTP(pcmu().RTPCodecCapability, "echo", "usb4g-rtc-lab")
	if e != nil {
		return answer, errOffer
	}
	sender, e := media.AddTrack(dest)
	if e != nil {
		return answer, errOffer
	}
	go func() {
		for {
			if _, _, e := sender.ReadRTCP(); e != nil {
				return
			}
		}
	}()
	media.OnTrack(func(in *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if !strings.EqualFold(in.Codec().MimeType, webrtc.MimeTypePCMU) {
			stop()
			return
		}
		if ring != nil {
			p.mediaMu.Lock()
			if p.mediaClosed || p.mockDone != nil {
				p.mediaMu.Unlock()
				return
			}
			closed := make(chan struct{})
			p.mockDone = closed
			p.mediaMu.Unlock()
			defer close(closed)
			defer stop()
			media := incomingDecision{ctx: run, audioIn: in, audioOut: dest, finished: make(chan struct{})}
			select {
			case <-ring.ctx.Done():
				return
			case <-run.Done():
				ring.cancel()
				return
			case ring.decision <- media:
			}
			select {
			case <-ring.ctx.Done():
			case <-media.finished:
			case <-run.Done():
				select {
				case <-media.finished:
				case <-ring.ctx.Done():
				case <-time.After(3 * time.Second):
					ring.cancel()
				}
			}
			return
		}
		if f := l.mock; f != nil {
			p.mediaMu.Lock()
			if p.mediaClosed || p.mockDone != nil {
				p.mediaMu.Unlock()
				return
			}
			closed := make(chan struct{})
			p.mockDone = closed
			p.mediaMu.Unlock()
			defer close(closed)
			defer stop()
			_ = f.bindCall(run, in, dest)
			return
		}
		interval, packets := time.Now(), 0
		for {
			packet, _, e := in.ReadRTP()
			if e != nil {
				return
			}
			if time.Since(interval) >= time.Second {
				interval, packets = time.Now(), 0
			}
			packets++
			if packets > 120 || len(packet.Payload) == 0 || len(packet.Payload) > 960 {
				continue
			}
			if e = dest.WriteRTP(packet); e != nil {
				return
			}
		}
	})
	if e = media.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); e != nil {
		return answer, errOffer
	}
	desc, e := media.CreateAnswer(nil)
	if e != nil {
		return answer, errOffer
	}
	waiting := webrtc.GatheringCompletePromise(media)
	if e = media.SetLocalDescription(desc); e != nil {
		return answer, errOffer
	}
	select {
	case <-request.Done():
		return answer, request.Err()
	case <-run.Done():
		return answer, errOffer
	case <-waiting:
	}
	local := media.LocalDescription()
	if local == nil || request.Err() != nil || run.Err() != nil {
		return answer, errOffer
	}
	return offerAnswer{ID: p.id, SDP: local.SDP}, nil
}
func (l *lab) lifecycle(ctx context.Context, connected <-chan struct{}, p *probe) {
	timer := time.NewTimer(connectBudget)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	case <-connected:
		<-ctx.Done()
	}
	p.stop()
	p.mediaMu.Lock()
	p.mediaClosed = true
	joined := p.mockDone
	p.mediaMu.Unlock()
	if p.ring != nil && joined == nil {
		p.ring.cancel()
	}
	_ = p.pc.Close()
	if joined != nil {
		<-joined
	}
	l.mu.Lock()
	if l.active == p {
		l.active = nil
	}
	close(p.done)
	l.mu.Unlock()
}
func (l *lab) end(owner, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active == nil || l.active.owner != owner || l.active.id != id {
		return errNotFound
	}
	l.active.stop()
	return nil
}
func (l *lab) close() {
	l.mu.Lock()
	l.stopping = true
	p := l.active
	ring := l.ringing
	l.mu.Unlock()
	if ring != nil {
		ring.cancel()
	}
	if p != nil {
		p.stop()
		<-p.done
	}
	if ring != nil {
		select {
		case <-ring.done:
		case <-time.After(3 * time.Second):
		}
	}
}
