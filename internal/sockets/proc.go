package sockets

import (
	"bufio"
	"io"
	"net/netip"
	"os"
	"path/filepath"
)

// The states of a socket in /proc/net/tcp and udp.
const (
	procEstablished = 0x01
	procTrying      = 0x02
	procHalfOpen    = 0x03
	procUnconnected = 0x07 // of UDP: open, with no partner of its own
	procListen      = 0x0A
)

// PortsProc: the open ports in the tables below proc ("/proc"). The kernel puts the TCP
// listeners first (older ones with half-open connections between them), so there the
// read ends at the first line of another state: a server with a hundred thousand
// connections is not made to list them all. Of UDP a server's socket has no partner; one
// that has is a client's.
func PortsProc(proc string) (out []Port) {
	each := func(udp bool) func(procSocket) bool {
		return func(s procSocket) bool {
			switch {
			case udp && (s.state != procUnconnected || s.far.Port() != 0), s.state == procHalfOpen:
				return true
			case !udp && s.state != procListen:
				return false
			}
			if s.own.Port() != 0 && !s.own.Addr().IsLoopback() {
				out = append(out, Port{UDP: udp, Port: int(s.own.Port()), Owner: s.inode})
			}
			return true
		}
	}
	procFile(proc, "net/tcp", each(false))
	procFile(proc, "net/tcp6", each(false))
	procFile(proc, "net/udp", each(true))
	procFile(proc, "net/udp6", each(true))
	return out
}

// ConnsProc calls each for every TCP connection with another machine in the tables below
// proc.
func ConnsProc(proc string, each func(Conn)) {
	for _, f := range []string{"net/tcp", "net/tcp6"} {
		procFile(proc, f, func(s procSocket) bool {
			if s.state == procListen || s.state == procHalfOpen || !elsewhere(s.own, s.far) {
				return true
			}
			c := Conn{Own: s.own, Far: s.far, Owner: s.inode}
			switch s.state {
			case procEstablished:
				c.State = Up
			case procTrying:
				c.State = Trying
			}
			each(c)
			return true
		})
	}
}

func procFile(proc, name string, each func(procSocket) bool) {
	if f, err := os.Open(filepath.Join(proc, name)); err == nil {
		procLines(f, each)
		f.Close()
	}
}

// procSocket is one line of those files.
type procSocket struct {
	own, far netip.AddrPort
	state    byte
	inode    uint64
}

// procLines calls each for every socket until it returns false.
func procLines(r io.Reader, each func(procSocket) bool) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadSlice('\n')
		if s, ok := procLine(line); ok && !each(s) {
			return
		}
		if err != nil && err != bufio.ErrBufferFull {
			return
		}
	}
}

// procLine: its columns are number, own address, far address, state, queues, timer,
// retransmits, user, timeout, inode. The first line of a file names them.
func procLine(b []byte) (s procSocket, ok bool) {
	for col := 0; ; col++ {
		for len(b) > 0 && b[0] == ' ' {
			b = b[1:]
		}
		n := 0
		for n < len(b) && b[n] != ' ' && b[n] != '\n' {
			n++
		}
		if n == 0 {
			return s, false
		}
		f := b[:n]
		b = b[n:]
		ok = true
		switch col {
		case 1:
			s.own, ok = procAddr(f)
		case 2:
			s.far, ok = procAddr(f)
		case 3:
			var v uint64
			v, ok = hex(f)
			s.state = byte(v)
		case 9:
			for _, c := range f {
				if c < '0' || c > '9' {
					return s, false
				}
				s.inode = s.inode*10 + uint64(c-'0')
			}
			return s, true
		}
		if !ok {
			return s, false
		}
	}
}

// procAddr reads "0A0200C0:01BB". The address stands there as 32-bit words in the byte
// order of the machine, little-endian on every one hcimig runs on (127.0.0.1 is
// 0100007F). An IPv4 address of an IPv6 socket is an IPv4 address.
func procAddr(f []byte) (netip.AddrPort, bool) {
	n := len(f) - 5
	if n != 8 && n != 32 || f[n] != ':' {
		return netip.AddrPort{}, false
	}
	var a [16]byte
	for i := 0; i < n; i += 8 {
		v, ok := hex(f[i : i+8])
		if !ok {
			return netip.AddrPort{}, false
		}
		for k := 0; k < 4; k++ {
			a[i/2+k] = byte(v >> (8 * k))
		}
	}
	port, ok := hex(f[n+1:])
	if !ok {
		return netip.AddrPort{}, false
	}
	ip := netip.AddrFrom16(a).Unmap()
	if n == 8 {
		ip = netip.AddrFrom4([4]byte(a[:4]))
	}
	return netip.AddrPortFrom(ip, uint16(port)), true
}

func hex(b []byte) (v uint64, ok bool) {
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c >= 'A' && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		v = v<<4 | uint64(c)
	}
	return v, len(b) > 0
}
