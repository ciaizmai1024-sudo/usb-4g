//go:build linux

// Package modemdevice performs read-only Linux sysfs inventory. It never opens
// a tty, claims an interface, or sends commands to a modem.
package modemdevice

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type Interface struct {
	Number string `json:"number"`
	Class  string `json:"class,omitempty"`
	Driver string `json:"driver,omitempty"`
}

type Device struct {
	VID        string      `json:"vid"`
	PID        string      `json:"pid"`
	Product    string      `json:"product,omitempty"`
	Topology   string      `json:"topology"`
	Interfaces []Interface `json:"interfaces,omitempty"`
	TTY        []string    `json:"tty,omitempty"`
}

// Scan enumerates USB devices and correlates present tty nodes using sysfs.
// sysRoot exists as an argument to make fixture-based testing possible.
func Scan(sysRoot string) ([]Device, error) {
	usbRoot := filepath.Join(sysRoot, "bus/usb/devices")
	entries, err := os.ReadDir(usbRoot)
	if err != nil {
		return nil, err
	}
	var devices []Device
	for _, e := range entries {
		name := e.Name()
		if strings.Contains(name, ":") {
			continue
		}
		base := filepath.Join(usbRoot, name)
		vid, err := readTrim(filepath.Join(base, "idVendor"))
		if err != nil {
			continue // USB interface entries and hubs may not expose these fields.
		}
		pid, err := readTrim(filepath.Join(base, "idProduct"))
		if err != nil {
			continue
		}
		d := Device{VID: strings.ToLower(vid), PID: strings.ToLower(pid), Topology: name}
		d.Product, _ = readTrim(filepath.Join(base, "product"))
		devicePath, err := filepath.EvalSymlinks(base)
		if err != nil {
			devicePath = base
		}
		matches, _ := filepath.Glob(filepath.Join(devicePath, name+":*"))
		for _, m := range matches {
			in := Interface{Number: strings.TrimPrefix(filepath.Base(m), name+":")}
			in.Class, _ = readTrim(filepath.Join(m, "bInterfaceClass"))
			if link, err := os.Readlink(filepath.Join(m, "driver")); err == nil {
				in.Driver = filepath.Base(link)
			}
			d.Interfaces = append(d.Interfaces, in)
		}
		sort.Slice(d.Interfaces, func(i, j int) bool { return d.Interfaces[i].Number < d.Interfaces[j].Number })
		d.TTY = correlateTTY(sysRoot, base)
		devices = append(devices, d)
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].Topology < devices[j].Topology })
	return devices, nil
}

func correlateTTY(sysRoot, usbDevice string) []string {
	entries, err := os.ReadDir(filepath.Join(sysRoot, "class/tty"))
	if err != nil {
		return nil
	}
	usbTarget, err := filepath.EvalSymlinks(usbDevice)
	if err != nil {
		usbTarget = usbDevice
	}
	var result []string
	for _, e := range entries {
		link := filepath.Join(sysRoot, "class/tty", e.Name(), "device")
		target, err := filepath.EvalSymlinks(link)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(usbTarget, target)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			result = append(result, filepath.Join("/dev", e.Name()))
		}
	}
	sort.Strings(result)
	return result
}

func readTrim(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}
