package gatewayapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"

	gateway "example.com/usb4g/diago-gateway"
	"example.com/usb4g/diago-gateway/internal/sip/registrar"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	dirChmod := os.Chmod(dir, 0o700)
	if dirChmod != nil {
		t.Fatal(dirChmod)
	}
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, []byte("0123456789abcdef0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(body, "%s", secret)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const baseConfig = `{
 "mode":"mock-modem",
 "sip":{"bind_host":"127.0.0.1","port":5060,"realm":"lan","user":"iphone","password_file":"%s","lan_cidrs":["172.20.10.0/28"]},
 "call":{"authorized_number":"10010","max_duration_seconds":45},
 "broker":{"socket":"/run/usb4g-atbroker.sock"},
 "audio":{"capture_channel":0},
 "expected_firmware":"ML307A-DSLN-MTSH1S00"
}`

func TestLoadConfigValidAndDefaults(t *testing.T) {
	path := writeConfig(t, baseConfig)
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Broker.TimeoutMS != 3000 || cfg.StatusListen != "127.0.0.1:8898" {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
	if cfg.Call.AuthorizedNumber != "10010" {
		t.Fatal(cfg.Call.AuthorizedNumber)
	}
	if cfg.Call.MaxAttempts != 1 || cfg.Call.RetryGapSeconds != 20 || cfg.Call.IncomingRingTimeoutSeconds != 20 {
		t.Fatalf("call retry defaults not applied: %+v", cfg.Call)
	}
}

type incomingPolicyCell struct {
	rejected int
	event    gateway.IncomingCall
}

func (c *incomingPolicyCell) ConfirmIdle(context.Context) error                          { return nil }
func (c *incomingPolicyCell) Dial(context.Context, string) error                         { return nil }
func (c *incomingPolicyCell) WaitActive(context.Context) error                           { return nil }
func (c *incomingPolicyCell) Hangup(context.Context) error                               { return nil }
func (c *incomingPolicyCell) ConfirmIdleAfterHangup(context.Context) error               { return nil }
func (c *incomingPolicyCell) AnswerIncoming(context.Context, gateway.IncomingCall) error { return nil }
func (c *incomingPolicyCell) RejectIncoming(_ context.Context, event gateway.IncomingCall) error {
	c.rejected++
	c.event = event
	return nil
}
func (c *incomingPolicyCell) IncomingEnded(context.Context) (bool, error) { return false, nil }

type outgoingEndedCell struct{ *incomingPolicyCell }

func (c *outgoingEndedCell) OutgoingEnded(context.Context) (bool, error) { return true, nil }

type blockingMediaReader struct {
	closed chan struct{}
	once   sync.Once
}

func (r *blockingMediaReader) Read([]byte) (int, error) {
	<-r.closed
	return 0, io.EOF
}
func (r *blockingMediaReader) Close() error { r.once.Do(func() { close(r.closed) }); return nil }

type contextAudio struct{ closed atomic.Bool }

func (a *contextAudio) Capture(ctx context.Context, _ []int16) (int, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}
func (a *contextAudio) Inject(ctx context.Context, _ []int16) error {
	<-ctx.Done()
	return ctx.Err()
}
func (a *contextAudio) Close() error { a.closed.Store(true); return nil }

func TestOutgoingBridgeStopsOnLeaseConfirmedRemoteEnd(t *testing.T) {
	reader := &blockingMediaReader{closed: make(chan struct{})}
	modem := &contextAudio{}
	bridge, err := gateway.NewAudioBridge(&gateway.NegotiatedPCMU{Reader: reader, Writer: io.Discard}, modem, 0, reader.Close)
	if err != nil {
		t.Fatal(err)
	}
	cell := &outgoingEndedCell{incomingPolicyCell: &incomingPolicyCell{}}
	r := &gatewayRuntime{cfg: &Config{Broker: BrokerConfig{TimeoutMS: 1000}}, cell: cell}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = r.runOutgoingBridge(ctx, bridge)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("remote-end cancellation error = %v", err)
	}
	select {
	case <-reader.closed:
	default:
		t.Fatal("media reader was not closed")
	}
	if !modem.closed.Load() {
		t.Fatal("modem audio was not closed")
	}
}

func TestIncomingHandlerRejectsWhenNoPermittedContact(t *testing.T) {
	store, err := registrar.New(120*time.Second, 8)
	if err != nil {
		t.Fatal(err)
	}
	cell := &incomingPolicyCell{}
	r := &gatewayRuntime{cfg: &Config{Mode: modeMockModem, SIP: SIPConfig{Realm: "lan"}},
		incomingUser: "iphone", registrations: store, cell: cell,
		log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	event := gateway.IncomingCall{EventID: "0123456789abcdef0123456789abcdef", State: "ringing", Generation: "g1"}
	r.handleIncoming(context.Background(), event)
	if cell.rejected != 1 || cell.event.EventID != event.EventID || r.denied.Load() != 1 {
		t.Fatalf("no-contact rejection not applied: rejected=%d denied=%d event=%+v", cell.rejected, r.denied.Load(), cell.event)
	}

	_, lan, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	r.networks = []*net.IPNet{lan}
	_, err = store.Register(registrar.RegisterRequest{AOR: "iphone@lan", CallID: "test", CSeq: 1, ExpiresSeconds: 60,
		Contacts: []registrar.ContactUpdate{{URI: "<sip:iphone@8.8.8.8:5060>"}}})
	if err != nil {
		t.Fatal(err)
	}
	r.handleIncoming(context.Background(), event)
	if cell.rejected != 2 {
		t.Fatalf("public Contact was not rejected: %d", cell.rejected)
	}
}

func TestContactTargetRestrictsRoutesToTrustedUDPIPContacts(t *testing.T) {
	_, network, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	r := &gatewayRuntime{networks: []*net.IPNet{network}}
	valid, err := r.contactTarget(registrar.Binding{URI: "<sip:iphone@127.0.0.1:5090>"})
	if err != nil || valid.User != "iphone" || valid.Host != "127.0.0.1" || valid.Port != 5090 {
		t.Fatalf("valid contact target = %+v, %v", valid, err)
	}
	for _, uri := range []string{
		"<sip:iphone@localhost:5090>",
		"<sip:iphone@8.8.8.8:5090>",
		"<sips:iphone@127.0.0.1:5090>",
		"<sip:iphone:secret@127.0.0.1:5090>",
		"<sip:iphone@127.0.0.1:5090;transport=tcp>",
		"<sip:iphone@127.0.0.1:5090;maddr=8.8.8.8>",
		"<sip:iphone@127.0.0.1:5090?subject=unsafe>",
	} {
		t.Run(uri, func(t *testing.T) {
			if _, err := r.contactTarget(registrar.Binding{URI: uri}); err == nil {
				t.Fatalf("unsafe contact accepted: %s", uri)
			}
		})
	}
}

func TestContactTargetFallsBackToLANRegisterSourceForNATClients(t *testing.T) {
	_, network, _ := net.ParseCIDR("127.0.0.0/8")
	r := &gatewayRuntime{networks: []*net.IPNet{network}}
	got, err := r.contactTarget(registrar.Binding{URI: "<sip:iphone@100.101.102.103:5060>", Received: "127.0.0.1:40123"})
	if err != nil || got.User != "iphone" || got.Host != "127.0.0.1" || got.Port != 40123 {
		t.Fatalf("NAT contact target = %+v, %v", got, err)
	}
	for _, received := range []string{"", "8.8.8.8:5060", "127.0.0.1", "127.0.0.1:0", "not-an-addr"} {
		if _, err := r.contactTarget(registrar.Binding{URI: "<sip:iphone@100.101.102.103:5060>", Received: received}); err == nil {
			t.Fatalf("unsafe Received %q accepted as fallback", received)
		}
	}
}

func TestLoadConfigRefusesPublicBindAndBadInput(t *testing.T) {
	cases := []string{
		`{"mode":"echo","sip":{"bind_host":"8.8.8.8","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"max_duration_seconds":45}}`,
		`{"mode":"diago","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"max_duration_seconds":45}}`,
		`{"mode":"echo","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["8.8.8.0/24"]},"call":{"max_duration_seconds":45}}`,
		`{"mode":"real-modem","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"authorized_number":"10010","max_duration_seconds":45},"broker":{"socket":"/run/x.sock"},"audio":{"capture_channel":0,"at_device":"/tmp/not-dev"}}`,
		`{"mode":"mock-modem","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"authorized_number":"10010","max_duration_seconds":45},"broker":{"socket":"relative.sock"},"audio":{"capture_channel":0}}`,
		`{"mode":"echo","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"max_duration_seconds":45},"unknown_key":1}`,
		`{"mode":"echo","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"max_duration_seconds":45},"status_listen":"0.0.0.0:8899"}`,
		`{"mode":"echo","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"max_duration_seconds":45,"max_attempts":13}}`,
		`{"mode":"echo","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"max_duration_seconds":45,"max_attempts":6,"retry_gap_seconds":2}}`,
		`{"mode":"mock-modem","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"r","user":"u","password_file":"/x","lan_cidrs":["10.0.0.0/8"]},"call":{"authorized_number":"10010","max_duration_seconds":120,"max_attempts":12,"retry_gap_seconds":120},"broker":{"socket":"/run/x.sock"},"audio":{"capture_channel":0}}`,
	}
	for i, body := range cases {
		path := writeConfig(t, body)
		if _, err := loadConfig(path); err == nil {
			t.Fatalf("case %d accepted: %s", i, body)
		}
	}
}

func TestConfigAndSecretPermissions(t *testing.T) {
	path := writeConfig(t, baseConfig)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil {
		t.Fatal("world-readable config accepted")
	}
	cfg, err := loadConfig(writeConfig(t, baseConfig))
	if err != nil {
		t.Fatal(err)
	}
	secret := cfg.SIP.PasswordFile
	if err = os.Chmod(secret, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err = readSecret(secret); err == nil {
		t.Fatal("group-readable secret accepted")
	}
	if err = os.WriteFile(secret, []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = readSecret(secret); err == nil {
		t.Fatal("short secret accepted")
	}
	// An operator-chosen short passphrase must load and build an authenticator,
	// even though the gateway warns about it.
	if err = os.WriteFile(secret, []byte("zzz888ZZZ\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(secret, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readSecret(secret)
	if err != nil || got != "zzz888ZZZ" {
		t.Fatalf("operator secret rejected: %q %v", got, err)
	}
	if _, err = gateway.NewAuthenticator("iphone", got, "usb4g-lan"); err != nil {
		t.Fatalf("authenticator refused the operator secret: %v", err)
	}
}

func TestDialAllowedMatrix(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		allow   bool
		oneShot bool
		pin     string
		want    bool
	}{
		{modeEcho, false, false, "", true},
		{modeMockModem, false, false, "", true},
		// A pinned destination keeps the two-factor confirmation: the CLI flag
		// plus a matching -oneshot-number.
		{modeRealModem, false, false, "10010", false},
		{modeRealModem, true, false, "10010", false},
		{modeRealModem, false, true, "10010", false},
		{modeRealModem, true, true, "10010", true},
		// The open destination policy has no single number to echo back, so the
		// explicit -allow-real-dial opt-in is the confirmation.
		{modeRealModem, false, false, "", false},
		{modeRealModem, false, true, "", false},
		{modeRealModem, true, true, "", true},
	} {
		r := &gatewayRuntime{cfg: &Config{Mode: tc.mode, Call: CallConfig{AuthorizedNumber: tc.pin}},
			allowRealDial: tc.allow, oneShotConfirmed: tc.oneShot}
		if got := r.dialAllowed(); got != tc.want {
			t.Fatalf("mode=%s allow=%v oneShot=%v pin=%q got=%v want=%v", tc.mode, tc.allow, tc.oneShot, tc.pin, got, tc.want)
		}
	}
}

// An open policy must reject a number that is not dialable rather than passing
// it to the cellular side.
func TestOpenPolicyRejectsNonDialableDestination(t *testing.T) {
	for _, number := range []string{"", "12", "10010a", "+1-10010", "10010;extra"} {
		if validDialNumber(number) {
			t.Fatalf("open policy accepted %q", number)
		}
	}
	for _, number := range []string{"10010", "+8618811939349"} {
		if !validDialNumber(number) {
			t.Fatalf("open policy rejected %q", number)
		}
	}
}

func TestIncomingActionsRequireExplicitRealModeAuthorization(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		allow bool
		want  bool
	}{
		{modeEcho, false, true},
		{modeMockModem, false, true},
		{modeRealModem, false, false},
		{modeRealModem, true, true},
	} {
		r := &gatewayRuntime{cfg: &Config{Mode: tc.mode}, allowRealIncoming: tc.allow}
		if got := r.incomingActionsAllowed(); got != tc.want {
			t.Fatalf("mode=%s allow=%v got=%v want=%v", tc.mode, tc.allow, got, tc.want)
		}
	}
	if err := run(options{configPath: writeConfig(t, baseConfig), allowRealIncoming: true}); err == nil || !strings.Contains(err.Error(), "only in real-modem mode") {
		t.Fatalf("hardware authorization flag accepted in mock mode: %v", err)
	}
}

func TestErrDetailMasksIdentifiers(t *testing.T) {
	err := errors.New(`dial unconfirmed: ATD 18811939349 to 10010 ram 0x802B06A8 generation deadbeefcafe1234 ` + strings.Repeat("x", 400))
	detail := errDetail(err)
	if strings.Contains(detail, "18811939349") || strings.Contains(detail, "802B06A8") || strings.Contains(detail, "deadbeefcafe") {
		t.Fatalf("identifier leaked: %q", detail)
	}
	if !strings.Contains(detail, "dial unconfirmed") || !strings.Contains(detail, "N") {
		t.Fatalf("detail lost meaning: %q", detail)
	}
	if len(detail) > 230 {
		t.Fatalf("detail not bounded: %d", len(detail))
	}
	if errDetail(nil) != "" {
		t.Fatal("nil error must produce no detail")
	}
}

func TestATEchoAndResponseMapping(t *testing.T) {
	value, err := atLinesToText("AT+CGMR", []string{"", "+CGMR: ML307A-DSLN-MTSH1S00", ""})
	if err != nil || value != "ML307A-DSLN-MTSH1S00" {
		t.Fatalf("%q %v", value, err)
	}
	// The deployed firmware answers with the revision on its own line.
	value, err = atLinesToText("AT+CGMR", []string{"ML307A-DSLN-MTSH1S00", "OK"})
	if err != nil || value != "ML307A-DSLN-MTSH1S00" {
		t.Fatalf("bare firmware line: %q %v", value, err)
	}
	if _, err = atLinesToText("AT+CGMR", []string{"OK"}); err == nil {
		t.Fatal("result code alone accepted as a value line")
	}
	value, err = atLinesToText("AT*REGRW=r,8030F2B8", []string{"*REGRW: 8030F2B8, 7E4065DC"})
	if err != nil || value != "*REGRW: 8030F2B8, 7E4065DC" {
		t.Fatalf("%q %v", value, err)
	}
	if _, err = atLinesToText("AT+CGMR", []string{"+COPS: 0"}); err == nil {
		t.Fatal("missing response line accepted")
	}
	if _, err = atLinesToText("ATZ", nil); err == nil {
		t.Fatal("non AT+ / AT* command mapped")
	}
}

func TestFirmwareConfirmedAgainstStubBroker(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "broker.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var req struct {
				ID      uint64 `json:"id"`
				Method  string `json:"method"`
				Command string `json:"command"`
			}
			if err = json.NewDecoder(conn).Decode(&req); err != nil {
				conn.Close()
				continue
			}
			lines := []string{"+CGMR: ML307A-DSLN-MTSH1S00"}
			if req.Command == "AT+CGMM" {
				lines = []string{"+CGMM: OTHER"}
			}
			_ = json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "result": map[string]any{"final": "OK", "lines": lines}})
			conn.Close()
		}
	}()
	client, err := gateway.NewBrokerClient(socket, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ok, err := firmwareConfirmed(client, ctx, "ML307A-DSLN-MTSH1S00")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	ok, err = firmwareConfirmed(client, ctx, "ML307A-OTHER")
	if err != nil || ok {
		t.Fatalf("mismatch accepted: ok=%v err=%v", ok, err)
	}
	// The client mirrors the broker allowlist; an unbounded read is refused
	// before any socket write.
	if _, err = client.Query(ctx, "AT+CGSN"); err == nil {
		t.Fatal("AT+CGSN unexpectedly permitted")
	}
	if _, err = client.Query(ctx, "AT*REGRW=w,8030F2B8"); err == nil {
		t.Fatal("REGRW write permitted by client policy")
	}
	if _, err = client.Query(ctx, "AT+CGMR;+CME=1"); err == nil {
		t.Fatal("compound query permitted")
	}
}

func TestBrokerATQueryKeepsDiagnosticReadCase(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "broker.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	received := make(chan string, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var req struct {
				ID      uint64 `json:"id"`
				Method  string `json:"method"`
				Command string `json:"command"`
			}
			if err = json.NewDecoder(conn).Decode(&req); err == nil {
				received <- req.Command
				_ = json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "result": map[string]any{"final": "OK", "lines": []string{"*REGRW: 8030F2B8, 7E4065DC"}}})
			}
			conn.Close()
			if req.Command == "" {
				return
			}
		}
	}()
	client, err := gateway.NewBrokerClient(socket, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	query := newBrokerATQuery(client, ctx, 2*time.Second)
	value, err := query("AT*REGRW=r,8030F2B8")
	if err != nil {
		t.Fatal(err)
	}
	if value != "*REGRW: 8030F2B8, 7E4065DC" {
		t.Fatalf("value=%q", value)
	}
	if got := <-received; got != "AT*REGRW=r,8030F2B8" {
		t.Fatalf("broker saw %q; case must not be normalized", got)
	}
	if _, err = query("AT*REGRW=R,8030F2B8"); err == nil {
		t.Fatal("uppercase operation letter passed client policy")
	}
}

func TestQueryLineLimitsAndPacingModem(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	modem := newPacingModem(ctx)
	frame := make([]int16, 640)
	n, err := modem.Capture(ctx, frame)
	if err != nil || n != 640 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	for _, v := range frame {
		if v != 0 {
			t.Fatal("mock capture must be silence")
		}
	}
	if err = modem.Inject(ctx, make([]int16, 80)); err != nil {
		t.Fatal(err)
	}
	if err = modem.Inject(ctx, make([]int16, 160)); err == nil {
		t.Fatal("wrong inject frame accepted")
	}
	if err = modem.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = modem.Capture(ctx, frame); err == nil {
		t.Fatal("capture after close accepted")
	}
	captured, injected := modem.Stats()
	if captured != 1 || injected != 1 {
		t.Fatalf("captured=%d injected=%d", captured, injected)
	}
}

func TestRetryBudgetAndUnsafeRedial(t *testing.T) {
	multi := strings.ReplaceAll(baseConfig, `"max_duration_seconds":45`, `"max_duration_seconds":45,"max_attempts":6,"retry_gap_seconds":20`)
	if _, err := loadConfig(writeConfig(t, multi)); err == nil {
		t.Fatal("automatic redial configuration accepted")
	}
	single, err := loadConfig(writeConfig(t, baseConfig))
	if err != nil {
		t.Fatal(err)
	}
	app := &gatewayRuntime{cfg: single}
	if got := app.retryBudget(); got < 45*time.Second {
		t.Fatalf("retryBudget=%v is shorter than one call", got)
	}
}

func TestClassifyAndUsageAreTotal(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, "none"},
		{context.Canceled, "cancelled"},
		{context.DeadlineExceeded, "timeout"},
		{errors.Join(gateway.ErrBrokerOutcomeUncertain, errors.New("x")), "cellular state uncertain"},
		{errors.New("dial unconfirmed: call identity unconfirmed"), "call identity unconfirmed"},
		{errors.New("cell idle not confirmed: call not confirmed idle"), "call not confirmed idle"},
		// Anything carrying free-form text (possibly a number) stays generic.
		{errors.New("sip transaction for 13800000000 failed"), "media or call failure"},
		{errors.New("boom"), "media or call failure"},
	} {
		if got := classify(tc.err); got != tc.want {
			t.Fatalf("classify(%v)=%s want %s", tc.err, got, tc.want)
		}
	}
	selfUsage()
	if _, err := parsePort("0"); err == nil {
		t.Fatal("port 0 accepted")
	}
}

func TestAudioGenerationBinding(t *testing.T) {
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skip("no character device available for the binding test")
	}
	info, err := os.Stat("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	rd, ok := fileRdev(info)
	if !ok {
		t.Skip("rdev unavailable on this platform")
	}
	matching := "abcd1234;" + strconv.FormatUint(rd, 16) + ";usb1/1-1/1-1.4/1-1.4:1.2/ttyUSB2"
	if err := audioGenerationMatches(matching, "/dev/null"); err != nil {
		t.Fatalf("matching generation rejected: %v", err)
	}
	if err := audioGenerationMatches("abcd1234;0;usb", "/dev/null"); err == nil {
		t.Fatal("different device generation accepted")
	}
	if err := audioGenerationMatches("abcd1234;fake", "/dev/null"); err == nil {
		t.Fatal("fake broker authorized real audio")
	}
	if err := audioGenerationMatches("abcd1234", "/dev/null"); err == nil {
		t.Fatal("short generation accepted")
	}
	if err := audioGenerationMatches(matching, t.TempDir()+"/missing-port"); err == nil {
		t.Fatal("missing device accepted")
	}
	if _, err := os.Stat("/dev/zero"); err == nil {
		if err := audioGenerationMatches(matching, "/dev/zero"); err == nil {
			t.Fatal("wrong character device accepted")
		}
	}
}

// TestShippedExampleConfigMatchesLoader catches schema drift between the
// documented example and the actual parser.
func TestShippedExampleConfigMatchesLoader(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	if err = os.WriteFile(secret, []byte("0123456789abcdef0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(string(raw), `"/etc/usb4g/sip-secret"`, strconv.Quote(secret))
	path := filepath.Join(dir, "config.json")
	if err = os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("example config rejected: %v", err)
	}
	if cfg.Mode != modeEcho || cfg.Call.AuthorizedNumber != "10010" || cfg.SIP.Port != 5060 {
		t.Fatalf("unexpected example config: %+v", cfg)
	}
	if cfg.Audio.CaptureChannel != 0 || cfg.Audio.ATDevice == "" || cfg.ExpectedFirmware == "" {
		t.Fatalf("example config lacks real-mode fields: %+v", cfg)
	}
}

type recordingTx struct {
	res []*sip.Response
}

func (t *recordingTx) Respond(r *sip.Response) error      { t.res = append(t.res, r); return nil }
func (t *recordingTx) Terminate()                         {}
func (t *recordingTx) OnTerminate(sip.FnTxTerminate) bool { return false }
func (t *recordingTx) OnCancel(sip.FnTxCancel) bool       { return false }
func (t *recordingTx) Err() error                         { return nil }
func (t *recordingTx) Acks() <-chan *sip.Request          { return nil }
func (t *recordingTx) Done() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// Exercise sipgo's real request dispatch, not just middleware in isolation.
func TestRegistrationOverUDPThroughDiago(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	auth, err := gateway.NewAuthenticator("iphone", "test-password", "lan")
	if err != nil {
		t.Fatal(err)
	}
	_, lan, _ := net.ParseCIDR("127.0.0.0/8")
	registrations, err := registrar.New(registerMaxExpires*time.Second, 8)
	if err != nil {
		t.Fatal(err)
	}
	r := &gatewayRuntime{cfg: &Config{SIP: SIPConfig{User: "iphone"}}, auth: auth, registrations: registrations, networks: []*net.IPNet{lan}, log: log}
	ua, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer ua.Close()
	srv, err := sipgo.NewServer(ua, sipgo.WithServerLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	registerSIPHandlers(srv, r)
	reserved, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reserved.LocalAddr().(*net.UDPAddr).Port
	reserved.Close()
	dg := diago.NewDiago(ua, diago.WithServer(srv), diago.WithLogger(log),
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1", BindPort: port}),
		diago.WithServerRequestMiddleware(r.middleware))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err = dg.ServeBackground(ctx, func(*diago.DialogServerSession) {}); err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("udp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	makeRegister := func(cseq int, branch, authorization, contact, expires string) string {
		authHeader := ""
		if authorization != "" {
			authHeader = "Authorization: " + authorization + "\r\n"
		}
		return fmt.Sprintf("REGISTER sip:127.0.0.1:%d SIP/2.0\r\nVia: SIP/2.0/UDP %s;branch=%s;rport\r\nMax-Forwards: 70\r\nFrom: <sip:iphone@127.0.0.1>;tag=test\r\nTo: <sip:iphone@127.0.0.1>\r\nCall-ID: register-test@127.0.0.1\r\nCSeq: %d REGISTER\r\nContact: %s\r\nExpires: %s\r\n%sContent-Length: 0\r\n\r\n", port, conn.LocalAddr(), branch, cseq, contact, expires, authHeader)
	}
	buf := make([]byte, 4096)
	if _, err = conn.Write([]byte(makeRegister(1, "z9hG4bK-register-test-1", "", fmt.Sprintf("<sip:iphone@%s>, <sip:iphone@127.0.0.1:5062>;expires=90", conn.LocalAddr()), "120"))); err != nil {
		t.Fatal(err)
	}
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	challengeResponse := string(buf[:n])
	if !strings.HasPrefix(challengeResponse, "SIP/2.0 401 ") || !strings.Contains(challengeResponse, "WWW-Authenticate:") {
		t.Fatalf("REGISTER did not receive digest challenge: %q", challengeResponse)
	}
	challengeLine := strings.SplitN(strings.SplitN(challengeResponse, "WWW-Authenticate:", 2)[1], "\r\n", 2)[0]
	challenge, err := digest.ParseChallenge(strings.TrimSpace(challengeLine))
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := digest.Digest(challenge, digest.Options{Method: "REGISTER", URI: fmt.Sprintf("sip:127.0.0.1:%d", port), Username: "iphone", Password: "test-password", Cnonce: "register-test", Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	probe := sip.NewRequest(sip.REGISTER, sip.Uri{Host: "127.0.0.1", Port: port})
	probe.AppendHeader(sip.NewHeader("Authorization", credentials.String()))
	if !r.auth.Verify(probe, net.ParseIP("127.0.0.1")) {
		t.Fatal("locally generated REGISTER digest did not verify")
	}
	credentials, err = digest.Digest(challenge, digest.Options{Method: "REGISTER", URI: fmt.Sprintf("sip:127.0.0.1:%d", port), Username: "iphone", Password: "test-password", Cnonce: "register-test", Count: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Write([]byte(makeRegister(2, "z9hG4bK-register-test-2", credentials.String(), fmt.Sprintf("<sip:iphone@%s>, <sip:iphone@127.0.0.1:5062>;expires=90", conn.LocalAddr()), "120"))); err != nil {
		t.Fatal(err)
	}
	n, err = conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	response := string(buf[:n])
	if !strings.HasPrefix(response, "SIP/2.0 200 ") || !strings.Contains(response, "Expires: 120") || !strings.Contains(response, "Contact:") {
		t.Fatalf("unexpected authenticated REGISTER response: %q", response)
	}
	if got := r.regCount.Load(); got != 1 {
		t.Fatalf("registration count: %d", got)
	}
	if got := registrations.Lookup("iphone@127.0.0.1"); len(got) != 2 {
		t.Fatalf("multi-contact registration returned %d bindings", len(got))
	}
	credentials, err = digest.Digest(challenge, digest.Options{Method: "REGISTER", URI: fmt.Sprintf("sip:127.0.0.1:%d", port), Username: "iphone", Password: "test-password", Cnonce: "register-test", Count: 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Write([]byte(makeRegister(3, "z9hG4bK-register-test-3", credentials.String(), "*", "0"))); err != nil {
		t.Fatal(err)
	}
	n, err = conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(buf[:n]), "SIP/2.0 200 ") || len(registrations.Lookup("iphone@127.0.0.1")) != 0 {
		t.Fatalf("authenticated wildcard unregistration failed: %q", buf[:n])
	}
}

func TestParseExpiresAcceptsOnlyDecimalSeconds(t *testing.T) {
	if got, err := parseExpires("120"); err != nil || got != 120 {
		t.Fatalf("valid Expires=%d, err=%v", got, err)
	}
	for _, value := range []string{"", "-1", "+1", "1.5", "1x"} {
		if _, err := parseExpires(value); err == nil {
			t.Fatalf("invalid Expires %q accepted", value)
		}
	}
}

func TestMultiAccountAuthenticatedRegistrations(t *testing.T) {
	alice, err := gateway.NewAuthenticator("alice", "alice-secret-value", "lan")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := gateway.NewAuthenticator("bob", "bob-secret-value", "lan")
	if err != nil {
		t.Fatal(err)
	}
	_, lan, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	registrations, err := registrar.New(registerMaxExpires*time.Second, 8)
	if err != nil {
		t.Fatal(err)
	}
	r := &gatewayRuntime{cfg: &Config{SIP: SIPConfig{Realm: "lan"}}, auth: alice,
		authenticators: map[string]*gateway.Authenticator{"alice": alice, "bob": bob},
		registrations:  registrations, networks: []*net.IPNet{lan}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	handler := r.middleware(func(*sip.Request, sip.ServerTransaction) {})
	for _, account := range []struct {
		user string
		auth *gateway.Authenticator
	}{{"alice", alice}, {"bob", bob}} {
		request := sip.NewRequest(sip.REGISTER, sip.Uri{Host: "127.0.0.1"})
		request.SetSource("127.0.0.1:5060")
		request.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<sip:%s@127.0.0.1>;tag=1", account.user)))
		request.AppendHeader(sip.NewHeader("To", fmt.Sprintf("<sip:%s@127.0.0.1>", account.user)))
		request.AppendHeader(&sip.ContactHeader{Address: sip.Uri{User: account.user, Host: "127.0.0.1", Port: 5061}})
		request.AppendHeader(sip.NewHeader("Call-ID", account.user+"-register"))
		request.AppendHeader(sip.NewHeader("CSeq", "1 REGISTER"))
		request.AppendHeader(sip.NewHeader("Expires", "90"))
		challenge, err := account.auth.Challenge(net.ParseIP("127.0.0.1"))
		if err != nil {
			t.Fatal(err)
		}
		credentials, err := digest.Digest(&challenge, digest.Options{Method: "REGISTER", URI: request.Recipient.String(), Username: account.user, Password: account.user + "-secret-value", Cnonce: "multi-account", Count: 1})
		if err != nil {
			t.Fatal(err)
		}
		request.AppendHeader(sip.NewHeader("Authorization", credentials.String()))
		tx := &recordingTx{}
		handler(request, tx)
		if len(tx.res) != 1 || tx.res[0].StatusCode != 200 {
			t.Fatalf("%s registration rejected: %+v", account.user, tx.res)
		}
	}
	if got := registrations.Snapshot(); len(got) != 2 || len(got["alice@127.0.0.1"]) != 1 || len(got["bob@127.0.0.1"]) != 1 {
		t.Fatalf("accounts were not isolated: %#v", got)
	}
}

func TestRegistrationKeepaliveAndDigestBoundaries(t *testing.T) {
	auth, err := gateway.NewAuthenticator("iphone", "zzz888ZZZ", "usb4g-lan")
	if err != nil {
		t.Fatal(err)
	}
	_, lan, err := net.ParseCIDR("172.20.10.0/28")
	if err != nil {
		t.Fatal(err)
	}
	registrations, err := registrar.New(registerMaxExpires*time.Second, 8)
	if err != nil {
		t.Fatal(err)
	}
	r := &gatewayRuntime{cfg: &Config{SIP: SIPConfig{User: "iphone", Realm: "usb4g-lan"}},
		auth: auth, registrations: registrations, networks: []*net.IPNet{lan}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	handler := r.middleware(func(*sip.Request, sip.ServerTransaction) {})

	makeReq := func(method sip.RequestMethod, user, src string) *sip.Request {
		q := sip.NewRequest(method, sip.Uri{User: user, Host: "172.20.10.2"})
		q.SetSource(src)
		return q
	}

	reg := makeReq(sip.REGISTER, "iphone", "172.20.10.5:5060")
	reg.AppendHeader(sip.NewHeader("From", "<sip:iphone@172.20.10.2>;tag=1"))
	reg.AppendHeader(sip.NewHeader("To", "<sip:iphone@172.20.10.2>"))
	reg.AppendHeader(&sip.ContactHeader{Address: sip.Uri{User: "iphone", Host: "172.20.10.5", Port: 5060}})
	reg.AppendHeader(sip.NewHeader("Expires", "600"))
	reg.AppendHeader(sip.NewHeader("Call-ID", "test-register"))
	reg.AppendHeader(sip.NewHeader("CSeq", "1 REGISTER"))
	challenge, err := auth.Challenge(net.ParseIP("172.20.10.5"))
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := digest.Digest(&challenge, digest.Options{Method: "REGISTER", URI: reg.Recipient.String(), Username: "iphone", Password: "zzz888ZZZ", Cnonce: "registration-test", Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	reg.AppendHeader(sip.NewHeader("Authorization", credentials.String()))
	tx := &recordingTx{}
	handler(reg, tx)
	if len(tx.res) != 1 || tx.res[0].StatusCode != 200 {
		t.Fatalf("register not accepted: %+v", tx.res)
	}
	if got := tx.res[0].GetHeaders("Expires")[0].Value(); got != "120" {
		t.Fatalf("requested lifetime not clamped: %s", got)
	}
	if len(tx.res[0].GetHeaders("Contact")) != 1 {
		t.Fatal("contact not echoed")
	}
	if r.regCount.Load() != 1 {
		t.Fatalf("registration not counted: %d", r.regCount.Load())
	}

	bad := makeReq(sip.REGISTER, "stranger", "172.20.10.5:5060")
	bad.AppendHeader(sip.NewHeader("From", "<sip:stranger@172.20.10.2>;tag=2"))
	badTX := &recordingTx{}
	handler(bad, badTX)
	if len(badTX.res) != 1 || badTX.res[0].StatusCode != 403 {
		t.Fatalf("foreign account accepted: %+v", badTX.res)
	}

	offsite := makeReq(sip.REGISTER, "iphone", "10.77.0.9:5060")
	offsite.AppendHeader(sip.NewHeader("From", "<sip:iphone@172.20.10.2>;tag=3"))
	offTx := &recordingTx{}
	handler(offsite, offTx)
	if len(offTx.res) != 1 || offTx.res[0].StatusCode != 403 {
		t.Fatalf("registration outside the LAN accepted: %+v", offTx.res)
	}

	opt := makeReq(sip.OPTIONS, "iphone", "172.20.10.5:5060")
	optTX := &recordingTx{}
	handler(opt, optTX)
	if len(optTX.res) != 1 || optTX.res[0].StatusCode != 200 || len(optTX.res[0].GetHeaders("Allow")) != 1 {
		t.Fatalf("keepalive not answered: %+v", optTX.res)
	}

	// Registration and keepalives are answered, but dialling still requires digest.
	inv := makeReq(sip.INVITE, "10010", "172.20.10.5:5060")
	inv.AppendHeader(sip.NewHeader("From", "<sip:iphone@172.20.10.2>;tag=4"))
	invTX := &recordingTx{}
	handler(inv, invTX)
	if len(invTX.res) != 1 || invTX.res[0].StatusCode != 401 || len(invTX.res[0].GetHeaders("WWW-Authenticate")) == 0 {
		t.Fatalf("INVITE skipped the digest gate: %+v", invTX.res)
	}
}

// A broker whose serial state has stopped cannot be repaired in process, so the
// gateway must exit and let the supervisor start a fresh broker instead of
// serving a permanently dead line.
func TestStoppedBrokerSerialStateRequestsShutdown(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "broker.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 512)
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		_ = n
		_, _ = conn.Write([]byte(`{"id":1,"result":{"connected":false,"ambiguous":false,"generation":"g1","lease_present":true,"failure_reason":"unclassified modem response"}}` + "\n"))
	}()

	stopped := false
	r := &gatewayRuntime{
		cfg:         &Config{Mode: modeRealModem, Broker: BrokerConfig{Socket: path, TimeoutMS: 1000}},
		log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		requestStop: func() { stopped = true },
	}
	r.broker, err = gateway.NewBrokerClient(path, 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	r.logBrokerFailure()
	if !stopped {
		t.Fatal("a stopped broker serial state must request shutdown")
	}
	if got, _ := r.brokerFailure.Load().(string); got == "" {
		t.Fatal("the broker failure must stay visible on the status endpoint")
	}
}
