package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fakeBroker(t *testing.T, fn func(brokerRequest) string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s")
	l, e := net.Listen("unix", path)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			go func() {
				defer c.Close()
				var r brokerRequest
				if json.NewDecoder(bufio.NewReader(c)).Decode(&r) == nil {
					fmt.Fprintln(c, fn(r))
				}
			}()
		}
	}()
	return path
}
func TestBrokerClientStructuredAndMismatchedID(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[]}}`, r.ID) })
	b, e := NewBrokerClient(path, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.SocketInfo(); e != nil {
		t.Fatal(e)
	}
	res, e := b.request(context.Background(), "call.status", "")
	if e != nil || res.Final != "OK" {
		t.Fatal(res, e)
	}
	path2 := fakeBroker(t, func(r brokerRequest) string { return `{"id":99,"result":{"final":"OK","calls":[]}}` })
	b, _ = NewBrokerClient(path2, time.Second)
	if _, e = b.request(context.Background(), "call.status", ""); !errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatal("mismatched response must be uncertain", e)
	}
}
func TestBrokerClientRefusesWrongPeerBeforeSending(t *testing.T) {
	var received atomic.Bool
	path := fakeBroker(t, func(r brokerRequest) string { received.Store(true); return `{}` })
	b, e := NewBrokerClientForUID(path, time.Second, uint32(os.Geteuid())+1)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.request(context.Background(), "call.dial", "10010"); e == nil || errors.Is(e, ErrBrokerOutcomeUncertain) {
		t.Fatal("wrong UID must fail before request", e)
	}
	time.Sleep(30 * time.Millisecond)
	if received.Load() {
		t.Fatal("request sent before peer check")
	}
}
func TestBrokerClientPinsPeerPID(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":{"final":"OK","calls":[]}}`, r.ID) })
	uid, pid := uint32(os.Geteuid()), int32(os.Getpid())
	b, e := NewBrokerClientForProcess(path, time.Second, uid, pid)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.request(context.Background(), "call.status", ""); e != nil {
		t.Fatal(e)
	}
	b, e = NewBrokerClientForProcess(path, time.Second, uid, pid+1)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.request(context.Background(), "call.status", ""); e == nil {
		t.Fatal("wrong PID accepted")
	}
	if _, e = NewBrokerClientForProcess(path, time.Second, uid, 0); e == nil {
		t.Fatal("missing PID accepted")
	}
}
func TestBrokerStatusRequiresCompleteBooleans(t *testing.T) {
	for i, tc := range []struct {
		result  string
		wantErr bool
	}{{`{"connected":true,"ambiguous":false,"generation":"g1","lease_present":false}`, false}, {`{"connected":true,"ambiguous":false}`, true}, {`{"connected":true,"ambiguous":false,"generation":"g1"}`, true}, {`{"connected":true,"ambiguous":false,"generation":"","lease_present":false}`, true}, {`{"connected":true}`, true}, {`{"ambiguous":false}`, true}, {`{}`, true}, {`{"connected":true,"ambiguous":false,"calls":[]}`, true}} {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"result":%s}`, r.ID, tc.result) })
			b, e := NewBrokerClient(path, time.Second)
			if e != nil {
				t.Fatal(e)
			}
			s, e := b.Status(context.Background())
			if (e != nil) != tc.wantErr {
				t.Fatal(s, e)
			}
			if e == nil && (!s.Connected || s.Ambiguous || s.Generation != "g1") {
				t.Fatal(s)
			}
		})
	}
}
func TestBrokerErrorDoesNotLeakUntrustedText(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { return fmt.Sprintf(`{"id":%d,"error":"private data"}`, r.ID) })
	b, _ := NewBrokerClient(path, time.Second)
	_, e := b.request(context.Background(), "call.dial", "10010")
	if !errors.Is(e, ErrBrokerOutcomeUncertain) || strings.Contains(e.Error(), "private data") {
		t.Fatal("unsafe broker error", e)
	}
	// A reason token defined by our broker is allowed through.
	ok := fakeBroker(t, func(r brokerRequest) string {
		return fmt.Sprintf(`{"id":%d,"error":"x","reason":"clcc_identity_rule"}`, r.ID)
	})
	c, _ := NewBrokerClient(ok, time.Second)
	if _, e = c.request(context.Background(), "call.status", ""); e == nil || !strings.Contains(e.Error(), "clcc_identity_rule") {
		t.Fatal("reason token not surfaced", e)
	}
	// A hostile reason must not be copied.
	bad := fakeBroker(t, func(r brokerRequest) string {
		return fmt.Sprintf(`{"id":%d,"error":"x","reason":"caller 18811939349"}`, r.ID)
	})
	d, _ := NewBrokerClient(bad, time.Second)
	if _, e = d.request(context.Background(), "call.status", ""); e == nil || strings.Contains(e.Error(), "18811939349") {
		t.Fatal("hostile reason leaked", e)
	}
}
func TestBrokerClientCancel(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { time.Sleep(time.Second); return `{}` })
	b, _ := NewBrokerClient(path, 2*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, e := b.request(ctx, "call.status", ""); !errors.Is(e, ErrBrokerOutcomeUncertain) || time.Since(start) > 500*time.Millisecond {
		t.Fatal("cancellation must leave outcome uncertain", e)
	}
}
