//go:build !linux

package addrlook

// System is the prober of this system: only Linux (the boot image) has one.
func System() Prober { return nil }
