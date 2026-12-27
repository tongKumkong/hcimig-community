package source

import (
	"os"
	"path/filepath"
	"time"

	"hcimig/internal/inventory"
)

// localScheduled: what this Windows starts by itself at certain times.
func localScheduled() *inventory.Scheduled {
	dir := filepath.Join(os.Getenv("SystemRoot"), "Sysnative", "Tasks") // for a 32-bit program on a 64-bit Windows alone
	if _, err := os.Stat(dir); err != nil {
		dir = filepath.Join(os.Getenv("SystemRoot"), "System32", "Tasks")
	}
	return WindowsScheduled(dir, liveRegistry{}, func(service string) bool { run, _ := serviceRunning(service); return run == 1 }, time.Now())
}
