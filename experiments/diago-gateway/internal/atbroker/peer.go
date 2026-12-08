package atbroker

import (
	"errors"
	"net"
)

var ErrPeerCredentialsUnsupported = errors.New("peer credentials are unsupported on this platform")

// PeerIdentity binds an IPC connection to kernel-reported credentials and a
// process-start token, preventing stale PID reuse from owning a modem lease.
type PeerIdentity struct {
	PID        int32
	UID        uint32
	GID        uint32
	StartToken string
}

// IdentifyPeer obtains credentials from the connected Unix socket, then binds
// the PID to its current process start token. Socket path metadata is not used.
func IdentifyPeer(conn net.Conn) (PeerIdentity, error) {
	return identifyPeer(conn)
}

// ProcessStartToken reads the kernel process start-time token used to detect
// PID reuse. It does not signal or otherwise modify the target process.
func ProcessStartToken(pid int32) (string, error) { return processStartToken(pid) }
