package source

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// UpFor: for how long this machine has been running (0: not known).
func UpFor() time.Duration {
	b, _ := os.ReadFile("/proc/uptime")
	if f := strings.Fields(string(b)); len(f) > 0 {
		if s, err := strconv.ParseFloat(f[0], 64); err == nil && s > 0 {
			return time.Duration(s * float64(time.Second))
		}
	}
	return 0
}
