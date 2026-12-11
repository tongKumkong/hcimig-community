//go:build linux

package proto

import (
	"net"
	"syscall"
	"time"
)

// tcpUserTimeout is TCP_USER_TIMEOUT (linux/tcp.h; not in package syscall).
const tcpUserTimeout = 0x12

// setUserTimeout: the kernel ends the connection when data it sent stays
// unacknowledged for d (0: the system's own behaviour). Best effort.
func setUserTimeout(tc *net.TCPConn, d time.Duration) {
	rc, err := tc.SyscallConn()
	if err != nil {
		return
	}
	rc.Control(func(fd uintptr) {
		syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout, int(d/time.Millisecond))
	})
}
