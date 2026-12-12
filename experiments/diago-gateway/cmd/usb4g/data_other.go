//go:build !linux

package main

import (
	"errors"
	"fmt"
	"io"
)

func runDataCLI(args []string, output io.Writer) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(output, "usage: usb4g data <connect|status|disconnect> -device PATH [--driver NAME] [--interface IFACE]\n\nUSB modem data control is currently supported only on Linux.")
		return err
	}
	return errors.New("USB modem data control is currently supported only on Linux")
}
