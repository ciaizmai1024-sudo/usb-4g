//go:build !linux

package gatewayapp

import "errors"

func verifyDatabaseUUID(device, uuid string) error {
	if uuid != "" {
		return errors.New("database UUID guard requires Linux")
	}
	return nil
}

func verifyDatabaseMount(mount, device, db string) error {
	if mount != "" || device != "" {
		return errors.New("database mount guard requires Linux")
	}
	return nil
}
