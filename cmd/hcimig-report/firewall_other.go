//go:build go1.18 && !windows
// +build go1.18,!windows

package main

// fireNow: the manager asks a Windows only.
func fireNow([]int) *fireWord { return nil }
