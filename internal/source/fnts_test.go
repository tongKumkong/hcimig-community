package source

import (
	"encoding/binary"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// The lab's FilesNotToSnapshot (release 142, Windows Server 2022 domain
// controller, fnts-look.txt): five values, REG_MULTI_SZ.
var labFNTS = []fntsValue{
	{Name: "ModernOutlookOAB", Lines: []string{`$UserProfile$\AppData\Local\Packages\Microsoft.Office.Desktop_8wekyb3d8bbwe\LocalCache\Local\Microsoft\Outlook\*.oab /s`}},
	{Name: "ModernOutlookOST", Lines: []string{`$UserProfile$\AppData\Local\Packages\Microsoft.Office.Desktop_8wekyb3d8bbwe\LocalCache\Local\Microsoft\Outlook\*.ost /s`}},
	{Name: "OutlookOST", Lines: []string{`$UserProfile$\AppData\Local\Microsoft\Outlook\*.ost`}},
	{Name: "Storage Tiers Management", Lines: []string{`\System Volume Information\Heat\*.* /s`}},
	{Name: "WUA", Lines: []string{`%windir%\softwaredistribution\*.* /s`}},
}

func labEnv(k string) string {
	return map[string]string{"windir": `C:\Windows`, "systemroot": `C:\Windows`}[strings.ToLower(k)]
}

func TestFNTSLabLines(t *testing.T) {
	specs := parseFNTS(labFNTS)
	want := []fntsSpec{
		{"ModernOutlookOAB", `$UserProfile$\AppData\Local\Packages\Microsoft.Office.Desktop_8wekyb3d8bbwe\LocalCache\Local\Microsoft\Outlook`, true},
		{"ModernOutlookOST", `$UserProfile$\AppData\Local\Packages\Microsoft.Office.Desktop_8wekyb3d8bbwe\LocalCache\Local\Microsoft\Outlook`, true},
		{"OutlookOST", `$UserProfile$\AppData\Local\Microsoft\Outlook`, false},
		{"Storage Tiers Management", `\System Volume Information\Heat`, true},
		{"WUA", `%windir%\softwaredistribution`, true},
	}
	if !reflect.DeepEqual(specs, want) {
		t.Fatalf("parsed:\n got %+v\nwant %+v", specs, want)
	}
	profiles := []string{`C:\Users\Administrator`, `C:\Windows\ServiceProfiles\LocalService`, `D:\Users\sql`}
	dirs, skipped := fntsDirsOn(specs, "C:", labEnv, profiles)
	pk := `\AppData\Local\Packages\Microsoft.Office.Desktop_8wekyb3d8bbwe\LocalCache\Local\Microsoft\Outlook`
	modern := []string{"ModernOutlookOAB", "ModernOutlookOST"}
	wantC := []fntsDir{
		{`\Users\Administrator` + pk, true, modern},
		{`\Windows\ServiceProfiles\LocalService` + pk, true, modern},
		{`\Users\Administrator\AppData\Local\Microsoft\Outlook`, false, []string{"OutlookOST"}},
		{`\Windows\ServiceProfiles\LocalService\AppData\Local\Microsoft\Outlook`, false, []string{"OutlookOST"}},
		{`\System Volume Information\Heat`, true, []string{"Storage Tiers Management"}},
		{`\Windows\softwaredistribution`, true, []string{"WUA"}},
	}
	if !reflect.DeepEqual(dirs, wantC) || len(skipped) != 0 {
		t.Fatalf("C:\n got %+v\nwant %+v (%v)", dirs, wantC, skipped)
	}
	// D: holds one profile, and the leading "\" names every volume.
	dirs, _ = fntsDirsOn(specs, "D:", labEnv, profiles)
	wantD := []fntsDir{
		{`\Users\sql` + pk, true, modern},
		{`\Users\sql\AppData\Local\Microsoft\Outlook`, false, []string{"OutlookOST"}},
		{`\System Volume Information\Heat`, true, []string{"Storage Tiers Management"}},
	}
	if !reflect.DeepEqual(dirs, wantD) {
		t.Fatalf("D:\n got %+v\nwant %+v", dirs, wantD)
	}
	// A volume without a drive letter: the "\" lines only.
	dirs, _ = fntsDirsOn(specs, "", labEnv, profiles)
	if len(dirs) != 1 || dirs[0].Rel != `\System Volume Information\Heat` {
		t.Fatalf("no letter: %+v", dirs)
	}
}

func TestFNTSTokensAndOddLines(t *testing.T) {
	specs := parseFNTS([]fntsValue{
		{Name: "A", Lines: []string{`$AllVolumes$\Cache\*.tmp /S`, `  %SystemDrive%\x\y.txt  `, `noslash.txt`, `C:\*.* /s`}},
		{Name: "B", Lines: []string{`%windir%\SoftwareDistribution\*`, `%WINDIR%\softwaredistribution\*.* /s`, `C:\Temp*\x\*.log`}},
	})
	env := func(k string) string {
		return map[string]string{"systemdrive": "C:", "windir": `C:\Windows`}[strings.ToLower(k)]
	}
	dirs, skipped := fntsDirsOn(specs, "C:", env, nil)
	a, b := []string{"A"}, []string{"B"}
	want := []fntsDir{
		{`\Cache`, true, a},
		{`\x`, false, a},
		{`\`, true, a},
		{`\Windows\SoftwareDistribution`, true, b}, // once, case ignored; /s wins
	}
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("got %+v\nwant %+v", dirs, want)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], `C:\Temp*\x`) {
		t.Fatalf("skipped %v", skipped)
	}
}

// A tree like the lab's SoftwareDistribution, listed as on the shadow copy.
func fntsTree() dirLister {
	tree := map[string][]string{
		`\Windows\softwaredistribution`:                         {"DataStore", "Download", "PostRebootEventCache.V2"},
		`\Windows\softwaredistribution\DataStore`:               {"Logs"},
		`\Windows\softwaredistribution\Download`:                {"a1", "b2"},
		`\Windows\softwaredistribution\Download\a1`:             {"x"},
		`\Windows\softwaredistribution\DataStore\Logs`:          nil,
		`\Windows\softwaredistribution\Download\b2`:             nil,
		`\Windows\softwaredistribution\Download\a1\x`:           nil,
		`\Windows\softwaredistribution\PostRebootEventCache.V2`: nil,
	}
	return func(rel string) ([]string, []string, error) { return []string{"f"}, tree[rel], nil }
}

func TestFNTSWalkBounds(t *testing.T) {
	dirs := []fntsDir{{Rel: `\Windows\softwaredistribution`, Sub: true}, {Rel: `\Users\a\Outlook`, Sub: false}}
	got, cut := fntsWalk(dirs, fntsTree(), 100, func() bool { return false })
	if cut != "" || len(got) != 9 || got[1] != `\Users\a\Outlook` || !contains(got, `\Windows\softwaredistribution\DataStore\Logs`) {
		t.Fatalf("walk: %q %q", got, cut)
	}
	// The folder count bound.
	got, cut = fntsWalk(dirs, fntsTree(), 4, func() bool { return false })
	if len(got) != 4 || !strings.Contains(cut, "more than 4 folders") {
		t.Fatalf("count bound: %q %q", got, cut)
	}
	// The time bound.
	n := 0
	got, cut = fntsWalk(dirs, fntsTree(), 100, func() bool { n++; return n > 3 })
	if len(got) != 3 || !strings.Contains(cut, "time") {
		t.Fatalf("time bound: %q %q", got, cut)
	}
	// What lies below a folder that cannot be listed is not known: the volume
	// is read whole, and the note names the folder.
	tree := fntsTree()
	closed := func(rel string) ([]string, []string, error) {
		if rel == `\Windows\softwaredistribution\Download` {
			return nil, nil, errors.New("Access is denied.")
		}
		return tree(rel)
	}
	ways := rewriteWays{refOf: func(string) (int64, error) { return 0, errFileMissing }, byRecord: func(int64) ([]transfer.Extent, error) { return nil, nil }}
	still := func() time.Time { return time.Unix(0, 0) }
	r := fntsPlace(dirs, closed, ways, 100, time.Second, still)
	if r.Cut != `Windows\softwaredistribution\Download\: Access is denied.` || !strings.Contains(fntsLine("C:", r, 40<<30), "("+r.Cut+"): the whole volume (40.0 GiB") {
		t.Fatalf("a closed folder: %+v", r)
	}
	// Without /s nobody has to look into it: its own index is all that changes.
	if r = fntsPlace([]fntsDir{{Rel: `\Windows\softwaredistribution\Download`}}, closed, ways, 100, time.Second, still); r.Cut != "" {
		t.Fatalf("a folder that is not looked into: %+v", r)
	}
}

// The lab's miss: the index of \Windows\SoftwareDistribution\DataStore\Logs
// lay in the one block that differed outside the record. It is now among
// the places read at every copy with the writers; a folder not on the
// shadow copy is passed over; a bound hit is said and asks for the volume
// to be read in full.
func TestFNTSPlaceTheLabFolder(t *testing.T) {
	const base, cs = 290455552, 4096
	refs := map[string]int64{
		`\Windows\softwaredistribution`:                1000,
		`\Windows\softwaredistribution\DataStore`:      1001,
		`\Windows\softwaredistribution\DataStore\Logs`: 1002,
		`\Windows\softwaredistribution\Download`:       1003,
	}
	ways := rewriteWays{
		refOf: func(rel string) (int64, error) {
			if r, ok := refs[rel]; ok {
				return r, nil
			}
			if strings.HasSuffix(rel, `\b2`) {
				return 0, errors.New("Access is denied.")
			}
			return 0, errFileMissing
		},
		byRecord: func(num int64) ([]transfer.Extent, error) {
			switch num {
			case 1002: // LCN 0x17d292: the lab's cluster
				return []transfer.Extent{{Offset: base + 0x17d292*cs, Length: cs}}, nil
			case 1000:
				return []transfer.Extent{{Offset: base + 0x20000*cs, Length: 2 * cs}}, nil
			}
			return nil, nil // a small folder: its index lies in its record
		},
	}
	clock := time.Unix(0, 0)
	now := func() time.Time { return clock }
	dirs, _ := fntsDirsOn(parseFNTS(labFNTS), "C:", labEnv, []string{`C:\Users\Administrator`})
	r := fntsPlace(dirs, fntsTree(), ways, 50000, 30*time.Second, now)
	missed := int64(6684672000) // the block the compare found, 1 MiB
	if !transferOverlaps(r.Ext, missed, 1<<20) || r.Indexes != 2 || r.Bytes != 3*cs || r.Cut != "" {
		t.Fatalf("placed %+v", r)
	}
	if len(r.Failed) != 1 || !strings.Contains(r.Failed[0], `Download\b2: Access is denied`) {
		t.Fatalf("failed %v", r.Failed)
	}
	l := fntsLine("C:", r, 40<<30)
	for _, w := range []string{"2 folder index(es)", "FilesNotToSnapshot: ModernOutlookOAB, ModernOutlookOST, OutlookOST, Storage Tiers Management, WUA", "12.0 KiB", "not on the new VM"} {
		if !strings.Contains(l, w) {
			t.Errorf("line lacks %q: %s", w, l)
		}
	}
	// The time runs out while placing.
	tick := 0
	slow := func() time.Time { tick++; return clock.Add(time.Duration(tick) * time.Second) }
	r = fntsPlace(dirs, fntsTree(), ways, 50000, 5*time.Second, slow)
	if r.Cut == "" || !strings.Contains(fntsLine("C:", r, 40<<30), "the whole volume (40.0 GiB") {
		t.Fatalf("time bound: %+v", r)
	}
	// Nothing named on this volume: no line.
	if fntsLine("E:", fntsPlace(nil, fntsTree(), ways, 1, time.Second, now), 1) != "" {
		t.Fatal("a line for nothing")
	}
}

func transferOverlaps(ext []transfer.Extent, off, ln int64) bool {
	for _, e := range ext {
		if e.Offset < off+ln && off < e.Offset+e.Length {
			return true
		}
	}
	return false
}

// indexEntry makes an entry of a $I30 index: the record, the flags, and a
// $FILE_NAME key with the name.
func indexEntry(rec int64, name string, flags uint16) []byte {
	if flags&0x02 != 0 {
		e := make([]byte, 16)
		binary.LittleEndian.PutUint16(e[8:], 16)
		binary.LittleEndian.PutUint16(e[12:], flags)
		return e
	}
	kl := 0x42 + 2*len(name)
	ln := align8(16 + kl)
	e := make([]byte, ln)
	binary.LittleEndian.PutUint64(e[0:], uint64(rec)|1<<48)
	binary.LittleEndian.PutUint16(e[8:], uint16(ln))
	binary.LittleEndian.PutUint16(e[10:], uint16(kl))
	binary.LittleEndian.PutUint16(e[12:], flags)
	k := e[16:]
	binary.LittleEndian.PutUint64(k[0:], recExtend)
	k[0x40] = byte(len(name))
	k[0x41] = 3
	copy(k[0x42:], utf16le(name))
	return e
}

// indexRoot makes the value of a resident $INDEX_ROOT holding entries.
func indexRoot(large bool, entries ...[]byte) []byte {
	var body []byte
	for _, e := range entries {
		body = append(body, e...)
	}
	v := make([]byte, 32+len(body))
	binary.LittleEndian.PutUint32(v[0:], 0x30)
	binary.LittleEndian.PutUint32(v[8:], 4096)
	v[12] = 1
	binary.LittleEndian.PutUint32(v[16:], 16)
	binary.LittleEndian.PutUint32(v[20:], uint32(16+len(body)))
	binary.LittleEndian.PutUint32(v[24:], uint32(16+len(body)))
	if large {
		v[28] = 1
	}
	copy(v[32:], body)
	return v
}

// $Extend's index names $ObjId, $Quota, $Reparse and $Deleted: their
// indexes are placed from their records with the other NTFS metadata
// (release 143; before, a file removed in the shadow copy with an object id
// changed $ObjId there and nothing read it).
func TestExtendKidsPlaced(t *testing.T) {
	root := indexRoot(false,
		indexEntry(40, "$Deleted", 0), indexEntry(25, "$ObjId", 0), indexEntry(24, "$Quota", 0),
		indexEntry(26, "$Reparse", 0), indexEntry(27, "$RmMetadata", 0), indexEntry(38, "$UsnJrnl", 0),
		indexEntry(0, "", 0x02))
	src := fakeRecords{cs: 4096, recs: map[int64][]byte{
		recExtend: fileRecord(1024, true, resAttr(attrIndexRoot, "$I30", root)),
		25:        fileRecord(1024, true, nonResAttr(attrIndexAlloc, "$O", 0, []byte{0x11, 0x01, 0x50, 0})),
		26:        fileRecord(1024, true, nonResAttr(attrIndexAlloc, "$R", 0, []byte{0x11, 0x01, 0x60, 0})),
		24:        fileRecord(1024, true, resAttr(attrIndexRoot, "$O", make([]byte, 40))),
	}}
	entries, err := folderEntries(src, recExtend, 4096)
	if err != nil || len(entries) != 6 {
		t.Fatalf("entries %+v %v", entries, err)
	}
	kids := extendRecords(entries)
	if !reflect.DeepEqual(kids, map[string]int64{"$Deleted": 40, "$ObjId": 25, "$Quota": 24, "$Reparse": 26}) {
		t.Fatalf("kids %v", kids)
	}
	ways := rewriteWays{
		byRecord: func(num int64) ([]transfer.Extent, error) {
			runs, err := recordRuns(src, num, nil)
			if err != nil {
				return nil, err
			}
			return runExtents(runs, 0, 1<<40, 4096, 1<<20)
		},
		extend: func() (map[string]int64, error) { return kids, nil },
	}
	res := rewrittenAreas(func(string) (retrievalPointers, func(), error) { return nil, nil, errFileMissing }, ways, nil, nil, 0, 1<<40, 4096, 1<<20)
	if !transferOverlaps(res.Ext, 0x50*4096, 4096) || !transferOverlaps(res.Ext, 0x60*4096, 4096) {
		t.Fatalf("$ObjId and $Reparse not placed: %+v", res)
	}
	// $Deleted (record 40) is not in use on this volume: named, not fatal.
	found := false
	for _, f := range res.Failed {
		if strings.Contains(f, `$Extend\$Deleted`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("failed %v", res.Failed)
	}
}

// A large $Extend: the root points below, the names are in an index buffer.
func TestFolderEntriesLarge(t *testing.T) {
	root := indexRoot(true, indexEntry(0, "", 0x03))
	node := make([]byte, 4096)
	copy(node, "INDX")
	binary.LittleEndian.PutUint16(node[4:], 0x28)
	binary.LittleEndian.PutUint16(node[6:], 9)
	body := append(indexEntry(25, "$ObjId", 0), indexEntry(0, "", 0x02)...)
	binary.LittleEndian.PutUint32(node[0x18:], 0x28)
	binary.LittleEndian.PutUint32(node[0x1C:], uint32(0x28+len(body)))
	copy(node[0x18+0x28:], body)
	for k := 1; k <= 8; k++ { // the update sequence as on disk
		end := k*512 - 2
		copy(node[0x28+2*k:], node[end:end+2])
		node[end], node[end+1] = 0x09, 0x00
	}
	node[0x28], node[0x29] = 0x09, 0x00
	src := fakeRecords{cs: 4096, recs: map[int64][]byte{
		recExtend: fileRecord(1024, true, resAttr(attrIndexRoot, "$I30", root), nonResAttr(attrIndexAlloc, "$I30", 0, []byte{0x11, 0x01, 0x70, 0})),
	}, clusters: map[int64][]byte{0x70: node}}
	entries, err := folderEntries(src, recExtend, 4096)
	if err != nil || len(entries) != 1 || entries[0] != (idxName{25, "$ObjId"}) {
		t.Fatalf("%+v %v", entries, err)
	}
}
