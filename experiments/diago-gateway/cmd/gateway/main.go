package main

import (
	"fmt"
	"os"

	"example.com/usb4g/diago-gateway/internal/gatewayapp"
)

func main() {
	if err := gatewayapp.RunCLI(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err)
		os.Exit(1)
	}
}
