package config

import (
	"strings"
	"testing"
)

const windowBase = `{"mode":"usbfs","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"usb4g","user":"u","password_file":"secret","lan_cidrs":["127.0.0.1/32"]},` +
	`"call":{"authorized_number":"10086","max_duration_seconds":60},"audio":{"capture_channel":0,"permit_runtime_ram_writes":true},` +
	`"device":{"usb_topology":"1-1"},"database_path":"/mnt/d/usb4g/g.db","web_verifier_file":"/mnt/d/v","database_mount":"/mnt/d","database_device":"/dev/d","database_uuid":"437e1303-d333-49d9-8411-df809103ea87",` +
	`"voice_window":{"enabled":true,"not_after":4102444800,"fence_dir":"/mnt/d/usb4g/fence"}}`

func loadWindow(t *testing.T, body string) (*Config, error) {
	t.Helper()
	return Load(writePrivate(t, "gateway.json", body, 0600))
}

func TestVoiceWindowAcceptsOnlyFullyBoundedConfiguration(t *testing.T) {
	c, err := loadWindow(t, windowBase)
	if err != nil {
		t.Fatal(err)
	}
	if c.VoiceWindow.IncomingAnswers != 1 {
		t.Fatal("answer budget should default to one")
	}
	bad := map[string]string{
		"open destination":     strings.Replace(windowBase, `"authorized_number":"10086"`, `"authorized_number":""`, 1),
		"unbounded call":       strings.Replace(windowBase, `"max_duration_seconds":60`, `"max_duration_seconds":0`, 1),
		"registration only":    strings.Replace(windowBase, `"port":5060`, `"port":5060,"registration_only":true`, 1),
		"no fence dir":         strings.Replace(windowBase, `"fence_dir":"/mnt/d/usb4g/fence"`, `"fence_dir":""`, 1),
		"relative fence":       strings.Replace(windowBase, `/mnt/d/usb4g/fence`, `fence`, 1),
		"no expiry":            strings.Replace(windowBase, `"not_after":4102444800`, `"not_after":0`, 1),
		"no uuid":              strings.Replace(windowBase, `"database_uuid":"437e1303-d333-49d9-8411-df809103ea87"`, `"database_uuid":""`, 1),
		"many answers":         strings.Replace(windowBase, `"enabled":true`, `"enabled":true,"incoming_answers":5`, 1),
		"serial transport":     strings.Replace(strings.Replace(windowBase, `"mode":"usbfs"`, `"mode":"serial"`, 1), `"usb_topology":"1-1"`, `"serial_path":"/dev/ttyUSB0"`, 1),
		"ram write w/o window": strings.Replace(windowBase, `"enabled":true`, `"enabled":false`, 1),
	}
	for name, body := range bad {
		if _, err := loadWindow(t, body); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestRAMWritesRejectedWithoutWindow(t *testing.T) {
	body := strings.Replace(strings.Replace(windowBase, `,"voice_window":{"enabled":true,"not_after":4102444800,"fence_dir":"/mnt/d/usb4g/fence"}`, ``, 1), `"authorized_number":"10086",`, ``, 1)
	if _, err := loadWindow(t, body); err == nil {
		t.Fatal("permit_runtime_ram_writes accepted outside a voice window")
	}
}

func TestVoiceServiceStandingControlledPolicy(t *testing.T) {
	serviceBase := `{"mode":"usbfs","sip":{"bind_host":"127.0.0.1","port":5060,"realm":"usb4g","user":"u","password_file":"secret","lan_cidrs":["127.0.0.1/32"]},` +
		`"call":{"authorized_number":"","max_duration_seconds":1800},"audio":{"capture_channel":0,"permit_runtime_ram_writes":true},` +
		`"device":{"usb_topology":"1-1"},"database_path":"/mnt/d/usb4g/g.db","web_verifier_file":"/mnt/d/v","database_mount":"/mnt/d","database_device":"/dev/d","database_uuid":"437e1303-d333-49d9-8411-df809103ea87",` +
		`"voice_service":{"enabled":true,"fence_dir":"/mnt/d/usb4g/fence"}}`
	c, err := loadWindow(t, serviceBase)
	if err != nil {
		t.Fatalf("standing voice_service config rejected: %v", err)
	}
	if !c.VoiceService.Enabled || !c.OpenDestinations() || c.Call.MaxDurationSeconds != 1800 {
		t.Fatalf("unexpected voice_service config: %#v", c)
	}
	bad := map[string]string{
		"unbounded duration": strings.Replace(serviceBase, `"max_duration_seconds":1800`, `"max_duration_seconds":0`, 1),
		"excessive duration": strings.Replace(serviceBase, `"max_duration_seconds":1800`, `"max_duration_seconds":1801`, 1),
		"no uuid":            strings.Replace(serviceBase, `"database_uuid":"437e1303-d333-49d9-8411-df809103ea87"`, `"database_uuid":""`, 1),
		"registration only":  strings.Replace(serviceBase, `"port":5060`, `"port":5060,"registration_only":true`, 1),
		"both modes":         strings.TrimSuffix(serviceBase, "}") + `,"voice_window":{"enabled":true,"not_after":4102444800,"fence_dir":"/mnt/d/usb4g/fence"}}`,
	}
	for name, body := range bad {
		if _, err := loadWindow(t, body); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
