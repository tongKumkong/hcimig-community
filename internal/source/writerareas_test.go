package source

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"syscall"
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
	list := func(rel string) (files, sub []string, err error) { d := dirs[rel]; return d[0], d[1], nil }
	const volC, volD = `\\?\Volume{0c}\`, `\\?\Volume{0d}\`
	paths, gotDirs, what, left := rewrittenPaths(volC, "C:", stores, list)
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
	if !reflect.DeepEqual(what, []string{"Active Directory", "DFS Replication"}) || len(left) != 0 {
		t.Fatalf("whose: %v, left out: %v", what, left)
	}
	// Another volume: its own stores only, and always the NTFS metadata.
	paths, gotDirs, what, _ = rewrittenPaths(volD, "D:", stores, func(rel string) ([]string, []string, error) {
		if rel == `\CertLog` {
			return []string{"ca.edb", "edb.log"}, nil, nil
		}
		return nil, nil, nil
	})
	if len(paths) != len(ntfsRewritten)+2 || paths[len(paths)-1] != `\CertLog\edb.log` || !reflect.DeepEqual(what, []string{"Certificate Services"}) ||
		!reflect.DeepEqual(gotDirs, []string{`\System Volume Information`, `\CertLog`}) {
		t.Fatalf("D: %q %q %v", paths, gotDirs, what)
	}
	// A volume without a drive letter: the metadata alone.
	if paths, _, _, _ := rewrittenPaths(`\\?\Volume{0f}\`, `\\?\Volume{0f}\`, stores, list); len(paths) != len(ntfsRewritten)+2 {
		t.Fatalf("no letter: %q", paths) // the DFSR databases are found on any volume
	}
}

// A folder is empty when Windows says that it is not there or that its list has
// ended, and for nothing else. Until 2026-12-25 any error gave an empty or a
// short list, and so did the 65,536th entry.
func TestAFolderIsListedToItsEnd(t *testing.T) {
	denied := syscall.Errno(5)
	entries := func(n int, end error) func() (folderEntry, error) {
		i := -1
		return func() (folderEntry, error) {
			if i++; i == n {
				return folderEntry{}, end
			}
			switch i {
			case 0:
				return folderEntry{name: ".", attrs: fileAttributeDirectory}, nil
			case 1:
				return folderEntry{name: "..", attrs: fileAttributeDirectory}, nil
			case 2:
				return folderEntry{name: "Temp", attrs: fileAttributeDirectory}, nil
			case 3:
				return folderEntry{name: "elsewhere", attrs: fileAttributeDirectory | fileAttributeReparsePoint}, nil
			}
			return folderEntry{name: fmt.Sprintf("edb%05X.log", i), written: int64(i)}, nil
		}
	}
	for _, c := range []struct {
		what        string
		n           int
		end         error
		files, dirs int
		whole       bool
	}{
		{"there is no such folder", 0, syscall.Errno(3), 0, 0, true},
		{"nothing matches in the root of an empty volume", 0, syscall.Errno(2), 0, 0, true},
		{"a folder without files", 2, syscall.Errno(18), 0, 0, true},
		{"a folder", 10, syscall.Errno(18), 6, 1, true},
		{"more files than were read until 2026-12-25", 70004, syscall.Errno(18), 70000, 1, true},
		{"the folder is closed to the agent", 0, denied, 0, 0, false},
		{"the list breaks off", 10, denied, 6, 1, false},
		{"what means a missing folder at first is an error later", 10, syscall.Errno(3), 6, 1, false},
	} {
		files, dirs, err := readFolder(entries(c.n, c.end))
		if len(files) != c.files || len(dirs) != c.dirs || (err == nil) != c.whole {
			t.Errorf("%s: %d files, folders %q, %v", c.what, len(files), dirs, err)
			continue
		}
		if err != nil && !errors.Is(err, c.end) {
			t.Errorf("%s: %v does not say why", c.what, err)
		}
		if len(files) > 1 && (files[0] != fmt.Sprintf("edb%05X.log", c.n-1) || files[len(files)-1] != "edb00004.log") {
			t.Errorf("%s: not the last written first: %s ... %s", c.what, files[0], files[len(files)-1])
		}
	}
}

// The files of a store whose folder cannot be listed are not known, so its
// volume is read whole at this copy and the next, and the note names the folder.
// A folder that is not there asks for nothing.
func TestAStoreWhoseFolderCannotBeListed(t *testing.T) {
	denied := errors.New("Access is denied.")
	stores := []appStore{
		{Path: `C:\Windows\NTDS`, Dir: true, What: "Active Directory"},
		{Path: `C:\ledger`, Dir: true, Deep: true, What: "Example Ledger Writer"},
		{Path: `C:\gone`, Dir: true, What: "DHCP server"},
		{Path: `C:\`, Dir: true, Spec: "app.edb", What: "a writer in the root"},
	}
	closed := map[string]bool{}
	list := func(rel string) ([]string, []string, error) {
		var files, dirs []string
		switch rel {
		case `\Windows\NTDS`:
			files = []string{"ntds.dit"}
		case `\ledger`:
			files, dirs = []string{"head.db"}, []string{"2025"}
		case dfsrDir:
			dirs = []string{"database_1"}
		}
		if closed[rel] {
			return nil, nil, denied
		}
		return files, dirs, nil
	}
	if _, _, _, left := rewrittenPaths("v", "C:", stores, list); len(left) != 0 {
		t.Fatalf("every folder was listed: %q", left)
	}
	for rel, want := range map[string]string{
		"":                      `the files of a writer in the root in \: Access is denied.`,
		`\Windows\NTDS`:         `the files of Active Directory in Windows\NTDS\: Access is denied.`,
		`\ledger`:               `the files of Example Ledger Writer in ledger\: Access is denied.`,
		`\ledger\2025`:          `the files of Example Ledger Writer in ledger\2025\: Access is denied.`,
		dfsrDir:                 `the files of DFS Replication in System Volume Information\DFSR\: Access is denied.`,
		dfsrDir + `\database_1`: `the files of DFS Replication in System Volume Information\DFSR\database_1\: Access is denied.`,
	} {
		closed = map[string]bool{rel: true}
		_, _, _, left := rewrittenPaths("v", "C:", stores, list)
		if !reflect.DeepEqual(left, []string{want}) {
			t.Errorf("%s: %q, not %q", rel, left, want)
			continue
		}
		if got := wholeWhen("", left, 1<<20, 40<<30); !reflect.DeepEqual(got, []transfer.Extent{{Offset: 1 << 20, Length: 40 << 30}}) {
			t.Errorf("%s: %v is read, not the whole volume", rel, got)
		}
		if l := unplacedLine("C:", left, 40<<30); !strings.Contains(l, want) || !strings.Contains(l, "the whole volume (40.0 GiB") {
			t.Errorf("%s: the note says: %s", rel, l)
		}
	}
	// Folders closed without end are not named without end.
	every := func(rel string) ([]string, []string, error) { return nil, []string{"a", "b"}, denied }
	if _, _, _, left := rewrittenPaths("v", "C:", stores, every); len(left) < 1 || len(left) > 17 {
		t.Errorf("%d folders are named", len(left))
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
// resident one is passed over, a failure is named (unplacedLine).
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
	// named.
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
	if !strings.Contains(l, "3 file(s) and folder index(es) (NTFS metadata and the databases of Active Directory)") || !strings.Contains(l, "write into the shadow copy itself") || strings.Contains(l, "$LogFile") {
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
	if !strings.Contains(l, "$LogFile, $Bitmap: placed from their file records, as the shadow copy does not let them be opened by name") || strings.Contains(l, "$Secure") {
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
