package source

import (
	"errors"
	"fmt"
	"io"
)

// What the kernel's driver ntfs3 leaves in an NTFS volume's list of descriptors.
//
// NTFS keeps the security descriptors of all files (owner and rights) in one stream,
// $SDS of the file $Secure: 256 KiB of entries, the same 256 KiB once more as their
// second copy, and so on. An entry begins at a multiple of 16 bytes, so up to 15 bytes
// lie unused before the next one, and more at the end of a full block. Behind the last
// entry Windows leaves what the disk held before. When it adds one, it writes zeros
// over what lies between the two.
//
// ntfs3 does not (ntfs_insert_security in fs/ntfs3/fsntfs.c: "Zero tail of previous
// security" stands there as a comment only). So once the adaptation has set a
// descriptor, a few bytes of old disk content can lie between the last entry of Windows
// and its own. No file is harmed, and Windows works. But chkdsk calls the list corrupt
// ("Found corrupt security descriptor entry ... in $Secure:$SDS"), as it did on the new
// VM of a Windows 10 whose source was fine (lab, 2026-12-25).
//
// ZeroSDSGaps writes the missing zeros, and nothing else. An entry counts only when it
// says itself that it belongs in this place and its checksum is right. Then zeros go
//
//   - between two entries that follow each other;
//   - behind the last entry of a full block, when both copies end with the same entry
//     and nothing behind it claims to be one.
//
// What lies behind the last entry of all stays: Windows leaves it so too.

const (
	sdsBlock  = 256 << 10
	sdsHeader = 20 // checksum, number, place (8 bytes), length with the header
)

// sdsEntry is the length of the entry at the start of b, 0 when none is there. place is
// where it lies in the stream, or for a second copy where the first one lies.
func sdsEntry(b []byte, place int64) int {
	if len(b) < sdsHeader || leInt64(b[8:]) != place || le32b(b[4:]) == 0 {
		return 0
	}
	n := int64(le32b(b[16:]))
	if n < sdsHeader+20 || n > int64(len(b)) { // the shortest descriptor has 20 bytes
		return 0
	}
	sum := uint32(0)
	for i := int64(sdsHeader); i+4 <= n; i += 4 {
		sum = le32b(b[i:]) + (sum<<3 | sum>>29)
	}
	if sum != le32b(b) {
		return 0
	}
	return int(n)
}

// onDisk calls do for every part of these n bytes of a file that lies on the disk: where,
// and which of the bytes. The others were never written and are zeros: ntfs-3g leaves
// such a hole between the first and the second copy of a block that is not full.
func (v *rawNTFS) onDisk(runs []lcnRun, off, n int64, do func(at, from, to int64) error) error {
	for _, q := range runs {
		at, from, to := v.base+q.LCN*v.cs, q.VCN*v.cs-off, (q.VCN+q.N)*v.cs-off
		if from < 0 {
			at, from = at-from, 0
		}
		if to > n {
			to = n
		}
		if q.LCN < 0 || from >= to {
			continue
		}
		if err := do(at, from, to); err != nil {
			return err
		}
	}
	return nil
}

// sdsGap: these bytes of the stream belong to no entry and are not zero.
type sdsGap struct{ off, n int64 }

// sdsCopy goes through one copy of a block. gaps: between its entries, counted from its
// start. end: where its last entry ends. odd: behind that something says that it belongs
// in its place, but it is not an entry.
func sdsCopy(b []byte, place int64) (gaps []sdsGap, entries, end int, odd bool) {
	before := -1 // where the entry before ends
	for at := 0; at+sdsHeader <= len(b); {
		n := sdsEntry(b[at:], place+int64(at))
		if n == 0 {
			odd = odd || leInt64(b[at+8:]) == place+int64(at)
			before, at = -1, at+16
			continue
		}
		if before >= 0 && !allZeros(b[before:at]) {
			gaps = append(gaps, sdsGap{int64(before), int64(at - before)})
		}
		entries, end, odd = entries+1, at+n, false
		before, at = end, (end+15)&^15
	}
	return gaps, entries, end, odd
}

// sdsGaps goes through the whole list, which lies in runs. entries: how many the first
// copies hold, and the second ones.
func (v *rawNTFS) sdsGaps(runs []lcnRun, size int64) (gaps []sdsGap, entries [2]int, err error) {
	part := func(n int64) int64 {
		if n < 0 {
			return 0
		} else if n > sdsBlock {
			return sdsBlock
		}
		return n
	}
	for at := int64(0); at < size; at += 2 * sdsBlock {
		var copies [2][]byte
		copies[1] = make([]byte, part(size-at-sdsBlock))
		// The list ends in the second copy. The first one is no longer.
		if copies[0] = make([]byte, len(copies[1])); len(copies[1]) == 0 {
			copies[0] = make([]byte, part(size-at))
		}
		var end [2]int
		var odd [2]bool
		for i, b := range copies {
			start := at + int64(i)*sdsBlock
			err := v.onDisk(runs, start, int64(len(b)), func(at, from, to int64) error {
				_, err := v.r.ReadAt(b[from:to], at)
				return err
			})
			if err != nil {
				return nil, entries, err
			}
			found, n, e, o := sdsCopy(b, at)
			for _, g := range found {
				gaps = append(gaps, sdsGap{start + g.off, g.n})
			}
			end[i], odd[i], entries[i] = e, o, entries[i]+n
		}
		if at+2*sdsBlock >= size || end[0] == 0 || end[0] != end[1] || odd[0] || odd[1] {
			continue
		}
		for i, b := range copies {
			if !allZeros(b[end[i]:]) {
				gaps = append(gaps, sdsGap{at + int64(i)*sdsBlock + int64(end[i]), int64(sdsBlock - end[i])})
			}
		}
	}
	if entries[0] == 0 {
		return nil, entries, errors.New("nothing in it is an entry as Windows writes them")
	}
	return gaps, entries, nil
}

// ZeroSDSGaps does it for the volume on d, which has size bytes and is not in use, and
// says in a line what it found: "none" (no NTFS, or one without such a list), "nothing
// to do", or what it wrote.
func ZeroSDSGaps(d interface {
	io.ReaderAt
	io.WriterAt
}, size int64) (string, error) {
	boot := make([]byte, 512)
	if _, err := d.ReadAt(boot, 0); err != nil {
		return "", err
	}
	if string(boot[3:11]) != "NTFS    " {
		return "none", nil
	}
	v, err := openNTFS(d, 0, size)
	if err != nil {
		return "", err
	}
	runs, length, valid, err := v.data(recSecure, "$SDS", true)
	if err == errNoContent {
		return "none", nil
	}
	if err != nil {
		return "", fmt.Errorf("its list of descriptors: %v", err)
	}
	if valid < length {
		length = valid
	}
	gaps, entries, err := v.sdsGaps(runs, length)
	if err != nil {
		return "", fmt.Errorf("its list of descriptors: %v", err)
	}
	if len(gaps) == 0 {
		return fmt.Sprintf("nothing to do: %d entries, %d in the second copy", entries[0], entries[1]), nil
	}
	total := int64(0)
	for _, g := range gaps {
		err := v.onDisk(runs, g.off, g.n, func(at, from, to int64) error {
			total += to - from
			_, err := d.WriteAt(make([]byte, to-from), at)
			return err
		})
		if err != nil {
			return "", err
		}
	}
	if left, _, err := v.sdsGaps(runs, length); err != nil || len(left) > 0 {
		return "", fmt.Errorf("its list of descriptors: %d gap(s) did not take the zeros (%v)", len(left), err)
	}
	return fmt.Sprintf("zeroed %d bytes in %d gap(s), the first at 0x%x: %d entries, %d in the second copy", total, len(gaps), gaps[0].off, entries[0], entries[1]), nil
}
