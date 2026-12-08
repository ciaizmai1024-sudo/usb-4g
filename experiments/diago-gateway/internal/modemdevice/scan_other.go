//go:build !linux

package modemdevice

import "errors"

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

func Scan(string) ([]Device, error) {
	return nil, errors.New("USB sysfs inventory is only available on Linux")
}
