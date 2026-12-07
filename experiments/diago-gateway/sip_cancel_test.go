package gateway

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

type cancelDuringSetup struct {
	entered chan struct{}
	hangs   chan struct{}
}

func (c *cancelDuringSetup) ConfirmIdle(context.Context) error  { return nil }
func (c *cancelDuringSetup) Dial(context.Context, string) error { return nil }
func (c *cancelDuringSetup) WaitActive(ctx context.Context) error {
	close(c.entered)
	<-ctx.Done()
	return ctx.Err()
}
func (c *cancelDuringSetup) Hangup(ctx context.Context) error {
	select {
	case c.hangs <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (c *cancelDuringSetup) ConfirmIdleAfterHangup(context.Context) error { return nil }

func TestDiagoCancelDuringFakeCellSetup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	p, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	port := p.LocalAddr().(*net.UDPAddr).Port
	_ = p.Close()
	cell := &cancelDuringSetup{entered: make(chan struct{}), hangs: make(chan struct{}, 1)}
	coord, e := NewOutboundCoordinator("10010", 30*time.Second, cell)
	if e != nil {
		t.Fatal(e)
	}
	ua, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer ua.Close()
	finished := make(chan error, 1)
	var cancelSeen atomic.Bool
	middleware := func(next sipgo.RequestHandler) sipgo.RequestHandler {
		return func(req *sip.Request, tx sip.ServerTransaction) {
			if req.Method == sip.INVITE {
				tx.OnCancel(func(*sip.Request) { cancelSeen.Store(true) })
			}
			next(req, tx)
		}
	}
	server := diago.NewDiago(ua, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}), diago.WithServerRequestMiddleware(middleware))
	if e = server.ServeBackground(ctx, func(d *diago.DialogServerSession) {
		if err := d.Respond(180, "Ringing", nil); err != nil {
			finished <- err
			return
		}
		finished <- coord.Run(d.Context(), d.ToUser(), func(context.Context) error { return errors.New("media must not start") })
	}); e != nil {
		t.Fatal(e)
	}
	cua, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer cua.Close()
	client := diago.NewDiago(cua, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	inviteCtx, stopInvite := context.WithCancel(ctx)
	defer stopInvite()
	inviteDone := make(chan error, 1)
	go func() {
		d, m, err := client.Invite(inviteCtx, sip.Uri{User: "10010", Host: "127.0.0.1", Port: port}, diago.InviteOptions{})
		if m != nil {
			_ = m.Close()
		}
		if d != nil {
			_ = d.Close()
		}
		inviteDone <- err
	}()
	select {
	case <-cell.entered:
	case <-ctx.Done():
		t.Fatal("fake cell did not start")
	}
	stopInvite()
	select {
	case <-cell.hangs:
	case <-ctx.Done():
		t.Fatal("CANCEL did not hang up fake cell")
	}
	select {
	case e = <-finished:
		if e == nil {
			t.Fatal("cancel returned success")
		}
	case <-ctx.Done():
		t.Fatal("server did not finish")
	}
	select {
	case e = <-inviteDone:
		if e == nil {
			t.Fatal("invite unexpectedly succeeded")
		}
	case <-ctx.Done():
		t.Fatal("client did not finish")
	}
	if !cancelSeen.Load() {
		t.Fatal("SIP CANCEL was not observed")
	}
}
