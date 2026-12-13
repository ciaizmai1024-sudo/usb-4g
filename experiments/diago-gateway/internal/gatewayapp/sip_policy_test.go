package gatewayapp

import (
	"testing"

	"example.com/usb4g/diago-gateway/internal/config"
)

func TestRegistrationOnlyOverridesCallOptIns(t *testing.T) {
	for _, mode := range []string{config.ModeUSBFS, config.ModeSerial, config.ModeMock, modeRealModem, modeEcho} {
		r := gatewayRuntime{cfg: &Config{Mode: mode, SIP: SIPConfig{RegistrationOnly: true}}, allowRealDial: true, allowRealIncoming: true, oneShotConfirmed: true}
		if r.dialAllowed() || r.incomingActionsAllowed() {
			t.Fatalf("%s allowed a call in registration-only mode", mode)
		}
	}
}
