package inventory

import (
	"bufio"
	"encoding/hex"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
)

// Conn is a TCP connection of a program with another machine: its own port, and
// the other end.
type Conn struct {
	Own  int
	Far  string // the address, without the port
	Port int
}

// DialledTo: the machines a program opened connections to: those whose port here is
// none that it listens on. A MySQL, a MongoDB or the part of a PostgreSQL that
// receives changes connects to nothing but servers of its own kind. at: only those
// at one of these ports, for a program that also asks others (nil: at any).
func DialledTo(conns []Conn, listens, at map[int]bool) (out []string) {
	for _, c := range conns {
		if !listens[c.Own] && (at == nil || at[c.Port]) && c.Far != "" && !contains(out, c.Far) {
			out = append(out, c.Far)
		}
	}
	sort.Strings(out)
	return out
}

// OraclePort: where an Oracle's listener takes connections as shipped. It is a
// program of its own, often under another account.
const OraclePort = 1521

// PartnerPort: the machines that a SQL Server is connected with at a port that it
// has for other servers (mirroring, an availability group), and that port. Clients,
// and servers that ask one another for data, use the ports for clients.
func PartnerPort(conns []Conn, listens, clients map[int]bool) (with []string, port int) {
	for _, c := range conns {
		p := c.Own
		if !listens[p] {
			p = c.Port
		}
		if listens[p] && !clients[p] && c.Far != "" && !contains(with, c.Far) {
			with, port = append(with, c.Far), p
		}
	}
	sort.Strings(with)
	return with, port
}

// ProcConns reads /proc/<pid>/net/tcp or tcp6 for the sockets that are mine, by the
// account that has them and by their inodes: the ports they listen on, and the
// connections that stand.
func ProcConns(r io.Reader, mine func(uid, inode string) bool, listens map[int]bool) (out []Conn) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || f[3] != "0A" && f[3] != "01" || !mine(f[7], f[9]) {
			continue
		}
		_, own := procAddr(f[1])
		if f[3] == "0A" {
			listens[own] = true
			continue
		}
		far, port := procAddr(f[2])
		if far == nil || far.IsLoopback() || f[1][:strings.LastIndexByte(f[1], ':')] == f[2][:strings.LastIndexByte(f[2], ':')] {
			continue // with itself
		}
		out = append(out, Conn{Own: own, Far: far.String(), Port: port})
	}
	return out
}

// procAddr: an address as /proc/net/tcp writes it, in 32-bit words of the byte
// order of the machine (procLoopback), and its port.
func procAddr(s string) (net.IP, int) {
	a, p, ok := strings.Cut(s, ":")
	b, err := hex.DecodeString(a)
	port, perr := strconv.ParseUint(p, 16, 16)
	if !ok || err != nil || perr != nil || len(b) != 4 && len(b) != 16 {
		return nil, 0
	}
	for i := 0; i < len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	return net.IP(b), int(port)
}
