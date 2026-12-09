//go:build !linux

package atbroker

// Non-Linux peer credentials are unsupported by the current broker server, so
// this stub never asserts owner death from an unavailable process probe.
func peerProcessAlive(peer PeerIdentity) bool { return validateOwner(peer) == nil }
