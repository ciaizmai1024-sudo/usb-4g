package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

// This prototype is deliberately limited to 20 ms G.711 PCMU, no RTCP/SRTP,
// no comfort noise, no DTMF events, no transcoding beyond standard G.711.
const samplesPerPacket = 160

type mediaBackend interface {
	Start(context.Context) (<-chan []int16, error)
	Write([]int16) error
	Close() error
}

// echoBackend is an explicitly fake LAN test device. It never accesses a modem.
type echoBackend struct {
	ch     chan []int16
	mu     sync.Mutex
	closed bool
}

func newEcho() *echoBackend                                          { return &echoBackend{ch: make(chan []int16, 5)} }
func (e *echoBackend) Start(context.Context) (<-chan []int16, error) { return e.ch, nil }
func (e *echoBackend) Write(p []int16) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errors.New("backend closed")
	}
	frame := append([]int16(nil), p...)
	select {
	case e.ch <- frame:
	default:
		select {
		case <-e.ch:
		default:
		}
		select {
		case e.ch <- frame:
		default:
		}
	}
	return nil
}
func (e *echoBackend) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		e.closed = true
		close(e.ch)
	}
	return nil
}

func pcmToUlaw(sample int16) byte {
	x := int(sample)
	sign := 0
	if x < 0 {
		sign = 0x80
		x = -x
	}
	if x > 32635 {
		x = 32635
	}
	x += 0x84
	exp := 7
	for mask := 0x4000; exp > 0 && (x&mask) == 0; mask >>= 1 {
		exp--
	}
	mantissa := (x >> (exp + 3)) & 0xf
	return ^byte(sign | exp<<4 | mantissa)
}
func ulawToPCM(b byte) int16 {
	u := ^b
	t := ((int(u) & 15) << 3) + 0x84
	t <<= (u >> 4) & 7
	if u&0x80 != 0 {
		return int16(0x84 - t)
	}
	return int16(t - 0x84)
}

// parseOffer pins the advertised RTP IP to the authenticated SIP source IP.
// This avoids using the gateway as an arbitrary UDP reflector.
func parseOffer(raw []byte, sipIP net.IP) (*net.UDPAddr, error) {
	if len(raw) == 0 || len(raw) > 8192 {
		return nil, errors.New("missing or oversized SDP")
	}
	var d sdp.SessionDescription
	if err := d.Unmarshal(raw); err != nil {
		return nil, err
	}
	var selected *net.UDPAddr
	for _, m := range d.MediaDescriptions {
		if m.MediaName.Media != "audio" {
			return nil, errors.New("non-audio media unsupported")
		}
		if selected != nil {
			return nil, errors.New("multiple audio streams unsupported")
		}
		if strings.Join(m.MediaName.Protos, "/") != "RTP/AVP" || m.MediaName.Port.Value < 1024 || m.MediaName.Port.Value > 65535 {
			return nil, errors.New("unsupported media transport or port")
		}
		hasPCMU := false
		for _, f := range m.MediaName.Formats {
			if f == "0" {
				hasPCMU = true
			}
		}
		if !hasPCMU {
			return nil, errors.New("PCMU required")
		}
		for _, a := range m.Attributes {
			switch a.Key {
			case "inactive", "sendonly", "recvonly", "crypto", "fingerprint", "ice-ufrag":
				return nil, errors.New("unsupported SDP mode")
			}
			if a.Key == "ptime" && a.Value != "20" {
				return nil, errors.New("only 20 ms ptime supported")
			}
			if a.Key == "rtpmap" && strings.HasPrefix(a.Value, "0 ") && !strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(a.Value, "0 ")), "PCMU/8000") {
				return nil, errors.New("invalid PCMU mapping")
			}
		}
		for _, a := range d.Attributes {
			switch a.Key {
			case "inactive", "sendonly", "recvonly", "crypto", "fingerprint", "ice-ufrag":
				return nil, errors.New("unsupported session mode")
			}
		}
		c := m.ConnectionInformation
		if c == nil {
			c = d.ConnectionInformation
		}
		if c == nil || c.NetworkType != "IN" || c.AddressType != "IP4" || c.Address == nil {
			return nil, errors.New("IPv4 SDP address required")
		}
		ip := net.ParseIP(c.Address.Address)
		if ip == nil || ip.To4() == nil || !ip.Equal(sipIP) {
			return nil, errors.New("RTP IP must match SIP source")
		}
		selected = &net.UDPAddr{IP: ip.To4(), Port: m.MediaName.Port.Value}
	}
	if selected == nil {
		return nil, errors.New("no audio stream")
	}
	return selected, nil
}

func answerSDP(ip net.IP, port int) []byte {
	return []byte(fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=usb4g experimental\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=ptime:20\r\na=sendrecv\r\n", ip.String(), ip.String(), port))
}

type mediaSession struct {
	conn    *net.UDPConn
	peer    *net.UDPAddr
	cancel  context.CancelFunc
	backend mediaBackend
	done    sync.WaitGroup
	once    sync.Once
}

func startMedia(ctx context.Context, bindIP net.IP, peer *net.UDPAddr, backend mediaBackend) (*mediaSession, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: bindIP})
	if err != nil {
		return nil, err
	}
	frames, err := backend.Start(ctx)
	if err != nil {
		conn.Close()
		return nil, err
	}
	cctx, cancel := context.WithCancel(ctx)
	m := &mediaSession{conn: conn, peer: peer, cancel: cancel, backend: backend}
	m.done.Add(2)
	go m.receive(cctx)
	go m.send(cctx, frames)
	return m, nil
}
func (m *mediaSession) close() {
	m.once.Do(func() { m.cancel(); m.conn.Close(); m.done.Wait(); m.backend.Close() })
}
func (m *mediaSession) receive(ctx context.Context) {
	defer m.done.Done()
	buf := make([]byte, 2048)
	var have bool
	var last uint16
	var ssrc uint32
	for {
		_ = m.conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, src, err := m.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if e, ok := err.(net.Error); ok && e.Timeout() {
				continue
			}
			return
		}
		if !src.IP.Equal(m.peer.IP) || src.Port != m.peer.Port {
			continue
		}
		var p rtp.Packet
		if p.Unmarshal(buf[:n]) != nil || p.Version != 2 || p.PayloadType != 0 || len(p.Payload) != samplesPerPacket {
			continue
		}
		if have && (p.SSRC != ssrc || int16(p.SequenceNumber-last) <= 0) {
			continue
		}
		have = true
		last = p.SequenceNumber
		ssrc = p.SSRC
		pcm := make([]int16, samplesPerPacket)
		for i, b := range p.Payload {
			pcm[i] = ulawToPCM(b)
		}
		if m.backend.Write(pcm) != nil {
			return
		}
	}
}
func (m *mediaSession) send(ctx context.Context, in <-chan []int16) {
	defer m.done.Done()
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	var seq uint16
	var ts uint32
	var ssrcBytes [4]byte
	if _, err := rand.Read(ssrcBytes[:]); err != nil {
		return
	}
	ssrc := binary.BigEndian.Uint32(ssrcBytes[:])
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pcm := make([]int16, samplesPerPacket)
			select {
			case frame, ok := <-in:
				if !ok {
					return
				}
				if len(frame) == samplesPerPacket {
					copy(pcm, frame)
				}
			default:
			}
			payload := make([]byte, samplesPerPacket)
			for i, s := range pcm {
				payload[i] = pcmToUlaw(s)
			}
			p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: seq, Timestamp: ts, SSRC: ssrc}, Payload: payload}
			b, err := p.Marshal()
			if err != nil {
				return
			}
			_, _ = m.conn.WriteToUDP(b, m.peer)
			seq++
			ts += samplesPerPacket
		}
	}
}
