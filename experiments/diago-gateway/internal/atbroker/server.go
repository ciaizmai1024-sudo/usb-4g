package atbroker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

const maxServerConnections = 64

// Handler is the broker policy/AT layer. It receives kernel-bound peer
// identity and must honor context cancellation; the server itself never opens
// serial ports or issues AT commands.
type Handler interface {
	Handle(context.Context, PeerIdentity, Request) (json.RawMessage, error)
}

type HandlerFunc func(context.Context, PeerIdentity, Request) (json.RawMessage, error)

func (f HandlerFunc) Handle(ctx context.Context, peer PeerIdentity, request Request) (json.RawMessage, error) {
	return f(ctx, peer, request)
}

// ResponseCommitter runs only after the complete response line has been
// written. It supports fail-closed lease release acknowledgement semantics.
type ResponseCommitter interface {
	CommitResponse(PeerIdentity, Request, json.RawMessage) error
}

type wireResponse struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Serve runs a bounded, sequential line protocol on an already-created Unix
// listener. Only allowedUID peers are admitted. Listener ownership, socket mode,
// AT transactions, lease policy, and modem lifecycle remain caller-owned.
func Serve(ctx context.Context, listener *net.UnixListener, allowedUID uint32, handler Handler) error {
	if ctx == nil || listener == nil || handler == nil {
		return errors.New("broker server requires context, Unix listener, and handler")
	}
	var mu sync.Mutex
	connections := make(map[net.Conn]struct{})
	operations := make(chan struct{}, 1)
	var workers sync.WaitGroup
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = listener.Close()
			mu.Lock()
			for conn := range connections {
				_ = conn.Close()
			}
			mu.Unlock()
		case <-stop:
		}
	}()
	defer func() {
		close(stop)
		_ = listener.Close()
		mu.Lock()
		for conn := range connections {
			_ = conn.Close()
		}
		mu.Unlock()
		workers.Wait()
	}()

	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept broker client: %w", err)
		}
		mu.Lock()
		if len(connections) >= maxServerConnections {
			mu.Unlock()
			_ = conn.Close()
			continue
		}
		connections[conn] = struct{}{}
		mu.Unlock()
		workers.Add(1)
		go func(conn *net.UnixConn) {
			defer workers.Done()
			defer func() {
				mu.Lock()
				delete(connections, conn)
				mu.Unlock()
				_ = conn.Close()
			}()
			serveConn(ctx, conn, allowedUID, handler, operations)
		}(conn)
	}
}

func serveConn(ctx context.Context, conn *net.UnixConn, allowedUID uint32, handler Handler, operations chan struct{}) {
	peer, err := IdentifyPeer(conn)
	if err != nil || peer.UID != allowedUID {
		return
	}
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), MaxRequestBytes)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		request, err := Decode(scanner.Bytes())
		if err != nil {
			if writeResponse(conn, wireResponse{Error: "invalid request"}) != nil {
				return
			}
			continue
		}
		select {
		case operations <- struct{}{}:
		case <-ctx.Done():
			return
		}
		keep := processRequest(ctx, conn, peer, request, handler)
		<-operations
		if !keep {
			return
		}
	}
}

func processRequest(ctx context.Context, conn *net.UnixConn, peer PeerIdentity, request Request, handler Handler) bool {
	result, err := handler.Handle(ctx, peer, request)
	if err != nil {
		return writeResponse(conn, wireResponse{ID: request.ID, Error: "request rejected"}) == nil
	}
	if len(result) == 0 || !json.Valid(result) {
		return writeResponse(conn, wireResponse{ID: request.ID, Error: "invalid handler result"}) == nil
	}
	if writeResponse(conn, wireResponse{ID: request.ID, Result: result}) != nil {
		return false
	}
	if committer, ok := handler.(ResponseCommitter); ok {
		if err := committer.CommitResponse(peer, request, result); err != nil {
			return false
		}
	}
	return true
}

func writeResponse(conn net.Conn, response wireResponse) error {
	if err := conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	data, err := json.Marshal(response)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	for len(data) > 0 {
		n, err := conn.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("broker client write made no progress")
		}
		data = data[n:]
	}
	return nil
}
