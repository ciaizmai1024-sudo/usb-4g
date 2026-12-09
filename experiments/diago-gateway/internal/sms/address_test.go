package sms

import (
	"encoding/hex"
	"reflect"
	"testing"
)

func TestAddressPythonGoldenVectors(t *testing.T) {
	for _, tc := range []struct {
		name, number, wantHex string
	}{
		{"international", "+8613812345678", "0d91683118325476f8"},
		{"national with default country", "13812345678", "0d91683118325476f8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EncodeTPAddress(tc.number, "86")
			if err != nil {
				t.Fatal(err)
			}
			if hex.EncodeToString(got) != tc.wantHex {
				t.Fatalf("TP address = %x, want %s", got, tc.wantHex)
			}
			address, used, err := DecodeTPAddress(got)
			if err != nil {
				t.Fatal(err)
			}
			if address.Number != "+8613812345678" || address.Type != TONInternational || used != len(got) {
				t.Fatalf("decoded address = %+v, consumed=%d", address, used)
			}
		})
	}
}

func TestSMSCFieldPythonGoldenVector(t *testing.T) {
	encoded, err := EncodeSMSCField("+8613800100500")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hex.EncodeToString(encoded), "0891683108100005f0"; got != want {
		t.Fatalf("SMSC field = %s, want %s", got, want)
	}
	decoded, used, err := DecodeSMSCField(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Number != "+8613800100500" || decoded.Type != TONInternational || used != len(encoded) {
		t.Fatalf("decoded SMSC = %+v, consumed=%d", decoded, used)
	}
	if empty, err := EncodeSMSCField(""); err != nil || !reflect.DeepEqual(empty, []byte{0}) {
		t.Fatalf("empty SMSC = %x, %v", empty, err)
	}
	if decodedEmpty, used, err := DecodeSMSCField([]byte{0}); err != nil || decodedEmpty.Number != "" || used != 1 {
		t.Fatalf("empty SMSC decode = %+v, %d, %v", decodedEmpty, used, err)
	}
}

func TestAddressRejectsInvalidInputAndFiller(t *testing.T) {
	for _, number := range []string{"", "+", "12x45", "１２３４５６", "123456789012345678901"} {
		if _, err := EncodeTPAddress(number, "86"); err == nil {
			t.Errorf("accepted invalid number %q", number)
		}
	}
	if _, _, err := DecodeTPAddress([]byte{3, TONInternational, 0x21, 0x43}); err == nil {
		t.Fatal("accepted invalid odd-address filler")
	}
	if _, _, err := DecodeTPAddress([]byte{1, TONInternational, 0xFA}); err == nil {
		t.Fatal("accepted non-decimal BCD nibble")
	}
	if _, _, err := DecodeTPAddress([]byte{2, TONAlphanumeric, 0x21}); err == nil {
		t.Fatal("accepted unsupported alphanumeric address")
	}
}
