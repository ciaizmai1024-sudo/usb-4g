package voice

import (
	"fmt"
	"strings"
	"testing"
)

func TestVerifyIdleRequiresExactIdleWords(t *testing.T) {
	mem := map[uint32]uint32{hal: 0, hal + 0x4c: 0, hal + 0x50: 0, halRate: 8000}
	query := func(cmd string) (string, error) {
		var a uint32
		if _, err := fmt.Sscanf(strings.TrimPrefix(cmd, "AT*REGRW=r,"), "%X", &a); err != nil {
			return "", err
		}
		return fmt.Sprintf("*REGRW: %08x, %08x", a, mem[a]), nil
	}
	if err := VerifyIdle(query); err != nil {
		t.Fatal(err)
	}
	for _, a := range []uint32{hal, hal + 0x4c, hal + 0x50, halRate} {
		old := mem[a]
		mem[a] = 7
		if err := VerifyIdle(query); err == nil {
			t.Fatalf("accepted non-idle word %08x", a)
		}
		mem[a] = old
	}
}
