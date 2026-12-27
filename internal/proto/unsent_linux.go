//go:build linux

package proto

import (
	"net"
	"syscall"
)

// tcpNotSentLowat is TCP_NOTSENT_LOWAT (linux/tcp.h; since Linux 3.12; not in
// package syscall).
const tcpNotSentLowat = 25

// setUnsent: the kernel takes data for tc only while it holds less than n bytes
// that it has not sent yet (0: as much as its buffer takes, which is megabytes).
// Best effort.
func setUnsent(tc *net.TCPConn, n int) {
	rc, err := tc.SyscallConn()
	if err != nil {
		return
	}
	rc.Control(func(fd uintptr) {
		syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpNotSentLowat, n)
	})
}
