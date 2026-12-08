//go:build !linux

package modemdevice

import "errors"

func Scan(string) ([]Device, error) {
	return nil, errors.New("USB sysfs inventory is only available on Linux")
}
