package gateway

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
)

// The gateway is the SIP UAC for a cellular incoming call. A forward sequence
// jump on this leg must not silence it behind a fixed jitter playout window.
func TestLANIncomingPCMUPlaysFrameAfterSequenceJump(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	_ = probe.Close()
	serverUA, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer serverUA.Close()
	codec := diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}
	server := diago.NewDiago(serverUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}), diago.WithMediaConfig(codec))
	second := make(chan struct{})
	serverErr := make(chan error, 1)
	if err := server.ServeBackground(ctx, func(d *diago.DialogServerSession) {
		med, err := d.Answer(diago.AnswerOptions{Codecs: codec.Codecs})
		if err != nil {
			serverErr <- err
			return
		}
		defer med.Close()
		for i, seq := range []uint16{70, 170} {
			if i > 0 {
				select {
				case <-second:
				case <-ctx.Done():
					return
				}
			}
			packet := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: seq, Timestamp: uint32(seq) * 160, SSRC: 42}, Payload: bytes.Repeat([]byte{byte(i + 1)}, 160)}
			if err := med.MediaSession().WriteRTP(packet); err != nil {
				serverErr <- err
				return
			}
		}
		select {
		case <-d.Context().Done():
		case <-ctx.Done():
		}
	}); err != nil {
		t.Fatal(err)
	}
	clientUA, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer clientUA.Close()
	client := diago.NewDiago(clientUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}), diago.WithMediaConfig(codec))
	dialog, med, err := client.Invite(ctx, sip.Uri{User: "600", Host: "127.0.0.1", Port: port}, diago.InviteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dialog.Close()
	defer med.Close()
	adapted, err := NewModemPCMU(med)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		got := make(chan error, 1)
		go func(want byte) {
			buf := make([]byte, media.RTPBufSize)
			n, err := adapted.Reader.Read(buf)
			if err == nil && !bytes.Equal(buf[:n], bytes.Repeat([]byte{want}, 160)) {
				err = fmt.Errorf("unexpected PCMU payload: length %d", n)
			}
			got <- err
		}(byte(i))
		select {
		case err := <-got:
			if err != nil {
				t.Fatal(err)
			}
		case err := <-serverErr:
			t.Fatal(err)
		case <-time.After(time.Second):
			t.Fatalf("PCMU frame %d did not reach the reader after sequence transition", i)
		}
		if i == 1 {
			close(second)
		}
	}
	if err := dialog.Hangup(ctx); err != nil {
		t.Fatal(err)
	}
}
