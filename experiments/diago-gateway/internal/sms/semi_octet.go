package sms

import "strings"

// SemiOctetPack swaps each pair of characters and appends F for odd-length
// input. This mirrors usb4g.encoding.semi_octet_pack; callers building a PDU
// must validate that the result contains valid hexadecimal digits.
func SemiOctetPack(value string) string {
	chars := []rune(strings.ToUpper(value))
	if len(chars)%2 != 0 {
		chars = append(chars, 'F')
	}
	out := make([]rune, len(chars))
	for i := 0; i < len(chars); i += 2 {
		out[i], out[i+1] = chars[i+1], chars[i]
	}
	return string(out)
}

// SemiOctetUnpack reverses SemiOctetPack's nibble order, stopping at F/E
// padding. Whitespace is ignored and a final odd character is paired with 0,
// matching the Python reference helper's permissive behavior.
func SemiOctetUnpack(value string) string {
	chars := []rune(strings.ToUpper(strings.Join(strings.Fields(value), "")))
	if len(chars)%2 != 0 {
		chars = append(chars, '0')
	}
	out := make([]rune, 0, len(chars))
	for i := 0; i < len(chars); i += 2 {
		hi, lo := chars[i+1], chars[i]
		if hi == 'F' {
			break
		}
		out = append(out, hi)
		if lo == 'F' || lo == 'E' {
			break
		}
		out = append(out, lo)
	}
	return string(out)
}
