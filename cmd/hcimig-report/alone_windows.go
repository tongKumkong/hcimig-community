package main

import "syscall"

// eol ends a line of a log.
const eol = "\r\n"

// alone takes this file for itself. busy: another of these programs has it, and is at
// work; one that ends, in whatever way, lets go of it. Where the file cannot be made
// there is nothing to wait for.
func alone(file string) (over func(), busy bool) {
	const sharingViolation = syscall.Errno(32)
	p, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		return func() {}, false
	}
	// Shared with nobody: while it is open, no other one opens it.
	h, err := syscall.CreateFile(p, syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return func() {}, err == sharingViolation
	}
	return func() { syscall.CloseHandle(h) }, false
}
