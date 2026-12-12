//go:build linux

package atbroker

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
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
	"example.com/usb4g/diago-gateway/internal/serialport"
	"golang.org/x/sys/unix"
)

func openControllerPTY(t *testing.T) (int, string) {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		_ = unix.Close(master)
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		_ = unix.Close(master)
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(master) })
	return master, fmt.Sprintf("/dev/pts/%d", number)
}

func runFakeVoiceModem(ctx context.Context, master int, incomingEvents <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	var input strings.Builder
	active, incoming, answered := false, false, false
	for ctx.Err() == nil {
		select {
		case <-incomingEvents:
			incoming, answered = true, false
			if writePTYResponse(ctx, master, []byte("\r\nRING\r\n+CLIP: \"+1234567890\",145\r\n")) != nil {
				return
			}
		default:
		}
		fds := []unix.PollFd{{Fd: int32(master), Events: unix.POLLIN}}
		_, err := unix.Poll(fds, 20)
		if err == unix.EINTR {
			continue
		}
		if err != nil || fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return
		}
		if fds[0].Revents&unix.POLLIN == 0 {
			continue
		}
		buffer := make([]byte, 256)
		n, err := unix.Read(master, buffer)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		for _, b := range buffer[:n] {
			if b != '\r' {
				input.WriteByte(b)
				continue
			}
			command := input.String()
			input.Reset()
			var response string
			switch {
			case command == "AT+CLCC" && incoming && answered:
				response = "\r\n+CLCC: 1,1,0,0,0,\"1234567890\",145\r\nOK\r\n"
			case command == "AT+CLCC" && incoming:
				response = "\r\n+CLCC: 1,1,4,0,0,\"1234567890\",145\r\nOK\r\n"
			case command == "AT+CLCC" && active:
				response = "\r\n+CLCC: 1,0,0,0,0,\"10010\",129\r\nOK\r\n"
			case command == "AT+CLCC" || command == "AT":
				response = "\r\nOK\r\n"
			case command == "ATD10010;":
				active = true
				response = "\r\nCONNECT\r\nOK\r\n"
			case command == "AT+ATA" && incoming && !answered:
				answered = true
				response = "\r\nOK\r\n"
			case command == "AT+CHUP" && incoming && !answered:
				incoming = false
				response = "\r\nNO CARRIER\r\n"
			case command == "AT+CHUP":
				active, incoming, answered = false, false, false
				response = "\r\nOK\r\n"
			default:
				response = "\r\nERROR\r\n"
			}
			if writePTYResponse(ctx, master, []byte(response)) != nil {
				return
			}
		}
	}
}

func TestUnifiedHubWithSerialPTY(t *testing.T) {
	master, path := openControllerPTY(t)
	port, err := serialport.Open(path, serialport.Options{AllowPTY: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	modemDone, done := make(chan struct{}), make(chan error, 1)
	go runFakeVoiceModem(ctx, master, nil, modemDone)
	h := new(Hub)
	go func() { done <- h.Serve(ctx, port, true, DialPolicy{AllowAnyNumber: true}) }()
	eventually(t, func() bool { return h.ReadyGeneration() != "" })
	g := h.ReadyGeneration()
	lease, err := hubRequest(ctx, h, g, Request{Method: "call.dial", Number: "10010"})
	if err != nil || lease.Lease == "" {
		t.Fatalf("PTY dial: %+v %v", lease, err)
	}
	if _, err = hubRequest(ctx, h, g, Request{Method: "call.hangup", Lease: lease.Lease}); err != nil {
		t.Fatal(err)
	}
	if st, err := hubRequest(ctx, h, g, Request{Method: "call.status", Lease: lease.Lease}); err != nil || !st.Released {
		t.Fatalf("PTY lease: %+v %v", st, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("PTY broker did not stop")
	}
	select {
	case <-modemDone:
	case <-time.After(time.Second):
		t.Fatal("PTY fake modem did not stop")
	}
}

func writePTYResponse(ctx context.Context, fd int, response []byte) error {
	for len(response) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := unix.Write(fd, response)
		if err == unix.EAGAIN || err == unix.EINTR {
			fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
			_, pollErr := unix.Poll(fds, 20)
			if pollErr != nil && pollErr != unix.EINTR {
				return pollErr
			}
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("PTY modem response write made no progress")
		}
		response = response[n:]
	}
	return nil
}

func brokerPTYRequest(t *testing.T, path string, id int, method string, fields map[string]any) map[string]any {
	t.Helper()
	request := map[string]any{"id": id, "method": method}
	for key, value := range fields {
		request[key] = value
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		t.Fatal(err)
	}
	var response struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.ID != id || response.Error != "" || len(response.Result) == 0 {
		t.Fatalf("broker IPC response id=%d error=%q result=%s", response.ID, response.Error, response.Result)
	}
	var result map[string]any
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func brokerPTYIncoming(t *testing.T, path string, firstID int) (map[string]any, int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for id := firstID; time.Now().Before(deadline); id++ {
		result := brokerPTYRequest(t, path, id, "call.incoming", nil)
		if result["state"] == "ringing" {
			return result, id + 1
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for simulated incoming event")
	return nil, firstID
}

func TestControllerEndToEndOverLinuxPTYAndUnixIPC(t *testing.T) {
	master, slave := openControllerPTY(t)
	port, err := serialport.Open(slave, serialport.Options{AllowPTY: true, BaudRate: 115200})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := atcore.New(port, atcore.Config{})
	if err != nil {
		_ = port.Close()
		t.Fatal(err)
	}
	controller, err := NewController(engine, port.Identity().Generation, DialPolicy{AllowAnyNumber: true, AllowIncomingActions: true})
	if err != nil {
		_ = engine.Close()
		t.Fatal(err)
	}
	modemCtx, stopModem := context.WithCancel(context.Background())
	modemDone := make(chan struct{})
	incomingEvents := make(chan struct{}, 2)
	go runFakeVoiceModem(modemCtx, master, incomingEvents, modemDone)
	defer func() {
		stopModem()
		_ = controller.Close()
		select {
		case <-modemDone:
		case <-time.After(time.Second):
			t.Error("fake modem did not stop")
		}
	}()

	socket := filepath.Join(t.TempDir(), "broker.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	serverCtx, stopServer := context.WithCancel(context.Background())
	serverDone := make(chan error, 1)
	go func() { serverDone <- Serve(serverCtx, listener, uint32(os.Getuid()), controller) }()
	defer func() {
		stopServer()
		select {
		case err := <-serverDone:
			if err != nil {
				t.Errorf("broker server: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("broker server did not stop")
		}
	}()

	dial := brokerPTYRequest(t, socket, 1, "call.dial", map[string]any{"number": "10010"})
	lease, ok := dial["lease"].(string)
	if !ok || lease == "" || dial["final"] != "CONNECT" || len(dial["calls"].([]any)) != 0 {
		t.Fatalf("dial result = %#v", dial)
	}
	active := brokerPTYRequest(t, socket, 2, "call.status", map[string]any{"lease": lease})
	if active["final"] != "OK" || len(active["calls"].([]any)) != 1 {
		t.Fatalf("active status = %#v", active)
	}
	hangup := brokerPTYRequest(t, socket, 3, "call.hangup", map[string]any{"lease": lease})
	if hangup["final"] != "OK" || len(hangup["calls"].([]any)) != 0 {
		t.Fatalf("hangup result = %#v", hangup)
	}
	idle := brokerPTYRequest(t, socket, 4, "call.status", map[string]any{"lease": lease})
	if idle["lease_released"] != true {
		t.Fatalf("idle release result = %#v", idle)
	}
	status := brokerPTYRequest(t, socket, 5, "modem.status", nil)
	if status["connected"] != true || status["lease_present"] != false || status["generation"] != port.Identity().Generation {
		t.Fatalf("post-release modem status = %#v", status)
	}

	incomingEvents <- struct{}{}
	ring, nextID := brokerPTYIncoming(t, socket, 6)
	eventID, ok := ring["event_id"].(string)
	if !ok || len(eventID) != 32 || ring["caller"] != "+1234567890" {
		t.Fatalf("incoming snapshot = %#v", ring)
	}
	answered := brokerPTYRequest(t, socket, nextID, "call.answer", map[string]any{"event_id": eventID})
	incomingLease, ok := answered["lease"].(string)
	if !ok || incomingLease == "" || answered["final"] != "OK" || len(answered["calls"].([]any)) != 1 {
		t.Fatalf("incoming answer = %#v", answered)
	}
	incomingHangup := brokerPTYRequest(t, socket, nextID+1, "call.hangup", map[string]any{"lease": incomingLease})
	if incomingHangup["final"] != "OK" || len(incomingHangup["calls"].([]any)) != 0 {
		t.Fatalf("incoming hangup = %#v", incomingHangup)
	}
	incomingIdle := brokerPTYRequest(t, socket, nextID+2, "call.status", map[string]any{"lease": incomingLease})
	if incomingIdle["lease_released"] != true {
		t.Fatalf("incoming idle release = %#v", incomingIdle)
	}

	incomingEvents <- struct{}{}
	secondRing, nextID := brokerPTYIncoming(t, socket, nextID+3)
	secondEventID, _ := secondRing["event_id"].(string)
	rejected := brokerPTYRequest(t, socket, nextID, "call.reject", map[string]any{"event_id": secondEventID})
	if rejected["final"] != "OK" || len(rejected["calls"].([]any)) != 0 || rejected["lease"] != nil {
		t.Fatalf("incoming reject = %#v", rejected)
	}
}
