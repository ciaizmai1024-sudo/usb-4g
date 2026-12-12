//go:build linux

// usb-probe discovers ML307A devices. AT probing is explicit and read-only.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/usb4g/diago-gateway/internal/usbfsprobe"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "usb-probe:", err)
		os.Exit(1)
	}
}
func run() error {
	at := flag.Int("at", 0, "explicitly probe AT interface 2 or 3 (default: descriptors only)")
	topology := flag.String("topology", "", "select one USB topology when multiple ML307A devices exist")
	wait := flag.Duration("wait", 0, "wait up to this duration for a matching device; 0 = one scan")
	timeout := flag.Duration("timeout", 5*time.Second, "AT probe deadline (100ms to 30s)")
	watch := flag.Bool("watch", false, "wait for physical re-enumeration and probe once per attachment (requires -at=2, no -wait)")
	flag.Parse()
	if flag.NArg() != 0 || (*at != 0 && *at != 2 && *at != 3) || *wait < 0 || *wait > 10*time.Minute || *timeout < 100*time.Millisecond || *timeout > 30*time.Second || (*watch && (*at != 2 || *wait != 0)) {
		return errors.New("invalid arguments")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *watch {
		return watchAT(ctx, *topology, *timeout)
	}
	scanctx := ctx
	cancel := func() {}
	if *wait > 0 {
		scanctx, cancel = context.WithTimeout(ctx, *wait)
	}
	defer cancel()
	var d usbfsprobe.Device
	for {
		list, err := usbfsprobe.Discover("/sys", "/dev/bus/usb")
		if err != nil {
			return err
		}
		d, err = usbfsprobe.Select(list, *topology)
		if err == nil {
			break
		}
		if !errors.Is(err, usbfsprobe.ErrNotFound) || *wait == 0 {
			return err
		}
		select {
		case <-scanctx.Done():
			return scanctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	fmt.Printf("device topology=%s path=%s vid=%04x pid=%04x\n", d.Topology, d.Path, d.Vendor, d.Product)
	for _, it := range d.Interfaces {
		fmt.Printf("interface=%d alt=%d class=%02x subclass=%02x protocol=%02x\n", it.Number, it.Alternate, it.Class, it.Subclass, it.Protocol)
		for _, e := range it.Endpoints {
			fmt.Printf("  endpoint=%02x attributes=%02x max_packet=%d\n", e.Address, e.Attributes, e.MaxPacket)
		}
	}
	if *at == 0 {
		return nil
	}
	h, err := usbfsprobe.OpenAT(d, *at)
	if err != nil {
		return fmt.Errorf("claim interface %d: %w", *at, err)
	}
	probectx, done := context.WithTimeout(ctx, *timeout)
	defer done()
	response, probeErr := h.Probe(probectx)
	closeErr := h.Close()
	fmt.Printf("AT raw=%q\nAT hex=%s\n", response, hex.EncodeToString(response))
	return errors.Join(probeErr, closeErr)
}

func watchAT(ctx context.Context, topology string, timeout time.Duration) error {
	fmt.Println("waiting for ML307A AT interface 2")
	err := usbfsprobe.NewManager(topology).Run(ctx, func(ctx context.Context, d usbfsprobe.Device, h *usbfsprobe.USBFSTransport) error {
		fmt.Printf("claimed interface=2 topology=%s path=%s\n", d.Topology, d.Path)
		probectx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		_, probeErr := h.Probe(probectx)
		if probeErr == nil {
			fmt.Println("AT OK")
		} else {
			// Do not print the raw byte stream: unrelated URCs can be sensitive.
			fmt.Fprintln(os.Stderr, "AT probe:", probeErr)
		}
		closeErr := h.Close()
		if closeErr == nil {
			fmt.Println("interface=2 session closed")
		}
		return errors.Join(probeErr, closeErr)
	}, func(d usbfsprobe.Device) {
		fmt.Printf("disconnected topology=%s previous_path=%s; waiting for re-enumeration\n", d.Topology, d.Path)
	})
	if err == context.Canceled && ctx.Err() != nil {
		return nil
	}
	return err
}
