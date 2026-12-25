package netshut

import "encoding/binary"

// What the calls of fwpuclnt.dll read, laid out by hand: a Go structure would
// be laid out by Go's rules, which on a 32-bit Windows are not the C
// compiler's (a 64-bit number is aligned to 4 there, and to 8 in C). So the
// same code writes both, and both are tested on any machine.

// cstruct lays out members as the C compiler for Windows does: each at the
// next multiple of its own alignment, the whole a multiple of the largest.
type cstruct struct {
	ptr   int // the size of an address: 4 or 8
	b     []byte
	align int
}

func (s *cstruct) at(align int) {
	if align > s.align {
		s.align = align
	}
	for len(s.b)%align != 0 {
		s.b = append(s.b, 0)
	}
}

func (s *cstruct) u16(v uint16) {
	s.at(2)
	s.b = append(s.b, byte(v), byte(v>>8))
}

func (s *cstruct) u32(v uint32) {
	s.at(4)
	var n [4]byte
	binary.LittleEndian.PutUint32(n[:], v)
	s.b = append(s.b, n[:]...)
}

func (s *cstruct) u64(v uint64) {
	s.at(8)
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], v)
	s.b = append(s.b, n[:]...)
}

// addr is an address, or a union whose largest member is one (a small number
// lies in its first bytes).
func (s *cstruct) addr(v uint64) {
	s.at(s.ptr)
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], v)
	s.b = append(s.b, n[:s.ptr]...)
}

func (s *cstruct) guid(g guid) {
	s.u32(g.a)
	s.u16(g.b)
	s.u16(g.c)
	s.b = append(s.b, g.d[:]...)
}

// value is FWP_VALUE0 or FWP_CONDITION_VALUE0: a type and a union of small
// numbers and addresses.
func (s *cstruct) value(kind uint32, v uint64) {
	s.at(s.ptr)
	s.u32(kind)
	s.addr(v)
}

// blob is FWP_BYTE_BLOB: a length and an address.
func (s *cstruct) blob(size uint32, addr uint64) {
	s.at(s.ptr)
	s.u32(size)
	s.addr(addr)
}

func (s *cstruct) bytes() []byte {
	s.at(s.align)
	return s.b
}

// encoder writes the structures. put stores bytes where Windows can read
// them until the call is over, and says at which address.
type encoder struct {
	ptr int
	put func(b []byte) uint64
}

// text stores a string as Windows reads one.
func (e encoder) text(s string) uint64 {
	var b []byte
	for _, r := range s { // hcimig's own names: ASCII
		b = append(b, byte(r), 0)
	}
	return e.put(append(b, 0, 0))
}

// session is FWPM_SESSION0. What a dynamic one adds goes with it; what another
// adds stays until it is deleted, or Windows goes down.
func (e encoder) session(dynamic bool) []byte {
	var flags uint32
	if dynamic {
		flags = sessionFlagDynamic
	}
	s := &cstruct{ptr: e.ptr}
	s.guid(guid{}) // sessionKey: made by Windows
	s.addr(e.text("hcimig"))
	s.addr(0) // description
	s.u32(flags)
	s.u32(0)  // txnWaitTimeoutInMSec: Windows' own, 15 s
	s.u32(0)  // processId
	s.addr(0) // sid
	s.addr(0) // username
	s.u32(0)  // kernelMode
	return s.bytes()
}

// sublayer is FWPM_SUBLAYER0, before every other: a block there is final
// ("Filter Arbitration"), while what it lets through can still be blocked by
// the machine's own firewall.
func (e encoder) sublayer(key guid) []byte {
	s := &cstruct{ptr: e.ptr}
	s.guid(key)
	s.addr(e.text("hcimig"))
	s.addr(0)
	s.u32(0)     // flags
	s.addr(0)    // providerKey
	s.blob(0, 0) // providerData
	s.u16(0xffff)
	return s.bytes()
}

// filter is FWPM_FILTER0 for r. key: its name (guid{}: made by Windows).
func (e encoder) filter(r rule, key, sublayer guid) []byte {
	conds := &cstruct{ptr: e.ptr}
	for _, c := range r.conds {
		conds.at(e.ptr) // FWPM_FILTER_CONDITION0
		conds.guid(c.field)
		conds.u32(c.match)
		v := uint64(c.num)
		switch c.kind {
		case typeByteArr16:
			v = e.put(c.bytes)
		case typeByteBlob:
			b := &cstruct{ptr: e.ptr}
			b.blob(uint32(len(c.bytes)), e.put(c.bytes))
			v = e.put(b.bytes())
		}
		conds.value(c.kind, v)
	}
	var at uint64
	if len(r.conds) > 0 {
		at = e.put(conds.bytes())
	}
	action, weight := uint32(actionBlock), uint64(0)
	if r.permit {
		action, weight = actionPermit, 12 // of 0 to 15: before the ones that shut
	}
	s := &cstruct{ptr: e.ptr}
	s.guid(key)
	s.addr(e.text(r.name))
	s.addr(0)
	s.u32(0)     // flags
	s.addr(0)    // providerKey
	s.blob(0, 0) // providerData
	s.guid(r.layer)
	s.guid(sublayer)
	s.value(typeUint8, weight)
	s.u32(uint32(len(r.conds)))
	s.addr(at)
	s.u32(action) // FWPM_ACTION0: the type, and a callout's key
	s.guid(guid{})
	s.u64(0) // rawContext or providerContextKey
	s.u64(0)
	s.addr(0)     // reserved
	s.u64(0)      // filterId
	s.value(0, 0) // effectiveWeight
	return s.bytes()
}
