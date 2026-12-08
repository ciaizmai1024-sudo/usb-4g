// modemscan reports USB devices and associated tty nodes without opening them.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"example.com/usb4g/diago-gateway/internal/modemdevice"
)

func main() {
	devices, err := modemdevice.Scan("/sys")
	if err != nil {
		fmt.Fprintln(os.Stderr, "USB sysfs scan failed:", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(devices); err != nil {
		fmt.Fprintln(os.Stderr, "write inventory:", err)
		os.Exit(1)
	}
}
