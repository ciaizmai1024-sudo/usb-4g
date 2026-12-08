package config

import (
	"strings"
	"testing"
)

func TestMultipleSIPAccountsValidate(t *testing.T) {
	body := strings.Replace(validEcho, `"user":"iphone","password_file":"secret",`, `"accounts":[{"user":"iphone","password_file":"iphone.secret"},{"user":"desk","password_file":"desk.secret"}],`, 1)
	cfg, err := Load(writePrivate(t, "accounts.json", body, 0600))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SIP.Accounts) != 2 || cfg.SIP.Accounts[1].User != "desk" {
		t.Fatalf("SIP accounts not loaded: %#v", cfg.SIP.Accounts)
	}
}

func TestSIPAccountConfigRejectsDuplicatesAndIncompleteEntries(t *testing.T) {
	cases := []SIPConfig{
		{BindHost: "127.0.0.1", Port: 5060, Realm: "lan", LANCIDRs: []string{"127.0.0.1/32"}, Accounts: []SIPAccountConfig{
			{User: "alice", PasswordFile: "a"}, {User: "alice", PasswordFile: "b"},
		}},
		{BindHost: "127.0.0.1", Port: 5060, Realm: "lan", LANCIDRs: []string{"127.0.0.1/32"}, Accounts: []SIPAccountConfig{{User: "bad user", PasswordFile: "a"}}},
		{BindHost: "127.0.0.1", Port: 5060, Realm: "lan", LANCIDRs: []string{"127.0.0.1/32"}, Accounts: []SIPAccountConfig{{User: "alice"}}},
	}
	for i, sipConfig := range cases {
		cfg := &Config{Mode: ModeEcho, SIP: sipConfig, Call: CallConfig{MaxDurationSeconds: 15}, Audio: AudioConfig{CaptureChannel: 0}}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
}
