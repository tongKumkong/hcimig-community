//go:build !linux

package proto

import "net"

// setUnsent: only Linux can be told that. Windows holds about as much as is on
// its way.
func setUnsent(tc *net.TCPConn, n int) {}
