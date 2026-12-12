package sms

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PDUType identifies the two mobile-terminated PDU types handled by the
// receive parser. SMS-SUBMIT remains an outgoing PDU and is not accepted here.
type PDUType string

const (
	PDUTypeDeliver      PDUType = "deliver"
	PDUTypeStatusReport PDUType = "status_report"
	maxReceivePDUBytes          = 2048
)

// ReceivedPDU is a decoded SMS-DELIVER or SMS-STATUS-REPORT. UserData contains
// GSM septets for GSM-7 messages and payload octets for UCS-2/8-bit messages;
// it excludes UDH. Text is populated only when the alphabet has a text decoder.
type ReceivedPDU struct {
	Raw                    string
	Type                   PDUType
	FirstOctet             byte
	SMSC                   string
	Sender                 string
	Recipient              string
	MessageRef             byte
	HasMessageRef          bool
	PID                    byte
	HasPID                 bool
	DCS                    byte
	HasDCS                 bool
	Encoding               Encoding
	Timestamp              time.Time
	DischargeTime          time.Time
	HasDischarge           bool
	Status                 byte
	HasStatus              bool
	StatusText             string
	UDL                    int
	HasUDL                 bool
	UDHI                   bool
	StatusReportIndication bool
	UserData               []byte
	Text                   string
	UDHRaw                 []byte
	UDH                    []InformationElement
	Concatenation          *Concatenation
	Quirks                 []string
}

// ParsePDU parses a hex PDU including its length-prefixed TP-SCA field.
// Whitespace is allowed between hex octets.
func ParsePDU(pduHex string) (ReceivedPDU, error) {
	clean := strings.Join(strings.Fields(pduHex), "")
	if clean == "" {
		return ReceivedPDU{}, errors.New("empty SMS PDU")
	}
	if len(clean) > maxReceivePDUBytes*2 {
		return ReceivedPDU{}, errors.New("SMS PDU exceeds parser size limit")
	}
	data, err := hex.DecodeString(clean)
	if err != nil {
		return ReceivedPDU{}, fmt.Errorf("invalid SMS PDU hex: %w", err)
	}
	return ParsePDUBytes(data)
}

// ParsePDUBytes parses SMS-DELIVER and SMS-STATUS-REPORT TPDU structures.
// It fails closed on truncated fields, unsupported alphabets and inconsistent
// TP-UDL rather than returning partially decoded text as verified content.
func ParsePDUBytes(data []byte) (ReceivedPDU, error) {
	if len(data) < 2 {
		return ReceivedPDU{}, errors.New("SMS PDU is too short")
	}
	if len(data) > maxReceivePDUBytes {
		return ReceivedPDU{}, errors.New("SMS PDU exceeds parser size limit")
	}
	smsc, consumed, err := DecodeSMSCField(data)
	if err != nil {
		return ReceivedPDU{}, fmt.Errorf("decode SMSC: %w", err)
	}
	if consumed >= len(data) {
		return ReceivedPDU{}, errors.New("SMS PDU has no TPDU")
	}
	first := data[consumed]
	base := ReceivedPDU{
		Raw:        strings.ToUpper(hex.EncodeToString(data)),
		FirstOctet: first,
		SMSC:       smsc.Number,
	}
	switch first & 0x03 {
	case 0x00:
		parsed, deliverErr := parseDeliver(data, consumed, base)
		if deliverErr == nil {
			return parsed, nil
		}
		// Some modem firmware reports MTI=00 for a status report. Only accept
		// this non-standard form if its complete structure is self-consistent.
		if report, reportErr := parseStatusReport(data, consumed, base); reportErr == nil {
			report.Quirks = append(report.Quirks, "status-report-with-deliver-MTI")
			return report, nil
		}
		return ReceivedPDU{}, fmt.Errorf("parse SMS-DELIVER: %w", deliverErr)
	case 0x02:
		return parseStatusReport(data, consumed, base)
	default:
		return ReceivedPDU{}, fmt.Errorf("unsupported SMS TP-MTI %d", first&0x03)
	}
}

func parseDeliver(data []byte, tpdu int, base ReceivedPDU) (ReceivedPDU, error) {
	if tpdu+1 >= len(data) {
		return ReceivedPDU{}, errors.New("truncated SMS-DELIVER originator")
	}
	address, addressBytes, err := DecodeTPAddress(data[tpdu+1:])
	if err != nil {
		return ReceivedPDU{}, fmt.Errorf("decode SMS-DELIVER originator: %w", err)
	}
	base.Type = PDUTypeDeliver
	base.Sender = address.Number
	base.UDHI = data[tpdu]&0x40 != 0
	base.StatusReportIndication = data[tpdu]&0x20 != 0
	fields := tpdu + 1 + addressBytes

	// Standard TPDU has PID then DCS. A few modems omit PID; accept that
	// legacy layout only when timestamp and TP-UDL validate exactly.
	standard, standardErr := parseDeliverFields(data, fields, base, true)
	if standardErr == nil {
		return standard, nil
	}
	legacy, legacyErr := parseDeliverFields(data, fields, base, false)
	if legacyErr == nil {
		legacy.Quirks = append(legacy.Quirks, "SMS-DELIVER-without-TP-PID")
		return legacy, nil
	}
	return ReceivedPDU{}, fmt.Errorf("standard layout: %v; no-PID layout: %w", standardErr, legacyErr)
}

func parseDeliverFields(data []byte, fields int, base ReceivedPDU, hasPID bool) (ReceivedPDU, error) {
	position := fields
	parsed := base
	if hasPID {
		if position >= len(data) {
			return ReceivedPDU{}, errors.New("missing TP-PID")
		}
		parsed.PID = data[position]
		parsed.HasPID = true
		position++
	}
	if position+9 > len(data) {
		return ReceivedPDU{}, errors.New("truncated TP-DCS/TP-SCTS/TP-UDL")
	}
	parsed.DCS = data[position]
	parsed.HasDCS = true
	encoding, err := DecodeDataCoding(parsed.DCS)
	if err != nil {
		return ReceivedPDU{}, err
	}
	parsed.Encoding = encoding
	stamp, err := decodeServiceTimestamp(data[position+1 : position+8])
	if err != nil {
		return ReceivedPDU{}, fmt.Errorf("decode TP-SCTS: %w", err)
	}
	parsed.Timestamp = stamp
	parsed.UDL = int(data[position+8])
	parsed.HasUDL = true
	payload := data[position+9:]
	if err := decodeUserData(&parsed, payload); err != nil {
		return ReceivedPDU{}, err
	}
	return parsed, nil
}

func parseStatusReport(data []byte, tpdu int, base ReceivedPDU) (ReceivedPDU, error) {
	position := tpdu + 1
	if position+2 > len(data) {
		return ReceivedPDU{}, errors.New("truncated SMS-STATUS-REPORT header")
	}
	base.Type = PDUTypeStatusReport
	base.UDHI = data[tpdu]&0x40 != 0
	base.MessageRef = data[position]
	base.HasMessageRef = true
	address, addressBytes, err := DecodeTPAddress(data[position+1:])
	if err != nil {
		return ReceivedPDU{}, fmt.Errorf("decode TP-RA: %w", err)
	}
	base.Recipient = address.Number
	position += 1 + addressBytes
	if position+15 > len(data) {
		return ReceivedPDU{}, errors.New("truncated TP-SCTS/TP-DT/TP-ST")
	}
	base.Timestamp, err = decodeServiceTimestamp(data[position : position+7])
	if err != nil {
		return ReceivedPDU{}, fmt.Errorf("decode status-report TP-SCTS: %w", err)
	}
	position += 7
	base.DischargeTime, err = decodeServiceTimestamp(data[position : position+7])
	if err != nil {
		return ReceivedPDU{}, fmt.Errorf("decode status-report TP-DT: %w", err)
	}
	base.HasDischarge = true
	position += 7
	base.Status = data[position]
	base.HasStatus = true
	base.StatusText = StatusDescription(base.Status)
	position++
	if position == len(data) {
		return base, nil
	}

	// TP-PI may be extended through bit 7. Its low three bits declare the
	// optional PID, DCS and TP-UDL/TP-UD fields, in that order.
	var indicators byte
	for count := 0; ; count++ {
		if position >= len(data) || count >= 4 {
			return ReceivedPDU{}, errors.New("truncated or overlong TP-PI chain")
		}
		indicator := data[position]
		position++
		if indicator&0x78 != 0 {
			return ReceivedPDU{}, errors.New("reserved TP-PI bits are set")
		}
		indicators |= indicator & 0x07
		if indicator&0x80 == 0 {
			break
		}
	}
	if indicators&0x01 != 0 {
		if position >= len(data) {
			return ReceivedPDU{}, errors.New("TP-PI declares missing TP-PID")
		}
		base.PID, base.HasPID = data[position], true
		position++
	}
	if indicators&0x02 != 0 {
		if position >= len(data) {
			return ReceivedPDU{}, errors.New("TP-PI declares missing TP-DCS")
		}
		base.DCS = data[position]
		base.HasDCS = true
		base.Encoding, err = DecodeDataCoding(base.DCS)
		if err != nil {
			return ReceivedPDU{}, err
		}
		position++
	}
	if indicators&0x04 != 0 {
		if position >= len(data) {
			return ReceivedPDU{}, errors.New("TP-PI declares missing TP-UDL")
		}
		base.UDL = int(data[position])
		base.HasUDL = true
		position++
		if indicators&0x02 == 0 {
			base.Encoding = EncodingGSM7
		}
		if err := decodeUserData(&base, data[position:]); err != nil {
			return ReceivedPDU{}, fmt.Errorf("decode status-report TP-UD: %w", err)
		}
		return base, nil
	}
	if position != len(data) {
		// A firmware family appends one proprietary status octet without PI.
		if position+1 == len(data) {
			base.Quirks = append(base.Quirks, fmt.Sprintf("trailing-status-octet-0x%02X", data[position]))
			return base, nil
		}
		return ReceivedPDU{}, errors.New("unexpected bytes after TP-PI parameters")
	}
	return base, nil
}

// DecodeDataCoding maps supported TP-DCS groups to their user-data alphabet.
func DecodeDataCoding(dcs byte) (Encoding, error) {
	switch dcs & 0xC0 {
	case 0x00:
		if dcs&0x20 != 0 {
			return "", errors.New("compressed TP-DCS is not supported")
		}
		switch (dcs >> 2) & 0x03 {
		case 0:
			return EncodingGSM7, nil
		case 1:
			return Encoding8Bit, nil
		case 2:
			return EncodingUCS2, nil
		default:
			return "", errors.New("reserved TP-DCS alphabet")
		}
	}
	if dcs&0xF0 == 0xC0 || dcs&0xF0 == 0xD0 {
		return EncodingGSM7, nil
	}
	if dcs&0xF0 == 0xE0 {
		return EncodingUCS2, nil
	}
	if dcs&0xF0 == 0xF0 {
		if dcs&0x04 == 0 {
			return EncodingGSM7, nil
		}
		return Encoding8Bit, nil
	}
	return "", fmt.Errorf("unsupported TP-DCS group 0x%02X", dcs&0xF0)
}

// StatusDescription returns a concise GSM TP-ST description without changing
// or collapsing the raw status code.
func StatusDescription(status byte) string {
	switch status {
	case 0x00:
		return "delivered"
	case 0x20:
		return "pending"
	case 0x21:
		return "expired"
	case 0x22:
		return "congestion"
	case 0x23:
		return "no-route"
	case 0x24:
		return "subscriber-absent"
	case 0x25:
		return "busy"
	case 0x26:
		return "no-response"
	case 0x27:
		return "forwarded"
	case 0x28:
		return "subscriber-not-equipped"
	case 0x2C:
		return "unspecified-error"
	case 0x2F:
		return "sm-deleted"
	default:
		return fmt.Sprintf("unknown-0x%02X", status)
	}
}

func decodeUserData(message *ReceivedPDU, payload []byte) error {
	message.UserData = nil
	message.Text = ""
	message.UDHRaw = nil
	message.UDH = nil
	message.Concatenation = nil
	if message.Encoding == EncodingGSM7 {
		need := (message.UDL*7 + 7) / 8
		if message.UDL < 0 || message.UDL > 160 || need > 140 || need > len(payload) || len(payload)-need > 1 {
			return errors.New("TP-UDL does not match GSM-7 payload length")
		}
		if len(payload) > need && payload[need] != 0 {
			return errors.New("non-zero octet follows GSM-7 TP-UD")
		}
		payload = payload[:need]
		bitOffset := 0
		septetCount := message.UDL
		if message.UDHI {
			if len(payload) == 0 {
				return errors.New("TP-UDHI set with empty user data")
			}
			headerOctets := int(payload[0]) + 1
			if headerOctets > len(payload) {
				return errors.New("truncated GSM-7 UDH")
			}
			elements, _, valid := ParseUDH(payload[:headerOctets])
			if !valid {
				return errors.New("malformed GSM-7 UDH")
			}
			message.UDHRaw = append([]byte(nil), payload[:headerOctets]...)
			message.UDH = elements
			if concat, ok := FindConcatenation(elements); ok {
				message.Concatenation = &concat
			}
			headerSeptets := (headerOctets*8 + 6) / 7
			if headerSeptets > message.UDL {
				return errors.New("GSM-7 TP-UDL is shorter than its UDH")
			}
			bitOffset = headerSeptets * 7
			septetCount -= headerSeptets
		}
		septets, err := unpackSeptetsAt(payload, bitOffset, septetCount)
		if err != nil {
			return err
		}
		message.UserData = septets
		message.Text = SeptetsToText(septets)
		return nil
	}

	if message.UDL > 140 || message.UDL != len(payload) {
		return errors.New("TP-UDL does not match octet-oriented TP-UD")
	}
	userData := append([]byte(nil), payload...)
	if message.UDHI {
		if len(userData) == 0 {
			return errors.New("TP-UDHI set with empty user data")
		}
		headerOctets := int(userData[0]) + 1
		if headerOctets > len(userData) {
			return errors.New("truncated octet-oriented UDH")
		}
		elements, remainder, valid := ParseUDH(userData[:headerOctets])
		if !valid || len(remainder) != 0 {
			return errors.New("malformed octet-oriented UDH")
		}
		message.UDHRaw = append([]byte(nil), userData[:headerOctets]...)
		message.UDH = elements
		if concat, ok := FindConcatenation(elements); ok {
			message.Concatenation = &concat
		}
		userData = userData[headerOctets:]
	}
	message.UserData = userData
	if message.Encoding == EncodingUCS2 {
		text, err := DecodeUCS2(userData, false)
		if err != nil {
			return err
		}
		message.Text = text
	}
	return nil
}

func unpackSeptetsAt(data []byte, bitOffset, count int) ([]byte, error) {
	if bitOffset < 0 || count < 0 || bitOffset+count*7 > len(data)*8 {
		return nil, errors.New("GSM-7 septets exceed TP-UD bounds")
	}
	out := make([]byte, count)
	for i := range out {
		position := bitOffset + i*7
		byteIndex, shift := position/8, uint(position%8)
		value := uint16(data[byteIndex]) >> shift
		if shift > 1 && byteIndex+1 < len(data) {
			value |= uint16(data[byteIndex+1]) << (8 - shift)
		}
		out[i] = byte(value & 0x7F)
	}
	return out, nil
}

func decodeServiceTimestamp(data []byte) (time.Time, error) {
	if len(data) != 7 {
		return time.Time{}, errors.New("TP timestamp must be exactly seven octets")
	}
	values := make([]int, 6)
	for i := range values {
		value, err := decodeSwappedDecimal(data[i])
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid timestamp digit %d: %w", i, err)
		}
		values[i] = value
	}
	year := 2000 + values[0]
	if values[0] >= 70 {
		year = 1900 + values[0]
	}
	zoneByte := data[6]
	zoneQuarters := int(zoneByte&0x0F)*10 + int((zoneByte>>4)&0x07)
	if zoneQuarters > 56 {
		return time.Time{}, errors.New("timestamp timezone exceeds 14 hours")
	}
	offset := zoneQuarters * 15 * 60
	if zoneByte&0x80 != 0 {
		offset = -offset
	}
	zone := time.FixedZone("", offset)
	stamp := time.Date(year, time.Month(values[1]), values[2], values[3], values[4], values[5], 0, zone)
	if stamp.Year() != year || int(stamp.Month()) != values[1] || stamp.Day() != values[2] ||
		stamp.Hour() != values[3] || stamp.Minute() != values[4] || stamp.Second() != values[5] {
		return time.Time{}, errors.New("timestamp contains an out-of-range calendar value")
	}
	return stamp, nil
}

func decodeSwappedDecimal(value byte) (int, error) {
	low, high := value&0x0F, value>>4
	if low > 9 || high > 9 {
		return 0, errors.New("non-decimal semi-octet")
	}
	return int(low)*10 + int(high), nil
}
