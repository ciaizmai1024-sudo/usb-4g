//go:build !linux

package main

import (
	"errors"
	"io"
)

func runSMSHardware([]string, io.Writer) error {
	return errors.New("serial SMS operations are currently supported on Linux only")
}
