package source

import (
	"errors"
	"fmt"
	"strings"

	"hcimig/internal/transfer"
)

// Where an NTFS file lies, read from its file record instead of from an
// open handle of the file.
//
// NTFS does not let some of its own files be opened by name, not on a
// shadow copy either: $LogFile and $Bitmap answered "Access is denied" at
// every copy on the lab (Windows Server 2022, 2026-12-11), so the places
// the writers' work in the shadow copy changes in them were left to the
// compare before the cutover, which found blocks the record of writes had
// not named and turned short cutovers off. The file record needs no handle
// of the file: the volume (here: the shadow copy device) hands it out by
// its number (FSCTL_GET_NTFS_FILE_RECORD), and its non-resident attributes
// say in their data runs which clusters hold them. The same way gives what
// no name opens at all: the bitmap of the file table ($MFT's $BITMAP) and
// the index of a folder.
//
// The decoding here is plain bytes in, runs out, and is tested with
// records made by hand; the call that fetches a record is in
// local_windows.go.

// The file records of NTFS's own files that the writers' work in a shadow
// copy changes (writerareas.go), by number. $BadClus (8) is not among them:
// it lists bad clusters and its $Bad stream spans the whole volume.
const (
	recMFT     = 0
	recMFTMirr = 1
	recLogFile = 2
	recRoot    = 5
	recBitmap  = 6
	recSecure  = 9
	recUpCase  = 10
	recExtend  = 11
)

// metaRecordOf: the record of an NTFS file that is opened by name in
// ntfsRewritten, for when the name cannot be opened.
var metaRecordOf = map[string]int64{
	`\$mft`:     recMFT,
	`\$mftmirr`: recMFTMirr,
	`\$logfile`: recLogFile,
	`\$bitmap`:  recBitmap,
}

// metaRecordsAlways: records whose places are taken from the record itself
// at every copy with the writers, because no name gives all of them: the
// file table's own bitmap ($MFT's $BITMAP attribute; its $DATA comes by
// name), the root folder's index, the security descriptors ($Secure: $SDS,
// $SDH, $SII), the upper-case table (it never changes; small) and the index
// of $Extend.
var metaRecordsAlways = []struct {
	Num  int64
	Name string
}{
	{recMFT, "$MFT (its bitmap)"},
	{recRoot, "the root folder's index"},
	{recSecure, "$Secure"},
	{recUpCase, "$UpCase"},
	{recExtend, "$Extend (its index)"},
}

// extendKids: the files in $Extend whose indexes a file deleted inside the
// shadow copy changes when it had an object id, a reparse point or a quota
// charge, and the folder POSIX-deleted files are kept in until closed
// ($Deleted, Windows 10 / Server 2019 and later). Their record numbers are
// not fixed: they are read from $Extend's own index (folderEntries). The
// change journal ($UsnJrnl) is not among them: its $J is placed by name
// (ntfsRewritten), and its record would give the whole allocated journal.
var extendKids = []string{"$ObjId", "$Quota", "$Reparse", "$Deleted"}

// errRecordFree: a file record is not in use, so its file is gone.
var errRecordFree = errors.New("not in use")

// Attribute types (the ones looked at).
const (
	attrStandard   = 0x10
	attrList       = 0x20
	attrFileName   = 0x30
	attrData       = 0x80
	attrIndexRoot  = 0x90
	attrIndexAlloc = 0xA0
	attrEnd        = 0xFFFFFFFF
)

// idxName is one entry of a folder's $I30 index: the file record number of
// the file or folder, and its name.
type idxName struct {
	Rec  int64
	Name string
}

// indexEntries reads the entries of an index node: b holds an INDEX_HEADER
// at hdr (entries offset, used size, allocated size, flags, each a DWORD;
// the offsets count from hdr). An entry: the file reference (8 bytes), its
// length (2), its key's length (2), flags (2; 0x01: it points to a node
// below, 0x02: the last, without a key), then the key: a $FILE_NAME (the
// name's length at 0x40, the name at 0x42).
func indexEntries(b []byte, hdr int) (out []idxName, sub bool, err error) {
	if hdr+16 > len(b) {
		return nil, false, errors.New("the index header does not fit")
	}
	first, used := int(le32b(b[hdr:])), int(le32b(b[hdr+4:]))
	end := hdr + used
	if end > len(b) {
		end = len(b)
	}
	for off, n := hdr+first, 0; ; n++ {
		if n > 4096 || off+16 > end {
			return nil, sub, errors.New("the index entries run past their node")
		}
		ln, kl, fl := le16(b[off+8:]), le16(b[off+10:]), le16(b[off+12:])
		if fl&0x01 != 0 {
			sub = true
		}
		if fl&0x02 != 0 {
			return out, sub, nil
		}
		if ln < 16 || off+ln > end || kl < 0x42 || 16+kl > ln {
			return nil, sub, fmt.Errorf("an index entry at byte %d does not fit", off)
		}
		key := b[off+16 : off+16+kl]
		nl := int(key[0x40])
		if 0x42+2*nl > len(key) {
			return nil, sub, fmt.Errorf("the name of an index entry at byte %d does not fit", off)
		}
		u := make([]uint16, nl)
		for k := range u {
			u[k] = uint16(le16(key[0x42+2*k:]))
		}
		out = append(out, idxName{Rec: leInt64(b[off:]) & 0xFFFFFFFFFFFF, Name: utf16String(u)})
		off += ln
	}
}

// fixupDisk puts back the last two bytes of each sector of an index buffer
// ("INDX") or a file record ("FILE") as read from the disk (its update
// sequence array).
func fixupDisk(rec []byte, magic string, sector int) error {
	if len(rec) < 48 || string(rec[:4]) != magic {
		return fmt.Errorf("it does not begin with %s", magic)
	}
	off, cnt := le16(rec[4:]), le16(rec[6:])
	if cnt < 1 || off+2*cnt > len(rec) || sector <= 0 || (cnt-1)*sector > len(rec) {
		return errors.New("its update sequence does not fit in it")
	}
	for k := 1; k < cnt; k++ {
		end := k*sector - 2
		if rec[end] != rec[off] || rec[end+1] != rec[off+1] {
			return errors.New("its sectors do not carry its update sequence number (torn)")
		}
		rec[end], rec[end+1] = rec[off+2*k], rec[off+2*k+1]
	}
	return nil
}

// folderEntries lists the names in the $I30 index of folder record num: the
// entries of its $INDEX_ROOT and, for a large folder, of its index buffers
// ($INDEX_ALLOCATION, read through src; at most 256 clusters, plenty for
// $Extend). cs: bytes per cluster.
func folderEntries(src recordSource, num, cs int64) ([]idxName, error) {
	rec, err := src.Record(num)
	if err != nil {
		return nil, err
	}
	attrs, err := parseRecord(rec)
	if err != nil {
		return nil, err
	}
	var root []byte
	var alloc []lcnRun
	for _, a := range attrs {
		if a.Name != "$I30" {
			continue
		}
		switch {
		case a.Type == attrIndexRoot && !a.NonResident:
			root = a.Value
		case a.Type == attrIndexAlloc && a.NonResident:
			alloc = append(alloc, a.Runs...)
		}
	}
	if len(root) < 32 {
		return nil, errors.New("it has no index of names in its record")
	}
	out, sub, err := indexEntries(root, 16)
	if err != nil {
		return nil, err
	}
	if !sub || len(alloc) == 0 {
		return out, nil
	}
	size := int(le32b(root[8:]))
	if size < 512 || size > 64<<10 || cs <= 0 {
		return nil, fmt.Errorf("its index buffers are %d bytes", size)
	}
	var buf []byte
	total := int64(0)
	for _, r := range alloc {
		if r.LCN < 0 {
			continue
		}
		if total += r.N; total > 256 {
			return nil, errors.New("its index is larger than is read for this")
		}
		b, err := src.Clusters(r.LCN, r.N)
		if err != nil {
			return nil, fmt.Errorf("its index cannot be read: %v", err)
		}
		buf = append(buf, b...)
	}
	for at := 0; at+size <= len(buf); at += size {
		if string(buf[at:at+4]) != "INDX" {
			continue // a buffer not in use
		}
		node := append([]byte(nil), buf[at:at+size]...)
		if err := fixupDisk(node, "INDX", 512); err != nil {
			return nil, fmt.Errorf("an index buffer: %v", err)
		}
		more, _, err := indexEntries(node, 0x18)
		if err != nil {
			return nil, fmt.Errorf("an index buffer: %v", err)
		}
		out = append(out, more...)
	}
	return out, nil
}

// extendRecords: the record numbers of extendKids found among $Extend's
// entries (by name, case ignored; a name not there is left out).
func extendRecords(entries []idxName) map[string]int64 {
	out := map[string]int64{}
	for _, e := range entries {
		for _, k := range extendKids {
			if strings.EqualFold(e.Name, k) {
				out[k] = e.Rec
			}
		}
	}
	return out
}

// lcnRun is a run of a non-resident attribute: N clusters from LCN on the
// volume (LCN -1: sparse, nothing on disk), starting at VCN of the
// attribute.
type lcnRun struct{ VCN, LCN, N int64 }

// recAttr is one attribute of a file record.
type recAttr struct {
	Type        uint32
	Name        string
	NonResident bool
	StartVCN    int64
	Runs        []lcnRun // non-resident
	Size        int64    // non-resident, in its first part: the bytes of its value
	Valid       int64    // and how many of them were ever written; the rest reads as zeros
	Value       []byte   // resident
}

// decodeRuns decodes the data runs of a non-resident attribute that starts
// at VCN start: each run is a header byte (low half: bytes of the length,
// high half: bytes of the offset), the length, then the offset of its first
// cluster from the run before's (signed); no offset bytes: a sparse run. A
// header byte 0 ends the list.
func decodeRuns(b []byte, start int64) ([]lcnRun, error) {
	var out []lcnRun
	vcn, lcn := start, int64(0)
	for i := 0; ; {
		if i >= len(b) {
			return nil, errors.New("the data runs end without their end mark")
		}
		h := b[i]
		if h == 0 {
			return out, nil
		}
		ln, lo := int(h&0x0F), int(h>>4)
		if ln == 0 || ln > 8 || lo > 8 || i+1+ln+lo > len(b) {
			return nil, fmt.Errorf("a data run at byte %d cannot be read (header 0x%02X)", i, h)
		}
		var n int64
		for k := ln - 1; k >= 0; k-- {
			n = n<<8 | int64(b[i+1+k])
		}
		if n <= 0 {
			return nil, fmt.Errorf("a data run at byte %d has no length", i)
		}
		r := lcnRun{VCN: vcn, LCN: -1, N: n}
		if lo > 0 {
			var d int64
			for k := lo - 1; k >= 0; k-- {
				d = d<<8 | int64(b[i+1+ln+k])
			}
			if b[i+ln+lo]&0x80 != 0 { // negative: sign-extend
				d -= int64(1) << (8 * uint(lo))
			}
			lcn += d
			if lcn < 0 {
				return nil, fmt.Errorf("a data run at byte %d points before the volume's start", i)
			}
			r.LCN = lcn
		}
		out = append(out, r)
		vcn += n
		i += 1 + ln + lo
	}
}

func le16(b []byte) int { return int(b[0]) | int(b[1])<<8 }

// fixupRecord puts back the last two bytes of each sector of a file record
// as it lies on disk (the update sequence array). A record that already
// has them back (as the volume hands it out from its cache) is left as it
// is: then the sector ends do not carry the update sequence number.
func fixupRecord(rec []byte, sector int) error {
	if len(rec) < 48 || string(rec[:4]) != "FILE" {
		return errors.New("it is not a file record")
	}
	off, cnt := le16(rec[4:]), le16(rec[6:])
	if cnt < 1 || off+2*cnt > len(rec) {
		return errors.New("its update sequence does not fit in it")
	}
	if sector <= 0 || (cnt-1)*sector > len(rec) {
		sector = len(rec) / maxInt(cnt-1, 1)
	}
	usn := rec[off : off+2]
	onDisk := true
	for k := 1; k < cnt; k++ {
		end := k*sector - 2
		if end+2 > len(rec) || rec[end] != usn[0] || rec[end+1] != usn[1] {
			onDisk = false
			break
		}
	}
	if !onDisk {
		return nil
	}
	for k := 1; k < cnt; k++ {
		end := k*sector - 2
		rec[end], rec[end+1] = rec[off+2*k], rec[off+2*k+1]
	}
	return nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// parseRecord reads the attributes of one file record (fixups applied by
// fixupRecord). It must be in use.
func parseRecord(rec []byte) ([]recAttr, error) {
	if len(rec) < 48 || string(rec[:4]) != "FILE" {
		return nil, errors.New("it is not a file record")
	}
	if rec[22]&0x01 == 0 {
		return nil, fmt.Errorf("the file record is %w", errRecordFree)
	}
	used := int(le32b(rec[24:]))
	if used <= 0 || used > len(rec) {
		used = len(rec)
	}
	var out []recAttr
	for off, n := le16(rec[20:]), 0; ; n++ {
		if n > 256 || off+8 > used {
			return nil, errors.New("its attributes run past the end of the record")
		}
		typ := le32b(rec[off:])
		if typ == attrEnd {
			return out, nil
		}
		ln := int(le32b(rec[off+4:]))
		if ln < 24 || off+ln > used {
			return nil, fmt.Errorf("attribute 0x%X at byte %d has a length that does not fit (%d)", typ, off, ln)
		}
		a := rec[off : off+ln]
		at := recAttr{Type: typ, NonResident: a[8] != 0}
		if nl, no := int(a[9]), le16(a[10:]); nl > 0 {
			if no+2*nl > ln {
				return nil, fmt.Errorf("the name of attribute 0x%X does not fit in it", typ)
			}
			u := make([]uint16, nl)
			for k := range u {
				u[k] = uint16(le16(a[no+2*k:]))
			}
			at.Name = utf16String(u)
		}
		if at.NonResident {
			if ln < 64 {
				return nil, fmt.Errorf("non-resident attribute 0x%X is too short (%d)", typ, ln)
			}
			at.StartVCN = leInt64(a[16:])
			at.Size = leInt64(a[48:])
			at.Valid = leInt64(a[56:])
			ro := le16(a[32:])
			if ro < 64 || ro >= ln {
				return nil, fmt.Errorf("the data runs of attribute 0x%X lie outside it", typ)
			}
			runs, err := decodeRuns(a[ro:], at.StartVCN)
			if err != nil {
				return nil, fmt.Errorf("attribute 0x%X: %v", typ, err)
			}
			at.Runs = runs
		} else {
			vl, vo := int(le32b(a[16:])), le16(a[20:])
			if vo+vl > ln {
				return nil, fmt.Errorf("the value of attribute 0x%X does not fit in it", typ)
			}
			at.Value = a[vo : vo+vl]
		}
		out = append(out, at)
		off += ln
	}
}

// listEntry is one entry of an $ATTRIBUTE_LIST: an attribute of the file
// that lies (from StartVCN on) in record Rec.
type listEntry struct {
	Type     uint32
	Name     string
	StartVCN int64
	Rec      int64
}

// parseAttrList reads the value of an $ATTRIBUTE_LIST.
func parseAttrList(b []byte) ([]listEntry, error) {
	var out []listEntry
	for off := 0; off+26 <= len(b); {
		ln := le16(b[off+4:])
		if ln == 0 && le32b(b[off:]) == 0 {
			break // the rest of its last cluster
		}
		if ln < 26 || off+ln > len(b) {
			return nil, fmt.Errorf("an entry of the attribute list at byte %d does not fit", off)
		}
		e := b[off : off+ln]
		le := listEntry{Type: le32b(e), StartVCN: leInt64(e[8:]), Rec: leInt64(e[16:]) & 0xFFFFFFFFFFFF}
		if nl, no := int(e[6]), int(e[7]); nl > 0 {
			if no+2*nl > ln {
				return nil, fmt.Errorf("the name of an entry of the attribute list at byte %d does not fit", off)
			}
			u := make([]uint16, nl)
			for k := range u {
				u[k] = uint16(le16(e[no+2*k:]))
			}
			le.Name = utf16String(u)
		}
		out = append(out, le)
		off += ln
		if len(out) > 4096 {
			return nil, errors.New("the attribute list has more entries than are followed")
		}
	}
	return out, nil
}

// recordSource fetches file records of one volume, with the fixups put
// back (Record), and reads its clusters (Clusters: n clusters from lcn), for
// an attribute list that does not fit in the record.
type recordSource interface {
	Record(num int64) ([]byte, error)
	Clusters(lcn, n int64) ([]byte, error)
}

// recordRuns: the runs of every non-resident attribute of file record num,
// those its $ATTRIBUTE_LIST sends to other records included (and the list's
// own, when it is non-resident). want picks attributes (nil: all).
func recordRuns(src recordSource, num int64, want func(typ uint32, name string) bool) ([]lcnRun, error) {
	parts, err := recordParts(src, num, want)
	var out []lcnRun
	for _, a := range parts {
		out = append(out, a.Runs...)
	}
	return out, err
}

// recordParts: the attributes whose runs recordRuns gives. One that is in many
// pieces on the disk comes in several parts.
func recordParts(src recordSource, num int64, want func(typ uint32, name string) bool) ([]recAttr, error) {
	all, err := recordAttrs(src, num, want)
	var out []recAttr
	for _, a := range all {
		if a.NonResident {
			out = append(out, a)
		}
	}
	return out, err
}

// recordAttrs: the same with those that lie in the file record itself.
func recordAttrs(src recordSource, num int64, want func(typ uint32, name string) bool) ([]recAttr, error) {
	rec, err := src.Record(num)
	if err != nil {
		return nil, err
	}
	attrs, err := parseRecord(rec)
	if err != nil {
		return nil, err
	}
	pick := func(a recAttr) bool { return want == nil || want(a.Type, a.Name) }
	var out []recAttr
	var list []byte
	haveList := false
	for _, a := range attrs {
		if a.Type == attrList {
			haveList = true
			if a.NonResident {
				// Its runs say where the list lies: read it from there.
				for _, r := range a.Runs {
					if r.LCN < 0 {
						continue
					}
					if r.N > 64 {
						return nil, errors.New("the attribute list is longer than is followed")
					}
					b, err := src.Clusters(r.LCN, r.N)
					if err != nil {
						return nil, fmt.Errorf("its attribute list cannot be read: %v", err)
					}
					list = append(list, b...)
				}
				if a.Size > 0 && a.Size < int64(len(list)) {
					list = list[:a.Size]
				}
				if want == nil || want(a.Type, a.Name) {
					out = append(out, a)
				}
			} else {
				list = a.Value
			}
			continue
		}
		if pick(a) {
			out = append(out, a)
		}
	}
	if !haveList {
		return out, nil
	}
	entries, err := parseAttrList(list)
	if err != nil {
		return nil, err
	}
	seen := map[int64]bool{num: true}
	for _, e := range entries {
		if e.Rec == num || seen[e.Rec] || (want != nil && !want(e.Type, e.Name)) {
			continue
		}
		seen[e.Rec] = true
		if len(seen) > 512 {
			return nil, errors.New("its attributes lie in more file records than are followed")
		}
		r, err := src.Record(e.Rec)
		if err != nil {
			return nil, fmt.Errorf("file record %d, which holds a part of it: %v", e.Rec, err)
		}
		more, err := parseRecord(r)
		if err != nil {
			return nil, fmt.Errorf("file record %d, which holds a part of it: %v", e.Rec, err)
		}
		for _, a := range more {
			if a.Type != attrList && pick(a) {
				out = append(out, a)
			}
		}
	}
	return out, nil
}

// runExtents maps runs to byte ranges of the disk as fileRanges does: base
// where the volume starts on the disk, limit the bytes of the volume read,
// cs bytes per cluster, clusters the volume's cluster count. Sparse runs
// hold nothing on disk.
func runExtents(runs []lcnRun, base, limit, cs, clusters int64) ([]transfer.Extent, error) {
	var out []transfer.Extent
	for _, r := range runs {
		if r.LCN < 0 {
			continue
		}
		if r.LCN+r.N > clusters {
			return nil, fmt.Errorf("its clusters %d to %d lie outside the volume's %d clusters", r.LCN, r.LCN+r.N, clusters)
		}
		a, b := r.LCN*cs, (r.LCN+r.N)*cs
		if b > limit {
			b = limit
		}
		if a < b {
			out = append(out, transfer.Extent{Offset: base + a, Length: b - a})
		}
	}
	return mergeExtents(out), nil
}

// isMetaName: a name of NTFS's own files (in the root, or in $Extend), as
// the owners of clusters are named ("\$LogFile::$DATA", "$Bitmap").
func isMetaName(s string) bool {
	s = strings.TrimPrefix(s, `\`)
	return strings.HasPrefix(s, "$")
}

// metaFirst orders the owners named for a block: notes (in brackets) and
// NTFS's own files first, as the likelier holders of a change the record
// did not see, then the rest in their order. Only so many names are kept
// in the record (transfer.ownerNames).
func metaFirst(names []string) []string {
	var a, b []string
	for _, n := range names {
		if strings.HasPrefix(n, "(") || isMetaName(n) {
			a = append(a, n)
		} else {
			b = append(b, n)
		}
	}
	return append(a, b...)
}
