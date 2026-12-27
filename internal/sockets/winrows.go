package sockets

import (
	"encoding/binary"
	"net/netip"
)

// Windows' rows. The tables come as a count and rows of one size; every number is
// little-endian, but a port stands in network byte order in the first two bytes of its
// four.
const (
	tcp4Row, tcp6Row = 24, 56
	// With the module that owns the socket: what names a service in svchost.
	udp4Row, udp6Row = 160, 176
	// The states of a TCP connection.
	winListen, winTrying, winHalfOpen, winEstablished = 2, 3, 4, 5
)

func winPort(b []byte) uint16 { return binary.BigEndian.Uint16(b) }

// winTCP reads one row of the listeners or the connections: state, address, port, far
// address, far port, process; of IPv6: address (16), scope, port, far address (16),
// scope, port, state, process.
func winTCP(r []byte) (state uint32, c Conn) {
	var pid uint32
	switch len(r) {
	case tcp4Row:
		state, pid = binary.LittleEndian.Uint32(r), binary.LittleEndian.Uint32(r[20:])
		c.Own = netip.AddrPortFrom(netip.AddrFrom4([4]byte(r[4:8])), winPort(r[8:]))
		c.Far = netip.AddrPortFrom(netip.AddrFrom4([4]byte(r[12:16])), winPort(r[16:]))
	case tcp6Row:
		state, pid = binary.LittleEndian.Uint32(r[48:]), binary.LittleEndian.Uint32(r[52:])
		c.Own = netip.AddrPortFrom(netip.AddrFrom16([16]byte(r[:16])).Unmap(), winPort(r[20:]))
		c.Far = netip.AddrPortFrom(netip.AddrFrom16([16]byte(r[24:40])).Unmap(), winPort(r[44:]))
	}
	c.Owner = uint64(pid)
	switch state {
	case winEstablished:
		c.State = Up
	case winTrying:
		c.State = Trying
	}
	return state, c
}

// winPorts adds the open ports of a table of TCP rows, or of UDP rows.
func winPorts(out []Port, rows [][]byte, udp bool) []Port {
	for _, r := range rows {
		var own netip.AddrPort
		p := Port{UDP: udp}
		if udp {
			own, p.Owner = winUDP(r)
			p.row = r
		} else if state, c := winTCP(r); state == winListen {
			own, p.Owner = c.Own, c.Owner
		}
		if p.Port = int(own.Port()); p.Port != 0 && !own.Addr().IsLoopback() {
			out = append(out, p)
		}
	}
	return out
}

// winConns calls each for the connections with other machines among these rows.
func winConns(rows [][]byte, each func(Conn)) {
	for _, r := range rows {
		if state, c := winTCP(r); state != winListen && state != winHalfOpen && elsewhere(c.Own, c.Far) {
			each(c)
		}
	}
}

// winUDP reads one row: address, port, process, when it was made, flags, module; of
// IPv6: address (16), scope, port, process and the same.
func winUDP(r []byte) (own netip.AddrPort, pid uint64) {
	switch len(r) {
	case udp4Row:
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte(r[:4])), winPort(r[4:])), uint64(binary.LittleEndian.Uint32(r[8:]))
	case udp6Row:
		return netip.AddrPortFrom(netip.AddrFrom16([16]byte(r[:16])).Unmap(), winPort(r[20:])), uint64(binary.LittleEndian.Uint32(r[24:]))
	}
	return own, 0
}

// winRows takes a table apart. The first row begins at first: the rows with the module
// hold numbers of eight bytes, and stand at a multiple of that.
func winRows(b []byte, first, size int) (rows [][]byte) {
	if len(b) < first {
		return nil
	}
	n := binary.LittleEndian.Uint32(b)
	for b = b[first:]; n > 0 && len(b) >= size; n-- {
		rows = append(rows, b[:size:size])
		b = b[size:]
	}
	return rows
}
