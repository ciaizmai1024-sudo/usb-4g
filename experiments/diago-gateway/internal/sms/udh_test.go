package sms

import (
	"encoding/hex"
	"reflect"
	"testing"
)

func TestConcatUDHGoldenVectorsAndParsing(t *testing.T) {
	vectors := []struct {
		ref     uint16
		total   int
		seq     int
		wide    bool
		encoded string
		want    Concatenation
	}{
		{0x30, 2, 1, false, "050003300201", Concatenation{Reference: 0x30, Total: 2, Sequence: 1}},
		{9, 3, 1, true, "06080400090301", Concatenation{Reference: 9, Total: 3, Sequence: 1, WideReference: true}},
	}
	for _, tc := range vectors {
		encoded, err := BuildConcatUDH(tc.ref, tc.total, tc.seq, tc.wide)
		if err != nil {
			t.Fatal(err)
		}
		if got := hex.EncodeToString(encoded); got != tc.encoded {
			t.Fatalf("UDH = %s, want %s", got, tc.encoded)
		}
		elements, remainder, valid := ParseUDH(append(append([]byte(nil), encoded...), 0xaa, 0xbb))
		if !valid || !reflect.DeepEqual(remainder, []byte{0xaa, 0xbb}) {
			t.Fatalf("ParseUDH valid=%v remainder=%x", valid, remainder)
		}
		concat, ok := FindConcatenation(elements)
		if !ok || concat != tc.want {
			t.Fatalf("concat = %+v, %v; want %+v", concat, ok, tc.want)
		}
	}
}

func TestParseUDHRejectsTruncationWithoutConsumingPayload(t *testing.T) {
	for _, data := range [][]byte{nil, {0}, {5, 0, 3, 1}, {2, 0, 3, 1}, {3, 0, 0, 1}} {
		elements, remainder, valid := ParseUDH(data)
		if valid || len(elements) != 0 || !reflect.DeepEqual(remainder, data) {
			t.Errorf("malformed UDH %x: elements=%v remainder=%x valid=%v", data, elements, remainder, valid)
		}
	}
}

func TestBuildConcatUDHBounds(t *testing.T) {
	for _, tc := range []struct {
		ref   uint16
		total int
		seq   int
		wide  bool
	}{
		{1, 1, 1, false}, {1, 2, 0, false}, {1, 2, 3, false}, {256, 2, 1, false},
	} {
		if _, err := BuildConcatUDH(tc.ref, tc.total, tc.seq, tc.wide); err == nil {
			t.Errorf("accepted invalid concat parameters %+v", tc)
		}
	}
}
