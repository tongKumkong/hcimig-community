package main

import (
	"syscall"
	"testing"
)

// The lock of the one agent per machine: held when it exists already, and
// also when it exists and this account may not open it.
func TestServiceLockFree(t *testing.T) {
	for _, c := range []struct {
		h    uintptr
		e    error
		free bool
		what string
	}{
		{1, syscall.Errno(0), true, "made new"},
		{1, syscall.ERROR_ALREADY_EXISTS, false, "exists"},
		{0, syscall.ERROR_ACCESS_DENIED, false, "exists, made by the system account, opened by an administrator"},
		{0, syscall.Errno(8), true, "Windows cannot say"},
	} {
		if got := serviceLockFree(c.h, c.e); got != c.free {
			t.Errorf("%s: free=%v, want %v", c.what, got, c.free)
		}
	}
}
