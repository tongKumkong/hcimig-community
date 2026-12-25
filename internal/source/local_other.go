//go:build !linux && !windows

package source

import (
	"errors"
	"runtime"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/track"
)

// On other systems (for example the macOS build used as a manager) only raw
// image files can be sent.

func localOS() (string, string, int64)                  { return runtime.GOOS, "", 0 }
func localFirmware() string                             { return "" }
func localTPM() string                                  { return "" }
func localPhysical(*inventory.Machine) bool             { return false }
func localNotes([]inventory.Disk) []string              { return nil }
func localSets() []inventory.DiskSet                    { return nil }
func localListens() []inventory.Listen                  { return nil }
func localByHand([]inventory.Listen) []inventory.ByHand { return nil }

func localNICs() ([]inventory.NIC, []string, []cardFacts) {
	n, f := goNICs(nil)
	return n, nil, f
}

func localRoles([]inventory.Listen) []inventory.Role { return nil }

func localPlain([]inventory.Disk) *inventory.PlainPlan { return nil }

func localDisks(o *Options) ([]inventory.Disk, error) {
	return nil, errors.New("reading local disks is supported on Linux and Windows; use --image on this system")
}

func openLocal(s *Session, o *Options) error {
	return errors.New("reading local disks is supported on Linux and Windows")
}

// ThawGuard does nothing on this platform.
func ThawGuard(args []string) {}

// ThawLeft: nothing is paused on this platform.
func ThawLeft() []string { return nil }

// ShadowBusy: shadow copies are a Windows matter.
func ShadowBusy(Options, time.Duration) error { return nil }

// StopTracking: write tracking is a Linux matter.
func StopTracking() {}

// trackerNow: no writes are tracked here (RecordSession).
var trackerNow atomic.Pointer[track.Tracker]

// localAliases: hardware-bound device names are a Linux matter.
func localAliases([]inventory.Disk) map[string]string { return nil }
