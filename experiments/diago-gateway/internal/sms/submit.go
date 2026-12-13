package sms

import (
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"
)

type Encoding string

const (
	EncodingGSM7 Encoding = "gsm7"
	Encoding8Bit Encoding = "8bit"
	EncodingUCS2 Encoding = "ucs2"
)

// SubmitOptions controls a pure SMS-SUBMIT PDU build. This function does not
// access AT, send SMS, or mutate modem state. A nil RequestReport follows the
// Python baseline default (request a delivery report).
type SubmitOptions struct {
	Number        string
	Text          string
	SMSC          string
	Encoding      Encoding
	MessageRef    byte
	PID           byte
	RequestReport *bool
	ValiditySecs  *int
	ConcatRef     uint16
	CountryPrefix string
}

// ChooseEncoding prefers GSM 7-bit when every rune is representable, otherwise
// it selects UCS-2/UTF-16BE as the existing Python PDU builder does.
func ChooseEncoding(text string) Encoding {
	if _, ok := TextSeptets(text); ok {
		return EncodingGSM7
	}
	return EncodingUCS2
}

// SplitMessage partitions text at GSM septet, 8-bit-octet, or UTF-16 code-unit
// boundaries using TS 23.040 single-part limits and 140-octet TP-UD bounds.
// The 16-bit concat IE reserves seven octets, so UCS-2 and 8-bit parts are
// capped at 66 code units / 133 octets. It never splits a code point or ESC.
func SplitMessage(text string, encoding Encoding) ([]string, error) {
	if !utf8.ValidString(text) {
		return nil, errors.New("SMS text is not valid UTF-8")
	}
	if encoding == "" {
		encoding = ChooseEncoding(text)
	}
	singleLimit, multiLimit := 0, 0
	switch encoding {
	case EncodingGSM7:
		singleLimit, multiLimit = 160, 153
	case EncodingUCS2:
		singleLimit, multiLimit = 70, 66
	case Encoding8Bit:
		singleLimit, multiLimit = 140, 133
	default:
		return nil, errors.New("unsupported SMS encoding")
	}
	units := make([]int, 0, utf8.RuneCountInString(text))
	total := 0
	for _, r := range text {
		unit := 1
		switch encoding {
		case EncodingGSM7:
			septets, ok := TextSeptets(string(r))
			if !ok {
				return nil, errors.New("text contains a character outside GSM 03.38")
			}
			unit = len(septets)
		case EncodingUCS2:
			if r > 0xFFFF {
				unit = 2
			}
		}
		units = append(units, unit)
		total += unit
	}
	if encoding == EncodingGSM7 && total == 0 {
		return []string{""}, nil
	}
	limit := singleLimit
	if total > singleLimit {
		limit = multiLimit
	}
	parts := make([]string, 0, (total+limit-1)/limit)
	var current strings.Builder
	used := 0
	runeIndex := 0
	for _, r := range text {
		unit := units[runeIndex]
		runeIndex++
		if used+unit > limit {
			parts = append(parts, current.String())
			current.Reset()
			used = 0
		}
		current.WriteRune(r)
		used += unit
	}
	if current.Len() > 0 {
		parts = append(parts, current.String())
	}
	return parts, nil
}

// BuildSubmitPDUs builds one or more SMS-SUBMIT PDUs and returns uppercase hex
// without touching a modem. GSM 7-bit UDH packing intentionally matches the
// established Python bitstream/golden vectors, including its header alignment.
func BuildSubmitPDUs(options SubmitOptions) ([]string, error) {
	if options.CountryPrefix == "" {
		options.CountryPrefix = "86"
	}
	encoding := options.Encoding
	if encoding == "" {
		encoding = ChooseEncoding(options.Text)
	}
	parts, err := SplitMessage(options.Text, encoding)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return []string{}, nil
	}
	if len(parts) > 255 {
		return nil, errors.New("SMS requires more than 255 concatenated parts")
	}
	if options.ConcatRef == 0 {
		options.ConcatRef = 1
	}
	da, err := EncodeTPAddress(options.Number, options.CountryPrefix)
	if err != nil {
		return nil, err
	}
	sca := []byte{0}
	if options.SMSC != "" {
		sca, err = EncodeSMSCField(options.SMSC)
		if err != nil {
			return nil, err
		}
	}
	requestReport := true
	if options.RequestReport != nil {
		requestReport = *options.RequestReport
	}
	var vp []byte
	if options.ValiditySecs != nil {
		seconds := *options.ValiditySecs
		if seconds < 0 {
			seconds = 0
		}
		units := seconds / 300
		if units > 255 {
			units = 255
		}
		vp = []byte{byte(units)}
	}
	out := make([]string, 0, len(parts))
	for i, part := range parts {
		udh := []byte(nil)
		if len(parts) > 1 {
			udh, err = BuildConcatUDH(options.ConcatRef, len(parts), i+1, encoding != EncodingGSM7)
			if err != nil {
				return nil, err
			}
		}
		var userData []byte
		udl := 0
		var dcs byte
		switch encoding {
		case EncodingGSM7:
			septets, ok := TextSeptets(part)
			if !ok {
				return nil, errors.New("text contains a character outside GSM 03.38")
			}
			userData = packUserData7(udh, septets)
			udl = len(septets)
			if len(udh) > 0 {
				udl += (len(udh)*8 + 6) / 7
			}
			dcs = 0x00
		case EncodingUCS2:
			body, encodeErr := EncodeUCS2(part)
			if encodeErr != nil {
				return nil, encodeErr
			}
			userData = append(append([]byte(nil), udh...), body...)
			udl = len(userData)
			dcs = 0x08
		case Encoding8Bit:
			body := make([]byte, 0, utf8.RuneCountInString(part))
			for _, r := range part {
				if r > 0xFF {
					body = append(body, '?')
				} else {
					body = append(body, byte(r))
				}
			}
			userData = append(append([]byte(nil), udh...), body...)
			udl = len(userData)
			dcs = 0x04
		}
		if len(userData) > 140 || udl > 255 {
			return nil, errors.New("SMS user data exceeds PDU limits")
		}
		first := byte(0x01) // SMS-SUBMIT MTI (3GPP TS 23.040 9.2.2.2)
		if vp != nil {
			first |= 0x10 // TP-VPF bits 4..3 = 10 (1-octet relative TP-VP)
		}
		if requestReport {
			first |= 0x20 // TP-SRR bit 5
		}
		if len(udh) > 0 {
			first |= 0x40 // TP-UDHI bit 6
		}
		tpdu := []byte{first, options.MessageRef}
		tpdu = append(tpdu, da...)
		tpdu = append(tpdu, options.PID, dcs)
		tpdu = append(tpdu, vp...)
		tpdu = append(tpdu, byte(udl))
		tpdu = append(tpdu, userData...)
		pdu := append(append([]byte(nil), sca...), tpdu...)
		out = append(out, strings.ToUpper(hex.EncodeToString(pdu)))
	}
	return out, nil
}

func BuildConcatUDH(reference uint16, total, sequence int, wideReference bool) ([]byte, error) {
	if total < 2 || total > 255 || sequence < 1 || sequence > total {
		return nil, errors.New("invalid concatenated SMS sequence")
	}
	if wideReference {
		return []byte{0x06, 0x08, 0x04, byte(reference >> 8), byte(reference), byte(total), byte(sequence)}, nil
	}
	if reference > 255 {
		return nil, errors.New("8-bit concatenation reference is out of range")
	}
	return []byte{0x05, 0x00, 0x03, byte(reference), byte(total), byte(sequence)}, nil
}

func packUserData7(udh, septets []byte) []byte {
	out := make([]byte, 0, (len(udh)*8+len(septets)*7+7)/8)
	var accumulator uint32
	bits := uint(0)
	put := func(value uint32, width uint) {
		accumulator |= value << bits
		bits += width
		for bits >= 8 {
			out = append(out, byte(accumulator))
			accumulator >>= 8
			bits -= 8
		}
	}
	for _, octet := range udh {
		put(uint32(octet), 8)
	}
	for _, septet := range septets {
		put(uint32(septet&0x7F), 7)
	}
	if bits > 0 {
		out = append(out, byte(accumulator))
	}
	return out
}
