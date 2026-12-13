//go:build linux

// usb-diag-check is a one-shot claim/release acceptance tool. It has no
// database, web, SIP, diagnostic byte I/O or arbitrary AT command interface.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/usbfsprobe"
)

func sample(stage string) {
	info, _ := os.ReadFile("/proc/self/status")
	rss := "unavailable"
	for _, line := range strings.Split(string(info), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			rss = strings.TrimSpace(strings.TrimPrefix(line, "VmRSS:"))
			break
		}
	}
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	fds, err := os.ReadDir("/proc/self/fd")
	fd := -1
	if err == nil {
		fd = len(fds) - 1
	} // exclude the measurement's temporary directory fd
	fmt.Printf("stage=%s rss=%q cpu_ms=%d fd=%d goroutines=%d\n", stage, rss, (usage.Utime.Nano()+usage.Stime.Nano())/1e6, fd, runtime.NumGoroutine())
}

func run(ctx context.Context, topology string) (result error) {
	devices, err := usbfsprobe.Discover("/sys", "/dev/bus/usb")
	if err != nil {
		return err
	}
	device, err := usbfsprobe.Select(devices, topology)
	if err != nil {
		return err
	}
	owner, err := usbfsprobe.OpenAT(device, 2)
	if err != nil {
		return err
	}
	fmt.Printf("device=%04x:%04x topology=%s bus=%d address=%d interface2=claimed\n", device.Vendor, device.Product, device.Topology, device.Bus, device.Number)
	var hub atbroker.Hub
	session, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- hub.Serve(session, owner, false, atbroker.DialPolicy{}) }()
	stopped := false
	defer func() {
		cancel()
		if !stopped {
			if e := <-done; e != nil && e != context.Canceled && !errors.Is(e, context.Canceled) {
				result = errors.Join(result, e)
			}
		}
		result = errors.Join(result, owner.Close())
		sample("closed")
	}()
	var generation string
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for generation == "" {
		select {
		case e := <-done:
			stopped = true
			return errors.Join(errors.New("broker stopped before readiness"), e)
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			generation = hub.ReadyGeneration()
		}
	}
	fmt.Printf("generation=%s\n", generation)
	sample("ready")
	attention := func(n int, phase string) error {
		if err := hub.CheckAttention(ctx, generation); err != nil {
			return fmt.Errorf("cycle %d %s: %w", n, phase, err)
		}
		fmt.Printf("cycle=%d phase=%s AT=OK generation=%s\n", n, phase, generation)
		return nil
	}
	for n := 1; n <= 3; n++ {
		if err = attention(n, "before_claim"); err != nil {
			return err
		}
		err = owner.WithDiagnosticClaim(func() error {
			fmt.Printf("cycle=%d interface4=claimed\n", n)
			sample("dual_claim")
			return attention(n, "dual_claim")
		})
		if err != nil {
			return fmt.Errorf("cycle %d interface4 lifecycle: %w", n, err)
		}
		fmt.Printf("cycle=%d interface4=released\n", n)
		if err = attention(n, "after_release"); err != nil {
			return err
		}
		sample("released")
	}
	return nil
}

func main() {
	topology := flag.String("topology", "", "explicit USB sysfs topology")
	ack := flag.Bool("maintenance", false, "acknowledge exclusive maintenance window and claim-only Interface 4 test")
	flag.Parse()
	if *topology == "" || !*ack {
		fmt.Fprintln(os.Stderr, "require -topology and -maintenance")
		os.Exit(2)
	}
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signals, 35*time.Second)
	defer cancel()
	if err := run(ctx, *topology); err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) {
			fmt.Fprintf(os.Stderr, "errno=%d (%s)\n", errno, errno)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
