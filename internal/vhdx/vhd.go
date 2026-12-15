package vhdx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"

	"hcimig/internal/transfer"
)

// VHD (Virtual Hard Disk Image Format Specification, 2006). All integers
// are big-endian. A 512-byte footer ends the file (dynamic and
// differencing files also start with a copy of it); dynamic and
// differencing files have a 1024-byte header, a block allocation table of
// sector numbers and blocks made of a sector bitmap followed by data.

const (
	vhdFixed        = 2
	vhdDynamic      = 3
	vhdDifferencing = 4
	vhdUnused       = 0xFFFFFFFF
)

type vhdLayer struct {
	f         File
	vsize     int64
	fixed     bool
	diff      bool
	bs        int64
	bitmapLen int64
	bat       []uint32
}

// vhdChecksum is the one's complement of the byte sum, skipping the
// checksum field.
func vhdChecksum(b []byte, at int) uint32 {
	var s uint32
	for i, c := range b {
		if i >= at && i < at+4 {
			continue
		}
		s += uint32(c)
	}
	return ^s
}

func parseFooter(b []byte) error {
	if string(b[0:8]) != "conectix" {
		return errors.New("not a VHDX or VHD file (no signature)")
	}
	if vhdChecksum(b[:512], 64) != binary.BigEndian.Uint32(b[64:]) {
		return errors.New("VHD footer checksum mismatch")
	}
	return nil
}

func openVHD(f File) (layer, *layerInfo, error) {
	fsize, err := f.Size()
	if err != nil {
		return nil, nil, err
	}
	if fsize < 512 {
		return nil, nil, errors.New("not a VHDX or VHD file (too small)")
	}
	foot := make([]byte, 512)
	if err := readFull(f, foot, fsize-512); err != nil {
		return nil, nil, err
	}
	if ferr := parseFooter(foot); ferr != nil {
		// A dynamic file also has the footer at its start.
		head := make([]byte, 512)
		if err := readFull(f, head, 0); err != nil || parseFooter(head) != nil {
			return nil, nil, ferr
		}
		foot = head
	}
	l := &vhdLayer{f: f, vsize: int64(binary.BigEndian.Uint64(foot[48:]))}
	typ := binary.BigEndian.Uint32(foot[60:])
	uid := fmt.Sprintf("%X", foot[68:84])
	info := &layerInfo{format: "vhd", lss: 512, pss: 512, ids: []string{uid}}
	if l.vsize <= 0 || l.vsize%512 != 0 {
		return nil, nil, fmt.Errorf("VHD size %d is not valid", l.vsize)
	}
	switch typ {
	case vhdFixed:
		if fsize < l.vsize+511 { // some old files have a 511-byte footer
			return nil, nil, fmt.Errorf("fixed VHD of %d bytes is shorter than its disk size %d", fsize, l.vsize)
		}
		l.fixed = true
		info.kind = "fixed"
		return l, info, nil
	case vhdDynamic, vhdDifferencing:
	default:
		return nil, nil, fmt.Errorf("VHD disk type %d is not supported", typ)
	}
	l.diff = typ == vhdDifferencing
	dhOff := int64(binary.BigEndian.Uint64(foot[16:]))
	dh := make([]byte, 1024)
	if dhOff <= 0 || dhOff+1024 > fsize {
		return nil, nil, errors.New("VHD dynamic header outside the file")
	}
	if err := readFull(f, dh, dhOff); err != nil {
		return nil, nil, err
	}
	if string(dh[0:8]) != "cxsparse" {
		return nil, nil, errors.New("VHD dynamic header has no signature")
	}
	if vhdChecksum(dh, 36) != binary.BigEndian.Uint32(dh[36:]) {
		return nil, nil, errors.New("VHD dynamic header checksum mismatch")
	}
	batOff := int64(binary.BigEndian.Uint64(dh[16:]))
	n := int64(binary.BigEndian.Uint32(dh[28:]))
	l.bs = int64(binary.BigEndian.Uint32(dh[32:]))
	if l.bs < 512 || l.bs%512 != 0 || l.bs > 256*mib {
		return nil, nil, fmt.Errorf("VHD block size %d is not valid", l.bs)
	}
	if n*l.bs < l.vsize || n > 1<<26 || batOff < 0 || batOff > fsize-4*n {
		return nil, nil, errors.New("VHD block allocation table is not valid")
	}
	l.bitmapLen = ((l.bs/512+7)/8 + 511) / 512 * 512
	raw := make([]byte, 4*n)
	if err := readFull(f, raw, batOff); err != nil {
		return nil, nil, fmt.Errorf("VHD BAT: %w", err)
	}
	l.bat = make([]uint32, n)
	for i := range l.bat {
		l.bat[i] = binary.BigEndian.Uint32(raw[4*i:])
	}
	info.kind, info.blockSize = "dynamic", l.bs
	if l.diff {
		info.kind = "differencing"
		w := &identity{format: "vhd", ids: []string{fmt.Sprintf("%X", dh[40:56])}, locator: map[string]string{}}
		for i := 0; i < 8; i++ {
			e := dh[576+24*i:]
			code := string(e[0:4])
			ln := int64(binary.BigEndian.Uint32(e[8:]))
			off := int64(binary.BigEndian.Uint64(e[16:]))
			key := map[string]string{"W2ru": "relative_path", "W2ku": "absolute_win32_path"}[code]
			if key == "" || ln <= 0 || ln > 64*kib || off < 0 || off > fsize-ln || ln%2 != 0 {
				continue
			}
			b := make([]byte, ln)
			if err := readFull(f, b, off); err != nil {
				return nil, nil, fmt.Errorf("VHD parent locator: %w", err)
			}
			u := make([]uint16, ln/2)
			for k := range u {
				u[k] = binary.LittleEndian.Uint16(b[2*k:])
			}
			w.locator[key] = strings.TrimRight(string(utf16.Decode(u)), "\x00")
		}
		w.locator["parent_unique_id"] = w.ids[0]
		info.parent = w
	}
	return l, info, nil
}

func (l *vhdLayer) size() int64  { return l.vsize }
func (l *vhdLayer) close() error { return l.f.Close() }

func (l *vhdLayer) read(p []byte, off int64, parent func([]byte, int64) error) error {
	if l.fixed {
		return readFull(l.f, p, off)
	}
	for len(p) > 0 {
		blk, in := off/l.bs, off%l.bs
		n := l.bs - in
		if n > int64(len(p)) {
			n = int64(len(p))
		}
		q := p[:n]
		e := uint32(vhdUnused)
		if blk < int64(len(l.bat)) {
			e = l.bat[blk]
		}
		if e == vhdUnused {
			if l.diff {
				if err := parent(q, off); err != nil {
					return err
				}
			} else {
				zero(q)
			}
		} else if err := l.readBlock(q, blk, in, int64(e)*512, parent); err != nil {
			return err
		}
		p, off = p[n:], off+n
	}
	return nil
}

// readBlock reads part of an allocated block. A sector whose bitmap bit is
// set holds data here; one whose bit is clear reads as zeros (dynamic) or
// from the parent (differencing). Bit 7 of byte 0 is the first sector.
func (l *vhdLayer) readBlock(q []byte, blk, in, start int64, parent func([]byte, int64) error) error {
	bm := make([]byte, l.bitmapLen)
	if err := readFull(l.f, bm, start); err != nil {
		return fmt.Errorf("VHD block %d bitmap: %w", blk, err)
	}
	bit := func(s int64) bool { return bm[s/8]>>(7-uint(s%8))&1 != 0 }
	pos := int64(0)
	for pos < int64(len(q)) {
		have := bit((in + pos) / 512)
		end := pos
		for end < int64(len(q)) && bit((in+end)/512) == have {
			end = ((in+end)/512+1)*512 - in
		}
		if end > int64(len(q)) {
			end = int64(len(q))
		}
		r := q[pos:end]
		switch {
		case have:
			if err := readFull(l.f, r, start+l.bitmapLen+in+pos); err != nil {
				return fmt.Errorf("VHD block %d: %w", blk, err)
			}
		case l.diff:
			if err := parent(r, blk*l.bs+in+pos); err != nil {
				return err
			}
		default:
			zero(r)
		}
		pos = end
	}
	return nil
}

func (l *vhdLayer) allocated(out []transfer.Extent) []transfer.Extent {
	if l.fixed {
		return append(out, transfer.Extent{Offset: 0, Length: l.vsize})
	}
	for b, e := range l.bat {
		if e != vhdUnused {
			out = append(out, transfer.Extent{Offset: int64(b) * l.bs, Length: l.bs})
		}
	}
	return out
}
