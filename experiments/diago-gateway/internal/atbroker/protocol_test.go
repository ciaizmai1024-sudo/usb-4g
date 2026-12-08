package atbroker

import (
	"strings"
	"testing"
)

func TestDecodeValidBrokerRequests(t *testing.T) {
	valid := []string{
		`{"id":1,"method":"modem.status"}`,
		`{"id":"read-1","method":"call.incoming"}`,
		`{"id":2,"method":"at.query","command":"AT+CSQ"}`,
		`{"id":9,"method":"at.query","command":"AT*REGRW=r,802B06A8"}`,
		`{"id":3,"method":"call.dial","number":"+8613812345678"}`,
		`{"id":4,"method":"call.status"}`,
		`{"id":5,"method":"call.status","lease":"0123456789abcdef01234567"}`,
		`{"id":6,"method":"call.hangup","lease":"0123456789abcdef01234567"}`,
		`{"id":7,"method":"call.answer","event_id":"0123456789abcdef0123456789abcdef"}`,
		`{"id":8,"method":"call.reject","event_id":"0123456789abcdef0123456789abcdef"}`,
	}
	for _, line := range valid {
		t.Run(line, func(t *testing.T) {
			if _, err := Decode([]byte(line)); err != nil {
				t.Fatalf("Decode(%s): %v", line, err)
			}
		})
	}
}

func TestDecodeRejectsMalformedOrUnsafeBrokerRequests(t *testing.T) {
	invalid := []string{
		`{"id":true,"method":"modem.status"}`,
		`{"id":1.5,"method":"modem.status"}`,
		`{"id":null,"method":"modem.status"}`,
		`{"id":1,"method":"modem.status","number":""}`,
		`{"id":1,"method":"call.status","command":"AT+CSQ"}`,
		`{"id":1,"method":"call.dial","number":"911;AT+CHUP"}`,
		`{"id":1,"method":"call.dial","number":"12"}`,
		`{"id":1,"method":"call.hangup"}`,
		`{"id":1,"method":"call.hangup","lease":"wrong"}`,
		`{"id":1,"method":"call.answer","event_id":"0123456789ABCDEF0123456789ABCDEF"}`,
		`{"id":1,"method":"call.reject","event_id":"0123456789abcdef0123456789abcdef","number":""}`,
		`{"id":1,"method":"at.query","command":"AT+CSQ\rATD10010;"}`,
		`{"id":1,"method":"at.query","command":"AT+CFUN?"}`,
		`{"id":1,"method":"at.query","command":"AT*REGRW=w,802B06A8"}`,
		`{"id":1,"method":"at.query","command":"AT*REGRW=r,12345678"}`,
		`{"id":1,"method":"at.query","command":"AT*REGRW=R,802B06A8"}`,
		`{"id":1,"method":"unrecognized"}`,
		`{"id":1,"method":"call.incoming"} {"id":2,"method":"call.incoming"}`,
		`[]`,
	}
	for _, line := range invalid {
		t.Run(strings.ReplaceAll(line, "/", "_"), func(t *testing.T) {
			if _, err := Decode([]byte(line)); err == nil {
				t.Fatalf("Decode unexpectedly accepted %s", line)
			}
		})
	}
	if _, err := Decode([]byte(`{"id":1,"method":"modem.status"}` + strings.Repeat(" ", MaxRequestBytes))); err == nil {
		t.Fatal("oversized request accepted")
	}
}
