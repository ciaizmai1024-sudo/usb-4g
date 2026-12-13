package config

import (
	"encoding/json"
	"testing"
)

func TestSIPRegistrationProfileValidation(t *testing.T) {
	for _, tc := range []struct {
		name, host, cidr  string
		tail              bool
		min, max, expires int
		valid             bool
	}{
		{"lan", "172.22.22.1", "172.22.22.0/24", false, 20000, 20031, 300, true},
		{"tailnet", "100.98.1.1", "100.98.1.2/32", true, 20000, 20031, 300, true},
		{"tailnet must opt in", "100.98.1.1", "100.98.1.2/32", false, 0, 0, 0, false},
		{"tailnet cannot use WAN", "172.22.22.1", "100.64.0.0/10", true, 0, 0, 0, false},
		{"reject overbroad tailnet range", "100.98.1.1", "100.64.0.0/9", true, 0, 0, 0, false},
		{"reject overbroad LAN", "172.22.22.1", "172.16.0.0/11", false, 0, 0, 0, false},
		{"reject odd RTP", "172.22.22.1", "172.22.22.0/24", false, 20001, 20031, 0, false},
		{"reject SIP overlap", "172.22.22.1", "172.22.22.0/24", false, 5060, 5061, 0, false},
		{"reject expiration", "172.22.22.1", "172.22.22.0/24", false, 0, 0, 15, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg Config
			if err := json.Unmarshal([]byte(validEcho), &cfg); err != nil {
				t.Fatal(err)
			}
			cfg.SIP.BindHost = tc.host
			cfg.SIP.Port = 5060
			cfg.SIP.LANCIDRs = []string{tc.cidr}
			cfg.SIP.TailscaleOnly = tc.tail
			cfg.SIP.RTPPortMin = tc.min
			cfg.SIP.RTPPortMax = tc.max
			cfg.SIP.RegisterMaxExpires = tc.expires
			cfg.SIP.RegistrationOnly = true
			if err := cfg.Validate(); (err == nil) != tc.valid {
				t.Fatalf("validation=%v", err)
			}
		})
	}
}
