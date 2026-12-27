package source

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/rand"
	"strings"
	"testing"
)

// These lists are made here. What ntfs3 itself writes, and what this makes of it, is
// tested in scripts/test-ntfs3-descriptors.sh.

// openDisk is a madeDisk that gives and takes any bytes, as a block device does.
type openDisk struct {
	*madeDisk
	wrote int64
	fail  error
}

func (d *openDisk) ReadAt(p []byte, off int64) (int, error) {
	for n := 0; n < len(p); {
		n += copy(p[n:], d.at((off + int64(n)) / 4096)[(off+int64(n))%4096:])
	}
	return len(p), nil
}

func (d *openDisk) WriteAt(p []byte, off int64) (int, error) {
	if d.fail != nil {
		return 0, d.fail
	}
	d.wrote += int64(len(p))
	d.put(p, off)
	return len(p), nil
}

func (d *openDisk) Sync() error { return nil }

// same: this disk holds what the other one does.
func (d *openDisk) same(o *madeDisk) bool {
	for _, x := range []*madeDisk{d.madeDisk, o} {
		for n := range x.page {
			if !bytes.Equal(d.at(n), o.at(n)) {
				return false
			}
		}
	}
	return true
}

// sdsList is a volume's list of descriptors: is, as it lies on the disk, with what was
// there before behind its end, and should, as it is right.
type sdsList struct {
	r          *rand.Rand
	is, should []byte
	size       int64
	id         uint32
}

func newSDSList(r *rand.Rand) *sdsList {
	l := &sdsList{r: r, is: bytes.Repeat([]byte("what was here  \n"), 5*sdsBlock/16), id: 0xFF}
	l.should = append([]byte(nil), l.is...)
	return l
}

// entry makes one of n bytes for this place.
func (l *sdsList) entry(place int64, n int) []byte {
	b := make([]byte, n)
	l.r.Read(b[sdsHeader:])
	sum := uint32(0)
	for i := sdsHeader; i+4 <= n; i += 4 {
		sum = binary.LittleEndian.Uint32(b[i:]) + (sum<<3 | sum>>29)
	}
	l.id++
	binary.LittleEndian.PutUint32(b, sum)
	binary.LittleEndian.PutUint32(b[4:], l.id)
	binary.LittleEndian.PutUint64(b[8:], uint64(place))
	binary.LittleEndian.PutUint32(b[16:], uint32(n))
	return b
}

// add puts one more entry at the end, as Windows does it or as ntfs3 does
// (ntfs_insert_security): that one leaves what lies before its entry, writes zeros
// behind it up to the next multiple of 16, and counts them to the list.
func (l *sdsList) add(n int, ntfs3 bool) (at int64) {
	end := l.size - sdsBlock // of the last entry, in its first copy
	if l.size == 0 {
		end = 0
	}
	if at = (end + 15) &^ 15; at%sdsBlock+int64(n) > sdsBlock || at/sdsBlock%2 == 1 {
		at = (at-1)/(2*sdsBlock)*(2*sdsBlock) + 2*sdsBlock
	}
	to := at // zeros up to here
	if at/sdsBlock != end/sdsBlock {
		to = (end + sdsBlock - 1) / sdsBlock * sdsBlock
	}
	e := l.entry(at, n)
	if ntfs3 {
		e = append(e, make([]byte, (16-n%16)%16)...)
	}
	for second := int64(0); second <= sdsBlock; second += sdsBlock {
		copy(l.should[end+second:], make([]byte, to-end))
		copy(l.should[at+second:], e)
		copy(l.is[at+second:], e)
		if !ntfs3 {
			copy(l.is[end+second:], make([]byte, to-end))
		}
	}
	l.size = at + sdsBlock + int64(len(e))
	return at
}

// size of a descriptor with its header, now and then a very long one.
func (l *sdsList) some() int {
	if l.r.Intn(3) == 0 {
		return sdsHeader + 20 + 4*l.r.Intn(16000)
	}
	return sdsHeader + 20 + 4*l.r.Intn(90)
}

// store writes the list and the record of $Secure to the volume. split: its places are
// said in more than one record, through an attribute list.
func (l *sdsList) store(v *madeNTFS, runs []lcnRun, split bool) {
	v.putList(runs, l.is)
	part := func(runs []lcnRun) []byte {
		a := dataAttr(runs, l.size)
		a = nonResAttr(attrData, "$SDS", runs[0].VCN, a[64:])
		if runs[0].VCN == 0 {
			binary.LittleEndian.PutUint64(a[48:], uint64(l.size))
			binary.LittleEndian.PutUint64(a[56:], uint64(l.size))
		}
		return a
	}
	recs := map[int64][][]byte{recSecure: {part(runs)}}
	if split {
		k := 1 + v.r.Intn(len(runs)-1)
		list := append(listEntryBytes(0x10, "", 0, recSecure), listEntryBytes(attrData, "$SDS", 0, 30)...)
		list = append(list, listEntryBytes(attrData, "$SDS", runs[k].VCN, 31)...)
		recs = map[int64][][]byte{recSecure: {resAttr(attrList, "", list)}, 30: {part(runs[:k])}, 31: {part(runs[k:])}}
	}
	for num, a := range recs {
		b := fileRecord(int(v.rec), true, a...)
		binary.LittleEndian.PutUint32(b[44:], uint32(num))
		v.put(v.mft, num*v.rec, b)
	}
}

// putList is put for all that the runs hold.
func (v *madeNTFS) putList(runs []lcnRun, b []byte) {
	for _, q := range runs {
		if q.LCN >= 0 {
			v.d.put(b[q.VCN*v.cs:(q.VCN+q.N)*v.cs], v.base+q.LCN*v.cs)
		}
	}
}

// hole: the whole clusters of cs bytes between these two places of the list lie nowhere
// and are zeros.
func (l *sdsList) hole(runs []lcnRun, cs, from, to int64) []lcnRun {
	a, b := (from+cs-1)/cs, to/cs
	if a >= b {
		return runs
	}
	for _, x := range [][]byte{l.is, l.should} {
		copy(x[a*cs:b*cs], make([]byte, (b-a)*cs))
	}
	var before, after []lcnRun
	for _, q := range runs {
		if q.VCN < a {
			before = append(before, q)
			if n := a - q.VCN; n < q.N {
				before[len(before)-1].N = n
			}
		}
		if end := q.VCN + q.N; end > b {
			if q.VCN < b {
				q = lcnRun{b, q.LCN + b - q.VCN, end - b}
			}
			after = append(after, q)
		}
	}
	return append(append(before, lcnRun{a, -1, b - a}), after...)
}

func madeSDS(t *testing.T, seed int64) (*openDisk, *madeNTFS, *sdsList, []lcnRun) {
	r := rand.New(rand.NewSource(seed))
	d := &openDisk{madeDisk: &madeDisk{t: t, name: "vol", size: 16 << 20, page: map[int64][]byte{}}}
	v := newMadeNTFS(d.madeDisk, r, 0, d.size)
	v.store()
	return d, v, newSDSList(r), v.take(v.needs(5*sdsBlock), 2+r.Intn(6))
}

func (d *openDisk) copied() *madeDisk {
	c := *d.madeDisk
	c.page = map[int64][]byte{}
	for n, b := range d.page {
		c.page[n] = append([]byte(nil), b...)
	}
	return &c
}

// Lists that Windows wrote, that ntfs3 added to, and that Windows went on with: what is
// written is the zeros that ntfs3 left out, and where it left none out, nothing. Every
// third list has the hole of ntfs-3g before its last second copy.
func TestGapsThatNTFS3LeavesBecomeZeros(t *testing.T) {
	said := map[string]int{}
	for seed := int64(0); seed < 120; seed++ {
		d, v, l, runs := madeSDS(t, seed)
		check := func(what string) {
			t.Helper()
			runs := runs
			if last := l.size - sdsBlock; seed%3 == 2 {
				if runs = l.hole(runs, v.cs, last, (last-1)/sdsBlock*sdsBlock+sdsBlock); runs[len(runs)-1].LCN >= 0 && len(runs) > 2 {
					said["hole "+what]++
				}
			}
			l.store(v, runs, seed%2 == 1 && len(runs) > 1)
			want := *v
			want.d = d.copied()
			want.putList(runs, l.should)
			wrong := int64(0)
			for i := range l.is[:l.size] {
				if l.is[i] != l.should[i] {
					wrong++
				}
			}
			d.wrote = 0
			line, err := ZeroSDSGaps(d, d.size)
			if err != nil || !d.same(want.d) || strings.HasPrefix(line, "zeroed") != (wrong > 0) || wrong == 0 && d.wrote > 0 {
				t.Fatalf("seed %d, %s: %q %v, %d bytes wrong, %d written, the disk is as it should be: %v", seed, what, line, err, wrong, d.wrote, d.same(want.d))
			}
			copy(l.is, l.should)
			said[strings.Fields(line)[0]+" "+what]++
		}
		for i := 2 + l.r.Intn(14); i > 0; i-- {
			l.add(l.some(), false)
		}
		check("from Windows")
		for i := 1 + l.r.Intn(3); i > 0; i-- {
			l.add(l.some(), true)
		}
		if seed%3 > 0 {
			check("after ntfs3")
		}
		for i := l.r.Intn(3); i > 0; i-- {
			l.add(l.some(), false)
		}
		check("later")
	}
	t.Log(said)
	if said["nothing from Windows"] != 120 || said["zeroed after ntfs3"] < 20 || said["nothing after ntfs3"] == 0 || said["zeroed later"] == 0 || said["hole after ntfs3"] < 10 {
		t.Errorf("the lists did not hold what this is about: %v", said)
	}
}

// What is not known is left alone, and said where nothing can be known.
func TestAListOfDescriptorsThatIsNotKnownIsLeftAlone(t *testing.T) {
	const gapAt = 3 // the entry behind which ntfs3 left a gap
	for name, c := range map[string]struct {
		do   func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64)
		says string // a part of the line, or of the error
		err  bool
	}{
		"as it is": {func(*openDisk, *madeNTFS, *sdsList, []lcnRun, []int64) {}, "zeroed 16 bytes in 2 gap(s)", false},
		"the entry before is damaged": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			for _, second := range []int64{0, sdsBlock} {
				v.put(runs, at[gapAt]+second+30, []byte{l.is[at[gapAt]+second+30] ^ 1})
			}
		}, "nothing to do: 5 entries, 5 in the second copy", false},
		"it is damaged in one copy": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			v.put(runs, at[gapAt]+30, []byte{l.is[at[gapAt]+30] ^ 1})
		}, "zeroed 8 bytes in 1 gap(s)", false},
		"the entry behind is of another place": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			for _, second := range []int64{0, sdsBlock} {
				v.put(runs, at[gapAt+1]+second+8, []byte{l.is[at[gapAt+1]+second+8] ^ 0x10})
			}
		}, "nothing to do", false},
		"no entry at all": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			v.put(runs, 0, make([]byte, 2*sdsBlock))
		}, "nothing in it is an entry", true},
		"it was never written": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			l.store(v, []lcnRun{{0, -1, v.needs(5 * sdsBlock)}}, false)
		}, "nothing in it is an entry", true},
		"it lies behind the volume": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			a := nonResAttr(attrData, "$SDS", 0, []byte{0x43, 0xFF, 0xFF, 0, 0xFF, 0xFF, 0xFF, 0x0F, 0})
			binary.LittleEndian.PutUint64(a[48:], uint64(l.size))
			binary.LittleEndian.PutUint64(a[56:], uint64(l.size))
			b := fileRecord(int(v.rec), true, a)
			b[44] = recSecure
			v.put(v.mft, recSecure*v.rec, b)
		}, "its places make no sense", true},
		"its record was written in part": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			v.put(v.mft, recSecure*v.rec+1022, []byte{1, 2})
		}, "written in part", true},
		"an NTFS of before Windows 2000": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			b := fileRecord(int(v.rec), true, resAttr(attrData, "", make([]byte, 40)))
			b[44] = recSecure
			v.put(v.mft, recSecure*v.rec, b)
		}, "none", false},
		"FAT32": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			d.put([]byte("MSDOS5.0"), 3)
		}, "none", false},
		"the disk takes no writes": {func(d *openDisk, v *madeNTFS, l *sdsList, runs []lcnRun, at []int64) {
			d.fail = errors.New("input/output error")
		}, "input/output error", true},
	} {
		d, v, l, runs := madeSDS(t, 1)
		var at []int64
		for i, n := range []int{120, 172, 316, 184, 120, 104} {
			at = append(at, l.add(n, i > gapAt))
		}
		l.store(v, runs, false)
		c.do(d, v, l, runs, at)
		before := d.copied()
		line, err := ZeroSDSGaps(d, d.size)
		if err != nil {
			line = err.Error()
		}
		if (err != nil) != c.err || !strings.Contains(line, c.says) {
			t.Errorf("%s: %q, an error: %v", name, line, err != nil)
		}
		if changed := !d.same(before); changed != strings.HasPrefix(line, "zeroed") {
			t.Errorf("%s: %q, but the disk was changed: %v", name, line, changed)
		}
	}
}

// The end of a full block, which ntfs3 leaves as it is when its entry does not fit there
// any more. It is written only when both copies say the same of it.
func TestTheEndOfAFullBlockOfDescriptors(t *testing.T) {
	fill := func(l *sdsList) (at []int64) {
		for l.size < 2*sdsBlock-20000 {
			at = append(at, l.add(16020, false))
		}
		return append(at, l.add(60020, true))
	}
	odd := func(place int64) []byte { // says that it belongs here, and is damaged
		b := make([]byte, sdsHeader)
		binary.LittleEndian.PutUint64(b[8:], uint64(place))
		return b
	}
	for name, c := range map[string]struct {
		do     func(l *sdsList, last int64)
		hole   int64 // the last bytes of the block were never written
		zeroed bool
	}{
		"both copies end alike":          {func(*sdsList, int64) {}, 0, true},
		"a part of it lies nowhere":      {func(*sdsList, int64) {}, 4096, true},
		"an entry behind it is damaged":  {func(l *sdsList, last int64) { copy(l.is[last+sdsBlock+16032:], odd(last+16032)) }, 0, false},
		"the last one is damaged in one": {func(l *sdsList, last int64) { l.is[last+100] ^= 1 }, 0, false},
	} {
		d, v, l, runs := madeSDS(t, 7)
		at := fill(l)
		if n := len(at); at[n-1] != 2*sdsBlock {
			t.Fatalf("the last entry lies at 0x%x", at[n-1])
		}
		c.do(l, at[len(at)-2])
		if whole := len(runs); c.hole > 0 {
			if runs = l.hole(runs, v.cs, 2*sdsBlock-c.hole, 2*sdsBlock); len(runs) == whole {
				t.Fatalf("clusters of %d bytes are too large for this", v.cs)
			}
		}
		l.store(v, runs, false)
		want := *v
		if want.d = d.copied(); c.zeroed {
			want.putList(runs, l.should)
		}
		line, err := ZeroSDSGaps(d, d.size)
		if err != nil || strings.HasPrefix(line, "zeroed") != c.zeroed || d.wrote > 0 != c.zeroed || !d.same(want.d) {
			t.Errorf("%s: %q %v, the disk is as it should be: %v", name, line, err, d.same(want.d))
		}
	}
}
