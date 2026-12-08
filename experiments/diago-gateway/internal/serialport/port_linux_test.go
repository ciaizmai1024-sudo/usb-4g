//go:build linux

package serialport

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func makePTY(t *testing.T) (int, string) {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(master) })
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	return master, fmt.Sprintf("/dev/pts/%d", n)
}

func readPTY(ctx context.Context, fd int) ([]byte, error) {
	buf := make([]byte, 64)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		_, err := unix.Poll(fds, 20)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		if fds[0].Revents&unix.POLLIN != 0 {
			n, err := unix.Read(fd, buf)
			return buf[:n], err
		}
	}
}

func TestLinuxPortContextIOAndIdentityOnPTY(t *testing.T) {
	master, slave := makePTY(t)
	if _, err := Open(slave, Options{}); err == nil || !strings.Contains(err.Error(), "pseudo-terminal") {
		t.Fatalf("PTY not rejected by default: %v", err)
	}
	port, err := Open(slave, Options{AllowPTY: true, BaudRate: 115200})
	if err != nil {
		t.Fatal(err)
	}
	identity := port.Identity()
	if identity.Path != slave || identity.Generation == "" || identity.Fingerprint == "" || identity.DeviceNumber == 0 {
		t.Fatalf("incomplete identity: %+v", identity)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if n, err := port.WriteContext(ctx, []byte("AT\r")); err != nil || n != 3 {
		t.Fatalf("WriteContext = %d, %v", n, err)
	}
	got, err := readPTY(ctx, master)
	if err != nil || string(got) != "AT\r" {
		t.Fatalf("master read = %q, %v", got, err)
	}
	if _, err := unix.Write(master, []byte("OK\r\n")); err != nil {
		t.Fatal(err)
	}
	got = make([]byte, 16)
	n, err := port.ReadContext(ctx, got)
	if err != nil || string(got[:n]) != "OK\r\n" {
		t.Fatalf("ReadContext = %q, %v", got[:n], err)
	}

	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := port.ReadContext(cancelled, make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read = %v", err)
	}
	if _, err := Open(slave, Options{AllowPTY: true}); err == nil {
		t.Fatal("exclusive open succeeded while first handle was held")
	}
	if err := port.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := port.ReadContext(ctx, make([]byte, 1)); !errors.Is(err, ErrClosed) {
		t.Fatalf("read after close = %v", err)
	}
	reopened, err := Open(slave, Options{AllowPTY: true})
	if err != nil {
		t.Fatalf("reopen after clean close: %v", err)
	}
	if reopened.Identity().Generation == identity.Generation {
		t.Fatal("generation did not change across opens")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxPortRejectsInvalidSerialOptions(t *testing.T) {
	if _, err := Open("/dev/null", Options{}); err == nil {
		t.Fatal("non-tty character device accepted")
	}
	_, slave := makePTY(t)
	if _, err := Open(slave, Options{AllowPTY: true, BaudRate: 12345}); err == nil {
		t.Fatal("unsupported baud rate accepted")
	}
}
