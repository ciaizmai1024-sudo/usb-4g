// brokercheck is read-only; it cannot send dial, SMS or arbitrary AT.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	gateway "example.com/usb4g/diago-gateway"
)

func main() {
	path := flag.String("socket", "", "Unix socket path (required)")
	pid := flag.Int("pid", 0, "expected broker PID (optional; PID reuse is possible)")
	flag.Parse()
	if *path == "" || *pid < 0 || int64(*pid) > 1<<31-1 {
		fmt.Fprintln(os.Stderr, "invalid socket or pid")
		os.Exit(2)
	}
	var b *gateway.BrokerClient
	var err error
	if *pid == 0 {
		b, err = gateway.NewBrokerClient(*path, 3*time.Second)
	} else {
		b, err = gateway.NewBrokerClientForProcess(*path, 3*time.Second, uint32(os.Geteuid()), int32(*pid))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid client configuration")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	status, err := b.Status(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "status unavailable")
		os.Exit(1)
	}
	// The generation binds the broker start to the device generation: it changes
	// when the broker restarts or the modem re-enumerates, which is what lets a
	// later reconciliation detect that a previous lease is no longer valid.
	fmt.Printf("connected=%t ambiguous=%t lease_present=%t generation=%s\n",
		status.Connected, status.Ambiguous, status.LeasePresent, status.Generation)
}
