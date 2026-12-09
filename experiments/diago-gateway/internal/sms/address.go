package sms

import (
	"errors"
	"strconv"
	"strings"
)

const (
	TONInternational    byte = 0x91
	TONNational         byte = 0xA1
	TONAlphanumeric     byte = 0xD0
	maxPDUAddressDigits      = 20
)

// TPAddress is a decoded numeric TP-OA/TP-DA address. Number is returned only
// to the caller; encoding helpers retain no subscriber data.
type TPAddress struct {
	Number string
	Type   byte
}

// NormalizeNumber applies the existing Python PDU policy: '+' is explicit
// international format; otherwise an 11-digit national number receives the
// configured country prefix. Only ASCII digits, spaces and hyphens are valid.
func NormalizeNumber(number, countryPrefix string) (string, byte, error) {
	number = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(number, " ", ""), "-", ""))
	if number == "" {
		return "", 0, errors.New("empty SMS address")
	}
	international := strings.HasPrefix(number, "+")
	if international {
		number = number[1:]
	}
	if !asciiDigits(number) {
		return "", 0, errors.New("SMS address must contain ASCII digits")
	}
	if countryPrefix != "" {
		if len(countryPrefix) > 3 || !asciiDigits(countryPrefix) {
			return "", 0, errors.New("invalid SMS country prefix")
		}
		if !international && len(number) == 11 && !strings.HasPrefix(number, countryPrefix) {
			number = countryPrefix + number
		} else if !international && len(number) == 12 && strings.HasPrefix(number, "0"+countryPrefix) {
			// Keep the legacy Python normalization byte-for-byte compatible.
			number = countryPrefix + number[1:]
		}
	}
	if len(number) == 0 || len(number) > maxPDUAddressDigits {
		return "", 0, errors.New("SMS address length is outside PDU limits")
	}
	return number, TONInternational, nil
}

// EncodeTPAddress encodes the TP address field [digit-count, TON/NPI, BCD].
func EncodeTPAddress(number, countryPrefix string) ([]byte, error) {
	digits, toa, err := NormalizeNumber(number, countryPrefix)
	if err != nil {
		return nil, err
	}
	out := []byte{byte(len(digits)), toa}
	out = append(out, packAddressDigits(digits)...)
	return out, nil
}

// EncodeSMSCField encodes TP-SCA. An empty SMSC is represented by its required
// zero-length octet; otherwise length counts TON/NPI and BCD bytes, not digits.
func EncodeSMSCField(number string) ([]byte, error) {
	if number == "" {
		return []byte{0}, nil
	}
	digits, toa, err := NormalizeNumber(number, "")
	if err != nil {
		return nil, err
	}
	body := append([]byte{toa}, packAddressDigits(digits)...)
	if len(body) > 255 {
		return nil, errors.New("SMSC field is too long")
	}
	return append([]byte{byte(len(body))}, body...), nil
}

// DecodeTPAddress decodes a complete numeric TP-OA/TP-DA field and returns the
// number of bytes consumed. Alphanumeric addresses are rejected until their
// GSM-septet length and packing rules are ported.
func DecodeTPAddress(data []byte) (TPAddress, int, error) {
	if len(data) < 2 {
		return TPAddress{}, 0, errors.New("truncated TP address")
	}
	digits := int(data[0])
	byteCount := (digits + 1) / 2
	if digits < 1 || digits > maxPDUAddressDigits || len(data) < 2+byteCount {
		return TPAddress{}, 0, errors.New("invalid TP address length")
	}
	toa := data[1]
	if toa&0x70 == 0x50 {
		return TPAddress{}, 0, errors.New("alphanumeric TP addresses are not supported")
	}
	decoded, err := unpackAddressDigits(data[2:2+byteCount], digits)
	if err != nil {
		return TPAddress{}, 0, err
	}
	if toa&0x70 == TONInternational&0x70 {
		decoded = "+" + decoded
	}
	return TPAddress{Number: decoded, Type: toa}, 2 + byteCount, nil
}

// DecodeSMSCField decodes the length-prefixed TP-SCA and returns the bytes
// consumed. A zero-length SMSC is valid and yields an empty address.
func DecodeSMSCField(data []byte) (TPAddress, int, error) {
	if len(data) == 0 {
		return TPAddress{}, 0, errors.New("truncated SMSC field")
	}
	length := int(data[0])
	if length == 0 {
		return TPAddress{}, 1, nil
	}
	if length < 2 || len(data) < length+1 {
		return TPAddress{}, 0, errors.New("invalid SMSC field length")
	}
	toa := data[1]
	body := data[2 : length+1]
	if toa&0x70 == 0x50 {
		return TPAddress{}, 0, errors.New("alphanumeric SMSC addresses are not supported")
	}
	decoded, err := unpackAddressDigits(body, len(body)*2)
	if err != nil {
		// SMSC lengths do not carry a digit count; an F high nibble marks an
		// odd-length final octet. Re-run with the filler-aware count.
		if len(body) == 0 || body[len(body)-1]>>4 != 0x0F {
			return TPAddress{}, 0, err
		}
		decoded, err = unpackAddressDigits(body, len(body)*2-1)
		if err != nil {
			return TPAddress{}, 0, err
		}
	}
	if toa&0x70 == TONInternational&0x70 {
		decoded = "+" + decoded
	}
	return TPAddress{Number: decoded, Type: toa}, length + 1, nil
}

func packAddressDigits(digits string) []byte {
	out := make([]byte, (len(digits)+1)/2)
	for i := range out {
		lo, _ := strconv.Atoi(digits[2*i : 2*i+1])
		hi := 0x0F
		if 2*i+1 < len(digits) {
			hi, _ = strconv.Atoi(digits[2*i+1 : 2*i+2])
		}
		out[i] = byte(lo | hi<<4)
	}
	return out
}

func unpackAddressDigits(data []byte, digitCount int) (string, error) {
	if digitCount < 1 || digitCount > maxPDUAddressDigits || len(data) != (digitCount+1)/2 {
		return "", errors.New("invalid packed address length")
	}
	out := make([]byte, 0, digitCount)
	for i, octet := range data {
		lo, hi := octet&0x0F, octet>>4
		if lo > 9 {
			return "", errors.New("invalid low address nibble")
		}
		out = append(out, '0'+lo)
		if len(out) < digitCount {
			if hi > 9 {
				return "", errors.New("invalid high address nibble")
			}
			out = append(out, '0'+hi)
		} else if i == len(data)-1 && hi != 0x0F {
			return "", errors.New("odd address has invalid filler nibble")
		}
	}
	return string(out), nil
}

func asciiDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
