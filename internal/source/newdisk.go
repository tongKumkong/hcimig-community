package source

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf16"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// What stands around the content of a disk that the new VM gets new and empty
// (inventory/newdisk.go): its partition table, and of each file system on it the
// kind, the ids, the name and what it can do. The first sectors of each are read,
// of an NTFS also the names in its first folders, and who may do what in the first of
// all (ntfsrights.go). A disk whose content the system
// needs, or whose kind of volume cannot be made again, is no such disk: that is
// said, and nothing is made up.

// Kinds of partitions that belong to the system, or to something that is made of
// several.
const (
	gptSpaces  = "e75caf8f-f680-4cee-afa3-b001e56efc2d"
	gptLDMMeta = "5808c8aa-7e8f-42e0-85d2-e1e90434cfb3"
	gptLDMData = "af9b60a0-1431-4f62-bc68-3311714a69ad"
	gptBIOS    = "21686148-6449-6e6f-744e-656564454649"
)

// DescribeNew reads a disk. no: why it cannot be new and empty.
func DescribeNew(disk transfer.SourceDisk) (d *inventory.NewDisk, no *inventory.Need, err error) {
	return describeNew(byteReader{disk}, disk.Info().Size, disk.Info().SectorSize)
}

func describeNew(r io.ReaderAt, size int64, sector int) (d *inventory.NewDisk, no *inventory.Need, err error) {
	if sector <= 0 {
		sector = 512
	}
	if enc := inventory.EncryptedText(inventory.EncryptedVolumes(r, sector)); enc != "" {
		return nil, &inventory.Need{Why: inventory.NeedEncrypted, Who: enc}, nil
	}
	slots, table, no, err := newTable(r, size, sector)
	if err != nil || no != nil {
		return nil, no, err
	}
	d = &inventory.NewDisk{Table: table}
	for _, s := range slots {
		if no := partNeeded(s); no != nil {
			return nil, no, nil
		}
		if s.Kind == "msr" {
			continue // it holds nothing
		}
		f, no, err := describeFS(r, s.Start, s.Length)
		if err != nil || no != nil {
			return nil, no, err
		}
		if f != nil && f.Kind == "ntfs" && sector > 512 {
			// The new VM's disks have sectors of 512 (transfer.sameSectors).
			return nil, &inventory.Need{Why: inventory.NeedKind, Who: fmt.Sprintf("NTFS on a disk with sectors of %d bytes", sector)}, nil
		}
		if f != nil {
			f.Part = partName(s)
			d.FS = append(d.FS, *f)
		}
	}
	if len(d.FS) == 0 {
		return nil, &inventory.Need{Why: inventory.NeedKind}, nil
	}
	return d, nil, nil
}

// DescribeFS reads the file system on a device of this size: what was made there.
func DescribeFS(dev string, size int64) (*inventory.NewFS, error) {
	f, err := os.Open(dev)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	d, no, err := describeFS(f, 0, size)
	if no != nil {
		err = errors.New(no.Text())
	}
	return d, err
}

// partName: inventory.NewFS.Part of a partition.
func partName(s partSlot) string {
	f := strings.Fields(s.ID)
	switch {
	case len(f) == 3 && f[0] == "gpt":
		return "part " + f[1]
	case len(f) == 3:
		var disk uint32
		fmt.Sscanf(f[1], "%x", &disk)
		return inventory.MBRPart(disk, s.Start)
	}
	return ""
}

// partNeeded: by its kind alone, this partition is needed.
func partNeeded(s partSlot) *inventory.Need {
	f := strings.Fields(s.ID)
	if len(f) < 3 {
		return nil
	}
	switch kind := f[2]; {
	case s.Kind == "esp", kind == gptBIOS:
		return &inventory.Need{Why: inventory.NeedStart}
	case s.Kind == "recovery":
		return &inventory.Need{Why: inventory.NeedSystem}
	case kind == gptSpaces:
		return &inventory.Need{Why: inventory.NeedJoined, Who: "Storage Spaces"}
	case kind == gptLDMMeta, kind == gptLDMData, f[0] == "mbr" && kind == "42":
		return &inventory.Need{Why: inventory.NeedJoined, Who: "a dynamic disk"}
	}
	return nil
}

// newTable is the partition table of a disk, read into its partitions and as it
// stands: the sectors in front, those of the logical partitions, and the second
// copy at the end. A disk without one is one partition that has no name.
func newTable(r io.ReaderAt, size int64, sector int) (slots []partSlot, table []inventory.DiskBytes, no *inventory.Need, err error) {
	first := make([]byte, 512)
	if _, err := r.ReadAt(first, 0); err != nil {
		return nil, nil, nil, err
	}
	whole := []partSlot{{Length: size}}
	if name := string(first[3:11]); first[510] != 0x55 || first[511] != 0xaa || name == "NTFS    " || name == "EXFAT   " || strings.HasPrefix(name, "ReFS\x00") ||
		string(first[54:57]) == "FAT" || string(first[82:85]) == "FAT" {
		return whole, nil, nil, nil
	}
	slots, ok := diskTable(r, sector, first)
	if ok && len(slots) == 0 {
		return whole, nil, nil, nil // an old system's file system ends its first sector like a table
	}
	if !ok {
		return nil, nil, &inventory.Need{Why: inventory.NeedKind, Who: "a partition table that is not whole"}, nil
	}
	read := func(at, n int64) error {
		if at < 0 || n <= 0 || n > 1<<20 || at > size-n {
			return errors.New("its partition table names places that are not on the disk")
		}
		b := make([]byte, n)
		if _, err := r.ReadAt(b, at); err != nil {
			return err
		}
		table = append(table, inventory.DiskBytes{At: at, N: n, Data: bytes.TrimRight(b, "\x00")})
		return nil
	}
	ss := int64(sector)
	if strings.HasPrefix(slots[0].ID, "gpt ") {
		head := make([]byte, ss)
		if _, err := r.ReadAt(head, ss); err != nil {
			return nil, nil, nil, err
		}
		names := (int64(le32b(head[80:]))*int64(le32b(head[84:])) + ss - 1) / ss * ss
		err := read(0, 2*ss)
		if err == nil {
			err = read(leInt64(head[72:])*ss, names)
		}
		// The second copy, where it is whole. Without it systems go by the first.
		if second := leInt64(head[32:]) * ss; err == nil && second > 0 && second <= size-ss {
			if back := make([]byte, ss); readsAs(r, back, second, "EFI PART") {
				if err = read(leInt64(back[72:])*ss, names); err == nil {
					err = read(second, ss)
				}
			}
		}
		return slots, table, nil, err
	}
	if err := read(0, 512); err != nil {
		return nil, nil, nil, err
	}
	for i := 0; i < 4; i++ {
		e := first[446+16*i:]
		if e[0]&0x80 != 0 && e[4] != 0 {
			return nil, nil, &inventory.Need{Why: inventory.NeedStart}, nil
		}
		if e[4] != 0x05 && e[4] != 0x0f && e[4] != 0x85 {
			continue
		}
		start := int64(le32b(e[8:]))
		for at, k := start, 0; k < 128; k++ {
			if err := read(at*ss, 512); err != nil {
				return nil, nil, nil, err
			}
			b := table[len(table)-1].Data
			if len(b) < 512 || b[466] == 0 || le32b(b[470:]) == 0 {
				break // (each ends with the mark of a table)
			}
			next := int64(le32b(b[470:]))
			at = start + next
		}
	}
	return slots, table, nil, nil
}

func readsAs(r io.ReaderAt, b []byte, at int64, mark string) bool {
	_, err := r.ReadAt(b, at)
	return err == nil && string(b[:len(mark)]) == mark
}

// describeFS reads what lies on n bytes from at on. Neither f nor no: nothing.
func describeFS(r io.ReaderAt, at, n int64) (f *inventory.NewFS, no *inventory.Need, err error) {
	head := make([]byte, 8192)
	if int64(len(head)) > n {
		head = head[:n/512*512]
	}
	if len(head) < 4096 {
		return nil, nil, nil // too small to hold a file system (the gap that some tools leave)
	}
	if _, err := r.ReadAt(head, at); err != nil {
		return nil, nil, err
	}
	joined := func(who string) (*inventory.NewFS, *inventory.Need, error) {
		return nil, &inventory.Need{Why: inventory.NeedJoined, Who: who}, nil
	}
	kind := func(who string) (*inventory.NewFS, *inventory.Need, error) {
		return nil, &inventory.Need{Why: inventory.NeedKind, Who: who}, nil
	}
	for i := 0; i < 2048; i += 512 {
		if string(head[i:i+8]) == "LABELONE" {
			return joined("LVM")
		}
	}
	for _, off := range []int64{0, 4096, (n/512 - 16) &^ 7 * 512, n&^(64<<10-1) - 64<<10} {
		b := make([]byte, 512)
		if off < 0 || off > n-512 {
			continue
		}
		if _, err := r.ReadAt(b, at+off); err == nil && le32b(b) == raidMark {
			return joined("RAID")
		}
	}
	switch name := string(head[3:11]); {
	case name == "NTFS    ":
		return describeNTFS(r, at, n)
	case strings.HasPrefix(name, "ReFS\x00"):
		return kind("ReFS")
	case name == "EXFAT   ":
		return kind("exFAT")
	case string(head[82:85]) == "FAT", string(head[54:57]) == "FAT":
		return kind("FAT")
	case string(head[:4]) == "XFSB":
		return describeXFS(r, at, n, head)
	case binary.LittleEndian.Uint16(head[1024+56:]) == 0xEF53:
		return describeExt(r, at, n, head[1024:2048])
	case string(head[4086:4096]) == "SWAPSPACE2":
		return &inventory.NewFS{At: at, Size: n, Kind: "swap", ID: guidBE(head[1036:]), Label: cText(head[1052:1068])}, nil, nil
	}
	if n > 65<<10 && readsAs(r, make([]byte, 8), at+65536+64, "_BHRfS_M") {
		return kind("Btrfs")
	}
	if allZeros(head) {
		return nil, nil, nil // never used
	}
	return kind("")
}

func cText(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return strings.ToValidUTF8(string(b), "")
}

// guidBE writes a UUID as Linux keeps it.
func guidBE(b []byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type bitName struct {
	bit  uint32
	name string
}

// named: the names of the bits that are set. other: some that have none here.
func namedBits(v uint32, names []bitName, leave uint32) (out []string, other bool) {
	for _, n := range names {
		if v&n.bit != 0 {
			out = append(out, n.name)
			v &^= n.bit
		}
	}
	return out, v&^leave != 0
}

// What an ext2, 3 or 4 can do, by the names of mke2fs.
var (
	extCompat = []bitName{{0x4, "has_journal"}, {0x8, "ext_attr"}, {0x10, "resize_inode"}, {0x20, "dir_index"}, {0x200, "sparse_super2"}, {0x400, "fast_commit"}, {0x800, "stable_inodes"}, {0x1000, "orphan_file"}}
	extIncomp = []bitName{{0x2, "filetype"}, {0x10, "meta_bg"}, {0x40, "extent"}, {0x80, "64bit"}, {0x100, "mmp"}, {0x200, "flex_bg"}, {0x400, "ea_inode"}, {0x2000, "metadata_csum_seed"}, {0x4000, "large_dir"}, {0x8000, "inline_data"}, {0x10000, "encrypt"}, {0x20000, "casefold"}}
	extROComp = []bitName{{0x1, "sparse_super"}, {0x2, "large_file"}, {0x8, "huge_file"}, {0x10, "uninit_bg"}, {0x20, "dir_nlink"}, {0x40, "extra_isize"}, {0x100, "quota"}, {0x200, "bigalloc"}, {0x400, "metadata_csum"}, {0x2000, "project"}, {0x8000, "verity"}}
)

// describeExt: sb is the superblock. The first folder is inode 2, and the first
// group's descriptor says where the inodes begin.
func describeExt(r io.ReaderAt, at, n int64, sb []byte) (*inventory.NewFS, *inventory.Need, error) {
	u16 := func(o int) int { return int(binary.LittleEndian.Uint16(sb[o:])) }
	u32 := func(o int) uint32 { return binary.LittleEndian.Uint32(sb[o:]) }
	unknown := &inventory.Need{Why: inventory.NeedKind, Who: "ext4 of a kind that hcimig does not know"}
	compat, incompat, ro := u32(92), u32(96), u32(100)
	if u32(24) > 6 || u32(28) > 24 || u32(76) == 0 || u16(88) < 128 || incompat&0x8 != 0 { // revision 0; a journal on another disk
		return nil, unknown, nil
	}
	f := &inventory.NewFS{At: at, Size: n, Kind: "ext2", ID: guidBE(sb[104:]), Label: cText(sb[120:136]), Block: 1024 << u32(24), Inode: u16(88), Inodes: int64(u32(0)), Blocks: int64(u32(4)), Kept: int64(u32(8))}
	desc := 32
	if incompat&0x80 != 0 {
		f.Blocks |= int64(u32(336)) << 32
		f.Kept |= int64(u32(340)) << 32
		if d := u16(254); d > 32 {
			desc = d
		}
	}
	if ro&0x200 != 0 {
		f.Cluster = 1024 << u32(28)
	}
	if compat&0x4 != 0 && sb[253] == 1 {
		f.Journal = int64(u32(328))<<32 | int64(u32(332)) // of its inode, which is kept here once more
	}
	// Left out: marks of what goes on in it (recovery, files without a name).
	a, x := namedBits(compat, extCompat, 0x1)
	b, y := namedBits(incompat, extIncomp, 0x4)
	c, z := namedBits(ro, extROComp, 0x10000)
	if x || y || z || f.Blocks <= 0 || f.Blocks > n/int64(f.Block) || f.Inodes <= 0 {
		return nil, unknown, nil
	}
	f.Has = append(append(a, b...), c...)
	// Without checksums all its tables have to be written, a 64th of the disk.
	if ro&0x410 == 0 && f.Inodes*int64(f.Inode) > 4<<30 {
		return nil, &inventory.Need{Why: inventory.NeedKind, Who: "a large file system of an old kind, which would take too long"}, nil
	}
	switch {
	case incompat&0x2c0 != 0 || ro&0x478 != 0:
		f.Kind = "ext4"
	case compat&0x4 != 0:
		f.Kind = "ext3"
	}
	g := make([]byte, desc)
	if _, err := r.ReadAt(g, at+(int64(u32(20))+1)*int64(f.Block)); err != nil {
		return nil, nil, err
	}
	inodes := int64(binary.LittleEndian.Uint32(g[8:]))
	if desc >= 64 {
		inodes |= int64(binary.LittleEndian.Uint32(g[40:])) << 32
	}
	i := make([]byte, 128)
	if inodes <= 0 || inodes >= f.Blocks {
		return nil, unknown, nil
	}
	if _, err := r.ReadAt(i, at+inodes*int64(f.Block)+int64(f.Inode)); err != nil {
		return nil, nil, err
	}
	low, high := func(o int) uint32 { return uint32(binary.LittleEndian.Uint16(i[o:])) }, func(o int) uint32 { return uint32(binary.LittleEndian.Uint16(i[o:])) << 16 }
	f.Mode, f.UID, f.GID = low(0)&07777, low(2)|high(120), low(24)|high(122)
	if low(0)&0xf000 != 0x4000 {
		return nil, unknown, nil
	}
	return f, nil, nil
}

// describeXFS: sb begins with the superblock, whose numbers have their high bytes
// first. What this file system can do is written in the words of mkfs.xfs.
func describeXFS(r io.ReaderAt, at, n int64, sb []byte) (*inventory.NewFS, *inventory.Need, error) {
	u16 := func(o int) uint32 { return uint32(binary.BigEndian.Uint16(sb[o:])) }
	u32 := func(o int) uint32 { return binary.BigEndian.Uint32(sb[o:]) }
	u64 := func(o int) uint64 { return binary.BigEndian.Uint64(sb[o:]) }
	unknown := &inventory.Need{Why: inventory.NeedKind, Who: "XFS of a kind that hcimig does not know"}
	block, version, more := int64(u32(4)), u16(100), u32(200)
	f := &inventory.NewFS{At: at, Size: n, Kind: "xfs", ID: guidBE(sb[32:]), Label: cText(sb[108:120]), Block: int(block), Inode: int(u16(104))}
	on := func(opt string, set bool) {
		v := "0"
		if set {
			v = "1"
		}
		f.Has = append(f.Has, opt+"="+v)
	}
	v5 := version&0xf == 5
	if !v5 && version&0xf != 4 || version&0x4000 != 0 || block < 512 || block > 64<<10 || int64(u64(8)) > n/block || u64(48) == 0 || u64(16) != 0 {
		return nil, unknown, nil // case-blind names; a log or a part for real time on another disk
	}
	ro, in := uint32(0), uint32(0)
	if v5 {
		ro, in = u32(212), u32(216)
	}
	// 0x10: it wants a repair. 0x4: its id was changed later, which a new one need not be.
	if ro&^0xf != 0 || in&^0xff != 0 || in&0x10 != 0 {
		return nil, unknown, nil
	}
	on("m crc", v5)
	on("m finobt", ro&1 != 0)
	on("m rmapbt", ro&2 != 0)
	on("m reflink", ro&4 != 0)
	on("m inobtcount", ro&8 != 0)
	on("m bigtime", in&8 != 0)
	on("i sparse", in&2 != 0)
	on("i nrext64", in&0x20 != 0)
	on("i exchange", in&0x40 != 0)
	on("n ftype", in&1 != 0 || !v5 && more&0x200 != 0)
	on("n parent", in&0x80 != 0)
	if !v5 {
		on("i projid32bit", more&0x80 != 0)
		on("l lazy-count", more&0x2 != 0)
	}
	inode, perBlock, blockBits, groupBits := u64(56), sb[123], int64(u32(84)), sb[124]
	if perBlock > 12 || groupBits > 31 {
		return nil, unknown, nil
	}
	group, in1 := inode>>(perBlock+groupBits), int64(inode&(1<<perBlock-1))
	inGroup := int64(inode >> perBlock & (1<<groupBits - 1))
	i := make([]byte, 96)
	if _, err := r.ReadAt(i, at+(int64(group)*blockBits+inGroup)*block+in1*int64(f.Inode)); err != nil {
		return nil, nil, err
	}
	mode := uint32(binary.BigEndian.Uint16(i[2:]))
	if string(i[:2]) != "IN" || mode&0xf000 != 0x4000 {
		return nil, unknown, nil
	}
	f.Mode, f.UID, f.GID = mode&07777, binary.BigEndian.Uint32(i[8:]), binary.BigEndian.Uint32(i[12:])
	return f, nil, nil
}

// describeNTFS: the boot sector has all but the name, which is in the record of
// the volume. The names in its first folders tell whether Windows, its page file
// or a database lies on it, for a reader that has nothing in the system.
func describeNTFS(r io.ReaderAt, at, n int64) (*inventory.NewFS, *inventory.Need, error) {
	v, _, err := readNTFSBoot(r, at, n)
	if err != nil {
		return nil, &inventory.Need{Why: inventory.NeedKind}, nil
	}
	serial := make([]byte, 8)
	if _, err := r.ReadAt(serial, at+72); err != nil {
		return nil, nil, err
	}
	f := &inventory.NewFS{At: at, Size: n, Kind: "ntfs", ID: fmt.Sprintf("%016X", binary.LittleEndian.Uint64(serial)), Block: int(v.cs)}
	b, err := v.Record(recVolume)
	if err != nil {
		return nil, nil, fmt.Errorf("the name of its volume: %v", err)
	}
	attrs, err := parseRecord(b)
	if err != nil {
		return nil, nil, fmt.Errorf("the name of its volume: %v", err)
	}
	for _, a := range attrs {
		if a.Type == 0x60 && !a.NonResident {
			u := make([]uint16, len(a.Value)/2)
			for i := range u {
				u[i] = binary.LittleEndian.Uint16(a.Value[2*i:])
			}
			f.Label = string(utf16.Decode(u))
		}
	}
	if err := v.table(); err != nil {
		f.NoRights = err.Error()
		return f, nil, nil // only names were still to be looked at
	}
	if f.Rights, err = v.rootRights(); err != nil {
		f.NoRights = err.Error()
	}
	return f, ntfsNeeded(v), nil
}

// The files of database servers, by the ends of their names. Looked for only where
// nothing in the system can be asked.
var databaseFiles = map[string]string{".mdf": "SQL Server", ".ndf": "SQL Server", ".edb": "Exchange or Active Directory", ".dbf": "Oracle", ".ibd": "MySQL", ".fdb": "Firebird"}

// ntfsNeeded looks through the names in the first folders, for a few seconds.
func ntfsNeeded(v *rawNTFS) *inventory.Need {
	until, looked := time.Now().Add(5*time.Second), 0
	for depth, next := 0, []int64{recRoot}; depth < 5; depth++ {
		var folders, dotted []int64
		for _, rec := range next {
			if looked++; looked > 1000 || time.Now().After(until) {
				return nil
			}
			l, err := v.names(rec)
			if err != nil {
				continue // most often no folder
			}
			for _, e := range l {
				name := strings.ToLower(e.Name)
				if depth == 0 {
					switch name {
					case "pagefile.sys", "swapfile.sys", "hiberfil.sys":
						return &inventory.Need{Why: inventory.NeedPaging}
					case "bootmgr", "ntldr":
						return &inventory.Need{Why: inventory.NeedStart}
					case "windows", "winnt", "program files", "program files (x86)":
						return &inventory.Need{Why: inventory.NeedSystem}
					case "users", "documents and settings":
						return &inventory.Need{Why: inventory.NeedHomes}
					case ".", "system volume information", "$recycle.bin", "recycler":
						continue
					}
				}
				ext := path.Ext(name)
				if who := databaseFiles[ext]; who != "" {
					return &inventory.Need{Why: inventory.NeedData, Who: who}
				}
				if e.Rec < 16 {
					continue // of NTFS itself
				}
				if ext == "" {
					folders = append(folders, e.Rec)
				} else {
					dotted = append(dotted, e.Rec)
				}
			}
		}
		next = append(folders, dotted...)
	}
	return nil
}
