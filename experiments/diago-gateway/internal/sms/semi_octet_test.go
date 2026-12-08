package sms

import "testing"

func TestSemiOctetPythonGoldenVectors(t *testing.T) {
	tests := []struct {
		input, packed, decoded string
	}{
		{"8613800230500", "683108200305F0", "8613800230500"},
		{"10010", "0110F0", "10010"},
		{"1234", "2143", "1234"},
		{"ABCD", "BADC", "ABCD"},
	}
	for _, tt := range tests {
		if got := SemiOctetPack(tt.input); got != tt.packed {
			t.Errorf("SemiOctetPack(%q) = %q, want %q", tt.input, got, tt.packed)
		}
		if got := SemiOctetUnpack(tt.packed); got != tt.decoded {
			t.Errorf("SemiOctetUnpack(%q) = %q, want %q", tt.packed, got, tt.decoded)
		}
	}
}

func TestSemiOctetUnpackPermissivePythonCases(t *testing.T) {
	for input, want := range map[string]string{
		"0110f0":               "10010",
		"F0":                   "0",
		"123":                  "2103",
		"68 31 08 20 03 05 F0": "8613800230500",
	} {
		if got := SemiOctetUnpack(input); got != want {
			t.Errorf("SemiOctetUnpack(%q) = %q, want %q", input, got, want)
		}
	}
}
