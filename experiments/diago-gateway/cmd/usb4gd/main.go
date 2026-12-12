package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"example.com/usb4g/diago-gateway/internal/gatewayapp"
)

func main() {
	if err := gatewayapp.RunUnifiedCLI(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "usb4gd:", err)
		os.Exit(1)
	}
}
