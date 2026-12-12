//go:build linux

package main

import "testing"

func TestSMSAddressFilterNormalizesNationalAndInternationalForms(t *testing.T) {
	canonical := "+8613900000000"
	for _, input := range []string{"13900000000", "+8613900000000", "86 13900000000"} {
		if !smsAddressMatches(input, canonical, "86") {
			t.Errorf("address %q did not match %q", input, canonical)
		}
	}
	if smsAddressMatches("10010", canonical, "86") {
		t.Fatal("unrelated short code matched the target")
	}
}
