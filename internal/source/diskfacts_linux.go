package source

import (
	"path/filepath"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// What the boot image's look at a disk (probe-guest) leaves to this program,
// because it goes by rules that are kept in one place (inventory/licence.go,
// attached.go, standin.go).

// DiskFacts: that of a Linux whose disk is mounted at root: the services that
// keep licences, what a FlexNet licence is bound to, printers on a cable, who takes
// over from it, whether anybody has a password on it, the VLANs of its cards, what it starts by
// itself at certain times. host: its name.
func DiskFacts(root, host string) inventory.GuestFacts {
	var f inventory.GuestFacts
	var flexnet []string
	for _, u := range startedUnits(root) {
		switch inventory.LicenceUnit(u) {
		case "":
			continue
		case "FlexNet":
			flexnet = append(flexnet, u)
		}
		f.Units = append(f.Units, u)
	}
	f.LicenceHosts = LicenceHosts(flexNetUnits(root, flexnet), host, func(p string) string { return InRoot(root, p, false) })
	f.Attached = inventory.CupsPrinters(readSmall(InRoot(root, "/etc/cups/printers.conf", false)))
	f.StandIns = linuxStandIns(root, nil, host)
	f.Mirrored, _ = mirroredTo(root, host, false)
	f.NoPassword = noPassword(root)
	f.Within = settingsWithin(root)
	f.Scheduled = LinuxScheduled(root, nil, time.Now())
	return f
}

// MakersHere: the numbers of the makers of what is on USB and PCI in this machine
// now (inventory.StillHere).
func MakersHere() map[string]bool { return makersHere("/") }

func makersHere(root string) map[string]bool {
	out := map[string]bool{}
	for bus, file := range map[string]string{"usb": "idVendor", "pci": "vendor"} {
		l, _ := filepath.Glob(filepath.Join(root, "sys/bus", bus, "devices/*", file))
		for _, p := range l {
			out[bus+" "+strings.TrimPrefix(strings.TrimSpace(readSmall(p)), "0x")] = true
		}
	}
	return out
}
