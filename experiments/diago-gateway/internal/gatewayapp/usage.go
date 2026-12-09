package gatewayapp

import (
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
)

// selfUsage reports resident memory and process CPU time from procfs. The
// clock tick is taken as 100 Hz, the documented Linux default on the target;
// the value is only used for coarse acceptance reporting, and a missing procfs
// (cross-built tests on other systems) simply yields zeros.
func selfUsage() (rssKB, cpuMS uint64) {
	pageSize := uint64(os.Getpagesize())
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 2 {
			if resident, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				rssKB = resident * pageSize / 1024
			}
		}
	}
	data, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return rssKB, 0
	}
	text := string(data)
	if i := strings.LastIndexByte(text, ')'); i >= 0 {
		fields := strings.Fields(text[i+1:])
		// After the comm field: state(0) ... utime is index 11, stime 12.
		if len(fields) >= 13 {
			utime, e1 := strconv.ParseUint(fields[11], 10, 64)
			stime, e2 := strconv.ParseUint(fields[12], 10, 64)
			if e1 == nil && e2 == nil {
				cpuMS = (utime + stime) * 10
			}
		}
	}
	return rssKB, cpuMS
}
func jsonEncode(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) }
