package mobiledata

import (
	"context"
	"testing"
)

type alternateModem struct{}

func (alternateModem) Connect(context.Context) (Session, error) { return Session{Connected: true}, nil }
func (alternateModem) Status(context.Context) (Session, error)  { return Session{}, nil }
func (alternateModem) Disconnect(context.Context) error         { return nil }
func (alternateModem) Close() error                             { return nil }

func TestRegistryRequiresControlDeviceForML307A(t *testing.T) {
	if _, err := NewRegistry().New("ml307a", DriverConfig{}); err == nil {
		t.Fatal("ML307A driver accepted an empty control-device path")
	}
}

func TestRegistryAllowsAdditionalReplaceableModemDrivers(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register("other-usb-modem", func(DriverConfig) (Modem, error) {
		return alternateModem{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	modem, err := registry.New("OTHER-USB-MODEM", DriverConfig{ControlDevice: "/dev/test-modem"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := modem.(alternateModem); !ok {
		t.Fatalf("registered driver produced %T", modem)
	}
	if err := modem.Close(); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("other-usb-modem", func(DriverConfig) (Modem, error) {
		return alternateModem{}, nil
	}); err == nil {
		t.Fatal("duplicate driver name accepted")
	}
}
