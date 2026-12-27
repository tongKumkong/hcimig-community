//go:build !windows
// +build !windows

package main

// deskNow: programs of a desktop are asked for on a Windows only.
func deskNow([]string) *deskWord { return nil }
