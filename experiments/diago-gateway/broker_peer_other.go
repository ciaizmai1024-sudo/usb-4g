//go:build !linux

package gateway

import (
	"errors"
	"net"
)

func verifyBrokerPeer(net.Conn, uint32, int32) error {
	return errors.New("broker peer credentials unavailable on this platform")
}
