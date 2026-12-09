//go:build linux

package atbroker

func peerProcessAlive(peer PeerIdentity) bool {
	if validateOwner(peer) != nil {
		return false
	}
	start, err := ProcessStartToken(peer.PID)
	return err == nil && start == peer.StartToken
}
