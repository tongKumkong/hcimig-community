package inventory

import (
	"sort"
	"strconv"
	"strings"
)

// Listen is a port on which the running system takes connections (TCP) or
// packets (UDP) from other machines, and the program that holds it
// ("sqlservr"). The manager asks whether the TCP ports that accepted before the
// cutover accept again after it, so nobody has to keep a list of programs. Most
// services on UDP answer nobody who does not know their secret: there the new
// system itself says which are open again.
type Listen struct {
	Port int    `json:"port"`
	UDP  bool   `json:"udp,omitempty"`
	By   string `json:"by,omitempty"`
	// Unit: the service it runs in or was started by, or the login or session
	// it was started in ("session-4.scope", on Windows "session-2"). Empty
	// where that is not known, and for the services in Windows' svchost.
	Unit string `json:"unit,omitempty"`
}

// Number: "443", "514/udp".
func (l Listen) Number() string {
	if l.UDP {
		return strconv.Itoa(l.Port) + "/udp"
	}
	return strconv.Itoa(l.Port)
}

// Serves: all that the machine has open to others, TCP first.
func (m *Machine) Serves() []Listen {
	return append(m.Listens[:len(m.Listens):len(m.Listens)], m.ListensUDP...)
}

// maxListens bounds what one machine reports of each.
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

// announced: UDP ports on which a system says who it is or asks for an address of its
// own (DHCP's client, NetBIOS names, SSDP, web services discovery, mDNS, LLMNR), or
// tells where its programs are found (111). Nobody's work hangs on them.
var announced = map[int]bool{68: true, 111: true, 137: true, 138: true, 546: true, 1900: true, 3702: true, 5353: true, 5355: true}

// udpPool: a program with more UDP ports than this took them for its own questions, as
// a DNS server does with some thousand.
const udpPool = 64

// FixedUDP is FixedListens for UDP. A program that announces itself is left out with
// its other ports as well: they are new ones after each start, as those that programs
// of the RPC kind get. Of a pool only the well-known ports count. Never nil: that means
// that nobody looked.
func FixedUDP(all []Listen, from, to int) []Listen {
	apart, has := map[string]bool{}, map[string]map[int]bool{}
	for _, l := range all {
		if has[l.By] == nil {
			has[l.By] = map[int]bool{}
		}
		has[l.By][l.Port] = true
		apart[l.By] = apart[l.By] || announced[l.Port] || matchName("rpc.*", l.By) || matchName("hcimig*", l.By)
	}
	var out []Listen
	for _, l := range all {
		// The kernel (on Windows "System") is many in one.
		if kernel := l.By == "" || l.By == "System"; announced[l.Port] || !kernel && (apart[l.By] || l.Port >= 1024 && len(has[l.By]) > udpPool) {
			continue
		}
		l.UDP = true
		out = append(out, l)
	}
	return append([]Listen{}, FixedListens(out, from, to)...)
}

// OpenPorts is what the system of a new VM says it has open to other machines
// (cmd/hcimig-report, look).
type OpenPorts struct {
	TCP []Listen `json:"tcp,omitempty"`
	UDP []Listen `json:"udp,omitempty"`
}

// Program is one that serves other machines, with its ports.
type Program struct {
	By, Unit string
	Ports    []string // "443", "514/udp"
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
		out[i].Ports = append(out[i].Ports, l.Number())
	}
	return out
}

// Named: "java, port 8080, 8443".
func (p Program) Named() string { return p.By + ", port " + strings.Join(p.Ports, ", ") }

// ownPrograms: what serves other machines on a system that nobody has put to
// a use yet, by the names of Windows and Linux; hcimig's own; and what
// belongs to a role of Windows that is told by itself (roles.go).
var ownPrograms = []string{
	"System", "svchost", "lsass", "services", "wininit", "spoolsv",
	"sshd*", "systemd*", "init", "rpcbind", "rpc.*", "hcimig*",
	"dns", "dfsrs", "Microsoft.ActiveDirectory.WebServices", "certsrv", "dsamain", "wins", "clussvc",
	"sqlservr", "sqlbrowser", "MSExchange*", "Microsoft.Exchange.*", "EdgeTransport", "tnslsnr",
}

// OwnProgram: is that one of them, or told by one of the machine's roles? (An older
// agent finds no role for a database server on Windows.)
func OwnProgram(name string, roles []Role) bool {
	name = strings.ToLower(name)
	for _, p := range ownPrograms {
		if matchName(strings.ToLower(p), name) {
			return true
		}
	}
	for _, r := range roles {
		if r.Kind == RoleLicence && (LicenceProc(name) || licenceWord(name) || KMSProgram(name)) {
			return true
		}
	}
	for _, d := range databases {
		if matchAny(d.procs, name) || matchAny(d.win, name) {
			for _, r := range roles {
				if r.Kind == d.kind && r.Name == d.name {
					return true
				}
			}
		}
	}
	return false
}

// ServesOthers: is this role a database, or shared folders, that programs on other
// machines work with? listens: what the running system serves to them; empty when that
// is not known, and then a database counts as one that is.
func ServesOthers(r Role, listens []Listen) bool {
	switch {
	case r.State == RoleStopped, r.Kind == RoleEtcd:
		return false
	case r.Kind == RoleFiles:
		return true
	case r.Kind == RoleSQL:
		// Not of the one in Windows, which takes nobody from elsewhere. The port of any
		// other can be one that the system hands out, which is not among them.
		return !strings.HasPrefix(strings.ToUpper(r.Name), "MICROSOFT##")
	}
	for _, d := range databases {
		if d.kind != r.Kind || d.name != r.Name {
			continue
		}
		for _, l := range listens {
			by := strings.ToLower(l.By)
			if matchAny(d.procs, by) || matchAny(d.win, by) || d.kind == RoleOracle && by == "tnslsnr" {
				return true
			}
		}
		return len(listens) == 0
	}
	return false
}
