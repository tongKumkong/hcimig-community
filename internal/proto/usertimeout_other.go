//go:build !linux

package proto

import (
	"net"
	"time"
)

// setUserTimeout: only Linux has TCP_USER_TIMEOUT; elsewhere the idle time
// of the calls (Conn.Tighten) notices a dead link.
func setUserTimeout(tc *net.TCPConn, d time.Duration) {}
