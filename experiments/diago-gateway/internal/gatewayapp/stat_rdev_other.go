//go:build !linux

package gatewayapp

import "os"

// The gateway only runs on the Pi; cross-built non-linux binaries keep the
// check available but unable to prove a device generation match.
func fileRdev(_ os.FileInfo) (uint64, bool) { return 0, false }
