// Command gateway is an experimental LAN-only SIP to cellular gateway.
//
//	echo        answer and mirror RTP back to the caller; no modem involved
//	mock-modem  real SIP/RTP plus the isolated PTY broker and paced silence
//	real-modem  real SIP/RTP, real AT broker and private diagnostic audio
//
// It never registers with an internet telephony provider, never binds a public
// address, and dials at most the one authorized destination per process. Real
// dialing additionally requires two explicit command line confirmations.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	gateway "example.com/usb4g/diago-gateway"
	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

type options struct {
	configPath    string
	modeOverride  string
	allowRealDial bool
	oneShot       string
	dryRun        bool
	logLevel      string
}

func main() {
	var o options
	flag.StringVar(&o.configPath, "config", "", "gateway config file (must be 0600)")
	flag.StringVar(&o.modeOverride, "mode", "", "override mode: echo, mock-modem or real-modem")
	flag.BoolVar(&o.allowRealDial, "allow-real-dial", false, "required before a real-modem run may dial")
	flag.StringVar(&o.oneShot, "oneshot-number", "", "destination confirmation; must equal call.authorized_number")
	flag.BoolVar(&o.dryRun, "dry-run", false, "run startup checks, report them, then exit")
	flag.StringVar(&o.logLevel, "log-level", "info", "log level: info or debug (debug may expose SIP details)")
	flag.Parse()
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err)
		os.Exit(1)
	}
}

func run(o options) error {
	if o.configPath == "" {
		return errors.New("-config is required")
	}
	cfg, err := loadConfig(o.configPath)
	if err != nil {
		return err
	}
	if o.modeOverride != "" {
		cfg.Mode = o.modeOverride
		if err = cfg.Validate(); err != nil {
			return err
		}
	}
	level := slog.LevelInfo
	if strings.EqualFold(o.logLevel, "debug") {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if o.oneShot != "" && o.oneShot != cfg.Call.AuthorizedNumber {
		return errors.New("-oneshot-number must equal call.authorized_number")
	}
	if cfg.Mode == modeRealModem && o.allowRealDial && o.oneShot == "" {
		return errors.New("real dial requires both -allow-real-dial and -oneshot-number")
	}
	secret, err := readSecret(cfg.SIP.PasswordFile)
	if err != nil {
		return err
	}
	auth, err := gateway.NewAuthenticator(cfg.SIP.User, secret, cfg.SIP.Realm)
	if err != nil {
		return err
	}
	if len(secret) < 20 {
		// Digest over a trusted LAN is a gate, not encryption; a short secret is
		// acceptable only while SIP stays inside the private network.
		log.Warn("digest secret is short", "chars", len(secret),
			"note", "MD5 digest proves knowledge of the secret but does not encrypt SIP or RTP; keep it off the public network")
	}
	networks := make([]*net.IPNet, 0, len(cfg.SIP.LANCIDRs))
	for _, cidr := range cfg.SIP.LANCIDRs {
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			return err
		}
		networks = append(networks, n)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := &gatewayRuntime{cfg: cfg, log: log, auth: auth, networks: networks,
		allowRealDial: o.allowRealDial, oneShotConfirmed: o.oneShot != "", started: time.Now()}
	defer app.close()

	if cfg.Mode != modeEcho {
		client, err := gateway.NewBrokerClient(cfg.Broker.Socket, time.Duration(cfg.Broker.TimeoutMS)*time.Millisecond)
		if err != nil {
			return err
		}
		app.broker = client
		status, err := client.Status(ctx)
		if err != nil {
			return fmt.Errorf("broker unreachable: %w", err)
		}
		log.Info("broker status", "connected", status.Connected, "ambiguous", status.Ambiguous,
			"uncertain_reason", status.UncertainReason)
		if !status.Connected {
			return errors.New("broker reports no serial connection")
		}
		app.brokerGeneration = status.Generation
		cell := gateway.NewBrokerCell(client)
		if err = cell.ConfirmIdle(ctx); err != nil {
			return fmt.Errorf("cellular line is not idle: %w", err)
		}
		coord, err := gateway.NewOutboundCoordinator(cfg.Call.AuthorizedNumber, time.Duration(cfg.Call.MaxDurationSeconds)*time.Second, cell)
		if err != nil {
			return err
		}
		app.coord = coord
		if cfg.Mode == modeRealModem {
			// The private audio path is pinned to one firmware revision. Log
			// only the boolean result, never the revision string.
			ok, err := firmwareConfirmed(client, ctx, cfg.ExpectedFirmware)
			if err != nil {
				return fmt.Errorf("firmware verification failed: %w", err)
			}
			log.Info("firmware verification", "match", ok, "runtime_ram_writes_permitted", cfg.Audio.PermitRuntimeRAMWrites)
			if !ok {
				return errors.New("firmware does not match the verified diagnostic audio profile")
			}
			// Bind the audio target to the broker's device generation before any
			// diagnostic write can happen.
			if err = audioGenerationMatches(app.brokerGeneration, cfg.Audio.ATDevice); err != nil {
				return fmt.Errorf("audio device binding: %w", err)
			}
		}
	}
	if o.dryRun {
		log.Info("startup checks passed", "mode", cfg.Mode, "sip_port", cfg.SIP.Port, "status_listen", cfg.StatusListen,
			"dial_allowed", app.dialAllowed())
		return nil
	}

	ua, err := sipgo.NewUA(sipgo.WithUserAgent("usb4g-lan-gateway/0.1"))
	if err != nil {
		return err
	}
	defer ua.Close()
	sipServer, err := sipgo.NewServer(ua, sipgo.WithServerLogger(log))
	if err != nil {
		return fmt.Errorf("sip server: %w", err)
	}
	registerSIPHandlers(sipServer, app)
	server := diago.NewDiago(ua,
		diago.WithServer(sipServer),
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: cfg.SIP.BindHost, BindPort: cfg.SIP.Port}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}),
		diago.WithLogger(log),
		diago.WithServerRequestMiddleware(app.middleware),
	)
	if err = server.ServeBackground(ctx, app.dialog); err != nil {
		return fmt.Errorf("sip listen: %w", err)
	}
	log.Info("gateway listening", "mode", cfg.Mode, "lan_only", true,
		"max_duration_s", cfg.Call.MaxDurationSeconds, "capture_channel", cfg.Audio.CaptureChannel,
		"dial_allowed", app.dialAllowed())

	var statusServer *http.Server
	if cfg.StatusListen != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/status", app.handleStatus)
		statusServer = &http.Server{Addr: cfg.StatusListen, Handler: mux, ReadHeaderTimeout: 2 * time.Second}
		go func() {
			if err := statusServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("status listener", "err", err)
			}
		}()
	}

	<-ctx.Done()
	log.Info("shutting down")
	if statusServer != nil {
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = statusServer.Shutdown(shutdown)
	}
	app.wait()
	app.report()
	return nil
}

type gatewayRuntime struct {
	cfg      *Config
	log      *slog.Logger
	auth     *gateway.Authenticator
	networks []*net.IPNet
	broker   *gateway.BrokerClient
	coord    *gateway.OutboundCoordinator
	started  time.Time

	brokerGeneration string
	allowRealDial    bool
	oneShotConfirmed bool

	line          sync.Mutex
	accepted      atomic.Uint64
	denied        atomic.Uint64
	regCount      atomic.Uint64
	packetsIn     atomic.Uint64
	packetsOut    atomic.Uint64
	lastErr       atomic.Value
	lastErrDetail atomic.Value
	mediaStats    atomic.Value
	lastCall      atomic.Value
	wg            sync.WaitGroup
	closed        atomic.Bool
}

// middleware enforces the LAN boundary on every request and digest auth on
// INVITE. Diago answers unsupported methods; middleware must not consume ACK.
// registerMaxExpires bounds a softphone registration. There is no registrar
// state yet (inbound calls are not routed), but Linphone refuses to place calls
// while its account looks failed, so answer honestly with a bounded lifetime.
const registerMaxExpires = 120

// registerResponse answers REGISTER. Registration is a LAN convenience and is
// not digest-authenticated; dialling (INVITE) still is.
func (r *gatewayRuntime) registerResponse(req *sip.Request) (*sip.Response, int) {
	from := req.From()
	if from == nil || from.Address.User != r.cfg.SIP.User {
		r.denied.Add(1)
		return sip.NewResponseFromRequest(req, 403, "Forbidden User", nil), 0
	}
	expires := registerMaxExpires
	if hs := req.GetHeaders("Expires"); len(hs) > 0 {
		if v, err := strconv.Atoi(hs[0].Value()); err == nil {
			expires = v
		}
	}
	if expires < 0 {
		expires = 0
	}
	if expires > registerMaxExpires {
		expires = registerMaxExpires
	}
	res := sip.NewResponseFromRequest(req, 200, "OK", nil)
	if hs := req.GetHeaders("Contact"); len(hs) > 0 {
		res.AppendHeader(sip.NewHeader("Contact", hs[0].Value()))
	}
	res.AppendHeader(sip.NewHeader("Expires", strconv.Itoa(expires)))
	return res, expires
}

// Diago wraps only handlers it registers itself. REGISTER is not among them,
// so install it explicitly on the same server with the same LAN middleware.
func registerSIPHandlers(server *sipgo.Server, r *gatewayRuntime) {
	server.OnRegister(r.middleware(func(req *sip.Request, tx sip.ServerTransaction) {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Internal Error", nil))
	}))
}

func (r *gatewayRuntime) middleware(next sipgo.RequestHandler) sipgo.RequestHandler {
	return func(req *sip.Request, tx sip.ServerTransaction) {
		host, _, err := net.SplitHostPort(req.Source())
		if err != nil {
			r.denied.Add(1)
			_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden Source", nil))
			return
		}
		ip := net.ParseIP(host)
		if ip == nil || !r.inLAN(ip) {
			r.denied.Add(1)
			r.log.Info("refused request: source outside LAN")
			_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden Source", nil))
			return
		}
		switch req.Method {
		case sip.REGISTER:
			res, expires := r.registerResponse(req)
			if res.StatusCode == 200 {
				r.regCount.Add(1)
				r.log.Info("registration accepted", "expires_s", expires)
			}
			_ = tx.Respond(res)
			return
		case sip.OPTIONS:
			// Keepalive probes must be answered or the softphone marks the
			// account down and refuses to dial.
			res := sip.NewResponseFromRequest(req, 200, "OK", nil)
			res.AppendHeader(sip.NewHeader("Allow", "INVITE, ACK, CANCEL, BYE, REGISTER, OPTIONS"))
			_ = tx.Respond(res)
			return
		}
		if req.Method == sip.INVITE && !r.auth.Verify(req, ip) {
			chal, err := r.auth.Challenge(ip)
			if err != nil {
				_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Internal Error", nil))
				return
			}
			res := sip.NewResponseFromRequest(req, 401, "Unauthorized", nil)
			res.AppendHeader(sip.NewHeader("WWW-Authenticate", chal.String()))
			r.denied.Add(1)
			_ = tx.Respond(res)
			return
		}
		next(req, tx)
	}
}
func (r *gatewayRuntime) inLAN(ip net.IP) bool {
	for _, n := range r.networks {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// retryBudget bounds the whole retry sequence, including the gaps, so a held
// SIP dialog can never outlive the configured call policy.
func (r *gatewayRuntime) retryBudget() time.Duration {
	seconds := (r.cfg.Call.MaxDurationSeconds + r.cfg.Call.RetryGapSeconds) * r.cfg.Call.MaxAttempts
	if seconds < r.cfg.Call.MaxDurationSeconds {
		seconds = r.cfg.Call.MaxDurationSeconds
	}
	return time.Duration(seconds+10) * time.Second
}

func (r *gatewayRuntime) dialAllowed() bool {
	if r.cfg.Mode == modeRealModem {
		return r.allowRealDial && r.oneShotConfirmed
	}
	return r.cfg.Mode == modeMockModem || r.cfg.Mode == modeEcho
}

// dialog runs one SIP session. The cellular path is single line and one shot;
// the coordinator owns dialing, hangup and uncertain-state locking.
func (r *gatewayRuntime) dialog(d *diago.DialogServerSession) {
	if !r.line.TryLock() {
		r.denied.Add(1)
		_ = d.Respond(486, "Busy Here", nil)
		return
	}
	defer r.line.Unlock()
	r.wg.Add(1)
	defer r.wg.Done()

	if r.cfg.Mode == modeEcho {
		r.accepted.Add(1)
		if err := r.echo(d); err != nil {
			r.record(err)
		}
		return
	}
	if d.ToUser() != r.cfg.Call.AuthorizedNumber {
		r.denied.Add(1)
		r.log.Info("refused call: destination not authorized")
		_ = d.Respond(403, "Forbidden Destination", nil)
		return
	}
	if !r.dialAllowed() {
		r.denied.Add(1)
		r.log.Info("refused call: dial not authorized for this run")
		_ = d.Respond(403, "Dial Not Authorized", nil)
		return
	}
	// One 180 Ringing per cellular attempt: it keeps a softphone waiting while the
	// coordinator retries an unanswered call, and it is the only ringing signal.
	r.coord.OnAttempt = func(int) { _ = d.Ringing() }
	runCtx, stopBudget := context.WithTimeout(d.Context(), r.retryBudget())
	defer stopBudget()
	err := r.coord.RunRetry(runCtx, d.ToUser(), r.cfg.Call.MaxAttempts,
		time.Duration(r.cfg.Call.RetryGapSeconds)*time.Second, func(run context.Context) error {
			med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}})
			if err != nil {
				return fmt.Errorf("sip answer: %w", err)
			}
			r.accepted.Add(1)
			adapted, err := gateway.NewNegotiatedPCMU(med)
			if err != nil {
				_ = med.Close()
				return fmt.Errorf("codec negotiation: %w", err)
			}
			r.mediaStats.Store(adapted)
			modem, err := r.openModemAudio(run)
			if err != nil {
				_ = med.Close()
				return fmt.Errorf("modem audio: %w", err)
			}
			var bridge *gateway.AudioBridge
			// Session level RTP counters compared against the bridge's own counters
			// separate "the phone stopped sending" from "we stopped reading".
			progressStop := make(chan struct{})
			defer close(progressStop)
			go func() {
				tick := time.NewTicker(5 * time.Second)
				defer tick.Stop()
				for {
					select {
					case <-tick.C:
						rx, tx := adapted.RTPStats()
						s := bridge.Stats()
						r.log.Info("call media progress", "rtp_rx", rx, "rtp_tx", tx,
							"bridge_in", s.PacketsIn, "bridge_out", s.PacketsOut)
					case <-progressStop:
						return
					case <-run.Done():
						return
					}
				}
			}()
			bridge, err = gateway.NewAudioBridge(adapted, modem, r.cfg.Audio.CaptureChannel, med.Close)
			if err != nil {
				_ = med.Close()
				_ = modem.Close()
				return fmt.Errorf("audio bridge: %w", err)
			}
			began := time.Now()
			runErr := bridge.Run(run)
			stats := bridge.Stats()
			r.packetsIn.Add(stats.PacketsIn)
			r.packetsOut.Add(stats.PacketsOut)
			r.lastCall.Store(map[string]any{
				"seconds":         time.Since(began).Round(time.Millisecond).String(),
				"rtp_in":          stats.PacketsIn,
				"rtp_out":         stats.PacketsOut,
				"ended_cleanly":   runErr == nil,
				"capture_channel": r.cfg.Audio.CaptureChannel,
			})
			return runErr
		})
	if err != nil {
		r.log.Info("call attempt finished", "attempts_in_call", r.coord.Attempts(),
			"attempts_total", r.coord.TotalAttempts())
		r.record(err)
	} else {
		r.log.Info("call completed")
	}
}

// echo mirrors the caller's own PCMU back on the LAN. It proves Diago media
// plumbing and phone interoperability, not the cellular audio path.
func (r *gatewayRuntime) echo(d *diago.DialogServerSession) error {
	med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}})
	if err != nil {
		return err
	}
	defer med.Close()
	adapted, err := gateway.NewNegotiatedPCMU(med)
	if err != nil {
		return err
	}
	packet := make([]byte, 160)
	for {
		if err = d.Context().Err(); err != nil {
			return nil
		}
		n, err := adapted.Reader.Read(packet)
		if err != nil {
			return nil
		}
		if n != len(packet) {
			continue
		}
		if _, err = adapted.Writer.Write(packet[:n]); err != nil {
			return nil
		}
		r.packetsIn.Add(1)
		r.packetsOut.Add(1)
	}
}

// openModemAudio runs only after the cellular controller confirmed active, so
// AudioPermit.ActiveCallConfirmed is backed by an independent CLCC check.
func (r *gatewayRuntime) openModemAudio(ctx context.Context) (gateway.ModemAudio, error) {
	if r.cfg.Mode == modeMockModem {
		return newPacingModem(ctx), nil
	}
	if !r.cfg.Audio.PermitRuntimeRAMWrites {
		return nil, errors.New("real diagnostic audio needs audio.permit_runtime_ram_writes")
	}
	if err := audioGenerationMatches(r.brokerGeneration, r.cfg.Audio.ATDevice); err != nil {
		return nil, err
	}
	query := newBrokerATQuery(r.broker, ctx, time.Duration(r.cfg.Broker.TimeoutMS)*time.Millisecond)
	return gateway.OpenVerifiedAudio(ctx, r.cfg.Audio.ATDevice, query, gateway.AudioPermit{
		RuntimeRAMWritesAccepted: true,
		ActiveCallConfirmed:      true,
	})
}
func (r *gatewayRuntime) record(err error) {
	label := classify(err)
	detail := errDetail(err)
	r.lastErr.Store(label)
	r.lastErrDetail.Store(detail)
	// The label is stable for dashboards; the detail is masked so a subscriber
	// number, IMEI or RAM address cannot reach the log or the status endpoint.
	r.log.Info("call ended with error", "err", label, "detail", detail)
}

var (
	digitRun = regexp.MustCompile(`[0-9]{4,}`)
	hexRun   = regexp.MustCompile(`(?i)0x[0-9a-f]{4,}`)
	bareHex  = regexp.MustCompile(`(?i)\b[0-9a-f]{8,}\b`)
)

// errDetail keeps a failure useful for diagnosis without exposing identifiers.
func errDetail(err error) string {
	if err == nil {
		return ""
	}
	s := hexRun.ReplaceAllString(err.Error(), "H")
	s = bareHex.ReplaceAllString(s, "H")
	s = digitRun.ReplaceAllString(s, "N")
	if len(s) > 220 {
		s = s[:220] + "~"
	}
	return s
}
func (r *gatewayRuntime) wait() { r.wg.Wait() }
func (r *gatewayRuntime) close() {
	// The broker owns the AT port. Ending this process must not hang up a call
	// that the broker itself cannot confirm; the broker's owner guard does that.
	r.closed.Store(true)
}
func (r *gatewayRuntime) report() {
	rss, cpu := selfUsage()
	r.log.Info("gateway summary", "accepted", r.accepted.Load(), "denied", r.denied.Load(),
		"rtp_in", r.packetsIn.Load(), "rtp_out", r.packetsOut.Load(),
		"rss_kb", rss, "cpu_ms", cpu, "uptime", time.Since(r.started).Round(time.Second).String())
}
func (r *gatewayRuntime) handleStatus(w http.ResponseWriter, req *http.Request) {
	rss, cpu := selfUsage()
	lastCall, _ := r.lastCall.Load().(map[string]any)
	lastErr, _ := r.lastErr.Load().(string)
	lastDetail, _ := r.lastErrDetail.Load().(string)
	var rx, tx uint64
	if adapted, ok := r.mediaStats.Load().(*gateway.NegotiatedPCMU); ok {
		rx, tx = adapted.RTPStats()
	}
	body := map[string]any{
		"mode":              r.cfg.Mode,
		"uptime_s":          int(time.Since(r.started).Seconds()),
		"accepted":          r.accepted.Load(),
		"denied":            r.denied.Load(),
		"registrations":     r.regCount.Load(),
		"rtp_in":            r.packetsIn.Load(),
		"rtp_out":           r.packetsOut.Load(),
		"rtp_rx":            rx,
		"rtp_tx":            tx,
		"last_error":        lastErr,
		"last_error_detail": lastDetail,
		"last_call":         lastCall,
		"rss_kb":            rss,
		"cpu_ms":            cpu,
		"dial_allowed":      r.dialAllowed(),
		"goroutines":        goruntime.NumGoroutine(),
	}
	w.Header().Set("Content-Type", "application/json")
	if err := jsonEncode(w, body); err != nil {
		r.log.Error("status encode", "err", err)
	}
}

// brokerReasons are the fixed reason identifiers atbroker.py returns. They are
// logged verbatim because they contain no subscriber data; anything outside
// this list is reduced to a generic label.
var brokerReasons = []string{
	// replies
	"call not confirmed idle", "dial not confirmed", "call lease mismatch",
	"call identity unconfirmed", "call state changed during query",
	"foreign or unbound call state; hangup unconfirmed",
	"hangup awaiting idle confirmation", "idle unconfirmed; lease ack unavailable",
	"no call lease is held", "serial state unavailable", "unexpected number",
	"test dial denied", "queue timeout", "queue full",
	// fail() conditions
	"device generation changed", "dial preflight boundary unconfirmed",
	"dial send boundary unconfirmed", "foreign or unbound call; cleanup unconfirmed",
	"malformed call record", "orphan modem final", "owner cleanup hangup unconfirmed",
	"owner cleanup idle unconfirmed", "owner cleanup timeout; cleanup unconfirmed",
	"too many call records", "transaction timeout", "unclassified modem response",
	"query reply not printable or too long",
}

// classify keeps a stable short reason in the log and status output instead of
// broker or SIP text that could carry a caller number.
func classify(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, gateway.ErrBrokerOutcomeUncertain):
		return "cellular state uncertain"
	}
	text := err.Error()
	for _, reason := range brokerReasons {
		if strings.Contains(text, reason) {
			return reason
		}
	}
	return "media or call failure"
}

// parsePort is used by the tests and startup checks.
func parsePort(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, errors.New("invalid port")
	}
	return n, nil
}
