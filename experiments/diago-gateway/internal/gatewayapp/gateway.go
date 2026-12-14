// Package gatewayapp implements the experimental LAN-only SIP to cellular gateway.
//
//	echo        answer and mirror RTP back to the caller; no modem involved
//	mock-modem  real SIP/RTP plus the isolated PTY broker and paced silence
//	real-modem  real SIP/RTP, real AT broker and private diagnostic audio
//
// It never registers with an internet telephony provider, never binds a public
// address, and dials at most the one authorized destination per process. Real
// dialing requires two CLI confirmations; real incoming ATA/CHUP actions require
// the separate -allow-real-incoming opt-in.
package gatewayapp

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
	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/config"
	"example.com/usb4g/diago-gateway/internal/sip/registrar"
	"example.com/usb4g/diago-gateway/internal/smspush"
	"example.com/usb4g/diago-gateway/internal/smsstore"
	"example.com/usb4g/diago-gateway/internal/smsweb"
	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
)

type options struct {
	configPath        string
	modeOverride      string
	allowRealDial     bool
	allowRealIncoming bool
	oneShot           string
	dryRun            bool
	logLevel          string
	unified           bool
}

// RunCLI parses gateway-specific flags and starts the runtime. It is shared by
// the compatibility cmd/gateway binary and the unified cmd/usb4g dispatcher.
func RunCLI(args []string) error { return runCLI(args, false) }

// RunUnifiedCLI starts the in-process Broker, SMS service and existing Diago runtime.
func RunUnifiedCLI(args []string) error { return runCLI(args, true) }

func runCLI(args []string, unified bool) error {
	o := options{unified: unified}
	name := "gateway"
	if unified {
		name = "usb4gd"
	}
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.StringVar(&o.configPath, "config", "", "gateway config file (must be 0600)")
	if unified {
		flags.StringVar(&o.modeOverride, "mode", "", "override mode: mock, serial or usbfs; hardware is monitor-only")
	} else {
		flags.StringVar(&o.modeOverride, "mode", "", "override mode: echo, mock-modem or real-modem")
		flags.BoolVar(&o.allowRealDial, "allow-real-dial", false, "required before a real-modem run may dial")
		flags.BoolVar(&o.allowRealIncoming, "allow-real-incoming", false, "required before a real-modem run may answer or reject cellular incoming calls")
		flags.StringVar(&o.oneShot, "oneshot-number", "", "destination confirmation; must equal call.authorized_number")
	}
	flags.BoolVar(&o.dryRun, "dry-run", false, "run startup checks, report them, then exit")
	flags.StringVar(&o.logLevel, "log-level", "info", "log level: info or debug (debug may expose SIP details)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional gateway arguments")
	}
	return run(o)
}

func run(o options) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runContext(ctx, o)
}

func runContext(parent context.Context, o options) error {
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
	if cfg.Unified() != o.unified {
		return errors.New("config mode does not belong to this gateway entry point")
	}
	level := slog.LevelInfo
	if strings.EqualFold(o.logLevel, "debug") {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if o.allowRealIncoming && cfg.Mode != modeRealModem {
		return errors.New("-allow-real-incoming is valid only in real-modem mode")
	}
	if o.oneShot != "" && (cfg.Call.AuthorizedNumber == "" || o.oneShot != cfg.Call.AuthorizedNumber) {
		return errors.New("-oneshot-number must equal a non-empty call.authorized_number")
	}
	if cfg.Mode == modeRealModem && o.allowRealDial && cfg.Call.AuthorizedNumber != "" && o.oneShot == "" {
		return errors.New("real dial to a pinned destination requires both -allow-real-dial and -oneshot-number")
	}
	if cfg.OpenDestinations() && cfg.Mode != modeEcho && !cfg.Unified() {
		log.Warn("open destination policy", "note",
			"any dialable number may be called and calls may repeat; this is only safe on a trusted LAN with digest-authenticated clients")
	}
	accountConfigs := append([]SIPAccountConfig(nil), cfg.SIP.Accounts...)
	if cfg.SIP.User != "" || cfg.SIP.PasswordFile != "" {
		accountConfigs = append([]SIPAccountConfig{{User: cfg.SIP.User, PasswordFile: cfg.SIP.PasswordFile}}, accountConfigs...)
	}
	authenticators := make(map[string]*gateway.Authenticator, len(accountConfigs))
	for _, account := range accountConfigs {
		secret, err := readSecret(account.PasswordFile)
		if err != nil {
			return fmt.Errorf("SIP account %q secret: %w", account.User, err)
		}
		auth, err := gateway.NewAuthenticator(account.User, secret, cfg.SIP.Realm)
		if err != nil {
			return fmt.Errorf("SIP account %q: %w", account.User, err)
		}
		authenticators[account.User] = auth
		if len(secret) < 20 {
			log.Warn("digest secret is short", "user", account.User, "chars", len(secret),
				"note", "MD5 digest proves knowledge of the secret but does not encrypt SIP or RTP; keep it off the public network")
		}
	}
	defaultUser := cfg.SIP.User
	if defaultUser == "" && len(accountConfigs) > 0 {
		defaultUser = accountConfigs[0].User
	}
	auth := authenticators[defaultUser]
	if auth == nil {
		return errors.New("default SIP authenticator is unavailable")
	}
	networks := make([]*net.IPNet, 0, len(cfg.SIP.LANCIDRs))
	for _, cidr := range cfg.SIP.LANCIDRs {
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			return err
		}
		networks = append(networks, n)
	}

	ctx, stop := context.WithCancel(parent)
	defer stop()

	if err := cfg.SIP.VerifySIPInterface(); err != nil {
		return err
	}
	registrations, err := registrar.New(time.Duration(cfg.SIP.RegisterMaxExpires)*time.Second, 8)
	if err != nil {
		return fmt.Errorf("registrar: %w", err)
	}
	incomingUser := cfg.SIP.IncomingUser
	if incomingUser == "" {
		incomingUser = defaultUser
	}
	app := &gatewayRuntime{cfg: cfg, log: log, auth: auth, authenticators: authenticators, registrations: registrations, networks: networks,
		incomingUser: incomingUser, allowRealDial: o.allowRealDial, allowRealIncoming: o.allowRealIncoming,
		oneShotConfirmed: o.oneShot != "", started: time.Now()}
	app.requestStop = stop
	go registrations.Run(ctx, time.Second)
	defer app.close()

	var web http.Handler
	if cfg.Unified() {
		app.hub = new(atbroker.Hub)
		if cfg.DatabasePath != "" && cfg.DatabaseMount != "" {
			if err := verifyDatabaseMount(cfg.DatabaseMount, cfg.DatabaseDevice, cfg.DatabasePath); err != nil {
				return fmt.Errorf("database mount guard: %w", err)
			}
			if err := verifyDatabaseUUID(cfg.DatabaseDevice, cfg.DatabaseUUID); err != nil {
				return fmt.Errorf("database UUID guard: %w", err)
			}
		}
		if !o.dryRun && cfg.DatabasePath != "" {
			db, err := smsstore.Open(ctx, cfg.DatabasePath)
			if err != nil {
				return err
			}
			defer db.Close()
			if cfg.DatabaseWAL {
				if err := db.EnableWAL(ctx); err != nil {
					return fmt.Errorf("database WAL: %w", err)
				}
			}
			app.hub.Store = db
			if cfg.SMSReceive {
				if err := app.hub.ConfigureStoredInboundOptions(ctx, cfg.HistoryProfile, cfg.SMSAutoDeleteArchived); err != nil {
					return fmt.Errorf("SMS receive: %w", err)
				}
			}
			allowSMSSend := cfg.Mode == config.ModeMock || cfg.SMSSend
			if cfg.SMSSend {
				app.hub.ConfigureHardwareSend(true)
			}
			if cfg.WebVerifierFile != "" {
				ui, err := smsweb.New(db, cfg.WebVerifierFile, allowSMSSend)
				if err != nil {
					return err
				}
				if cfg.SMSWebPushContact != "" {
					service, pushErr := smspush.Open(cfg.DatabasePath+".webpush.json", cfg.SMSWebPushContact, func(reason string) {
						log.Warn("SMS Web Push", "reason", reason)
					})
					if pushErr != nil {
						log.Warn("SMS Web Push disabled: private sidecar unavailable")
					} else {
						pushCtx, stopPush := context.WithCancel(ctx)
						pushDone := make(chan struct{})
						db.SetLiveAlert(service.Notify)
						ui.SetPush(service)
						go func() { defer close(pushDone); service.Run(pushCtx, db.UnreadCount) }()
						var callPushDone chan struct{}
						if cfg.CallWebPush {
							app.callPush = service
							callPushDone = make(chan struct{})
							go func() { defer close(callPushDone); service.RunCalls(pushCtx) }()
						}
						defer func() {
							stopPush()
							<-pushDone
							if callPushDone != nil {
								<-callPushDone
							}
							_ = service.Close()
						}()
					}
				}
				if cfg.HistoryProfile != "" {
					ui.SetHistoryImport(func(ctx context.Context) (any, error) { return importAndBackup(ctx, app.hub, db, cfg) })
				}
				if cfg.VoiceService.Enabled {
					ui.SetLineRecovery(app.requestRecovery)
				}
				if cfg.SMSReceive {
					ui.SetInboundSync(app.hub.ReconcileStoredInbound)
				}
				ui.SetModemStatus(func() any {
					health := app.hub.Health()
					smsReceive := app.hub.InboundReceiveStatus()
					if cfg.Mode == config.ModeMock {
						smsReceive = "mock"
					}
					return map[string]any{
						"transport":                    cfg.Mode,
						"broker":                       health,
						"recovery_available":           app.recoveryAvailable(health),
						"capabilities":                 app.hub.Capabilities(),
						"voice_enabled":                app.dialAllowed() || app.incomingActionsAllowed(),
						"sms_receive":                  smsReceive,
						"incoming_call_alert_until_ms": app.callAlertUntilMS(),
						"sms_send":                     allowSMSSend,
					}
				})
				web = ui
			}
		}
		app.broker = app.localClient("")
		if !o.dryRun {
			brokerCtx, cancelBroker := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				if err := app.runUnified(brokerCtx); err != nil && brokerCtx.Err() == nil {
					log.Warn("transport supervisor stopped", "reason", classify(err))
				}
			}()
			defer func() { cancelBroker(); <-done }()
			if cfg.CapabilityProbe {
				probeDone := make(chan struct{})
				go func() { defer close(probeDone); app.runCapabilityProbe(brokerCtx) }()
				defer func() { cancelBroker(); <-probeDone }()
			}
			if (cfg.Mode == config.ModeMock || cfg.SMSSend) && app.hub.Store != nil {
				outboxDone := make(chan struct{})
				go func() { defer close(outboxDone); app.runOutbox(brokerCtx) }()
				defer func() { cancelBroker(); <-outboxDone }()
			}
		}
	} else if cfg.Mode != modeEcho {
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
		app.cell = cell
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
			"dial_allowed", app.dialAllowed(), "incoming_actions_allowed", app.incomingActionsAllowed())
		return nil
	}

	if err := configureRTPPorts(cfg.SIP.RTPPortMin, cfg.SIP.RTPPortMax); err != nil {
		return err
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
	app.diagoServer = server
	if cfg.Mode != modeEcho {
		app.wg.Add(1)
		go app.incomingLoop(ctx)
	}
	log.Info("gateway listening", "mode", cfg.Mode, "lan_only", true,
		"max_duration_s", cfg.Call.MaxDurationSeconds, "capture_channel", cfg.Audio.CaptureChannel,
		"dial_allowed", app.dialAllowed(), "incoming_actions_allowed", app.incomingActionsAllowed(),
		"incoming_user_configured", app.incomingUser != "")

	var statusServer *http.Server
	if cfg.StatusListen != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/status", app.handleStatus)
		if cfg.Mode == config.ModeMock && app.hub.Store == nil {
			mux.HandleFunc("/mock/sms", app.mockSMS)
		}
		if web != nil {
			mux.Handle("/", web)
		}
		statusServer = &http.Server{Addr: cfg.StatusListen, Handler: mux, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second,
			BaseContext: func(net.Listener) context.Context { return ctx }}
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
	cfg            *Config
	log            *slog.Logger
	auth           *gateway.Authenticator
	authenticators map[string]*gateway.Authenticator
	networks       []*net.IPNet
	broker         *gateway.BrokerClient
	hub            *atbroker.Hub
	cell           gateway.BrokerCellController
	mockMedia      gateway.MediaGuard
	voice          voiceWindow
	recovery       lineRecovery
	coord          *gateway.OutboundCoordinator
	diagoServer    *diago.Diago
	started        time.Time

	brokerGeneration  string
	incomingUser      string
	allowRealDial     bool
	allowRealIncoming bool
	oneShotConfirmed  bool
	incomingMu        sync.Mutex
	incomingHandled   string
	callPush          callPushNotifier
	callAlert         atomic.Pointer[ringAlert]

	line          sync.Mutex
	accepted      atomic.Uint64
	denied        atomic.Uint64
	regCount      atomic.Uint64
	registrations *registrar.Store
	packetsIn     atomic.Uint64
	packetsOut    atomic.Uint64
	lastErr       atomic.Value
	lastErrDetail atomic.Value
	brokerFailure atomic.Value
	requestStop   context.CancelFunc
	mediaStats    atomic.Value
	lastCall      atomic.Value
	wg            sync.WaitGroup
	closed        atomic.Bool
}

// REGISTER bindings are deliberately short-lived and memory-only. They are
// authenticated and LAN-restricted; durable registrar storage and inbound
// cellular call signaling remain separate work.
const registerMaxExpires = 120

func (r *gatewayRuntime) registerResponse(req *sip.Request) (*sip.Response, int) {
	from, to := req.From(), req.To()
	if from == nil || to == nil || from.Address.User == "" || from.Address.User != to.Address.User {
		r.denied.Add(1)
		return sip.NewResponseFromRequest(req, 403, "Forbidden User", nil), 0
	}
	if r.authenticator(from.Address.User) == nil {
		r.denied.Add(1)
		return sip.NewResponseFromRequest(req, 403, "Forbidden User", nil), 0
	}
	callID, cseq := req.CallID(), req.CSeq()
	if callID == nil || cseq == nil || cseq.MethodName != sip.REGISTER {
		return sip.NewResponseFromRequest(req, 400, "Bad REGISTER", nil), 0
	}
	aor, err := registrar.NormalizeAOR(to.Address.User, to.Address.Host)
	if err != nil {
		return sip.NewResponseFromRequest(req, 400, "Bad Address Of Record", nil), 0
	}

	limit := registerMaxExpires
	if r.cfg != nil && r.cfg.SIP.RegisterMaxExpires > 0 {
		limit = r.cfg.SIP.RegisterMaxExpires
	}
	expires := limit
	expiresHeaders := req.GetHeaders("Expires")
	if len(expiresHeaders) > 1 {
		return sip.NewResponseFromRequest(req, 400, "Bad Expires", nil), 0
	}
	if len(expiresHeaders) == 1 {
		expires, err = parseExpires(expiresHeaders[0].Value())
		if err != nil {
			return sip.NewResponseFromRequest(req, 400, "Bad Expires", nil), 0
		}
	}
	if expires > limit {
		expires = limit
	}

	contactHeaders := req.GetHeaders("Contact")
	if len(contactHeaders) == 0 || len(contactHeaders) > 8 {
		return sip.NewResponseFromRequest(req, 400, "Bad Contact", nil), 0
	}
	updates := make([]registrar.ContactUpdate, 0, len(contactHeaders))
	wildcard := false
	for _, header := range contactHeaders {
		contact, ok := header.(*sip.ContactHeader)
		if !ok {
			return sip.NewResponseFromRequest(req, 400, "Bad Contact", nil), 0
		}
		if contact.Address.Wildcard {
			wildcard = true
			continue
		}
		if contact.Address.Host == "" || contact.Address.Password != "" || (contact.Address.Scheme != "" && !strings.EqualFold(contact.Address.Scheme, "sip")) {
			return sip.NewResponseFromRequest(req, 400, "Unsupported Contact URI", nil), 0
		}
		params := contact.Params.Clone()
		for _, key := range params.Keys() {
			if strings.EqualFold(key, "expires") {
				params.Remove(key)
			}
		}
		update := registrar.ContactUpdate{URI: fmt.Sprintf("<%s>%s", contact.Address.String(), params.ToString(';')), Received: req.Source()}
		if value, ok := contactParam(contact.Params, "expires"); ok {
			if contactParamCount(contact.Params, "expires") != 1 {
				return sip.NewResponseFromRequest(req, 400, "Bad Contact Expires", nil), 0
			}
			update.ExpiresSeconds, err = parseExpires(value)
			if err != nil {
				return sip.NewResponseFromRequest(req, 400, "Bad Contact Expires", nil), 0
			}
			update.ExpiresSet = true
		}
		update.Instance, _ = contactParam(contact.Params, "+sip.instance")
		update.RegID, _ = contactParam(contact.Params, "reg-id")
		updates = append(updates, update)
	}
	if wildcard && (len(contactHeaders) != 1 || expires != 0) {
		return sip.NewResponseFromRequest(req, 400, "Bad Wildcard Contact", nil), 0
	}
	if wildcard {
		expires = 0
	}
	bindings, err := r.registrations.Register(registrar.RegisterRequest{
		AOR: aor, CallID: callID.Value(), CSeq: cseq.SeqNo, ExpiresSeconds: expires,
		Wildcard: wildcard, Contacts: updates,
	})
	if err != nil {
		switch {
		case errors.Is(err, registrar.ErrStaleCSeq):
			return sip.NewResponseFromRequest(req, 500, "CSeq Out of Order", nil), 0
		case errors.Is(err, registrar.ErrTooManyContacts):
			return sip.NewResponseFromRequest(req, 403, "Contact Limit Exceeded", nil), 0
		default:
			return sip.NewResponseFromRequest(req, 400, "Bad REGISTER", nil), 0
		}
	}
	res := sip.NewResponseFromRequest(req, 200, "OK", nil)
	for _, binding := range bindings {
		remaining := int(time.Until(binding.ExpiresAt).Seconds())
		if remaining < 0 {
			remaining = 0
		}
		res.AppendHeader(sip.NewHeader("Contact", fmt.Sprintf("%s;expires=%d", binding.URI, remaining)))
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
			if !r.authenticate(req, ip, tx) {
				return
			}
			res, expires := r.registerResponse(req)
			if res.StatusCode == 200 {
				r.regCount.Add(1)
				r.log.Info("registration accepted", "expires_s", expires,
					"active_contacts", len(r.registrations.Lookup(registrarAOR(req.To()))))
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
		if req.Method == sip.INVITE && !r.authenticate(req, ip, tx) {
			return
		}
		next(req, tx)
	}
}

func (r *gatewayRuntime) authenticator(user string) *gateway.Authenticator {
	if auth := r.authenticators[user]; auth != nil {
		return auth
	}
	if r.auth != nil && (r.cfg == nil || r.cfg.SIP.User == "" || user == r.cfg.SIP.User) {
		return r.auth
	}
	return nil
}

func (r *gatewayRuntime) authenticate(req *sip.Request, ip net.IP, tx sip.ServerTransaction) bool {
	user := ""
	if req.Method == sip.REGISTER {
		from := req.From()
		if from != nil {
			user = from.Address.User
		}
		if r.authenticator(user) == nil {
			r.denied.Add(1)
			_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden User", nil))
			return false
		}
	} else if header := req.GetHeader("Authorization"); header != nil {
		if credentials, err := digest.ParseCredentials(header.Value()); err == nil {
			user = credentials.Username
		}
	}
	if user == "" {
		if from := req.From(); from != nil {
			user = from.Address.User
		}
	}
	auth := r.authenticator(user)
	if auth == nil && req.Method != sip.REGISTER {
		auth = r.auth // challenge the configured default account for initial INVITEs with arbitrary From users
	}
	if auth == nil {
		r.denied.Add(1)
		_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden User", nil))
		return false
	}
	if auth.Verify(req, ip) {
		return true
	}
	challenge, err := auth.Challenge(ip)
	if err != nil {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Internal Error", nil))
		return false
	}
	res := sip.NewResponseFromRequest(req, 401, "Unauthorized", nil)
	res.AppendHeader(sip.NewHeader("WWW-Authenticate", challenge.String()))
	r.denied.Add(1)
	_ = tx.Respond(res)
	return false
}

func parseExpires(value string) (int, error) {
	if value == "" {
		return 0, errors.New("empty expiry")
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return 0, errors.New("expiry must be decimal seconds")
		}
	}
	return strconv.Atoi(value)
}

func contactParamCount(params sip.HeaderParams, name string) int {
	count := 0
	for _, param := range params {
		if strings.EqualFold(param.K, name) {
			count++
		}
	}
	return count
}

func contactParam(params sip.HeaderParams, name string) (string, bool) {
	for _, param := range params {
		if strings.EqualFold(param.K, name) {
			return param.V, true
		}
	}
	return "", false
}

func registrarAOR(to *sip.ToHeader) string {
	if to == nil {
		return ""
	}
	aor, _ := registrar.NormalizeAOR(to.Address.User, to.Address.Host)
	return aor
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
// SIP dialog can never outlive the configured call policy. Zero means the open
// destination/unlimited duration policy: the dialog itself is the limit.
func (r *gatewayRuntime) retryBudget() time.Duration {
	if r.cfg.Call.MaxDurationSeconds == 0 {
		return 0
	}
	seconds := (r.cfg.Call.MaxDurationSeconds + r.cfg.Call.RetryGapSeconds) * r.cfg.Call.MaxAttempts
	if seconds < r.cfg.Call.MaxDurationSeconds {
		seconds = r.cfg.Call.MaxDurationSeconds
	}
	return time.Duration(seconds+10) * time.Second
}

func (r *gatewayRuntime) dialAllowed() bool {
	if r.cfg.SIP.RegistrationOnly {
		return false
	}
	if r.cfg.Mode == modeRealModem {
		// An open destination policy has no single number to confirm, so the
		// explicit -allow-real-dial opt-in plus the broker's own dial gate applies.
		return r.allowRealDial && (r.cfg.OpenDestinations() || r.oneShotConfirmed)
	}
	if r.cfg.Mode == config.ModeUSBFS {
		return r.hardwareVoiceEnabled()
	}
	return r.cfg.Mode == modeMockModem || r.cfg.Mode == modeEcho || r.cfg.Mode == config.ModeMock
}

func (r *gatewayRuntime) incomingActionsAllowed() bool {
	if r.cfg.SIP.RegistrationOnly {
		return false
	}
	if r.cfg.Unified() {
		return r.cfg.Mode == config.ModeMock || (r.cfg.Mode == config.ModeUSBFS && r.hardwareVoiceEnabled())
	}
	return r.cfg.Mode != modeRealModem || r.allowRealIncoming
}

func (r *gatewayRuntime) markIncomingHandled(eventID string) bool {
	r.incomingMu.Lock()
	defer r.incomingMu.Unlock()
	if eventID == "" || r.incomingHandled == eventID {
		return false
	}
	r.incomingHandled = eventID
	return true
}

func (r *gatewayRuntime) incomingLoop(ctx context.Context) {
	defer r.wg.Done()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		event, err := r.broker.IncomingCall(ctx)
		if err != nil {
			if ctx.Err() == nil {
				r.log.Debug("incoming event poll failed", "reason", classify(err))
			}
		} else if event.State == "ringing" {
			if r.hub == nil && event.Generation != r.brokerGeneration {
				if r.markIncomingHandled(event.EventID) {
					r.log.Warn("incoming event generation mismatch")
				}
			} else if !r.incomingActionsAllowed() {
				if r.markIncomingHandled(event.EventID) {
					r.log.Warn("incoming call ignored: real incoming-call action not authorized")
					r.recordCallHistory("in", "missed", event.Caller, time.Now(), 0)
				}
			} else if r.line.TryLock() {
				if r.markIncomingHandled(event.EventID) {
					r.wg.Add(1)
					go func(event gateway.IncomingCall) {
						defer r.wg.Done()
						defer r.line.Unlock()
						if err := r.prepareLocalCall(event.Generation); err == nil {
							r.handleIncoming(ctx, event)
						} else {
							r.recordCallHistory("in", "failed", event.Caller, time.Now(), 0)
						}
					}(event)
				} else {
					r.line.Unlock()
				}
			} else if r.markIncomingHandled(event.EventID) {
				r.recordCallHistory("in", "missed", event.Caller, time.Now(), 0)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *gatewayRuntime) contactTarget(binding registrar.Binding) (sip.Uri, error) {
	var target sip.Uri
	var headerParams sip.HeaderParams
	if _, err := sip.ParseAddressValue(binding.URI, &target, &headerParams); err != nil {
		return sip.Uri{}, errors.New("invalid registered Contact")
	}
	if !strings.EqualFold(target.Scheme, "sip") || target.Wildcard || target.User == "" || target.Password != "" ||
		target.Host == "" || target.Port < 0 || target.Port > 65535 {
		return sip.Uri{}, errors.New("unsupported registered Contact")
	}
	ip := net.ParseIP(target.Host)
	if ip == nil || !r.inLAN(ip) {
		// A client behind a Tailscale subnet router or NAT advertises an address this
		// gateway cannot reach. The REGISTER source was already accepted by the LAN
		// allowlist and is the address replies actually travel back through.
		host, port, err := net.SplitHostPort(binding.Received)
		rip := net.ParseIP(host)
		rport, perr := strconv.Atoi(port)
		if err != nil || rip == nil || !r.inLAN(rip) || perr != nil || rport < 1 || rport > 65535 {
			return sip.Uri{}, errors.New("registered Contact is not a permitted LAN IP")
		}
		target.Host, target.Port = host, rport
	}
	if target.Port == 0 {
		target.Port = 5060
	}
	for _, param := range target.UriParams {
		switch strings.ToLower(param.K) {
		case "transport":
			if !strings.EqualFold(param.V, "udp") {
				return sip.Uri{}, errors.New("registered Contact transport is unsupported")
			}
		case "user":
			if param.V != "" && !strings.EqualFold(param.V, "phone") {
				return sip.Uri{}, errors.New("registered Contact URI user parameter is unsupported")
			}
		default:
			// In particular, reject maddr/ttl/other routing overrides: the
			// literal host checked above must remain the actual destination.
			return sip.Uri{}, errors.New("registered Contact URI parameter is unsupported")
		}
	}
	for _, param := range headerParams {
		switch strings.ToLower(param.K) {
		case "expires", "q", "+sip.instance", "reg-id", "ob":
		case "transport":
			if !strings.EqualFold(param.V, "udp") {
				return sip.Uri{}, errors.New("registered Contact transport is unsupported")
			}
		default:
			return sip.Uri{}, errors.New("registered Contact header parameter is unsupported")
		}
	}
	if len(target.Headers) != 0 {
		return sip.Uri{}, errors.New("registered Contact request headers are unsupported")
	}
	return target, nil
}

func (r *gatewayRuntime) rejectIncoming(ctx context.Context, event gateway.IncomingCall, reason string) {
	if ctx.Err() != nil || !r.incomingActionsAllowed() || r.cell == nil {
		return
	}
	if err := r.cell.RejectIncoming(ctx, event); err != nil {
		r.record(err)
		return
	}
	r.denied.Add(1)
	r.log.Info("incoming call rejected", "reason", reason)
}

var errIncomingEventChanged = errors.New("incoming event changed during SIP route")

func (r *gatewayRuntime) recordCallHistory(direction, status, peer string, started time.Time, duration time.Duration) bool {
	if r.hub == nil || r.hub.Store == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := r.hub.Store.RecordCall(ctx, direction, status, peer, started, duration); err != nil {
		r.log.Warn("call record persist failed")
		return false
	}
	return true
}

func (r *gatewayRuntime) watchIncomingEvent(ctx context.Context, event gateway.IncomingCall, onCaller func(string), cancel context.CancelFunc) <-chan error {
	done := make(chan error, 1)
	go func() {
		var result error
		defer func() { done <- result }()
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		var alert *ringAlert
		defer func() { r.clearCallAlert(alert) }()
		for {
			current, err := r.broker.IncomingCall(ctx)
			if err != nil {
				if ctx.Err() == nil {
					result = err
					cancel()
				}
				return
			}
			if err = incomingEventTransition(event, current); err != nil {
				result = err
				cancel()
				return
			}
			if current.Caller != "" && onCaller != nil {
				onCaller(current.Caller)
			}
			if alert == nil {
				alert = r.startCallAlert(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// awaitIncomingCaller gives CLIP/CLCC a short chance to arrive after RING.
// Identity must stay tied to the same event and broker generation. A withheld
// or late number remains anonymous; no modem command is issued here.
func awaitIncomingCaller(ctx context.Context, event gateway.IncomingCall, poll func(context.Context) (gateway.IncomingCall, error)) (string, error) {
	if validDialNumber(event.Caller) {
		return event.Caller, nil
	}
	if poll == nil {
		return "", nil
	}
	wait, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := poll(wait)
		if err != nil {
			if errors.Is(wait.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				return "", nil
			}
			return "", err
		}
		if err = incomingEventTransition(event, current); err != nil {
			return "", err
		}
		if validDialNumber(current.Caller) {
			return current.Caller, nil
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", nil
		case <-ticker.C:
		}
	}
}

func incomingIdentityHeaders(peer, host string) []sip.Header {
	user, display := "anonymous", "Anonymous"
	if validDialNumber(peer) {
		user, display = peer, peer
	}
	from := &sip.FromHeader{DisplayName: display, Address: sip.Uri{Scheme: "sip", User: user, Host: host}}
	from.Params.Add("tag", sip.GenerateTagN(16))
	headers := []sip.Header{from}
	if user != "anonymous" {
		headers = append(headers, sip.NewHeader("P-Asserted-Identity", fmt.Sprintf("<sip:%s@%s>", user, host)))
	}
	return headers
}

func (r *gatewayRuntime) handleIncoming(ctx context.Context, event gateway.IncomingCall) {
	ringStarted := time.Now()
	var callerMu sync.Mutex
	caller := event.Caller
	setCaller := func(c string) {
		if c == "" {
			return
		}
		callerMu.Lock()
		if caller == "" {
			caller = c
		}
		callerMu.Unlock()
	}
	getCaller := func() string {
		callerMu.Lock()
		defer callerMu.Unlock()
		return caller
	}
	callStatus := "failed"
	var callDuration time.Duration
	var confirmedMissed bool
	defer func() {
		r.recordIncomingHistory(callStatus, getCaller(), ringStarted, callDuration, confirmedMissed)
	}()

	var poll func(context.Context) (gateway.IncomingCall, error)
	if r.broker != nil {
		poll = r.broker.IncomingCall
	}
	peer, err := awaitIncomingCaller(ctx, event, poll)
	if err != nil {
		if errors.Is(err, errIncomingEventChanged) {
			callStatus = "missed"
			confirmedMissed = errors.Is(err, errIncomingEventEnded)
		} else {
			r.record(err)
		}
		return
	}
	setCaller(peer)
	bindings := r.registrations.LookupUser(r.incomingUser)
	var target sip.Uri
	for _, binding := range bindings {
		candidate, err := r.contactTarget(binding)
		if err == nil {
			target = candidate
			break
		}
	}
	if target.Host == "" {
		callStatus = "rejected"
		r.rejectIncoming(ctx, event, "no permitted registered Contact")
		return
	}

	inviteCtx, cancelInvite := context.WithTimeout(ctx, time.Duration(r.cfg.Call.IncomingRingTimeoutSeconds)*time.Second)
	watchDone := r.watchIncomingEvent(inviteCtx, event, setCaller, cancelInvite)
	headers := incomingIdentityHeaders(getCaller(), r.cfg.SIP.BindHost)
	dialog, med, err := r.diagoServer.Invite(inviteCtx, target, diago.InviteOptions{Headers: headers, RTPNAT: media.RTPNATSymetric})
	cancelInvite()
	watchErr := <-watchDone
	if err != nil {
		if errors.Is(watchErr, errIncomingEventChanged) {
			callStatus = "missed"
			confirmedMissed = errors.Is(watchErr, errIncomingEventEnded)
			r.log.Info("incoming caller ended before SIP answer")
			return
		}
		if watchErr != nil {
			r.record(watchErr)
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			callStatus = "missed"
		} else {
			callStatus = "rejected"
		}
		r.log.Info("incoming SIP route failed", "reason", classify(err))
		r.rejectIncoming(ctx, event, "SIP contact did not answer")
		return
	}
	if watchErr != nil {
		if med != nil {
			_ = med.Close()
		}
		if dialog != nil {
			if dialog.LoadState() == sip.DialogStateConfirmed {
				byeCtx, byeCancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = dialog.Bye(byeCtx)
				byeCancel()
			}
			_ = dialog.Close()
		}
		if errors.Is(watchErr, errIncomingEventChanged) {
			callStatus = "missed"
			confirmedMissed = errors.Is(watchErr, errIncomingEventEnded)
			r.log.Info("incoming caller ended during SIP answer")
		} else {
			r.record(watchErr)
		}
		return
	}

	answered := false
	bridgeStarted := false
	var modem gateway.ModemAudio
	defer func() {
		if !bridgeStarted {
			if modem != nil {
				_ = modem.Close()
			}
			if med != nil {
				_ = med.Close()
			}
		}
		if dialog != nil {
			if dialog.LoadState() == sip.DialogStateConfirmed {
				byeCtx, byeCancel := context.WithTimeout(context.Background(), 2*time.Second)
				if byeErr := dialog.Bye(byeCtx); byeErr != nil {
					r.log.Info("incoming SIP dialog cleanup failed", "reason", classify(byeErr))
				}
				byeCancel()
			}
			_ = dialog.Close()
		}
		if answered {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
			cleanupErr := r.cell.Hangup(cleanupCtx)
			if cleanupErr == nil {
				cleanupErr = r.cell.ConfirmIdleAfterHangup(cleanupCtx)
			}
			cleanupCancel()
			if cleanupErr != nil {
				r.record(cleanupErr)
			}
		}
	}()

	if dialog.Context().Err() != nil {
		callStatus = "rejected"
		r.rejectIncoming(ctx, event, "SIP caller left before cellular answer")
		return
	}
	if !r.takeIncomingAnswer() {
		callStatus = "rejected"
		r.rejectIncoming(ctx, event, "voice window answer budget used")
		return
	}
	if err = r.cell.AnswerIncoming(ctx, event); err != nil {
		r.record(err)
		return
	}
	answered = true
	r.accepted.Add(1)

	callCtx, cancelCall := context.WithTimeout(ctx, time.Duration(r.cfg.Call.MaxDurationSeconds)*time.Second)
	stopDialogWatch := context.AfterFunc(dialog.Context(), cancelCall)
	defer func() {
		stopDialogWatch()
		cancelCall()
	}()
	// Bypass the fixed RTP jitter buffer on hardware/USBFS voice window legs:
	// startup latency and RTP sequence jumps otherwise wedge the 10-packet buffer.
	adapter := gateway.NewNegotiatedPCMU
	if r.cfg.Mode == modeRealModem || r.hardwareVoiceConfigured() {
		adapter = gateway.NewModemPCMU
	}
	adapted, err := adapter(med)
	if err != nil {
		r.record(err)
		return
	}
	r.mediaStats.Store(adapted)
	modem, err = r.openModemAudio(callCtx)
	if err != nil {
		r.record(err)
		return
	}
	bridge, err := gateway.NewAudioBridge(adapted, modem, r.cfg.Audio.CaptureChannel, med.Close)
	if err != nil {
		r.record(err)
		return
	}
	bridgeStarted = true
	bridge.SetInjectFailureHook(func(err error, total uint64) {
		r.log.Warn("uplink inject error", "total", total, "err", errDetail(err))
	})
	stopProgress := r.startMediaProgressLogger(callCtx, adapted, bridge)
	began := time.Now()
	runErr := r.runIncomingBridge(callCtx, cancelCall, bridge)
	stopProgress()
	callStatus = "answered"
	callDuration = time.Since(began)
	stats := bridge.Stats()
	rx, tx := adapted.RTPStats()
	r.log.Info("incoming media summary", "rtp_rx", rx, "rtp_tx", tx,
		"bridge_in", stats.PacketsIn, "bridge_out", stats.PacketsOut,
		"wide_frames", stats.WideFrames, "narrow_frames", stats.NarrowFrames,
		"capture_peak", stats.DownPeak, "inject_peak", stats.UpPeak, "inject_errors", stats.InjectErrors,
		"dialog_ended", dialog.Context().Err() != nil, "ended_cleanly", runErr == nil)
	r.packetsIn.Add(stats.PacketsIn)
	r.packetsOut.Add(stats.PacketsOut)
	r.lastCall.Store(map[string]any{
		"direction": "incoming", "seconds": time.Since(began).Round(time.Millisecond).String(),
		"rtp_in": stats.PacketsIn, "rtp_out": stats.PacketsOut, "rtp_rx": rx, "rtp_tx": tx,
		"wide_frames": stats.WideFrames, "narrow_frames": stats.NarrowFrames,
		"capture_peak": stats.DownPeak, "capture_silent": stats.DownSilentFrames, "capture_frames": stats.DownFrames,
		"inject_peak": stats.UpPeak, "inject_silent": stats.UpSilentFrames, "inject_errors": stats.InjectErrors,
		"ended_cleanly": runErr == nil, "capture_channel": r.cfg.Audio.CaptureChannel,
	})
	if runErr != nil && (errors.Is(runErr, gateway.ErrMediaRecovery) || !errors.Is(runErr, context.Canceled)) {
		r.record(runErr)
	}
}

// startMediaProgressLogger periodically emits RTP and bridge counters during
// both incoming and outgoing calls so one-way audio can be diagnosed from logs.
func (r *gatewayRuntime) startMediaProgressLogger(ctx context.Context, adapted *gateway.NegotiatedPCMU, bridge *gateway.AudioBridge) func() {
	stop := make(chan struct{})
	var once sync.Once
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				rx, tx := adapted.RTPStats()
				s := bridge.Stats()
				r.log.Info("call media progress", "rtp_rx", rx, "rtp_tx", tx,
					"bridge_in", s.PacketsIn, "bridge_out", s.PacketsOut,
					"rtp_fills", s.DownFillPackets, "playout_drops", s.DownDropPackets,
					"capture_peak", s.DownPeak, "capture_silent_frames", s.DownSilentFrames,
					"inject_peak", s.UpPeak, "inject_silent_frames", s.UpSilentFrames, "inject_errors", s.InjectErrors)
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() { once.Do(func() { close(stop) }) }
}

func (r *gatewayRuntime) runOutgoingBridge(ctx context.Context, bridge *gateway.AudioBridge) error {
	monitor, ok := r.cell.(gateway.OutgoingCallMonitor)
	if !ok {
		return errors.New("cell controller cannot monitor outgoing remote end")
	}
	bridgeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- bridge.Run(bridgeCtx) }()
	ticker := time.NewTicker(750 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return <-done
		case <-ticker.C:
			monitorCtx, monitorCancel := context.WithTimeout(ctx, time.Duration(r.cfg.Broker.TimeoutMS)*time.Millisecond)
			ended, err := monitor.OutgoingEnded(monitorCtx)
			monitorCancel()
			if err != nil {
				cancel()
				<-done
				return err
			}
			if ended {
				cancel()
				return <-done
			}
		}
	}
}

func (r *gatewayRuntime) runIncomingBridge(ctx context.Context, cancel context.CancelFunc, bridge *gateway.AudioBridge) error {
	done := make(chan error, 1)
	go func() { done <- bridge.Run(ctx) }()
	ticker := time.NewTicker(750 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return <-done
		case <-ticker.C:
			monitorCtx, monitorCancel := context.WithTimeout(ctx, time.Duration(r.cfg.Broker.TimeoutMS)*time.Millisecond)
			ended, err := r.cell.IncomingEnded(monitorCtx)
			monitorCancel()
			if err != nil {
				cancel()
				<-done
				return err
			}
			if ended {
				cancel()
				<-done
				return nil
			}
		}
	}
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
	if r.cfg.Call.AuthorizedNumber == "" {
		if !validDialNumber(d.ToUser()) {
			r.denied.Add(1)
			r.log.Info("refused call: destination is not a dialable number")
			_ = d.Respond(403, "Bad Destination", nil)
			return
		}
	} else if d.ToUser() != r.cfg.Call.AuthorizedNumber {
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
	dialStarted := time.Now()
	outTarget := d.ToUser()
	if r.hub != nil {
		if err := r.prepareLocalCall(r.hub.ReadyGeneration()); err != nil {
			r.recordCallHistory("out", "failed", outTarget, dialStarted, 0)
			_ = d.Respond(503, "Modem Unavailable", nil)
			return
		}
	}
	// One 180 Ringing per cellular attempt: it keeps a softphone waiting while the
	// coordinator retries an unanswered call, and it is the only ringing signal.
	r.coord.OnAttempt = func(int) { _ = d.Ringing() }
	// Respond waits for a SIP ACK. Do not let that delay cellular cleanup,
	// and never issue a second final from the generic error branch.
	var earlyFinal chan error
	r.coord.OnRemoteEnd = func() {
		if r.hub == nil || d.Context().Err() != nil || d.LoadState() >= sip.DialogStateEstablished {
			return
		}
		earlyFinal = make(chan error, 1)
		go func() { earlyFinal <- d.Respond(480, "Temporarily Unavailable", nil) }()
	}
	defer func() { r.coord.OnRemoteEnd = nil }()
	budget := r.retryBudget()
	runCtx := d.Context()
	if budget > 0 {
		var stopBudget context.CancelFunc
		runCtx, stopBudget = context.WithTimeout(d.Context(), budget)
		defer stopBudget()
	}
	outStatus := "failed"
	var outDuration time.Duration
	defer func() {
		r.recordCallHistory("out", outStatus, outTarget, dialStarted, outDuration)
	}()
	err := r.coord.RunRetry(runCtx, d.ToUser(), r.cfg.Call.MaxAttempts,
		time.Duration(r.cfg.Call.RetryGapSeconds)*time.Second, func(run context.Context) error {
			med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}, RTPNAT: media.RTPNATSymetric})
			if err != nil {
				return fmt.Errorf("sip answer: %w", err)
			}
			r.accepted.Add(1)
			// Bypass the fixed RTP jitter buffer on hardware/USBFS voice window legs:
			// startup latency and RTP sequence jumps otherwise wedge the 10-packet buffer.
			adapter := gateway.NewNegotiatedPCMU
			if r.cfg.Mode == modeRealModem || r.hardwareVoiceConfigured() {
				adapter = gateway.NewModemPCMU
			}
			adapted, err := adapter(med)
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
			// Session level RTP counters compared against the bridge's own counters
			// separate "the phone stopped sending" from "we stopped reading", and the
			// energy counters separate "no packets" from "silent packets".
			bridge, err := gateway.NewAudioBridge(adapted, modem, r.cfg.Audio.CaptureChannel, med.Close)
			if err != nil {
				_ = med.Close()
				_ = modem.Close()
				return fmt.Errorf("audio bridge: %w", err)
			}
			bridge.SetInjectFailureHook(func(err error, total uint64) {
				r.log.Warn("uplink inject error", "total", total, "err", errDetail(err))
			})
			stopProgress := r.startMediaProgressLogger(run, adapted, bridge)
			began := time.Now()
			runErr := r.runOutgoingBridge(run, bridge)
			stopProgress()
			outStatus = "answered"
			outDuration = time.Since(began)
			stats := bridge.Stats()
			r.packetsIn.Add(stats.PacketsIn)
			r.packetsOut.Add(stats.PacketsOut)
			r.lastCall.Store(map[string]any{
				"seconds":         time.Since(began).Round(time.Millisecond).String(),
				"rtp_in":          stats.PacketsIn,
				"rtp_out":         stats.PacketsOut,
				"wide_frames":     stats.WideFrames,
				"narrow_frames":   stats.NarrowFrames,
				"capture_peak":    stats.DownPeak,
				"capture_silent":  stats.DownSilentFrames,
				"capture_frames":  stats.DownFrames,
				"inject_peak":     stats.UpPeak,
				"inject_silent":   stats.UpSilentFrames,
				"inject_errors":   stats.InjectErrors,
				"ended_cleanly":   runErr == nil,
				"capture_channel": r.cfg.Audio.CaptureChannel,
			})
			return runErr
		})
	if err != nil {
		if earlyFinal != nil {
			if e := <-earlyFinal; e != nil {
				r.log.Warn("outgoing SIP final failed", "code", 480)
			} else {
				r.log.Info("outgoing SIP final sent", "code", 480)
			}
		} else if r.hub != nil && d.Context().Err() == nil && d.LoadState() < sip.DialogStateEstablished {
			code, reason := 503, "Modem Unavailable"
			if errors.Is(err, gateway.ErrRemoteBeforeAnswer) && !errors.Is(err, gateway.ErrBrokerOutcomeUncertain) {
				code, reason = 480, "Temporarily Unavailable"
			}
			if e := d.Respond(code, reason, nil); e != nil {
				r.log.Warn("outgoing SIP final failed", "code", code)
			} else {
				r.log.Info("outgoing SIP final sent", "code", code)
			}
		}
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
	med, err := d.Answer(diago.AnswerOptions{Codecs: []media.Codec{media.CodecAudioUlaw}, RTPNAT: media.RTPNATSymetric})
	if err != nil {
		return err
	}
	defer med.Close()
	// Bypass the fixed RTP jitter buffer on hardware/USBFS voice window legs:
	// startup latency and RTP sequence jumps otherwise wedge the 10-packet buffer.
	adapter := gateway.NewNegotiatedPCMU
	if r.cfg.Mode == modeRealModem || r.hardwareVoiceConfigured() {
		adapter = gateway.NewModemPCMU
	}
	adapted, err := adapter(med)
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
	if r.cfg.Mode == config.ModeMock {
		valid, err := r.hub.BindMockMedia(r.brokerGeneration)
		if err != nil {
			return nil, err
		}
		return r.mockMedia.Open(ctx, valid, func(run context.Context) (gateway.ManagedMedia, error) { return newPacingModem(run), nil })
	}
	if r.cfg.Mode == modeMockModem {
		return newPacingModem(ctx), nil
	}
	if r.cfg.Mode == config.ModeUSBFS && r.hardwareVoiceConfigured() {
		return r.openWindowAudio(ctx)
	}
	if r.cfg.Unified() {
		return nil, errors.New("hardware audio is disabled")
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
	if errors.Is(err, gateway.ErrBrokerOutcomeUncertain) {
		r.logBrokerFailure()
	}
}

// logBrokerFailure asks the broker for its own fail-closed stop reason. The
// broker keeps that reason internally, so without this lookup a locked line is
// undiagnosable. Reasons are fixed identifiers and carry no subscriber data.
func (r *gatewayRuntime) logBrokerFailure() {
	if r.broker == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(r.cfg.Broker.TimeoutMS)*time.Millisecond)
	defer cancel()
	status, err := r.broker.Status(ctx)
	if err != nil {
		r.log.Info("broker status lookup failed", "err", classify(err))
		return
	}
	r.brokerFailure.Store(strings.Join([]string{status.FailureReason, status.UncertainReason}, "|"))
	r.log.Info("broker line state", "connected", status.Connected, "ambiguous", status.Ambiguous,
		"failure_reason", status.FailureReason, "uncertain_reason", status.UncertainReason,
		"lease_present", status.LeasePresent)
	if status.FailureReason != "" && r.requestStop != nil && r.hub == nil {
		// A stopped serial state cannot be repaired in process: the broker has
		// refused to touch the port again. Exiting lets the supervisor start a
		// fresh broker and re-run the idle check instead of leaving every later
		// call failing with "serial state unavailable".
		r.log.Warn("broker serial state stopped; requesting shutdown for a supervised restart")
		r.requestStop()
	}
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
	brokerFailure, _ := r.brokerFailure.Load().(string)
	var rx, tx uint64
	if adapted, ok := r.mediaStats.Load().(*gateway.NegotiatedPCMU); ok {
		rx, tx = adapted.RTPStats()
	}
	body := map[string]any{
		"mode":          r.cfg.Mode,
		"uptime_s":      int(time.Since(r.started).Seconds()),
		"accepted":      r.accepted.Load(),
		"denied":        r.denied.Load(),
		"registrations": r.regCount.Load(),
		"active_bindings": func() int {
			total := 0
			for _, bindings := range r.registrations.Snapshot() {
				total += len(bindings)
			}
			return total
		}(),
		"rtp_in":                r.packetsIn.Load(),
		"rtp_out":               r.packetsOut.Load(),
		"rtp_rx":                rx,
		"rtp_tx":                tx,
		"last_error":            lastErr,
		"last_error_detail":     lastDetail,
		"broker_failure":        brokerFailure,
		"last_call":             lastCall,
		"rss_kb":                rss,
		"cpu_ms":                cpu,
		"dial_allowed":          r.dialAllowed(),
		"voice_window_open":     r.windowOpen(),
		"voice_service_enabled": r.cfg.VoiceService.Enabled,
		"open_destinations":     r.cfg.OpenDestinations(),
		"goroutines":            goruntime.NumGoroutine(),
	}
	w.Header().Set("Content-Type", "application/json")
	if r.hub != nil {
		body["broker"] = r.hub.Health()
		body["outgoing_setup"] = r.hub.OutgoingSetup()
		body["capabilities"] = r.hub.Capabilities()
		body["modem_ready"] = r.hub.ReadyGeneration() != ""
	}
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
