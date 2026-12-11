package source

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"hcimig/internal/transfer"
)

// What a shadow copy set with the applications' writers changes inside the
// shadow copy itself, where the record of writes cannot see it.
//
// After the snapshot, while the set is made, Windows lets some writers
// write into the shadow copy (auto-recovery): the database engine of Active
// Directory, DFS Replication and the others built on ESENT replays its logs
// into its copy of the database so that the copy is consistent on its own
// (ESENT 216 "location change … to \\?\GLOBALROOT…", seen on the lab
// 2026-12-10), and NTFS logs those writes in the copy's own metadata. None
// of it reaches the live disk, so the record of writes names none of it,
// and a copy that reads only what the record names would hold some blocks
// of the database from one shadow copy and the rest from another. On the
// lab the compare before the cutover found exactly such blocks (in
// \NTDS\ntds.dit, the TxF log and $UsnJrnl), took the record for wrong and
// turned short cutovers off: every domain controller and every machine with
// such a writer would end there.
//
// What is done: when a pass reads a set made with the writers, the places,
// on that pass's shadow copy, of the files such writes go to are read and
// compared at that pass whatever the record says (overlay.unstable), and
// at the pass after it as well (freeHist: what one pass did not rely on the
// record for is read again by the next, so a file that moved, or a pass
// without writers after one with them, leaves nothing behind). The files:
//
//   - the NTFS metadata every such write changes: the file table and its
//     mirror, the log file, the allocation bitmap, the change journal and
//     the transaction log (ntfsRewritten); NTFS does not let $LogFile and
//     $Bitmap be opened by name, so these, and what no name gives (the
//     file table's own bitmap, the root folder's index, $Secure, $Extend),
//     are placed from their file records (ntfsrec.go, metaRecordsAlways);
//     and, from release 143, the indexes of $Extend's $ObjId, $Quota,
//     $Reparse and $Deleted, found by name in $Extend's own index
//     (extendKids), which a file removed in the shadow copy changes;
//   - the indexes of the folders of the files Windows itself deletes inside
//     the shadow copy (FilesNotToSnapshot, fnts.go);
//   - the indexes of the folders that hold the stores below, and of System
//     Volume Information: a database engine makes and removes files there
//     while it recovers in the shadow copy;
//   - the databases and logs of the writers known to recover into the
//     shadow copy, where the registry names them (appStores): Active
//     Directory (NTDS\Parameters), Certificate Services, the DHCP server;
//     and, on every volume, the DFS Replication databases in System Volume
//     Information\DFSR.
//
// SQL Server is not among them: its writer does not write into the shadow
// copy. A writer not named here that does (Exchange, an application's own
// ESENT database) still leaves blocks the record cannot see: the compare
// before the cutover then finds them as before and every later copy
// compares everything, and the record says why (manager, recordMissed).
// Reading these files again costs a read of them per copy (a large
// directory database: its size per copy), never a wrong copy: anything that
// cannot be found or opened is only said, and is left to that compare.

// ntfsRewritten: the NTFS metadata that a write into the shadow copy
// changes, as paths from the volume's root.
var ntfsRewritten = []string{
	`\$MFT`, `\$MFTMirr`, `\$LogFile`, `\$Bitmap`,
	`\$Extend\$UsnJrnl:$J`,
	`\$Extend\$RmMetadata\$TxfLog\$TxfLog.blf`,
	`\$Extend\$RmMetadata\$TxfLog\$TxfLogContainer00000000000000000001`,
	`\$Extend\$RmMetadata\$TxfLog\$TxfLogContainer00000000000000000002`,
}

// dfsrDir: where DFS Replication keeps its databases on each volume
// (database_<id> folders below it).
const dfsrDir = `\System Volume Information\DFSR`

// appStore is a place the registry names for a writer's database: a file,
// or a folder whose files are all taken (not its subfolders).
type appStore struct {
	Path string // as the registry has it, environment variables expanded
	Dir  bool
	What string // whose (for the record)
}

// appStoreValues: the registry values that name the stores, under
// HKLM\SYSTEM\CurrentControlSet\Services.
var appStoreValues = []struct {
	Key, Value, What string
	Dir              bool
}{
	{`NTDS\Parameters`, "DSA Database file", "Active Directory", false},
	{`NTDS\Parameters`, "Database log files path", "Active Directory", true},
	{`NTDS\Parameters`, "DSA Working Directory", "Active Directory", true},
	{`CertSvc\Configuration`, "DBDirectory", "Certificate Services", true},
	{`CertSvc\Configuration`, "DBLogDirectory", "Certificate Services", true},
	{`DHCPServer\Parameters`, "DatabasePath", "DHCP server", true},
}

// rewriteWays: the ways besides opening a file by name to place what the
// writers rewrite, on one NTFS volume (nil: that way is not there).
type rewriteWays struct {
	// byRecord: the places of every non-resident attribute of the file
	// record num (ntfsrec.go), as byte ranges of the disk.
	byRecord func(num int64) ([]transfer.Extent, error)
	// refOf: the file record number of a file or folder by its path from
	// the volume's root (errFileMissing when it is not there).
	refOf func(rel string) (int64, error)
	// extend: the record numbers of the files of $Extend whose indexes a
	// file deleted or made in the shadow copy changes (extendKids), from
	// $Extend's own index (nil: not looked for).
	extend func() (map[string]int64, error)
}

// rewriteResult is what rewrittenAreas placed on one volume.
type rewriteResult struct {
	Ext   []transfer.Extent // sorted, merged
	Files int               // files and folder indexes placed
	Bytes int64
	// Failed: what could not be placed, with why; left to the compare
	// before the cutover.
	Failed []string
	// ByRecord: NTFS's own files whose name could not be opened on the
	// shadow copy and that were placed from their file record instead.
	ByRecord []string
}

// rewrittenAreas places the files (paths), the folders' indexes (dirs) and
// the NTFS metadata that no name gives (metaRecordsAlways) on the disk:
// byte ranges, sorted and merged; base, limit, cs and clusters as for
// fileRanges. A file opened by name that is not there, or has no clusters
// of its own (it lies in the file table, which is read anyway), is passed
// over. One of NTFS's own files that its name does not open ($LogFile and
// $Bitmap answer "Access is denied" on a shadow copy) is placed from its
// file record. Any other failure is named.
func rewrittenAreas(open func(rel string) (retrievalPointers, func(), error), ways rewriteWays, paths, dirs []string, base, limit, cs, clusters int64) rewriteResult {
	var res rewriteResult
	var ext []transfer.Extent
	take := func(e []transfer.Extent) {
		if len(e) > 0 {
			res.Files++
			ext = append(ext, e...)
		}
	}
	name := func(rel string) string { return strings.TrimPrefix(rel, `\`) }
	for _, rel := range paths {
		rp, closeFn, err := open(rel)
		if err == nil {
			var e []transfer.Extent
			e, err = fileRanges(rp, base, limit, cs, clusters)
			closeFn()
			if err == nil {
				take(e)
				continue
			}
		}
		if errors.Is(err, errFileMissing) || errors.Is(err, errNoClusters) {
			continue
		}
		if num, ok := metaRecordOf[strings.ToLower(rel)]; ok && ways.byRecord != nil {
			e, rerr := ways.byRecord(num)
			if rerr == nil {
				take(e)
				res.ByRecord = append(res.ByRecord, name(rel))
				continue
			}
			err = fmt.Errorf("%v; from its file record: %v", err, rerr)
		}
		res.Failed = append(res.Failed, name(rel)+": "+err.Error())
	}
	if ways.byRecord != nil {
		for _, m := range metaRecordsAlways {
			e, err := ways.byRecord(m.Num)
			if err != nil {
				res.Failed = append(res.Failed, m.Name+": from its file record: "+err.Error())
				continue
			}
			take(e)
		}
		// $ObjId, $Quota, $Reparse and $Deleted: a file removed or made in
		// the shadow copy (a database engine's temporary files, the files
		// Windows leaves out of shadow copies: fnts.go) changes their
		// indexes when it had an object id, a reparse point or a quota
		// charge. Until release 143 they were not read.
		if ways.extend != nil {
			kids, err := ways.extend()
			if err != nil {
				res.Failed = append(res.Failed, "$Extend's index (for $ObjId, $Quota, $Reparse, $Deleted): "+err.Error())
			}
			for _, k := range extendKids {
				num, ok := kids[k]
				if !ok {
					continue // not on this volume
				}
				e, err := ways.byRecord(num)
				if err != nil {
					res.Failed = append(res.Failed, `$Extend\`+k+": from its file record: "+err.Error())
					continue
				}
				take(e)
			}
		}
		if ways.refOf != nil {
			for _, rel := range dirs {
				num, err := ways.refOf(rel)
				if err == nil {
					var e []transfer.Extent
					if e, err = ways.byRecord(num); err == nil {
						take(e) // a small folder's index lies in its record: nothing
						continue
					}
				}
				if errors.Is(err, errFileMissing) {
					continue
				}
				res.Failed = append(res.Failed, "the index of "+name(rel)+": "+err.Error())
			}
		}
	}
	res.Ext = mergeExtents(ext)
	for _, x := range res.Ext {
		res.Bytes += x.Length
	}
	return res
}

// rewriteLine is the record's line for one volume: what is read at every
// copy because the writers write into the shadow copy, which way NTFS's own
// files were placed, and what could not be placed ("" when nothing was
// found and nothing failed).
func rewriteLine(label string, r rewriteResult, what []string) string {
	if r.Files == 0 && len(r.Failed) == 0 {
		return ""
	}
	whose := "NTFS metadata"
	if len(what) > 0 {
		whose += " and the databases of " + strings.Join(what, ", ")
	}
	l := label + " " + transfer.Human(r.Bytes) + " in " + strconv.Itoa(r.Files) + " file(s) and folder index(es) (" + whose + ") are read and compared at this copy and the next whatever the record of writes says: the applications' writers write into the shadow copy itself, which that record cannot see"
	if len(r.ByRecord) > 0 {
		l += ". " + strings.Join(r.ByRecord, ", ") + ": placed from their file records, as the shadow copy does not let them be opened by name"
	}
	if len(r.Failed) > 0 {
		l += ". Not placed, so left to the compare before the cutover: " + strings.Join(r.Failed, "; ")
	}
	return l
}

// expandWinEnv expands %NAME% as Windows does; a name not set is left as
// it is.
func expandWinEnv(s string, getenv func(string) string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '%')
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		j := strings.IndexByte(s[i+1:], '%')
		if j < 0 {
			b.WriteString(s)
			return b.String()
		}
		name := s[i+1 : i+1+j]
		b.WriteString(s[:i])
		if v := getenv(name); name != "" && v != "" {
			b.WriteString(v)
		} else {
			b.WriteString(s[i : i+2+j])
		}
		s = s[i+2+j:]
	}
}

// onVolume turns a path of the running system ("C:\Windows\NTDS\ntds.dit")
// into a path from the root of the volume with drive letter letter
// ("\Windows\NTDS\ntds.dit"); ok false for a path on another volume or one
// that is not a plain drive path.
func onVolume(p, letter string) (string, bool) {
	p = strings.TrimSpace(p)
	p = strings.TrimPrefix(p, `\\?\`)
	p = strings.TrimPrefix(p, `\??\`)
	if len(letter) != 2 || letter[1] != ':' || len(p) < 3 || p[1] != ':' || p[2] != '\\' || !strings.EqualFold(p[:2], letter) {
		return "", false
	}
	rel := strings.TrimRight(p[2:], `\`)
	if rel == "" || strings.Contains(rel, `\..`) {
		return "", false
	}
	return rel, true
}

// dirLister lists a folder of a shadow copy (a path from the volume's root):
// its plain files and its subfolders, names only.
type dirLister func(rel string) (files, dirs []string)

// rewrittenPaths: the files of one volume (drive letter letter, "" for none)
// to read at every copy after a set with the writers, as paths from the
// volume's root, each once (case ignored), in a fixed order: the NTFS
// metadata, then the stores the registry names on this volume, then the
// DFS Replication databases. dirs: the folders that hold them, whose
// indexes change when a writer makes or removes a file in the shadow copy
// (a database engine's temporary and check files), and System Volume
// Information. what: whose stores were found, for the record.
func rewrittenPaths(letter string, stores []appStore, list dirLister) (paths, dirs, what []string) {
	seen := map[string]bool{}
	add := func(p string) {
		if k := strings.ToLower(p); !seen[k] {
			seen[k] = true
			paths = append(paths, p)
		}
	}
	seenDir := map[string]bool{}
	addDir := func(p string) {
		if k := strings.ToLower(p); p != "" && !seenDir[k] {
			seenDir[k] = true
			dirs = append(dirs, p)
		}
	}
	addDir(`\System Volume Information`)
	whose := map[string]bool{}
	for _, p := range ntfsRewritten {
		add(p)
	}
	const most = 512 // files of one folder: a log folder holds a few dozen
	for _, s := range stores {
		rel, ok := onVolume(s.Path, letter)
		if !ok {
			continue
		}
		if !s.Dir {
			add(rel)
			if i := strings.LastIndexByte(rel, '\\'); i > 0 {
				addDir(rel[:i])
			}
			whose[s.What] = true
			continue
		}
		addDir(rel)
		files, _ := list(rel)
		sort.Strings(files)
		for i, f := range files {
			if i == most {
				break
			}
			add(rel + `\` + f)
			whose[s.What] = true
		}
	}
	_, dbs := list(dfsrDir)
	sort.Strings(dbs)
	for _, d := range dbs {
		if !strings.HasPrefix(strings.ToLower(d), "database_") {
			continue
		}
		addDir(dfsrDir)
		addDir(dfsrDir + `\` + d)
		files, _ := list(dfsrDir + `\` + d)
		sort.Strings(files)
		for i, f := range files {
			if i == most {
				break
			}
			add(dfsrDir + `\` + d + `\` + f)
			whose["DFS Replication"] = true
		}
	}
	for w := range whose {
		what = append(what, w)
	}
	sort.Strings(what)
	return paths, dirs, what
}
