// Package config owns strict gateway configuration loading and validation.
// It intentionally performs no device, network, or service side effects.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
)

const (
	ModeEcho      = "echo"
	ModeMockModem = "mock-modem"
	ModeRealModem = "real-modem"
)

var (
	numberPattern  = regexp.MustCompile(`^\+?[0-9]{3,15}$`)
	sipUserPattern = regexp.MustCompile(`^[A-Za-z0-9_.!~*'&=+$-]{1,64}$`)
)

// Config is the gateway's whole authority for a run. Unknown JSON keys are
// rejected so typos cannot silently select a different mode or policy.
type Config struct {
	Mode             string       `json:"mode"`
	SIP              SIPConfig    `json:"sip"`
	Call             CallConfig   `json:"call"`
	Broker           BrokerConfig `json:"broker"`
	Audio            AudioConfig  `json:"audio"`
	StatusListen     string       `json:"status_listen"`
	ExpectedFirmware string       `json:"expected_firmware"`
}

type SIPConfig struct {
	BindHost     string             `json:"bind_host"`
	Port         int                `json:"port"`
	Realm        string             `json:"realm"`
	User         string             `json:"user"`
	IncomingUser string             `json:"incoming_user,omitempty"`
	PasswordFile string             `json:"password_file"`
	Accounts     []SIPAccountConfig `json:"accounts,omitempty"`
	LANCIDRs     []string           `json:"lan_cidrs"`
}

type SIPAccountConfig struct {
	User         string `json:"user"`
	PasswordFile string `json:"password_file"`
}

type CallConfig struct {
	AuthorizedNumber           string `json:"authorized_number"`
	MaxDurationSeconds         int    `json:"max_duration_seconds"`
	MaxAttempts                int    `json:"max_attempts"`
	RetryGapSeconds            int    `json:"retry_gap_seconds"`
	IncomingRingTimeoutSeconds int    `json:"incoming_ring_timeout_seconds"`
}

type BrokerConfig struct {
	Socket    string `json:"socket"`
	TimeoutMS int    `json:"timeout_ms"`
	AppFilter string `json:"app_filter"`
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
	case ModeEcho, ModeMockModem, ModeRealModem:
	default:
		return fmt.Errorf("mode must be one of %s, %s, %s", ModeEcho, ModeMockModem, ModeRealModem)
	}
	if c.SIP.Port <= 0 || c.SIP.Port > 65535 {
		return errors.New("sip.port must be a real UDP port")
	}
	ip := net.ParseIP(c.SIP.BindHost)
	if ip == nil {
		return errors.New("sip.bind_host must be a literal address")
	}
	if !privateIP(ip) {
		return errors.New("sip.bind_host must be loopback or a private LAN address; this gateway is never public")
	}
	if len(c.SIP.LANCIDRs) == 0 {
		return errors.New("sip.lan_cidrs must list the trusted LAN networks")
	}
	for _, cidr := range c.SIP.LANCIDRs {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil || !privateIP(network.IP) {
			return fmt.Errorf("sip.lan_cidrs entry %q is not a private network", cidr)
		}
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
	if c.Call.MaxDurationSeconds < 15 || c.Call.MaxDurationSeconds > 120 {
		return errors.New("call.max_duration_seconds must be between 15 and 120")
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
	if c.Call.MaxAttempts*(c.Call.MaxDurationSeconds+c.Call.RetryGapSeconds) > 1800 {
		return errors.New("call sequence is too long: max_attempts times (max_duration_seconds plus retry_gap_seconds) must stay under 1800s")
	}
	if c.Call.AuthorizedNumber != "" && !numberPattern.MatchString(c.Call.AuthorizedNumber) {
		return errors.New("call.authorized_number is invalid")
	}
	if c.Mode != ModeEcho {
		if !strings.HasPrefix(c.Broker.Socket, "/") {
			return errors.New("broker.socket must be an absolute unix socket path")
		}
		if c.Call.AuthorizedNumber == "" {
			return errors.New("call.authorized_number is required when a cellular controller is used")
		}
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
