package mobiledata

import (
	"context"
	"errors"
	"net"
	"strings"
)

// SystemNetwork inspects an existing host interface. It deliberately does not
// change link state, routes, DNS, or DHCP ownership; networkd/NetworkManager (or
// another injected Network implementation) remains responsible for those.
type SystemNetwork struct{}

func (SystemNetwork) Status(ctx context.Context, name string) (NetworkStatus, error) {
	if ctx == nil || strings.TrimSpace(name) == "" {
		return NetworkStatus{}, errors.New("context and network interface name are required")
	}
	if err := ctx.Err(); err != nil {
		return NetworkStatus{}, err
	}
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return NetworkStatus{}, err
	}
	addresses, err := iface.Addrs()
	if err != nil {
		return NetworkStatus{}, err
	}
	status := NetworkStatus{Name: iface.Name, Up: iface.Flags&net.FlagUp != 0}
	for _, address := range addresses {
		status.Addresses = append(status.Addresses, address.String())
	}
	return status, nil
}
