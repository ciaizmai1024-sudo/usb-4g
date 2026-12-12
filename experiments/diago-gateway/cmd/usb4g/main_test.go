package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestUnifiedHelpAndVersion(t *testing.T) {
	var output bytes.Buffer
	if err := run([]string{"help"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "gateway") || !strings.Contains(output.String(), "scan") || !strings.Contains(output.String(), "sms-pdu") {
		t.Fatalf("help output = %q", output.String())
	}
	output.Reset()
	if err := run([]string{"version"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(output.String(), "usb4g ") {
		t.Fatalf("version output = %q", output.String())
	}
}

func TestUnifiedOfflineSMSPDUCommand(t *testing.T) {
	var output bytes.Buffer
	if err := run([]string{"sms-pdu", "-number", "10010", "-text", "hi", "-request-report=false"}, &output); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Encoding string   `json:"encoding"`
		Segments []string `json:"segments"`
	}
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Encoding != "gsm7" || len(result.Segments) != 1 || result.Segments[0] == "" {
		t.Fatalf("offline SMS result = %+v", result)
	}
	output.Reset()
	if err := run([]string{"sms-pdu", "-number", "10010"}, &output); err == nil {
		t.Fatal("SMS-PDU command accepted missing text argument")
	}
}

func TestUnifiedRejectsUnknownCommandsAndExtraScanArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"scan", "--write"}} {
		if err := run(args, &bytes.Buffer{}); err == nil {
			t.Errorf("accepted arguments %q", args)
		}
	}
}

func TestUnifiedScanEmitsReadOnlyJSONInventory(t *testing.T) {
	var output bytes.Buffer
	if err := run([]string{"scan"}, &output); err != nil {
		t.Skipf("sysfs scan unavailable in this environment: %v", err)
	}
	var inventory []map[string]any
	if err := json.Unmarshal(output.Bytes(), &inventory); err != nil {
		t.Fatalf("scan output is not JSON: %v", err)
	}
}

func TestReleaseVersion(t *testing.T) {
	before := releaseVersion
	t.Cleanup(func() { releaseVersion = before })
	releaseVersion = "v1.2.3-beta.4"
	var out bytes.Buffer
	if err := run([]string{"version"}, &out); err != nil || out.String() != "usb4g v1.2.3-beta.4\n" {
		t.Fatalf("version output %q, error %v", out.String(), err)
	}
}
