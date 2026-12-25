package source

// Free space of the Windows agent's NTFS volumes.
//
// Every NTFS volume the agent reads through a VSS shadow copy also gives
// its allocation bitmap, asked of the shadow copy device itself
// (FSCTL_GET_VOLUME_BITMAP on the snapshot's handle). The clusters it calls
// free are not read and reach the new VM as zeros (transfer.FreeSpaceHinter).
// Why: VSS does not keep free space. A free cluster that the running system
// writes after the snapshot is not saved first, so reading it through the
// shadow copy gives whatever is there now, different from one shadow copy
// to the next and not zeros. Read whole, every pass re-sent most of the
// free space, and every pass (the cutover too) took time in proportion to
// the size of the disk instead of to what changed.
//
// Why no data that matters can be skipped:
//
//   - The bitmap and the data come from the same shadow copy, that is the
//     same point in time: a cluster the bitmap calls free holds nothing
//     that any file or file-system structure of that point in time uses.
//     The running volume's bitmap is asked only for a volume that is read
//     without a shadow copy, with rules of its own (livefree.go).
//   - The file system's own metadata ($MFT and its mirror, $LogFile,
//     $Bitmap, $Boot, $Secure, $UsnJrnl, ...) occupies allocated clusters:
//     it is read and copied like any data. (The page and hibernation files
//     are allocated too; their content is not kept by VSS either and is
//     treated like free space: fsfiles.go.) The boot sector is cluster 0 and allocated; the backup
//     boot sector lies after the last cluster and is outside the bitmap, so
//     it is read.
//   - Only clusters inside the file system's cluster count can be free. The
//     rest of the volume, the partition table, the EFI system partition,
//     gaps between partitions and volumes that are not NTFS (ReFS, FAT) are
//     always read whole. Any error while the bitmap is read leaves the whole
//     volume to be read, and the trail says why.
//   - Within a 1 MiB block that is only partly free, the used clusters are
//     read and sent exactly; the free bytes count as zeros on both sides
//     (the source sets them to zero after reading), so they cannot make
//     the block look changed from pass to pass.
//   - A later pass: a cluster that was free and is now used was written in
//     between, so a pass that reads only what was written (write tracking)
//     reads it; a pass without tracking compares every block that is not
//     wholly free, and the destination holds zeros or older data where the
//     source now has data, which differs. A cluster that was used and is now
//     free (a deleted file) needs nothing: its content does not matter. A
//     write to a cluster that is free at the time of the snapshot needs no
//     copy either.
//   - One exception the file system allows: a program with the "manage
//     volume" privilege can extend a file without writing it
//     (SetFileValidData), so that the file shows whatever its clusters held.
//     When that happens to clusters that an earlier pass saw free, and a
//     later pass reads only what was written, the new VM shows zeros there
//     instead of those leftovers. The programs that do this (databases
//     preparing a file) write before they read.

import (
	"errors"
	"fmt"

	"hcimig/internal/transfer"
)

// volumeBitmap is a file system that can say which of its clusters are in
// use (on Windows: an NTFS shadow copy device, or a running volume).
type volumeBitmap interface {
	// Geometry: bytes per cluster and the number of clusters.
	Geometry() (clusterSize, clusters int64, err error)
	// Bitmap returns part of the allocation bitmap from cluster from on:
	// the first cluster it describes (at most from), how many clusters it
	// describes, and the bits (bit i of byte j is cluster start+8j+i; 1 is
	// in use).
	Bitmap(from int64) (start, n int64, bits []byte, err error)
}

// freeMaxExtents bounds the list of free areas kept per volume (16 bytes
// each, 32 MiB at most). A volume whose free space is more fragmented than that keeps only
// its longer free runs: shorter ones are read like used space, which is
// always safe. Var for tests.
var freeMaxExtents = 1 << 21

// volumeFree is what a volume's bitmap said.
type volumeFree struct {
	ClusterSize  int64
	Clusters     int64
	FreeClusters int64 // all the free clusters the bitmap names
	// Free: the disk's byte ranges that are not read, sorted; FreeBytes
	// their sum. Smaller than FreeClusters*ClusterSize when short runs were
	// dropped (MinRun > 1) or the volume is longer than what is read of it.
	Free      []transfer.Extent
	FreeBytes int64
	MinRun    int64 // free runs shorter than this many clusters are read
}

// UsedBytes: what the file system has in use.
func (v *volumeFree) UsedBytes() int64 { return (v.Clusters - v.FreeClusters) * v.ClusterSize }

// readVolumeFree reads a volume's bitmap. base: where the volume starts on
// the disk (any offset; the bitmap counts clusters from the start of the
// volume); limit: how many bytes of the volume are read from its snapshot
// (free ranges are cut there).
func readVolumeFree(vb volumeBitmap, base, limit int64) (*volumeFree, error) {
	cs, total, err := vb.Geometry()
	if err != nil {
		return nil, err
	}
	if cs < 512 || cs&(cs-1) != 0 || total <= 0 {
		return nil, fmt.Errorf("the file system reports %d clusters of %d bytes", total, cs)
	}
	if total > limit/cs+1 {
		// More clusters than the volume can hold: not a bitmap to trust.
		return nil, fmt.Errorf("the file system reports %d clusters of %d bytes on a volume of %d bytes", total, cs, limit)
	}
	vf := &volumeFree{ClusterSize: cs, Clusters: total, MinRun: 1}
	emit := func(s, e int64) { // free clusters [s, e)
		vf.FreeClusters += e - s
		if e-s < vf.MinRun {
			return
		}
		a, b := s*cs, e*cs
		if b > limit {
			b = limit
		}
		if a >= b {
			return
		}
		vf.Free = append(vf.Free, transfer.Extent{Offset: base + a, Length: b - a})
		if len(vf.Free) > freeMaxExtents {
			// Too fragmented to list every run: keep the longer ones.
			for len(vf.Free) > freeMaxExtents/2 {
				vf.MinRun *= 4
				k := 0
				for _, x := range vf.Free {
					if x.Length >= vf.MinRun*cs {
						vf.Free[k] = x
						k++
					}
				}
				vf.Free = vf.Free[:k]
			}
		}
	}
	run := int64(-1) // first cluster of the free run under way
	from := int64(0)
	for from < total {
		start, n, bits, err := vb.Bitmap(from)
		if err != nil {
			return nil, err
		}
		if start > from || start+n <= from || n <= 0 || int64(len(bits))*8 < n {
			return nil, fmt.Errorf("the bitmap from cluster %d came back for clusters %d to %d (%d bytes)", from, start, start+n, len(bits))
		}
		end := start + n
		if end > total {
			end = total
		}
		c := from
		for c < end {
			i := c - start
			by := bits[i>>3]
			if i&7 == 0 && c+8 <= end && (by == 0 || by == 0xff) {
				if by == 0 {
					if run < 0 {
						run = c
					}
				} else if run >= 0 {
					emit(run, c)
					run = -1
				}
				c += 8
				continue
			}
			if by>>(uint(i)&7)&1 == 0 {
				if run < 0 {
					run = c
				}
			} else if run >= 0 {
				emit(run, c)
				run = -1
			}
			c++
		}
		from = end
	}
	if run >= 0 {
		emit(run, total)
	}
	for _, x := range vf.Free {
		vf.FreeBytes += x.Length
	}
	return vf, nil
}

func extentBytes(l []transfer.Extent) (n int64) {
	for _, e := range l {
		n += e.Length
	}
	return n
}

// wholeBlocks is what of areas of a disk are whole blocks of a copy. A block that
// is free only in part is read as it is: it stays the same on both sides, and
// can test the record of writes.
func wholeBlocks(l []transfer.Extent, bs int64) (out []transfer.Extent) {
	for _, e := range mergeExtents(l) {
		from, end := (e.Offset+bs-1)/bs*bs, (e.Offset+e.Length)/bs*bs
		if from < end {
			out = append(out, transfer.Extent{Offset: from, Length: end - from})
		}
	}
	return out
}

// errNotNTFS: free space is learned only from NTFS.
var errNotNTFS = errors.New("free space is read only from NTFS volumes")

// freeLine is the trail's line for one volume: what is in use and what is
// not read.
func freeLine(name, fs string, volBytes int64, vf *volumeFree, err error) string {
	if err != nil {
		return fmt.Sprintf("%s %s %s: read whole, free space included (%v)", name, fs, transfer.Human(volBytes), err)
	}
	s := fmt.Sprintf("%s %s %s, %s in use; %s of free space is not read", name, fs, transfer.Human(volBytes), transfer.Human(vf.UsedBytes()), transfer.Human(vf.FreeBytes))
	if vf.MinRun > 1 {
		s += fmt.Sprintf(" (the free space is very fragmented: free runs shorter than %s are read like used space)", transfer.Human(vf.MinRun*vf.ClusterSize))
	}
	return s
}
