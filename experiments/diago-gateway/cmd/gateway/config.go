package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
)

// Config is the gateway's whole authority for a run. It is parsed strictly: an
// unknown key is an error so a typo cannot silently select a different mode.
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
	BindHost     string   `json:"bind_host"`
	Port         int      `json:"port"`
	Realm        string   `json:"realm"`
	User         string   `json:"user"`
	PasswordFile string   `json:"password_file"`
	LANCIDRs     []string `json:"lan_cidrs"`
}
type CallConfig struct {
	AuthorizedNumber   string `json:"authorized_number"`
	MaxDurationSeconds int    `json:"max_duration_seconds"`
	// MaxAttempts re-dials the same authorized destination while every attempt
	// ends unanswered. It is never applied to an uncertain outcome.
	MaxAttempts     int `json:"max_attempts"`
	RetryGapSeconds int `json:"retry_gap_seconds"`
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

var numberPattern = regexp.MustCompile(`^\+?[0-9]{3,15}$`)

const (
	modeEcho      = "echo"
	modeMockModem = "mock-modem"
	modeRealModem = "real-modem"
)

func (c *Config) validate() error {
	switch c.Mode {
	case modeEcho, modeMockModem, modeRealModem:
	default:
		return fmt.Errorf("mode must be one of %s, %s, %s", modeEcho, modeMockModem, modeRealModem)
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
	if c.SIP.User == "" || c.SIP.Realm == "" || strings.ContainsAny(c.SIP.Realm, " \t\"") {
		return errors.New("sip.user and a quote-free sip.realm are required")
	}
	if c.SIP.PasswordFile == "" {
		return errors.New("sip.password_file is required; the secret is never stored in this file")
	}
	if c.Call.MaxDurationSeconds < 15 || c.Call.MaxDurationSeconds > 120 {
		return errors.New("call.max_duration_seconds must be between 15 and 120")
	}
	if c.Call.MaxAttempts == 0 {
		c.Call.MaxAttempts = 1
	}
	if c.Call.RetryGapSeconds == 0 {
		c.Call.RetryGapSeconds = 20
	}
	// The broker enforces a single dial per process. More importantly, a
	// timeout is not evidence that the prior call was unanswered and released.
	// Never enable the experimental retry path against any modem.
	if c.Call.MaxAttempts != 1 {
		return errors.New("automatic redial is disabled: prior call release cannot yet be verified")
	}
	if c.Call.RetryGapSeconds < 5 || c.Call.RetryGapSeconds > 120 {
		return errors.New("call.retry_gap_seconds must be between 5 and 120")
	}
	// A SIP dialog is held for the whole retry sequence, so keep the total
	// bounded even when both knobs are at their maximum.
	if c.Call.MaxAttempts*(c.Call.MaxDurationSeconds+c.Call.RetryGapSeconds) > 1800 {
		return errors.New("call sequence is too long: max_attempts times (max_duration_seconds plus retry_gap_seconds) must stay under 1800s")
	}
	if c.Call.AuthorizedNumber != "" && !numberPattern.MatchString(c.Call.AuthorizedNumber) {
		return errors.New("call.authorized_number is invalid")
	}
	if c.Mode != modeEcho {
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
	if c.Mode == modeRealModem {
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

func privateIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func loadConfig(path string) (*Config, error) {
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
	if err = dec.Decode(new(any)); err != nil && err.Error() != "EOF" {
		return nil, errors.New("config has trailing data")
	}
	if c.StatusListen == "" {
		c.StatusListen = "127.0.0.1:8898"
	}
	if err = c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// readSecret keeps the digest password out of the config file and the logs.
func readSecret(path string) (string, error) {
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
	if len(secret) < 20 || len(secret) > 256 || strings.ContainsAny(secret, " \t\"") {
		return "", errors.New("secret must be 20-256 characters without spaces (digest prototype requirement)")
	}
	return secret, nil
}
