//go:build linux

package atbroker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func startTestServer(t *testing.T, uid uint32, handler Handler) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "broker.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, uid, handler) }()
	return path, cancel, done
}

func TestServerBindsPeerAndServesSequentialRequests(t *testing.T) {
	peers := make(chan PeerIdentity, 2)
	path, cancel, done := startTestServer(t, uint32(os.Getuid()), HandlerFunc(func(_ context.Context, peer PeerIdentity, request Request) (json.RawMessage, error) {
		peers <- peer
		if request.Method == "call.incoming" {
			return json.RawMessage(`{"state":"none","generation":"g1"}`), nil
		}
		return nil, errors.New("private handler detail must not leak")
	}))
	defer cancel()
	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	reader := bufio.NewReader(client)
	if _, err := client.Write([]byte("{\"id\":\"a\",\"method\":\"call.incoming\"}\n")); err != nil {
		t.Fatal(err)
	}
	var first struct {
		ID     string          `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.NewDecoder(reader).Decode(&first); err != nil {
		t.Fatal(err)
	}
	if first.ID != "a" || string(first.Result) != `{"state":"none","generation":"g1"}` || first.Error != "" {
		t.Fatalf("first response = %+v", first)
	}
	peer := <-peers
	if peer.PID != int32(os.Getpid()) || peer.UID != uint32(os.Getuid()) || peer.StartToken == "" {
		t.Fatalf("peer = %+v", peer)
	}

	if _, err := client.Write([]byte("{\"id\":2,\"method\":\"modem.status\",\"extra\":true}\n")); err != nil {
		t.Fatal(err)
	}
	var malformed struct {
		ID    json.RawMessage `json:"id"`
		Error string          `json:"error"`
	}
	if err := json.NewDecoder(reader).Decode(&malformed); err != nil {
		t.Fatal(err)
	}
	if malformed.ID != nil || malformed.Error != "invalid request" {
		t.Fatalf("malformed response = %+v", malformed)
	}

	if _, err := client.Write([]byte("{\"id\":3,\"method\":\"modem.status\"}\n")); err != nil {
		t.Fatal(err)
	}
	var rejected struct {
		ID    int    `json:"id"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(reader).Decode(&rejected); err != nil {
		t.Fatal(err)
	}
	if rejected.ID != 3 || rejected.Error != "request rejected" {
		t.Fatalf("handler error response = %+v", rejected)
	}
	select {
	case err := <-done:
		t.Fatalf("server stopped unexpectedly: %v", err)
	default:
	}
}

type committingHandler struct{ committed chan json.RawMessage }

func (h *committingHandler) Handle(context.Context, PeerIdentity, Request) (json.RawMessage, error) {
	return json.RawMessage(`{"lease_released":true,"lease":"token","generation":"g1"}`), nil
}
func (h *committingHandler) CommitResponse(_ PeerIdentity, _ Request, result json.RawMessage) error {
	h.committed <- append(json.RawMessage(nil), result...)
	return nil
}

func TestServerRunsResponseCommitterAfterWritingResult(t *testing.T) {
	handler := &committingHandler{committed: make(chan json.RawMessage, 1)}
	path, cancel, done := startTestServer(t, uint32(os.Getuid()), handler)
	defer cancel()
	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Write([]byte("{\"id\":1,\"method\":\"call.status\",\"lease\":\"000000000000000000000000\"}\n")); err != nil {
		t.Fatal(err)
	}
	var response struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(bufio.NewReader(client)).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.ID != 1 || len(response.Result) == 0 {
		t.Fatalf("response = %+v", response)
	}
	select {
	case committed := <-handler.committed:
		if string(committed) != string(response.Result) {
			t.Fatalf("committed result %s differs from response %s", committed, response.Result)
		}
	case <-time.After(time.Second):
		t.Fatal("response committer was not called")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("server did not stop")
	}
}

func TestServerRejectsWrongUIDAndStopsOnContext(t *testing.T) {
	wrong := uint32(os.Getuid()) + 1
	path, cancel, done := startTestServer(t, wrong, HandlerFunc(func(context.Context, PeerIdentity, Request) (json.RawMessage, error) {
		t.Fatal("wrong-uid peer reached handler")
		return nil, nil
	}))
	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = client.Write([]byte("{\"id\":1,\"method\":\"modem.status\"}\n"))
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := bufio.NewReader(client).ReadBytes('\n'); err == nil {
		t.Fatal("wrong UID received a response")
	}
	_ = client.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("server did not stop on cancellation")
	}
}
