package inventory

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Disks on USB.
//
// A disk on USB holds somebody's backup, or is carried from machine to machine:
// it is there today and gone tomorrow. A disk in a USB case does not call
// itself removable, so on a Linux it was one of the machine's disks. It was
// copied whole and the new VM got a disk for it, and on a physical destination
// it was written over; the agent in a Windows left it out and said nothing. Now
// a disk is known by where it is plugged in, and every reader does the same: it
// lists these disks apart from the machine's own (Machine.USBDisks), and copies
// one only when a person named it. What the machine itself starts from is one of
// its disks wherever it is plugged in (source/usbdisk.go).

var usbPath = regexp.MustCompile(`/usb[0-9]`)

// OnUSB: the disk whose directory in /sys/block is sys is plugged into USB. (An
// old kernel has the disk itself there, with a link to its place.)
func OnUSB(sys string) bool {
	for _, p := range []string{sys, filepath.Join(sys, "device")} {
		if at, err := filepath.EvalSymlinks(p); err == nil && usbPath.MatchString(at) {
			return true
		}
	}
	return false
}

// joinUSB puts those of usb that pick names among disks, each at its place in
// the reader's own order (Machine.USBDisks), and returns the others.
func joinUSB(disks, usb []Disk, pick []string) (all, left []Disk) {
	var in []Disk
	for _, d := range usb {
		if named(pick, d.Name) {
			in = append(in, d)
		} else {
			left = append(left, d)
		}
	}
	if len(in) == 0 {
		return disks, usb
	}
	for i, d := range disks {
		for len(in) > 0 && in[0].Index <= i {
			all, in = append(all, in[0]), in[1:]
		}
		all = append(all, d)
	}
	all = append(all, in...)
	for i := range all {
		all[i].Index = i
	}
	return all, left
}

// PartUSB parts the disks of a machine, in its reader's order, into those that a
// migration of all its disks reads, the boot disk first, and those on USB that
// stay aside (Disk.Aside), each with its place among the others.
func PartUSB(all []Disk) (disks, usb []Disk) {
	for _, d := range all {
		if !d.Aside {
			disks = append(disks, d)
		}
	}
	disks = OrderBootFirst(disks)
	before := 0
	if len(disks) > 0 {
		before = 1 // the boot disk
	}
	for _, d := range all {
		switch {
		case d.Aside:
			d.Index = before
			usb = append(usb, d)
		case d.Name != disks[0].Name:
			before++
		}
	}
	return disks, usb
}

func named(list []string, name string) bool {
	for _, n := range list {
		if strings.EqualFold(strings.TrimSpace(n), name) {
			return true
		}
	}
	return false
}

// WithUSB: the machine as a migration of the disks named in pick reads it:
// those of them that are on USB are among its Disks. m is not changed.
func (m *Machine) WithUSB(pick []string) *Machine {
	if m == nil {
		return nil
	}
	c := *m
	c.Disks, c.USBDisks = joinUSB(m.Disks, m.USBDisks, pick)
	return &c
}
