package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

// freePort reserves an UDP or TCP port by binding and closing it.
func freePort(t *testing.T, network string) int {
	t.Helper()
	var c net.ListenConfig
	switch network {
	case "udp4":
		conn, err := c.ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.LocalAddr().(*net.UDPAddr).Port
	default:
		l, err := c.Listen(context.Background(), "tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
}

// TestGatewayBinaryWithPTYBroker exercises the actual command: config file,
// digest SIP listener, broker IPC, the cellular coordinator, the audio bridge,
// the status endpoint and signal-driven shutdown. The modem is a PTY fake, so
// this proves wiring and lifecycle only, never cellular audio.
func TestGatewayBinaryWithPTYBroker(t *testing.T) {
	if _, e := exec.LookPath("python3"); e != nil {
		t.Skip("python3 missing")
	}
	goTool, e := exec.LookPath("go")
	if e != nil {
		t.Skip("go tool missing; cannot build the gateway command")
	}
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelBuild()

	dir := t.TempDir()
	if e = os.Chmod(dir, 0o700); e != nil {
		t.Fatal(e)
	}
	binary := filepath.Join(dir, "gateway")
	build := exec.CommandContext(buildCtx, goTool, "build", "-o", binary, "./cmd/gateway")
	build.Stderr = os.Stderr
	if e = build.Run(); e != nil {
		t.Fatalf("build gateway: %v", e)
	}

	cancelBuild()
	// Cold compilation must not spend the time reserved for the SIP dialogs.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Fake modem that also answers the read-only diagnostic queries.
	incomingR, incomingW, e := os.Pipe()
	if e != nil {
		t.Fatal(e)
	}
	defer incomingW.Close()
	modemScript := `import os,pty,sys,tty,select
m,s=pty.openpty();tty.setraw(s)
trigger=int(sys.argv[1])
print(os.ttyname(s),flush=True)
active=False;incoming=False;answered=False
buf=b''
while True:
 r,_,_=select.select([m,trigger],[],[],.1)
 if trigger in r:
  data=os.read(trigger,64)
  if data:
   incoming=True;answered=False
   os.write(m,b'\r\nRING\r\n+CRING: VOICE\r\n+CLIP: "+12025550123",145\r\n')
 if m not in r: continue
 try: b=os.read(m,4096)
 except OSError: break
 if not b: break
 buf+=b
 while b'\r' in buf:
  cmd,buf=buf.split(b'\r',1)
  if cmd==b'AT+CLCC':
   if incoming and not answered: line=b'+CLCC: 1,1,4,0,0,"+12025550123",145\r\n'
   elif incoming and answered: line=b'+CLCC: 1,1,0,0,0,"+12025550123",145\r\n'
   else: line=b'+CLCC: 1,0,0,0,0\r\n' if active else b''
   os.write(m,b'\r\n'+line+b'OK\r\n')
  elif cmd==b'ATA': answered=True;active=True;os.write(m,b'\r\nOK\r\n');print('EVENT answer',flush=True)
  elif cmd==b'ATD10010;': active=True;os.write(m,b'\r\nOK\r\n');print('EVENT dial',flush=True)
  elif cmd==b'AT+CHUP': active=False;incoming=False;answered=False;os.write(m,b'\r\nNO CARRIER\r\nOK\r\n');print('EVENT hangup',flush=True)
  elif cmd==b'AT+CGMR': os.write(m,b'\r\n+CGMR: ML307A-DSLN-MTSH1S00\r\nOK\r\n')
  elif cmd.startswith(b'AT*REGRW=r,'): os.write(m,b'\r\n*REGRW: 8030F2B8, 7E4065DC\r\nOK\r\n')
  else: os.write(m,b'\r\nERROR\r\n')`
	modem := exec.CommandContext(ctx, "python3", "-u", "-c", modemScript, "3")
	modem.ExtraFiles = []*os.File{incomingR}
	modemOut, e := modem.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	modem.Stderr = os.Stderr
	if e = modem.Start(); e != nil {
		t.Fatal(e)
	}
	_ = incomingR.Close()
	defer func() { _ = modem.Process.Kill(); _ = modem.Wait() }()
	modemReader := bufio.NewReader(modemOut)
	line, e := modemReader.ReadString('\n')
	if e != nil {
		t.Fatal(e)
	}
	ptyPath := strings.TrimSpace(line)
	events := &lockedStrings{}
	go func() {
		for {
			l, err := modemReader.ReadString('\n')
			if l != "" {
				events.add(strings.TrimSpace(l))
			}
			if err != nil {
				return
			}
		}
	}()

	socket := filepath.Join(dir, "broker.sock")
	broker := exec.CommandContext(ctx, "python3", "-u", "atbroker.py", "--fake-pty", ptyPath, "--socket", socket, "--authorized-test-number", "10010")
	brokerOut, e := broker.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	broker.Stderr = os.Stderr
	if e = broker.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { _ = broker.Process.Kill(); _ = broker.Wait() }()
	if ready, e := bufio.NewReader(brokerOut).ReadString('\n'); e != nil || !strings.HasPrefix(ready, "FAKE_APP_PTY=") {
		t.Fatalf("broker start %q %v", ready, e)
	}
	incomingClient, e := NewBrokerClient(socket, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	incoming, e := incomingClient.IncomingCall(ctx)
	if e != nil || incoming.State != "none" || incoming.Generation == "" {
		t.Fatalf("unexpected initial incoming-call snapshot: %+v, %v", incoming, e)
	}
	if _, e = incomingW.Write([]byte("ring")); e != nil {
		t.Fatal(e)
	}
	incomingDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(incomingDeadline) {
		incoming, e = incomingClient.IncomingCall(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if incoming.State == "ringing" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if incoming.State != "ringing" || incoming.Caller != "+12025550123" {
		t.Fatalf("incoming event not normalized: %+v", incoming)
	}
	cell := newBrokerCell(incomingClient)
	if e = cell.AnswerIncoming(ctx, incoming); e != nil {
		t.Fatalf("broker answer: %v", e)
	}
	if e = cell.Hangup(ctx); e != nil {
		t.Fatalf("answered call hangup: %v", e)
	}
	if e = cell.ConfirmIdleAfterHangup(ctx); e != nil {
		t.Fatalf("answered call idle confirmation: %v", e)
	}

	sipPort := freePort(t, "udp4")
	statusPort := freePort(t, "tcp4")
	secret := filepath.Join(dir, "secret")
	if e = os.WriteFile(secret, []byte("0123456789abcdef0123456789\n"), 0o600); e != nil {
		t.Fatal(e)
	}
	config := filepath.Join(dir, "config.json")
	body := fmt.Sprintf(`{"mode":"mock-modem","sip":{"bind_host":"127.0.0.1","port":%d,"realm":"usb4g-test","user":"iphone","password_file":%q,"lan_cidrs":["127.0.0.0/8"]},"call":{"authorized_number":"10010","max_duration_seconds":30},"broker":{"socket":%q},"audio":{"capture_channel":0},"status_listen":"127.0.0.1:%d","expected_firmware":"ML307A-DSLN-MTSH1S00"}`, sipPort, secret, socket, statusPort)
	if e = os.WriteFile(config, []byte(body), 0o600); e != nil {
		t.Fatal(e)
	}

	// First prove the startup checks work without serving a call.
	probe := exec.CommandContext(ctx, binary, "-config", config, "-dry-run")
	probe.Stderr = os.Stderr
	if e = probe.Run(); e != nil {
		t.Fatalf("dry run failed: %v", e)
	}

	gatewayCmd := exec.Command(binary, "-config", config)
	gatewayLog := &lockedBuffer{}
	gatewayCmd.Stdout = gatewayLog
	gatewayCmd.Stderr = gatewayLog
	if e = gatewayCmd.Start(); e != nil {
		t.Fatal(e)
	}
	waited := make(chan error, 1)
	go func() { waited <- gatewayCmd.Wait() }()
	defer func() {
		select {
		case <-waited:
		default:
			_ = gatewayCmd.Process.Signal(syscall.SIGINT)
			select {
			case <-waited:
			case <-time.After(5 * time.Second):
				_ = gatewayCmd.Process.Kill()
			}
		}
	}()

	client := &http.Client{Timeout: 2 * time.Second}
	var status map[string]any
	ready := false
	for i := 0; i < 60 && !ready; i++ {
		res, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/status", statusPort))
		if err == nil {
			if err = json.NewDecoder(res.Body).Decode(&status); err == nil {
				ready = true
			}
			res.Body.Close()
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !ready {
		t.Fatalf("status endpoint never came up: %s", gatewayLog.String())
	}
	if status["mode"] != "mock-modem" || status["dial_allowed"] != true {
		t.Fatalf("unexpected status: %v", status)
	}

	// Register a local SIP phone, then drive a second incoming call through
	// the gateway's event poller, Contact routing, broker ATA lease and media
	// cleanup. This is loopback/PTy evidence only.
	phoneSocket, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	defer phoneSocket.Close()
	phonePort := phoneSocket.LocalAddr().(*net.UDPAddr).Port
	phoneUA, e := sipgo.NewUA(sipgo.WithUserAgent("iphone"))
	if e != nil {
		t.Fatal(e)
	}
	defer phoneUA.Close()
	phoneServer, e := sipgo.NewServer(phoneUA)
	if e != nil {
		t.Fatal(e)
	}
	phone := diago.NewDiago(phoneUA, diago.WithServer(phoneServer),
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: phonePort}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	phoneLegs := make(chan *diago.DialogServerSession, 1)
	phone.HandleFunc(func(call *diago.DialogServerSession) {
		phoneMedia, answerErr := call.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}})
		if answerErr != nil {
			return
		}
		phoneLegs <- call
		<-call.Context().Done()
		_ = phoneMedia.Close()
	})
	// ServeBackground reports its listener ready before sipgo puts the
	// bound socket into the connection pool. Wait for the receive loop
	// instead, so REGISTER reuses that socket instead of binding it again.
	phoneReady := make(chan struct{})
	phoneServed := make(chan error, 1)
	go func() {
		defer close(phoneServed)
		phoneServed <- phoneServer.ServeUDP(&readyReadPacketConn{PacketConn: phoneSocket, ready: phoneReady})
	}()
	defer func() {
		_ = phoneSocket.Close()
		<-phoneServed
	}()
	select {
	case <-phoneReady:
	case e = <-phoneServed:
		t.Fatalf("start loopback phone: %v", e)
	case <-ctx.Done():
		t.Fatalf("start loopback phone: %v", ctx.Err())
	}
	phoneRegistration, e := phone.RegisterTransaction(ctx, sip.Uri{User: "iphone", Host: "127.0.0.1", Port: sipPort}, diago.RegisterOptions{
		Username: "iphone", Password: "0123456789abcdef0123456789", Expiry: 60 * time.Second,
	})
	if e != nil {
		t.Fatalf("create loopback registration: %v", e)
	}
	if e = phoneRegistration.Register(ctx); e != nil {
		t.Fatalf("register loopback phone: %v log=%s", e, gatewayLog.String())
	}
	defer func() {
		unregisterCtx, unregisterCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer unregisterCancel()
		_ = phoneRegistration.Unregister(unregisterCtx)
	}()
	countEvents := func(want string) int {
		count := 0
		for _, event := range events.all() {
			if event == want {
				count++
			}
		}
		return count
	}
	priorAnswers := countEvents("EVENT answer")
	priorHangups := countEvents("EVENT hangup")
	if _, e = incomingW.Write([]byte("ring")); e != nil {
		t.Fatal(e)
	}
	var phoneCall *diago.DialogServerSession
	select {
	case phoneCall = <-phoneLegs:
	case <-time.After(8 * time.Second):
		t.Fatalf("registered phone was not invited: %s", gatewayLog.String())
	}
	answerDeadline := time.Now().Add(5 * time.Second)
	for countEvents("EVENT answer") == priorAnswers && time.Now().Before(answerDeadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if countEvents("EVENT answer") != priorAnswers+1 {
		t.Fatalf("broker ATA did not occur after SIP answer: %s", gatewayLog.String())
	}
	if e = phoneCall.Hangup(ctx); e != nil {
		t.Fatalf("incoming phone BYE: %v", e)
	}
	hangupDeadline := time.Now().Add(5 * time.Second)
	for countEvents("EVENT hangup") == priorHangups && time.Now().Before(hangupDeadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if countEvents("EVENT hangup") != priorHangups+1 {
		t.Fatalf("cellular incoming cleanup not observed: %s", gatewayLog.String())
	}

	ua, e := sipgo.NewUA()
	if e != nil {
		t.Fatal(e)
	}
	defer ua.Close()
	uac := diago.NewDiago(ua,
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	d, med, e := uac.Invite(ctx, sip.Uri{User: "10010", Host: "127.0.0.1", Port: sipPort}, diago.InviteOptions{
		Username: "iphone", Password: "0123456789abcdef0123456789",
	})
	if e != nil {
		t.Fatalf("invite: %v log=%s", e, gatewayLog.String())
	}
	defer d.Close()
	defer med.Close()
	reader, e := med.AudioReader()
	if e != nil {
		t.Fatal(e)
	}
	writer, e := med.AudioWriter()
	if e != nil {
		t.Fatal(e)
	}
	packet := make([]byte, 160)
	for i := range packet {
		packet[i] = 0xff
	}
	sent := 0
	// 250 paced frames is five seconds of audio. The gateway must keep up with a
	// real softphone's rate, not merely receive a handful of packets.
	recvRead := make(chan int, 1)
	go func() {
		buf := make([]byte, media.RTPBufSize)
		count := 0
		for count < 6 {
			if _, err := reader.Read(buf); err != nil {
				break
			}
			count++
		}
		recvRead <- count
	}()
	for sent < 250 {
		if _, e = writer.Write(packet); e != nil {
			t.Fatalf("rtp write: %v", e)
		}
		sent++
		time.Sleep(20 * time.Millisecond)
	}
	got := 0
	select {
	case got = <-recvRead:
	case <-time.After(5 * time.Second):
	}
	if e = d.Hangup(ctx); e != nil {
		t.Fatalf("bye: %v", e)
	}
	if got < 3 {
		t.Fatalf("downlink frames from the paced mock modem = %d, log=%s", got, gatewayLog.String())
	}

	// The command must have recorded the call and its RTP counters.
	callDone := false
	for i := 0; i < 40 && !callDone; i++ {
		res, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/status", statusPort))
		if err == nil {
			if err = json.NewDecoder(res.Body).Decode(&status); err == nil {
				if in, _ := status["rtp_in"].(float64); in >= 200 {
					callDone = true
				}
			}
			res.Body.Close()
		}
		if !callDone {
			time.Sleep(150 * time.Millisecond)
		}
	}
	if !callDone {
		t.Fatalf("uplink did not sustain the softphone rate: %v log=%s", status, gatewayLog.String())
	}
	if out, _ := status["rtp_out"].(float64); out < 3 {
		t.Fatalf("rtp_out=%v", out)
	}
	if accepted, _ := status["accepted"].(float64); accepted != 2 {
		t.Fatalf("accepted=%v", accepted)
	}

	// Graceful shutdown must report a summary and exit.
	if e = gatewayCmd.Process.Signal(syscall.SIGINT); e != nil {
		t.Fatal(e)
	}
	select {
	case e = <-waited:
		if e != nil {
			t.Fatalf("gateway exited with %v log=%s", e, gatewayLog.String())
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("gateway did not shut down; log=%s", gatewayLog.String())
	}
	logged := gatewayLog.String()
	// The current PTY broker cannot acknowledge a released call lease, so an
	// uncertain cleanup is one legitimate outcome; a cancelled media context
	// after BYE is the other. Both must be reported, never hidden.
	if !strings.Contains(logged, "gateway summary") || !strings.Contains(logged, "call ended with error") {
		t.Fatalf("missing completion or summary line in log:\n%s", logged)
	}
	if !strings.Contains(logged, "cellular state uncertain") && !strings.Contains(logged, "err=cancelled") {
		t.Fatalf("call failure was not classified in log:\n%s", logged)
	}
	if strings.Contains(logged, "UDP ref went negative") {
		t.Log("known sipgo UDP shutdown warning observed")
	}
	// One incoming answer/release and one outgoing dial/hangup are expected.
	seen := events.all()
	dials, hangs := 0, 0
	for _, l := range seen {
		switch l {
		case "EVENT dial":
			dials++
		case "EVENT hangup":
			hangs++
		}
	}
	if dials != 1 || hangs != 3 {
		t.Fatalf("fake modem saw dials=%d hangups=%d events=%v", dials, hangs, seen)
	}
}

// readyReadPacketConn signals once sipgo enters the UDP receive loop.
type readyReadPacketConn struct {
	net.PacketConn
	ready chan struct{}
	once  sync.Once
}

func (c *readyReadPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	c.once.Do(func() { close(c.ready) })
	return c.PacketConn.ReadFrom(p)
}

// lockedBuffer collects a child process's output for assertions.
type lockedBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	return len(p), nil
}
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

// lockedStrings collects line-oriented markers.
type lockedStrings struct {
	mu   sync.Mutex
	vals []string
}

func (s *lockedStrings) add(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vals = append(s.vals, v)
}
func (s *lockedStrings) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.vals...)
}
