package gateway

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
)

// A softphone behind a Tailscale subnet router or NAT advertises an SDP media
// address the gateway cannot reach, while its packets still arrive. Without
// symmetric RTP the gateway's audio goes into the void: the caller is heard but
// hears nothing back.
func TestSymmetricRTPReachesClientWithUnroutableSDPAddress(t *testing.T) {
	for _, tc := range []struct {
		name      string
		nat       int
		wantAudio bool
	}{
		{"control: SDP address only", media.RTPNATDisabled, false},
		{"symmetric RTP learns the real source", media.RTPNATSymetric, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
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
			serverDone := make(chan struct{})
			if err := server.ServeBackground(ctx, func(d *diago.DialogServerSession) {
				defer close(serverDone)
				med, err := d.Answer(diago.AnswerOptions{Codecs: codec.Codecs, RTPNAT: tc.nat})
				if err != nil {
					t.Error(err)
					return
				}
				defer med.Close()
				adapted, err := NewModemPCMU(med)
				if err != nil {
					t.Error(err)
					return
				}
				buf := make([]byte, media.RTPBufSize)
				if _, err = adapted.Reader.Read(buf); err != nil {
					t.Error(err)
					return
				}
				frame := bytes.Repeat([]byte{0x55}, 160)
				for i := 0; i < 25; i++ {
					if _, err = adapted.Writer.Write(frame); err != nil {
						return
					}
				}
			}); err != nil {
				t.Fatal(err)
			}

			clientUA, err := sipgo.NewUA()
			if err != nil {
				t.Fatal(err)
			}
			defer clientUA.Close()
			// 192.0.2.0/24 is TEST-NET-1: nothing there will ever answer.
			client := diago.NewDiago(clientUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", MediaExternalIP: net.IPv4(192, 0, 2, 77)}), diago.WithMediaConfig(codec))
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
			if err := med.MediaSession().WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: 1, Timestamp: 160, SSRC: 7}, Payload: bytes.Repeat([]byte{0xff}, 160)}); err != nil {
				t.Fatal(err)
			}
			got := make(chan bool, 1)
			go func() {
				buf := make([]byte, media.RTPBufSize)
				n, err := adapted.Reader.Read(buf)
				got <- err == nil && n == 160 && bytes.Equal(buf[:n], bytes.Repeat([]byte{0x55}, 160))
			}()
			select {
			case ok := <-got:
				// The control leg may also end with a read error when the far side
				// gives up; only a delivered, correct frame counts as audio.
				if ok != tc.wantAudio {
					t.Fatalf("audio delivered = %v, want %v", ok, tc.wantAudio)
				}
			case <-time.After(2 * time.Second):
				if tc.wantAudio {
					t.Fatal("gateway audio never reached the client: RTP is not symmetric")
				}
			}
			_ = dialog.Hangup(ctx)
			select {
			case <-serverDone:
			case <-time.After(3 * time.Second):
			}
		})
	}
}
