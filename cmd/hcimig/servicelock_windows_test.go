package main

import (
	"syscall"
	"testing"
)

// The lock of the one agent per machine is a file in the state folder: it
// is held when another process has it open (shared with nobody), and also
// when Windows is deleting it because its holder is ending. Anything else
// cannot tell, and does not keep the agent from running.
func TestServiceLockFree(t *testing.T) {
	for _, c := range []struct {
		e    error
		held bool
		what string
	}{
		{errSharingViolation, true, "open in the running agent"},
		{syscall.ERROR_ACCESS_DENIED, true, "being deleted as the agent before ends"},
		{syscall.ERROR_FILE_NOT_FOUND, false, "no agent runs"},
		{syscall.Errno(8), false, "Windows cannot say"},
	} {
		if got := lockFileHeld(c.e); got != c.held {
			t.Errorf("%s: held=%v, want %v", c.what, got, c.held)
		}
	}
}
