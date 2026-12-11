package source

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// W2 of the lab (2026-12-10): at each set with the writers ESENT replayed
// its logs into the shadow copy itself; the record of writes never saw it,
// the compare before the cutover found the blocks (ntds.dit, the TxF log,
// $UsnJrnl) and short cutovers were turned off. The files such writes go
// to are now read at every copy: which ones, for a domain controller.
func TestRewrittenPathsOfADomainController(t *testing.T) {
	env := map[string]string{"SystemRoot": `C:\Windows`}
	stores := []appStore{
		{Path: expandWinEnv(`%SystemRoot%\NTDS\ntds.dit`, func(k string) string { return env[k] }), What: "Active Directory"},
		{Path: `C:\Windows\NTDS`, Dir: true, What: "Active Directory"},
		{Path: `D:\CertLog`, Dir: true, What: "Certificate Services"},
	}
	dirs := map[string][2][]string{
		`\Windows\NTDS`:                 {{"edb.chk", "edb.log", "ntds.dit", "edbres00001.jrs"}, {"Temp"}},
		dfsrDir:                         {{"stray.txt"}, {"database_8A2B_C3D4", "Private", "Staging"}},
		dfsrDir + `\database_8A2B_C3D4`: {{"dfsr.db", "dfsr.log"}, nil},
	}
	list := func(rel string) (files, sub []string) { d := dirs[rel]; return d[0], d[1] }
	paths, gotDirs, what := rewrittenPaths("C:", stores, list)
	want := append(append([]string(nil), ntfsRewritten...),
		`\Windows\NTDS\ntds.dit`, // once, though both the file and its folder name it
		`\Windows\NTDS\edb.chk`, `\Windows\NTDS\edb.log`, `\Windows\NTDS\edbres00001.jrs`,
		dfsrDir+`\database_8A2B_C3D4\dfsr.db`, dfsrDir+`\database_8A2B_C3D4\dfsr.log`)
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths:\n got %q\nwant %q", paths, want)
	}
	// Release 142: the folders' indexes too (a database engine makes and
	// removes files there in the shadow copy), each once.
	wantDirs := []string{`\System Volume Information`, `\Windows\NTDS`, dfsrDir, dfsrDir + `\database_8A2B_C3D4`}
	if !reflect.DeepEqual(gotDirs, wantDirs) {
		t.Fatalf("dirs:\n got %q\nwant %q", gotDirs, wantDirs)
	}
	if !reflect.DeepEqual(what, []string{"Active Directory", "DFS Replication"}) {
		t.Fatalf("whose: %v", what)
	}
	// Another volume: its own stores only, and always the NTFS metadata.
	paths, gotDirs, what = rewrittenPaths("D:", stores, func(rel string) ([]string, []string) {
		if rel == `\CertLog` {
			return []string{"ca.edb", "edb.log"}, nil
		}
		return nil, nil
	})
	if len(paths) != len(ntfsRewritten)+2 || paths[len(paths)-1] != `\CertLog\edb.log` || !reflect.DeepEqual(what, []string{"Certificate Services"}) ||
		!reflect.DeepEqual(gotDirs, []string{`\System Volume Information`, `\CertLog`}) {
		t.Fatalf("D: %q %q %v", paths, gotDirs, what)
	}
	// A volume without a drive letter: the metadata alone.
	if paths, _, _ := rewrittenPaths("", stores, list); len(paths) != len(ntfsRewritten)+2 {
		t.Fatalf("no letter: %q", paths) // the DFSR databases are found on any volume
	}
}

func TestOnVolumeAndExpand(t *testing.T) {
	for _, c := range []struct{ p, l, want string }{
		{`C:\Windows\NTDS\ntds.dit`, "C:", `\Windows\NTDS\ntds.dit`},
		{`c:\Windows\NTDS\`, "C:", `\Windows\NTDS`},
		{`\\?\C:\x`, "C:", `\x`},
		{`D:\x`, "C:", ""},
		{`C:`, "C:", ""},
		{`C:\`, "C:", ""},
		{`C:\a\..\b`, "C:", ""},
		{`\\server\share\x`, "C:", ""},
	} {
		got, ok := onVolume(c.p, c.l)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%q on %s: %q %v", c.p, c.l, got, ok)
		}
	}
	get := func(k string) string { return map[string]string{"SystemRoot": `C:\Windows`}[k] }
	if s := expandWinEnv(`%SystemRoot%\NTDS %UNSET% 50%`, get); s != `C:\Windows\NTDS %UNSET% 50%` {
		t.Fatal(s)
	}
}

// The files are placed on the disk from the shadow copy; a missing or
// resident one is passed over, a failure is named and left to the compare
// before the cutover.
func TestRewrittenAreas(t *testing.T) {
	files := map[string]*fakeFile{
		`\$MFT`:                  {runs: []vcnRun{{256, 786432}}, per: 1, failCall: -1},
		`\Windows\NTDS\ntds.dit`: {runs: []vcnRun{{1024, 2000}, {2048, 9000}}, per: 1, failCall: -1},
		`\$Extend\$UsnJrnl:$J`:   {runs: []vcnRun{{100, -1}, {164, 50000}}, per: 4, failCall: -1}, // sparse at its start
		`\Windows\NTDS\edb.chk`:  {per: 1, failCall: -1},                                          // resident
		`\$LogFile`:              {runs: []vcnRun{{16, 4}}, per: 1, failCall: 0},                  // fails
	}
	open := func(rel string) (retrievalPointers, func(), error) {
		f := files[rel]
		if f == nil {
			return nil, nil, errFileMissing
		}
		return f, func() {}, nil
	}
	paths := []string{`\$MFT`, `\$LogFile`, `\$Extend\$UsnJrnl:$J`, `\Windows\NTDS\ntds.dit`, `\Windows\NTDS\edb.chk`, `\gone`}
	// Without the file-record way (as before release 142): $LogFile is
	// named and left to the compare.
	r := rewrittenAreas(open, rewriteWays{}, paths, nil, 1<<20, 40<<30, 4096, 10<<20)
	ext, n, b, failed := r.Ext, r.Files, r.Bytes, r.Failed
	if n != 3 || b != (256+2048+64)*4096 || len(failed) != 1 || !strings.HasPrefix(failed[0], "$LogFile: ") {
		t.Fatalf("files %d bytes %d failed %v", n, b, failed)
	}
	if len(ext) != 4 || ext[0].Offset != 1<<20+2000*4096 {
		t.Fatalf("ext %+v", ext)
	}
	for i := 1; i < len(ext); i++ {
		if ext[i].Offset <= ext[i-1].Offset+ext[i-1].Length {
			t.Fatalf("not sorted and merged: %+v", ext)
		}
	}
	l := rewriteLine("C:", r, []string{"Active Directory"})
	if !strings.Contains(l, "3 file(s) and folder index(es) (NTFS metadata and the databases of Active Directory)") || !strings.Contains(l, "write into the shadow copy itself") || !strings.Contains(l, "left to the compare before the cutover: $LogFile") {
		t.Fatal(l)
	}
	if rewriteLine("C:", rewriteResult{}, nil) != "" {
		t.Fatal("a line about nothing")
	}
}

// The lab, release 141 (2026-12-11): "$LogFile and $Bitmap: it cannot be
// opened on the shadow copy: Access is denied" at every copy. Now such a
// file of NTFS is placed from its file record; and the file table's own
// bitmap, the root index, $Secure, $UpCase, $Extend and the stores'
// folders are placed from their records at every copy.
func TestRewrittenAreasFromFileRecords(t *testing.T) {
	denied := errors.New("it cannot be opened on the shadow copy: Access is denied.")
	open := func(rel string) (retrievalPointers, func(), error) {
		switch rel {
		case `\$LogFile`, `\$Bitmap`:
			return nil, nil, denied
		case `\$MFT`:
			return &fakeFile{runs: []vcnRun{{256, 786432}}, per: 1, failCall: -1}, func() {}, nil
		}
		return nil, nil, errFileMissing
	}
	const base, cs = 1 << 20, 4096
	var asked []int64
	ways := rewriteWays{
		byRecord: func(num int64) ([]transfer.Extent, error) {
			asked = append(asked, num)
			switch num {
			case recLogFile:
				return []transfer.Extent{{Offset: base + 4000*cs, Length: 16384 * cs}}, nil // 64 MiB
			case recBitmap:
				return []transfer.Extent{{Offset: base + 900000*cs, Length: 80 * cs}}, nil
			case recMFT: // its $DATA and its $BITMAP
				return []transfer.Extent{{Offset: base + 786432*cs, Length: 256 * cs}, {Offset: base + 2*cs, Length: cs}}, nil
			case recSecure:
				return nil, errors.New("file record 9 cannot be read: the device is not ready")
			case 4711: // \Windows\NTDS
				return []transfer.Extent{{Offset: base + 5000000*cs, Length: 2 * cs}}, nil
			}
			return nil, nil // resident: nothing of its own
		},
		refOf: func(rel string) (int64, error) {
			if rel == `\Windows\NTDS` {
				return 4711, nil
			}
			return 0, errFileMissing
		},
	}
	r := rewrittenAreas(open, ways, []string{`\$MFT`, `\$LogFile`, `\$Bitmap`, `\$MFTMirr`}, []string{`\System Volume Information`, `\Windows\NTDS`}, base, 40<<30, cs, 10<<20)
	if !reflect.DeepEqual(r.ByRecord, []string{"$LogFile", "$Bitmap"}) {
		t.Fatalf("by record: %v", r.ByRecord)
	}
	if len(r.Failed) != 1 || !strings.HasPrefix(r.Failed[0], "$Secure: from its file record: ") {
		t.Fatalf("failed: %v", r.Failed)
	}
	// $MFT by name, $LogFile, $Bitmap, $MFT's record (bitmap), \Windows\NTDS.
	if r.Files != 5 || r.Bytes != (256+16384+80+1+2)*cs {
		t.Fatalf("files %d bytes %d (%+v)", r.Files, r.Bytes, r.Ext)
	}
	wantAsked := []int64{recLogFile, recBitmap, recMFT, recRoot, recSecure, recUpCase, recExtend, 4711}
	if !reflect.DeepEqual(asked, wantAsked) {
		t.Fatalf("records asked: %v", asked)
	}
	l := rewriteLine("C:", r, nil)
	if !strings.Contains(l, "$LogFile, $Bitmap: placed from their file records, as the shadow copy does not let them be opened by name") || !strings.Contains(l, "left to the compare before the cutover: $Secure") {
		t.Fatal(l)
	}
	// A record that cannot be read either: both reasons are said.
	ways.byRecord = func(int64) ([]transfer.Extent, error) { return nil, errors.New("the device is not ready") }
	r = rewrittenAreas(open, ways, []string{`\$LogFile`}, nil, base, 40<<30, cs, 10<<20)
	if len(r.Failed) == 0 || r.Failed[0] != "$LogFile: it cannot be opened on the shadow copy: Access is denied.; from its file record: the device is not ready" {
		t.Fatalf("%q", r.Failed)
	}
}

// What one pass read because of the writers is read again by the next
// (freeHist): a pass without writers after one with them still reads the
// areas the earlier shadow copy rewrote, unless they are free now.
func TestRewrittenAreasAreReadAgainNextPass(t *testing.T) {
	h := &freeHist{}
	rewritten := []transfer.Extent{{Offset: 1 << 30, Length: 8 << 20}}
	h.add("p1", rewritten) // rememberFree adds a disk's unstable areas
	used, ok := h.usedSince("p1", "p2", nil)
	if !ok || !reflect.DeepEqual(used, rewritten) {
		t.Fatalf("%v %v", used, ok)
	}
	// Free at the next pass: nothing to read there.
	if used, ok := h.usedSince("p1", "p2", rewritten); !ok || len(used) != 0 {
		t.Fatalf("%v %v", used, ok)
	}
}
