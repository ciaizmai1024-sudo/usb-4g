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
}

func NewBrokerClient(path string, timeout time.Duration) (*BrokerClient, error) {
	if !strings.HasPrefix(path, "/") || timeout <= 0 || timeout > 10*time.Second {
		return nil, errors.New("invalid broker path or timeout")
	}
	return &BrokerClient{path: path, timeout: timeout}, nil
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
	Ambiguous bool     `json:"ambiguous,omitempty"`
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

// SocketInfo checks only local filesystem metadata. Socket path ownership,
// SO_PEERCRED verification, server authorization and TOCTOU handling must be
// implemented before production use.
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
