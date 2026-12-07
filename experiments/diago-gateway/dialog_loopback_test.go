package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"sync/atomic"
)

// Two real Diago user agents on 127.0.0.1 exercise actual INVITE/SDP/ACK,
// RTP and BYE. This is not a LAN listener or a hardware call.
func TestDiagoLoopbackDialogAndPCMU(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	probe, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	probe.Close()
	serverUA, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer serverUA.Close()
	server := diago.NewDiago(serverUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	finished := make(chan error, 1)
	serverReturned := make(chan struct{})
	serverReady := make(chan *NegotiatedPCMU, 1)
	e = server.ServeBackground(ctx, func(d *diago.DialogServerSession) {
		if d.ToUser() != "600" {
			finished <- d.Respond(403, "Forbidden", nil)
			return
		}
		med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}})
		if err != nil {
			finished <- err
			return
		}
		defer med.Close()
		adapted, err := NewNegotiatedPCMU(med)
		if err != nil {
			finished <- err
			return
		}
		serverReady <- adapted
		r, w := adapted.Reader, adapted.Writer
		buf := make([]byte, media.RTPBufSize)
		n, err := r.Read(buf)
		if err == nil {
			_, err = w.Write(buf[:n])
		}
		finished <- err
		select {
		case <-d.Context().Done():
		case <-ctx.Done():
		}
		close(serverReturned)
	})
	if e != nil {
		t.Fatal(e)
	}
	clientUA, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer clientUA.Close()
	client := diago.NewDiago(clientUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: 0}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	d, med, e := client.Invite(ctx, sip.Uri{User: "600", Host: "127.0.0.1", Port: port}, diago.InviteOptions{})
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
	input := bytes.Repeat([]byte{0x7f}, 160)
	for i := 0; i < 4; i++ {
		if n, e := w.Write(input); e != nil || n != 160 {
			t.Fatal(n, e)
		}
	}
	output := make([]byte, media.RTPBufSize)
	n, e := r.Read(output)
	if e != nil || !bytes.Equal(output[:n], input) {
		t.Fatalf("RTP echo n=%d err=%v", n, e)
	}
	select {
	case <-serverReady:
	case <-ctx.Done():
		t.Fatal("media adapter not ready")
	}
	select {
	case e := <-finished:
		if e != nil && !errorsIsClosed(e) {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := d.Hangup(ctx); err != nil {
		t.Fatal("BYE failed:", err)
	}
	select {
	case <-serverReturned:
	case <-ctx.Done():
		t.Fatal("server did not observe BYE:", ctx.Err())
	}
}
func errorsIsClosed(e error) bool { return errors.Is(e, io.EOF) || errors.Is(e, net.ErrClosed) }

// Confirm an unauthenticated INVITE can be denied before the Diago dialog
// handler. This is policy middleware, not Digest authentication.
func TestDiagoMiddlewareRejectsAnonymousInvite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	probe.Close()
	ua, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer ua.Close()
	var reached atomic.Bool
	middleware := func(next sipgo.RequestHandler) sipgo.RequestHandler {
		return func(req *sip.Request, tx sip.ServerTransaction) {
			if req.Method == sip.INVITE {
				_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden", nil))
				return
			}
			next(req, tx)
		}
	}
	srv := diago.NewDiago(ua, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}), diago.WithServerRequestMiddleware(middleware))
	if err = srv.ServeBackground(ctx, func(*diago.DialogServerSession) { reached.Store(true) }); err != nil {
		t.Fatal(err)
	}
	clientUA, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer clientUA.Close()
	client := diago.NewDiago(clientUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}))
	_, _, err = client.Invite(ctx, sip.Uri{User: "600", Host: "127.0.0.1", Port: port}, diago.InviteOptions{})
	if err == nil || reached.Load() {
		t.Fatalf("anonymous INVITE reached handler: %v", err)
	}
}
