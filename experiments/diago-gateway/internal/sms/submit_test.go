package sms

import (
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

func boolPointer(value bool) *bool { return &value }

func TestSubmitPDUPythonGoldenVectors(t *testing.T) {
	pdus, err := BuildSubmitPDUs(SubmitOptions{
		Number: "18883284695", Text: "test_pdu7", SMSC: "+8613800230500", RequestReport: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = "0891683108200305F001000D91688188234896F5000009F4F29C1E8193EB37"
	if len(pdus) != 1 || pdus[0] != want {
		t.Fatalf("submit PDU = %v, want %s", pdus, want)
	}

	pdus, err = BuildSubmitPDUs(SubmitOptions{Number: "13888888888", Text: "你好世界"})
	if err != nil {
		t.Fatal(err)
	}
	const wantUCS2 = "0021000D91683188888888F80008084F60597D4E16754C"
	if len(pdus) != 1 || pdus[0] != wantUCS2 {
		t.Fatalf("UCS-2 submit PDU = %v, want %s", pdus, wantUCS2)
	}
}

func TestSubmitPDUConcatenationStaysWithin140Octets(t *testing.T) {
	gsm, err := BuildSubmitPDUs(SubmitOptions{Number: "10010", Text: strings.Repeat("a", 300), RequestReport: boolPointer(false), ConcatRef: 7})
	if err != nil {
		t.Fatal(err)
	}
	if len(gsm) != 2 {
		t.Fatalf("GSM7 segments = %d, want 2", len(gsm))
	}
	for i, encoded := range gsm {
		pdu, err := hex.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		ud, first, err := submitUserData(pdu)
		if err != nil {
			t.Fatal(err)
		}
		if first&0x40 == 0 || first&0x20 != 0 || len(ud) > 140 {
			t.Fatalf("GSM7 part %d first=0x%02x user-data=%d", i+1, first, len(ud))
		}
		if !reflect.DeepEqual(ud[:6], []byte{5, 0, 3, 7, 2, byte(i + 1)}) {
			t.Fatalf("GSM7 UDH part %d = %x", i+1, ud[:6])
		}
	}

	ucs2, err := BuildSubmitPDUs(SubmitOptions{Number: "13888888888", Text: strings.Repeat("测", 200), RequestReport: boolPointer(false), ConcatRef: 0x1234})
	if err != nil {
		t.Fatal(err)
	}
	if len(ucs2) != 4 {
		t.Fatalf("UCS2 segments = %d, want 4 to honor 16-bit UDH/140-octet limit", len(ucs2))
	}
	for i, encoded := range ucs2 {
		pdu, err := hex.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		ud, first, err := submitUserData(pdu)
		if err != nil {
			t.Fatal(err)
		}
		if first&0x40 == 0 || first&0x20 != 0 || len(ud) > 140 {
			t.Fatalf("UCS2 part %d first=0x%02x user-data=%d", i+1, first, len(ud))
		}
		if !reflect.DeepEqual(ud[:7], []byte{6, 8, 4, 0x12, 0x34, 4, byte(i + 1)}) {
			t.Fatalf("UCS2 UDH part %d = %x", i+1, ud[:7])
		}
	}
}

func TestSplitMessagePreservesUnicodeAndGSMExtensionBoundaries(t *testing.T) {
	parts, err := SplitMessage(strings.Repeat("😀", 36), EncodingUCS2)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || parts[0] != strings.Repeat("😀", 33) || parts[1] != strings.Repeat("😀", 3) {
		t.Fatalf("UTF-16 split lengths = %v", []int{len([]rune(parts[0])), len([]rune(parts[1]))})
	}
	parts, err = SplitMessage(strings.Repeat("^", 81), EncodingGSM7)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || len(parts[0]) != 76 || len(parts[1]) != 5 {
		t.Fatalf("GSM extension split = %v", parts)
	}
	if _, err := SplitMessage("unsupported你好", EncodingGSM7); err == nil {
		t.Fatal("forced GSM7 accepted non-GSM characters")
	}
}

func TestBuildSubmitRejectsInvalidOptions(t *testing.T) {
	for _, options := range []SubmitOptions{
		{Number: "bad-number", Text: "hi"},
		{Number: "10010", Text: "hi", Encoding: "unknown"},
		{Number: "10010", Text: strings.Repeat("a", 161), Encoding: EncodingGSM7, ConcatRef: 256},
	} {
		if _, err := BuildSubmitPDUs(options); err == nil {
			t.Errorf("accepted invalid PDU options %+v", options)
		}
	}
}

func submitUserData(pdu []byte) (userData []byte, first byte, err error) {
	if len(pdu) < 5 {
		return nil, 0, errShortPDU
	}
	smscBytes := int(pdu[0])
	tpdu := 1 + smscBytes
	if tpdu+5 > len(pdu) {
		return nil, 0, errShortPDU
	}
	first = pdu[tpdu]
	digits := int(pdu[tpdu+2])
	addressBytes := 2 + (digits+1)/2
	pidIndex := tpdu + 2 + addressBytes
	dcsIndex := pidIndex + 1
	udlIndex := dcsIndex + 1
	if first&0x18 == 0x10 {
		udlIndex++
	}
	if udlIndex >= len(pdu) {
		return nil, 0, errShortPDU
	}
	udl := int(pdu[udlIndex])
	if first&0x03 == 1 && pdu[dcsIndex]&0x0C == 0 {
		udOctets := (udl*7 + 7) / 8
		if udlIndex+1+udOctets > len(pdu) {
			return nil, 0, errShortPDU
		}
		return pdu[udlIndex+1 : udlIndex+1+udOctets], first, nil
	}
	if udlIndex+1+udl > len(pdu) {
		return nil, 0, errShortPDU
	}
	return pdu[udlIndex+1 : udlIndex+1+udl], first, nil
}

var errShortPDU = &shortPDUError{}

type shortPDUError struct{}

func (*shortPDUError) Error() string { return "truncated SMS-SUBMIT PDU" }
