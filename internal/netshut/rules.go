// Package netshut shuts a running Windows off the network for everything but
// hcimig, for as long as the process that asked for it lives.
//
// A Windows read by its own agent cannot pause its writes: from the shadow
// copy of the final copy until it is off, what its programs confirm to their
// clients is on no copy. With its network shut before the shadow copy is
// made, nobody can be told anything any more that the new VM does not have.
//
// It is done with Windows' own filtering platform (WFP), in a dynamic
// session: Windows deletes what such a session added when it ends, and it
// ends with its process, however that ends ("Object Management" in the WFP
// documentation). Nothing is written to the registry, to a firewall's rules or
// to a card, and a restart finds nothing. To make that hold also for a
// program that hangs, the session lies in a process of its own that gives up
// when it is not told to go on (Serve).
//
// Only for the last seconds that is not enough. Told to go down, Windows ends
// this process before its services, and the file shares last until its kernel
// ends: on the lab, 2026-12-25, clients were served and confirmed for eight
// seconds more. So once Windows has taken the order to shut down, the same rules
// are added a second time without a tie to the process (Block.Stay). Such rules
// are Windows' "static" ones: they are gone when Windows is down, and the start
// after it finds nothing. If it does not go down after all, they are deleted, by
// names that every hcimig knows (Clear).
//
// The rules are at the four layers at which Windows authorizes connections
// (ALE). A change there makes it judge the connections that exist, too, with
// the next packet of each ("ALE Reauthorization"), so an open session is cut
// like a new one. That holds for TCP. A UDP service went on serving a client it
// had talked to before for as long as the machine ran (Server 2025, 2026-12-25),
// so UDP is also stopped where every packet passes (the transport layers).
package netshut

import (
	"net"
	"strconv"
	"strings"
)

// Plan is what goes through while the network is shut, besides what every
// machine needs to stay on its network (rules).
type Plan struct {
	// Program: the file of the program whose own connections go out (hcimig's:
	// the manager, a proxy, the relay, the new VM).
	Program string `json:"program"`
	// LetIn: the addresses that may connect to this machine, at LookPorts: the
	// manager's. It looks whether the machine still answers before it starts
	// the new VM with its addresses.
	LetIn []string `json:"let_in,omitempty"`
	// Servers: file servers this machine is connected to now ("192.0.2.5:445").
	// Its open files there are its own and stay open.
	Servers []string `json:"servers,omitempty"`
}

// LookPorts are where the manager's look is let in: remote desktop, RPC's list
// of services, remote management. Not where a client stores anything: the
// manager's address can be a client's too (a server with other tasks, a proxy or
// an address translation that others come through), and what this machine
// confirmed to it would be on no copy.
var LookPorts = []int{3389, 135, 5985}

// Block is a network that is shut.
type Block interface {
	// Holds returns nil when Windows says that it still has what shuts it.
	Holds() error
	// Stay has it stay shut when this process ends, until Windows is down.
	Stay() error
	// Open opens it. An error: it does not open before the next start.
	Open() error
}

// The names of what Stay adds: always the same, so that any later process can
// take it away.
var stayLayer = parseGUID("6a2f7c1e-4b0d-4d6e-9d35-1f0c5a7e2b80")

func stayRule(i int) guid {
	g := stayLayer
	g.a += uint32(i) + 1
	return g
}

type guid struct {
	a    uint32
	b, c uint16
	d    [8]byte
}

// parseGUID reads "c38d57d1-05a7-4c33-904f-7fbceee60e82", the form in which
// Windows' headers and tools print one.
func parseGUID(s string) (g guid) {
	h := strings.ReplaceAll(s, "-", "")
	n := func(from, to int) uint64 {
		v, err := strconv.ParseUint(h[from:to], 16, 32)
		if err != nil {
			panic("netshut: " + s)
		}
		return v
	}
	g.a, g.b, g.c = uint32(n(0, 8)), uint16(n(8, 12)), uint16(n(12, 16))
	for i := range g.d {
		g.d[i] = byte(n(16+2*i, 18+2*i))
	}
	return g
}

// From fwpmu.h.
var (
	layerConnect4 = parseGUID("c38d57d1-05a7-4c33-904f-7fbceee60e82") // FWPM_LAYER_ALE_AUTH_CONNECT_V4
	layerConnect6 = parseGUID("4a72393b-319f-44bc-84c3-ba54dcb3b6b4") // FWPM_LAYER_ALE_AUTH_CONNECT_V6
	layerAccept4  = parseGUID("e1cd9fe7-f4b5-4273-96c0-592e487b8650") // FWPM_LAYER_ALE_AUTH_RECV_ACCEPT_V4
	layerAccept6  = parseGUID("a3b42c97-9f04-4672-b87e-cee9c483257f") // FWPM_LAYER_ALE_AUTH_RECV_ACCEPT_V6
	layerIn4      = parseGUID("5926dfc8-e3cf-4426-a283-dc393f5d0f9d") // FWPM_LAYER_INBOUND_TRANSPORT_V4
	layerIn6      = parseGUID("634a869f-fc23-4b90-b0c1-bf620a36ae6f") // FWPM_LAYER_INBOUND_TRANSPORT_V6
	layerOut4     = parseGUID("09e61aea-d214-46e2-9b21-b26b0b2f28c8") // FWPM_LAYER_OUTBOUND_TRANSPORT_V4
	layerOut6     = parseGUID("e1735bde-013f-4655-b351-a49e15762df0") // FWPM_LAYER_OUTBOUND_TRANSPORT_V6

	ifFlags      = parseGUID("632ce23b-5167-435c-86d7-e903684aa80c") // FWPM_CONDITION_FLAGS
	ifProtocol   = parseGUID("3971ef2b-623e-4f9a-8cb1-6e79b806b9a7") // FWPM_CONDITION_IP_PROTOCOL
	ifLocalPort  = parseGUID("0c1ba1af-5765-453f-af22-a8f791ac775b") // FWPM_CONDITION_IP_LOCAL_PORT
	ifRemotePort = parseGUID("c35a604d-d22b-4e1a-91b4-68f674ee674b") // FWPM_CONDITION_IP_REMOTE_PORT
	ifRemoteAddr = parseGUID("b235ae9a-1d64-49b8-a44c-5ff3d9095045") // FWPM_CONDITION_IP_REMOTE_ADDRESS
	ifProgram    = parseGUID("d78e1e87-8644-4ea5-9437-d809ecefc971") // FWPM_CONDITION_ALE_APP_ID
)

// From fwptypes.h: FWP_DATA_TYPE and FWP_MATCH_TYPE, counted as they stand
// there, and the values of the actions and flags.
const (
	typeUint8     = 1
	typeUint16    = 2
	typeUint32    = 3
	typeByteArr16 = 11
	typeByteBlob  = 12

	matchEqual       = 0
	matchFlagsAllSet = 6

	actionBlock  = 0x1001
	actionPermit = 0x1002

	flagIsLoopback     = 0x1
	sessionFlagDynamic = 0x1
)

const (
	protoICMP   = 1
	protoTCP    = 6
	protoUDP    = 17
	protoICMPv6 = 58
)

// cond is one condition of a rule. All of a rule's conditions must hold. (No
// rule names one field twice: Windows 7 and later take that for "or".)
type cond struct {
	field guid
	match uint32
	kind  uint32
	num   uint32 // the value, for the numbers
	bytes []byte // what the value points at, for the others
}

type rule struct {
	name   string
	layer  guid
	permit bool
	conds  []cond
}

func num(field guid, kind uint32, v int) cond { return cond{field: field, kind: kind, num: uint32(v)} }
func proto(p int) cond                        { return num(ifProtocol, typeUint8, p) }

// remote is the condition for an address of the other side at a layer of
// IPv4 or of IPv6. Numbers are in the machine's own byte order there. A
// socket that serves both families is judged at the IPv6 layers, with an
// IPv4 address in its mapped form.
func remote(ip net.IP, v6 bool) cond {
	if v4 := ip.To4(); v4 != nil && !v6 {
		return cond{field: ifRemoteAddr, kind: typeUint32, num: uint32(v4[0])<<24 | uint32(v4[1])<<16 | uint32(v4[2])<<8 | uint32(v4[3])}
	}
	return cond{field: ifRemoteAddr, kind: typeByteArr16, bytes: append([]byte(nil), ip.To16()...)}
}

// rules are the plan's, those that let something through first. program is
// what Windows calls the program's file (an app id).
func (p Plan) rules(program []byte) []rule {
	var out []rule
	permit := func(name string, layers []guid, conds ...cond) {
		for _, l := range layers {
			out = append(out, rule{name: "hcimig: " + name, layer: l, permit: true, conds: conds})
		}
	}
	all := []guid{layerConnect4, layerConnect6, layerAccept4, layerAccept6}
	outward := []guid{layerConnect4, layerConnect6}
	with := func(a, b []guid) []guid { return append(append([]guid(nil), a...), b...) }
	packets4, packets6 := []guid{layerIn4, layerOut4}, []guid{layerIn6, layerOut6}
	packets := with(packets4, packets6)

	permit("this machine to itself", with(all, packets), cond{field: ifFlags, match: matchFlagsAllSet, kind: typeUint32, num: flagIsLoopback})
	permit("hcimig's own connections", outward, cond{field: ifProgram, kind: typeByteBlob, bytes: program})
	// Names, the machine's address, and the messages without which IPv6 finds
	// no neighbour. None of them is a program's work for a client.
	permit("name lookups", with(outward, packets), proto(protoUDP), num(ifRemotePort, typeUint16, 53))
	permit("name lookups", outward, proto(protoTCP), num(ifRemotePort, typeUint16, 53))
	permit("this machine's address (DHCP)", with([]guid{layerConnect4, layerAccept4}, packets4), proto(protoUDP), num(ifLocalPort, typeUint16, 68), num(ifRemotePort, typeUint16, 67))
	permit("this machine's address (DHCPv6)", with([]guid{layerConnect6, layerAccept6}, packets6), proto(protoUDP), num(ifLocalPort, typeUint16, 546), num(ifRemotePort, typeUint16, 547))
	permit("ICMP", []guid{layerConnect4, layerAccept4}, proto(protoICMP))
	permit("ICMPv6", []guid{layerConnect6, layerAccept6}, proto(protoICMPv6))
	for _, a := range p.LetIn {
		ip := net.ParseIP(a)
		if ip == nil || ip.IsUnspecified() {
			continue
		}
		for _, port := range LookPorts {
			at := num(ifLocalPort, typeUint16, port)
			if ip.To4() != nil {
				permit("the manager's look at this machine", []guid{layerAccept4}, proto(protoTCP), remote(ip, false), at)
			}
			permit("the manager's look at this machine", []guid{layerAccept6}, proto(protoTCP), remote(ip, true), at)
		}
	}
	for _, s := range p.Servers {
		host, port, err := net.SplitHostPort(s)
		n, perr := strconv.Atoi(port)
		ip := net.ParseIP(host)
		if err != nil || perr != nil || n <= 0 || n > 65535 || ip == nil {
			continue
		}
		if ip.To4() != nil {
			permit("a file server this machine is connected to", []guid{layerConnect4}, proto(protoTCP), remote(ip, false), num(ifRemotePort, typeUint16, n))
		}
		permit("a file server this machine is connected to", []guid{layerConnect6}, proto(protoTCP), remote(ip, true), num(ifRemotePort, typeUint16, n))
	}
	for _, l := range all {
		out = append(out, rule{name: "hcimig: shut for the final copy", layer: l})
	}
	for _, l := range packets {
		out = append(out, rule{name: "hcimig: shut for the final copy (UDP)", layer: l, conds: []cond{proto(protoUDP)}})
	}
	return out
}
