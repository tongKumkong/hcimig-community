package collector

// Room for one more reader.
//
// Every VM that is read has a reader, a program of its own: measured, 23 MiB
// while it waits and up to about 250 MiB while it copies. A collector has no
// swap, and nobody looked at its memory: at about 130 VMs on 4 GB the kernel
// ended a reader in the middle of a copy, or the collector itself. So a reader
// is started only while enough stays free for the copies; a VM without room
// waits and says so. One that had a reader before does not (Attach.Ran).

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// NoRoomWords begins what NoRoom says.
const NoRoomWords = "no memory for another reader on "

const (
	roomFresh = 32 << 20 // a reader started a moment ago, whose memory does not show yet
	// RoomSettles: how long a reader counts as started a moment ago.
	RoomSettles = 20 * time.Second
)

// roomKept is what stays free for the copies: a larger computer runs more of
// them at once.
func roomKept(total int64) int64 {
	kept := total / 4
	if kept > 4<<30 {
		kept = 4 << 30
	}
	return kept
}

// memory reads how much memory programs can still get, and all there is; ok is
// false where the system does not say.
func memory() (free, total int64, ok bool) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	return parseMemory(string(b))
}

func parseMemory(s string) (free, total int64, ok bool) {
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = n << 10
		case "MemAvailable:":
			free, ok = n<<10, true
		}
	}
	return free, total, ok && total > 0
}

// NoRoom says why no further reader is started on where (this computer, in
// words) now; "" when there is room, or nothing is known. fresh: readers
// started within RoomSettles.
func NoRoom(fresh int, where string) string { return noRoom(memory, fresh, where) }

func noRoom(memory func() (free, total int64, ok bool), fresh int, where string) string {
	free, total, ok := memory()
	kept := roomKept(total)
	if !ok || free-int64(fresh)*roomFresh >= kept+roomFresh {
		return ""
	}
	return fmt.Sprintf(NoRoomWords+"%s: %d of %d MiB are free, and %d MiB of that are kept for the copies. Give it more memory, or wait until other migrations are finished (the reader of a machine ends an hour after its migration)",
		where, free>>20, total>>20, kept>>20)
}
