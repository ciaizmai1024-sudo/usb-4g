package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validEcho = `{"mode":"echo","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"usb4g-lan","user":"iphone","password_file":"secret","lan_cidrs":["127.0.0.1/32"]},"call":{"max_duration_seconds":15},"audio":{"capture_channel":0}}`

func writePrivate(t *testing.T, name, contents string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadStrictDefaultsAndNoHardwareAccess(t *testing.T) {
	path := writePrivate(t, "gateway.json", validEcho, 0600)
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.StatusListen != "127.0.0.1:8898" || got.Call.MaxAttempts != 1 || got.Call.RetryGapSeconds != 20 || got.Call.IncomingRingTimeoutSeconds != 20 || got.Broker.TimeoutMS != 3000 {
		t.Fatalf("defaults not applied: %#v", got)
	}
}

func TestLoadRejectsUnknownKeysTrailingDataAndUnsafePermissions(t *testing.T) {
	cases := []struct{ name, body string }{
		{"unknown", strings.TrimSuffix(validEcho, "}") + `,"typo":true}`},
		{"trailing", validEcho + ` {}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(writePrivate(t, "gateway.json", tc.body, 0600)); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	if _, err := Load(writePrivate(t, "world-readable.json", validEcho, 0644)); err == nil {
		t.Fatal("group/world-readable config accepted")
	}
}

func TestValidateRejectsPublicSIPBindAndAutomaticRedial(t *testing.T) {
	c, err := Load(writePrivate(t, "gateway.json", validEcho, 0600))
	if err != nil {
		t.Fatal(err)
	}
	c.SIP.BindHost = "8.8.8.8"
	if err := c.Validate(); err == nil {
		t.Fatal("public SIP bind accepted")
	}
	c.SIP.BindHost = "127.0.0.1"
	c.SIP.IncomingUser = "unconfigured"
	if err := c.Validate(); err == nil {
		t.Fatal("unconfigured incoming account accepted")
	}
	c.SIP.IncomingUser = ""
	c.Call.IncomingRingTimeoutSeconds = 61
	if err := c.Validate(); err == nil {
		t.Fatal("out-of-range incoming ring timeout accepted")
	}
	c.Call.IncomingRingTimeoutSeconds = 20
	c.Call.MaxAttempts = 2
	if err := c.Validate(); err == nil {
		t.Fatal("automatic redial accepted")
	}
}

func TestReadSecretRequiresPrivatePermissionsAndValidContent(t *testing.T) {
	if _, err := ReadSecret(writePrivate(t, "secret", "long-secret-value\n", 0644)); err == nil {
		t.Fatal("world-readable secret accepted")
	}
	if got, err := ReadSecret(writePrivate(t, "private-secret", "long-secret-value\n", 0600)); err != nil || got != "long-secret-value" {
		t.Fatalf("ReadSecret() = %q, %v", got, err)
	}
}
