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

func localOS() (string, string, int64)                     { return runtime.GOOS, "", 0 }
func localFirmware() string                                { return "" }
func localTPM() string                                     { return "" }
func localHardware() *inventory.Hardware                   { return nil }
func localNotes([]inventory.Disk) []string                 { return nil }
func localSets() []inventory.DiskSet                       { return nil }
func localListens() (tcp, udp []inventory.Listen)          { return nil, nil }
func localWebSites([]inventory.Listen) []inventory.WebSite { return nil }
func localScheduled() *inventory.Scheduled                 { return nil }
func localByHand([]inventory.Listen) []inventory.ByHand    { return nil }
func localNotMounted() []string                            { return nil }
func localNetByHand([]inventory.NIC) []inventory.ByHand    { return nil }

// OwnServices: only a Linux and a Windows say it.
func OwnServices([]string) (auto, hand []string) { return nil, nil }

func localAttached(*inventory.Machine) []inventory.Attached { return nil }
func localStandIns() []inventory.StandIn                    { return nil }
func localDesktop() string                                  { return "" }

func localNICs() ([]inventory.NIC, []string, []cardFacts) {
	n, f := goNICs(nil)
	return n, nil, f
}

func localRoles([]inventory.Listen) []inventory.Role { return nil }
func localWrites(*inventory.Machine) []wrote         { return nil }

func localPlain([]inventory.Disk) *inventory.PlainPlan { return nil }

func localShares() []sharedFolder { return nil }

func localSharePrograms() []inventory.Attached { return nil }

func folderDisks(string) []string { return nil }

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

// EndRecord: ordered on Linux only.
func EndRecord() {}

// trackerNow: no writes are tracked here (RecordSession).
var trackerNow atomic.Pointer[track.Tracker]

// localAliases: hardware-bound device names are a Linux matter.
func localAliases([]inventory.Disk) map[string]string { return nil }
