package gatewayapp

import appconfig "example.com/usb4g/diago-gateway/internal/config"

type Config = appconfig.Config
type SIPConfig = appconfig.SIPConfig
type SIPAccountConfig = appconfig.SIPAccountConfig
type CallConfig = appconfig.CallConfig
type BrokerConfig = appconfig.BrokerConfig
type AudioConfig = appconfig.AudioConfig

const (
	modeEcho      = appconfig.ModeEcho
	modeMockModem = appconfig.ModeMockModem
	modeRealModem = appconfig.ModeRealModem
)

func loadConfig(path string) (*Config, error) { return appconfig.Load(path) }
func readSecret(path string) (string, error)  { return appconfig.ReadSecret(path) }

// validDialNumber mirrors the destination pattern enforced by configuration and
// the cellular policy.
func validDialNumber(number string) bool { return appconfig.ValidNumber(number) }
