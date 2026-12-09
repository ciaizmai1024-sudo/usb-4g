package sms

import (
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// EncodeUCS2 returns UTF-16 big-endian code units, the representation carried
// by the deployed SMS PDU baseline. Non-BMP runes use a surrogate pair, matching
// Python usb4g.encoding.ucs2_hex. Invalid UTF-8 is rejected.
func EncodeUCS2(text string) ([]byte, error) {
	if !utf8.ValidString(text) {
		return nil, errors.New("SMS text is not valid UTF-8")
	}
	units := utf16.Encode([]rune(text))
	out := make([]byte, len(units)*2)
	for i, unit := range units {
		out[2*i] = byte(unit >> 8)
		out[2*i+1] = byte(unit)
	}
	return out, nil
}

// DecodeUCS2 decodes UTF-16 big-endian code units. It rejects odd byte counts
// and unpaired surrogates instead of silently replacing malformed PDU data.
// dropNUL preserves the Python decoder's compatibility behavior when true.
func DecodeUCS2(data []byte, dropNUL bool) (string, error) {
	if len(data)%2 != 0 {
		return "", errors.New("UCS-2 data has an odd byte count")
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = uint16(data[2*i])<<8 | uint16(data[2*i+1])
	}
	for i, unit := range units {
		if 0xD800 <= unit && unit <= 0xDBFF {
			if i+1 >= len(units) || units[i+1] < 0xDC00 || units[i+1] > 0xDFFF {
				return "", errors.New("UCS-2 data has an unpaired high surrogate")
			}
		} else if 0xDC00 <= unit && unit <= 0xDFFF {
			if i == 0 || units[i-1] < 0xD800 || units[i-1] > 0xDBFF {
				return "", errors.New("UCS-2 data has an unpaired low surrogate")
			}
		}
	}
	runes := utf16.Decode(units)
	if !dropNUL {
		return string(runes), nil
	}
	filtered := runes[:0]
	for _, r := range runes {
		if r != 0 {
			filtered = append(filtered, r)
		}
	}
	return string(filtered), nil
}

// EncodeUCS2Hex returns uppercase hex matching usb4g.encoding.ucs2_hex.
func EncodeUCS2Hex(text string) (string, error) {
	data, err := EncodeUCS2(text)
	if err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(data)), nil
}

// DecodeUCS2Hex accepts whitespace between bytes but requires complete hex
// octets and valid surrogate pairs.
func DecodeUCS2Hex(value string, dropNUL bool) (string, error) {
	value = strings.Join(strings.Fields(value), "")
	data, err := hex.DecodeString(value)
	if err != nil {
		return "", errors.New("UCS-2 input is not valid hex")
	}
	return DecodeUCS2(data, dropNUL)
}
