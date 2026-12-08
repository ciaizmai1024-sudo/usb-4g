//go:build linux

package atbroker

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIdentifyPeerUsesKernelCredentialsAndStartToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broker.sock")
	address := &net.UnixAddr{Name: path, Net: "unix"}
	listener, err := net.ListenUnix("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	result := make(chan struct {
		identity PeerIdentity
		err      error
	}, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err != nil {
			result <- struct {
				identity PeerIdentity
				err      error
			}{err: err}
			return
		}
		defer conn.Close()
		identity, err := IdentifyPeer(conn)
		result <- struct {
			identity PeerIdentity
			err      error
		}{identity, err}
	}()
	client, err := net.DialUnix("unix", nil, address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	select {
	case got := <-result:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.identity.PID != int32(os.Getpid()) || got.identity.UID != uint32(os.Getuid()) || got.identity.StartToken == "" {
			t.Fatalf("peer identity = %+v", got.identity)
		}
		start, err := ProcessStartToken(got.identity.PID)
		if err != nil || start != got.identity.StartToken {
			t.Fatalf("start token = %q, %v; peer token %q", start, err, got.identity.StartToken)
		}
	case <-time.After(time.Second):
		t.Fatal("peer identity lookup timed out")
	}
}

func TestProcessStartTokenRejectsInvalidPID(t *testing.T) {
	if _, err := ProcessStartToken(0); err == nil {
		t.Fatal("zero PID accepted")
	}
}
