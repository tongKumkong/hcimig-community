// Package hive brings the registry files of a copied Windows ("hives":
// SYSTEM, SOFTWARE) to the state Windows itself would give them at its next
// start, and writes them safely.
//
// Windows does not write a change of its registry into the hive at once. It
// writes the changed pages into a log beside it (SYSTEM.LOG1, SYSTEM.LOG2; a
// single SYSTEM.LOG before Vista) and marks the hive: two numbers in its
// header differ. Before Windows 8.1 / Server 2012 R2 the hive follows at once,
// so the mark is there for a moment only. Since then the hive follows up to an
// hour later, and a running Windows practically always has a marked hive with
// changes that are only in its logs. A Windows that finds the mark at its
// start applies the logs. A copy made while Windows ran, without the help of
// its shadow copy writers, looks exactly like that.
//
// The library that edits the copied registry (hivex) does not know the logs
// and takes the mark away: Windows then ignores the logs for good, and what was
// changed in the last hour before the copy is gone without a word. So the logs
// are applied here first.
//
// The format of both kinds of log is not documented by Microsoft; it is
// described by M. Suhanov ("Windows registry file format specification") and in
// Project Zero's "The Windows Registry Adventure #5". What is not exactly as
// described there is not applied, and the caller is told.
package hive

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"sort"
	"strings"
)

const (
	headLen = 4096 // the header of a hive; its bins follow
	sector  = 512  // the header of a log, and the unit of both logs
	page    = 4096

	kindHive   = 0 // header, offset 28: what the file is
	kindLogOld = 1 // one set of pages (to Windows 8 / Server 2012)
	kindLogNew = 6 // a run of entries (Windows 8.1 / Server 2012 R2 and later)
)

// Log is a log file of a hive: its name, for the record, and its content.
type Log struct {
	Name string
	Data []byte
}

// State is how a hive stood in the copy.
type State int

const (
	// Clean: the hive is written out, its logs hold nothing for it.
	Clean State = iota
	// Applied: it was marked, and what its logs hold was put into it.
	Applied
	// Lost: it was marked and its logs could not be applied. The hive is whole
	// without them, but the last changes are missing.
	Lost
)

// Result says what Recover found and did.
type Result struct {
	State   State
	Entries int      // log entries applied
	Pages   int      // pages they brought
	Logs    []string // the logs they came from
	Why     string   // Lost: why the logs could not be applied
}

type head struct {
	seq1, seq2 uint32 // differ while the hive is marked
	stamp      uint64
	kind       uint32
	root       uint32
	size       int // of the bins
	cluster    uint32
	flags      uint32
}

func u32(b []byte, at int) uint32 { return binary.LittleEndian.Uint32(b[at:]) }
func u64(b []byte, at int) uint64 { return binary.LittleEndian.Uint64(b[at:]) }

func put32(b []byte, at int, v uint32) { binary.LittleEndian.PutUint32(b[at:], v) }

// checksum of a header: the first 508 bytes, word by word.
func checksum(b []byte) uint32 {
	var c uint32
	for i := 0; i < 508; i += 4 {
		c ^= u32(b, i)
	}
	switch c {
	case 0:
		return 1
	case 0xffffffff:
		return 0xfffffffe
	}
	return c
}

// readHead reads the first sector of a hive or of a log.
func readHead(b []byte) (h head, err error) {
	if len(b) < sector {
		return h, errors.New("it is too short")
	}
	if string(b[:4]) != "regf" {
		return h, errors.New("it does not begin as one")
	}
	if checksum(b) != u32(b, 508) {
		return h, errors.New("the checksum of its header is wrong")
	}
	if major, minor := u32(b, 20), u32(b, 24); major != 1 || minor < 3 || minor > 6 {
		return h, fmt.Errorf("its format has the unknown version %d.%d", major, minor)
	}
	if u32(b, 32) != 1 {
		return h, errors.New("its format is unknown")
	}
	n := u32(b, 40)
	if n == 0 || n%page != 0 || n > 1<<31-page {
		return h, fmt.Errorf("its header gives a size that cannot be (%d)", n)
	}
	return head{seq1: u32(b, 4), seq2: u32(b, 8), stamp: u64(b, 12), kind: u32(b, 28), root: u32(b, 36), size: int(n), cluster: u32(b, 44), flags: u32(b, 144)}, nil
}

func readHive(b []byte) (head, error) {
	h, err := readHead(b)
	if err != nil {
		return h, fmt.Errorf("this is not a registry file that can be read: %v", err)
	}
	if h.kind != kindHive {
		return h, fmt.Errorf("this is not a registry file but another kind (%d)", h.kind)
	}
	if len(b) < headLen+h.size {
		return h, fmt.Errorf("the registry file is cut short: %d bytes, its header says %d", len(b), headLen+h.size)
	}
	return h, nil
}

// Check says what is wrong with a hive's structure: its header, the chain of
// its bins, the cells in every bin, and that its root is a key. It does not
// walk the keys.
func Check(b []byte) error {
	h, err := readHive(b)
	if err != nil {
		return err
	}
	bins := b[headLen : headLen+h.size]
	rootSeen := false
	for off := 0; off < len(bins); {
		if string(bins[off:off+4]) != "hbin" {
			return fmt.Errorf("the registry file is damaged: no bin begins at %#x", headLen+off)
		}
		n := int(u32(bins, off+8))
		if int(u32(bins, off+4)) != off || n < page || n%page != 0 || n > len(bins)-off {
			return fmt.Errorf("the registry file is damaged: the bin at %#x has a wrong place or size", headLen+off)
		}
		for c := off + 32; c < off+n; {
			s := int(int32(u32(bins, c)))
			used := s < 0
			if used {
				s = -s
			}
			if s < 8 || s%4 != 0 || s > off+n-c {
				return fmt.Errorf("the registry file is damaged: the cell at %#x has a wrong size", headLen+c)
			}
			if c == int(h.root) {
				if !used || s < 80 || string(bins[c+4:c+6]) != "nk" {
					return errors.New("the registry file is damaged: its root is not a key")
				}
				rootSeen = true
			}
			c += s
		}
		off += n
	}
	if !rootSeen {
		return errors.New("the registry file is damaged: its root is not where the header says")
	}
	return nil
}

// Recover returns the hive b as Windows would have it at its next start: with
// what its logs hold for it, when it is marked as not written out. The logs
// are given in the order Windows looks at them. b itself is used for it: a
// registry file can be some hundred megabytes, and the boot image has little
// memory. An error says that b is no hive that is understood and whole: it
// must not be changed.
func Recover(b []byte, logs []Log) (out []byte, r Result, err error) {
	h, err := readHive(b)
	if err != nil {
		return nil, r, err
	}
	if h.seq1 == h.seq2 {
		return b, Result{State: Clean}, nil
	}
	list, r, err := choose(h, logs)
	if err == nil {
		var undo func()
		if out, undo = apply(b, list); Check(out) == nil {
			return out, r, nil
		}
		err = fmt.Errorf("with its log applied: %v", Check(out))
		undo()
	}
	if cerr := Check(b); cerr != nil {
		return nil, r, fmt.Errorf("the copy was made while Windows wrote this file, its log cannot be applied (%v), and without it: %v", err, cerr)
	}
	// Whole as it is. The mark goes, as the editing library would take it
	// away; the number is put past every one its logs hold, so that no old
	// entry can ever be taken for the next one of a new log.
	top := h.seq1
	for _, l := range logs {
		if lh, lerr := readHead(l.Data); lerr == nil && lh.seq1 > top {
			top = lh.seq1
		}
		for _, e := range entries(l.Data) {
			if e.seq > top {
				top = e.seq
			}
		}
	}
	seal(b, top+1)
	return b, Result{State: Lost, Why: err.Error()}, nil
}

// seal writes both numbers of the header, equal, and its checksum.
func seal(b []byte, seq uint32) {
	put32(b, 4, seq)
	put32(b, 8, seq)
	put32(b, 508, checksum(b))
}

// choose finds the entries that belong to a marked hive.
func choose(h head, logs []Log) ([]entry, Result, error) {
	var bad []string
	var old, runs []Log
	for _, l := range logs {
		if blank(l.Data) {
			continue // made at the setup and never written
		}
		lh, err := readHead(l.Data)
		switch {
		case err != nil:
			bad = append(bad, fmt.Sprintf("%s: %v", l.Name, err))
		case lh.seq1 != lh.seq2:
			bad = append(bad, l.Name+": it was being written itself")
		case lh.kind == kindLogNew:
			runs = append(runs, l)
		case lh.kind == kindLogOld:
			old = append(old, l)
		default:
			bad = append(bad, fmt.Sprintf("%s: a log of an unknown kind (%d)", l.Name, lh.kind))
		}
	}
	var list []entry
	var from []string
	var err error
	switch {
	// A log of the old kind beside one of the new kind is a leftover from
	// before an upgrade of Windows.
	case len(runs) > 0:
		list, from, err = chooseRuns(h, runs)
	case len(old) > 0:
		list, from, err = chooseOld(h, old)
	case len(bad) == 0:
		err = errors.New("it has no log")
	}
	if len(list) == 0 {
		if err != nil {
			bad = append([]string{err.Error()}, bad...)
		}
		return nil, Result{}, errors.New(strings.Join(bad, "; "))
	}
	r := Result{State: Applied, Entries: len(list), Logs: from}
	for _, e := range list {
		r.Pages += len(e.pages)
	}
	return list, r, nil
}

func blank(b []byte) bool {
	if len(b) > sector {
		b = b[:sector]
	}
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// entry is what one write of the registry changed.
type entry struct {
	seq   uint32 // the number the hive has with it, less one
	size  int    // of the bins, then
	flags uint32 // bit 0: transactions are pending
	pages []patch
}

type patch struct {
	at   int
	data []byte
}

// apply puts the entries into b and closes the hive. undo makes b what it was.
func apply(b []byte, list []entry) (out []byte, undo func()) {
	n, out := len(b), b
	was := []patch{{0, append([]byte(nil), b[:headLen]...)}}
	for _, e := range list {
		if grow := headLen + e.size - len(out); grow > 0 {
			out = append(out, make([]byte, grow)...)
		}
		for _, p := range e.pages {
			at := headLen + p.at
			if at < n {
				was = append(was, patch{at, append([]byte(nil), out[at:at+len(p.data)]...)})
			}
			copy(out[at:], p.data)
		}
		put32(out, 40, uint32(e.size))
		put32(out, 144, u32(out, 144)&^1|e.flags&1)
		seal(out, e.seq+1)
	}
	return out, func() {
		for i := len(was) - 1; i >= 0; i-- {
			copy(b[was[i].at:], was[i].data)
		}
	}
}

// entries reads a new log's entries up to the first that is not whole: the
// one Windows was writing, or what an earlier use of the file left behind it.
func entries(b []byte) (list []entry) {
	for off := sector; len(b)-off >= 40 && string(b[off:off+4]) == "HvLE"; {
		n := int(u32(b, off+4))
		if n < sector || n%sector != 0 || n > len(b)-off {
			return
		}
		e := b[off : off+n]
		if marvin32(e[40:]) != u64(e, 24) || marvin32(e[:32]) != u64(e, 32) {
			return
		}
		x := entry{seq: u32(e, 12), size: int(u32(e, 16)), flags: u32(e, 8)}
		refs := int(u32(e, 20))
		if x.size <= 0 || x.size%page != 0 || refs < 0 || refs > (n-40)/8 {
			return
		}
		at := 40 + 8*refs
		for i := 0; i < refs; i++ {
			to, size := int(u32(e, 40+8*i)), int(u32(e, 44+8*i))
			if size <= 0 || size%sector != 0 || to < 0 || to%sector != 0 || size > n-at || to > x.size-size {
				return
			}
			x.pages = append(x.pages, patch{to, e[at : at+size]})
			at += size
		}
		list = append(list, x)
		off += n
	}
	return
}

// chooseRuns: logs of the new kind. Windows writes on in one file, then in the
// other, and numbers the entries through. It begins a file anew only when what
// that file held is in the hive. So what the hive may lack is the unbroken run
// with the highest numbers, in one of the logs or going on from one to the
// other. What Windows was writing when the copy was made is not whole and is
// left out, as at its own start.
//
// The hive's second number does not say where that run begins, only that it
// begins no earlier (Suhanov: "not less than"): Windows writes the hive out
// without moving the number. On a Server 2025 it stood at 390 for hours while
// the logs held 414 to 426, and Windows loaded that. Until 2026-12-25 a run had
// to begin exactly there, and the last minutes before the copy were left out.
func chooseRuns(h head, logs []Log) (all []entry, from []string, err error) {
	type run struct {
		list []entry
		name string
	}
	var runs []run
	var why []string
	for _, l := range logs {
		lh, _ := readHead(l.Data)
		list := entries(l.Data)
		switch {
		case len(list) == 0 || list[0].seq != lh.seq1: // its header names the entry it begins with
			why = append(why, l.Name+" holds no whole entry of its own")
			continue
		case list[0].seq < h.seq2:
			why = append(why, l.Name+" is older than the file")
			continue
		}
		n := 1
		for n < len(list) && list[n].seq == list[n-1].seq+1 {
			n++
		}
		runs = append(runs, run{list[:n], l.Name})
	}
	sort.SliceStable(runs, func(i, k int) bool { return runs[i].list[0].seq > runs[k].list[0].seq })
	for _, r := range runs {
		if len(all) > 0 && r.list[len(r.list)-1].seq+1 != all[0].seq {
			break // long in the hive: the log after it is not there any more
		}
		all = append(append([]entry(nil), r.list...), all...)
		from = append([]string{r.name}, from...)
	}
	if len(all) == 0 {
		return nil, nil, errors.New(strings.Join(why, ", "))
	}
	return all, from, nil
}

// chooseOld: a log of the old kind holds every page of the one write that was
// under way: a map with one bit for each 512 bytes of the bins, then those
// pieces. It belongs to the hive when both carry the same time, and the number
// of that write. The first that does is taken, as Windows' loader takes it.
func chooseOld(h head, logs []Log) ([]entry, []string, error) {
	why := "none of its logs belongs to it"
	for _, l := range logs {
		lh, _ := readHead(l.Data)
		// Vista and later write the log with the number the hive then gets,
		// earlier ones with the one before.
		if lh.stamp != h.stamp || lh.seq1 != h.seq1 && lh.seq1 != h.seq1-1 {
			continue
		}
		if h.seq1 != h.seq2+1 || lh.size != h.size || lh.cluster != 1 || len(l.Data) < sector+4 || string(l.Data[sector:sector+4]) != "DIRT" {
			why = l.Name + " is not as expected"
			continue
		}
		e := entry{seq: h.seq2, size: h.size, flags: h.flags}
		n := h.size / sector
		at, cut := (sector+4+n/8+sector-1)/sector*sector, false
		for i := 0; i < n && !cut; i++ {
			if cut = sector+4+i/8 >= len(l.Data); cut || l.Data[sector+4+i/8]&(1<<(i%8)) == 0 {
				continue
			}
			if cut = at+sector > len(l.Data); !cut {
				e.pages = append(e.pages, patch{i * sector, l.Data[at : at+sector]})
				at += sector
			}
		}
		if cut || len(e.pages) == 0 {
			why = l.Name + " is cut short"
			continue
		}
		return []entry{e}, []string{l.Name}, nil
	}
	return nil, nil, errors.New(why)
}

// marvin32 is the hash of a new log's entries, with Windows' fixed key. What is
// hashed is always a multiple of 4 bytes long.
func marvin32(b []byte) uint64 {
	lo, hi := uint32(0x7A4E55C5), uint32(0x82EF4D88)
	mix := func(w uint32) {
		lo += w
		hi ^= lo
		lo = bits.RotateLeft32(lo, 20)
		lo += hi
		hi = bits.RotateLeft32(hi, 9)
		hi ^= lo
		lo = bits.RotateLeft32(lo, 27)
		lo += hi
		hi = bits.RotateLeft32(hi, 19)
	}
	for ; len(b) >= 4; b = b[4:] {
		mix(u32(b, 0))
	}
	mix(0x80)
	mix(0)
	return uint64(hi)<<32 | uint64(lo)
}
