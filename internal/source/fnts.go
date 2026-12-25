package source

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/transfer"
)

// Files Windows itself leaves out of a shadow copy (FilesNotToSnapshot).
//
// The registry key HKLM\SYSTEM\CurrentControlSet\Control\BackupRestore\
// FilesNotToSnapshot names files that Windows deletes INSIDE a shadow copy
// made with the applications' writers (the Shadow Copy Optimization Writer
// does it, after the snapshot): Windows Update's download store
// (%windir%\SoftwareDistribution, "WUA"), the heat files of Storage Spaces
// tiering, Outlook's .ost files. For an IMAP account the .ost holds the only
// copy of calendar and contacts, and for every account what was not sent yet,
// so a session leaves that writer out (deletingWriter): the files stay in the
// shadow copy and are copied as all others. The rest of this file is for a set
// in which the writer took part all the same (shadowSet.emptied).
//
// The deletion happens in the shadow copy only, so no write reaches the disk
// and the record of writes cannot name what it changes there: the index of each
// folder those files were in, their file records ($MFT, read at every such copy
// already), $Bitmap, $LogFile and $UsnJrnl (read too, writerareas.go).
//
// Seen on the lab (release 141 and 142, 2026-12-11, Windows Server 2022, a
// domain controller): the compare before the cutover found ONE block that
// differed outside the record, at the same place on three jobs; asked
// cluster by cluster on the copied system, it held the index of
// \Windows\SoftwareDistribution\DataStore\Logs ($I30:$INDEX_ALLOCATION).
// Short cutovers went off for the machine.
//
// So at every copy read from a set with that writer, the key is read; for
// each of its lines the folder part is taken (the last part is a file
// pattern), the tokens expanded (%windir% and the other variables as the
// system has them, $UserProfile$ as every profile folder, $AllVolumes$ and a
// leading "\" as the root of every volume), and on each volume read from the
// shadow copy that folder and, with /s, every folder below it that is there
// ON THE SHADOW COPY is placed from its file record: the index of a folder
// ($I30:$INDEX_ALLOCATION, $I30:$BITMAP and an attribute list kept outside
// the record) is read and compared at that copy and the next whatever the
// record says, as the other places the writers rewrite. The walk is bounded
// (fntsMaxDirs folders, fntsMaxTime per volume): past it, and when a folder
// cannot be listed, that volume is read and compared in full at every copy, as
// when its record is not trusted, and the record says so.
//
// The files themselves are then not on the new VM: their clusters are free in
// the shadow copy's bitmap and are not read.

const fntsKey = `SYSTEM\CurrentControlSet\Control\BackupRestore\FilesNotToSnapshot`

// fntsValue is one value of the key: its name and its lines (one for a
// REG_SZ value).
type fntsValue struct {
	Name  string
	Lines []string
}

// fntsSpec is one line of the key: whose (the value's name), the folder part
// of its path as written (tokens not yet expanded), and /s.
type fntsSpec struct {
	What string
	Dir  string
	Sub  bool
}

// parseFNTS reads the lines of the key's values: "pathspec [/s]", case
// ignored. The last part of the path is a file pattern: only the folder
// before it is kept. A line without a folder part is passed over.
func parseFNTS(values []fntsValue) []fntsSpec {
	var out []fntsSpec
	for _, v := range values {
		for _, l := range v.Lines {
			l = strings.TrimSpace(l)
			sub := false
			if low := strings.ToLower(l); strings.HasSuffix(low, "/s") && len(l) > 2 && (l[len(l)-3] == ' ' || l[len(l)-3] == '\t') {
				sub = true
				l = strings.TrimSpace(l[:len(l)-2])
			}
			l = strings.Trim(l, `"`)
			i := strings.LastIndexByte(l, '\\')
			if i < 0 {
				continue
			}
			dir := strings.TrimRight(l[:i], `\`)
			if dir == "" {
				dir = `\`
			}
			out = append(out, fntsSpec{What: strings.TrimSpace(v.Name), Dir: dir, Sub: sub})
		}
	}
	return out
}

// fntsDir is a folder of one volume to place, from the volume's root.
type fntsDir struct {
	Rel  string
	Sub  bool
	What []string // the key's values that name it
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// fntsDirsOn: the folders the specs name on the volume with drive letter
// letter ("" for a volume without one), from its root, each once (case
// ignored; /s wins). getenv expands %NAME%; profiles are the profile folders
// ($UserProfile$). A folder part with a wildcard is not followed: it is
// returned in skipped.
func fntsDirsOn(specs []fntsSpec, letter string, getenv func(string) string, profiles []string) (dirs []fntsDir, skipped []string) {
	at := map[string]int{}
	add := func(rel string, s fntsSpec) {
		rel = strings.TrimRight(rel, `\`)
		if rel == "" {
			rel = `\`
		}
		k := strings.ToLower(rel)
		if i, ok := at[k]; ok {
			if s.Sub {
				dirs[i].Sub = true
			}
			if s.What != "" && !contains(dirs[i].What, s.What) {
				dirs[i].What = append(dirs[i].What, s.What)
			}
			return
		}
		at[k] = len(dirs)
		d := fntsDir{Rel: rel, Sub: s.Sub}
		if s.What != "" {
			d.What = []string{s.What}
		}
		dirs = append(dirs, d)
	}
	seenSkip := map[string]bool{}
	for _, s := range specs {
		d := expandWinEnv(s.Dir, getenv)
		var cands []string
		low := strings.ToLower(d)
		switch {
		case strings.HasPrefix(low, "$userprofile$"):
			for _, p := range profiles {
				cands = append(cands, strings.TrimRight(p, `\`)+d[len("$userprofile$"):])
			}
		case strings.HasPrefix(low, "$allvolumes$"):
			cands = append(cands, `\`+strings.TrimLeft(d[len("$allvolumes$"):], `\`))
		default:
			cands = append(cands, d)
		}
		for _, c := range cands {
			if strings.ContainsAny(c, "*?") {
				if !seenSkip[strings.ToLower(c)] {
					seenSkip[strings.ToLower(c)] = true
					skipped = append(skipped, s.What+": "+c)
				}
				continue
			}
			if strings.HasPrefix(c, `\`) && !strings.HasPrefix(c, `\\`) {
				if !strings.Contains(c, `\..`) {
					add(c, s) // every volume
				}
				continue
			}
			if letter == "" {
				continue
			}
			if c2 := strings.TrimRight(c, `\`); len(c2) == 2 && c2[1] == ':' && strings.EqualFold(c2, letter) {
				add(`\`, s) // the root of this volume
				continue
			}
			if rel, ok := onVolume(c, letter); ok {
				add(rel, s)
			}
		}
	}
	return dirs, skipped
}

// fntsLimits bound the walk below the folders of one volume.
var (
	fntsMaxDirs = 50000
	fntsMaxTime = 30 * time.Second
)

// errFNTSBound: the walk or the placing hit a bound.
var errFNTSBound = errors.New("bound reached")

// fntsWalk lists the folders to place on one volume: each folder of dirs and,
// with Sub, every folder below it that list finds (the shadow copy), breadth
// first, each once. It stops at maxDirs folders, when expired says so, or at a
// folder that cannot be listed: cut then says where (the list so far is returned).
func fntsWalk(dirs []fntsDir, list dirLister, maxDirs int, expired func() bool) (out []string, cut string) {
	seen := map[string]bool{}
	type item struct {
		rel string
		sub bool
	}
	var queue []item
	for _, d := range dirs {
		queue = append(queue, item{d.Rel, d.Sub})
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		k := strings.ToLower(it.rel)
		if seen[k] {
			continue
		}
		if len(out) >= maxDirs {
			return out, fmt.Sprintf("more than %d folders", maxDirs)
		}
		if expired() {
			return out, "the time for it ran out"
		}
		seen[k] = true
		out = append(out, it.rel)
		if !it.sub {
			continue
		}
		_, subs, err := list(it.rel)
		if err != nil {
			return out, fmt.Sprintf("%s: %v", strings.TrimPrefix(it.rel, `\`)+`\`, err)
		}
		sort.Strings(subs)
		for _, s := range subs {
			child := strings.TrimRight(it.rel, `\`) + `\` + s
			if !seen[strings.ToLower(child)] {
				queue = append(queue, item{child, true})
			}
		}
	}
	return out, ""
}

// fntsResult is what was placed on one volume.
type fntsResult struct {
	Ext     []transfer.Extent
	Dirs    int // folders looked at
	Indexes int // folders whose index lies outside their file record
	Bytes   int64
	What    []string // the key's values that named a folder here
	Failed  []string
	Skipped []string
	// Cut: the walk or the placing stopped at a bound ("" when not): the
	// volume is then read and compared in full at every copy.
	Cut string
}

// fntsPlace walks and places the folders of one volume (base, limit, cs,
// clusters as for fileRanges are inside ways). now gives the time (tests).
func fntsPlace(dirs []fntsDir, list dirLister, ways rewriteWays, maxDirs int, maxTime time.Duration, now func() time.Time) fntsResult {
	var res fntsResult
	if len(dirs) == 0 || ways.byRecord == nil || ways.refOf == nil {
		return res
	}
	whose := map[string]bool{}
	for _, d := range dirs {
		for _, w := range d.What {
			if !whose[w] {
				whose[w] = true
				res.What = append(res.What, w)
			}
		}
	}
	sort.Strings(res.What)
	start := now()
	expired := func() bool { return now().Sub(start) > maxTime }
	walked, cut := fntsWalk(dirs, list, maxDirs, expired)
	res.Dirs = len(walked)
	var ext []transfer.Extent
	for i, rel := range walked {
		if i%64 == 0 && expired() && cut == "" {
			cut = "the time for it ran out"
			break
		}
		num, err := ways.refOf(rel)
		if err == nil {
			var e []transfer.Extent
			if e, err = ways.byRecord(num); err == nil {
				if len(e) > 0 {
					res.Indexes++
					ext = append(ext, e...)
				}
				continue
			}
		}
		if errors.Is(err, errFileMissing) {
			continue // not on this volume, or not on the shadow copy
		}
		if len(res.Failed) < 16 {
			res.Failed = append(res.Failed, strings.TrimPrefix(rel, `\`)+": "+err.Error())
		}
	}
	res.Cut = cut
	res.Ext = mergeExtents(ext)
	for _, x := range res.Ext {
		res.Bytes += x.Length
	}
	return res
}

// fntsLine is the record's line for one volume ("" when the key named no
// folder there). whole: the volume's size, for the line when a bound was hit.
func fntsLine(label string, r fntsResult, whole int64) string {
	if r.Dirs == 0 && r.Cut == "" && len(r.Skipped) == 0 {
		return ""
	}
	l := label + " " + strconv.Itoa(r.Indexes) + " folder index(es) of files Windows leaves out of shadow copies (FilesNotToSnapshot: " + strings.Join(r.What, ", ") + "; " + strconv.Itoa(r.Dirs) + " folder(s) looked at): " + transfer.Human(r.Bytes) +
		" are read and compared at this copy and the next whatever the record of writes says: Windows deletes those files inside a shadow copy made with the applications' writers, which rewrites these indexes there and nowhere on the disk. The files themselves are not on the new VM. Windows Update loads its downloads again; of Outlook's .ost files the calendar and contacts of an IMAP account, and what was not sent yet, are only on this machine: export them from Outlook before the cutover"
	if r.Cut != "" {
		l += ". The walk below these folders stopped (" + r.Cut + "): the whole volume (" + transfer.Human(whole) + ", its free space still not read) is read and compared at every copy whatever the record says"
	}
	if len(r.Skipped) > 0 {
		l += ". Not followed (a wildcard in the folder part): " + strings.Join(r.Skipped, "; ")
	}
	return l
}
