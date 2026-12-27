// Package sockets reads this system's own tables of its sockets: which ports it
// has open to other machines, and who is connected to it. The agent on a source
// reads them, and so does the small report program in a new VM
// (cmd/hcimig-report).
//
// Nothing is connected to and no packet is looked at. No driver or kernel module
// is loaded: Linux has a faster way to the same tables (sock_diag), but the first
// question there can make the kernel load a module. Only a source that leaves its
// network has some of its connections closed (hangup.go).
package sockets

import "net/netip"

// Port is one that is open to other machines.
type Port struct {
	UDP  bool
	Port int
	// Owner: whose it is: on Linux the socket's inode, by which its process is
	// found (/proc/<pid>/fd), on Windows the process id.
	Owner uint64
	row   []byte // Windows' own row of it (Service)
}

// Conn is a TCP connection with another machine.
type Conn struct {
	Own, Far netip.AddrPort
	State    State
	Owner    uint64
}

// State is how far a connection is.
type State byte

const (
	Over   State = iota // it was there, and is being closed
	Up                  // it stands
	Trying              // this machine asks for it and has no answer yet
)

// elsewhere: a connection between two addresses that are both this machine's says
// nothing of others.
func elsewhere(own, far netip.AddrPort) bool {
	a := far.Addr()
	return a.IsValid() && !a.IsUnspecified() && !a.IsLoopback() && a != own.Addr()
}
