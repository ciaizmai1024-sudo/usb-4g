package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"example.com/usb4g/diago-gateway/internal/sms"
)

func TestUnifiedHelpAndVersion(t *testing.T) {
	var output bytes.Buffer
	if err := run([]string{"help"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "gateway") || !strings.Contains(output.String(), "data") || !strings.Contains(output.String(), "sms") || !strings.Contains(output.String(), "scan") || !strings.Contains(output.String(), "sms-pdu") || !strings.Contains(output.String(), "sms-decode") {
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

func TestDataHelpDocumentsActionsWithoutOpeningHardware(t *testing.T) {
	var output bytes.Buffer
	if err := run([]string{"data", "--help"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "connect") || !strings.Contains(output.String(), "DHCP") {
		t.Fatalf("data help = %q", output.String())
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

func TestOfflineSMSDecodeCommand(t *testing.T) {
	address, err := sms.EncodeTPAddress("+1234567890", "")
	if err != nil {
		t.Fatal(err)
	}
	body, err := sms.EncodeUCS2("收到")
	if err != nil {
		t.Fatal(err)
	}
	pdu := []byte{0, 0}
	pdu = append(pdu, address...)
	pdu = append(pdu, 0, 8, 0x42, 0x10, 0x20, 0x30, 0x40, 0x50, 0, byte(len(body)))
	pdu = append(pdu, body...)
	var output bytes.Buffer
	if err := run([]string{"sms-decode", "-pdu", hex.EncodeToString(pdu)}, &output); err != nil {
		t.Fatal(err)
	}
	var deliver struct {
		Type     string `json:"type"`
		Sender   string `json:"sender"`
		Encoding string `json:"encoding"`
		Text     string `json:"text"`
	}
	if err := json.Unmarshal(output.Bytes(), &deliver); err != nil {
		t.Fatal(err)
	}
	if deliver.Type != "deliver" || deliver.Sender != "+1234567890" || deliver.Encoding != "ucs2" || deliver.Text != "收到" {
		t.Fatalf("decoded DELIVER = %+v", deliver)
	}

	output.Reset()
	status := []byte{0, 2, 7}
	status = append(status, address...)
	timestamp := []byte{0x42, 0x10, 0x20, 0x30, 0x40, 0x50, 0}
	status = append(status, timestamp...)
	status = append(status, timestamp...)
	status = append(status, 0x25)
	if err := run([]string{"sms-decode", "-pdu", hex.EncodeToString(status)}, &output); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Type       string `json:"type"`
		StatusText string `json:"status_text"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Type != "status_report" || report.StatusText != "busy" {
		t.Fatalf("decoded STATUS-REPORT = %+v", report)
	}
}

func TestUnifiedRejectsUnknownCommandsAndExtraScanArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"scan", "--write"}, {"data"}, {"data", "bogus"}, {"data", "connect"}, {"sms"}, {"sms", "send"}, {"sms", "list"}, {"sms", "list", "-device", "/missing"}, {"sms-decode"}} {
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
