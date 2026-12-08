package sms

import (
	"encoding/hex"
	"math/rand"
	"reflect"
	"testing"
)

func TestGSM7PythonGoldenVectors(t *testing.T) {
	tests := []struct {
		name, text, septetsHex, packedHex string
	}{
		{"basic", "hello", "68656c6c6f", "e8329bfd06"},
		{"extension", "^{}\\[]~|€", "1b141b281b291b2f1b3c1b3e1b3d1b401b65", "1bca06b5496d5e1bdec6b7e96d809b32"},
		{"mixed", "A{B}€", "411b28421b291b65", "c10d4ab8496dca"},
		{"default alphabet", "@£$¥èéùìòÇ\nØø\rÅåΔ_ΦΓΛΩΠΨΣΘΞÆæßÉ", "000102030405060708090a0b0c0d0e0f101112131415161718191a1c1d1e1f", "8080604028180e888462c168381e90886442a9582e988c86d3f17c00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			septets, ok := TextSeptets(tt.text)
			if !ok {
				t.Fatal("TextSeptets rejected Python golden text")
			}
			if got := hex.EncodeToString(septets); got != tt.septetsHex {
				t.Fatalf("septets = %s, want %s", got, tt.septetsHex)
			}
			if got := hex.EncodeToString(PackSeptets(septets)); got != tt.packedHex {
				t.Fatalf("packed = %s, want %s", got, tt.packedHex)
			}
			count := len(septets)
			if got := UnpackSeptets(PackSeptets(septets), &count); !reflect.DeepEqual(got, septets) {
				t.Fatalf("unpacked = %x, want %x", got, septets)
			}
			if got := SeptetsToText(septets); got != tt.text {
				t.Fatalf("decoded = %q, want %q", got, tt.text)
			}
		})
	}
}

func TestGSM7UnsupportedTextAndUnknownExtension(t *testing.T) {
	if got, ok := TextSeptets("hello 你好"); ok || got != nil {
		t.Fatalf("unsupported text = %x, %v", got, ok)
	}
	if got := SeptetsToText([]byte{escapeSeptet, 0x7f}); got != "?" {
		t.Fatalf("unknown extension decoded as %q", got)
	}
}

func TestUnpackSeptetsUnboundedMatchesPythonPartialSeptet(t *testing.T) {
	data, _ := hex.DecodeString("e8329bfd06")
	want := []byte{'h', 'e', 'l', 'l', 'o', 0}
	if got := UnpackSeptets(data, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("unbounded unpack = %x, want %x", got, want)
	}
}

func TestGSM7PackUnpackRandomSeptetSequences(t *testing.T) {
	rng := rand.New(rand.NewSource(23))
	for n := 0; n < 300; n++ {
		want := make([]byte, n)
		for i := range want {
			want[i] = byte(rng.Intn(128))
		}
		count := len(want)
		if got := UnpackSeptets(PackSeptets(want), &count); !reflect.DeepEqual(got, want) {
			t.Fatalf("length %d round trip = %x, want %x", n, got, want)
		}
	}
}
