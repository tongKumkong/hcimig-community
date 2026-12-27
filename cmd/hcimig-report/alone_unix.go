//go:build !windows
// +build !windows

package main

import (
	"os"
	"syscall"
)

// eol ends a line of a log.
const eol = "\n"

// alone takes this file for itself. busy: another of these programs has it, and is at
// work; one that ends, in whatever way, lets go of it. Where the file cannot be made
// there is nothing to wait for.
func alone(file string) (over func(), busy bool) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return func() {}, false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return func() {}, err == syscall.EWOULDBLOCK
	}
	return func() { f.Close() }, false
}
