package iscsi

import (
	"encoding/binary"
	"io"
)

// Opcodes (RFC 7143 section 11.1.1). Only the ones this initiator sends or
// expects to receive are listed. There is deliberately no SCSI Data-Out
// opcode here: this package never sends write data.
const (
	opNOPOut    = 0x00
	opSCSICmd   = 0x01
	opLoginReq  = 0x03
	opTextReq   = 0x04
	opLogoutReq = 0x06

	opNOPIn        = 0x20
	opSCSIResp     = 0x21
	opTaskMgmtResp = 0x22
	opLoginResp    = 0x23
	opTextResp     = 0x24
	opDataIn       = 0x25
	opLogoutResp   = 0x26
	opR2T          = 0x31
	opAsync        = 0x32
	opReject       = 0x3f
)

const (
	bhsLen      = 48
	reservedTag = 0xffffffff

	flagImmediate = 0x40 // byte 0: immediate delivery

	// Byte 1 flags.
	flagFinal    = 0x80 // F: last PDU of a sequence
	flagTransit  = 0x80 // T: login stage transition
	flagContinue = 0x40 // C: login or text data continues in the next PDU
	flagRead     = 0x40 // R: SCSI command expects Data-In
	flagOverflow = 0x04 // O: residual overflow
	flagUnder    = 0x02 // U: residual underflow
	flagStatus   = 0x01 // S: this Data-In carries the command status
	attrSimple   = 0x01 // SCSI task attribute SIMPLE

	// maxText caps what we collect from a multi-PDU login or text exchange,
	// so a broken target cannot make us allocate without bound.
	maxText = 16 << 20
)

// pdu is one iSCSI PDU: the 48-byte basic header segment and the data
// segment. Additional header segments are skipped when reading and never
// sent. Digests are never negotiated.
type pdu struct {
	bhs  [bhsLen]byte
	data []byte
}

func (p *pdu) opcode() byte            { return p.bhs[0] & 0x3f }
func (p *pdu) flags() byte             { return p.bhs[1] }
func (p *pdu) u32(off int) uint32      { return binary.BigEndian.Uint32(p.bhs[off:]) }
func (p *pdu) put32(off int, v uint32) { binary.BigEndian.PutUint32(p.bhs[off:], v) }
func (p *pdu) itt() uint32             { return p.u32(16) }
func (p *pdu) put16(off int, v uint16) { binary.BigEndian.PutUint16(p.bhs[off:], v) }
func (p *pdu) u16(off int) uint16      { return binary.BigEndian.Uint16(p.bhs[off:]) }
func pad4(n int) int                   { return (4 - n%4) % 4 }
func be32(b []byte) uint32             { return binary.BigEndian.Uint32(b) }
func be64(b []byte) uint64             { return binary.BigEndian.Uint64(b) }

// marshal returns the PDU as it goes on the wire, with the data segment
// length filled in and the data padded to a multiple of four bytes.
func (p *pdu) marshal() []byte {
	n := len(p.data)
	p.bhs[4] = 0 // no additional header segments
	p.bhs[5] = byte(n >> 16)
	p.bhs[6] = byte(n >> 8)
	p.bhs[7] = byte(n)
	out := make([]byte, bhsLen+n+pad4(n))
	copy(out, p.bhs[:])
	copy(out[bhsLen:], p.data)
	return out
}

// readPDU reads one PDU. The data segment is read into *scratch, which is
// grown when needed and reused by the next call: a caller that keeps the
// data after the next read must copy it.
func readPDU(r io.Reader, scratch *[]byte) (pdu, error) {
	var p pdu
	if _, err := io.ReadFull(r, p.bhs[:]); err != nil {
		return p, err
	}
	ahs := int(p.bhs[4]) * 4
	dsl := int(p.bhs[5])<<16 | int(p.bhs[6])<<8 | int(p.bhs[7])
	total := ahs + dsl + pad4(dsl)
	if cap(*scratch) < total {
		*scratch = make([]byte, total)
	}
	buf := (*scratch)[:total]
	if _, err := io.ReadFull(r, buf); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return p, err
	}
	p.data = buf[ahs : ahs+dsl]
	return p, nil
}

// snLess compares two sequence numbers with serial number arithmetic
// (RFC 1982, 32 bits), as RFC 7143 requires for CmdSN and StatSN.
func snLess(a, b uint32) bool { return a != b && int32(a-b) < 0 }

// encodeLUN writes a LUN number into the 8-byte LUN field. Numbers below
// 256 use peripheral device addressing and numbers below 16384 flat space
// addressing (SAM-5), as Linux does. Larger values are taken to be a raw
// 8-byte LUN structure, as decodeLUN returns it for formats it does not
// turn into a number.
func encodeLUN(dst []byte, lun uint64) {
	for i := 0; i < 8; i++ {
		dst[i] = 0
	}
	switch {
	case lun < 256:
		dst[1] = byte(lun)
	case lun < 16384:
		dst[0] = 0x40 | byte(lun>>8)
		dst[1] = byte(lun)
	default:
		binary.BigEndian.PutUint64(dst, lun)
	}
}

// decodeLUN turns an 8-byte LUN structure from REPORT LUNS into a number
// when it is a single-level peripheral (bus 0) or flat space address, which
// is what disk targets use. Anything else is returned as the raw 8 bytes,
// which encodeLUN sends back unchanged.
func decodeLUN(b []byte) uint64 {
	raw := be64(b)
	if raw&0x0000ffffffffffff == 0 {
		switch b[0] >> 6 {
		case 0:
			if b[0]&0x3f == 0 {
				return uint64(b[1])
			}
		case 1:
			return uint64(b[0]&0x3f)<<8 | uint64(b[1])
		}
	}
	return raw
}
