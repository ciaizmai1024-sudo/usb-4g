package sms

import "testing"

func TestUCS2PythonGoldenVectors(t *testing.T) {
	for _, tc := range []struct{ text, wantHex string }{
		{"", ""},
		{"Hello", "00480065006C006C006F"},
		{"你好", "4F60597D"},
		{"😀", "D83DDE00"},
	} {
		got, err := EncodeUCS2Hex(tc.text)
		if err != nil || got != tc.wantHex {
			t.Fatalf("EncodeUCS2Hex(%q) = %q, %v; want %q", tc.text, got, err, tc.wantHex)
		}
		decoded, err := DecodeUCS2Hex(got, false)
		if err != nil || decoded != tc.text {
			t.Fatalf("DecodeUCS2Hex(%q) = %q, %v", got, decoded, err)
		}
	}
}

func TestUCS2CompatibilityNULAndStrictMalformedInput(t *testing.T) {
	withNUL, err := DecodeUCS2Hex("004100000042", false)
	if err != nil || withNUL != "A\x00B" {
		t.Fatalf("strict NUL decode = %q, %v", withNUL, err)
	}
	dropped, err := DecodeUCS2Hex("00 41 00 00 00 42", true)
	if err != nil || dropped != "AB" {
		t.Fatalf("compat NUL decode = %q, %v", dropped, err)
	}
	for _, encoded := range []string{"0", "D800", "DC00", "D8000041", "0041DC00"} {
		if _, err := DecodeUCS2Hex(encoded, false); err == nil {
			t.Errorf("accepted malformed UCS-2 %q", encoded)
		}
	}
	if _, err := EncodeUCS2(string([]byte{0xff})); err == nil {
		t.Fatal("accepted invalid UTF-8")
	}
	if got, err := DecodeUCS2([]byte{}, false); err != nil || got != "" {
		t.Fatalf("empty decode = %q, %v", got, err)
	}
}
