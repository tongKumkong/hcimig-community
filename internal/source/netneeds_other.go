//go:build !windows

package source

import "hcimig/internal/inventory"

// NeedsNet is asked on Windows only.
func NeedsNet() NetNeeds { return NetNeeds{Not: "it is not a Windows"} }

func localNetStays([]inventory.Disk) string { return "" }
