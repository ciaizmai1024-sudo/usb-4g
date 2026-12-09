//go:build linux

package gatewayapp

import (
	"os"
	"syscall"
)

// fileRdev returns the device number the AT broker binds its generation to.
func fileRdev(info os.FileInfo) (uint64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Rdev), true
}
