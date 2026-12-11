//go:build !linux && !windows

package source

import (
	"errors"
	"runtime"

	"hcimig/internal/inventory"
)

// On other systems (for example the macOS build used as a manager) only raw
// image files can be sent.

func localOS() (string, string, int64)     { return runtime.GOOS, "", 0 }
func localFirmware() string                { return "" }
func localTPM() string                     { return "" }
func localNICs() []inventory.NIC           { return goNICs(nil) }
func localNotes([]inventory.Disk) []string { return nil }
func localSets() []inventory.DiskSet       { return nil }
func localRoles() []inventory.Role         { return nil }

func localPlain([]inventory.Disk) *inventory.PlainPlan { return nil }

func localDisks(o *Options) ([]inventory.Disk, error) {
	return nil, errors.New("reading local disks is supported on Linux and Windows; use --image on this system")
}

func openLocal(s *Session, o *Options) error {
	return errors.New("reading local disks is supported on Linux and Windows")
}

// ThawGuard does nothing on this platform.
func ThawGuard(args []string) {}

// StopTracking: write tracking is a Linux matter.
func StopTracking() {}

// localAliases: hardware-bound device names are a Linux matter.
func localAliases([]inventory.Disk) map[string]string { return nil }
