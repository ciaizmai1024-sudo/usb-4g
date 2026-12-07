package gateway

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

// Runs the actual PTY-only Python broker against a fake PTY modem. This test
// cannot open a real modem and never sends a real call or SMS.
func TestBrokerCellWithActualPTYHarness(t *testing.T) {
	if _, e := exec.LookPath("python3"); e != nil {
		t.Skip("python3 missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "broker.sock")
	script := `import os,pty,sys,tty,select,time
m,s=pty.openpty();tty.setraw(s)
print(os.ttyname(s),flush=True)
active=False
buf=b''
while True:
 r,_,_=select.select([m],[],[],.1)
 if not r: continue
 try: b=os.read(m,4096)
 except OSError: break
 if not b: break
 buf+=b
 while b'\r' in buf:
  cmd,buf=buf.split(b'\r',1)
  if cmd==b'AT+CLCC': os.write(m,b'\r\n'+(b'+CLCC: 1,0,0,0,0\r\n' if active else b'')+b'OK\r\n')
  elif cmd==b'ATD10010;': active=True;os.write(m,b'\r\nOK\r\n')
  elif cmd==b'AT+CHUP': active=False;os.write(m,b'\r\nNO CARRIER\r\nOK\r\n')
  else: os.write(m,b'\r\nERROR\r\n')`
	modem := exec.CommandContext(ctx, "python3", "-u", "-c", script)
	out, e := modem.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	modem.Stderr = os.Stderr
	if e = modem.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { _ = modem.Process.Kill(); _ = modem.Wait() }()
	line, e := bufio.NewReader(out).ReadString('\n')
	if e != nil {
		t.Fatal(e)
	}
	ptyPath := strings.TrimSpace(line)
	broker := exec.CommandContext(ctx, "python3", "-u", "atbroker.py", "--fake-pty", ptyPath, "--socket", path, "--authorized-test-number", "10010")
	bp, e := broker.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	broker.Stderr = os.Stderr
	if e = broker.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { _ = broker.Process.Kill(); _ = broker.Wait() }()
	ready, e := bufio.NewReader(bp).ReadString('\n')
	if e != nil || !strings.HasPrefix(ready, "FAKE_APP_PTY=") {
		t.Fatalf("broker start %q %v", ready, e)
	}
	client, e := NewBrokerClientForProcess(path, time.Second, uint32(os.Geteuid()), int32(broker.Process.Pid))
	if e != nil {
		t.Fatal(e)
	}
	status, e := client.Status(ctx)
	if e != nil || !status.Connected || status.Ambiguous {
		t.Fatalf("broker status: %+v %v", status, e)
	}
	cell := newBrokerCell(client)
	cell.poll = 20 * time.Millisecond
	c, e := NewOutboundCoordinator("10010", 30*time.Second, cell)
	if e != nil {
		t.Fatal(e)
	}
	probe, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	_ = probe.Close()
	ua, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer ua.Close()
	mockAudio := &channelModem{capture: make(chan []int16, 4), inject: make(chan []int16, 4), closed: make(chan struct{})}
	finished := make(chan error, 1)
	auth, e := newLANDigest("iphone", "12345678901234567890", "test-lan")
	if e != nil {
		t.Fatal(e)
	}
	var accepted atomic.Int32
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
				challenge, err := auth.challenge(ip)
				if err != nil {
					_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Internal Error", nil))
					return
				}
				res := sip.NewResponseFromRequest(req, 401, "Unauthorized", nil)
				res.AppendHeader(sip.NewHeader("WWW-Authenticate", challenge.String()))
				_ = tx.Respond(res)
				return
			}
			accepted.Add(1)
			next(req, tx)
		}
	}
	dg := diago.NewDiago(ua, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}), diago.WithServerRequestMiddleware(middleware))
	if e = dg.ServeBackground(ctx, func(d *diago.DialogServerSession) {
		finished <- c.Run(d.Context(), d.ToUser(), func(run context.Context) error {
			med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}})
			if err != nil {
				return err
			}
			adapted, err := NewNegotiatedPCMU(med)
			if err != nil {
				_ = med.Close()
				return err
			}
			bridge, err := NewAudioBridge(adapted, mockAudio, 0, med.Close)
			if err != nil {
				_ = med.Close()
				return err
			}
			return bridge.Run(run)
		})
	}); e != nil {
		t.Fatal(e)
	}
	clientUA, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer clientUA.Close()
	dialer := diago.NewDiago(clientUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	badCtx, badCancel := context.WithTimeout(ctx, 3*time.Second)
	_, _, e = dialer.Invite(badCtx, sip.Uri{User: "10010", Host: "127.0.0.1", Port: port}, diago.InviteOptions{Username: "iphone", Password: "incorrect-password"})
	badCancel()
	if e == nil || accepted.Load() != 0 {
		t.Fatal("invalid credentials reached call handler")
	}
	// The broker's one-shot authorization remains available after rejection.
	dialog, med, e := dialer.Invite(ctx, sip.Uri{User: "10010", Host: "127.0.0.1", Port: port}, diago.InviteOptions{Username: "iphone", Password: "12345678901234567890"})
	if e != nil {
		t.Fatal(e)
	}
	defer dialog.Close()
	defer med.Close()
	if accepted.Load() != 1 {
		t.Fatal("authenticated INVITE not accepted exactly once")
	}
	r, e := med.AudioReader()
	if e != nil {
		t.Fatal(e)
	}
	w, e := med.AudioWriter()
	if e != nil {
		t.Fatal(e)
	}
	mockAudio.capture <- make([]int16, 640)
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
	case frame := <-mockAudio.inject:
		if len(frame) != 80 {
			t.Fatal("invalid fake uplink")
		}
	case <-ctx.Done():
		t.Fatal("fake uplink timeout")
	}
	buf := make([]byte, media.RTPBufSize)
	n, e := r.Read(buf)
	if e != nil || n != 160 {
		t.Fatal("fake downlink", n, e)
	}
	if e = dialog.Hangup(ctx); e != nil {
		t.Fatal(e)
	}
	select {
	case e = <-finished:
		// With the broker-issued lease the idle release is acknowledged, so the
		// coordinator can confirm the line is free instead of locking forever.
		if e != nil && !errors.Is(e, context.Canceled) {
			t.Fatalf("cleanup not confirmed: %v", e)
		}
		phase, _ := c.machine.State()
		if phase != CallIdle {
			t.Fatalf("confirmed idle recorded as %v", phase)
		}
	case <-ctx.Done():
		t.Fatal("call cleanup timeout")
	}
	if e = c.Run(ctx, "10010", func(context.Context) error { return nil }); e == nil {
		t.Fatal("one-shot reused")
	}
}
