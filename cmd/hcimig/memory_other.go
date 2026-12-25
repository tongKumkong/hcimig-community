//go:build !linux

package main

// endFirst: only Linux has a choice of its own to steer.
func endFirst() {}
