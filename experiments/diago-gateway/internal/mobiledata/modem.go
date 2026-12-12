// Package mobiledata separates modem-specific data-session commands from the
// host's USB-network interface and DHCP manager.
package mobiledata

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

// Session is the modem-side PDP/RNDIS session state. Host-side addresses and
// routes may differ; they are managed by Network and the OS network manager.
type Session struct {
	Connected bool     `json:"connected"`
	ContextID int      `json:"context_id"`
	IPv4      string   `json:"ipv4,omitempty"`
	IPv4GW    string   `json:"ipv4_gateway,omitempty"`
	IPv4DNS   []string `json:"ipv4_dns,omitempty"`
	IPv6      string   `json:"ipv6,omitempty"`
	IPv6GW    string   `json:"ipv6_gateway,omitempty"`
	IPv6DNS   []string `json:"ipv6_dns,omitempty"`
}

// Modem is the replaceable vendor/device boundary. Implementations must not
// silently alter persistent USB mode or APN configuration in Connect.
type Modem interface {
	Connect(context.Context) (Session, error)
	Status(context.Context) (Session, error)
	Disconnect(context.Context) error
	Close() error
}

// ATCommander is the small AT surface required by vendor data-session drivers.
type ATCommander interface {
	Exchange(context.Context, string) (atcore.Response, error)
}

// NetworkStatus describes the host-side USB NIC. It is separate from the
// modem-reported PDP address because RNDIS/ECM commonly uses DHCP/NAT.
type NetworkStatus struct {
	Name      string   `json:"name"`
	Up        bool     `json:"up"`
	Addresses []string `json:"addresses,omitempty"`
}

// Network inspects the host-side link without changing addresses, DHCP, DNS,
// routes, or modem-specific behavior.
type Network interface {
	Status(context.Context, string) (NetworkStatus, error)
}

// Registry maps a user-selected modem driver name to its implementation.
// DriverConfig supplies optional device-specific control handles. Drivers use
// only the fields they need; non-AT devices can ignore AT entirely.
type DriverConfig struct {
	ControlDevice    string
	NetworkInterface string
	BaudRate         int
}

type DriverFactory func(DriverConfig) (Modem, error)

type Registry struct {
	mu        sync.RWMutex
	factories map[string]DriverFactory
}

func NewRegistry() *Registry {
	return &Registry{factories: map[string]DriverFactory{
		"ml307a": newML307ADriver,
	}}
}

func (r *Registry) Register(name string, factory DriverFactory) error {
	if r == nil || factory == nil {
		return errors.New("modem registry and factory are required")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || len(name) > 32 {
		return errors.New("invalid modem driver name")
	}
	for _, ch := range name {
		if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return errors.New("invalid modem driver name")
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.factories[name]; exists {
		return fmt.Errorf("modem driver %q is already registered", name)
	}
	r.factories[name] = factory
	return nil
}

func (r *Registry) New(name string, config DriverConfig) (Modem, error) {
	if r == nil {
		return nil, errors.New("modem registry is required")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	r.mu.RLock()
	factory := r.factories[name]
	r.mu.RUnlock()
	if factory == nil {
		return nil, fmt.Errorf("unsupported modem driver %q", name)
	}
	return factory(config)
}
