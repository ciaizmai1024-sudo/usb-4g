// Package mediafence implements a durable interlock for a future, separately
// authorized hardware-media backend. It has no modem or USB dependencies.
package mediafence

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const marker = "restore-required"

var (
	ErrRecoveryRequired = errors.New("diagnostic media recovery required")
	ErrBusy             = errors.New("diagnostic media fence already owned")
)

type Fence struct {
	mu               sync.Mutex
	dir, lock        *os.File
	closed, poisoned bool
}

// Open requires an existing private directory on a pre-verified persistent
// mount. It never creates directories or falls back to a different path.
// All marker operations are relative to the held directory descriptor.
func Open(path string) (*Fence, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("invalid media fence path")
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), "media-fence-dir")
	info, err := dir.Stat()
	if err != nil {
		dir.Close()
		return nil, err
	}
	if info.Mode().Perm()&0077 != 0 {
		dir.Close()
		return nil, errors.New("media fence directory must be private")
	}
	lockFD, err := unix.Openat(fd, "owner.lock", unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		dir.Close()
		return nil, err
	}
	lock := os.NewFile(uintptr(lockFD), "media-fence-lock")
	info, err = lock.Stat()
	if err != nil {
		lock.Close()
		dir.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		lock.Close()
		dir.Close()
		return nil, errors.New("invalid media fence lock")
	}
	if err = unix.Flock(lockFD, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		dir.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return &Fence{dir: dir, lock: lock}, nil
}

// Arm must succeed before attempting any possibly state-changing media action.
// Even an empty, malformed or unexpected marker object means recovery is
// required; a crash after creation but before writing must never enable I/O.
func (f *Fence) Arm() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return os.ErrClosed
	}
	if f.poisoned {
		return ErrRecoveryRequired
	}
	fd, err := unix.Openat(int(f.dir.Fd()), marker, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if errors.Is(err, unix.EEXIST) {
		return ErrRecoveryRequired
	}
	if err != nil {
		return err
	}
	m := os.NewFile(uintptr(fd), "media-fence-marker")
	_, werr := m.WriteString("diagnostic runtime state requires independent restoration proof\n")
	err = errors.Join(werr, m.Sync(), m.Close(), f.dir.Sync())
	if err != nil {
		f.poisoned = true
		return errors.Join(ErrRecoveryRequired, err)
	}
	return nil
}

// ClearAfterProof is explicit and never called by Close. The caller provides
// an independent restoration check, not merely a matching firmware label,
// a new generation, local descriptor closure, or successful process restart.
// The proof must honor its context and must not re-enter this Fence.
func (f *Fence) ClearAfterProof(ctx context.Context, proof func(context.Context) error) error {
	if ctx == nil || proof == nil {
		return ErrRecoveryRequired
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return os.ErrClosed
	}
	fd := int(f.dir.Fd())
	var st unix.Stat_t
	if err := unix.Fstatat(fd, marker, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return errors.Join(ErrRecoveryRequired, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0077 != 0 || st.Nlink != 1 {
		return ErrRecoveryRequired
	}
	verify, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := verify.Err(); err != nil {
		return errors.Join(ErrRecoveryRequired, err)
	}
	if err := errors.Join(proof(verify), verify.Err()); err != nil {
		return errors.Join(ErrRecoveryRequired, err)
	}
	if err := unix.Unlinkat(fd, marker, 0); err != nil {
		return errors.Join(ErrRecoveryRequired, err)
	}
	if err := f.dir.Sync(); err != nil {
		f.poisoned = true
		return errors.Join(ErrRecoveryRequired, err)
	}
	f.poisoned = false
	return nil
}

// Close only releases the OS lock; it never disarms the persistent marker.
func (f *Fence) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	return errors.Join(f.lock.Close(), f.dir.Close())
}
