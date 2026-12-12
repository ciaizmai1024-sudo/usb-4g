//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/mobiledata"
)

func runDataCLI(args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: usb4g data <connect|status|disconnect> -device PATH [options]")
	}
	if args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(output, "usage: usb4g data <connect|status|disconnect> -device PATH [--driver NAME] [--interface IFACE]\n\n  connect     start the modem's data session\n  status      query modem session and optionally inspect a host interface\n  disconnect  stop the modem's data session\n\nThe selected modem driver owns device-specific commands. APN/USB mode and host DHCP, routes, and DNS are not changed.")
		return err
	}
	action := args[0]
	if action != "connect" && action != "status" && action != "disconnect" {
		return fmt.Errorf("unknown data action %q (expected connect, status, or disconnect)", action)
	}
	flags := flag.NewFlagSet("data "+action, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	devicePath := ""
	flags.StringVar(&devicePath, "device", "", "modem control device (ML307A uses its AT serial port)")
	flags.StringVar(&devicePath, "port", "", "legacy alias for -device")
	driverName := flags.String("driver", "ml307a", "modem data driver registered in usb4g")
	baud := flags.Int("baud", 115200, "AT serial baud rate")
	interfaceName := flags.String("interface", "", "optional USB network interface to inspect (for example usb0 or enx...)")
	timeout := flags.Duration("timeout", 30*time.Second, "AT operation timeout")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(devicePath) == "" {
		return errors.New("usage: usb4g data <connect|status|disconnect> -device PATH [--driver NAME] [--interface IFACE]")
	}
	if *timeout <= 0 {
		return errors.New("timeout must be positive")
	}

	modem, err := mobiledata.NewRegistry().New(*driverName, mobiledata.DriverConfig{
		ControlDevice: devicePath, NetworkInterface: *interfaceName, BaudRate: *baud,
	})
	if err != nil {
		return err
	}
	defer modem.Close()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	var session mobiledata.Session
	switch action {
	case "connect":
		session, err = modem.Connect(ctx)
	case "status":
		session, err = modem.Status(ctx)
	case "disconnect":
		err = modem.Disconnect(ctx)
		if err == nil {
			session, err = modem.Status(ctx)
		}
	}
	if err != nil {
		return err
	}
	result := struct {
		Driver      string                    `json:"driver"`
		Action      string                    `json:"action"`
		Modem       mobiledata.Session        `json:"modem"`
		HostNetwork *mobiledata.NetworkStatus `json:"host_network,omitempty"`
		NetworkNote string                    `json:"network_note,omitempty"`
	}{Driver: strings.ToLower(*driverName), Action: action, Modem: session,
		NetworkNote: "host DHCP, routes, and DNS are managed by the OS network manager; usb4g does not change them"}
	if *interfaceName != "" {
		host, hostErr := (mobiledata.SystemNetwork{}).Status(ctx, *interfaceName)
		if hostErr != nil {
			result.NetworkNote += "; host interface inspection failed: " + hostErr.Error()
		} else {
			result.HostNetwork = &host
		}
	} else {
		result.NetworkNote += "; pass -interface to inspect a USB NIC"
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
