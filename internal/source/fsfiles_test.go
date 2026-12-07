package source

import (
	"encoding/binary"
	"errors"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"hcimig/internal/transfer"
)

// fakeFile serves a file's run list as FSCTL_GET_RETRIEVAL_POINTERS does:
// from the run that holds the cluster asked for, at most per runs a call
// (ERROR_MORE_DATA when more follow). failCall >= 0: that call fails.
type fakeFile struct {
	start    int64 // the file's first VCN (0)
	runs     []vcnRun
	per      int
	failCall int
	calls    int
	asked    []int64
}

func (f *fakeFile) Pointers(vcn int64) ([]byte, bool, error) {
	f.asked = append(f.asked, vcn)
	f.calls++
	if f.calls-1 == f.failCall {
		return nil, false, errors.New("the device is not ready")
	}
	if len(f.runs) == 0 {
		return nil, false, errNoClusters
	}
	prev := f.start
	i := 0
	for i < len(f.runs) && f.runs[i].next <= vcn {
		prev = f.runs[i].next
		i++
	}
	if i == len(f.runs) {
		return nil, false, errNoClusters
	}
	j := i + f.per
	more := true
	if j >= len(f.runs) {
		j, more = len(f.runs), false
	}
	return encodePointers(prev, f.runs[i:j]), more, nil
}

func encodePointers(start int64, runs []vcnRun) []byte {
	b := make([]byte, 16+16*len(runs))
	binary.LittleEndian.PutUint32(b, uint32(len(runs)))
	binary.LittleEndian.PutUint64(b[8:], uint64(start))
	for i, r := range runs {
		binary.LittleEndian.PutUint64(b[16+16*i:], uint64(r.next))
		binary.LittleEndian.PutUint64(b[24+16*i:], uint64(r.lcn))
	}
	return b
}

// refRanges: the byte ranges a run list names, worked out cluster by
// cluster (the reference).
func refRanges(runs []vcnRun, base, limit, cs int64) []transfer.Extent {
	var out []transfer.Extent
	prev := int64(0)
	for _, r := range runs {
		if r.lcn >= 0 {
			for c := int64(0); c < r.next-prev; c++ {
				a := (r.lcn + c) * cs
				b := a + cs
				if b > limit {
					b = limit
				}
				if a < b {
					out = append(out, transfer.Extent{Offset: base + a, Length: b - a})
				}
			}
		}
		prev = r.next
	}
	return mergeExtents(out)
}

func TestFileRangesAgainstReference(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	for seed := 0; seed < 300; seed++ {
		cs := int64(512) << uint(r.Intn(5))
		clusters := int64(10000 + r.Intn(100000))
		base := int64(r.Intn(1<<20)) * 512 // any sector, not aligned to a cluster
		limit := clusters * cs
		if r.Intn(3) == 0 {
			limit -= int64(r.Intn(int(clusters/2))) * cs / 3 // the volume read is shorter: cut there
		}
		var runs []vcnRun
		vcn := int64(0)
		n := 1 + r.Intn(40)
		if r.Intn(4) == 0 {
			n = 5000 + r.Intn(5000) // a fragmented page file: many buffers
		}
		for i := 0; i < n; i++ {
			l := int64(1 + r.Intn(8))
			lcn := int64(r.Intn(int(clusters - l)))
			if r.Intn(6) == 0 {
				lcn = -1 // sparse: not allocated
			}
			vcn += l
			runs = append(runs, vcnRun{next: vcn, lcn: lcn})
		}
		f := &fakeFile{runs: runs, per: 1 + r.Intn(64), failCall: -1}
		if n > 4095 {
			f.per = 4095
		}
		got, err := fileRanges(f, base, limit, cs, clusters)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		want := refRanges(runs, base, limit, cs)
		if !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
			t.Fatalf("seed %d: got %d ranges, want %d (first %v / %v)", seed, len(got), len(want), first(got), first(want))
		}
		if wantCalls := (len(runs) + f.per - 1) / f.per; f.calls != wantCalls {
			t.Fatalf("seed %d: %d calls, want %d", seed, f.calls, wantCalls)
		}
	}
}

func first(e []transfer.Extent) []transfer.Extent {
	if len(e) > 3 {
		return e[:3]
	}
	return e
}

func TestFileRangesRefusesDoubt(t *testing.T) {
	runs := []vcnRun{{10, 100}, {20, -1}, {30, 500}, {40, 900}}
	// An error halfway: nothing kept.
	if got, err := fileRanges(&fakeFile{runs: runs, per: 1, failCall: 2}, 0, 1<<30, 4096, 1000); err == nil || got != nil {
		t.Fatalf("error halfway: %v %v", got, err)
	}
	// Resident or empty: the first call says so.
	if _, err := fileRanges(&fakeFile{per: 1, failCall: -1}, 0, 1<<30, 4096, 1000); !errors.Is(err, errNoClusters) {
		t.Fatalf("resident: %v", err)
	}
	// A run beyond the volume's clusters.
	if _, err := fileRanges(&fakeFile{runs: runs, per: 9, failCall: -1}, 0, 1<<30, 4096, 905); err == nil {
		t.Fatal("a run beyond the volume accepted")
	}
	// A list that goes backwards.
	if _, err := fileRanges(&fakeFile{runs: []vcnRun{{10, 1}, {5, 2}}, per: 9, failCall: -1}, 0, 1<<30, 4096, 1000); err == nil {
		t.Fatal("a list that goes backwards accepted")
	}
	// A buffer that says more runs than it holds.
	b := encodePointers(0, runs)
	if _, _, err := parseRetrievalPointers(b[:len(b)-1]); err == nil {
		t.Fatal("a short buffer accepted")
	}
	// The ranges of the good case, cut at the volume length read.
	got, err := fileRanges(&fakeFile{runs: runs, per: 2, failCall: -1}, 1536, 905*4096, 4096, 1000)
	if err != nil {
		t.Fatal(err)
	}
	want := []transfer.Extent{{Offset: 1536 + 100*4096, Length: 10 * 4096}, {Offset: 1536 + 500*4096, Length: 10 * 4096}, {Offset: 1536 + 900*4096, Length: 5 * 4096}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestVolumeFiles(t *testing.T) {
	files := map[string]*fakeFile{
		`\pagefile.sys`: {runs: []vcnRun{{352256, 1000}, {360448, 400000}}, per: 1, failCall: -1}, // 1408 MiB in two pieces
		`\hiberfil.sys`: {runs: []vcnRun{{10, 50}, {20, 70}}, per: 1, failCall: 1},                // fails halfway
		`\small.sys`:    {per: 1, failCall: -1},                                                   // resident
	}
	open := func(rel string) (retrievalPointers, func(), error) {
		f := files[rel]
		if f == nil {
			return nil, nil, errFileMissing
		}
		return f, func() {}, nil
	}
	got, missing, why := volumeFiles(open, []string{`\pagefile.sys`, `\swapfile.sys`, `\hiberfil.sys`, `\small.sys`}, 1<<20, 40<<30, 4096, 10<<20)
	if len(got) != 1 || got[0].Path != `\pagefile.sys` || got[0].Bytes != 1408<<20 || len(got[0].Ext) != 2 {
		t.Fatalf("files %+v", got)
	}
	if !reflect.DeepEqual(missing, []string{"swapfile.sys"}) {
		t.Fatalf("missing %v", missing)
	}
	if len(why) != 2 || !strings.HasPrefix(why[0], "hiberfil.sys: read as before, the device is not ready") || !strings.Contains(why[1], "small.sys: read as before, it has no clusters") {
		t.Fatalf("why %q", why)
	}
	line := filesLine("C:", got)
	if line != "C: page file and hibernation file: 1.4 GiB in 1 file(s) not read (pagefile.sys 1.4 GiB); they are zeros on the new VM and Windows makes them anew. A crash dump that a blue screen left in the page file is not carried over" {
		t.Fatalf("line %q", line)
	}
	if filesLine("C:", nil) != "" {
		t.Fatal("a line without files")
	}
}

// The file ranges join the free ranges in one sorted list (they may touch
// or overlap), and stay apart for the figures.
func TestWithFiles(t *testing.T) {
	free := []transfer.Extent{{Offset: 100, Length: 50}, {Offset: 400, Length: 100}}
	files := []skipFile{{Path: `\pagefile.sys`, Ext: []transfer.Extent{{Offset: 150, Length: 50}, {Offset: 450, Length: 100}}}, {Path: `\hiberfil.sys`, Ext: []transfer.Extent{{Offset: 10, Length: 20}}}}
	all, own := withFiles(free, files)
	if want := []transfer.Extent{{Offset: 10, Length: 20}, {Offset: 100, Length: 100}, {Offset: 400, Length: 150}}; !reflect.DeepEqual(all, want) {
		t.Fatalf("all %v want %v", all, want)
	}
	if want := []transfer.Extent{{Offset: 10, Length: 20}, {Offset: 150, Length: 50}, {Offset: 450, Length: 100}}; !reflect.DeepEqual(own, want) {
		t.Fatalf("own %v want %v", own, want)
	}
	if all, own := withFiles(free, nil); !reflect.DeepEqual(all, free) || own != nil {
		t.Fatalf("no files: %v %v", all, own)
	}
}

func TestPageFilesOn(t *testing.T) {
	vals := []string{
		`\??\C:\pagefile.sys`,
		`C:\pagefile.sys 1024 4096`,
		`?:\pagefile.sys`,
		`D:\swap area\pagefile.sys 0 0`,
		`c:\Sys Files\pf 2.sys 16`,
		`E:\pagefile.sys`,
		`garbage`,
	}
	if got, want := pageFilesOn("C:", vals), []string{`\pagefile.sys`, `\swapfile.sys`, `\hiberfil.sys`, `\Sys Files\pf 2.sys`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("C: %q", got)
	}
	if got, want := pageFilesOn("D:", vals), []string{`\pagefile.sys`, `\swapfile.sys`, `\hiberfil.sys`, `\swap area\pagefile.sys`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("D: %q", got)
	}
	if got := pageFilesOn(`\\?\Volume{x}\`, vals); !reflect.DeepEqual(got, rootSkipFiles) {
		t.Fatalf("no letter: %q", got)
	}
}

func TestOwnerCluster(t *testing.T) {
	const cs = 4096
	start, length := int64(1<<20+512), int64(100<<20) // not aligned to a cluster
	free := []transfer.Extent{{Offset: start + 10*cs, Length: 20 * cs}}
	for _, c := range []struct {
		off, bs int64
		lcn     int64
		ok      bool
	}{
		{start, 1 << 16, 0, true},
		{0, 2 << 20, 0, true},                  // the block starts before the volume
		{start + 10*cs, 1 << 16, 0, false},     // 16 clusters, all free
		{start + 10*cs, 1 << 20, 30, true},     // past the free run
		{start + 5*cs + 100, 1 << 16, 5, true}, // inside a cluster
		{start + length, 1 << 16, 0, false},    // after the volume
		{start + length - cs, 1 << 16, 25599, true},
	} {
		lcn, ok := ownerCluster(c.off, c.bs, start, length, cs, free)
		if ok != c.ok || ok && lcn != c.lcn {
			t.Errorf("ownerCluster(%d, %d) = %d %v, want %d %v", c.off, c.bs, lcn, ok, c.lcn, c.ok)
		}
	}
	if _, ok := ownerCluster(start, 1<<16, start, length, 0, nil); ok {
		t.Error("a cluster without a cluster size")
	}
}

func lookupEntry(name string, next bool) []byte {
	u := utf16.Encode([]rune(name))
	b := make([]byte, 24+2*len(u)+2)
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[24+2*i:], c)
	}
	if next {
		for len(b)%8 != 0 {
			b = append(b, 0)
		}
		binary.LittleEndian.PutUint32(b, uint32(len(b)))
	}
	return b
}

func TestParseStreamLookup(t *testing.T) {
	head := make([]byte, 16)
	binary.LittleEndian.PutUint32(head, 16)
	binary.LittleEndian.PutUint32(head[4:], 2)
	b := append(append(head, lookupEntry(`\pagefile.sys`, true)...), lookupEntry(`\Windows\ข้อมูล.log`, false)...)
	binary.LittleEndian.PutUint32(b[8:], uint32(len(b)))
	names, _, err := parseStreamLookup(b)
	if err != nil || !reflect.DeepEqual(names, []string{`\pagefile.sys`, `\Windows\ข้อมูล.log`}) {
		t.Fatalf("names %q %v", names, err)
	}
	// Too small: the size it needs.
	short := make([]byte, 16)
	binary.LittleEndian.PutUint32(short, 16)
	binary.LittleEndian.PutUint32(short[4:], 1)
	binary.LittleEndian.PutUint32(short[8:], 300)
	if names, need, err := parseStreamLookup(short); err != nil || names != nil || need != 300 {
		t.Fatalf("short: %q %d %v", names, need, err)
	}
	// No match, and a broken answer.
	none := make([]byte, 12)
	if names, _, err := parseStreamLookup(none); err != nil || names != nil {
		t.Fatalf("none: %q %v", names, err)
	}
	if _, _, err := parseStreamLookup(none[:8]); err == nil {
		t.Fatal("a short answer accepted")
	}
	// An entry that points past the buffer: what was read is kept.
	bad := append([]byte(nil), b...)
	binary.LittleEndian.PutUint32(bad[16:], 1<<20)
	if names, _, _ := parseStreamLookup(bad); !reflect.DeepEqual(names, []string{`\pagefile.sys`}) {
		t.Fatalf("bad next: %q", names)
	}
}

// A block may hold several files: clusters spread over it are asked about.
func TestOwnerClusters(t *testing.T) {
	const cs, start, length = 4096, 1 << 20, 64 << 20
	bs := int64(1 << 20)
	// Nothing free: one cluster at the start of each eighth of the block.
	got := ownerClusters(start+bs, bs, start, length, cs, nil, 8)
	if len(got) != 8 || got[0] != 256 || got[1] != 288 || got[7] != 480 {
		t.Fatalf("no free space: %v", got)
	}
	// The first half of the block free: only the second half is asked about.
	free := []transfer.Extent{{Offset: start + bs, Length: bs / 2}}
	got = ownerClusters(start+bs, bs, start, length, cs, free, 8)
	if len(got) != 4 || got[0] != 384 || got[3] != 480 {
		t.Fatalf("half free: %v", got)
	}
	// All free, or outside the volume: none.
	if got := ownerClusters(start+bs, bs, start, length, cs, []transfer.Extent{{Offset: start, Length: length}}, 8); len(got) != 0 {
		t.Fatalf("all free: %v", got)
	}
	if got := ownerClusters(0, 4096, start, length, cs, nil, 8); len(got) != 0 {
		t.Fatalf("before the volume: %v", got)
	}
	// A block smaller than its parts, and a block one cluster long: one answer, no repeat.
	if got := ownerClusters(start, cs, start, length, cs, nil, 8); len(got) != 1 || got[0] != 0 {
		t.Fatalf("one cluster: %v", got)
	}
}

func TestWithColon(t *testing.T) {
	for in, want := range map[string]string{"C:": "C:", `C:\mnt\data\`: `C:\mnt\data\:`, `\\?\Volume{1}\`: `\\?\Volume{1}\:`} {
		if got := withColon(in); got != want {
			t.Errorf("withColon(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBootLogNames(t *testing.T) {
	for _, c := range []struct{ root, label, want string }{
		{`C:\Windows`, "C:", `\Boot\bootstat.dat \Windows\bootstat.dat`},
		{`c:\WINNT\`, "C:", `\Boot\bootstat.dat \WINNT\bootstat.dat`},
		{`D:\Win\Sys`, "D:", `\Boot\bootstat.dat \Win\Sys\bootstat.dat`},
		{`C:\WINNT`, "E:", `\Boot\bootstat.dat \Windows\bootstat.dat`},
		{"", `\\?\Volume{1}\`, `\Boot\bootstat.dat \Windows\bootstat.dat`},
	} {
		if got := strings.Join(bootLogNames(c.root, c.label), " "); got != c.want {
			t.Errorf("bootLogNames(%q, %q) = %q, want %q", c.root, c.label, got, c.want)
		}
	}
	l := bootLogLine("C:", []skipFile{{Path: `\Windows\bootstat.dat`, Bytes: 69632}})
	if !strings.HasPrefix(l, "C: boot status file (Windows\\bootstat.dat 68.0 KiB)") || !strings.Contains(l, "not used to check the record") {
		t.Errorf("line: %s", l)
	}
}

func TestStoresNotRead(t *testing.T) {
	vols := []VolumeNote{
		{Name: "C:", Files: []FileNote{{Name: `\pagefile.sys`, Bytes: 1 << 30}, storageNote([]skipFile{{Path: "a", Bytes: 3 << 20}, {Path: "b", Bytes: 5 << 20}})}},
		{Name: "D:", Files: []FileNote{storageNote([]skipFile{{Path: "c", Bytes: 1 << 20}})}},
		{Name: "E:"},
	}
	if n, b := StoresNotRead(vols); n != 3 || b != 9<<20 {
		t.Errorf("StoresNotRead = %d, %d; want 3, %d", n, b, 9<<20)
	}
	if n, b := StoresNotRead(nil); n != 0 || b != 0 {
		t.Errorf("none: %d, %d", n, b)
	}
}
