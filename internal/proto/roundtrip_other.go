//go:build !linux && !windows

package proto

import (
	"net"
	"time"
)

// roundTrip: this system is not asked.
func roundTrip(tc *net.TCPConn) func() (now, least time.Duration, ok bool) { return nil }
