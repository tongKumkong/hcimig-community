package source

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// ntfsModel is an NTFS volume in memory: a file table of real entries, files
// that lie in runs all over it, and for every cluster a number that stands for
// what it holds. What an ordinary write touches is noted, as the record of
// writes does; what the disk copies by itself is not.
type ntfsModel struct {
	r        *rand.Rand
	start    int64 // where the volume lies on the disk
	cs, size int64 // bytes of a cluster and of an entry
	holds    []uint64
	owner    []int64 // 0: free, -1: NTFS's own, else the file
	table    []lcnRun
	mft      []byte
	entries  int64
	files    map[int64]*ntfsModelFile
	written  []transfer.Extent
}

type ntfsModelFile struct {
	runs  []lcnRun
	parts []int64 // the entries that hold its runs when one is not enough
	time  uint64
}

func encodeRuns(runs []lcnRun) []byte {
	var b []byte
	at := int64(0)
	for _, r := range runs {
		b = append(b, 0x44)
		b = binary.LittleEndian.AppendUint32(b, uint32(r.N))
		b = binary.LittleEndian.AppendUint32(b, uint32(int32(r.LCN-at)))
		at = r.LCN
	}
	return append(b, 0)
}

func newNTFSModel(r *rand.Rand) *ntfsModel {
	m := &ntfsModel{r: r, start: int64(1+r.Intn(100)) << 20, cs: 512 << uint(r.Intn(5)), size: 1024, files: map[int64]*ntfsModelFile{}}
	if r.Intn(4) == 0 {
		m.size = 4096
	}
	n := int64(3000)
	m.holds, m.owner = make([]uint64, n), make([]int64, n)
	m.entries = 160
	// The file table in two or three pieces, and room for more entries at
	// its end that holds rubbish.
	need := (m.entries+8)*m.size/m.cs + 1
	unit := (4096 + m.cs - 1) / m.cs
	need = (need + unit - 1) / unit * unit
	at := int64(64)
	for vcn := int64(0); vcn < need; {
		k := unit * int64(1+r.Intn(int(need/unit)))
		if k > need-vcn {
			k = need - vcn
		}
		m.table = append(m.table, lcnRun{VCN: vcn, LCN: at, N: k})
		for c := at; c < at+k; c++ {
			m.owner[c] = -1
		}
		vcn, at = vcn+k, at+k+unit*int64(r.Intn(9))
	}
	m.mft = make([]byte, need*m.cs)
	r.Read(m.mft[m.entries*m.size:])
	a := nonResAttr(attrData, "", 0, encodeRuns(m.table))
	binary.LittleEndian.PutUint64(a[48:], uint64(m.entries*m.size))
	copy(m.mft, fileRecord(int(m.size), true, a))
	for num := int64(1); num < firstUserRecord; num++ {
		// NTFS's own: its places are in the record of writes always.
		copy(m.mft[num*m.size:], fileRecord(int(m.size), true, nonResAttr(attrData, "", 0, encodeRuns([]lcnRun{{0, num, 1}}))))
		m.owner[num] = -1
	}
	return m
}

func (m *ntfsModel) Record(num int64) ([]byte, error) {
	if num < 0 || num >= m.entries || string(m.mft[num*m.size:][:4]) != "FILE" || m.mft[num*m.size+22]&1 == 0 {
		return nil, fmt.Errorf("file record %d is %w", num, errRecordFree)
	}
	rec := append([]byte(nil), m.mft[num*m.size:][:m.size]...)
	return rec, fixupRecord(rec, 512)
}

func (m *ntfsModel) Clusters(lcn, n int64) ([]byte, error) {
	b := make([]byte, 0, n*m.cs)
	for ; n > 0; lcn, n = lcn+1, n-1 {
		c := make([]byte, m.cs)
		for _, t := range m.table {
			if lcn >= t.LCN && lcn < t.LCN+t.N {
				copy(c, m.mft[(t.VCN+lcn-t.LCN)*m.cs:])
			}
		}
		b = append(b, c...)
	}
	return b, nil
}

// put writes an entry: NTFS writes its file table in pages of 4 KiB.
func (m *ntfsModel) put(num int64, rec []byte) {
	copy(m.mft[num*m.size:], rec)
	for off := num * m.size; off < (num+1)*m.size; off += 512 {
		for _, t := range m.table {
			if vcn := off / m.cs; vcn >= t.VCN && vcn < t.VCN+t.N {
				at := m.start + (t.LCN+vcn-t.VCN)*m.cs + off%m.cs
				m.written = append(m.written, transfer.Extent{Offset: at &^ 4095, Length: 4096})
			}
		}
	}
}

func (m *ntfsModel) free() (nums []int64) {
	for num := int64(firstUserRecord); num < m.entries; num++ {
		if m.mft[num*m.size+22]&1 == 0 {
			nums = append(nums, num)
		}
	}
	return nums
}

// save writes the entries of a file: its base entry only when all is set or
// it is new there, else those whose content is not what the table holds.
func (m *ntfsModel) save(num int64, all bool) {
	f := m.files[num]
	const each = 6 // runs in one entry
	std := make([]byte, 48)
	binary.LittleEndian.PutUint64(std, f.time)
	attrs := [][]byte{resAttr(0x10, "", std)}
	parts := f.parts
	f.parts = nil
	m.mft[num*m.size+22] |= 1 // taken: no part of the file goes there
	recs := map[int64][]byte{}
	if len(f.runs) <= each {
		name := ""
		if num%7 == 0 {
			name = "stream"
		}
		if len(f.runs) > 0 {
			attrs = append(attrs, nonResAttr(attrData, name, 0, encodeRuns(f.runs)))
		} else {
			attrs = append(attrs, resAttr(attrData, "", []byte("a few bytes")))
		}
	} else {
		var list []byte
		for i := 0; i < len(f.runs); i += each {
			j := i + each
			if j > len(f.runs) {
				j = len(f.runs)
			}
			var p int64
			if len(parts) > 0 {
				p, parts = parts[0], parts[1:]
			} else {
				fr := m.free()
				p = fr[m.r.Intn(len(fr))]
			}
			rec := fileRecord(int(m.size), true, nonResAttr(attrData, "", f.runs[i].VCN, encodeRuns(f.runs[i:j])))
			binary.LittleEndian.PutUint64(rec[32:], uint64(num)|7<<48)
			copy(m.mft[p*m.size+22:], []byte{1}) // taken; written below
			recs[p] = rec
			f.parts = append(f.parts, p)
			list = append(list, listEntryBytes(attrData, "", f.runs[i].VCN, p)...)
		}
		attrs = append(attrs, resAttr(attrList, "", list))
	}
	recs[num] = fileRecord(int(m.size), true, attrs...)
	for _, p := range parts {
		m.drop(p)
	}
	for p, rec := range recs {
		if all && p == num || !reflect.DeepEqual(rec, m.mft[p*m.size:][:m.size]) {
			m.put(p, rec)
		}
	}
}

func (m *ntfsModel) drop(num int64) {
	rec := fileRecord(int(m.size), true)
	rec[22] = 0
	m.put(num, rec)
}

// take gives a file n clusters more, wherever there is room.
func (m *ntfsModel) take(num int64, n int) (got []lcnRun) {
	f := m.files[num]
	vcn := int64(0)
	if k := len(f.runs); k > 0 {
		vcn = f.runs[k-1].VCN + f.runs[k-1].N
	}
	for c := int64(m.r.Intn(len(m.owner))); n > 0; n-- {
		for tries := 0; m.owner[c] != 0; tries++ {
			if tries > len(m.owner) {
				return got
			}
			c = (c + 1) % int64(len(m.owner))
		}
		m.owner[c] = num
		if k := len(f.runs); k > 0 && f.runs[k-1].LCN+f.runs[k-1].N == c {
			f.runs[k-1].N++
		} else {
			f.runs = append(f.runs, lcnRun{VCN: vcn, LCN: c, N: 1})
		}
		got = append(got, lcnRun{LCN: c, N: 1})
		vcn++
		if m.r.Intn(6) == 0 {
			c = int64(m.r.Intn(len(m.owner)))
		}
	}
	return got
}

// fill puts new content into runs: by itself (no write is seen) or not.
func (m *ntfsModel) fill(runs []lcnRun, itself bool) {
	for _, r := range runs {
		for c := r.LCN; c < r.LCN+r.N; c++ {
			m.holds[c] = m.r.Uint64()
		}
		if !itself {
			m.written = append(m.written, transfer.Extent{Offset: m.start + r.LCN*m.cs, Length: r.N * m.cs})
		}
	}
}

func (m *ntfsModel) step() {
	var nums []int64
	for num := int64(firstUserRecord); num < m.entries; num++ {
		if m.files[num] != nil {
			nums = append(nums, num)
		}
	}
	itself := m.r.Intn(2) == 0
	if len(nums) == 0 || m.r.Intn(4) == 0 {
		fr := m.free()
		if len(fr) < 20 {
			return
		}
		num := fr[m.r.Intn(len(fr))]
		m.files[num] = &ntfsModelFile{time: 1}
		m.fill(m.take(num, m.r.Intn(60)), itself)
		m.save(num, true)
		return
	}
	num := nums[m.r.Intn(len(nums))]
	f := m.files[num]
	switch m.r.Intn(6) {
	case 0: // deleted: its places are free for others
		for _, r := range f.runs {
			for c := r.LCN; c < r.LCN+r.N; c++ {
				m.owner[c] = 0
			}
		}
		for _, p := range f.parts {
			m.drop(p)
		}
		m.drop(num)
		delete(m.files, num)
	case 1: // emptied and filled again, in the same places
		m.fill(f.runs, itself)
		m.save(num, true)
	case 2: // grown, and still open
		if len(m.free()) < 20 || len(f.runs) > 90 {
			return
		}
		m.fill(m.take(num, 1+m.r.Intn(30)), itself)
		m.save(num, false)
	case 3: // written in place, and closed
		m.fill(f.runs, itself)
		f.time++
		m.save(num, false)
	case 4: // written in place, and still open: ordinary writes only
		m.fill(f.runs, false)
	case 5: // renamed
		f.time++
		m.save(num, false)
	}
}

// covers: every byte of [off, off+n) lies in ext (sorted and merged).
func covers(ext []transfer.Extent, off, n int64) bool {
	return len(subtractExtents([]transfer.Extent{{Offset: off, Length: n}}, ext)) == 0
}

// Whatever files are made, grown, emptied, replaced and deleted between two
// passes, and however much of their content the disk copied by itself: every
// cluster that a file has at the second pass and that does not hold what it
// held at the first is in the record of writes, was free then, or is named by
// touchedFiles; and only files with an entry in the record are named.
func TestWhatADiskCopiedByItselfIsRead(t *testing.T) {
	unseen := 0
	for seed := int64(1); seed <= 400; seed++ {
		r := rand.New(rand.NewSource(seed))
		m := newNTFSModel(r)
		for n := r.Intn(60); n > 0; n-- {
			m.step()
		}
		was, owned := append([]uint64(nil), m.holds...), append([]int64(nil), m.owner...)
		m.written = nil
		for n := 1 + r.Intn(40); n > 0; n-- {
			m.step()
		}
		written := mergeExtents(m.written)
		v := ntfsVol{what: "D:", start: m.start, length: int64(len(m.holds)) * m.cs, src: m, cs: m.cs, clusters: int64(len(m.holds))}
		got, files, err := touchedFiles(v, written)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		touched := map[int64]bool{}
		for num, f := range m.files {
			for _, p := range append([]int64{num}, f.parts...) {
				for off := p * m.size; off < (p+1)*m.size; off += 512 {
					for _, tr := range m.table {
						if vcn := off / m.cs; vcn >= tr.VCN && vcn < tr.VCN+tr.N && covers(written, m.start+(tr.LCN+vcn-tr.VCN)*m.cs+off%m.cs, 512) {
							touched[num] = true
						}
					}
				}
			}
		}
		with := 0
		for c := range m.holds {
			at := m.start + int64(c)*m.cs
			named := covers(got, at, m.cs)
			if o := m.owner[c]; named != (o > 0 && touched[o]) {
				t.Fatalf("seed %d: cluster %d of file %d: named %v, its entry was written: %v", seed, c, o, named, touched[o])
			}
			if m.owner[c] > 0 && m.holds[c] != was[c] && owned[c] != 0 && !covers(written, at, m.cs) {
				unseen++
				if !named {
					t.Fatalf("seed %d: cluster %d of file %d was copied by the disk itself and is not named", seed, c, m.owner[c])
				}
			}
		}
		for num := range touched {
			if len(m.files[num].runs) > 0 {
				with++
			}
		}
		if files != with {
			t.Fatalf("seed %d: %d files said, %d have an entry in the record", seed, files, with)
		}
	}
	if unseen < 1000 {
		t.Fatalf("the record of writes alone missed %d clusters only: the test no longer tests anything", unseen)
	}
}

// What cannot be told is read whole, and said; what the record holds anyway
// makes no line.
func TestOffloadedAreas(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	m := newNTFSModel(r)
	m.files[40] = &ntfsModelFile{time: 1}
	runs := m.take(40, 50)
	m.save(40, true)
	v := ntfsVol{what: "D:", start: m.start, length: int64(len(m.holds)) * m.cs, src: m, cs: m.cs, clusters: int64(len(m.holds))}
	ext, lines := offloadedAreas("PhysicalDrive3", []ntfsVol{v}, m.written)
	var sum int64
	for _, e := range ext {
		sum += e.Length
	}
	if sum != 50*m.cs || len(lines) != 1 || !strings.Contains(lines[0], "of the 1 file(s) on D: that changed") {
		t.Fatalf("%d bytes named, want %d: %q", sum, 50*m.cs, lines)
	}
	m.fill(runs, false)
	if _, lines := offloadedAreas("PhysicalDrive3", []ntfsVol{v}, m.written); len(lines) != 0 {
		t.Fatalf("a line for what the record holds: %q", lines)
	}
	if ext, lines := offloadedAreas("PhysicalDrive3", []ntfsVol{v}, nil); len(ext)+len(lines) != 0 {
		t.Fatalf("nothing was written: %v %q", ext, lines)
	}
	whole := []transfer.Extent{{Offset: v.start, Length: v.length}}
	torn := *m
	torn.mft = append([]byte(nil), m.mft...)
	torn.mft[41*m.size-2] ^= 0xFF // the last sector of entry 40
	bad := v
	bad.src = &torn
	for name, v := range map[string]ntfsVol{"torn": bad, "no file table": {what: "E:", start: v.start, length: v.length}} {
		ext, lines := offloadedAreas("PhysicalDrive3", []ntfsVol{v}, m.written)
		if !reflect.DeepEqual(ext, whole) || len(lines) != 1 || !strings.Contains(lines[0], "the whole volume is read") {
			t.Fatalf("%s: %v %q", name, ext, lines)
		}
	}
	for code, want := range map[uint32]bool{0: true, 1: false, 50: false, 87: false, 316: false, 1117: true} {
		if canOffload(code) != want {
			t.Errorf("error %d: can copy by itself = %v", code, !want)
		}
	}
}

// busyTable is the file table of a running volume: entry num reads torn for the
// first looks at it, and the files in gone were deleted after it was read.
type busyTable struct {
	*ntfsModel
	num   int64
	looks int
	gone  map[int64]bool
}

func (b *busyTable) Clusters(lcn, n int64) ([]byte, error) {
	is, err := b.ntfsModel.Clusters(lcn, n)
	if b.looks > 0 {
		torn := *b.ntfsModel
		torn.mft = append([]byte(nil), b.mft...)
		torn.mft[(b.num+1)*b.size-2] ^= 0xFF
		if was, _ := torn.Clusters(lcn, n); !bytes.Equal(was, is) {
			b.looks--
			return was, err
		}
	}
	return is, err
}

func (b *busyTable) Record(num int64) ([]byte, error) {
	if b.gone[num] {
		return nil, fmt.Errorf("file record %d is %w", num, errRecordFree)
	}
	return b.ntfsModel.Record(num)
}

// A copy that is read while Windows runs meets entries of the file table that
// are being written, and files that are deleted a moment later. On a file server
// that is every copy: neither is a reason to read a whole volume.
func TestOffloadedAreasOfARunningVolume(t *testing.T) {
	m := newNTFSModel(rand.New(rand.NewSource(5)))
	for _, f := range [][2]int{{40, 5}, {60, 200}} {
		num := int64(f[0])
		m.files[num] = &ntfsModelFile{time: 1}
		m.take(num, f[1])
		m.save(num, true)
	}
	if len(m.files[40].parts) != 0 || len(m.files[60].parts) == 0 {
		t.Fatal("file 40 no longer has one entry and file 60 many")
	}
	read := func(b *busyTable) (sum int64, lines []string) {
		b.ntfsModel = m
		v := ntfsVol{what: "D:", start: m.start, length: int64(len(m.holds)) * m.cs, src: b, cs: m.cs, clusters: int64(len(m.holds))}
		ext, lines := offloadedAreas("PhysicalDrive3", []ntfsVol{v}, m.written)
		for _, e := range ext {
			sum += e.Length
		}
		return sum / m.cs, lines
	}
	for name, c := range map[string]struct {
		b    busyTable
		want int64
	}{
		"nothing in the way":            {busyTable{}, 205},
		"torn twice, then whole":        {busyTable{num: 40, looks: 2}, 205},
		"deleted since, in one entry":   {busyTable{gone: map[int64]bool{40: true}}, 205},
		"deleted since, in many":        {busyTable{gone: map[int64]bool{60: true}}, 5},
		"torn however often it is read": {busyTable{num: 40, looks: 1 << 20}, 3000},
	} {
		if got, lines := read(&c.b); got != c.want || len(lines) != 1 {
			t.Errorf("%s: %d clusters named, want %d: %q", name, got, c.want, lines)
		}
	}
}
