package source

import (
	"errors"
	"fmt"
	"io"
	"math/bits"
)

// MarkJournal tells Windows from which number on it has to count the changes of an NTFS
// volume, whose journal a driver of Linux has emptied.
//
// Every file record and every index block of NTFS keeps the number of its last change.
// After a power cut Windows applies a change of its journal only to what has a lower
// number. In an empty journal it begins to count from the start: whatever was not changed
// since then has a higher number from before, and its first change is lost when the power
// goes before it is on the disk. On the lab (2026-12-26) a volume of a Server 2008 R2 came
// out of that with wrong names in its folders, by Windows' own recovery.
//
// chkdsk empties the journal too, and has a mark for it: the first pages of the journal
// begin with "CHKD" then and hold the highest number of the volume. Windows makes a new
// journal that goes on above it. (Tried on a Server 2008 R2 and a Server 2025, 2026-12-26.)
//
// The volume must not be in use. A journal that is not empty is left as it is.
func MarkJournal(d interface {
	io.ReaderAt
	io.WriterAt
	Sync() error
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
	runs, length, _, err := v.data(recLogFile, "", false)
	if err != nil {
		return "", fmt.Errorf("its journal: %v", err)
	}
	const page = 4096
	if length < 16*page || length > 1<<40 {
		return "", errors.New("its journal is too short to be one")
	}
	first := make([]byte, 2*page)
	if err := v.read(runs, 0, first); err != nil {
		return "", fmt.Errorf("its journal: %v", err)
	}
	for _, c := range first {
		if c != 0xFF {
			return "nothing to do: the journal is not empty", nil
		}
	}
	highest, err := v.highestChange()
	if err != nil {
		return "", err
	}
	if highest == 0 {
		return "nothing to do: nothing on the volume has a number yet", nil
	}
	// What changes an index block changes a file record with it, some numbers away: once
	// round the journal more is above both.
	highest += uint64(length) >> 3
	p := journalMark(highest, length)
	for at := int64(0); at < 2*page; at += v.cs {
		n := v.cs
		if n > 2*page-at {
			n = 2*page - at
		}
		b := append(append([]byte(nil), p...), p...)[at : at+n]
		lcn := int64(-1)
		for _, q := range runs {
			if vcn := at / v.cs; vcn >= q.VCN && vcn < q.VCN+q.N {
				lcn = q.LCN + vcn - q.VCN
			}
		}
		if lcn <= 0 || lcn >= v.clusters {
			return "", errors.New("its journal does not lie on the volume")
		}
		if _, err := d.WriteAt(b, lcn*v.cs); err != nil {
			return "", err
		}
	}
	if err := d.Sync(); err != nil {
		return "", err
	}
	return fmt.Sprintf("marked: Windows counts its changes on from %x", highest), nil
}

// highestChange is the highest number in the file table, 0 when no file record has one: no
// Windows has written to the volume yet.
func (v *rawNTFS) highestChange() (uint64, error) {
	runs, length, _, err := v.data(recMFT, "", false)
	if err != nil {
		return 0, fmt.Errorf("the file table: %v", err)
	}
	highest := uint64(0)
	b := make([]byte, 1<<20)
	for at := int64(0); at < length; at += int64(len(b)) {
		if int64(len(b)) > length-at {
			b = b[:(length-at)/v.rec*v.rec]
		}
		if len(b) == 0 {
			break
		}
		if err := v.read(runs, at, b); err != nil {
			return 0, fmt.Errorf("the file table: %v", err)
		}
		for r := b; int64(len(r)) >= v.rec; r = r[v.rec:] {
			if string(r[:4]) == "FILE" && unprotect(r[:v.rec], "FILE") == nil && le64u(r[8:]) > highest {
				highest = le64u(r[8:])
			}
		}
	}
	if highest > 1<<60 {
		return 0, fmt.Errorf("the numbers in the file table make no sense (%x)", highest)
	}
	return highest, nil
}

// journalMark is a first page of the journal as chkdsk leaves it.
func journalMark(highest uint64, length int64) []byte {
	p := make([]byte, 4096)
	copy(p, "CHKD")
	put16(p[4:], 30) // the update sequence, and how long it is
	put16(p[6:], 9)
	put64(p[8:], highest)
	put32(p[16:], 4096) // the length of its pages
	put32(p[20:], 4096)
	put16(p[24:], 48) // where the rest begins
	put16(p[26:], 1)  // version 1.1
	put16(p[28:], 1)
	r := p[48:]
	put64(r, highest)
	put16(r[8:], 1) // one client, which is free; none in use
	put16(r[10:], 0)
	put16(r[12:], jNoClient)
	put16(r[14:], 1)
	put32(r[16:], 64-bits.Len64(uint64(length))+3)
	put16(r[20:], 224)
	put16(r[22:], 64)
	put64(r[24:], uint64(length))
	put16(r[36:], 48) // the head of a record, and where the records of a page begin
	put16(r[38:], 64)
	put32(r[40:], int(uint32(highest)|1))
	put16(r[64+16:], jNoClient)
	put16(r[64+18:], jNoClient)
	if err := protect(p); err != nil {
		panic(err)
	}
	return p
}
