package source

import (
	"errors"
	"fmt"
	"strings"

	"hcimig/internal/transfer"
)

// Copies before the cutover that are read while Windows runs
// (Options.ReadLive).
//
// A shadow copy set is what makes a copy a state that a VM can be started
// from, and the final copy is read from one. On a file server of many terabytes
// it has its price at every copy: minutes until it is made, hundreds of
// megabytes of the kernel's memory for as long as it is kept, a copy of what was
// there before each write to the volumes, and Windows deletes older shadow
// copies (previous versions) when the storage area is full.
//
// A copy that another one follows needs no such moment where every write to the
// disks is recorded. What it reads while files change is in no state to be
// started, and nothing of that is left after the final copy:
//
//   - what reaches the disk after this copy's cut, which is made before anything
//     is read, is in the record of the copy after it: written before this copy
//     read the place, while it did or later. That holds for what Windows still
//     had in memory then as well;
//   - what this copy leaves out (free space, page files, the stores of shadow
//     copies) is read by the copy after it when it is in use then and no longer
//     one of these, written or not (freeHist);
//   - the final copy goes by its own shadow copies alone in what it leaves out.
//
// What such a copy cannot do is test the record of writes: a check block is of
// no use where Windows writes on (transfer.LiveAreaHinter). So whoever orders
// these copies has one made from shadow copies from time to time, and always
// right before the final one.
//
// Where any of this is in doubt a volume keeps its shadow copy.

// needsShadow says why a volume that lies in one piece on a disk is read from a
// shadow copy in a copy that was ordered without them ("": it is not).
// recorded: the writes to its disk are recorded from this copy's cut on. table:
// the disk's partition table can be read; without it a volume read while Windows
// runs is read in full at every copy (diskEdges). open looks at the volume as it
// runs, and is asked last.
func needsShadow(fs string, recorded, table bool, open func() error) string {
	switch {
	case fs != "NTFS":
		return fs
	case !recorded:
		return "the writes to its disk are not recorded"
	case !table:
		return "the partition table of its disk cannot be read"
	}
	if err := open(); err != nil {
		return err.Error()
	}
	return ""
}

// liveCopyLine is the record's line for a copy that was ordered without shadow
// copies: the volumes read while Windows runs, and those that are not, each with
// why.
func liveCopyLine(live, kept []string) string {
	if len(live) == 0 {
		return "this copy was ordered to be read while Windows runs, and every volume keeps its shadow copy: " + strings.Join(kept, "; ")
	}
	s := "read while Windows runs, as ordered: " + strings.Join(live, ", ") + ". What is written there from now on is for the next copy, and the final copy is read from shadow copies"
	if len(kept) > 0 {
		s += ". From a shadow copy in this copy too: " + strings.Join(kept, "; ")
	}
	return s
}

// How the entry of a file marks it ($STANDARD_INFORMATION).
const (
	markSystem     = 0x4
	markLink       = 0x400 // a reparse point
	markCompressed = 0x800
)

// runningFiles finds files of a running NTFS volume by their paths and says
// where they lie, from the volume's file table: Windows lets nobody open a page
// file in use or the store of a shadow copy there. A folder's list of names is
// read from the disk, where it may be older than what Windows has in memory, or
// be written at that moment. So a file is taken for the one that is meant only
// when its own entry says so: its name, its folder and the marks that Windows
// gives such files. One that is not found this way is read like any other.
type runningFiles struct {
	src recordSource
	cs  int64 // bytes per cluster
	// folders: the names in those that were read already.
	folders map[int64][]idxName
}

func (f *runningFiles) names(folder int64) ([]idxName, error) {
	if l, ok := f.folders[folder]; ok {
		return l, nil
	}
	l, err := folderEntries(f.src, folder, f.cs)
	for look := 1; err != nil && look < tornLooks; look++ {
		l, err = folderEntries(f.src, folder, f.cs)
	}
	if err != nil {
		return nil, fmt.Errorf("the names in its folder cannot be read: %v", err)
	}
	if f.folders == nil {
		f.folders = map[int64][]idxName{}
	}
	f.folders[folder] = l
	return l, nil
}

// in finds what folder calls name: its number and its entry.
func (f *runningFiles) in(folder int64, name string, isFolder bool) (num int64, rec []byte, err error) {
	names, err := f.names(folder)
	if err != nil {
		return 0, nil, err
	}
	err = errFileMissing
	for _, n := range names {
		if !strings.EqualFold(n.Name, name) {
			continue
		}
		rec, e := f.src.Record(n.Rec)
		if errors.Is(e, errRecordFree) {
			continue // deleted since the folder was written
		}
		if e == nil {
			e = entryIs(rec, folder, name, isFolder)
		}
		if e == nil {
			return n.Rec, rec, nil
		}
		err = e
	}
	return 0, nil, err
}

// find walks a path from the volume's root to a file, or with folder to a
// folder.
func (f *runningFiles) find(path string, folder bool) (num int64, rec []byte, err error) {
	parts := strings.Split(strings.Trim(path, `\`), `\`)
	num = recRoot
	for i, name := range parts {
		if num, rec, err = f.in(num, name, folder || i < len(parts)-1); err != nil {
			return 0, nil, err
		}
	}
	return num, rec, nil
}

// entryIs: nil when rec is the entry of the file that a folder calls name, and
// of the kind that is looked for (openShadowFile asks the same of a file on a
// shadow copy).
func entryIs(rec []byte, in int64, name string, folder bool) error {
	attrs, err := parseRecord(rec)
	if err != nil {
		return err
	}
	called, marks := false, uint32(markLink) // until it says how it is marked
	for _, a := range attrs {
		v := a.Value
		switch {
		case a.Type == attrStandard && len(v) >= 0x24:
			marks = le32b(v[0x20:])
		case a.Type == attrFileName && len(v) >= 0x42 && leInt64(v)&0xFFFFFFFFFFFF == in:
			u := make([]uint16, (len(v)-0x42)/2)
			for k := range u {
				u[k] = uint16(le16(v[0x42+2*k:]))
			}
			if n := int(v[0x40]); n <= len(u) && strings.EqualFold(utf16String(u[:n]), name) {
				called = true
			}
		}
	}
	switch isFolder := rec[22]&0x02 != 0; {
	case !called:
		return errors.New("its place in the file table is another file's by now")
	case isFolder != folder, marks&markLink != 0, !folder && marks&markSystem == 0:
		return errNotPlain
	case !folder && marks&markCompressed != 0:
		return errCompressed
	}
	return nil
}

// oneFile hands out the entries of one file: its own as it was looked at, and
// those that hold more of it, which have to say that they are this file's.
type oneFile struct {
	recordSource
	num int64
	rec []byte
}

func (f oneFile) Record(num int64) ([]byte, error) {
	if num == f.num {
		return f.rec, nil
	}
	rec, err := f.recordSource.Record(num)
	if err == nil && leInt64(rec[32:])&0xFFFFFFFFFFFF != f.num {
		return nil, errors.New("it is another file's by now")
	}
	return rec, err
}

// notRead finds the files of a volume that a copy does not read (fsfiles.go):
// the page files, of which values are the registry's, the hibernation file, and
// the stores of its shadow copies. lines is what the record says of them.
func (f *runningFiles) notRead(label string, values []string, base, limit, clusters int64) (files []skipFile, lines []string) {
	lies := func(path string) ([]transfer.Extent, error) {
		num, rec, err := f.find(path, false)
		if err != nil {
			return nil, err
		}
		runs, err := recordRuns(oneFile{f.src, num, rec}, num, func(typ uint32, name string) bool { return typ == attrData && name == "" })
		if err == nil && len(runs) == 0 {
			err = errNoClusters
		}
		if err != nil {
			return nil, err
		}
		return runExtents(runs, base, limit, f.cs, clusters)
	}
	files, _, why := placeFiles(lies, pageFilesOn(label, values))
	if l := filesLine(label, files); l != "" {
		lines = append(lines, l)
	}
	var paths []string
	num, _, err := f.find(shadowStorageDir, true)
	if err == nil {
		var names []idxName
		names, err = f.names(num)
		for _, n := range names {
			if isShadowStorage(n.Name) && !isShadowCatalog(n.Name) {
				paths = append(paths, shadowStorageDir+`\`+n.Name)
			}
		}
	}
	if err != nil && !errors.Is(err, errFileMissing) {
		why = append(why, fmt.Sprintf("shadow copy storage: read as before, %v", err))
	}
	stores, _, not := placeFiles(lies, paths)
	if l := storageLine(label, stores, nil); l != "" {
		lines = append(lines, l)
	}
	for _, w := range append(why, not...) {
		lines = append(lines, label+" "+w)
	}
	return append(files, stores...), lines
}
