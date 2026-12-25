//go:build !windows

package source

// NeedsNet is asked on Windows only.
func NeedsNet() NetNeeds { return NetNeeds{Not: "it is not a Windows"} }
