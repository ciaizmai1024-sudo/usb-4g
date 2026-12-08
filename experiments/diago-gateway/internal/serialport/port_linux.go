//go:build linux

package serialport

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

const pollIntervalMS = 100

var pseudoTTYPath = regexp.MustCompile(`^/dev/pts/[0-9]+$`)

// Open explicitly opens one character device, takes both advisory and tty
// exclusivity locks, configures raw 8N1, and records device identity. It never
// discovers a device or sends an AT command.
func Open(path string, options Options) (Port, error) {
	if path == "" {
		return nil, errors.New("serial device path is required")
	}
	baud := options.BaudRate
	if baud == 0 {
		baud = 115200
	}
	speed, ok := baudConstant(baud)
	if !ok {
		return nil, fmt.Errorf("unsupported serial baud rate %d", baud)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("resolve serial device: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return nil, fmt.Errorf("make serial path absolute: %w", err)
	}
	if pseudoTTYPath.MatchString(resolved) && !options.AllowPTY {
		return nil, errors.New("pseudo-terminal is permitted only for explicit tests")
	}
	var st unix.Stat_t
	if err := unix.Stat(resolved, &st); err != nil {
		return nil, fmt.Errorf("stat serial device: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFCHR {
		return nil, errors.New("serial path is not a character device")
	}

	fd, err := unix.Open(resolved, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open serial device: %w", err)
	}
	closeFD := func() { _ = unix.Close(fd) }
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil || opened.Mode&unix.S_IFMT != unix.S_IFCHR || opened.Rdev != st.Rdev {
		closeFD()
		if err != nil {
			return nil, fmt.Errorf("verify opened serial device: %w", err)
		}
		return nil, errors.New("serial device changed during open")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		closeFD()
		return nil, fmt.Errorf("serial device is already locked: %w", err)
	}
	if err := unix.IoctlSetInt(fd, unix.TIOCEXCL, 0); err != nil {
		_ = unix.Flock(fd, unix.LOCK_UN)
		closeFD()
		return nil, fmt.Errorf("set tty exclusive mode: %w", err)
	}
	original, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		_ = unix.IoctlSetInt(fd, unix.TIOCNXCL, 0)
		_ = unix.Flock(fd, unix.LOCK_UN)
		closeFD()
		return nil, fmt.Errorf("read serial termios: %w", err)
	}
	configured := *original
	configured.Iflag = 0
	configured.Oflag = 0
	configured.Lflag = 0
	configured.Cflag = unix.CLOCAL | unix.CREAD | unix.CS8 | speed
	configured.Ispeed = speed
	configured.Ospeed = speed
	configured.Cc[unix.VMIN] = 0
	configured.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &configured); err != nil {
		_ = unix.IoctlSetTermios(fd, unix.TCSETS, original)
		_ = unix.IoctlSetInt(fd, unix.TIOCNXCL, 0)
		_ = unix.Flock(fd, unix.LOCK_UN)
		closeFD()
		return nil, fmt.Errorf("configure serial termios: %w", err)
	}

	identity, err := makeIdentity(path, resolved, uint64(st.Rdev))
	if err != nil {
		_ = unix.IoctlSetTermios(fd, unix.TCSETS, original)
		_ = unix.IoctlSetInt(fd, unix.TIOCNXCL, 0)
		_ = unix.Flock(fd, unix.LOCK_UN)
		closeFD()
		return nil, err
	}
	return &linuxPort{fd: fd, identity: identity, original: original}, nil
}

func baudConstant(baud int) (uint32, bool) {
	switch baud {
	case 9600:
		return unix.B9600, true
	case 19200:
		return unix.B19200, true
	case 38400:
		return unix.B38400, true
	case 57600:
		return unix.B57600, true
	case 115200:
		return unix.B115200, true
	default:
		return 0, false
	}
}

func makeIdentity(requested, resolved string, rdev uint64) (Identity, error) {
	var sysfs, topology string
	major, minor := unix.Major(rdev), unix.Minor(rdev)
	candidate := filepath.Join("/sys/dev/char", fmt.Sprintf("%d:%d", major, minor), "device")
	if target, err := filepath.EvalSymlinks(candidate); err == nil {
		sysfs = target
		if i := strings.Index(target, "/usb"); i >= 0 {
			topology = target[i+1:]
		}
	}
	fingerprintBytes := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", resolved, rdev, sysfs)))
	var generationBytes [16]byte
	if _, err := rand.Read(generationBytes[:]); err != nil {
		return Identity{}, fmt.Errorf("create serial generation: %w", err)
	}
	return Identity{
		RequestedPath: requested,
		Path:          resolved,
		DeviceNumber:  rdev,
		SysfsPath:     sysfs,
		USBTopology:   topology,
		Fingerprint:   hex.EncodeToString(fingerprintBytes[:]),
		Generation:    hex.EncodeToString(generationBytes[:]),
	}, nil
}

type linuxPort struct {
	mu       sync.Mutex
	readMu   sync.Mutex
	writeMu  sync.Mutex
	fd       int
	closed   bool
	identity Identity
	original *unix.Termios
}

func (p *linuxPort) Identity() Identity { return p.identity }

func (p *linuxPort) ReadContext(ctx context.Context, dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if ctx == nil {
		return 0, errors.New("nil read context")
	}
	p.readMu.Lock()
	defer p.readMu.Unlock()
	return p.ioContext(ctx, unix.POLLIN, dst)
}

func (p *linuxPort) WriteContext(ctx context.Context, src []byte) (int, error) {
	if len(src) == 0 {
		return 0, nil
	}
	if ctx == nil {
		return 0, errors.New("nil write context")
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	written := 0
	for written < len(src) {
		n, err := p.ioContext(ctx, unix.POLLOUT, src[written:])
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrNoProgress
		}
	}
	return written, nil
}

func (p *linuxPort) ioContext(ctx context.Context, event int16, data []byte) (int, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return 0, ErrClosed
		}
		fds := []unix.PollFd{{Fd: int32(p.fd), Events: event}}
		ready, err := unix.Poll(fds, pollIntervalMS)
		if err == unix.EINTR {
			p.mu.Unlock()
			continue
		}
		if err != nil {
			p.mu.Unlock()
			return 0, fmt.Errorf("poll serial device: %w", err)
		}
		if ready == 0 {
			p.mu.Unlock()
			continue
		}
		if err := ctx.Err(); err != nil {
			p.mu.Unlock()
			return 0, err
		}
		revents := fds[0].Revents
		if revents&unix.POLLNVAL != 0 {
			p.mu.Unlock()
			return 0, ErrClosed
		}
		if revents&event == 0 {
			if revents&(unix.POLLERR|unix.POLLHUP) != 0 {
				p.mu.Unlock()
				if event == unix.POLLIN && revents&unix.POLLHUP != 0 {
					return 0, io.EOF
				}
				return 0, errors.New("serial device reported poll error or hangup")
			}
			p.mu.Unlock()
			continue
		}
		var n int
		if event == unix.POLLIN {
			n, err = unix.Read(p.fd, data)
		} else {
			n, err = unix.Write(p.fd, data)
		}
		p.mu.Unlock()
		if err == unix.EAGAIN || err == unix.EWOULDBLOCK || err == unix.EINTR {
			continue
		}
		if err != nil {
			return n, fmt.Errorf("serial I/O: %w", err)
		}
		return n, nil
	}
}

func (p *linuxPort) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	var result error
	if p.original != nil {
		result = errors.Join(result, unix.IoctlSetTermios(p.fd, unix.TCSETS, p.original))
	}
	result = errors.Join(result, unix.IoctlSetInt(p.fd, unix.TIOCNXCL, 0))
	result = errors.Join(result, unix.Flock(p.fd, unix.LOCK_UN))
	result = errors.Join(result, unix.Close(p.fd))
	p.fd = -1
	return result
}

// Verify that the implementation satisfies the platform-neutral contract.
var _ Port = (*linuxPort)(nil)
