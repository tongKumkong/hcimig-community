package inventory

import (
	"bufio"
	"io"
	"sort"
	"strconv"
	"strings"
)

// Listen is a TCP port on which the running system takes connections from
// other machines, and the program that holds it ("sqlservr"). The manager
// asks whether the ports that accepted before the cutover accept again
// after it, so nobody has to keep a list of programs.
type Listen struct {
	Port int    `json:"port"`
	By   string `json:"by,omitempty"`
	// Unit: the service it runs in or was started by, or the login or session
	// it was started in ("session-4.scope", on Windows "session-2"). Empty
	// where that is not known, and for the services in Windows' svchost.
	Unit string `json:"unit,omitempty"`
}

// maxListens bounds what one machine reports.
const maxListens = 64

// FixedListens sorts them, names each port once, and leaves out the ports
// between from and to: the system hands those out by itself, and a program
// that asked for "any port" has another one after the next start.
func FixedListens(all []Listen, from, to int) []Listen {
	by := map[int]Listen{}
	var ports []int
	for _, l := range all {
		if l.Port <= 0 || l.Port >= from && l.Port <= to {
			continue
		}
		if have, ok := by[l.Port]; !ok {
			ports = append(ports, l.Port)
		} else if have.By != "" {
			continue
		}
		by[l.Port] = l
	}
	sort.Ints(ports)
	if len(ports) > maxListens {
		ports = ports[:maxListens]
	}
	var out []Listen
	for _, p := range ports {
		out = append(out, by[p])
	}
	return out
}

// ProcListens reads /proc/net/tcp or tcp6: the socket inode of every
// listener other machines can reach, with its port. The kernel puts the
// listeners first (older ones with half-open connections, state 03, between
// them), so the read ends at the first line of another state: a server with
// a hundred thousand connections is not made to list them all.
func ProcListens(r io.Reader, ports map[string]int) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || f[0] == "sl" {
			continue
		}
		if f[3] == "03" {
			continue
		}
		if f[3] != "0A" {
			return
		}
		i := strings.LastIndexByte(f[1], ':')
		if i < 0 || procLoopback(f[1][:i]) {
			continue
		}
		if p, err := strconv.ParseUint(f[1][i+1:], 16, 16); err == nil {
			ports[f[9]] = int(p)
		}
	}
}

// procLoopback: an address that only this machine reaches, as
// /proc/net/tcp writes it: 32-bit words in the byte order of the machine,
// little-endian on every one hcimig runs on (127.0.0.1 is 0100007F).
func procLoopback(a string) bool {
	if a == "00000000000000000000000001000000" {
		return true
	}
	a = strings.TrimPrefix(a, "0000000000000000FFFF0000")
	return len(a) == 8 && strings.HasSuffix(a, "7F")
}

// Program is one that serves other machines, with its ports.
type Program struct {
	By, Unit string
	Ports    []int
}

// Programs puts the ports of one program together; the same program in two
// units is two. Ports that no program holds (the kernel's own) are left out.
func Programs(listens []Listen) (out []Program) {
	at := map[string]int{}
	for _, l := range listens {
		if l.By == "" {
			continue
		}
		k := l.Unit + "/" + l.By
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, Program{By: l.By, Unit: l.Unit})
		}
		out[i].Ports = append(out[i].Ports, l.Port)
	}
	return out
}

// Named: "java, port 8080, 8443".
func (p Program) Named() string {
	s := p.By + ", port "
	for i, n := range p.Ports {
		if i > 0 {
			s += ", "
		}
		s += strconv.Itoa(n)
	}
	return s
}

// ownPrograms: what serves other machines on a system that nobody has put to
// a use yet, by the names of Windows and Linux; hcimig's own; and what
// belongs to a role that is told by itself (roles.go).
var ownPrograms = []string{
	"System", "svchost", "lsass", "services", "wininit", "spoolsv",
	"sshd*", "systemd*", "init", "rpcbind", "rpc.*", "hcimig*",
	"dns", "dfsrs", "Microsoft.ActiveDirectory.WebServices", "certsrv", "dsamain", "wins", "clussvc",
	"sqlservr", "sqlbrowser", "MSExchange*", "Microsoft.Exchange.*", "EdgeTransport", "tnslsnr",
}

// OwnProgram: is that one of them?
func OwnProgram(name string) bool {
	for _, p := range ownPrograms {
		if matchName(strings.ToLower(p), strings.ToLower(name)) {
			return true
		}
	}
	return InterestingProc(name)
}
