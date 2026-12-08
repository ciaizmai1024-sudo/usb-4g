//go:build linux

package atbroker

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func identifyPeer(conn net.Conn) (PeerIdentity, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return PeerIdentity{}, errors.New("broker IPC requires a Unix socket")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return PeerIdentity{}, errors.New("cannot access broker peer credentials")
	}
	var credential *unix.Ucred
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		credential, socketErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil || socketErr != nil || credential == nil || credential.Pid <= 0 {
		return PeerIdentity{}, errors.New("cannot verify broker peer credentials")
	}
	start, err := processStartToken(credential.Pid)
	if err != nil {
		return PeerIdentity{}, errors.New("cannot bind broker peer process identity")
	}
	return PeerIdentity{PID: credential.Pid, UID: credential.Uid, GID: credential.Gid, StartToken: start}, nil
}

func processStartToken(pid int32) (string, error) {
	if pid <= 0 {
		return "", errors.New("invalid process ID")
	}
	path := filepath.Join("/proc", strconv.Itoa(int(pid)), "stat")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	// The comm field is parenthesized but may itself contain spaces and ')'.
	// The final ')' before state is the unambiguous split point.
	closeParen := strings.LastIndexByte(string(data), ')')
	if closeParen < 0 || closeParen+1 >= len(data) {
		return "", errors.New("malformed process stat")
	}
	fields := strings.Fields(string(data[closeParen+1:]))
	// After comm, index 0 is field 3 (state), so starttime (field 22) is 19.
	if len(fields) <= 19 {
		return "", errors.New("short process stat")
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || start == 0 {
		return "", fmt.Errorf("invalid process start token")
	}
	return strconv.FormatUint(start, 10), nil
}
