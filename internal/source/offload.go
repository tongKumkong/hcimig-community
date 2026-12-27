package source

import (
	"errors"
	"fmt"
	"sort"

	"hcimig/internal/transfer"
)

// What a disk copies by itself.
//
// A storage array, and Hyper-V below its virtual disks, can copy data from
// one place to another when Windows asks for it (offloaded data transfer,
// ODX: CopyFile, the Explorer and robocopy try it first with files of 256 KiB
// and more). "The write operation is completed underneath Windows, and
// therefore components on the file system and storage stacks don't see the
// data movement" (Microsoft, Offloaded Data Transfers). So the record of
// writes holds the new file's entry in the file table, an ordinary write, and
// not the file's content: a copy that goes by the record alone gives the new
// VM a file with the right name and size and with old data in it.
//
// The rule, for a disk that says it can do that (winDisk.offload, asked per
// disk): the content of every file whose entry in the file table was written
// since the pass before is read as well, whatever the record says of it.
//
// Why no such copy is missed: a file gets its places on the disk before the
// disk is asked to copy into them ("the destination file must be
// preallocated"), and which places a file has, how long it is and when it was
// written last stands in its entry. Making, emptying and growing a file and
// the end of the work on it are therefore ordinary writes to its entry, and
// those are in the record. Only the content of entries written since is read,
// not only that of new files: a file can be emptied and filled again in the very
// same places. What stays out is a copy into a file that neither changes its size
// nor is closed until the pass (a virtual disk file that a virtual machine of
// this Windows has open); the check blocks (transfer.checkBlocks) are what can
// find that.
//
// It costs nothing on a disk that cannot do it. On one that can, what is read
// in addition is mostly in the record anyway: files that were written.

// canOffload: what Windows' answer means when a disk is asked how it copies
// by itself (0: it described it; else the error). The errors for something a
// disk or a Windows does not have mean no: ERROR_INVALID_FUNCTION,
// ERROR_NOT_SUPPORTED, ERROR_INVALID_PARAMETER and
// ERROR_DEVICE_FEATURE_NOT_SUPPORTED. Any other error leaves it open, and it
// is taken for yes: that costs some reading and misses nothing.
func canOffload(code uint32) bool {
	switch code {
	case 1, 50, 87, 316:
		return false
	}
	return true
}

// ntfsVol is an NTFS volume on a disk that can copy by itself. Windows asks a
// disk for such copies on no other file system (not on ReFS, not on FAT).
type ntfsVol struct {
	what          string       // its name in the record
	start, length int64        // where it lies on the disk
	src           recordSource // its file table, as this pass reads it; nil: not to be had
	cs, clusters  int64
}

// firstUserRecord: the entries before it are NTFS's own files, which nobody
// copies into.
const firstUserRecord = 24

// tornLooks: so many times a piece of a running volume's file table or of a
// folder is read that Windows may be writing at that moment.
const tornLooks = 4

// touchedFiles names the content of every file of v that has an entry in
// written (areas of the disk, sorted, merged), as areas of the disk, and says
// how many files those are.
func touchedFiles(v ntfsVol, written []transfer.Extent) (out []transfer.Extent, files int, err error) {
	first, err := v.src.Record(recMFT)
	if err != nil {
		return nil, 0, err
	}
	attrs, err := parseRecord(first)
	if err != nil {
		return nil, 0, fmt.Errorf("the file table: %v", err)
	}
	size, entries := int64(len(first)), int64(0)
	for _, a := range attrs {
		if a.Type == attrData && a.Name == "" && a.NonResident && a.StartVCN == 0 {
			entries = a.Size / size
		}
	}
	table, err := recordRuns(v.src, recMFT, func(typ uint32, name string) bool { return typ == attrData && name == "" })
	if err == nil && entries == 0 {
		err = errors.New("its length is not in its entry")
	}
	if err != nil {
		return nil, 0, fmt.Errorf("the file table: %v", err)
	}
	sort.Slice(table, func(i, j int) bool { return table[i].VCN < table[j].VCN })
	content := func(typ uint32, _ string) bool { return typ == attrData }
	done := map[int64]bool{} // files asked for by number, each once
	take := func(num int64, rec []byte) error {
		if rec[22]&0x01 == 0 {
			return nil // not in use: its places are free, or another file's
		}
		var runs []lcnRun
		base := leInt64(rec[32:]) & 0xFFFFFFFFFFFF
		attrs, err := parseRecord(rec)
		if err != nil {
			return err
		}
		more := base != 0 // a part of the entry of file base
		for _, a := range attrs {
			if a.Type == attrList {
				more = true
			} else if a.NonResident && content(a.Type, a.Name) {
				runs = append(runs, a.Runs...)
			}
		}
		if base == 0 {
			base = num
		}
		if base < firstUserRecord || done[base] {
			return nil
		}
		if more {
			runs, err = recordRuns(v.src, base, content)
			if errors.Is(err, errRecordFree) {
				runs, err = nil, nil // deleted since its entry was read
			}
			if err != nil {
				return err
			}
			done[base] = true
		}
		if len(runs) == 0 {
			return nil
		}
		ext, err := runExtents(runs, v.start, v.length, v.cs, v.clusters)
		if err != nil {
			return err
		}
		files++
		if out = append(out, ext...); len(out) > 1<<20 {
			out = mergeExtents(out)
		}
		return nil
	}
	next := int64(0) // the first entry not looked at yet
	for _, a := range tableAreas(table, written, v.start, v.cs) {
		num, last := a.Offset/size, (a.Offset+a.Length-1)/size
		if num < next {
			num = next
		}
		if last >= entries {
			last = entries - 1 // room kept for more entries holds anything
		}
		for num <= last {
			// Up to 1 MiB of the table at a time.
			n := last - num + 1
			if most := int64(1<<20) / size; n > most {
				n = most
			}
			b, err := readTable(v.src, table, num*size, n*size, v.cs)
			if err != nil {
				return nil, 0, fmt.Errorf("the file table cannot be read at entry %d: %v", num, err)
			}
			for ; n > 0; n, num, b = n-1, num+1, b[size:] {
				rec := b[:size]
				if string(rec[:4]) == "\x00\x00\x00\x00" {
					continue // never used
				}
				for look := 1; ; look++ {
					err := fixupDisk(rec, "FILE", 512)
					if err == nil {
						err = take(num, rec)
					}
					if err == nil {
						break
					}
					if look == tornLooks {
						return nil, 0, fmt.Errorf("entry %d of the file table: %v", num, err)
					}
					// Windows may have been writing it at that moment.
					if rec, err = readTable(v.src, table, num*size, size, v.cs); err != nil {
						return nil, 0, fmt.Errorf("the file table cannot be read at entry %d: %v", num, err)
					}
				}
			}
		}
		next = last + 1
	}
	return mergeExtents(out), files, nil
}

// tableAreas: which bytes of the file table, whose runs are table, lie in
// written, in the table's order.
func tableAreas(table []lcnRun, written []transfer.Extent, start, cs int64) (out []transfer.Extent) {
	for _, r := range table {
		if r.LCN < 0 {
			continue
		}
		from, end := start+r.LCN*cs, start+(r.LCN+r.N)*cs
		for i := sort.Search(len(written), func(i int) bool { return written[i].Offset+written[i].Length > from }); i < len(written) && written[i].Offset < end; i++ {
			a, b := written[i].Offset, written[i].Offset+written[i].Length
			if a < from {
				a = from
			}
			if b > end {
				b = end
			}
			out = append(out, transfer.Extent{Offset: r.VCN*cs + a - from, Length: b - a})
		}
	}
	return out
}

// readTable reads n bytes from byte off of the file table.
func readTable(src recordSource, table []lcnRun, off, n, cs int64) ([]byte, error) {
	var out []byte
	for vcn, end := off/cs, (off+n+cs-1)/cs; vcn < end; {
		i := sort.Search(len(table), func(i int) bool { return table[i].VCN+table[i].N > vcn })
		if i == len(table) || table[i].VCN > vcn || table[i].LCN < 0 {
			return nil, errors.New("that part of it is not on the disk")
		}
		k := table[i].VCN + table[i].N - vcn
		if k > end-vcn {
			k = end - vcn
		}
		b, err := src.Clusters(table[i].LCN+vcn-table[i].VCN, k)
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
		vcn += k
	}
	return out[off%cs:][:n], nil
}

// offloadedAreas: what may have been copied onto the volumes vols of one disk
// without a write that Windows saw, and one line per volume that has any.
// written: what the record of writes names for the disk since the pass before.
// A volume whose file table cannot be read is named whole.
func offloadedAreas(disk string, vols []ntfsVol, written []transfer.Extent) (out []transfer.Extent, lines []string) {
	written = mergeExtents(written)
	for _, v := range vols {
		var ext []transfer.Extent
		files, err := 0, errors.New("its file table is not to be had")
		if v.src != nil {
			ext, files, err = touchedFiles(v, written)
		}
		if err != nil {
			out = append(out, transfer.Extent{Offset: v.start, Length: v.length})
			lines = append(lines, fmt.Sprintf("%s can copy files by itself (ODX), which the record of writes does not show, and which files of %s changed is not known (%v): the whole volume is read", disk, v.what, err))
			continue
		}
		var more int64
		for _, e := range subtractExtents(ext, written) {
			more += e.Length
		}
		if more > 0 {
			lines = append(lines, fmt.Sprintf("%s can copy files by itself (ODX), which the record of writes does not show: %s of the %d file(s) on %s that changed since the pass before are read as well", disk, transfer.Human(more), files, v.what))
		}
		out = append(out, ext...)
	}
	return mergeExtents(out), lines
}
