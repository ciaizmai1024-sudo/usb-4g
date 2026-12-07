//go:build linux

package gateway

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// Gets peer credentials from the established connection, not from path metadata.
// Same-UID processes can still impersonate each other; use a dedicated account,
// protected directory and a generation-bound lease before real deployment.
func verifyBrokerPeer(conn net.Conn, expectedUID uint32, expectedPID int32) error {
	c, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("not a Unix connection")
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var sockErr error
	if err = raw.Control(func(fd uintptr) { cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	if cred == nil || cred.Pid <= 0 || cred.Uid != expectedUID || (expectedPID != 0 && cred.Pid != expectedPID) {
		return fmt.Errorf("unexpected peer credentials")
	}
	return nil
}
