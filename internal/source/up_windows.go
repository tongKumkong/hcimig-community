package source

import (
	"time"
	"unsafe"
)

// UpFor: for how long this machine has been running (0: not known, before
// Windows Vista). A start after Windows' fast shut-down does not count as
// one: the same kernel goes on, with the names it had given its disks.
func UpFor() time.Duration {
	get := kernel32.NewProc("GetTickCount64")
	if get.Find() != nil {
		return 0
	}
	lo, hi, _ := get.Call()
	ms := uint64(lo)
	if unsafe.Sizeof(lo) == 4 {
		ms |= uint64(hi) << 32
	}
	return time.Duration(ms) * time.Millisecond
}
