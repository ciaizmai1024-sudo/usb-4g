package sms

import (
	"context"
	"encoding/hex"
	"reflect"
	"strconv"
	"testing"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

type smsATStep struct {
	command  string
	request  *atcore.Request
	response atcore.Response
	err      error
}

type fakeSMSAT struct {
	t         *testing.T
	steps     []smsATStep
	index     int
	available bool
}

func (f *fakeSMSAT) Exchange(_ context.Context, command string) (atcore.Response, error) {
	f.t.Helper()
	if f.index >= len(f.steps) {
		f.t.Fatalf("unexpected AT command %q", command)
	}
	step := f.steps[f.index]
	f.index++
	if step.command != command || step.request != nil {
		f.t.Fatalf("AT command %q, expected step %+v", command, step)
	}
	return step.response, step.err
}

func (f *fakeSMSAT) Execute(_ context.Context, request atcore.Request) (atcore.Response, error) {
	f.t.Helper()
	if f.index >= len(f.steps) {
		f.t.Fatalf("unexpected AT execute %+v", request)
	}
	step := f.steps[f.index]
	f.index++
	if step.request == nil || step.request.Command != request.Command ||
		step.request.ExpectPrompt != request.ExpectPrompt || step.request.SendCtrlZ != request.SendCtrlZ ||
		!reflect.DeepEqual(step.request.PromptData, request.PromptData) {
		f.t.Fatalf("AT execute = %+v, expected %+v", request, step.request)
	}
	return step.response, step.err
}

func (f *fakeSMSAT) Available() bool { return f.available }

func (f *fakeSMSAT) assertDone() {
	f.t.Helper()
	if f.index != len(f.steps) {
		f.t.Fatalf("used %d of %d scripted AT operations", f.index, len(f.steps))
	}
}

func TestATModemSendRestoresTextModeAndDoesNotRetry(t *testing.T) {
	noReport := false
	pdus, err := BuildSubmitPDUs(SubmitOptions{Number: "13900000000", Text: "Go短信测试", SMSC: "+8613800000500", RequestReport: &noReport})
	if err != nil || len(pdus) != 1 {
		t.Fatalf("build test PDU = %v, %v", pdus, err)
	}
	raw, err := hex.DecodeString(pdus[0])
	if err != nil {
		t.Fatal(err)
	}
	tpduLength := len(raw) - (int(raw[0]) + 1)
	at := &fakeSMSAT{t: t, available: true, steps: []smsATStep{
		{command: "AT+CSCA?", response: atcore.Response{Final: "OK", Lines: []string{`+CSCA: "+8613800000500",145`}}},
		{command: "AT+CMGF?", response: atcore.Response{Final: "OK", Lines: []string{"+CMGF: 1"}}},
		{command: "AT+CMGF=0", response: atcore.Response{Final: "OK"}},
		{request: &atcore.Request{Command: "AT+CMGS=" + itoa(tpduLength), ExpectPrompt: true, PromptData: []byte(pdus[0]), SendCtrlZ: true}, response: atcore.Response{Final: "OK", PromptSent: true, Lines: []string{"+CMGS: 17"}}},
		{command: "AT+CMGF=1", response: atcore.Response{Final: "OK"}},
	}}
	modem, err := NewATModem(at)
	if err != nil {
		t.Fatal(err)
	}
	result, err := modem.Send(context.Background(), SendOptions{Number: "13900000000", Text: "Go短信测试"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Parts != 1 || result.AcceptedParts != 1 || !reflect.DeepEqual(result.MessageReferences, []int{17}) || result.ModeRestoreWarning != "" {
		t.Fatalf("send result = %+v", result)
	}
	at.assertDone()
}

func TestATModemListStoredIsReadOnlyAndRestoresMode(t *testing.T) {
	at := &fakeSMSAT{t: t, available: true, steps: []smsATStep{
		{command: "AT+CMGF?", response: atcore.Response{Final: "OK", Lines: []string{"+CMGF: 1"}}},
		{command: "AT+CMGF=0", response: atcore.Response{Final: "OK"}},
		{command: "AT+CMGL=4", response: atcore.Response{Final: "OK", Lines: []string{
			"+CMGL: 3,0,,28", "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5",
			"+CMGL: 4,1,,24", "00002A0A912143658709421020304050234210203040502325",
		}}},
		{command: "AT+CMGF=1", response: atcore.Response{Final: "OK"}},
	}}
	modem, err := NewATModem(at)
	if err != nil {
		t.Fatal(err)
	}
	result, err := modem.ListStored(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Messages) != 2 || result.Messages[0].Index != 3 || result.Messages[0].Parsed.Text != "接收测试" ||
		result.Messages[1].Parsed.Type != PDUTypeStatusReport || result.Messages[1].Parsed.StatusText != "busy" {
		t.Fatalf("stored messages = %+v", result.Messages)
	}
	at.assertDone() // Script contains no CMGD operation.
}

func TestATModemSendReportsUncertainPartWithoutRetry(t *testing.T) {
	noReport := false
	pdus, err := BuildSubmitPDUs(SubmitOptions{Number: "10010", Text: "one test", RequestReport: &noReport})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := hex.DecodeString(pdus[0])
	at := &fakeSMSAT{t: t, available: true, steps: []smsATStep{
		{command: "AT+CSCA?", response: atcore.Response{Final: "ERROR"}},
		{command: "AT+CMGF?", response: atcore.Response{Final: "OK", Lines: []string{"+CMGF: 0"}}},
		{request: &atcore.Request{Command: "AT+CMGS=" + itoa(len(raw)-1), ExpectPrompt: true, PromptData: []byte(pdus[0]), SendCtrlZ: true}, response: atcore.Response{Final: "+CMS ERROR: 500", PromptSent: true}},
	}}
	modem, _ := NewATModem(at)
	result, err := modem.Send(context.Background(), SendOptions{Number: "10010", Text: "one test"})
	if err == nil || result.AcceptedParts != 0 {
		t.Fatalf("failed send result=%+v err=%v", result, err)
	}
	at.assertDone()
}

func TestATModemSendRejectsFinalBeforePrompt(t *testing.T) {
	noReport := false
	pdus, err := BuildSubmitPDUs(SubmitOptions{Number: "10010", Text: "one test", RequestReport: &noReport})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := hex.DecodeString(pdus[0])
	at := &fakeSMSAT{t: t, available: true, steps: []smsATStep{
		{command: "AT+CSCA?", response: atcore.Response{Final: "ERROR"}},
		{command: "AT+CMGF?", response: atcore.Response{Final: "OK", Lines: []string{"+CMGF: 0"}}},
		{request: &atcore.Request{Command: "AT+CMGS=" + itoa(len(raw)-1), ExpectPrompt: true, PromptData: []byte(pdus[0]), SendCtrlZ: true}, response: atcore.Response{Final: "OK"}},
	}}
	modem, _ := NewATModem(at)
	result, err := modem.Send(context.Background(), SendOptions{Number: "10010", Text: "one test"})
	if err == nil || result.AcceptedParts != 0 {
		t.Fatalf("pre-prompt final result=%+v err=%v", result, err)
	}
	at.assertDone()
}

func TestATModemModeRestoreFailureDoesNotEraseAcceptedResult(t *testing.T) {
	noReport := false
	pdus, err := BuildSubmitPDUs(SubmitOptions{Number: "10010", Text: "one test", RequestReport: &noReport})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := hex.DecodeString(pdus[0])
	at := &fakeSMSAT{t: t, available: true, steps: []smsATStep{
		{command: "AT+CSCA?", response: atcore.Response{Final: "ERROR"}},
		{command: "AT+CMGF?", response: atcore.Response{Final: "OK", Lines: []string{"+CMGF: 1"}}},
		{command: "AT+CMGF=0", response: atcore.Response{Final: "OK"}},
		{request: &atcore.Request{Command: "AT+CMGS=" + itoa(len(raw)-1), ExpectPrompt: true, PromptData: []byte(pdus[0]), SendCtrlZ: true}, response: atcore.Response{Final: "OK", PromptSent: true, Lines: []string{"+CMGS: 9"}}},
		{command: "AT+CMGF=1", response: atcore.Response{Final: "ERROR"}},
	}}
	modem, _ := NewATModem(at)
	result, err := modem.Send(context.Background(), SendOptions{Number: "10010", Text: "one test"})
	if err != nil || result.AcceptedParts != 1 || result.ModeRestoreWarning == "" {
		t.Fatalf("accepted send result=%+v err=%v", result, err)
	}
	at.assertDone()
}

func TestParseStoredPDUListRejectsMalformedRecords(t *testing.T) {
	for _, lines := range [][]string{
		{"+CMGL: 1,0,,20"},
		{"+CMGL: 1,5,,20", "0000"},
		{"+CMGL: 1,0,,20", "not-a-pdu-0000000000"},
	} {
		if _, err := parseStoredPDUList(lines); err == nil {
			t.Errorf("accepted malformed CMGL response %q", lines)
		}
	}
	if _, err := NewATModem(nil); err == nil {
		t.Fatal("accepted nil AT engine")
	}
}

func itoa(value int) string { return strconv.Itoa(value) }
