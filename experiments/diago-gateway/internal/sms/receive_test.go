package sms

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

var testSCTSUTC = []byte{0x42, 0x10, 0x20, 0x30, 0x40, 0x50, 0x00}

func deliverPDU(t *testing.T, firstOctet byte, pid, dcs byte, udl int, userData []byte, includePID bool) []byte {
	t.Helper()
	address, err := EncodeTPAddress("+1234567890", "")
	if err != nil {
		t.Fatal(err)
	}
	pdu := []byte{0, firstOctet}
	pdu = append(pdu, address...)
	if includePID {
		pdu = append(pdu, pid)
	}
	pdu = append(pdu, dcs)
	pdu = append(pdu, testSCTSUTC...)
	pdu = append(pdu, byte(udl))
	return append(pdu, userData...)
}

func packStandardGSM7UDH(udh, septets []byte) []byte {
	bitCount := ((len(udh)*8+6)/7)*7 + len(septets)*7
	out := make([]byte, (bitCount+7)/8)
	position := 0
	put := func(value byte, width int) {
		for bit := 0; bit < width; bit++ {
			if value&(1<<bit) != 0 {
				out[(position+bit)/8] |= 1 << ((position + bit) % 8)
			}
		}
		position += width
	}
	for _, value := range udh {
		put(value, 8)
	}
	position = ((len(udh)*8 + 6) / 7) * 7
	for _, value := range septets {
		put(value, 7)
	}
	return out
}

func TestParsePythonSyntheticReceiveVectors(t *testing.T) {
	deliver, err := ParsePDU("00 40 0A 91 21 43 65 87 09 00 08 42 10 20 30 40 50 23 0E 05 00 03 30 02 01 63 A5 65 36 6D 4B 8B D5")
	if err != nil {
		t.Fatal(err)
	}
	if deliver.Type != PDUTypeDeliver || deliver.Sender != "+1234567890" || deliver.Text != "接收测试" ||
		deliver.Concatenation == nil || deliver.Concatenation.Reference != 0x30 || deliver.Timestamp.Format(time.RFC3339) != "2024-01-02T03:04:05+08:00" {
		t.Fatalf("Python synthetic DELIVER vector = %+v", deliver)
	}

	report, err := ParsePDU("00002A0A912143658709421020304050234210203040502325")
	if err != nil {
		t.Fatal(err)
	}
	if report.Type != PDUTypeStatusReport || report.MessageRef != 42 || report.Recipient != "+1234567890" ||
		report.StatusText != "busy" || len(report.Quirks) != 1 {
		t.Fatalf("Python synthetic STATUS-REPORT vector = %+v", report)
	}
}

func TestParsePDUDeliverUCS2AndSMSC(t *testing.T) {
	body, err := EncodeUCS2("你好")
	if err != nil {
		t.Fatal(err)
	}
	pdu := deliverPDU(t, 0, 0, 0x08, len(body), body, true)
	parsed, err := ParsePDU(hex.EncodeToString(pdu))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Type != PDUTypeDeliver || parsed.Sender != "+1234567890" || parsed.Text != "你好" ||
		parsed.Encoding != EncodingUCS2 || !parsed.HasPID || parsed.PID != 0 {
		t.Fatalf("parsed DELIVER = %+v", parsed)
	}
	if want := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC); !parsed.Timestamp.Equal(want) {
		t.Fatalf("timestamp = %s, want %s", parsed.Timestamp, want)
	}
}

func TestParsePDUDeliverGSM7(t *testing.T) {
	septets, ok := TextSeptets("hello^")
	if !ok {
		t.Fatal("test text is not GSM-7")
	}
	payload := PackSeptets(septets)
	pdu := deliverPDU(t, 0, 0, 0, len(septets), payload, true)
	parsed, err := ParsePDUBytes(pdu)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Encoding != EncodingGSM7 || parsed.Text != "hello^" || string(parsed.UserData) != string(septets) {
		t.Fatalf("parsed GSM7 = %+v", parsed)
	}
}

func TestParsePDUDeliverGSM7WithStandardUDH(t *testing.T) {
	udh, err := BuildConcatUDH(0x30, 2, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	septets, ok := TextSeptets("part")
	if !ok {
		t.Fatal("test text is not GSM-7")
	}
	headerSeptets := (len(udh)*8 + 6) / 7
	payload := packStandardGSM7UDH(udh, septets)
	pdu := deliverPDU(t, 0x40, 0, 0, headerSeptets+len(septets), payload, true)
	parsed, err := ParsePDUBytes(pdu)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "part" || parsed.Concatenation == nil || *parsed.Concatenation != (Concatenation{Reference: 0x30, Total: 2, Sequence: 1}) {
		t.Fatalf("parsed GSM7 UDH = %+v", parsed)
	}
}

func TestParsePDUDeliverUCS2UDHAndNoPIDLegacy(t *testing.T) {
	udh, err := BuildConcatUDH(9, 2, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	text, err := EncodeUCS2("末段")
	if err != nil {
		t.Fatal(err)
	}
	payload := append(append([]byte(nil), udh...), text...)
	pdu := deliverPDU(t, 0x40, 0, 0x08, len(payload), payload, true)
	parsed, err := ParsePDUBytes(pdu)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "末段" || parsed.UDHRaw[0] != byte(len(udh)-1) || parsed.Concatenation == nil || parsed.Concatenation.Sequence != 2 {
		t.Fatalf("parsed UCS2 UDH = %+v", parsed)
	}

	legacy := deliverPDU(t, 0, 0, 0x08, len(text), text, false)
	parsed, err = ParsePDUBytes(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "末段" || parsed.HasPID || len(parsed.Quirks) != 1 {
		t.Fatalf("legacy no-PID layout = %+v", parsed)
	}
}

func TestParsePDUStatusReportAndExtendedPI(t *testing.T) {
	address, err := EncodeTPAddress("+1234567890", "")
	if err != nil {
		t.Fatal(err)
	}
	// 2024-01-02 03:04:05 +08:00, represented in swapped semi-octets.
	timestamp := []byte{0x42, 0x10, 0x20, 0x30, 0x40, 0x50, 0x23}
	payload, err := EncodeUCS2("OK")
	if err != nil {
		t.Fatal(err)
	}
	pdu := []byte{0, 0x02, 42}
	pdu = append(pdu, address...)
	pdu = append(pdu, timestamp...)
	pdu = append(pdu, timestamp...)
	pdu = append(pdu, 0x00) // TP-ST: delivered
	pdu = append(pdu, 0x80, 0x07, 0x00, 0x08, byte(len(payload)))
	pdu = append(pdu, payload...)
	parsed, err := ParsePDUBytes(pdu)
	if err != nil {
		t.Fatal(err)
	}
	wantTime := time.Date(2024, 1, 2, 3, 4, 5, 0, time.FixedZone("", 8*60*60))
	if parsed.Type != PDUTypeStatusReport || parsed.Recipient != "+1234567890" || parsed.MessageRef != 42 ||
		parsed.Status != 0 || parsed.StatusText != "delivered" || parsed.Text != "OK" || !parsed.HasDischarge ||
		!parsed.Timestamp.Equal(wantTime) || !parsed.DischargeTime.Equal(wantTime) {
		t.Fatalf("parsed STATUS-REPORT = %+v", parsed)
	}
}

func TestParsePDUStatusReportLegacyMTIAndStatuses(t *testing.T) {
	address, err := EncodeTPAddress("10010", "")
	if err != nil {
		t.Fatal(err)
	}
	pdu := []byte{0, 0x00, 7}
	pdu = append(pdu, address...)
	pdu = append(pdu, testSCTSUTC...)
	pdu = append(pdu, testSCTSUTC...)
	pdu = append(pdu, 0x25)
	parsed, err := ParsePDUBytes(pdu)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Type != PDUTypeStatusReport || parsed.StatusText != "busy" || parsed.Recipient != "+10010" ||
		!strings.Contains(strings.Join(parsed.Quirks, ","), "status-report-with-deliver-MTI") {
		t.Fatalf("legacy STATUS-REPORT = %+v", parsed)
	}
}

func TestParsePDURejectsMalformedAndUnsupported(t *testing.T) {
	cases := map[string][]byte{
		"truncated address":       {0, 0, 10},
		"truncated timestamp":     {0, 0, 1, 0x91, 0x21, 0x43, 0x65, 0x87, 0x09, 0, 8},
		"reserved dcs":            deliverPDU(t, 0, 0, 0x0C, 0, nil, true),
		"short user data":         deliverPDU(t, 0, 0, 8, 4, []byte{0, 1}, true),
		"malformed ucs2":          deliverPDU(t, 0, 0, 8, 1, []byte{0}, true),
		"malformed gsm7 udh":      deliverPDU(t, 0x40, 0, 0, 2, []byte{0x05, 0}, true),
		"unsupported submit":      {0, 1, 0},
		"status report truncated": {0, 2, 1},
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParsePDUBytes(data); err == nil {
				t.Fatalf("accepted malformed PDU %X", data)
			}
		})
	}
	if _, err := ParsePDU("00GG"); err == nil {
		t.Fatal("accepted invalid hex")
	}
}

func FuzzParsePDUBytesNeverPanics(f *testing.F) {
	f.Add([]byte{0, 0})
	f.Add([]byte{0, 2, 1})
	f.Add([]byte{0, 0, 0x0a, 0x91, 0x21, 0x43, 0x65, 0x87, 0x09})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > maxReceivePDUBytes {
			t.Skip()
		}
		_, _ = ParsePDUBytes(data)
	})
}

func TestDecodeDataCodingGroupsAndTimestampTimezone(t *testing.T) {
	for dcs, want := range map[byte]Encoding{
		0x00: EncodingGSM7, 0x04: Encoding8Bit, 0x08: EncodingUCS2,
		0xC0: EncodingGSM7, 0xD0: EncodingGSM7, 0xE0: EncodingUCS2,
		0xF0: EncodingGSM7, 0xF4: Encoding8Bit,
	} {
		got, err := DecodeDataCoding(dcs)
		if err != nil || got != want {
			t.Errorf("DecodeDataCoding(%02X) = %q, %v; want %q", dcs, got, err, want)
		}
	}
	if _, err := DecodeDataCoding(0x20); err == nil {
		t.Fatal("accepted compressed DCS")
	}
	negative := append([]byte(nil), testSCTSUTC...)
	negative[6] = 0xA3 // 32 quarter-hours, negative.
	stamp, err := decodeServiceTimestamp(negative)
	if err != nil {
		t.Fatal(err)
	}
	_, offset := stamp.Zone()
	if offset != -8*60*60 {
		t.Fatalf("timezone offset = %d, want -08:00", offset)
	}
}
