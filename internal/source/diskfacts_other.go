//go:build !linux

package source

import "hcimig/internal/inventory"

// DiskFacts, DiskNeeds and MakersHere are the boot image's, which is a Linux.
func DiskFacts(root, host string) inventory.GuestFacts { return inventory.GuestFacts{} }
func DiskNeeds(root string) []inventory.Need           { return nil }
func MakersHere() map[string]bool                      { return nil }
