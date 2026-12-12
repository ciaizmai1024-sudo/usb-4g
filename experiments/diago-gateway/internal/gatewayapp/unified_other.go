//go:build !linux

package gatewayapp

import (
	"context"
	"errors"

	"example.com/usb4g/diago-gateway/internal/atbroker"
)

func (r *gatewayRuntime) serveHardware(context.Context, atbroker.DialPolicy) error {
	return errors.New("unified hardware modes require Linux")
}
