package manager

import (
	"os"
	"syscall"
)

// On macOS os.File.Sync is F_FULLFSYNC: it empties the drive's whole write
// cache, some tens of milliseconds each, and one per job file made a
// many-machine action pay one per machine (round 10). A plain fsync hands
// the data to the drive; one F_FULLFSYNC afterwards makes all of it stable
// at once.

// dataSync hands f's data to the drive (plain fsync).
func dataSync(f *os.File) error { return syscall.Fsync(int(f.Fd())) }

// groupBarrier: a full flush is needed after the plain ones.
const groupBarrier = true

// barrier makes everything handed to the drive so far stable (F_FULLFSYNC
// through any file of the volume).
func barrier(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
