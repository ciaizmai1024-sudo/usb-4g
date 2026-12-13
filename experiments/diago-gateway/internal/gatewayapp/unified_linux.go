//go:build linux

package gatewayapp

import (
	"context"
	"errors"
	"os"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/config"
	"example.com/usb4g/diago-gateway/internal/serialport"
	"example.com/usb4g/diago-gateway/internal/usbfsprobe"
)

func (r *gatewayRuntime) serveHardware(ctx context.Context, policy atbroker.DialPolicy) error {
	if r.cfg.Mode == config.ModeUSBFS {
		manager := usbfsprobe.NewManager(r.cfg.Device.USBTopology)
		if r.cfg.VoiceService.Enabled {
			manager.RecoverParked = r.pollRecovery
			defer r.recovery.reset()
		}
		return manager.Run(ctx, func(ctx context.Context, _ usbfsprobe.Device, t *usbfsprobe.USBFSTransport) error {
			r.recovery.reset()
			if r.hardwareVoiceConfigured() {
				r.setDiagnosticOpener(usbOpener(t))
				defer r.setDiagnosticOpener(nil)
			}
			err := r.hub.Serve(ctx, t, false, policy)
			if ctx.Err() != nil || errors.Is(err, usbfsprobe.ErrDisconnected) {
				return err
			}
			// Never auto-reopen this enumeration. A standing service can accept
			// one operator-confirmed reconciliation after Close.
			r.log.Warn("USBFS generation stopped; waiting for recovery or re-enumeration")
			return nil
		}, nil)
	}
	var previous os.FileInfo
	for ctx.Err() == nil {
		current, err := os.Stat(r.cfg.Device.SerialPath)
		if errors.Is(err, os.ErrNotExist) {
			previous = nil
		}
		if err == nil && (previous == nil || !os.SameFile(current, previous)) {
			port, err := serialport.Open(r.cfg.Device.SerialPath, serialport.Options{BaudRate: r.cfg.Device.Baud})
			if err == nil {
				previous = current
				_ = r.hub.Serve(ctx, port, false, policy)
				if ctx.Err() == nil {
					r.log.Warn("serial generation stopped; waiting for re-enumeration")
				}
			}
		}
		// Never try the USBFS backend as a fallback, especially on EBUSY.
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return ctx.Err()
}
