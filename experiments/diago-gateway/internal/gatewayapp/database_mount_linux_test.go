//go:build linux

package gatewayapp

import (
	"encoding/hex"
	"testing"
)

func TestExt4UUIDGuard(t *testing.T) {
	super := make([]byte, 120)
	super[56] = 0x53
	super[57] = 0xef
	uuid := "437e1303-d333-49d9-8411-df809103ea87"
	raw, err := hex.DecodeString("437e1303d33349d98411df809103ea87")
	if err != nil {
		t.Fatal(err)
	}
	copy(super[104:], raw)
	if err := checkExt4UUID(super, uuid); err != nil {
		t.Fatal(err)
	}
	if err := checkExt4UUID(super, "00000000-0000-0000-0000-000000000000"); err == nil {
		t.Fatal("wrong UUID accepted")
	}
	super[56] = 0
	if err := checkExt4UUID(super, uuid); err == nil {
		t.Fatal("non-ext4 accepted")
	}
}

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
