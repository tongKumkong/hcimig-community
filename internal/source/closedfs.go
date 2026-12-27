package source

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sort"
	"strings"

	"hcimig/internal/transfer"
)

// What is free on the disks of a machine that is off.
//
// NTFS keeps its map of used clusters in a file on the volume ($Bitmap), so
// whoever can read the disks can read it: a platform's snapshot, or the machine
// itself started from the boot image. A copy that reads whole disks leaves out
// what is free, and the new VM has zeros there.
//
// The rule that keeps it exact. A block is left out only when all of this holds:
//
//   - The machine is off, or runs the boot image and not its own system. On one that
//     runs, the map on the disk is behind the data:
//     a cluster that was given out a moment before the snapshot is free in the
//     map, has its data already, and no record of writes names it later. Nothing on
//     the disk says how far behind the map is, neither at this copy nor at the next.
//     Such a machine is read whole; its agent knows better (fsfree.go).
//   - Windows has closed the volume: nobody uses its log any more, or the log says
//     that the volume is clean, and it is not marked for a check. Then everything
//     that Windows knew of it is on the disk.
//   - Windows is not hibernated on any disk of the machine, nor shut down the fast
//     way, which is the same for its volumes.
//   - No volume of the machine holds shadow copies, and there is none that could
//     and cannot be read here (BitLocker, dynamic disks, storage pools, ReFS, and
//     whatever is not known here). A shadow copy reads the clusters that have not
//     changed since from the volume itself, also when they are free by now, and what
//     it keeps may lie on another volume.
//   - The volume is one of today. What an earlier life of the disk left can look like
//     a volume that was closed in good order, with today's files in what it calls
//     free. So the table that names it is the one that systems go by, and a machine
//     with partitions of another system than Windows is read whole.
//   - All of it makes sense: every structure on the way is whole, the start of the
//     file table is the same as in its second copy, the map has the length that the
//     volume needs, and has NTFS's own files in use.
//
// What was free at one copy can be in use at the next one without a write. So a copy
// that finds something else free than the last one did, or finds the machine
// running, compares everything (transfer.PassMemo.LeftOut).
//
// Everything else is read whole, as before.

// ntfsStride: NTFS protects its structures in pieces of this size, whatever the
// disk's sectors are.
const ntfsStride = 512

const (
	recVolume      = 3
	attrVolumeInfo = 0x70
)

// rawNTFS reads an NTFS volume from the bytes of its disk.
type rawNTFS struct {
	r            io.ReaderAt
	base, limit  int64 // where it lies on the disk, and the length of its partition
	cs, clusters int64
	rec          int64    // the length of a file record
	mft          []lcnRun // where the file table lies, as far as it is known
	bits         []lcnRun // where the map lies
}

// readNTFSBoot reads the boot sector of the volume at base: enough for its first file
// records. mirror: where their second copy begins.
func readNTFSBoot(r io.ReaderAt, base, limit int64) (v *rawNTFS, mirror int64, err error) {
	boot := make([]byte, 512)
	if _, err := r.ReadAt(boot, base); err != nil {
		return nil, 0, err
	}
	sector, per := int64(le16(boot[11:])), int64(boot[13])
	if per > 128 {
		per = 1 << uint(256-per)
	}
	sectors, at, mirror, rec := leInt64(boot[40:]), leInt64(boot[48:]), leInt64(boot[56:]), int64(int8(boot[64]))
	v = &rawNTFS{r: r, base: base, limit: limit, cs: sector * per}
	if rec < 0 && rec > -20 {
		v.rec = 1 << uint(-rec)
	} else {
		v.rec = rec * v.cs
	}
	power := func(n, least, most int64) bool { return n >= least && n <= most && n&(n-1) == 0 }
	if !power(sector, 512, 4096) || !power(v.cs, 512, 2<<20) || !power(v.rec, 1024, 64<<10) || sectors <= 0 || sectors > limit/sector {
		return nil, 0, errors.New("its boot sector makes no sense")
	}
	v.clusters = sectors / per

	// The first records of the file table lie in one piece.
	v.mft = []lcnRun{{0, at, (16*v.rec + v.cs - 1) / v.cs}}
	return v, mirror, nil
}

// openNTFS reads the start of the volume at base.
func openNTFS(r io.ReaderAt, base, limit int64) (*rawNTFS, error) {
	v, mirror, err := readNTFSBoot(r, base, limit)
	if err != nil {
		return nil, err
	}
	// The first record of all says where the rest of the file table is.
	second := *v
	second.mft = []lcnRun{{0, mirror, (4*v.rec + v.cs - 1) / v.cs}}
	for i := int64(0); i < 4; i++ {
		a, err := v.Record(i)
		if err != nil {
			return nil, fmt.Errorf("its file table: %v", err)
		}
		b, err := second.Record(i)
		if n := int(le32b(a[24:])); err != nil || n > len(a) || !bytes.Equal(a[:n], b[:n]) {
			return nil, errors.New("the start of its file table is not the same as in the second copy")
		}
	}
	if err := v.table(); err != nil {
		return nil, err
	}
	return v, nil
}

// table finds the whole file table: its first record holds where it lies, or the
// beginning of that and where the rest is said.
func (v *rawNTFS) table() error {
	b, err := v.Record(recMFT)
	if err != nil {
		return err
	}
	attrs, err := parseRecord(b)
	if err != nil {
		return fmt.Errorf("its file table: %v", err)
	}
	for _, a := range attrs {
		if a.Type == attrData && a.Name == "" && a.NonResident && a.StartVCN == 0 {
			v.mft = a.Runs
		}
	}
	if v.mft, _, _, err = v.data(recMFT, "", false); err != nil {
		return fmt.Errorf("its file table: %v", err)
	}
	return nil
}

// read reads what a file (its runs, in order) holds from off on.
func (v *rawNTFS) read(runs []lcnRun, off int64, p []byte) error {
	for len(p) > 0 {
		i := sort.Search(len(runs), func(i int) bool { return (runs[i].VCN+runs[i].N)*v.cs > off })
		if i == len(runs) || runs[i].VCN*v.cs > off {
			return errors.New("it ends too early")
		}
		q := runs[i]
		if q.LCN < 0 || q.N <= 0 || q.LCN > v.clusters-q.N {
			return errors.New("it does not lie on the volume")
		}
		n := (q.VCN+q.N)*v.cs - off
		if n > int64(len(p)) {
			n = int64(len(p))
		}
		if _, err := v.r.ReadAt(p[:n], v.base+q.LCN*v.cs+off-q.VCN*v.cs); err != nil {
			return err
		}
		off, p = off+n, p[n:]
	}
	return nil
}

// Record and Clusters: recordSource.
func (v *rawNTFS) Record(num int64) ([]byte, error) {
	b := make([]byte, v.rec)
	if num < 0 || num > 1<<40 {
		return nil, errors.New("no such file record")
	}
	if err := v.read(v.mft, num*v.rec, b); err != nil {
		return nil, err
	}
	if err := unprotect(b, "FILE"); err != nil {
		return nil, err
	}
	if le16(b[4:]) >= 48 && int64(le32b(b[44:])) != num&0xFFFFFFFF {
		return nil, fmt.Errorf("in the place of file record %d lies number %d", num, le32b(b[44:]))
	}
	return b, nil
}

func (v *rawNTFS) Clusters(lcn, n int64) ([]byte, error) {
	if n <= 0 || n*v.cs > 64<<20 {
		return nil, errors.New("more clusters than are read for this")
	}
	b := make([]byte, n*v.cs)
	return b, v.read([]lcnRun{{0, lcn, n}}, 0, b)
}

// unprotect takes the update sequence out of a structure read from the disk. Each
// of its sectors has to carry the number: one that does not was written in part.
func unprotect(b []byte, magic string) error {
	if len(b) < 48 || string(b[:4]) != magic {
		return errors.New("it is damaged")
	}
	off, n := le16(b[4:]), le16(b[6:])
	if n != 1+len(b)/ntfsStride || off < 30 || off+2*n > ntfsStride-2 {
		return errors.New("its update sequence does not fit it")
	}
	for k := 1; k < n; k++ {
		end := k*ntfsStride - 2
		if b[end] != b[off] || b[end+1] != b[off+1] {
			return errors.New("it was written in part only")
		}
		b[end], b[end+1] = b[off+2*k], b[off+2*k+1]
	}
	return nil
}

var errNoContent = errors.New("it has no such content")

// data is where the content of a file lies, or its content of that name, in order
// and without gaps, how long it is, and how much of it was ever written. holes: parts
// of it may lie nowhere (LCN -1). They were never written and read as zeros.
func (v *rawNTFS) data(num int64, stream string, holes bool) (runs []lcnRun, size, valid int64, err error) {
	return v.stream(num, attrData, stream, holes)
}

// stream: the same of an attribute of any kind.
func (v *rawNTFS) stream(num int64, kind uint32, called string, holes bool) (runs []lcnRun, size, valid int64, err error) {
	parts, err := recordParts(v, num, func(typ uint32, name string) bool { return typ == kind && name == called })
	if err != nil {
		return nil, 0, 0, err
	}
	if len(parts) == 0 {
		return nil, 0, 0, errNoContent
	}
	size = -1
	for _, a := range parts {
		if a.StartVCN == 0 {
			size, valid = a.Size, a.Valid
		}
		runs = append(runs, a.Runs...)
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].VCN < runs[j].VCN })
	next := int64(0)
	for _, q := range runs {
		if q.VCN != next || q.LCN < 0 && !holes || q.N <= 0 || q.LCN > v.clusters-q.N {
			return nil, 0, 0, errors.New("its places make no sense")
		}
		next += q.N
	}
	if size < 0 || size > next*v.cs {
		return nil, 0, 0, errors.New("its length makes no sense")
	}
	return runs, size, valid, nil
}

// closed: err is nil when Windows has closed the volume. all: why the map of no
// volume of this machine is used.
func (v *rawNTFS) closed() (all, err error) {
	names, err := v.names(recRoot)
	if err != nil {
		return fmt.Errorf("its first folder: %v", err), nil
	}
	for _, e := range names {
		switch {
		case strings.EqualFold(e.Name, "hiberfil.sys"):
			if asleep, err := v.asleep(e.Rec); err != nil {
				return fmt.Errorf("its hiberfil.sys: %v", err), nil
			} else if asleep {
				return errors.New("Windows is hibernated, or was shut down the fast way"), nil
			}
		case strings.EqualFold(e.Name, shadowStorageDir[1:]):
			l, err := v.names(e.Rec)
			if err != nil {
				return fmt.Errorf("the folder of its shadow copies: %v", err), nil
			}
			for _, x := range l {
				if isShadowStorage(x.Name) && !isShadowCatalog(x.Name) {
					return errors.New("shadow copies lie on it, and they need what is free"), nil
				}
			}
		}
	}
	b, err := v.Record(recVolume)
	if err != nil {
		return nil, err
	}
	attrs, err := parseRecord(b)
	if err != nil {
		return nil, err
	}
	marks := -1
	for _, a := range attrs {
		if a.Type == attrVolumeInfo && !a.NonResident && len(a.Value) >= 12 {
			marks = le16(a.Value[10:])
		}
	}
	if marks < 0 || marks&0xC027 != 0 {
		return nil, errors.New("Windows has it marked for a check or another change")
	}
	return nil, v.logClosed()
}

// names lists a folder, all of it or none.
func (v *rawNTFS) names(num int64) ([]idxName, error) {
	b, err := v.Record(num)
	if err != nil {
		return nil, err
	}
	attrs, err := parseRecord(b)
	if err != nil {
		return nil, err
	}
	more, at := false, false // some names lie outside the record; it says where
	for _, a := range attrs {
		switch {
		case a.Type == attrList:
			return nil, errors.New("what it holds lies in more than one file record")
		case a.Type == attrIndexRoot && len(a.Value) > 28:
			more = a.Value[28]&1 != 0
		case a.Type == attrIndexAlloc:
			at = len(a.Runs) > 0
		}
	}
	if more && !at {
		return nil, errors.New("it does not say where its names lie")
	}
	return folderEntries(v, num, v.cs)
}

// asleep: the file holds the memory of a Windows that goes on where it was. Zeros,
// or the word that it was read when Windows woke up: it does not.
func (v *rawNTFS) asleep(num int64) (bool, error) {
	runs, size, _, err := v.data(num, "", false)
	if err != nil {
		return false, err
	}
	if size < 4096 {
		return false, nil
	}
	b := make([]byte, 4096)
	if err := v.read(runs, 0, b); err != nil {
		return false, err
	}
	return !allZeros(b) && !strings.EqualFold(string(b[:4]), "wake"), nil
}

func allZeros(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// logClosed reads the two first pages of the log, which are written in turn: the
// newer one says whether the log is in use. Windows writes it in the form 1.1 when
// it closes a volume for good; 2.0 is that of a volume it goes on with.
func (v *rawNTFS) logClosed() error {
	runs, size, _, err := v.data(recLogFile, "", false)
	if err != nil {
		return fmt.Errorf("its log: %v", err)
	}
	head := make([]byte, ntfsStride)
	if err := v.read(runs, 0, head); err != nil {
		return fmt.Errorf("its log: %v", err)
	}
	page := int64(le32b(head[16:]))
	if string(head[:4]) != "RSTR" || page < 4096 || page > 64<<10 || page&(page-1) != 0 || 2*page > size {
		return errors.New("its log does not say whether Windows has closed it")
	}
	var at [2]int64
	var open [2]bool
	for i := range at {
		b := make([]byte, page)
		if err := v.read(runs, int64(i)*page, b); err != nil {
			return fmt.Errorf("its log: %v", err)
		}
		if err := unprotect(b, "RSTR"); err != nil {
			return fmt.Errorf("its log: %v", err)
		}
		area := le16(b[24:])
		if area < 30 || area+48 > ntfsStride-2 {
			return errors.New("its log makes no sense")
		}
		at[i] = leInt64(b[area:])
		inUse := le16(b[area+12:]) != 0xFFFF && le16(b[area+14:])&2 == 0
		open[i] = inUse || le16(b[28:]) != 1 || le16(b[26:]) != 1
	}
	if at[0] >= at[1] && open[0] || at[1] >= at[0] && open[1] {
		return errors.New("Windows has not closed it")
	}
	return nil
}

// Geometry and Bitmap: volumeBitmap.
func (v *rawNTFS) Geometry() (clusterSize, clusters int64, err error) { return v.cs, v.clusters, nil }

func (v *rawNTFS) Bitmap(from int64) (start, n int64, bits []byte, err error) {
	at, end := from/8, (v.clusters+7)/8
	if end-at > 1<<20 {
		end = at + 1<<20
	}
	bits = make([]byte, end-at)
	return at * 8, (end - at) * 8, bits, v.read(v.bits, at, bits)
}

// free is what the volume's map calls free.
func (v *rawNTFS) free() (*volumeFree, error) {
	runs, size, _, err := v.data(recBitmap, "", false)
	if err != nil {
		return nil, fmt.Errorf("its map: %v", err)
	}
	if need := (v.clusters + 7) / 8; size < need || size > need+v.cs {
		return nil, fmt.Errorf("its map has %d bytes for %d clusters", size, v.clusters)
	}
	v.bits = runs
	vf, err := readVolumeFree(v, v.base, v.limit)
	if err != nil {
		return nil, fmt.Errorf("its map: %v", err)
	}
	log, _, _, err := v.data(recLogFile, "", false)
	if err != nil {
		return nil, fmt.Errorf("its log: %v", err)
	}
	own, err := runExtents(append(append(append([]lcnRun{{0, 0, 1}}, v.mft...), runs...), log...), v.base, v.limit, v.cs, v.clusters)
	if err != nil {
		return nil, err
	}
	if extentBytes(subtractExtents(own, vf.Free)) != extentBytes(own) {
		return nil, errors.New("its map calls NTFS's own files free")
	}
	return vf, nil
}

// byteReader reads any bytes of a disk that gives whole sectors only, and only
// into memory that begins at a page (a read past the system's memory).
type byteReader struct{ d transfer.SourceDisk }

func (r byteReader) ReadAt(p []byte, off int64) (int, error) {
	if inOrder(r.d) {
		return 0, errInOrder
	}
	const unit = 4096
	size := r.d.Info().Size
	if off < 0 || off > size-int64(len(p)) {
		return 0, io.ErrUnexpectedEOF
	}
	from, end := off/unit*unit, (off+int64(len(p))+unit-1)/unit*unit
	if end > size {
		end = size
	}
	b := transfer.AlignedBuf(int(end - from))
	n, err := r.d.ReadAt(b, from)
	if int64(n) < end-from {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, err
	}
	return copy(p, b[off-from:]), nil
}

// inOrder: the disk can only be read from its start to its end (transfer.Ranger). It
// can turn out so at any read.
func inOrder(d transfer.SourceDisk) bool {
	r, ok := d.(transfer.Ranger)
	return ok && !r.Ranged()
}

var errInOrder = errors.New("its platform gives it from its start to its end only")

// diskTable reads the partitions of a disk, and its start into first. ok: systems go
// by this table. That is so for a GPT only where the older table in the first sector
// names nothing else, and where its checksums hold. Otherwise it may have stayed when
// the disk got another table, or be one of two, or systems take its second copy.
func diskTable(r io.ReaderAt, sector int, first []byte) (slots []partSlot, ok bool) {
	if sector <= 0 {
		sector = 512
	}
	slots, err := parsePartTable(r, sector)
	if err != nil {
		return nil, false
	}
	if _, err := r.ReadAt(first, 0); err != nil {
		return nil, false
	}
	switch string(first[3:7]) {
	case "NTFS", "ReFS", "-FVE": // a volume without a table, whatever the bytes say
		return nil, false
	}
	if first[510] != 0x55 || first[511] != 0xAA {
		return nil, len(slots) == 0 && allZeros(first)
	}
	gpt, others := false, false
	for i := 0; i < 4; i++ {
		switch first[446+16*i+4] {
		case 0:
		case 0xEE:
			gpt = true
		default:
			others = true
		}
	}
	switch {
	case gpt:
		return slots, !others && soundTable(r, sector)
	case others:
		return slots, len(slots) > 0 && strings.HasPrefix(slots[0].ID, "mbr ")
	}
	return nil, len(slots) == 0
}

// soundTable: the checksums of the disk's GPT hold.
func soundTable(r io.ReaderAt, sector int) bool {
	h := make([]byte, sector)
	if _, err := r.ReadAt(h, int64(sector)); err != nil || string(h[:8]) != "EFI PART" {
		return false
	}
	n, sum := le32b(h[12:]), le32b(h[16:])
	if n < 92 || int64(n) > int64(sector) {
		return false
	}
	copy(h[16:20], make([]byte, 4)) // it is counted without itself
	list := make([]byte, int64(le32b(h[80:]))*int64(le32b(h[84:])))
	_, err := r.ReadAt(list, leInt64(h[72:])*int64(sector))
	return err == nil && crc32.ChecksumIEEE(h[:n]) == sum && crc32.ChecksumIEEE(list) == le32b(h[88:])
}

// How a partition is dealt with, by its type and what it begins with.
const (
	partOther  = iota // it holds nothing that matters here
	partNTFS          // an NTFS volume that lies in it, from its start on
	partUnseen        // it may hold shadow copies, or be another system's, and cannot be read here
)

// raidMark is what the software RAID of Linux puts 4 KiB into a partition. It leaves
// the first sector as it was, which still says NTFS.
const raidMark = 0xA92B4EFC

func partHolds(s partSlot, first []byte) int {
	if s.Kind == "msr" {
		return partOther
	}
	f := strings.Fields(partOwnID(s.ID))
	t := f[len(f)-1]
	switch t {
	case "42", "5808c8aa-7e8f-42e0-85d2-e1e90434cfb3", "af9b60a0-1431-4f62-bc68-3311714a69ad", // dynamic disk
		"e75caf8f-f680-4cee-afa3-b001e56efc2d": // storage pool
		return partUnseen
	}
	switch string(first[3:7]) {
	case "NTFS":
		switch t {
		case "07", "27", "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7", "de94bba4-06d1-4d40-a16a-bfd50179d6ac":
			if le32b(first[4096:]) != raidMark {
				return partNTFS
			}
		}
		return partUnseen
	case "ReFS", "-FVE": // the second: BitLocker, which says FAT32 too
		return partUnseen
	}
	if string(first[54:57]) == "FAT" || string(first[82:85]) == "FAT" || string(first[3:8]) == "EXFAT" || allZeros(first) {
		return partOther
	}
	return partUnseen
}

// ClosedFree is what is free on each disk of a machine that is off
// (transfer.FreeLook), in whole blocks of a copy. It looks at every disk
// before it answers. Where opening one takes long and the platform serves only a few
// at once (SCP), a machine with several is read whole: a look would hold all of
// them, or open each of them twice. So is one with a disk that can only be read in
// order: a look at two volumes on it goes back to the start fourteen times.
func ClosedFree(disks []transfer.SourceDisk, blockSize int, logf func(string, ...interface{})) [][]transfer.Extent {
	for _, d := range disks {
		if _, few := d.(transfer.ReadEnder); few && len(disks) > 1 {
			return nil
		}
		if inOrder(d) {
			logf("%s: read whole, free space included (%v)", d.Info().Name, errInOrder)
			return nil
		}
	}
	if blockSize == 0 {
		blockSize = transfer.DefaultBlockSize
	}
	type volume struct {
		disk int
		name string
		size int64
		v    *rawNTFS
		err  error
	}
	var l []volume
	all := ""                      // why none is left out on any of them
	first := make([]byte, 128<<10) // as far in as a file system's own mark lies
	for i, d := range disks {
		r, info := byteReader{d}, d.Info()
		slots, ok := diskTable(r, info.SectorSize, first)
		if !ok {
			all = "what lies on " + info.Name + " cannot be told"
			logf("%s: read whole, free space included (it has no partition table that is sure to be the one in use)", info.Name)
			continue
		}
		for k, s := range slots {
			name := fmt.Sprintf("partition %d of %s", k+1, info.Name)
			if s.Start < 0 || s.Length <= 0 || s.Start > info.Size-s.Length {
				all = name + " does not lie on it"
				continue
			}
			if _, err := r.ReadAt(first, s.Start); err != nil {
				all = name + " cannot be read"
				continue
			}
			switch partHolds(s, first) {
			case partUnseen:
				all = name + " cannot be looked into, and could hold shadow copies"
			case partNTFS:
				x := volume{disk: i, name: name, size: s.Length}
				var why error
				if x.v, x.err = openNTFS(r, s.Start, s.Length); x.err != nil {
					why = x.err
				} else {
					why, x.err = x.v.closed()
				}
				if why != nil {
					all = fmt.Sprintf("%s: %v", name, why)
				}
				l = append(l, x)
			}
		}
	}
	free := make([][]transfer.Extent, len(disks))
	for _, x := range l {
		var vf *volumeFree
		if x.err == nil && all != "" {
			x.err = errors.New(all)
		}
		if x.err == nil {
			vf, x.err = x.v.free()
		}
		if x.err == nil {
			vf.Free = wholeBlocks(vf.Free, int64(blockSize))
			vf.FreeBytes = extentBytes(vf.Free)
			free[x.disk] = append(free[x.disk], vf.Free...)
		}
		logf("%s", freeLine(x.name, "NTFS", x.size, vf, x.err))
	}
	return free
}
