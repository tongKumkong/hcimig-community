package source

import (
	"time"

	"hcimig/internal/inventory"
)

// localScheduled: what this machine starts by itself at certain times.
func localScheduled() *inventory.Scheduled { return LinuxScheduled("/", systemdShow(), time.Now()) }
