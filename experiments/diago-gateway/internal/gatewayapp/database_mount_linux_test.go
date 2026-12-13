//go:build linux

package gatewayapp

import "testing"

func TestDatabaseMountGuard(t *testing.T) {
	good := "25 1 179:19 / /mnt/disk rw,relatime - ext4 /dev/mmcblk0p19 rw\n"
	if err := validateDatabaseMount(good, "/mnt/disk", "/dev/mmcblk0p19"); err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{
		"25 1 179:19 / /mnt/other rw - ext4 /dev/mmcblk0p19 rw\n",
		"25 1 179:19 / /mnt/disk ro - ext4 /dev/mmcblk0p19 ro\n",
		"25 1 179:19 / /mnt/disk rw - tmpfs /dev/mmcblk0p19 rw\n",
		"25 1 179:19 / /mnt/disk rw - ext4 /dev/wrong rw\n",
	} {
		if err := validateDatabaseMount(row, "/mnt/disk", "/dev/mmcblk0p19"); err == nil {
			t.Fatal("unsafe mount accepted")
		}
	}
	if err := verifyDatabaseMount("/definitely-missing-usb4g", "/dev/mmcblk0p19", "/definitely-missing-usb4g/data/gateway.db"); err == nil {
		t.Fatal("missing mount accepted")
	}
}
