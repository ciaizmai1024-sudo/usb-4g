package gateway

import (
	"context"
	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestLANDigestDiagoLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	probe, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	_ = probe.Close()
	auth, e := newLANDigest("iphone", "12345678901234567890", "test-lan")
	if e != nil {
		t.Fatal(e)
	}
	var challenges, accepted atomic.Int32
	middleware := func(next sipgo.RequestHandler) sipgo.RequestHandler {
		return func(req *sip.Request, tx sip.ServerTransaction) {
			if req.Method != sip.INVITE {
				next(req, tx)
				return
			}
			host, _, err := net.SplitHostPort(req.Source())
			if err != nil {
				_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden", nil))
				return
			}
			ip := net.ParseIP(host)
			if !auth.verify(req, ip) {
				chal, err := auth.challenge(ip)
				if err != nil {
					_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Internal Error", nil))
					return
				}
				res := sip.NewResponseFromRequest(req, 401, "Unauthorized", nil)
				res.AppendHeader(sip.NewHeader("WWW-Authenticate", chal.String()))
				challenges.Add(1)
				_ = tx.Respond(res)
				return
			}
			accepted.Add(1)
			next(req, tx)
		}
	}
	ua, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer ua.Close()
	serverDone := make(chan struct{})
	server := diago.NewDiago(ua, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}), diago.WithServerRequestMiddleware(middleware))
	if e = server.ServeBackground(ctx, func(d *diago.DialogServerSession) {
		defer close(serverDone)
		med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}})
		if err == nil {
			defer med.Close()
			<-d.Context().Done()
		}
	}); e != nil {
		t.Fatal(e)
	}
	clientUA, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer clientUA.Close()
	client := diago.NewDiago(clientUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	d, m, e := client.Invite(ctx, sip.Uri{User: "10010", Host: "127.0.0.1", Port: port}, diago.InviteOptions{Username: "iphone", Password: "12345678901234567890"})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	defer m.Close()
	if challenges.Load() != 1 || accepted.Load() != 1 {
		t.Fatalf("challenge=%d accepted=%d", challenges.Load(), accepted.Load())
	}
	if e = d.Hangup(ctx); e != nil {
		t.Fatal(e)
	}
	select {
	case <-serverDone:
	case <-ctx.Done():
		t.Fatal("server cleanup timeout")
	}
}
