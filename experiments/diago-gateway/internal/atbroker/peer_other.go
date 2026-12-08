//go:build !linux

package atbroker

import "net"

func identifyPeer(net.Conn) (PeerIdentity, error) {
	return PeerIdentity{}, ErrPeerCredentialsUnsupported
}
func processStartToken(int32) (string, error) { return "", ErrPeerCredentialsUnsupported }
