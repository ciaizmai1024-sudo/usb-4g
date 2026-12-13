//go:build !linux

package gatewayapp

import "errors"

func (r *gatewayRuntime) openVoiceFence() error { return errors.New("voice window requires Linux") }
func (r *gatewayRuntime) closeVoiceFence()      {}
