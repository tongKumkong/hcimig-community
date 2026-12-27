package source

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

func TestWhichVolumesKeepTheirShadowCopy(t *testing.T) {
	looked := false
	fine := func() error { looked = true; return nil }
	for _, c := range []struct {
		fs              string
		recorded, table bool
		open            error
		want            string
	}{
		{"NTFS", true, true, nil, ""},
		{"ReFS", true, true, nil, "ReFS"},
		{"NTFS", false, true, nil, "the writes to its disk are not recorded"},
		{"NTFS", true, false, nil, "the partition table of its disk cannot be read"},
		{"NTFS", true, true, errors.New("the running volume cannot be opened: Access is denied."), "the running volume cannot be opened: Access is denied."},
	} {
		looked = false
		open := fine
		if c.open != nil {
			open = func() error { return c.open }
		}
		if got := needsShadow(c.fs, c.recorded, c.table, open); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
		if looked != (c.want == "") {
			t.Errorf("%+v: the volume was looked at: %v", c, looked)
		}
	}
	if l := liveCopyLine([]string{"C:", "D:"}, []string{"E: (ReFS)"}); !strings.Contains(l, "as ordered: C:, D:.") || !strings.HasSuffix(l, "in this copy too: E: (ReFS)") {
		t.Error(l)
	}
	if l := liveCopyLine([]string{"C:"}, nil); strings.Contains(l, "this copy too") {
		t.Error(l)
	}
	if l := liveCopyLine(nil, []string{"C: (the writes to its disk are not recorded)"}); !strings.Contains(l, "every volume keeps its shadow copy: C: (") {
		t.Error(l)
	}
}

// ntfsEntry makes the entry of a file or folder: its name, the folder it is in
// and its marks, then attrs.
func ntfsEntry(in int64, name string, marks uint32, folder bool, attrs ...[]byte) []byte {
	std := make([]byte, 0x48)
	binary.LittleEndian.PutUint32(std[0x20:], marks)
	called := append(make([]byte, 0x42), utf16le(name)...)
	binary.LittleEndian.PutUint64(called, uint64(in)|3<<48)
	called[0x40] = byte(len(name))
	r := fileRecord(4096, true, append([][]byte{resAttr(attrStandard, "", std), resAttr(attrFileName, "", called)}, attrs...)...)
	if folder {
		r[22] |= 2
	}
	return r
}

func dataAt(lcn, n int64) []byte {
	return nonResAttr(attrData, "", 0, encodeRuns([]lcnRun{{0, lcn, n}}))
}

const (
	storeA  = "{0a1b2c3d-0000-11ef-8000-000000000001}" + shadowStorageSuffix
	storeB  = "{0a1b2c3d-0000-11ef-8000-000000000002}" + shadowStorageSuffix
	sysFile = markSystem | 0x2
)

// tornFolder is a volume whose root folder Windows writes while it is read: its
// names read torn for the first looks.
type tornFolder struct {
	fakeRecords
	looks int
}

func (f *tornFolder) Clusters(lcn, n int64) ([]byte, error) {
	b, err := f.fakeRecords.Clusters(lcn, n)
	if lcn == 0x70 && f.looks > 0 {
		f.looks--
		b[510] ^= 0xFF
	}
	return b, err
}

// runningVolume is a volume as it runs: page files in the root and in a folder,
// a hibernation file, two stores of shadow copies and their catalogue.
func runningVolume() *tornFolder {
	node := make([]byte, 4096)
	copy(node, "INDX")
	binary.LittleEndian.PutUint16(node[4:], 0x28)
	binary.LittleEndian.PutUint16(node[6:], 9)
	var body []byte
	for _, e := range []idxName{{recRoot, "."}, {41, "hiberfil.sys"}, {40, "pagefile.sys"}, {31, "Paging"}, {30, "System Volume Information"}} {
		body = append(body, indexEntry(e.Rec, e.Name, 0)...)
	}
	body = append(body, indexEntry(0, "", 0x02)...)
	binary.LittleEndian.PutUint32(node[0x18:], 0x28)
	binary.LittleEndian.PutUint32(node[0x1C:], uint32(0x28+len(body)))
	copy(node[0x18+0x28:], body)
	for k := 1; k <= 8; k++ {
		end := k*512 - 2
		copy(node[0x28+2*k:], node[end:end+2])
		node[end], node[end+1] = 0x09, 0x00
	}
	node[0x28] = 0x09
	list := func(entries ...idxName) []byte {
		var l [][]byte
		for _, e := range entries {
			l = append(l, indexEntry(e.Rec, e.Name, 0))
		}
		return resAttr(attrIndexRoot, "$I30", indexRoot(false, append(l, indexEntry(0, "", 0x02))...))
	}
	return &tornFolder{fakeRecords: fakeRecords{cs: 4096, clusters: map[int64][]byte{0x70: node}, recs: map[int64][]byte{
		recRoot: ntfsEntry(recRoot, ".", sysFile, true, resAttr(attrIndexRoot, "$I30", indexRoot(true, indexEntry(0, "", 0x03))),
			nonResAttr(attrIndexAlloc, "$I30", 0, []byte{0x11, 0x01, 0x70, 0})),
		30: ntfsEntry(recRoot, "System Volume Information", sysFile, true, list(idxName{42, storeA}, idxName{45, storeB}, idxName{43, shadowStorageSuffix}, idxName{44, "tracking.log"})),
		31: ntfsEntry(recRoot, "Paging", 0, true, list(idxName{46, "second.sys"})),
		40: ntfsEntry(recRoot, "pagefile.sys", sysFile, false, dataAt(1000, 100)),
		41: ntfsEntry(recRoot, "hiberfil.sys", sysFile, false, dataAt(2000, 50)),
		42: ntfsEntry(30, storeA, sysFile, false, dataAt(3000, 30)),
		43: ntfsEntry(30, shadowStorageSuffix, sysFile, false, dataAt(4000, 16)),
		44: ntfsEntry(30, "tracking.log", sysFile, false, dataAt(5000, 5)),
		45: ntfsEntry(30, storeB, sysFile, false, dataAt(6000, 7)),
		46: ntfsEntry(31, "second.sys", sysFile, false, dataAt(7000, 3)),
	}}}
}

// Only what is a page file, the hibernation file or a store of shadow copies by
// its own entry is left out: a folder read from the disk of a running machine can
// name a file that is gone and whose place in the file table another one has.
func TestFilesOfARunningVolumeThatAreNotRead(t *testing.T) {
	const base, cs = 1 << 20, 4096
	all := map[string]int64{`\pagefile.sys`: 1000, `\hiberfil.sys`: 2000, `\Paging\second.sys`: 7000,
		shadowStorageDir + `\` + storeA: 3000, shadowStorageDir + `\` + storeB: 6000}
	but := func(path string) map[string]int64 {
		m := map[string]int64{}
		for p, lcn := range all {
			if p != path {
				m[p] = lcn
			}
		}
		return m
	}
	for _, c := range []struct {
		name   string
		change func(v *tornFolder)
		want   map[string]int64 // path: its first cluster
		say    string           // in the lines
	}{
		{"as it should be", func(v *tornFolder) {}, all, ""},
		{"torn, then not", func(v *tornFolder) { v.looks = tornLooks - 1 }, all, ""},
		{"torn at every look", func(v *tornFolder) { v.looks = 1 << 20 }, nil, "C: pagefile.sys: read as before, the names in its folder cannot be read"},
		{"another file has its place", func(v *tornFolder) {
			v.recs[41] = ntfsEntry(recRoot, "report.docx", sysFile, false, dataAt(2000, 50))
		}, but(`\hiberfil.sys`), "C: hiberfil.sys: read as before, its place in the file table is another file's"},
		{"the same name in another folder", func(v *tornFolder) {
			v.recs[42] = ntfsEntry(31, storeA, sysFile, false, dataAt(3000, 30))
		}, but(shadowStorageDir + `\` + storeA), storeA + ": read as before, its place in the file table is another file's"},
		{"deleted since", func(v *tornFolder) { delete(v.recs, 41) }, but(`\hiberfil.sys`), ""},
		{"somebody's file of that name", func(v *tornFolder) {
			v.recs[46] = ntfsEntry(31, "second.sys", 0x20, false, dataAt(7000, 3))
		}, but(`\Paging\second.sys`), errNotPlain.Error()},
		{"a folder of that name", func(v *tornFolder) {
			v.recs[40] = ntfsEntry(recRoot, "pagefile.sys", sysFile, true, dataAt(1000, 100))
		}, but(`\pagefile.sys`), errNotPlain.Error()},
		{"a link of that name", func(v *tornFolder) {
			v.recs[40] = ntfsEntry(recRoot, "pagefile.sys", sysFile|markLink, false, dataAt(1000, 100))
		}, but(`\pagefile.sys`), errNotPlain.Error()},
		{"in a folder that is a link", func(v *tornFolder) {
			v.recs[31] = ntfsEntry(recRoot, "Paging", markLink, true)
		}, but(`\Paging\second.sys`), errNotPlain.Error()},
		{"compressed", func(v *tornFolder) {
			v.recs[46] = ntfsEntry(31, "second.sys", sysFile|markCompressed, false, dataAt(7000, 3))
		}, but(`\Paging\second.sys`), errCompressed.Error()},
		{"in its entry", func(v *tornFolder) {
			v.recs[46] = ntfsEntry(31, "second.sys", sysFile, false, resAttr(attrData, "", []byte("a few bytes")))
		}, but(`\Paging\second.sys`), errNoClusters.Error()},
		{"a part of it is another file's", func(v *tornFolder) {
			v.recs[40] = ntfsEntry(recRoot, "pagefile.sys", sysFile, false, resAttr(attrList, "", listEntryBytes(attrData, "", 0, 50)))
			part := fileRecord(1024, true, dataAt(9000, 9))
			binary.LittleEndian.PutUint64(part[32:], 77|1<<48)
			v.recs[50] = part
		}, but(`\pagefile.sys`), "it is another file's by now"},
	} {
		v := runningVolume()
		c.change(v)
		f := &runningFiles{src: v, cs: cs}
		files, lines := f.notRead("C:", []string{`C:\pagefile.sys 1024 4096`, `C:\Paging\second.sys`}, base, 1<<40, 1<<20)
		got := map[string]int64{}
		for _, s := range files {
			if len(s.Ext) != 1 || s.Bytes != s.Ext[0].Length {
				t.Fatalf("%s: %+v", c.name, s)
			}
			got[s.Path] = (s.Ext[0].Offset - base) / cs
		}
		if len(got)+len(c.want) > 0 && !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: left out %v, want %v", c.name, got, c.want)
		}
		if said := strings.Join(lines, "\n"); !strings.Contains(said, c.say) || c.say == "" && strings.Contains(said, "read as before") {
			t.Errorf("%s: %q", c.name, said)
		}
	}
	// In many pieces, listed in other entries: all of it.
	v := runningVolume()
	v.recs[40] = ntfsEntry(recRoot, "pagefile.sys", sysFile, false, resAttr(attrList, "", append(listEntryBytes(attrData, "", 0, 50), listEntryBytes(attrData, "", 9, 51)...)))
	for num, a := range map[int64][]byte{50: dataAt(9000, 9), 51: nonResAttr(attrData, "", 9, encodeRuns([]lcnRun{{9, 9500, 4}}))} {
		v.recs[num] = fileRecord(1024, true, a)
		binary.LittleEndian.PutUint64(v.recs[num][32:], 40|1<<48)
	}
	files, _ := (&runningFiles{src: v, cs: cs}).notRead("C:", nil, base, 1<<40, 1<<20)
	if len(files) == 0 || files[0].Path != `\pagefile.sys` || files[0].Bytes != 13*cs {
		t.Errorf("%+v", files)
	}
}

// Copies read while Windows runs and copies from shadow copies follow each other
// in any order, the last one from a shadow copy. Files come and go, their content
// reaches the disk late, the page file moves, the applications write into the
// shadow copies, and the record of writes is lost now and then: whatever is in
// use on the last shadow copy, the new VM holds.
func TestTheFinalCopyBringsWhatCopiesOfARunningWindowsMissed(t *testing.T) {
	late := 0
	for seed := int64(0); seed < 400; seed++ {
		r := rand.New(rand.NewSource(seed))
		m := &modelVolume{r: r, data: make([]byte, 400), used: make([]bool, 400), wrote: map[int]bool{}, cached: map[int]byte{}, page: map[int]bool{}}
		m.work(500)
		vm, h := make([]byte, len(m.data)), &freeHist{}
		copies := 2 + r.Intn(5)
		for n := 1; n <= copies; n++ {
			final := n == copies
			running := !final && r.Intn(3) > 0
			byRecord := n > 1 && r.Intn(5) > 0
			since := m.wrote // the cut
			m.wrote = map[int]bool{}
			m.work(3)
			from := m.data
			var free, liveFree, unstable []transfer.Extent
			if running {
				liveFree = mergeExtents(append(m.free(), m.pageAt()...))
				late += len(m.cached)
			} else {
				m.flush()
				from = append([]byte(nil), m.data...)
				free = mergeExtents(append(m.free(), m.pageAt()...))
				for k := 0; k < 4; k++ { // the applications, in the shadow copy
					if c := r.Intn(len(from)); m.used[c] && !m.page[c] {
						from[c] ^= 0x55
						unstable = append(unstable, transfer.Extent{Offset: int64(c), Length: 1})
					}
				}
				unstable = mergeExtents(unstable)
			}
			used := append([]bool(nil), m.used...)
			page := m.pageAt()
			m.work(2)
			for c := range m.wrote { // up to the second cut
				since[c] = true
			}
			tok, before := fmt.Sprint(n), fmt.Sprint(n-1)
			want := []transfer.Extent{{Offset: 0, Length: int64(len(m.data))}}
			if byRecord {
				want = append([]transfer.Extent(nil), unstable...)
				for c := range since {
					want = append(want, transfer.Extent{Offset: int64(c), Length: 1})
				}
				again, ok := h.usedSince(before, tok, unreadAreas(free, liveFree))
				if !ok {
					t.Fatal("the copy before is not remembered")
				}
				want = mergeExtents(append(want, again...))
			}
			h.add(tok, append(unreadAreas(free, liveFree), unstable...))
			out := leftOut(free, liveFree, final)
			for c := range vm {
				if r.Intn(8) == 0 {
					m.work(1)
				}
				if inExtents(want, c) {
					vm[c] = from[c]
					if inExtents(out, c) {
						vm[c] = 0
					}
				}
			}
			if !final {
				continue
			}
			for c := range vm {
				if used[c] && !inExtents(page, c) && vm[c] != from[c] {
					t.Fatalf("seed %d, %d copies: cluster %d holds %d on the new VM, %d on the source", seed, copies, c, vm[c], from[c])
				}
			}
		}
	}
	if late < 1000 {
		t.Fatalf("only %d clusters were not on the disk yet when a copy began: the test no longer tests that", late)
	}
}

// pageAt is where the page file lies.
func (m *modelVolume) pageAt() (ext []transfer.Extent) {
	for c := range m.page {
		ext = append(ext, transfer.Extent{Offset: int64(c), Length: 1})
	}
	return mergeExtents(ext)
}

// flush brings what Windows has in memory to the disk.
func (m *modelVolume) flush() {
	var all []int
	for c := range m.cached {
		all = append(all, c)
	}
	sort.Ints(all)
	for _, c := range all {
		m.data[c], m.wrote[c] = m.cached[c], true
		delete(m.cached, c)
	}
}
