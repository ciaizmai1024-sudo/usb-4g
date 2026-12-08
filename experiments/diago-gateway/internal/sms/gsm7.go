// Package sms contains pure SMS encoding primitives. It does not access a modem
// or perform any AT operation; the Python implementation remains the production
// regression baseline until full API and behavior parity is demonstrated.
package sms

const escapeSeptet byte = 0x1b

var gsmBasic = [128]rune{
	'@', '£', '$', '¥', 'è', 'é', 'ù', 'ì', 'ò', 'Ç', '\n', 'Ø', 'ø', '\r', 'Å', 'å',
	'Δ', '_', 'Φ', 'Γ', 'Λ', 'Ω', 'Π', 'Ψ', 'Σ', 'Θ', 'Ξ', '\x1b', 'Æ', 'æ', 'ß', 'É',
	' ', '!', '"', '#', '¤', '%', '&', '\'', '(', ')', '*', '+', ',', '-', '.', '/',
	'0', '1', '2', '3', '4', '5', '6', '7', '8', '9', ':', ';', '<', '=', '>', '?',
	'¡', 'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H', 'I', 'J', 'K', 'L', 'M', 'N', 'O',
	'P', 'Q', 'R', 'S', 'T', 'U', 'V', 'W', 'X', 'Y', 'Z', 'Ä', 'Ö', 'Ñ', 'Ü', '§',
	'¿', 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', 'j', 'k', 'l', 'm', 'n', 'o',
	'p', 'q', 'r', 's', 't', 'u', 'v', 'w', 'x', 'y', 'z', 'ä', 'ö', 'ñ', 'ü', 'à',
}

var gsmExtended = map[byte]rune{
	0x0a: '\f', 0x0b: '\x02', 0x0d: '\x0d', 0x14: '^', 0x28: '{', 0x29: '}',
	0x2f: '\\', 0x3c: '[', 0x3d: '~', 0x3e: ']', 0x40: '|', 0x65: '€',
}

var basicSeptet = make(map[rune]byte, len(gsmBasic))
var extendedSeptet = make(map[rune]byte, len(gsmExtended))

func init() {
	for septet, ch := range gsmBasic {
		if _, exists := basicSeptet[ch]; !exists {
			basicSeptet[ch] = byte(septet)
		}
	}
	for septet, ch := range gsmExtended {
		if _, exists := basicSeptet[ch]; !exists {
			if _, exists := extendedSeptet[ch]; !exists {
				extendedSeptet[ch] = septet
			}
		}
	}
}

// TextSeptets encodes text with the GSM 03.38 default and extension alphabets.
// A character outside those alphabets returns (nil, false). Extension-table
// characters consume an ESC septet followed by their extension code.
func TextSeptets(text string) ([]byte, bool) {
	out := make([]byte, 0, len(text))
	for _, ch := range text {
		if septet, ok := basicSeptet[ch]; ok {
			out = append(out, septet)
			continue
		}
		if septet, ok := extendedSeptet[ch]; ok {
			out = append(out, escapeSeptet, septet)
			continue
		}
		return nil, false
	}
	return out, true
}

// SeptetsToText decodes GSM 03.38 septets. Unknown codes and an unknown
// extension after ESC become '?', matching the Python compatibility baseline.
func SeptetsToText(septets []byte) string {
	out := make([]rune, 0, len(septets))
	for i := 0; i < len(septets); i++ {
		septet := septets[i]
		if septet == escapeSeptet && i+1 < len(septets) {
			i++
			if ch, ok := gsmExtended[septets[i]]; ok {
				out = append(out, ch)
			} else {
				out = append(out, '?')
			}
			continue
		}
		if septet < byte(len(gsmBasic)) {
			out = append(out, gsmBasic[septet])
		} else {
			out = append(out, '?')
		}
	}
	return string(out)
}

// PackSeptets packs 7-bit values into GSM's low-bit-first octet stream. Values
// above 0x7f are masked, as in the existing Python helper.
func PackSeptets(septets []byte) []byte {
	out := make([]byte, 0, (len(septets)*7+7)/8)
	var accumulator uint32
	bits := uint(0)
	for _, septet := range septets {
		accumulator |= uint32(septet&0x7f) << bits
		bits += 7
		for bits >= 8 {
			out = append(out, byte(accumulator))
			accumulator >>= 8
			bits -= 8
		}
	}
	if bits > 0 {
		out = append(out, byte(accumulator))
	}
	return out
}

// UnpackSeptets expands a packed GSM 7-bit stream. If count is non-nil, at most
// that many septets are returned; if nil, the remaining partial septet is
// decoded too, matching usb4g.encoding.unpack_septets.
func UnpackSeptets(data []byte, count *int) []byte {
	out := make([]byte, 0, len(data)*8/7+1)
	var accumulator uint32
	bits := uint(0)
	for _, octet := range data {
		accumulator |= uint32(octet) << bits
		bits += 8
		for bits >= 7 {
			out = append(out, byte(accumulator&0x7f))
			accumulator >>= 7
			bits -= 7
			if count != nil && len(out) >= *count {
				return out
			}
		}
	}
	if bits > 0 && count == nil {
		out = append(out, byte(accumulator&0x7f))
	}
	return out
}
