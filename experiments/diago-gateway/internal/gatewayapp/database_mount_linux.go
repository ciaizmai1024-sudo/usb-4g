//go:build linux

package gatewayapp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// verifyDatabaseMount fails closed if the configured filesystem is absent,
// mounted read-only, or not the exact expected ext4 block-device path.
func verifyDatabaseMount(mount, device, db string) error {
	if mount == "" && device == "" {
		return nil
	}
	if mount == "/" || filepath.Clean(mount) != mount || filepath.Clean(device) != device || filepath.Clean(db) != db {
		return errors.New("invalid database mount guard paths")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(db))
	if err != nil {
		return errors.New("database directory unavailable")
	}
	if !strings.HasPrefix(parent, mount+"/") {
		return errors.New("database directory is outside required mount")
	}
	var m, p syscall.Stat_t
	if syscall.Stat(mount, &m) != nil || syscall.Stat(parent, &p) != nil || m.Dev != p.Dev {
		return errors.New("database directory is on a different filesystem")
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return errors.New("cannot inspect mount table")
	}
	return validateDatabaseMount(string(data), mount, device)
}

func validateDatabaseMount(info, mount, device string) error {
	for _, line := range strings.Split(info, "\n") {
		a, b, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		pre, post := strings.Fields(a), strings.Fields(b)
		if len(pre) < 6 || len(post) < 3 || pre[4] != mount {
			continue
		}
		if post[0] != "ext4" || post[1] != device {
			return errors.New("database mount device or filesystem mismatch")
		}
		writable := false
		for _, opt := range strings.Split(pre[5], ",") {
			if opt == "rw" {
				writable = true
			}
		}
		if !writable {
			return errors.New("database mount is read-only")
		}
		return nil
	}
	return errors.New("required database mount is absent")
}
