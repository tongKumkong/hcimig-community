package source

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
)

// NTFS writes what it is about to change in its own structures (file records, folder
// indexes, the map of what is in use) into a journal first, $LogFile, and the places
// themselves some seconds later. A volume that Windows has not closed is therefore whole
// only together with its journal: a copy of a running machine that was made without a
// shadow copy, a machine whose power was cut. Windows applies the journal when it opens
// the volume. The adaptation (finalize.sh) opens the volume with Windows on it before
// Windows does, so it has to do the same.
//
// The programs that Linux has for it do not do it right (lab, 2026-12-26, volumes of a
// Windows Server 2025 caught at work, chkdsk as the judge): the kernel's ntfs3 loses its
// way in the journal, leaves the volume half changed and then refuses it, and dozens of
// names cannot be read any more. ntfsrecover of ntfs-3g writes the length of a file and
// how much of it was written the wrong way round.
//
// ApplyJournal does what Windows does, in the three steps that every such journal has:
//
//  1. from the last checkpoint on it learns which parts of which structures were not on
//     the disk yet, and which transactions had not ended;
//  2. it applies every change that such a part lacks, in their order. A file record and an
//     index block say themselves up to which change they are (their LSN);
//  3. it takes back what the transactions did that had not ended.
//
// All of it is worked out in memory. It is written only when every record was understood
// and every structure that changed holds together afterwards; then the journal is emptied,
// as ntfs-3g and ntfs3 do it. In any other case nothing is written, and the error says why.

// A change of the journal: what is done (redo), and what takes it back (undo).
const (
	jNoop          = 0x00
	jCompensation  = 0x01 // in the place of undo: this record itself takes something back
	jInitRecord    = 0x02
	jFreeRecord    = 0x03
	jEndRecord     = 0x04
	jAddAttr       = 0x05
	jDelAttr       = 0x06
	jValue         = 0x07
	jContent       = 0x08 // of a stream that lies outside the file record
	jRuns          = 0x09
	jClustersFreed = 0x0A
	jSizes         = 0x0B
	jRootAdd       = 0x0C
	jRootDel       = 0x0D
	jBlockAdd      = 0x0E
	jBlockDel      = 0x0F
	jBlockEnd      = 0x10
	jRootVCN       = 0x11
	jBlockVCN      = 0x12
	jRootName      = 0x13
	jBlockName     = 0x14
	jSetBits       = 0x15
	jClearBits     = 0x16
	jHotFix        = 0x17
	jEndTop        = 0x18
	jPrepare       = 0x19
	jCommit        = 0x1A
	jForget        = 0x1B
	jOpenAttr      = 0x1C
	jTables        = 0x1D // to 0x20: the tables of a checkpoint
	jTablesEnd     = 0x20
	jRootData      = 0x21
	jBlockData     = 0x22
	jZeroEnd       = 0x25
)

const (
	jInUse      = 0xFFFFFFFF // the first word of an entry of a table that is in use
	jNoClient   = 0xFFFF
	jMostRecord = 32 << 20 // no record is longer; a table of a checkpoint may be long
)

func le64u(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

func put16(b []byte, n int)    { binary.LittleEndian.PutUint16(b, uint16(n)) }
func put32(b []byte, n int)    { binary.LittleEndian.PutUint32(b, uint32(n)) }
func put64(b []byte, n uint64) { binary.LittleEndian.PutUint64(b, n) }

// ntfsLog reads the journal. Its first two pages say where to begin. Then come copies of
// the pages that were last being filled, then the pages themselves, used round and round.
// An LSN is the place of a record and how many times the journal had been filled before.
type ntfsLog struct {
	v            *rawNTFS
	runs         []lcnRun
	major, minor int
	page, first  int64 // the length of a page, the first of the pages used round and round
	size         int64 // where they end
	data, head   int   // where the records of a page begin, and the length of a record's head
	placeBits    uint
	restart      uint64           // the record of the last checkpoint
	tails        map[int64][]byte // the last pages, by the place they belong to
	pages        map[int64][]byte
}

// logPage is a page of the journal without its protection, nil when it is none.
func (l *ntfsLog) logPage(off int64, magic string) []byte {
	b := make([]byte, l.page)
	if l.v.read(l.runs, off, b) != nil || unprotect(b, magic) != nil {
		return nil
	}
	return b
}

// openLog reads the start of the journal. closed: nothing is left in it to do.
func (v *rawNTFS) openLog() (l *ntfsLog, closed bool, err error) {
	runs, length, _, err := v.data(recLogFile, "", false)
	if err != nil {
		return nil, false, fmt.Errorf("its journal: %v", err)
	}
	l = &ntfsLog{v: v, runs: runs, page: 4096, tails: map[int64][]byte{}, pages: map[int64][]byte{}}
	start := make([]byte, 2*l.page)
	if length < 64*l.page {
		return nil, false, errors.New("its journal is too short to be one")
	}
	if err := v.read(runs, 0, start); err != nil {
		return nil, false, fmt.Errorf("its journal: %v", err)
	}
	empty := true
	for _, c := range start {
		empty = empty && c == 0xFF
	}
	if empty {
		return l, true, nil
	}
	if string(start[:4]) == "CHKD" || string(start[l.page:l.page+4]) == "CHKD" {
		return l, true, nil // chkdsk was here after the last change
	}
	// Both of the first pages may be right. The later one counts.
	var p []byte
	for at := int64(0); at < 2; at++ {
		b := start[at*l.page : (at+1)*l.page]
		if unprotect(b, "RSTR") != nil {
			continue
		}
		if ra := le16(b[24:]); ra < 30 || ra+48 > len(b) || p != nil && le64u(b[ra:]) <= le64u(p[le16(p[24:]):]) {
			continue
		}
		p = b
	}
	if p == nil {
		return nil, false, errors.New("its journal does not say where it begins")
	}
	l.minor, l.major = le16(p[26:]), le16(p[28:])
	if int64(le32b(p[16:])) != l.page || int64(le32b(p[20:])) != l.page {
		return nil, false, fmt.Errorf("its journal has pages of %d and %d bytes: not known here", le32b(p[16:]), le32b(p[20:]))
	}
	switch {
	case l.major == 1 && l.minor <= 1:
		l.first = 4 * l.page
	case l.major == 2 && l.minor == 0:
		l.first = 34 * l.page
	default:
		return nil, false, fmt.Errorf("its journal has version %d.%d: not known here", l.major, l.minor)
	}
	ra := p[le16(p[24:]):]
	used, flags, seqBits, clients := le16(ra[12:]), le16(ra[14:]), le32b(ra[16:]), le16(ra[22:])
	l.size, l.head, l.data = leInt64(ra[24:]), le16(ra[36:]), le16(ra[38:])
	if used == jNoClient || flags&2 != 0 {
		return l, true, nil
	}
	c := clients + used*160
	if seqBits < 4 || seqBits > 60 || l.size > length || l.size < l.first+2*l.page || l.size%l.page != 0 || l.head != 48 || l.data < 48 || l.data > 256 || l.data%8 != 0 || c+160 > len(ra) ||
		le32b(ra[c+28:]) != 8 || string(ra[c+32:c+40]) != "N\x00T\x00F\x00S\x00" {
		return nil, false, errors.New("the start of its journal makes no sense")
	}
	l.placeBits = uint(64 - seqBits)
	l.restart = le64u(ra[c+8:])
	// The pages that were last being filled. In version 1 the copy says its place where
	// the page itself has its last LSN; the last record that ends in it is that then.
	for at := 2 * l.page; at < l.first; at += l.page {
		b := l.logPage(at, "RCRD")
		if b == nil {
			continue
		}
		home := int64(le32b(b[60:]))
		if l.major == 1 {
			home = leInt64(b[8:])
			copy(b[8:16], b[32:40])
		}
		if home < l.first || home >= l.size || home%l.page != 0 {
			continue
		}
		if laterPage(b, l.tails[home]) {
			l.tails[home] = b
		}
	}
	return l, false, nil
}

// laterPage: page a was filled further than b. (The last record that ends in it, then the
// last one that begins in it.)
func laterPage(a, b []byte) bool {
	if a == nil || b == nil {
		return a != nil
	}
	ae, be := le64u(a[32:]), le64u(b[32:])
	return ae > be || ae == be && le64u(a[8:]) > le64u(b[8:])
}

func (l *ntfsLog) at(off int64) []byte {
	p, ok := l.pages[off]
	if !ok {
		if p = l.logPage(off, "RCRD"); laterPage(l.tails[off], p) {
			p = l.tails[off]
		}
		if len(l.pages) > 8192 {
			l.pages = map[int64][]byte{}
		}
		l.pages[off] = p
	}
	return p
}

func (l *ntfsLog) lsn(off int64, round uint64) uint64 {
	return round<<l.placeBits | uint64(off)>>3
}

// logRecord is one record of the journal.
type logRecord struct {
	lsn, undoNext uint64
	kind, tx      uint32
	flags         int
	b             []byte // what NTFS wrote
	end           int64  // where the next one may begin
	round         uint64 // of that place
}

var errNoLogRecord = errors.New("no record of the journal lies there")

func (l *ntfsLog) record(lsn uint64) (*logRecord, error) {
	round, off := lsn>>l.placeBits, int64(lsn&(1<<l.placeBits-1))<<3
	page := off &^ (l.page - 1)
	in := int(off - page)
	if page < l.first || page >= l.size || in < l.data || in+l.head > int(l.page) {
		return nil, errNoLogRecord
	}
	p := l.at(page)
	if p == nil || le64u(p[in:]) != lsn || le64u(p[8:]) < lsn {
		return nil, errNoLogRecord
	}
	h := p[in : in+l.head]
	r := &logRecord{lsn: lsn, undoNext: le64u(h[16:]), kind: le32b(h[32:]), tx: le32b(h[36:]), flags: le16(h[40:])}
	left := int64(le32b(h[24:]))
	if left > jMostRecord || left > l.size-l.first {
		return nil, errNoLogRecord
	}
	r.b = make([]byte, 0, left)
	in += l.head
	for {
		n := l.page - int64(in)
		if n > left {
			n = left
		}
		r.b = append(r.b, p[in:in+int(n)]...)
		in, left = in+int(n), left-n
		if left == 0 {
			break
		}
		// It goes on in the next page. One that was not written after this record
		// began still holds something older: then the record was never whole.
		if page += l.page; page >= l.size {
			page, round = l.first, round+1
		}
		if p, in = l.at(page), l.data; p == nil || le64u(p[8:]) < lsn {
			return nil, errNoLogRecord
		}
	}
	if le64u(p[32:]) < lsn {
		return nil, errNoLogRecord
	}
	r.end, r.round = page+int64(in+7)&^7, round
	return r, nil
}

// next is the record after r, nil when r was the last.
func (l *ntfsLog) next(r *logRecord) *logRecord {
	page, round := r.end&^(l.page-1), r.round
	if r.end&(l.page-1) == 0 { // it filled its page
		page -= l.page
	} else if n, err := l.record(l.lsn(r.end, round)); err == nil {
		return n
	}
	if page += l.page; page >= l.size {
		page, round = l.first, round+1
	}
	n, err := l.record(l.lsn(page+int64(l.data), round))
	if err != nil {
		return nil
	}
	return n
}

// change is what a record says about one structure.
type change struct {
	redo, undo             int
	redoData, undoData     []byte
	redoLen, undoLen       int
	attr                   int // which stream: its place in the table of open ones
	record, attrOff, inner int // where in the clusters: the structure, its part, and what lies in that
	vcn                    int64
	lcns                   []int64
}

// change reads what NTFS wrote. A record can leave out what it would bring; a flag in its
// head says so then. Newer Windows does that where it is zeros: a value that grows, the
// rest of a file record, that of a page of the change journal.
func (r *logRecord) change() (*change, error) {
	b := r.b
	if len(b) < 32 {
		return nil, errors.New("a record of its journal is too short")
	}
	c := &change{redo: le16(b), undo: le16(b[2:]), redoLen: le16(b[6:]), undoLen: le16(b[10:]), attr: le16(b[12:]),
		inner: le16(b[20:]) * ntfsStride, record: le16(b[16:]), attrOff: le16(b[18:]), vcn: leInt64(b[24:])}
	n := le16(b[14:])
	if 32+8*n > len(b) {
		return nil, errors.New("a record of its journal is too short for its places")
	}
	for i := 0; i < n; i++ {
		c.lcns = append(c.lcns, leInt64(b[32+8*i:]))
	}
	cut := func(op, off, n int, leftOut bool) ([]byte, error) {
		switch {
		case n == 0 || !changesPlace(op) && op != jOpenAttr && op != jClustersFreed:
			return nil, nil
		case leftOut && (op == jValue || op == jZeroEnd || op == jContent):
			return make([]byte, n), nil
		case off < 32 || off+n > len(b) || leftOut:
			return nil, fmt.Errorf("a record of its journal says more than it holds (0x%x/0x%x: %d bytes from %d on, of %d)", c.redo, c.undo, n, off, len(b))
		}
		return b[off : off+n], nil
	}
	var err error
	if c.redoData, err = cut(c.redo, le16(b[4:]), c.redoLen, r.flags&2 != 0); err == nil {
		c.undoData, err = cut(c.undo, le16(b[8:]), c.undoLen, r.flags&4 != 0)
	}
	return c, err
}

// changes a structure on the volume (the others end a transaction or open a stream).
func changesPlace(op int) bool {
	return op >= jInitRecord && op <= jClearBits && op != jClustersFreed || op == jRootData || op == jBlockData || op == 0x23 || op == 0x24 || op == jZeroEnd
}

type (
	openStream struct {
		typ   uint32
		block int // the length of an index block
	}
	dirtyKey struct {
		attr int
		vcn  int64
	}
	dirtyCluster struct {
		lcn    int64
		oldest uint64
	}
	openTx struct {
		state    int
		undoNext uint64
	}
)

const (
	txActive    = 1
	txPrepared  = 2
	txCommitted = 3
)

// journal is one run over the journal of a volume.
type journal struct {
	*ntfsLog
	v        *rawNTFS
	old      bool // the tables of the checkpoint are those of Windows before 8
	streams  map[int]openStream
	dirty    map[dirtyKey]*dirtyCluster
	txs      map[uint32]*openTx
	clusters map[int64][]byte // as they will be
	changed  map[int64]bool
	touched  map[[2]int64]touchedAt

	second                   []placed // the second copy of the first file records, as it will be
	last                     uint64   // the last change in the journal
	records, applied, undone int
	seen                     func(op int, back bool, lcn, off int64) // for the tests: a change that was made
}

type touchedAt struct {
	magic string
	lcns  []int64
	off   int
	n     int
}

// table calls do for every entry of a checkpoint's table that is in use.
func (j *journal) table(lsn uint64, what string, least int, do func(at int, e []byte)) error {
	r, err := j.record(lsn)
	if err != nil {
		return fmt.Errorf("the checkpoint of its journal: %s: %v", what, err)
	}
	c, err := r.change()
	if err != nil {
		return err
	}
	if len(r.b) < 32 || le16(r.b[4:]) > len(r.b) {
		return errors.New("the checkpoint of its journal makes no sense")
	}
	// The length in the record has 16 bits only: the table says itself how long it is.
	t := r.b[le16(r.b[4:]):]
	if c.redo < jTables || c.redo > jTablesEnd || len(t) < 24 {
		return fmt.Errorf("the checkpoint of its journal: no table (%s)", what)
	}
	size, n := le16(t), le16(t[2:])
	if size < least || 24+size*n > len(t) {
		return fmt.Errorf("the checkpoint of its journal: the table (%s) makes no sense", what)
	}
	for i := 0; i < n; i++ {
		if at := 24 + i*size; le32b(t[at:]) == jInUse {
			do(at, t[at:at+size])
		}
	}
	return nil
}

func (j *journal) stream(e []byte) openStream {
	if j.old {
		return openStream{typ: le32b(e[28:]), block: int(le32b(e[40:]))}
	}
	return openStream{typ: le32b(e[8:]), block: int(le32b(e[4:]))}
}

func (j *journal) streamLen() int {
	if j.old {
		return 44
	}
	return 40
}

// analyse is step 1. from: where step 2 begins.
func (j *journal) analyse() (from uint64, err error) {
	j.streams, j.dirty, j.txs = map[int]openStream{}, map[dirtyKey]*dirtyCluster{}, map[uint32]*openTx{}
	if j.restart == 0 {
		return 0, nil // no checkpoint yet: nothing was changed
	}
	r, err := j.record(j.restart)
	if err != nil {
		return 0, fmt.Errorf("the last checkpoint of its journal: %v", err)
	}
	if r.kind != 2 || len(r.b) < 64 {
		return 0, errors.New("the last checkpoint of its journal is none")
	}
	if le32b(r.b) > 1 {
		return 0, fmt.Errorf("the checkpoints of its journal have version %d.%d: not known here", le32b(r.b), le32b(r.b[4:]))
	}
	j.old = le32b(r.b) == 0
	start := le64u(r.b[8:])
	if start == 0 {
		start = j.restart
	}
	if le32b(r.b[48:]) != 0 {
		err = j.table(le64u(r.b[16:]), "open streams", j.streamLen(), func(at int, e []byte) { j.streams[at] = j.stream(e) })
	}
	if err == nil && le32b(r.b[56:]) != 0 {
		least, vcn, places := 32, 16, 32
		if j.old {
			least, vcn, places = 36, 20, 36
		}
		err = j.table(le64u(r.b[32:]), "what was not on the disk", least, func(_ int, e []byte) {
			for i := 0; i < int(le32b(e[12:])) && places+8*i+8 <= len(e); i++ {
				k := dirtyKey{int(le32b(e[4:])), leInt64(e[vcn:]) + int64(i)}
				d := &dirtyCluster{lcn: leInt64(e[places+8*i:]), oldest: le64u(e[vcn+8:])}
				if was := j.dirty[k]; was != nil && was.oldest < d.oldest { // (a cluster longer than a page of memory has several)
					d.oldest = was.oldest
				}
				j.dirty[k] = d
			}
		})
	}
	if err == nil && le32b(r.b[60:]) != 0 {
		err = j.table(le64u(r.b[40:]), "open transactions", 40, func(at int, e []byte) {
			j.txs[uint32(at)] = &openTx{state: int(e[4]), undoNext: le64u(e[24:])}
			if first := le64u(e[8:]); first != 0 && (from == 0 || first < from) {
				from = first
			}
		})
	}
	if err != nil {
		return 0, err
	}
	if r, err = j.record(start); err != nil {
		return 0, fmt.Errorf("the start of the last checkpoint of its journal: %v", err)
	}
	if r = j.next(r); r != nil && (from == 0 || r.lsn < from) {
		from = r.lsn
	}
	for j.last = j.restart; r != nil; r = j.next(r) {
		if r.lsn > j.last {
			j.last = r.lsn
		}
		if r.kind != 1 {
			continue
		}
		c, err := r.change()
		if err != nil {
			return 0, err
		}
		if c.redo >= jTables && c.redo <= jTablesEnd {
			continue
		}
		tx := j.txs[r.tx]
		if tx == nil {
			tx = &openTx{state: txActive}
			j.txs[r.tx] = tx
		}
		tx.undoNext = r.lsn
		if c.undo == jCompensation {
			tx.undoNext = r.undoNext
		}
		switch {
		case c.redo == jEndTop:
			tx.undoNext = r.undoNext
		case c.redo == jPrepare:
			tx.state = txPrepared
		case c.redo == jCommit:
			tx.state = txCommitted
		case c.redo == jForget:
			delete(j.txs, r.tx)
		case c.redo == jClustersFreed:
			// What these clusters held is gone, and they may hold something of a
			// file by now that no journal knows.
			for b := c.redoData; len(b) >= 16; b = b[16:] {
				lcn, n := leInt64(b), leInt64(b[8:])
				for _, d := range j.dirty {
					if d.lcn >= lcn && d.lcn-lcn < n {
						d.lcn = 0
					}
				}
			}
		case c.redo == jOpenAttr:
			if len(c.redoData) < j.streamLen() {
				return 0, errors.New("a record of its journal opens a stream without saying which")
			}
			j.streams[c.attr] = j.stream(c.redoData)
		case c.redo == jHotFix:
			if d := j.dirty[dirtyKey{c.attr, c.vcn}]; d != nil && d.lcn != 0 && len(c.lcns) > 0 {
				d.lcn = c.lcns[0]
			}
		case changesPlace(c.redo):
			for i, lcn := range c.lcns {
				k := dirtyKey{c.attr, c.vcn + int64(i)}
				if d := j.dirty[k]; d != nil {
					d.lcn = lcn
				} else {
					j.dirty[k] = &dirtyCluster{lcn: lcn, oldest: r.lsn}
				}
			}
		}
	}
	for _, d := range j.dirty {
		if d.oldest != 0 && (from == 0 || d.oldest < from) {
			from = d.oldest
		}
	}
	return from, nil
}

// redo is step 2.
func (j *journal) redo(from uint64) error {
	if from == 0 || len(j.dirty) == 0 {
		return nil
	}
	r, err := j.record(from)
	if err != nil {
		return fmt.Errorf("the oldest change that was not on the disk is not in its journal any more (%v)", err)
	}
	for ; r != nil; r = j.next(r) {
		if r.kind != 1 {
			continue
		}
		c, err := r.change()
		if err != nil {
			return err
		}
		if c.redo == jOpenAttr && len(c.redoData) >= j.streamLen() {
			j.streams[c.attr] = j.stream(c.redoData)
		}
		if len(c.lcns) == 0 || !changesPlace(c.redo) {
			continue
		}
		j.records++
		alive := make([]bool, len(c.lcns))
		some := false
		for i, lcn := range c.lcns {
			d := j.dirty[dirtyKey{c.attr, c.vcn + int64(i)}]
			alive[i] = lcn != 0 && d != nil && d.lcn == lcn && r.lsn >= d.oldest
			some = some || alive[i]
		}
		if !some {
			continue
		}
		did, err := j.do(c, c.redo, c.redoData, r.lsn, alive)
		if err != nil {
			return fmt.Errorf("change %x of its journal (0x%x): %v", r.lsn, c.redo, err)
		}
		if did {
			j.applied++
		}
	}
	return nil
}

// takeBack is step 3: the last change first, over all transactions that had not ended.
func (j *journal) takeBack() error {
	for {
		var tx *openTx
		for _, t := range j.txs {
			if t.state == txActive && t.undoNext != 0 && (tx == nil || t.undoNext > tx.undoNext) {
				tx = t
			}
		}
		if tx == nil {
			return nil
		}
		r, err := j.record(tx.undoNext)
		if err != nil {
			return fmt.Errorf("a transaction that had not ended: %v", err)
		}
		if r.undoNext >= r.lsn {
			return errors.New("a transaction that had not ended goes round in a circle")
		}
		tx.undoNext = r.undoNext
		c, err := r.change()
		if err != nil {
			return err
		}
		if len(c.lcns) == 0 || !changesPlace(c.undo) {
			continue
		}
		alive := make([]bool, len(c.lcns))
		some := false
		for i := range c.lcns {
			if d := j.dirty[dirtyKey{c.attr, c.vcn + int64(i)}]; d != nil {
				c.lcns[i] = d.lcn
			}
			alive[i] = c.lcns[i] != 0
			some = some || alive[i]
		}
		if !some {
			continue
		}
		if _, err := j.do(c, c.undo, c.undoData, 0, alive); err != nil {
			return fmt.Errorf("taking back change %x of its journal (0x%x): %v", r.lsn, c.undo, err)
		}
		j.undone++
	}
}

func (j *journal) cluster(lcn int64) ([]byte, error) {
	b := j.clusters[lcn]
	if b == nil {
		if lcn < 0 || lcn >= j.v.clusters {
			return nil, errors.New("it lies outside the volume")
		}
		var err error
		if b, err = j.v.Clusters(lcn, 1); err != nil {
			return nil, err
		}
		j.clusters[lcn] = b
	}
	return b, nil
}

// take is n bytes from off on in these clusters, give puts them back.
func (j *journal) take(lcns []int64, off, n int) ([]byte, error) {
	out, cs := make([]byte, 0, n), int(j.v.cs)
	for len(out) < n {
		i := off / cs
		if i >= len(lcns) {
			return nil, errors.New("it is longer than its place")
		}
		b, err := j.cluster(lcns[i])
		if err != nil {
			return nil, err
		}
		part := b[off%cs:]
		if len(part) > n-len(out) {
			part = part[:n-len(out)]
		}
		out, off = append(out, part...), off+len(part)
	}
	return out, nil
}

func (j *journal) give(lcns []int64, off int, p []byte) {
	for cs := int(j.v.cs); len(p) > 0; {
		lcn := lcns[off/cs]
		n := copy(j.clusters[lcn][off%cs:], p)
		off, p = off+n, p[n:]
		j.changed[lcn] = true
	}
}

// protect puts the update sequence into a structure, with its next number.
func protect(b []byte) error {
	off, n := le16(b[4:]), le16(b[6:])
	if n != 1+len(b)/ntfsStride || off < 30 || off+2*n > ntfsStride-2 {
		return errors.New("its update sequence does not fit it")
	}
	num := le16(b[off:]) + 1
	if num >= 0xFFFF {
		num = 1
	}
	put16(b[off:], num)
	for k := 1; k < n; k++ {
		end := k*ntfsStride - 2
		copy(b[off+2*k:off+2*k+2], b[end:end+2])
		put16(b[end:], num)
	}
	return nil
}

var errOddPlace = errors.New("what it changes is not there")

// do makes one change, forward (lsn: its number) or back (0). did: it was still missing.
func (j *journal) do(c *change, op int, data []byte, lsn uint64, alive []bool) (did bool, err error) {
	if op == 0x23 || op == 0x24 {
		return false, errors.New("a kind of change that is not known here")
	}
	first := c.inner / int(j.v.cs)
	if first >= len(alive) {
		return false, errors.New("its place is not named")
	}
	magic, n := "", 0
	switch {
	case op == jSetBits || op == jClearBits || op == jContent && !alive[first]:
	case !alive[first]:
		return false, nil
	case op == jContent:
		if n, err = j.indexBlock(c, op, data); n > 0 {
			magic = "INDX"
		}
	case op >= jBlockAdd && op <= jBlockEnd || op == jBlockVCN || op == jBlockName || op == jBlockData:
		magic = "INDX"
		n, err = j.indexBlock(c, op, data)
	default:
		magic, n = "FILE", int(j.v.rec)
	}
	if err != nil {
		return false, err
	}
	if magic == "" {
		if did, err = j.plain(c, op, data, alive); did && j.seen != nil {
			j.seen(op, lsn == 0, -1, 0)
		}
		return did, err
	}
	if n < 512 || n > 64<<10 || n%ntfsStride != 0 {
		return false, fmt.Errorf("a structure of %d bytes", n)
	}
	for i := first; i <= (c.inner+n-1)/int(j.v.cs); i++ {
		if i >= len(alive) {
			return false, errors.New("it is longer than its place")
		}
		if !alive[i] {
			return false, nil
		}
	}
	b, err := j.take(c.lcns, c.inner, n)
	if err != nil {
		return false, err
	}
	// Whole makes the structure: what lay there before does not matter, but one that
	// is further already stays.
	whole := op == jInitRecord && c.record == 0 || op == jContent && c.record == 0 && len(data) >= 48 && string(data[:4]) == magic
	if err := unprotect(b, magic); err != nil {
		if !whole {
			if allZeros(b) {
				return false, errOddPlace
			}
			return false, err
		}
		b = make([]byte, n)
	} else if has := le64u(b[8:]); lsn != 0 && has >= lsn && j.knows(has, c.lcns[first], c.inner%int(j.v.cs)) {
		return false, nil
	}
	if magic == "FILE" {
		err = changeRecord(b, c, op, data)
	} else {
		err = changeBlock(b, c, op, data)
	}
	if err != nil {
		return false, err
	}
	if string(b[:4]) != magic {
		return false, errOddPlace
	}
	// (Windows does not note these two there: done twice they do no harm.)
	if lsn != 0 && op != jRootName && op != jBlockName && op != jRootData && op != jBlockData {
		put64(b[8:], lsn)
	}
	if err := protect(b); err != nil {
		return false, err
	}
	j.give(c.lcns, c.inner, b)
	at := [2]int64{c.lcns[first], int64(c.inner % int(j.v.cs))}
	j.touched[at] = touchedAt{magic, append([]int64(nil), c.lcns...), c.inner, n}
	if j.seen != nil {
		j.seen(op, lsn == 0, at[0], at[1])
	}
	return true, nil
}

// knows: change lsn stands in this journal, and it is one of the structure that lies there.
//
// A journal that was emptied (Linux does it whenever it has written to the volume) numbers
// its changes from the start again, and what was not changed since keeps the number that it
// has from before. Such a number is higher and says nothing: everything in this journal
// came later. Windows itself compares the numbers only. On the lab a volume of a Server
// 2008 R2 that was caught in the first seconds of a new journal had wrong names in its
// folders after that.
func (j *journal) knows(lsn uint64, lcn int64, in int) bool {
	r, err := j.record(lsn)
	if err != nil || r.kind != 1 {
		return false
	}
	c, err := r.change()
	if err != nil || c.inner/int(j.v.cs) >= len(c.lcns) {
		return false
	}
	return c.lcns[c.inner/int(j.v.cs)] == lcn && c.inner%int(j.v.cs) == in
}

// indexBlock is how long the index block is that this change is about, 0 when it is about
// something else. The stream should say it. But behind a checkpoint a change can come
// before the record that names its stream (Windows itself leaves such a change out then: on
// the lab files that had been written were empty for that): then the block says it, the
// one that data brings or the one on the disk.
func (j *journal) indexBlock(c *change, op int, data []byte) (int, error) {
	s, known := j.streams[c.attr]
	switch {
	case known && s.typ == attrIndexAlloc:
		return s.block, nil
	case op == jContent && c.record == 0 && len(data) >= 48 && string(data[:4]) == "INDX":
		return 24 + int(le32b(data[32:])), nil
	case op == jContent && known:
		return 0, nil
	}
	b, err := j.take(c.lcns, c.inner, 8)
	if err != nil || string(b[:4]) != "INDX" {
		return 0, err
	}
	return (le16(b[6:]) - 1) * ntfsStride, nil
}

// plain changes a stream without a structure of its own: the map of the clusters, the
// list of descriptors.
func (j *journal) plain(c *change, op int, data []byte, alive []bool) (bool, error) {
	at := c.inner + c.record
	cs := int(j.v.cs)
	if op == jContent {
		for i := 0; i < len(data); {
			k := (at + i) / cs
			n := cs - (at+i)%cs
			if n > len(data)-i {
				n = len(data) - i
			}
			if k >= len(alive) {
				return false, errors.New("it is longer than its place")
			}
			if alive[k] {
				if _, err := j.cluster(c.lcns[k]); err != nil {
					return false, err
				}
				j.give(c.lcns, at+i, data[i:i+n])
			}
			i += n
		}
		return true, nil
	}
	if len(data) < 8 {
		return false, errors.New("it does not say which bits")
	}
	first, n := int64(le32b(data)), int64(le32b(data[4:]))
	if n > 8*int64(len(alive)*cs) {
		return false, errors.New("it is longer than its place")
	}
	for bit := first; bit < first+n; bit++ {
		off := at + int(bit/8)
		k := off / cs
		if k >= len(alive) {
			return false, errors.New("it is longer than its place")
		}
		if !alive[k] {
			continue
		}
		b, err := j.cluster(c.lcns[k])
		if err != nil {
			return false, err
		}
		if op == jSetBits {
			b[off%cs] |= 1 << uint(bit%8)
		} else {
			b[off%cs] &^= 1 << uint(bit%8)
		}
		j.changed[c.lcns[k]] = true
	}
	return true, nil
}

// changeRecord makes one change of a file record.
func changeRecord(b []byte, c *change, op int, data []byte) error {
	at := c.record
	if op == jInitRecord {
		if at+len(data) > len(b) {
			return errOddPlace
		}
		copy(b[at:], data)
		return nil
	}
	if op == jFreeRecord {
		put16(b[22:], le16(b[22:])&^1)
		seq := le16(b[16:]) + 1
		if seq > 0xFFFF {
			seq = 1
		}
		put16(b[16:], seq)
		return nil
	}
	used := int(le32b(b[24:]))
	if op == jZeroEnd {
		if at+len(data) > len(b) {
			return errOddPlace
		}
		copy(b[at:], data)
		return nil
	}
	// All others are about one attribute: it has to begin there.
	if used > len(b) || used < 56 || !attrBegins(b, at, used) {
		return errOddPlace
	}
	// change of the attribute's length: what follows moves
	resize := func(size int) error {
		was := int(le32b(b[at+4:]))
		if size%8 != 0 || size < 24 || used+size-was > len(b) {
			return errors.New("it does not fit in its file record")
		}
		if size > was {
			copy(b[at+size:used+size-was], b[at+was:used])
			for i := at + was; i < at+size; i++ {
				b[i] = 0
			}
		} else {
			copy(b[at+size:], b[at+was:used])
		}
		used += size - was
		put32(b[24:], used)
		put32(b[at+4:], size)
		return nil
	}
	if op == jEndRecord {
		if at+len(data) > len(b) {
			return errOddPlace
		}
		copy(b[at:], data)
		put32(b[24:], (at+len(data)+7)&^7)
		return nil
	}
	if op == jAddAttr {
		if len(data) < 24 {
			return errors.New("it brings no attribute")
		}
		size := int(le32b(data[4:]))
		if size%8 != 0 || size < 24 || size > len(data) || used+size > len(b) {
			return errors.New("the attribute that it brings does not fit")
		}
		copy(b[at+size:used+size], b[at:used])
		copy(b[at:at+size], data)
		put32(b[24:], used+size)
		if id := le16(b[at+14:]); id >= le16(b[40:]) {
			put16(b[40:], id+1)
		}
		if b[at+8] == 0 && b[at+22]&1 != 0 { // a name
			put16(b[18:], le16(b[18:])+1)
		}
		return nil
	}
	if le32b(b[at:]) == attrEnd {
		return errOddPlace
	}
	size := int(le32b(b[at+4:]))
	in := at + c.attrOff
	switch op {
	case jDelAttr:
		if b[at+8] == 0 && b[at+22]&1 != 0 {
			put16(b[18:], le16(b[18:])-1)
		}
		copy(b[at:], b[at+size:used])
		put32(b[24:], used-size)
		return nil
	case jValue:
		// As long as before it can be any part of the attribute, its head too: that is
		// how a file becomes a sparse or a compressed one.
		if c.redoLen == c.undoLen {
			if c.attrOff+len(data) > size {
				return errOddPlace
			}
			copy(b[in:], data)
			return nil
		}
		end := c.attrOff + len(data)
		if b[at+8] != 0 || c.attrOff < le16(b[at+20:]) {
			return errOddPlace
		}
		if err := resize((end + 7) &^ 7); err != nil {
			return err
		}
		put32(b[at+16:], end-le16(b[at+20:]))
		copy(b[in:], data)
		return nil
	case jRuns:
		if b[at+8] == 0 || c.attrOff < le16(b[at+32:]) || c.attrOff > size {
			return errOddPlace
		}
		if err := resize((c.attrOff + len(data) + 7) &^ 7); err != nil {
			return err
		}
		copy(b[in:], data)
		start := leInt64(b[at+16:])
		runs, err := decodeRuns(b[at+le16(b[at+32:]):at+int(le32b(b[at+4:]))], start)
		if err != nil {
			return err
		}
		last := start - 1
		for _, q := range runs {
			last = q.VCN + q.N - 1
		}
		put64(b[at+24:], uint64(last))
		return nil
	case jSizes:
		if b[at+8] == 0 || len(data) < 24 || size < 64 {
			return errOddPlace
		}
		// The journal has them in another order than the attribute.
		copy(b[at+40:at+48], data[0:8])   // allocated
		copy(b[at+56:at+64], data[8:16])  // how much was ever written
		copy(b[at+48:at+56], data[16:24]) // its length
		if len(data) >= 32 && le16(b[at+32:]) >= 72 {
			copy(b[at+64:at+72], data[24:32]) // on the disk, of a compressed or sparse one
		}
		return nil
	}
	// An index that lies in the record itself. Its header follows 16 bytes of the value.
	if le32b(b[at:]) != attrIndexRoot || b[at+8] != 0 {
		return errOddPlace
	}
	head := at + le16(b[at+20:]) + 16
	if head+16 > at+size || !entryBegins(b, head, in) {
		return errOddPlace
	}
	switch op {
	case jRootAdd:
		n, err := entryLen(data)
		if err != nil {
			return err
		}
		end := head + int(le32b(b[head+4:]))
		if err := resize(size + n); err != nil {
			return err
		}
		copy(b[in+n:end+n], b[in:end])
		copy(b[in:in+n], data)
		put32(b[at+16:], int(le32b(b[at+16:]))+n)
		put32(b[head+4:], int(le32b(b[head+4:]))+n)
		put32(b[head+8:], int(le32b(b[head+8:]))+n)
	case jRootDel:
		n, end := le16(b[in+8:]), head+int(le32b(b[head+4:]))
		if le16(b[in+12:])&2 != 0 {
			return errOddPlace
		}
		copy(b[in:], b[in+n:end])
		if err := resize(size - n); err != nil {
			return err
		}
		put32(b[at+16:], int(le32b(b[at+16:]))-n)
		put32(b[head+4:], int(le32b(b[head+4:]))-n)
		put32(b[head+8:], int(le32b(b[head+8:]))-n)
	default:
		return changeEntry(b, in, op, data)
	}
	return nil
}

// changeEntry changes an entry of an index that stays as long as it is.
func changeEntry(b []byte, in, op int, data []byte) error {
	n := le16(b[in+8:])
	switch op {
	case jRootVCN, jBlockVCN:
		if len(data) < 8 || n < 24 {
			return errOddPlace
		}
		copy(b[in+n-8:in+n], data[:8])
	case jRootName, jBlockName: // the times and sizes that a folder keeps of its files
		if len(data) > 56 {
			data = data[:56]
		}
		if 24+len(data) > n {
			return errOddPlace
		}
		copy(b[in+24:], data)
	case jRootData, jBlockData:
		off := le16(b[in:])
		if off < 16 || off+len(data) > n {
			return errOddPlace
		}
		copy(b[in+off:], data)
	default:
		return errors.New("a kind of change that is not known here")
	}
	return nil
}

// changeBlock makes one change of an index block.
func changeBlock(b []byte, c *change, op int, data []byte) error {
	const head = 24
	if op == jContent {
		if c.record+len(data) > len(b) {
			return errOddPlace
		}
		copy(b[c.record:], data)
		return nil
	}
	if op == jSetBits || op == jClearBits || c.record != 0 {
		return errOddPlace
	}
	in, used, room := c.attrOff, int(le32b(b[head+4:])), int(le32b(b[head+8:]))
	end := head + used
	if head+room > len(b) || used > room || !entryBegins(b, head, in) {
		return errOddPlace
	}
	switch op {
	case jBlockAdd:
		n, err := entryLen(data)
		if err != nil {
			return err
		}
		if used+n > room {
			return errors.New("the entry does not fit in its index block")
		}
		copy(b[in+n:end+n], b[in:end])
		copy(b[in:in+n], data)
		put32(b[head+4:], used+n)
	case jBlockDel:
		n := le16(b[in+8:])
		if le16(b[in+12:])&2 != 0 {
			return errOddPlace
		}
		copy(b[in:], b[in+n:end])
		put32(b[head+4:], used-n)
	case jBlockEnd:
		if in+len(data) > head+room {
			return errors.New("the entries do not fit in their index block")
		}
		copy(b[in:], data)
		put32(b[head+4:], in+len(data)-head)
	default:
		return changeEntry(b, in, op, data)
	}
	return nil
}

// attrBegins: an attribute of the file record begins at this byte, or its end mark.
func attrBegins(b []byte, at, used int) bool {
	for off := le16(b[20:]); off+8 <= used; {
		if off == at {
			return true
		}
		n := int(le32b(b[off+4:]))
		if le32b(b[off:]) == attrEnd || n < 24 || n%8 != 0 {
			return false
		}
		off += n
	}
	return false
}

// entryBegins: an entry of the index with its header at head begins at this byte.
func entryBegins(b []byte, head, in int) bool {
	if head+16 > len(b) {
		return false
	}
	end := head + int(le32b(b[head+4:]))
	if end > len(b) {
		return false
	}
	for off := head + int(le32b(b[head:])); off+16 <= end; {
		if off == in {
			return true
		}
		n := le16(b[off+8:])
		if n < 16 || n%8 != 0 || le16(b[off+12:])&2 != 0 {
			return false
		}
		off += n
	}
	return false
}

func entryLen(e []byte) (int, error) {
	if len(e) < 16 {
		return 0, errors.New("it brings no entry")
	}
	n := le16(e[8:])
	if n < 16 || n%8 != 0 || n > len(e) {
		return 0, errors.New("the entry that it brings does not fit")
	}
	return n, nil
}

// indexHolds: the entries of an index follow each other up to its last one.
func indexHolds(b []byte, head int) error {
	if head+16 > len(b) {
		return errors.New("its index has no beginning")
	}
	used, room := int(le32b(b[head+4:])), int(le32b(b[head+8:]))
	if used > room || head+room > len(b) {
		return errors.New("its index is longer than its place")
	}
	for off := head + int(le32b(b[head:])); off+16 <= head+used; {
		n, fl := le16(b[off+8:]), le16(b[off+12:])
		if n < 16 || n%8 != 0 || off+n > head+used || 16+le16(b[off+10:]) > n {
			return errors.New("an entry of its index does not fit")
		}
		if fl&2 != 0 {
			if off+n != head+used {
				return errors.New("its index goes on after its end")
			}
			return nil
		}
		off += n
	}
	return errors.New("its index has no end")
}

// holds: every structure that was changed holds together.
func (j *journal) holds() error {
	for at, t := range j.touched {
		b, err := j.take(t.lcns, t.off, t.n)
		if err != nil {
			return err
		}
		// (what was a file record can have become an index block since)
		if string(b[:4]) != t.magic {
			continue
		}
		if err = unprotect(b, t.magic); err == nil && t.magic == "INDX" {
			err = indexHolds(b, 24)
		} else if err == nil && le16(b[22:])&1 != 0 {
			err = recordHolds(b)
		}
		if err != nil {
			return fmt.Errorf("the changes of its journal do not add up at cluster %d, byte %d (%s): %v", at[0], at[1], t.magic, err)
		}
	}
	return nil
}

func recordHolds(b []byte) error {
	attrs, err := parseRecord(b)
	if err != nil {
		return err
	}
	off, end := le16(b[20:]), int(le32b(b[24:]))
	for _, a := range attrs {
		n := int(le32b(b[off+4:]))
		if n%8 != 0 {
			return errors.New("an attribute has an odd length")
		}
		if a.NonResident && a.StartVCN == 0 && (a.Valid > a.Size || a.Size > leInt64(b[off+40:]) || a.Valid < 0) {
			return fmt.Errorf("the lengths of attribute 0x%x do not fit each other (%d, %d, %d)", a.Type, leInt64(b[off+40:]), a.Size, a.Valid)
		}
		if a.NonResident {
			last := a.StartVCN - 1
			for _, q := range a.Runs {
				last = q.VCN + q.N - 1
			}
			if last != leInt64(b[off+24:]) {
				return fmt.Errorf("attribute 0x%x says that it ends at cluster %d and lists them up to %d", a.Type, leInt64(b[off+24:]), last)
			}
		}
		if a.Type == attrIndexRoot {
			if err := indexHolds(b[off:off+n], le16(b[off+20:])+16); err != nil {
				return err
			}
		}
		off += n
	}
	if (off+15)&^7 != (end+7)&^7 {
		return fmt.Errorf("the file record says that it ends at byte %d and ends at %d", end, off+8)
	}
	return nil
}

// replay works out what the volume is together with its journal, and writes nothing. nil:
// Windows has closed the volume.
func (v *rawNTFS) replay(seen func(op int, back bool, lcn, off int64)) (*journal, error) {
	l, closed, err := v.openLog()
	if closed || err != nil {
		return nil, err
	}
	j := &journal{ntfsLog: l, v: v, clusters: map[int64][]byte{}, changed: map[int64]bool{}, touched: map[[2]int64]touchedAt{}, seen: seen}
	return j, j.run()
}

func (j *journal) run() (err error) {
	// A length in a damaged structure can lead out of it. Nothing is written yet.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("its journal, or what it changes, is damaged (%v)", p)
		}
	}()
	from, err := j.analyse()
	if err == nil {
		err = j.redo(from)
	}
	if err == nil {
		err = j.takeBack()
	}
	if err == nil {
		err = j.holds()
	}
	if err == nil {
		err = j.mirror()
	}
	return err
}

// ApplyJournal applies the journal of the NTFS volume on d, which has size bytes and is
// not in use, and empties it. What it did it says in a line.
func ApplyJournal(d interface {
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
	// (Not openNTFS: the second copy of the first file records may be behind here.)
	v, _, err := readNTFSBoot(d, 0, size)
	if err != nil {
		return "", err
	}
	j, err := v.replay(nil)
	if err != nil {
		return "", err
	}
	if j == nil {
		return "nothing to do: Windows has closed the volume", nil
	}
	lcns := make([]int64, 0, len(j.changed))
	for lcn := range j.changed {
		lcns = append(lcns, lcn)
	}
	sort.Slice(lcns, func(a, b int) bool { return lcns[a] < lcns[b] })
	for _, lcn := range lcns {
		if _, err := d.WriteAt(j.clusters[lcn], lcn*v.cs); err != nil {
			return "", err
		}
	}
	for _, p := range j.second {
		if _, err := d.WriteAt(p.b, p.at); err != nil {
			return "", err
		}
	}
	if err := d.Sync(); err != nil {
		return "", err
	}
	// Broken off before this it is all done once more, which does no harm.
	full := make([]byte, 1<<20)
	for i := range full {
		full[i] = 0xFF
	}
	for _, q := range j.runs {
		for at, end := q.LCN*v.cs, (q.LCN+q.N)*v.cs; at < end; {
			n := end - at
			if n > int64(len(full)) {
				n = int64(len(full))
			}
			if _, err := d.WriteAt(full[:n], at); err != nil {
				return "", err
			}
			at += n
		}
	}
	if err := d.Sync(); err != nil {
		return "", err
	}
	return fmt.Sprintf("applied: %d of %d changes were not on the disk yet, %d taken back, %d clusters written (version %d.%d)", j.applied, j.records, j.undone, len(lcns), j.major, j.minor), nil
}

type placed struct {
	at int64
	b  []byte
}

// ReadAt is the volume as the journal makes it.
func (j *journal) ReadAt(p []byte, off int64) (int, error) {
	for n := 0; n < len(p); {
		b, err := j.cluster((off + int64(n)) / j.v.cs)
		if err != nil {
			return n, err
		}
		n += copy(p[n:], b[(off+int64(n))%j.v.cs:])
	}
	return len(p), nil
}

// mirror works out the second copy of the first file records.
func (j *journal) mirror() error {
	v := *j.v
	v.r, v.base = j, 0
	b, err := v.Record(recMFT + 1)
	if err != nil {
		return fmt.Errorf("the second copy of the first file records: %v", err)
	}
	attrs, err := parseRecord(b)
	if err != nil {
		return fmt.Errorf("the second copy of the first file records: %v", err)
	}
	for _, a := range attrs {
		if a.Type != attrData || a.Name != "" || !a.NonResident || a.Size <= 0 || a.Size > 1<<20 {
			continue
		}
		first := make([]byte, a.Size)
		if err := v.read(v.mft, 0, first); err != nil {
			return fmt.Errorf("the first file records: %v", err)
		}
		for _, q := range a.Runs {
			if len(first) == 0 {
				break
			}
			if q.LCN <= 0 || q.LCN > v.clusters-q.N {
				return errors.New("the second copy of the first file records does not lie on the volume")
			}
			n := q.N * v.cs
			if n > int64(len(first)) {
				n = int64(len(first))
			}
			j.second = append(j.second, placed{q.LCN * v.cs, first[:n]})
			first = first[n:]
		}
		return nil
	}
	return errors.New("the second copy of the first file records was not found")
}
