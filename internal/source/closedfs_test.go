package source

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math/bits"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// madeDisk is a disk in memory. Where nothing was put it reads as what an earlier
// life left there. It is read in whole sectors, into memory at a page.
type madeDisk struct {
	t    *testing.T
	name string
	size int64
	page map[int64][]byte
}

// fewDisk is one that takes a place which others wait for.
type fewDisk struct {
	*madeDisk
	reads int
}

func (d *fewDisk) EndRead() {}
func (d *fewDisk) ReadAt(p []byte, off int64) (int, error) {
	d.reads++
	return d.madeDisk.ReadAt(p, off)
}

// orderDisk is one that turns out, after some reads, to be given from its start to its
// end only: a step back by more than a little reads all of it again up to there.
type orderDisk struct {
	*madeDisk
	after, reads int
	at, again    int64
}

func (d *orderDisk) Ranged() bool { return d.reads < d.after }
func (d *orderDisk) ReadAt(p []byte, off int64) (int, error) {
	if d.reads++; off < d.at-1<<20 {
		d.at, d.again = 0, d.again+1
	}
	if d.at < off {
		d.at = off
	}
	return d.madeDisk.ReadAt(p, off)
}

func (d *madeDisk) Info() inventory.Disk {
	return inventory.Disk{Name: d.name, Size: d.size, SectorSize: 512}
}

func (d *madeDisk) at(n int64) []byte {
	if d.page[n] == nil {
		d.page[n] = []byte(strings.Repeat("what was here  \n", 256))
	}
	return d.page[n]
}

func (d *madeDisk) put(b []byte, off int64) {
	for len(b) > 0 {
		n := copy(d.at(off / 4096)[off%4096:], b)
		b, off = b[n:], off+int64(n)
	}
}

func (d *madeDisk) ReadAt(p []byte, off int64) (int, error) {
	if off%512 != 0 || len(p)%512 != 0 || uintptr(unsafe.Pointer(&p[0]))%4096 != 0 || off+int64(len(p)) > d.size {
		d.t.Fatalf("read of %d bytes at %d", len(p), off)
	}
	for n := 0; n < len(p); {
		at := off + int64(n)
		if b := d.page[at/4096]; b != nil {
			n += copy(p[n:], b[at%4096:])
		} else {
			n += copy(p[n:], "what was here  \n")
		}
	}
	return len(p), nil
}

// madeNTFS is an NTFS volume at work: used is what it knows in memory, shown what
// its map on the disk says.
type madeNTFS struct {
	d                        *madeDisk
	r                        *rand.Rand
	base, length             int64
	cs, clusters, rec        int64
	used, shown              []bool
	mft, mirror, log, bitmap []lcnRun
	sleep                    []lcnRun // hiberfil.sys
	at                       [2]int64 // the log's two first pages: how far
	form                     [2]int
	inUse                    [2]bool
	clean                    bool // the log says that the volume is clean
	marks                    int
	asleep                   string
	names                    []string // in System Volume Information
}

// take gives out n clusters in up to pieces places.
func (v *madeNTFS) take(n int64, pieces int) (runs []lcnRun) {
	vcn := int64(0)
	for ; pieces > 0; pieces-- {
		k := n
		if pieces > 1 {
			k = 1 + v.r.Int63n(n)
		}
	search:
		for {
			lcn := v.r.Int63n(v.clusters - k)
			for c := lcn; c < lcn+k; c++ {
				if v.used[c] {
					continue search
				}
			}
			for c := lcn; c < lcn+k; c++ {
				v.used[c] = true
			}
			runs = append(runs, lcnRun{vcn, lcn, k})
			break
		}
		if vcn, n = vcn+k, n-k; n == 0 {
			break
		}
	}
	return runs
}

func (v *madeNTFS) needs(bytes int64) int64 { return (bytes + v.cs - 1) / v.cs }

func newMadeNTFS(d *madeDisk, r *rand.Rand, base, length int64) *madeNTFS {
	v := &madeNTFS{d: d, r: r, base: base, length: length, cs: 512 << uint(r.Intn(6)), rec: 1024 << uint(2*r.Intn(2)), form: [2]int{1, 1}, inUse: [2]bool{true, true}}
	v.clusters = (length/512 - 1) / (v.cs / 512)
	v.used, v.shown = make([]bool, v.clusters), make([]bool, v.clusters)
	for c := int64(0); c < v.needs(8192); c++ {
		v.used[c] = true
	}
	v.mft = v.take(v.needs(16*v.rec), 1)
	first := v.mft[0].N
	for _, q := range v.take(v.needs(48*v.rec), 3) {
		v.mft = append(v.mft, lcnRun{first + q.VCN, q.LCN, q.N})
	}
	v.mirror = v.take(v.needs(4*v.rec), 1)
	v.log = v.take(v.needs(64<<10), 1+r.Intn(3))
	v.bitmap = v.take(v.needs((v.clusters+63)/64*8), 1+r.Intn(3))
	v.sleep = v.take(v.needs(64<<10), 1)
	v.at = [2]int64{1000, 1001}
	v.names = []string{"{3808876b-c176-4e48-b7ae-04046e6cc752}", "tracking.log"}
	return v
}

// work: files are written and deleted, and now and then the map follows.
func (v *madeNTFS) work() {
	for i := v.r.Intn(9); i >= 0; i-- {
		if from := v.r.Int63n(v.clusters); v.r.Intn(3) > 0 {
			for c := from; c < v.clusters && c < from+v.clusters/20 && !v.used[c]; c++ {
				v.used[c] = true
			}
		}
		if v.r.Intn(4) == 0 {
			copy(v.shown, v.used)
		}
	}
}

func dataAttr(runs []lcnRun, size int64) []byte {
	var b []byte
	last := int64(0)
	for _, q := range runs {
		if q.LCN < 0 { // a hole
			b = append(b, 0x03, byte(q.N), byte(q.N>>8), byte(q.N>>16))
			continue
		}
		b = append(b, 0x43, byte(q.N), byte(q.N>>8), byte(q.N>>16))
		b = append(b, byte(q.LCN-last), byte((q.LCN-last)>>8), byte((q.LCN-last)>>16), byte((q.LCN-last)>>24))
		last = q.LCN
	}
	a := nonResAttr(attrData, "", 0, append(b, 0))
	binary.LittleEndian.PutUint64(a[48:], uint64(size))
	return a
}

func folder(names map[int64]string) []byte {
	var l [][]byte
	for rec, n := range names {
		l = append(l, indexEntry(rec, n, 0))
	}
	return resAttr(attrIndexRoot, "$I30", indexRoot(false, append(l, indexEntry(0, "", 0x02))...))
}

// put writes b into the file that lies in runs.
func (v *madeNTFS) put(runs []lcnRun, off int64, b []byte) {
	for i := range b {
		for _, q := range runs {
			if c := (off + int64(i)) / v.cs; c >= q.VCN && c < q.VCN+q.N {
				at := v.base + (q.LCN+c-q.VCN)*v.cs + (off+int64(i))%v.cs
				v.d.at(at / 4096)[at%4096] = b[i]
			}
		}
	}
}

// restartPage is one of the two pages at the start of a volume's log.
func restartPage(form int, at int64, inUse, clean bool) []byte {
	b := make([]byte, 4096)
	copy(b, "RSTR")
	le := binary.LittleEndian
	le.PutUint16(b[4:], 30)
	le.PutUint16(b[6:], 9)
	le.PutUint32(b[16:], 4096)
	le.PutUint32(b[20:], 4096)
	le.PutUint16(b[24:], 48)
	le.PutUint16(b[26:], uint16(2-form))
	le.PutUint16(b[28:], uint16(form))
	le.PutUint64(b[48:], uint64(at))
	if !inUse {
		le.PutUint16(b[48+12:], 0xFFFF)
	}
	if clean {
		le.PutUint16(b[48+14:], 2)
	}
	for k := 1; k < 9; k++ {
		copy(b[30+2*k:], b[512*k-2:512*k])
		b[512*k-2], b[512*k-1] = 7, 7
	}
	b[30], b[31] = 7, 7
	return b
}

// store brings to the disk what the reader looks at.
func (v *madeNTFS) store() {
	size := func(runs []lcnRun) (n int64) {
		for _, q := range runs {
			n += q.N * v.cs
		}
		return n
	}
	in := map[int64]string{}
	for i, n := range v.names {
		in[int64(42+i)] = n
	}
	info := make([]byte, 12)
	info[8], info[9], info[10], info[11] = 3, 1, byte(v.marks), byte(v.marks>>8)
	recs := map[int64][]byte{
		recMFT:     dataAttr(v.mft, 64*v.rec),
		recMFTMirr: dataAttr(v.mirror, 4*v.rec),
		recLogFile: dataAttr(v.log, size(v.log)),
		recVolume:  resAttr(attrVolumeInfo, "", info),
		recRoot:    folder(map[int64]string{40: "hiberfil.sys", 41: "System Volume Information", 50: "Windows"}),
		recBitmap:  dataAttr(v.bitmap, (v.clusters+63)/64*8),
		40:         dataAttr(v.sleep, size(v.sleep)),
		41:         folder(in),
	}
	for num, a := range recs {
		b := fileRecord(int(v.rec), true, a)
		binary.LittleEndian.PutUint32(b[44:], uint32(num))
		v.put(v.mft, num*v.rec, b)
		if num < 4 {
			v.put(v.mirror, num*v.rec, b)
		}
	}
	for i := range v.at {
		v.put(v.log, int64(i)*4096, restartPage(v.form[i], v.at[i], v.inUse[i], v.clean))
	}
	m := make([]byte, (v.clusters+63)/64*8)
	for c := range m {
		m[c] = 0xFF // past the end
	}
	for c, u := range v.shown {
		if !u {
			m[c/8] &^= 1 << uint(c%8)
		}
	}
	v.put(v.bitmap, 0, m)
	v.put(v.sleep, 0, append([]byte(v.asleep), make([]byte, 4096)...)[:4096])
	boot := make([]byte, 512)
	copy(boot[3:], "NTFS    ")
	binary.LittleEndian.PutUint16(boot[11:], 512)
	boot[13] = byte(v.cs / 512)
	binary.LittleEndian.PutUint64(boot[40:], uint64(v.length/512-1))
	binary.LittleEndian.PutUint64(boot[48:], uint64(v.mft[0].LCN))
	binary.LittleEndian.PutUint64(boot[56:], uint64(v.mirror[0].LCN))
	if boot[64] = byte(v.rec / v.cs); v.rec < v.cs {
		boot[64] = byte(-(bits.Len64(uint64(v.rec)) - 1))
	}
	v.d.put(boot, v.base)
}

// The rule of closedfs.go against machines that were at work: whatever became of
// them, nothing that is in use is left out; and when Windows has closed the volume
// and nothing else needs it, every whole block that is free is.
func TestWhatIsFreeOnAMachineThatIsOff(t *testing.T) {
	left := map[string]int64{}
	for seed := int64(0); seed < 300; seed++ {
		r := rand.New(rand.NewSource(seed))
		// The first volume lies on the first disk, the second on another.
		var disks []transfer.SourceDisk
		var vols []*madeNTFS
		for i := 0; i < 2; i++ {
			d := &madeDisk{t: t, name: fmt.Sprintf("disk %d", i), size: 24 * mib, page: map[int64][]byte{}}
			base, length := (1+r.Int63n(5000))*512, 8*mib+r.Int63n(10*mib)/512*512
			mbr := make([]byte, 512)
			mbr[510], mbr[511], mbr[446+4] = 0x55, 0xAA, 0x07
			binary.LittleEndian.PutUint32(mbr[446+8:], uint32(base/512))
			binary.LittleEndian.PutUint32(mbr[446+12:], uint32(length/512))
			d.put(mbr, 0)
			v := newMadeNTFS(d, r, base, length)
			v.work()
			disks, vols = append(disks, d), append(vols, v)
		}
		// How each volume ended: alone says what that means for it, all for both.
		alone, all := [2]bool{}, false
		how := ""
		for i, v := range vols {
			copy(v.shown, v.used)
			v.inUse = [2]bool{}
			newer := r.Intn(2) // the page of the log written last
			v.at[newer] = v.at[1-newer] + 5
			w := []string{"closed", "closed", "closed", "clean", "woken", "older page in use", "both pages the same",
				"in use", "in use", "the fast way", "marked", "asleep", "shadow copy", "damaged map", "damaged table", "damaged log", "same, one in use"}[r.Intn(17)]
			how += w + "; "
			switch w {
			case "clean":
				v.inUse, v.clean = [2]bool{true, true}, true
			case "woken":
				v.asleep = "wake"
			case "older page in use":
				v.inUse[1-newer] = true
			case "both pages the same":
				v.at[0] = v.at[1]
			case "same, one in use":
				v.at[0], alone[i] = v.at[1], true
				v.inUse[r.Intn(2)] = true
			case "in use":
				v.inUse[newer], alone[i] = true, true
				v.work() // the map on the disk is behind
			case "the fast way":
				v.form[newer], alone[i] = 2, true
				v.work()
			case "marked":
				v.marks, alone[i] = 1, true
				v.work()
			case "asleep":
				v.asleep, all = "HIBR", true
				v.work()
			case "shadow copy":
				v.names, all = append(v.names, "{0a1b2c3d-0000-1111-2222-333344445555}{3808876b-c176-4e48-b7ae-04046e6cc752}"), true
			}
			v.store()
			tear := func(runs []lcnRun, off int64) { v.put(runs, off+510, []byte{1, 2}) }
			switch w {
			case "damaged map":
				alone[i] = true
				tear(v.mft, recBitmap*v.rec)
			case "damaged table":
				alone[i], all = true, true
				tear(v.mft, 2*v.rec)
			case "damaged log":
				alone[i] = true
				tear(v.log, 4096*int64(r.Intn(2)))
			}
		}
		var lines []string
		free := ClosedFree(disks, 0, func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) })
		for i, v := range vols {
			var want []transfer.Extent
			for at := int64(0); at < v.d.size && !all && !alone[i]; at += transfer.DefaultBlockSize {
				free := at >= v.base && at+transfer.DefaultBlockSize <= v.base+v.clusters*v.cs
				for b := at; free && b < at+transfer.DefaultBlockSize; b += 512 {
					free = !v.used[(b-v.base)/v.cs]
				}
				if free {
					want = append(want, transfer.Extent{Offset: at, Length: transfer.DefaultBlockSize})
				}
			}
			want = mergeExtents(want)
			got := free[i]
			if len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d, %svolume %d (clusters of %d):\ngot  %v\nwant %v\n%s", seed, how, i, v.cs, got, want, strings.Join(lines, "\n"))
			}
			left[strings.Split(how, "; ")[i]] += extentBytes(got)
		}
	}
	for _, w := range []string{"closed", "clean", "woken", "older page in use", "both pages the same"} {
		if left[w] == 0 {
			t.Errorf("%s: nothing was left out", w)
		}
	}
}

// What may hold the shadow copies of a volume and cannot be read here keeps every
// volume whole, and so does a disk that nothing can be told of.
func TestVolumesThatCannotBeLookedInto(t *testing.T) {
	t.Run("few at once", func(t *testing.T) {
		alone := &fewDisk{madeDisk: &madeDisk{t: t, name: "disk", size: 40 * mib, page: map[int64][]byte{}}}
		none := func(string, ...interface{}) {}
		if ClosedFree([]transfer.SourceDisk{alone}, 0, none); alone.reads == 0 {
			t.Error("a machine's only disk was not looked at")
		}
		alone.reads = 0
		if got := ClosedFree([]transfer.SourceDisk{alone, alone}, 0, none); got != nil || alone.reads > 0 {
			t.Errorf("several disks: %v, %d reads", got, alone.reads)
		}
	})
	t.Run("only in order", func(t *testing.T) {
		for _, after := range []int{0, 1, 7, 1000} {
			d := &orderDisk{madeDisk: &madeDisk{t: t, name: "disk", size: 80 * mib, page: map[int64][]byte{}}, after: after}
			mbr := make([]byte, 512)
			mbr[510], mbr[511] = 0x55, 0xAA
			for i, base := range []int64{mib, 40 * mib} {
				mbr[446+16*i+4] = 0x07
				binary.LittleEndian.PutUint32(mbr[446+16*i+8:], uint32(base/512))
				binary.LittleEndian.PutUint32(mbr[446+16*i+12:], uint32(30*mib/512))
				v := newMadeNTFS(d.madeDisk, rand.New(rand.NewSource(base)), base, 30*mib)
				copy(v.shown, v.used)
				v.inUse = [2]bool{}
				v.store()
			}
			d.put(mbr, 0)
			said := ""
			got := ClosedFree([]transfer.SourceDisk{d}, 0, func(f string, a ...interface{}) { said += fmt.Sprintf(f, a...) + "\n" })
			t.Logf("%d reads, %d times from the start again: %s", d.reads, d.again, said)
			left := len(got) > 0 && len(got[0]) > 0
			if d.reads > after || left != (after == 1000) {
				t.Errorf("in order after %d reads: %d reads, %v left out", after, d.reads, got)
			}
		}
	})
	const zeros = "\x00\x00\x00\x00\x00\x00\x00\x00"
	fat32 := strings.Repeat("\x00", 71) + "FAT32   " // BitLocker's first sector says it too
	data := typeData
	dynamic := [16]byte{0xA0, 0x60, 0x9B, 0xAF, 0x31, 0x14, 0x62, 0x4F, 0xBC, 0x68, 0x33, 0x11, 0x71, 0x4A, 0x69, 0xAD}
	pool := [16]byte{0x8F, 0xAF, 0x5C, 0xE7, 0x80, 0xF6, 0xEE, 0x4C, 0xAF, 0xA3, 0xB0, 0x01, 0xE5, 0x6E, 0xFC, 0x2D}
	linux := [16]byte{0xAF, 0x3D, 0xC6, 0x0F, 0x83, 0x84, 0x72, 0x47, 0x8E, 0x79, 0x3D, 0x69, 0xD8, 0x47, 0x7D, 0xE4}
	for _, k := range []struct {
		name  string
		typ   [16]byte
		first string
		used  bool // the map of the volume beside it is
	}{
		{"BitLocker", data, "\xEBX\x90-FVE-FS-" + fat32, false},
		{"ReFS", data, "\x00\x00\x00ReFS\x00\x00\x00\x00", false},
		{"a dynamic disk", dynamic, "", false},
		{"a storage pool", pool, "", false},
		{"NTFS of another kind", linux, "\xEBR\x90NTFS    ", false},
		{"NTFS that makes no sense", data, "\xEBR\x90NTFS    ", false},
		{"something unknown, as under another maker's encryption", data, "", false},
		{"Linux", linux, "", false},
		{"Linux, with a start that is empty", linux, strings.Repeat(zeros, 128) + "\x00\x20\x00\x00", false},
		{"never formatted", data, strings.Repeat(zeros, 16<<10), true},
		{"FAT32", data, "\xEBX\x90MSDOS5.0" + fat32, true},
		{"exFAT", data, "\xEBv\x90EXFAT   ", true},
		{"the EFI partition", typeESP, "\xEBX\x90MSDOS5.0" + fat32, true},
		{"the reserved partition", typeMSR, "", true},
	} {
		d := &madeDisk{t: t, name: "disk", size: 40 * mib, page: map[int64][]byte{}}
		d.put(soundGPT(d.size, gptPart{data, 1, 2048, 2048 + 32767}, gptPart{k.typ, 2, 40960, 40960 + 2047}), 0)
		d.put([]byte(k.first), 40960*512)
		v := newMadeNTFS(d, rand.New(rand.NewSource(1)), 2048*512, 32768*512)
		copy(v.shown, v.used)
		v.inUse = [2]bool{}
		v.store()
		said := ""
		got := ClosedFree([]transfer.SourceDisk{d}, 0, func(f string, a ...interface{}) { said += fmt.Sprintf(f, a...) + "\n" })[0]
		if (len(got) > 0) != k.used {
			t.Errorf("%s: %v\n%s", k.name, got, said)
		}
	}
}

var typeData = [16]byte{0xA2, 0xA0, 0xD0, 0xEB, 0xE5, 0xB9, 0x33, 0x44, 0x87, 0xC0, 0x68, 0xB6, 0xB7, 0x26, 0x99, 0xC7}

// soundGPT is gptDisk with what makes a system go by it: the word in the first sector
// that there is a GPT, and the checksums.
func soundGPT(size int64, parts ...gptPart) []byte {
	b, le := gptDisk(size, parts...), binary.LittleEndian
	b[510], b[511], b[446+4], b[446+8] = 0x55, 0xAA, 0xEE, 1
	le.PutUint32(b[446+12:], uint32(size/512-1))
	h := b[512:]
	le.PutUint32(h[12:], 92)
	le.PutUint32(h[88:], crc32.ChecksumIEEE(b[1024:][:128*128]))
	le.PutUint32(h[16:], crc32.ChecksumIEEE(h[:92]))
	return b
}

// A disk had other lives. What is left of one can look like a volume that Windows has
// closed, and today's files lie in what that one calls free.
func TestWhatAnEarlierLifeOfADiskLeft(t *testing.T) {
	const start = 2048 * 512
	mbr := func(b []byte, i int, typ byte, first uint32) {
		b[446+16*i+4] = typ
		binary.LittleEndian.PutUint32(b[446+16*i+8:], first)
		binary.LittleEndian.PutUint32(b[446+16*i+12:], 32768)
	}
	const fat = 36864 // another partition, formatted with FAT
	const left, table = "of free space is not read", "it has no partition table that is sure"
	for _, k := range []struct {
		name string
		do   func(b []byte, d *madeDisk)
		says string
	}{
		{"nothing", func([]byte, *madeDisk) {}, left},
		{"the disk got an MBR", func(b []byte, _ *madeDisk) { mbr(b, 0, 0x0C, fat) }, table},
		{"it got an empty MBR", func(b []byte, _ *madeDisk) { b[446+4] = 0 }, table},
		{"its first sector was cleared", func(b []byte, _ *madeDisk) { copy(b, make([]byte, 512)) }, table},
		{"both tables are in use", func(b []byte, _ *madeDisk) { mbr(b, 1, 0x0C, fat) }, table},
		{"the GPT is gone", func(b []byte, _ *madeDisk) { mbr(b, 1, 0x07, 2048); b[512] = 0 }, table},
		{"the GPT's head was changed in part", func(b []byte, _ *madeDisk) { b[512+56]++ }, table},
		{"the GPT's list was changed in part", func(b []byte, _ *madeDisk) { b[1024+56]++ }, table},
		{"a RAID of Linux was made of the partition", func(_ []byte, d *madeDisk) { d.put([]byte{0xFC, 0x4E, 0x2B, 0xA9, 1}, start+4096) }, ""},
	} {
		d := &madeDisk{t: t, name: "disk", size: 40 * mib, page: map[int64][]byte{}}
		v := newMadeNTFS(d, rand.New(rand.NewSource(1)), start, 32768*512)
		copy(v.shown, v.used)
		v.inUse = [2]bool{}
		v.store()
		d.put([]byte("\xEBX\x90MSDOS5.0"+strings.Repeat("\x00", 71)+"FAT32   "), fat*512)
		b := soundGPT(d.size, gptPart{typeData, 1, 2048, 2048 + 32767})
		k.do(b, d)
		d.put(b, 0)
		said := ""
		got := ClosedFree([]transfer.SourceDisk{d}, 0, func(f string, a ...interface{}) { said += fmt.Sprintf(f, a...) + "\n" })[0]
		if (len(got) > 0) != (k.says == left) || !strings.Contains(said, k.says) {
			t.Errorf("%s: %v\n%s", k.name, got, said)
		}
	}
	// The machine's other disk.
	for _, k := range []struct {
		name  string
		first string
		used  bool
	}{
		{"new", strings.Repeat("\x00", 128<<10), true},
		{"with an empty table", strings.Repeat("\x00", 510) + "\x55\xAA", true},
		{"with something unknown on all of it", "", false},
		{"with a volume on all of it", "\xEBR\x90NTFS    " + strings.Repeat("\x00", 499) + "\x55\xAA", false},
	} {
		d := &madeDisk{t: t, name: "disk", size: 40 * mib, page: map[int64][]byte{}}
		v := newMadeNTFS(d, rand.New(rand.NewSource(1)), start, 32768*512)
		copy(v.shown, v.used)
		v.inUse = [2]bool{}
		v.store()
		d.put(soundGPT(d.size, gptPart{typeData, 1, 2048, 2048 + 32767}), 0)
		other := &madeDisk{t: t, name: "other", size: 40 * mib, page: map[int64][]byte{}}
		other.put([]byte(k.first), 0)
		got := ClosedFree([]transfer.SourceDisk{d, other}, 0, t.Logf)
		if (len(got[0]) > 0) != k.used || len(got[1]) > 0 {
			t.Errorf("another disk, %s: %v", k.name, got)
		}
	}
}
