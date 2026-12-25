package vhdx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"strings"
	"sync"
	"unicode/utf16"

	"hcimig/internal/transfer"
)

// VHDX layout ([MS-VHDX] 2.1-2.6). All integers are little-endian.
const (
	kib = 1024
	mib = 1024 * kib

	hdr1Off, hdr2Off = 64 * kib, 128 * kib
	hdrSize          = 4 * kib
	rt1Off, rt2Off   = 192 * kib, 256 * kib
	rtSize           = 64 * kib

	// Payload block states (BAT entry bits 0-2).
	pbNotPresent       = 0
	pbUndefined        = 1
	pbZero             = 2
	pbUnmapped         = 3
	pbUnmappedDraft    = 5 // the same by draft 0.95 of the format; 1.00 leaves 5 undefined
	pbFullyPresent     = 6
	pbPartiallyPresent = 7
	// Sector bitmap block states.
	sbNotPresent = 0
	sbPresent    = 6

	sectorBitmapSize = 1 * mib
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// GUIDs as written in the specification.
var (
	guidBAT          = "2DC27766-F623-4200-9D64-115E9BFD4A08"
	guidMetadata     = "8B7CA206-4790-4B9A-B8FE-575F050F886E"
	guidFileParams   = "CAA16737-FA36-4D43-B3B6-33F0AA44E76B"
	guidVirtSize     = "2FA54224-CD1B-4876-B211-5DBED83BF4B8"
	guidPage83       = "BECA12AB-B2E6-4523-93EF-C309E000C746"
	guidLogicalSS    = "8141BF1D-A96F-4709-BA47-F233A8FAAB5F"
	guidPhysicalSS   = "CDA348C7-445D-4471-9CC9-E9885251C556"
	guidParentLoc    = "A8D35F2D-B30B-454D-ABF7-D3D84834AB0C"
	guidVHDXLocator  = "B04AEFB7-D19E-4A81-B789-25B8E9445913"
	guidZero         = "00000000-0000-0000-0000-000000000000"
	metadataItemFlag = struct{ user, virtualDisk, required uint32 }{1, 2, 4}
)

// guidString formats a GUID stored in Microsoft's mixed-endian layout.
func guidString(b []byte) string {
	return fmt.Sprintf("%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X",
		binary.LittleEndian.Uint32(b[0:]), binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:]),
		b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15])
}

func checksumOK(b []byte, at int) bool {
	want := binary.LittleEndian.Uint32(b[at:])
	c := make([]byte, len(b))
	copy(c, b)
	binary.LittleEndian.PutUint32(c[at:], 0)
	return crc32.Checksum(c, castagnoli) == want
}

type vhdxHeader struct {
	seq           uint64
	dataWriteGUID string
	logGUID       string
}

func parseHeader(b []byte) (*vhdxHeader, error) {
	if string(b[0:4]) != "head" {
		return nil, errors.New("no header signature")
	}
	if !checksumOK(b, 4) {
		return nil, errors.New("header checksum mismatch")
	}
	h := &vhdxHeader{seq: binary.LittleEndian.Uint64(b[8:]), dataWriteGUID: guidString(b[32:48]), logGUID: guidString(b[48:64])}
	if v := binary.LittleEndian.Uint16(b[66:]); v != 1 {
		return nil, fmt.Errorf("header version %d (only 1 is defined)", v)
	}
	return h, nil
}

type vhdxLayer struct {
	f           File
	vsize       int64
	bs          int64 // block size
	lss         int
	chunkRatio  int64
	hasParent   bool
	bat         []uint64
	sbMu        sync.Mutex
	sectorBmaps map[int64][]byte // chunk -> sector bitmap block
}

func openVHDX(f File) (layer, *layerInfo, error) {
	fsize, err := f.Size()
	if err != nil {
		return nil, nil, err
	}
	// Headers: the valid one with the higher sequence number is current.
	var cur *vhdxHeader
	var probs []string
	for _, off := range []int64{hdr1Off, hdr2Off} {
		b := make([]byte, hdrSize)
		if err := readFull(f, b, off); err != nil {
			probs = append(probs, fmt.Sprintf("header at %d: %v", off, err))
			continue
		}
		h, err := parseHeader(b)
		if err != nil {
			probs = append(probs, fmt.Sprintf("header at %d: %v", off, err))
			continue
		}
		if cur == nil || h.seq > cur.seq {
			cur = h
		}
	}
	if cur == nil {
		return nil, nil, fmt.Errorf("no valid VHDX header (%s)", strings.Join(probs, "; "))
	}
	if cur.logGUID != guidZero {
		return nil, nil, fmt.Errorf("%w (log GUID %s)", ErrLogNotEmpty, cur.logGUID)
	}

	// Region table: the first copy with a good checksum.
	var batOff, batLen, mdOff, mdLen int64
	var rtErr error
	found := false
	for _, off := range []int64{rt1Off, rt2Off} {
		b := make([]byte, rtSize)
		if err := readFull(f, b, off); err != nil {
			rtErr = err
			continue
		}
		if string(b[0:4]) != "regi" || !checksumOK(b, 4) {
			rtErr = fmt.Errorf("region table at %d: bad signature or checksum", off)
			continue
		}
		n := int(binary.LittleEndian.Uint32(b[8:]))
		if n > 2047 {
			rtErr = fmt.Errorf("region table at %d: %d entries", off, n)
			continue
		}
		batOff, batLen, mdOff, mdLen = 0, 0, 0, 0
		bad := ""
		for i := 0; i < n; i++ {
			e := b[16+32*i:]
			g := guidString(e[0:16])
			fo, ln := int64(binary.LittleEndian.Uint64(e[16:])), int64(binary.LittleEndian.Uint32(e[24:]))
			req := binary.LittleEndian.Uint32(e[28:])&1 != 0
			switch g {
			case guidBAT:
				batOff, batLen = fo, ln
			case guidMetadata:
				mdOff, mdLen = fo, ln
			default:
				if req {
					bad = "required region " + g + " is not known to this reader"
				}
			}
		}
		if bad != "" {
			return nil, nil, errors.New(bad)
		}
		found = true
		break
	}
	if !found {
		return nil, nil, fmt.Errorf("no valid region table: %v", rtErr)
	}
	if batLen == 0 || mdLen == 0 {
		return nil, nil, errors.New("region table lacks the BAT or the metadata region")
	}
	// The offsets come from the file as 64-bit numbers: a negative one, or
	// one whose end passes the file, is refused before anything is read
	// there (compared without an addition that could wrap).
	if batOff < 0 || mdOff < 0 || batLen > fsize || mdLen > fsize || batOff > fsize-batLen || mdOff > fsize-mdLen || mdLen > 64*mib || batLen > 1<<34 {
		return nil, nil, errors.New("BAT or metadata region lies outside the file")
	}
	// The metadata region starts with its 32-byte table header.
	if mdLen < 32 {
		return nil, nil, fmt.Errorf("metadata region of %d bytes is shorter than its table header", mdLen)
	}

	// Metadata.
	md := make([]byte, mdLen)
	if err := readFull(f, md, mdOff); err != nil {
		return nil, nil, fmt.Errorf("metadata region: %w", err)
	}
	if string(md[0:8]) != "metadata" {
		return nil, nil, errors.New("metadata region has no signature")
	}
	cnt := int(binary.LittleEndian.Uint16(md[10:]))
	if 32+32*cnt > len(md) {
		return nil, nil, errors.New("metadata table larger than its region")
	}
	items := map[string][]byte{}
	for i := 0; i < cnt; i++ {
		e := md[32+32*i:]
		g := guidString(e[0:16])
		io, ln := int64(binary.LittleEndian.Uint32(e[16:])), int64(binary.LittleEndian.Uint32(e[20:]))
		flags := binary.LittleEndian.Uint32(e[24:])
		switch g {
		case guidFileParams, guidVirtSize, guidPage83, guidLogicalSS, guidPhysicalSS, guidParentLoc:
		default:
			if flags&metadataItemFlag.required != 0 {
				return nil, nil, fmt.Errorf("required metadata item %s is not known to this reader", g)
			}
			continue
		}
		if ln == 0 {
			items[g] = []byte{}
			continue
		}
		if io < 0 || io+ln > int64(len(md)) {
			return nil, nil, fmt.Errorf("metadata item %s lies outside its region", g)
		}
		items[g] = md[io : io+ln]
	}
	need := func(g string, n int) ([]byte, error) {
		b, ok := items[g]
		if !ok || len(b) < n {
			return nil, fmt.Errorf("metadata item %s missing or short", g)
		}
		return b, nil
	}
	fp, err := need(guidFileParams, 8)
	if err != nil {
		return nil, nil, err
	}
	vs, err := need(guidVirtSize, 8)
	if err != nil {
		return nil, nil, err
	}
	lsb, err := need(guidLogicalSS, 4)
	if err != nil {
		return nil, nil, err
	}
	l := &vhdxLayer{f: f, bs: int64(binary.LittleEndian.Uint32(fp[0:])), vsize: int64(binary.LittleEndian.Uint64(vs)),
		lss: int(binary.LittleEndian.Uint32(lsb)), sectorBmaps: map[int64][]byte{}}
	flags := binary.LittleEndian.Uint32(fp[4:])
	leaveAllocated := flags&1 != 0
	l.hasParent = flags&2 != 0
	pss := 512
	if b, ok := items[guidPhysicalSS]; ok && len(b) >= 4 {
		pss = int(binary.LittleEndian.Uint32(b))
	}
	if l.lss != 512 && l.lss != 4096 {
		return nil, nil, fmt.Errorf("logical sector size %d (512 or 4096 expected)", l.lss)
	}
	if l.bs < 1*mib || l.bs > 256*mib || l.bs&(l.bs-1) != 0 {
		return nil, nil, fmt.Errorf("block size %d is not a power of two between 1 MB and 256 MB", l.bs)
	}
	if l.vsize <= 0 || l.vsize%int64(l.lss) != 0 || l.vsize > 64<<40 {
		return nil, nil, fmt.Errorf("virtual size %d is not valid", l.vsize)
	}
	l.chunkRatio = (int64(1) << 23) * int64(l.lss) / l.bs
	dataBlocks := (l.vsize + l.bs - 1) / l.bs
	var total int64
	if l.hasParent {
		sbBlocks := (dataBlocks + l.chunkRatio - 1) / l.chunkRatio
		total = sbBlocks * (l.chunkRatio + 1)
	} else {
		total = dataBlocks + (dataBlocks-1)/l.chunkRatio
	}
	if total*8 > batLen {
		return nil, nil, fmt.Errorf("BAT region (%d bytes) too small for %d entries", batLen, total)
	}
	raw := make([]byte, total*8)
	if err := readFull(f, raw, batOff); err != nil {
		return nil, nil, fmt.Errorf("BAT: %w", err)
	}
	l.bat = make([]uint64, total)
	for i := range l.bat {
		l.bat[i] = binary.LittleEndian.Uint64(raw[i*8:])
	}

	info := &layerInfo{format: "vhdx", kind: "dynamic", lss: l.lss, pss: pss, blockSize: l.bs, ids: []string{cur.dataWriteGUID}}
	if leaveAllocated {
		info.kind = "fixed"
	}
	if l.hasParent {
		info.kind = "differencing"
		pl, ok := items[guidParentLoc]
		if !ok {
			return nil, nil, errors.New("differencing disk without a parent locator")
		}
		loc, err := parseLocator(pl)
		if err != nil {
			return nil, nil, err
		}
		w := &identity{format: "vhdx", locator: loc}
		for _, k := range []string{"parent_linkage", "parent_linkage2"} {
			if v := strings.Trim(loc[k], "{} "); v != "" {
				w.ids = append(w.ids, v)
			}
		}
		if len(w.ids) == 0 {
			return nil, nil, errors.New("parent locator has no parent_linkage")
		}
		info.parent = w
	}
	return l, info, nil
}

// parseLocator reads a VHDX parent locator (key/value pairs, UTF-16LE).
func parseLocator(b []byte) (map[string]string, error) {
	if len(b) < 20 {
		return nil, errors.New("parent locator too short")
	}
	if g := guidString(b[0:16]); g != guidVHDXLocator {
		return nil, fmt.Errorf("parent locator type %s is not the VHDX locator", g)
	}
	n := int(binary.LittleEndian.Uint16(b[18:]))
	if 20+12*n > len(b) {
		return nil, errors.New("parent locator entries outside the item")
	}
	str := func(off uint32, ln uint16) (string, error) {
		if int64(off)+int64(ln) > int64(len(b)) || ln%2 != 0 {
			return "", errors.New("parent locator string outside the item")
		}
		u := make([]uint16, ln/2)
		for i := range u {
			u[i] = binary.LittleEndian.Uint16(b[int(off)+2*i:])
		}
		return string(utf16.Decode(u)), nil
	}
	out := map[string]string{}
	for i := 0; i < n; i++ {
		e := b[20+12*i:]
		k, err := str(binary.LittleEndian.Uint32(e[0:]), binary.LittleEndian.Uint16(e[8:]))
		if err != nil {
			return nil, err
		}
		v, err := str(binary.LittleEndian.Uint32(e[4:]), binary.LittleEndian.Uint16(e[10:]))
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func (l *vhdxLayer) size() int64  { return l.vsize }
func (l *vhdxLayer) close() error { return l.f.Close() }

func (l *vhdxLayer) entry(block int64) uint64 {
	i := block + block/l.chunkRatio
	if i >= int64(len(l.bat)) {
		return 0
	}
	return l.bat[i]
}

// entryOffset is the file offset of a BAT entry: bits 20-63 count
// megabytes. An entry past what an int64 holds gives -1, which every
// reader refuses.
func entryOffset(e uint64) int64 {
	if e>>20 >= 1<<43 {
		return -1
	}
	return int64(e>>20) << 20
}

// sectorBitmap returns the sector bitmap block of a chunk (cached).
func (l *vhdxLayer) sectorBitmap(chunk int64) ([]byte, error) {
	l.sbMu.Lock()
	defer l.sbMu.Unlock()
	if b := l.sectorBmaps[chunk]; b != nil {
		return b, nil
	}
	i := chunk*(l.chunkRatio+1) + l.chunkRatio
	if i >= int64(len(l.bat)) {
		return nil, fmt.Errorf("sector bitmap entry %d outside the BAT", i)
	}
	e := l.bat[i]
	if e&7 != sbPresent {
		return nil, fmt.Errorf("a partially present block needs sector bitmap %d, which is not present (state %d)", chunk, e&7)
	}
	if entryOffset(e) < 0 {
		return nil, fmt.Errorf("sector bitmap %d lies outside the file", chunk)
	}
	b := make([]byte, sectorBitmapSize)
	if err := readFull(l.f, b, entryOffset(e)); err != nil {
		return nil, fmt.Errorf("sector bitmap %d: %w", chunk, err)
	}
	l.sectorBmaps[chunk] = b
	return b, nil
}

func (l *vhdxLayer) read(p []byte, off int64, parent func([]byte, int64) error) error {
	for len(p) > 0 {
		blk, in := off/l.bs, off%l.bs
		n := l.bs - in
		if n > int64(len(p)) {
			n = int64(len(p))
		}
		q := p[:n]
		e := l.entry(blk)
		switch st := e & 7; st {
		case pbFullyPresent:
			if entryOffset(e) < 0 {
				return fmt.Errorf("block %d lies outside the file", blk)
			}
			if err := readFull(l.f, q, entryOffset(e)+in); err != nil {
				return fmt.Errorf("block %d: %w", blk, err)
			}
		case pbPartiallyPresent:
			if !l.hasParent {
				return fmt.Errorf("block %d is partially present in a disk without a parent", blk)
			}
			if entryOffset(e) < 0 {
				return fmt.Errorf("block %d lies outside the file", blk)
			}
			if err := l.readPartial(q, blk, in, entryOffset(e), parent); err != nil {
				return err
			}
		case pbNotPresent:
			// Not in this file. A differencing file takes the parent's data;
			// a disk without a parent reads zeros.
			if l.hasParent {
				if err := parent(q, off); err != nil {
					return err
				}
			} else {
				zero(q)
			}
		case pbZero, pbUndefined, pbUnmapped, pbUnmappedDraft:
			// Zeros, or a block that the guest gave back (TRIM). For that the
			// specification allows zeros, or what the block held just before;
			// the parent's data can be older. (Hyper-V marks a block that the
			// parent holds as ZERO when it is given back.)
			zero(q)
		default:
			return fmt.Errorf("block %d has the undefined state %d", blk, st)
		}
		p, off = p[n:], off+n
	}
	return nil
}

// readPartial reads part of a partially present block: sectors whose bit is
// set in the chunk's sector bitmap are in this file, the others in the
// parent. Bit n of the bitmap is bit n%8 of byte n/8.
func (l *vhdxLayer) readPartial(q []byte, blk, in, fileOff int64, parent func([]byte, int64) error) error {
	bm, err := l.sectorBitmap(blk / l.chunkRatio)
	if err != nil {
		return err
	}
	ss := int64(l.lss)
	base := (blk % l.chunkRatio) * (l.bs / ss) // first bit of this block
	bit := func(s int64) bool { n := base + s; return bm[n/8]>>(uint(n%8))&1 != 0 }
	pos := int64(0)
	for pos < int64(len(q)) {
		s := (in + pos) / ss
		have := bit(s)
		end := pos
		for end < int64(len(q)) && bit((in+end)/ss) == have {
			end = ((in+end)/ss+1)*ss - in
		}
		if end > int64(len(q)) {
			end = int64(len(q))
		}
		r := q[pos:end]
		if have {
			if err := readFull(l.f, r, fileOff+in+pos); err != nil {
				return fmt.Errorf("block %d: %w", blk, err)
			}
		} else if err := parent(r, blk*l.bs+in+pos); err != nil {
			return err
		}
		pos = end
	}
	return nil
}

func (l *vhdxLayer) allocated(out []transfer.Extent) []transfer.Extent {
	blocks := (l.vsize + l.bs - 1) / l.bs
	for b := int64(0); b < blocks; b++ {
		switch l.entry(b) & 7 {
		case pbFullyPresent, pbPartiallyPresent:
			out = append(out, transfer.Extent{Offset: b * l.bs, Length: l.bs})
		}
	}
	return out
}
