// Package config owns strict gateway configuration loading and validation.
// It intentionally performs no device, network, or service side effects.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	ModeEcho      = "echo"
	ModeMockModem = "mock-modem"
	ModeRealModem = "real-modem"
	ModeMock      = "mock"
	ModeSerial    = "serial"
	ModeUSBFS     = "usbfs"
)

var (
	numberPattern  = regexp.MustCompile(`^\+?[0-9]{3,15}$`)
	sipUserPattern = regexp.MustCompile(`^[A-Za-z0-9_.!~*'&=+$-]{1,64}$`)
)

// Config is the gateway's whole authority for a run. Unknown JSON keys are
// rejected so typos cannot silently select a different mode or policy.
type Config struct {
	Mode                  string       `json:"mode"`
	SIP                   SIPConfig    `json:"sip"`
	Call                  CallConfig   `json:"call"`
	Broker                BrokerConfig `json:"broker"`
	Audio                 AudioConfig  `json:"audio"`
	StatusListen          string       `json:"status_listen"`
	ExpectedFirmware      string       `json:"expected_firmware"`
	Device                DeviceConfig `json:"device,omitempty"`
	DatabasePath          string       `json:"database_path,omitempty"`
	WebVerifierFile       string       `json:"web_verifier_file,omitempty"`
	SMSWebPushContact     string       `json:"sms_web_push_contact,omitempty"` // explicit opt-in: VAPID contact email
	CallWebPush           bool         `json:"call_web_push,omitempty"`
	CapabilityProbe       bool         `json:"capability_probe,omitempty"`
	HistoryProfile        string       `json:"history_profile,omitempty"`
	SMSReceive            bool         `json:"sms_receive,omitempty"`
	SMSAutoDeleteArchived bool         `json:"sms_auto_delete_archived,omitempty"`
	SMSSend               bool         `json:"sms_send,omitempty"`
	DatabaseMount         string       `json:"database_mount,omitempty"`
	DatabaseDevice        string       `json:"database_device,omitempty"`
	DatabaseUUID          string       `json:"database_uuid,omitempty"`
	DatabaseWAL           bool         `json:"database_wal,omitempty"`
	// VoiceWindow is the time-boxed acceptance window for hardware calls.
	VoiceWindow VoiceWindowConfig `json:"voice_window,omitempty"`
	// VoiceService authorizes standing controlled hardware voice service in
	// unified USBFS mode (fenced, firmware-verified, bounded duration).
	VoiceService VoiceServiceConfig `json:"voice_service,omitempty"`
}

// VoiceServiceConfig authorizes standing controlled hardware voice service on
// a UUID-verified persistent database mount with a private durable fence.
type VoiceServiceConfig struct {
	Enabled  bool   `json:"enabled"`
	FenceDir string `json:"fence_dir"`
}

// VoiceWindowConfig authorizes one short hardware voice acceptance window.
// Calls are refused at NotAfter (Unix seconds). The dial target is the pinned
// call.authorized_number, dialed at most once per USB generation. FenceDir is
// a pre-created private directory on the same device as the verified database.
type VoiceWindowConfig struct {
	Enabled  bool   `json:"enabled"`
	NotAfter int64  `json:"not_after"`
	FenceDir string `json:"fence_dir"`
	// IncomingAnswers bounds how many ringing calls may be answered per process.
	IncomingAnswers int `json:"incoming_answers"`
}

type SIPConfig struct {
	BindHost           string             `json:"bind_host"`
	Port               int                `json:"port"`
	Realm              string             `json:"realm"`
	User               string             `json:"user"`
	IncomingUser       string             `json:"incoming_user,omitempty"`
	PasswordFile       string             `json:"password_file"`
	Accounts           []SIPAccountConfig `json:"accounts,omitempty"`
	LANCIDRs           []string           `json:"lan_cidrs"`
	RegistrationOnly   bool               `json:"registration_only,omitempty"`
	TailscaleOnly      bool               `json:"tailscale_only,omitempty"`
	RegisterMaxExpires int                `json:"register_max_expires,omitempty"`
	RTPPortMin         int                `json:"rtp_port_min,omitempty"`
	RTPPortMax         int                `json:"rtp_port_max,omitempty"`
}

type SIPAccountConfig struct {
	User         string `json:"user"`
	PasswordFile string `json:"password_file"`
}

type CallConfig struct {
	// AuthorizedNumber pins the only dialable destination for the process.
	// Empty means the open destination policy: any syntactically valid number
	// may be dialed, repeatedly, which is only appropriate on a trusted LAN
	// with digest-authenticated SIP clients. The broker keeps its own dial
	// authorization, so an empty value here never removes that boundary.
	AuthorizedNumber string `json:"authorized_number"`
	// MaxDurationSeconds bounds one answered call. 0 removes the gateway-side
	// limit; the broker still enforces its own hard call guard so a stuck
	// gateway cannot hold the line forever.
	MaxDurationSeconds         int `json:"max_duration_seconds"`
	MaxAttempts                int `json:"max_attempts"`
	RetryGapSeconds            int `json:"retry_gap_seconds"`
	IncomingRingTimeoutSeconds int `json:"incoming_ring_timeout_seconds"`
}

type BrokerConfig struct {
	Socket    string `json:"socket"`
	TimeoutMS int    `json:"timeout_ms"`
	AppFilter string `json:"app_filter"`
}

type DeviceConfig struct {
	SerialPath  string `json:"serial_path,omitempty"`
	Baud        int    `json:"baud,omitempty"`
	USBTopology string `json:"usb_topology,omitempty"`
}

func (c *Config) Unified() bool {
	return c.Mode == ModeMock || c.Mode == ModeSerial || c.Mode == ModeUSBFS
}

type AudioConfig struct {
	CaptureChannel         int    `json:"capture_channel"`
	ATDevice               string `json:"at_device"`
	PermitRuntimeRAMWrites bool   `json:"permit_runtime_ram_writes"`
}

// Validate checks policy and fills documented defaults. It does not inspect
// hardware or perform any I/O.
func (c *Config) Validate() error {
	switch c.Mode {
	case ModeEcho, ModeMockModem, ModeRealModem, ModeMock, ModeSerial, ModeUSBFS:
	default:
		return errors.New("mode must be echo, mock-modem, real-modem, mock, serial or usbfs; auto selection is disabled")
	}
	if c.SIP.Port <= 0 || c.SIP.Port > 65535 {
		return errors.New("sip.port must be a real UDP port")
	}
	ip := net.ParseIP(c.SIP.BindHost)
	if ip == nil {
		return errors.New("sip.bind_host must be a literal address")
	}
	if err := c.SIP.validateNetwork(ip); err != nil {
		return err
	}
	if c.SIP.RegisterMaxExpires == 0 {
		c.SIP.RegisterMaxExpires = 120
	}
	if c.SIP.RegisterMaxExpires < 60 || c.SIP.RegisterMaxExpires > 3600 {
		return errors.New("sip.register_max_expires must be between 60 and 3600 seconds")
	}
	minPort, maxPort := c.SIP.RTPPortMin, c.SIP.RTPPortMax
	if (minPort != 0 || maxPort != 0) && (minPort < 1024 || maxPort > 65535 || minPort >= maxPort || minPort%2 != 0 || maxPort%2 != 1 || maxPort-minPort > 1023) {
		return errors.New("SIP RTP range must contain up to 512 even/odd RTP/RTCP pairs in 1024–65535")
	}
	if minPort != 0 && c.SIP.Port >= minPort && c.SIP.Port <= maxPort {
		return errors.New("SIP port overlaps RTP range")
	}
	if c.SIP.Realm == "" || strings.ContainsAny(c.SIP.Realm, " \t\"\\\r\n") {
		return errors.New("a quote-free sip.realm is required")
	}
	accounts := make([]SIPAccountConfig, 0, len(c.SIP.Accounts)+1)
	if c.SIP.User != "" || c.SIP.PasswordFile != "" {
		accounts = append(accounts, SIPAccountConfig{User: c.SIP.User, PasswordFile: c.SIP.PasswordFile})
	}
	accounts = append(accounts, c.SIP.Accounts...)
	if len(accounts) == 0 || len(accounts) > 32 {
		return errors.New("configure between 1 and 32 SIP accounts")
	}
	seenUsers := make(map[string]struct{}, len(accounts))
	for _, account := range accounts {
		if !sipUserPattern.MatchString(account.User) || account.PasswordFile == "" {
			return errors.New("each SIP account needs a valid user and private password_file")
		}
		if _, exists := seenUsers[account.User]; exists {
			return fmt.Errorf("duplicate SIP account user %q", account.User)
		}
		seenUsers[account.User] = struct{}{}
	}
	if c.SIP.IncomingUser != "" {
		if !sipUserPattern.MatchString(c.SIP.IncomingUser) {
			return errors.New("sip.incoming_user must be a configured SIP account")
		}
		if _, ok := seenUsers[c.SIP.IncomingUser]; !ok {
			return errors.New("sip.incoming_user must be a configured SIP account")
		}
	}
	maxCallSeconds := 120
	maxSequenceSeconds := 1800
	if c.VoiceService.Enabled {
		maxCallSeconds = 1800
		maxSequenceSeconds = 1920
	}
	if c.Call.MaxDurationSeconds != 0 && (c.Call.MaxDurationSeconds < 15 || c.Call.MaxDurationSeconds > maxCallSeconds) {
		return fmt.Errorf("call.max_duration_seconds must be 0 (no gateway-side limit) or between 15 and %d", maxCallSeconds)
	}
	if c.Call.IncomingRingTimeoutSeconds == 0 {
		c.Call.IncomingRingTimeoutSeconds = 20
	}
	if c.Call.IncomingRingTimeoutSeconds < 5 || c.Call.IncomingRingTimeoutSeconds > 60 {
		return errors.New("call.incoming_ring_timeout_seconds must be between 5 and 60")
	}
	if c.Call.MaxAttempts == 0 {
		c.Call.MaxAttempts = 1
	}
	if c.Call.RetryGapSeconds == 0 {
		c.Call.RetryGapSeconds = 20
	}
	// A timeout is not evidence that the previous call was released. Never
	// enable automatic retries against a modem while cleanup is uncertain.
	if c.Call.MaxAttempts != 1 {
		return errors.New("automatic redial is disabled: prior call release cannot yet be verified")
	}
	if c.Call.RetryGapSeconds < 5 || c.Call.RetryGapSeconds > 120 {
		return errors.New("call.retry_gap_seconds must be between 5 and 120")
	}
	if c.Call.MaxAttempts*(c.Call.MaxDurationSeconds+c.Call.RetryGapSeconds) > maxSequenceSeconds && c.Call.MaxDurationSeconds != 0 {
		return errors.New("call sequence is too long: max_attempts times (max_duration_seconds plus retry_gap_seconds) exceeds limit")
	}
	if c.Call.AuthorizedNumber != "" && !numberPattern.MatchString(c.Call.AuthorizedNumber) {
		return errors.New("call.authorized_number is invalid")
	}
	if c.DatabasePath != "" || c.WebVerifierFile != "" {
		if !c.Unified() || !strings.HasPrefix(c.DatabasePath, "/") || (c.WebVerifierFile != "" && !strings.HasPrefix(c.WebVerifierFile, "/")) {
			return errors.New("SMS storage requires unified mode and absolute private paths")
		}
	}
	if (c.DatabaseMount == "") != (c.DatabaseDevice == "") {
		return errors.New("database_mount and database_device must be configured together")
	}
	if c.DatabaseMount != "" && (!strings.HasPrefix(c.DatabaseMount, "/") || !strings.HasPrefix(c.DatabaseDevice, "/dev/") || !strings.HasPrefix(c.DatabasePath, strings.TrimRight(c.DatabaseMount, "/")+"/")) {
		return errors.New("invalid database mount guard")
	}
	if c.DatabaseUUID != "" && (c.DatabaseMount == "" || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString(c.DatabaseUUID)) {
		return errors.New("database_uuid requires mount guard and canonical lowercase UUID")
	}
	if c.DatabaseWAL && c.DatabasePath == "" {
		return errors.New("database_wal requires database_path")
	}
	if c.HistoryProfile != "" && (!c.Unified() || c.DatabasePath == "" || c.WebVerifierFile == "" || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(c.HistoryProfile)) {
		return errors.New("history_profile requires unified mode, private database, verifier and 64 lowercase hex characters")
	}
	if c.SMSReceive && (c.Mode != ModeUSBFS || c.HistoryProfile == "" || c.DatabaseUUID == "" || c.WebVerifierFile == "") {
		return errors.New("sms_receive requires usbfs mode, history_profile, web_verifier_file and database_uuid")
	}
	if c.SMSWebPushContact != "" {
		address, err := mail.ParseAddress(c.SMSWebPushContact)
		if !c.SMSReceive || len(c.SMSWebPushContact) > 254 || err != nil || address.Name != "" || address.Address != c.SMSWebPushContact {
			return errors.New("sms_web_push_contact requires sms_receive and a plain contact email")
		}
	}
	if c.CallWebPush && (c.SMSWebPushContact == "" || !c.VoiceService.Enabled || c.SIP.RegistrationOnly) {
		return errors.New("call_web_push requires sms_web_push_contact and active voice_service")
	}
	if c.SMSAutoDeleteArchived && !c.SMSReceive {
		return errors.New("sms_auto_delete_archived requires sms_receive")
	}
	if c.SMSSend && ((c.Mode != ModeUSBFS && c.Mode != ModeMock) || c.DatabasePath == "" || c.WebVerifierFile == "" || (c.Mode == ModeUSBFS && c.DatabaseUUID == "")) {
		return errors.New("sms_send requires usbfs/mock mode, private database, web_verifier_file and database_uuid")
	}
	if c.CapabilityProbe && !c.Unified() {
		return errors.New("capability_probe requires unified mode")
	}
	if c.Unified() {
		hwVoice := c.VoiceWindow.Enabled || c.VoiceService.Enabled
		if c.VoiceWindow.Enabled && c.VoiceService.Enabled {
			return errors.New("voice_window and voice_service cannot both be enabled")
		}
		if c.Audio.ATDevice != "" || c.Broker.Socket != "" || c.Audio.PermitRuntimeRAMWrites != hwVoice {
			return errors.New("unified mode cannot configure diagnostic audio or an external broker outside voice_window or voice_service")
		}
		if err := c.validateVoiceWindow(); err != nil {
			return err
		}
		if err := c.validateVoiceService(); err != nil {
			return err
		}
		if c.Mode == ModeSerial && (!strings.HasPrefix(c.Device.SerialPath, "/dev/") || c.Device.USBTopology != "") {
			return errors.New("serial mode requires exactly one explicit /dev path")
		}
		if c.Mode != ModeSerial && (c.Device.SerialPath != "" || c.Device.Baud != 0) || c.Mode == ModeMock && c.Device.USBTopology != "" {
			return errors.New("device settings do not match selected transport")
		}
		if c.Mode == ModeMock && !ip.IsLoopback() {
			return errors.New("unified mock SIP must bind loopback")
		}
	} else if c.Mode != ModeEcho {
		if !strings.HasPrefix(c.Broker.Socket, "/") {
			return errors.New("broker.socket must be an absolute unix socket path")
		}
		// An empty call.authorized_number is the deliberate open destination
		// policy; the broker still gates every dial with its own authorization.
	}
	if c.Broker.TimeoutMS == 0 {
		c.Broker.TimeoutMS = 3000
	}
	if c.Broker.TimeoutMS < 250 || c.Broker.TimeoutMS > 10000 {
		return errors.New("broker.timeout_ms must be between 250 and 10000")
	}
	if c.Audio.CaptureChannel < 0 || c.Audio.CaptureChannel > 1 {
		return errors.New("audio.capture_channel must be 0 or 1; channel direction is not yet mapped")
	}
	if c.Mode == ModeRealModem {
		if !strings.HasPrefix(c.Audio.ATDevice, "/dev/") {
			return errors.New("audio.at_device must be a /dev path in real-modem mode")
		}
		if c.ExpectedFirmware == "" {
			return errors.New("expected_firmware is required in real-modem mode")
		}
	}
	if c.StatusListen != "" {
		host, port, err := net.SplitHostPort(c.StatusListen)
		if err != nil || port == "" {
			return errors.New("status_listen must be host:port")
		}
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return errors.New("status_listen must bind loopback; the status page is unauthenticated")
		}
	}
	return nil
}

// ValidNumber reports whether s is a dialable destination for the open
// destination policy. It mirrors the number pattern used for configuration.
func ValidNumber(s string) bool { return numberPattern.MatchString(s) }

// OpenDestinations reports whether the process accepts any dialable number.
func (c *Config) OpenDestinations() bool { return c.Call.AuthorizedNumber == "" }

// Load reads a private JSON file, rejects unknown/trailing data and validates
// policy before returning. It never opens or probes a modem.
func Load(path string) (*Config, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&0o077 != 0 {
		return nil, fmt.Errorf("config %s must not be group or world accessible", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	var c Config
	if err = dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err = dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("config has trailing data")
	}
	if c.StatusListen == "" {
		c.StatusListen = "127.0.0.1:8898"
	}
	if err = c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// ReadSecret reads the Digest secret only from a private file.
func ReadSecret(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&0o077 != 0 {
		return "", errors.New("secret file must not be group or world accessible")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(data))
	if len(secret) < 8 || len(secret) > 256 || strings.ContainsAny(secret, " \t\"") {
		return "", errors.New("secret must be 8-256 characters without spaces (digest prototype requirement)")
	}
	return secret, nil
}

func privateIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func (c *Config) validateVoiceWindow() error {
	w := &c.VoiceWindow
	if !w.Enabled {
		if *w != (VoiceWindowConfig{}) {
			return errors.New("voice_window settings require enabled")
		}
		return nil
	}
	if c.Mode != ModeUSBFS || c.SIP.RegistrationOnly || !c.Audio.PermitRuntimeRAMWrites {
		return errors.New("voice window needs usbfs mode, calls enabled and audio.permit_runtime_ram_writes")
	}
	if w.NotAfter <= 0 || !strings.HasPrefix(w.FenceDir, "/") || filepath.Clean(w.FenceDir) != w.FenceDir || c.DatabasePath == "" {
		return errors.New("voice window needs not_after, a clean absolute fence_dir and a private database")
	}
	if c.DatabaseMount == "" || c.DatabaseDevice == "" || c.DatabaseUUID == "" {
		return errors.New("voice window needs a UUID-verified database mount for the fence")
	}
	if c.Call.AuthorizedNumber == "" || c.Call.MaxDurationSeconds == 0 || c.Call.MaxAttempts > 1 {
		return errors.New("voice window needs a pinned number, a bounded call and one attempt")
	}
	if w.IncomingAnswers == 0 {
		w.IncomingAnswers = 1
	}
	if w.IncomingAnswers < 1 || w.IncomingAnswers > 2 {
		return errors.New("voice_window.incoming_answers must be 1 or 2")
	}
	return nil
}

func (c *Config) validateVoiceService() error {
	s := &c.VoiceService
	if !s.Enabled {
		if *s != (VoiceServiceConfig{}) {
			return errors.New("voice_service settings require enabled")
		}
		return nil
	}
	if c.Mode != ModeUSBFS || c.SIP.RegistrationOnly || !c.Audio.PermitRuntimeRAMWrites {
		return errors.New("voice_service needs usbfs mode, calls enabled and audio.permit_runtime_ram_writes")
	}
	if !strings.HasPrefix(s.FenceDir, "/") || filepath.Clean(s.FenceDir) != s.FenceDir || c.DatabasePath == "" {
		return errors.New("voice_service needs a clean absolute fence_dir and a private database")
	}
	if c.DatabaseMount == "" || c.DatabaseDevice == "" || c.DatabaseUUID == "" {
		return errors.New("voice_service needs a UUID-verified database mount for the fence")
	}
	if c.Call.MaxDurationSeconds < 15 || c.Call.MaxDurationSeconds > 1800 || c.Call.MaxAttempts > 1 {
		return errors.New("voice_service needs max_duration_seconds between 15 and 1800 and one attempt")
	}
	return nil
}
