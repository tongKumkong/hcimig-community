package hyperv

import (
	"regexp"
	"strings"

	"hcimig/internal/inventory"
)

// psHostDevice is something that a VM has of its host: a serial port that leads to
// a named pipe there, behind which a program waits (Port, ID: the pipe), a PCI device
// that is assigned to it, or a part of a graphics card.
type psHostDevice struct {
	Port string `json:"port"`
	ID   string `json:"id"`
	Part flag   `json:"part"`
}

var pciNumbers = regexp.MustCompile(`(?i)VEN_([0-9a-f]{4})&DEV_([0-9a-f]{4})`)

// attached: what of it does not come along with a copy of the VM's disks.
func attached(l []psHostDevice) []inventory.Attached {
	var devs []inventory.Device
	for _, h := range l {
		if h.Port != "" {
			devs = append(devs, inventory.Device{Ports: []inventory.Attached{{Kind: inventory.AttachedPort, Name: h.Port, On: h.ID}}})
			continue
		}
		d := inventory.Device{Bus: "pci", Passed: true}
		if n := pciNumbers.FindStringSubmatch(h.ID); n != nil {
			d.ID = strings.ToLower(n[1] + ":" + n[2])
		}
		if h.Part {
			d.Name = "GPU partition"
		} else if d.ID == "" {
			d.Name = "PCI device"
		}
		devs = append(devs, d)
	}
	return inventory.Attach(devs)
}
