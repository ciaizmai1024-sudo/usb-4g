package gateway

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseCLCCStrict(t *testing.T) {
	cases := []struct {
		line string
		ok   bool
	}{{"+CLCC: 1,0,0,0,0", true}, {"+CLCC: 2,1,4,0,0,\"123456\",129", true}, {"+CLCC: 1,0,9,0,0", false}, {"+CLCC: 0,0,0,0,0", false}, {"+CLCC: 1,0,0,0,0 EVIL", false}, {"secret SMS", false}}
	for _, x := range cases {
		_, e := parseCalls([]string{x.line})
		if (e == nil) != x.ok {
			t.Fatalf("%q %v", x.line, e)
		}
	}
	if _, e := parseCalls([]string{"+CLCC: 1,0,0,0,0", "+CLCC: 1,0,0,0,0"}); e == nil {
		t.Fatal("duplicate")
	}
}
func TestBrokerCellStateAndSafety(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string {
		switch r.Method {
		case "call.status":
			return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":["+CLCC: 1,0,0,0,0"]}}`, r.ID)
		default:
			return fmt.Sprintf(`{"id":%d,"error":"disabled"}`, r.ID)
		}
	})
	client, _ := NewBrokerClient(path, time.Second)
	cell := newBrokerCell(client)
	if e := cell.WaitActive(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := cell.ConfirmIdle(context.Background()); e == nil {
		t.Fatal("active treated idle")
	}
	if e := cell.Dial(context.Background(), "123;AT+CMGD=1"); e == nil {
		t.Fatal("unsafe number")
	}
	if e := cell.Dial(context.Background(), "10010"); e == nil || !strings.Contains(e.Error(), "disabled") {
		t.Fatal("fake broker allowed dial", e)
	}
}
