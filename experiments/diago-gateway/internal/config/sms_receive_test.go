package config

import (
	"regexp"
	"strings"
	"testing"
)

func TestSMSReceiveRequiresExplicitGuards(t *testing.T) {
	original, err := loadWindow(t, windowBase)
	if err != nil || original.SMSReceive {
		t.Fatal("receive not disabled by default", err)
	}
	enabled := strings.TrimSuffix(windowBase, "}") + `,"sms_receive":true,"history_profile":"` + strings.Repeat("a", 64) + `"}`
	if _, err := loadWindow(t, enabled); err == nil {
		t.Fatal("experimental reception enabled before safety acceptance")
	}
	bad := map[string]string{
		"no profile": strings.Replace(enabled, strings.Repeat("a", 64), "", 1),
		"no uuid":    regexp.MustCompile(`"database_uuid":"[^"]+"`).ReplaceAllString(enabled, `"database_uuid":""`),
		"wrong mode": strings.Replace(strings.Replace(enabled, `"mode":"usbfs"`, `"mode":"serial"`, 1), `"usb_topology":"1-1"`, `"serial_path":"/dev/ttyUSB0"`, 1),
	}
	for name, body := range bad {
		if _, err := loadWindow(t, body); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
