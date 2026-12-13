//go:build !linux

package gatewayapp

import "errors"

func verifyDatabaseMount(mount, device, db string) error {
	if mount != "" || device != "" {
		return errors.New("database mount guard requires Linux")
	}
	return nil
}
