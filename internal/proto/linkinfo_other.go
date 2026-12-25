//go:build !linux || !(amd64 || arm64)

package proto

import "net"

// newLinkKernel: only Linux says enough about a connection (LinkTuner).
func newLinkKernel(tc *net.TCPConn) linkKernel { return nil }
