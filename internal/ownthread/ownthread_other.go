//go:build !linux

package ownthread

import "runtime"

// Go runs f on a thread of its own until f returns. The thread ends with it.
// (On Windows the work raises its thread itself.)
func Go(f func()) {
	more(1)
	go func() {
		defer more(-1)
		runtime.LockOSThread()
		f()
	}()
}
