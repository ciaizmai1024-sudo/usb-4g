package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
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
	if _, e = b.request(context.Background(), "call.status", ""); e == nil {
		t.Fatal("mismatched response")
	}
}
func TestBrokerClientCancel(t *testing.T) {
	path := fakeBroker(t, func(r brokerRequest) string { time.Sleep(time.Second); return `{}` })
	b, _ := NewBrokerClient(path, 2*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, e := b.request(ctx, "call.status", ""); e == nil || time.Since(start) > 500*time.Millisecond {
		t.Fatal("cancellation failed")
	}
}
