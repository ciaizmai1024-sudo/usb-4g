package gateway

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

// Real loopback SIP/RTP, fake cellular controller and audio. No device access.
func TestDiagoToFakeCellFullDuplexAndBye(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	probe, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	probe.Close()
	ua, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer ua.Close()
	f := &fakeController{}
	coord, _ := NewOutboundCoordinator("123456789", 30*time.Second, f)
	fakeAudio := &channelModem{capture: make(chan []int16, 4), inject: make(chan []int16, 4), closed: make(chan struct{})}
	finished := make(chan error, 1)
	server := diago.NewDiago(ua, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	e = server.ServeBackground(ctx, func(d *diago.DialogServerSession) {
		if d.ToUser() != "123456789" {
			finished <- d.Respond(403, "Forbidden", nil)
			return
		}
		err := coord.Run(d.Context(), d.ToUser(), func(run context.Context) error {
			med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}})
			if err != nil {
				return err
			}
			adapted, err := NewNegotiatedPCMU(med)
			if err != nil {
				_ = med.Close()
				return err
			}
			bridge, err := NewAudioBridge(adapted, fakeAudio, 0, med.Close)
			if err != nil {
				_ = med.Close()
				return err
			}
			return bridge.Run(run)
		})
		finished <- err
	})
	if e != nil {
		t.Fatal(e)
	}
	clientUA, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer clientUA.Close()
	client := diago.NewDiago(clientUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	d, med, e := client.Invite(ctx, sip.Uri{User: "123456789", Host: "127.0.0.1", Port: port}, diago.InviteOptions{})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	defer med.Close()
	r, e := med.AudioReader()
	if e != nil {
		t.Fatal(e)
	}
	w, e := med.AudioWriter()
	if e != nil {
		t.Fatal(e)
	}
	fakeAudio.capture <- make([]int16, 640)
	packet := make([]byte, 160)
	for i := range packet {
		packet[i] = 0xff
	}
	for i := 0; i < 4; i++ {
		if _, e = w.Write(packet); e != nil {
			t.Fatal(e)
		}
	}
	select {
	case samples := <-fakeAudio.inject:
		if len(samples) != 80 {
			t.Fatal(len(samples))
		}
	case <-ctx.Done():
		t.Fatal("no fake modem uplink")
	}
	buf := make([]byte, media.RTPBufSize)
	n, e := r.Read(buf)
	if e != nil || n != 160 {
		t.Fatalf("fake modem downlink n=%d %v", n, e)
	}
	if e = d.Hangup(ctx); e != nil {
		t.Fatal(e)
	}
	select {
	case e := <-finished:
		if e != nil && !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal("cleanup timeout")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dials != 1 || f.hangs != 1 {
		t.Fatalf("dials=%d hangups=%d", f.dials, f.hangs)
	}
}
