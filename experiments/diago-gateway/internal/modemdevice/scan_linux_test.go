//go:build linux

package modemdevice

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func put(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestScanUSBAndCorrelatesTTYWithoutReadingSerial(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "devices", "usb1", "1-2")
	bus := filepath.Join(root, "bus/usb/devices")
	if err := os.MkdirAll(bus, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(bus, "1-2")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(real, "idVendor"), "2ecc\n")
	put(t, filepath.Join(real, "idProduct"), "3012\n")
	put(t, filepath.Join(real, "product"), "Example modem\n")
	put(t, filepath.Join(real, "serial"), "must-not-be-read\n")
	iface := filepath.Join(real, "1-2:1.0")
	put(t, filepath.Join(iface, "bInterfaceClass"), "ff\n")
	if err := os.Symlink("../../../../../../bus/usb/drivers/option", filepath.Join(iface, "driver")); err != nil {
		t.Fatal(err)
	}
	tty := filepath.Join(root, "class/tty/ttyUSB7")
	if err := os.MkdirAll(tty, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(iface, filepath.Join(tty, "device")); err != nil {
		t.Fatal(err)
	}

	got, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d devices: %#v", len(got), got)
	}
	want := Device{VID: "2ecc", PID: "3012", Product: "Example modem", Topology: "1-2", Interfaces: []Interface{{Number: "1.0", Class: "ff", Driver: "option"}}, TTY: []string{"/dev/ttyUSB7"}}
	if !reflect.DeepEqual(got[0], want) {
		t.Fatalf("got %#v, want %#v", got[0], want)
	}
}

func TestScanAllowsUSBModemWithoutSerialTTY(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "bus/usb/devices", "2-4")
	put(t, filepath.Join(base, "idVendor"), "2ecc")
	put(t, filepath.Join(base, "idProduct"), "3012")
	got, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0].TTY) != 0 {
		t.Fatalf("expected detected USB device without tty: %#v", got)
	}
}
