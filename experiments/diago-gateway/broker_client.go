package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// BrokerClient only speaks structured calls; it never opens the AT device.
// This client is NOT a production authorization boundary: no deployed broker
// provides the required atomic lease operations yet. IPC responses are treated
// as uncertain on transport failure, timeout, oversized input or bad schema.
type BrokerClient struct {
	path    string
	next    atomic.Uint64
	timeout time.Duration
	peerUID uint32
	peerPID int32
}

func NewBrokerClient(path string, timeout time.Duration) (*BrokerClient, error) {
	return NewBrokerClientForUID(path, timeout, uint32(os.Geteuid()))
}

// NewBrokerClientForUID expects the connected broker to have this effective
// UID. Unix credentials do not prove executable identity or lease ownership.
func NewBrokerClientForUID(path string, timeout time.Duration, uid uint32) (*BrokerClient, error) {
	return newBrokerClient(path, timeout, uid, 0)
}

// NewBrokerClientForProcess additionally pins a previously established local
// process ID. PID reuse is possible: callers still need generation/lease checks.
func NewBrokerClientForProcess(path string, timeout time.Duration, uid uint32, pid int32) (*BrokerClient, error) {
	if pid <= 0 {
		return nil, errors.New("invalid broker pid")
	}
	return newBrokerClient(path, timeout, uid, pid)
}
func newBrokerClient(path string, timeout time.Duration, uid uint32, pid int32) (*BrokerClient, error) {
	if !strings.HasPrefix(path, "/") || timeout <= 0 || timeout > 10*time.Second {
		return nil, errors.New("invalid broker path or timeout")
	}
	return &BrokerClient{path: path, timeout: timeout, peerUID: uid, peerPID: pid}, nil
}

// BrokerStatus reports only transport-level status from the experimental
// broker. Connected does not mean a modem call is idle or safe to dial.
type BrokerStatus struct{ Connected, Ambiguous bool }

func (b *BrokerClient) Status(ctx context.Context) (BrokerStatus, error) {
	res, err := b.request(ctx, "modem.status", "")
	if err != nil {
		return BrokerStatus{}, err
	}
	if res.Connected == nil || res.Ambiguous == nil {
		return BrokerStatus{}, errors.New("incomplete broker status")
	}
	return BrokerStatus{Connected: *res.Connected, Ambiguous: *res.Ambiguous}, nil
}

type brokerRequest struct {
	ID     uint64 `json:"id"`
	Method string `json:"method"`
	Number string `json:"number,omitempty"`
}
type brokerResult struct {
	Final     string   `json:"final"`
	Calls     []string `json:"calls"`
	Connected *bool    `json:"connected,omitempty"`
	Ambiguous *bool    `json:"ambiguous,omitempty"`
}
type brokerResponse struct {
	ID     uint64        `json:"id"`
	Result *brokerResult `json:"result"`
	Error  string        `json:"error"`
}

func (b *BrokerClient) request(ctx context.Context, method, number string) (brokerResult, error) {
	var empty brokerResult
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", b.path)
	if err != nil {
		return empty, err
	}
	defer conn.Close()
	if err = verifyBrokerPeer(conn, b.peerUID, b.peerPID); err != nil {
		return empty, fmt.Errorf("untrusted broker peer: %w", err)
	}
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return empty, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	id := b.next.Add(1)
	data, err := json.Marshal(brokerRequest{id, method, number})
	if err != nil {
		return empty, err
	}
	data = append(data, '\n')
	if n, writeErr := conn.Write(data); writeErr != nil || n != len(data) {
		if writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		return empty, fmt.Errorf("broker request uncertain: %w", writeErr)
	}
	reader := bufio.NewReaderSize(conn, 4096)
	line, prefix, err := reader.ReadLine()
	if err != nil {
		return empty, fmt.Errorf("broker reply uncertain: %w", err)
	}
	if prefix || len(line) > 4096 {
		return empty, errors.New("broker reply oversized")
	}
	var res brokerResponse
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&res); err != nil {
		return empty, err
	}
	if err = dec.Decode(new(any)); err != io.EOF {
		return empty, errors.New("broker response trailing data")
	}
	if res.ID != id {
		return empty, errors.New("broker response id mismatch")
	}
	if res.Error != "" {
		return empty, errors.New("broker: " + res.Error)
	}
	if res.Result == nil {
		return empty, errors.New("broker result missing")
	}
	return *res.Result, nil
}

// SocketInfo checks only local filesystem metadata. Connected peer UID is
// checked independently; neither check proves executable or lease identity.
func (b *BrokerClient) SocketInfo() error {
	info, e := os.Lstat(b.path)
	if e != nil {
		return e
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("broker path is not a socket")
	}
	return nil
}
