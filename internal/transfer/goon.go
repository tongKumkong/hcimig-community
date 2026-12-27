package transfer

import (
	"fmt"
	"math/bits"
	"strings"
	"time"
)

// Unfinished is what a pass that did not end well had compared (its Seen),
// with the state of the source it read, for the next pass of the same job:
// a pass the manager paused (to give way to a cutover, to keep its pace),
// a person stopped, or that broke off.
//
// The lab, release 144: a 60 GiB compare of a powered-off VMware VM was
// paused after 43.8 GiB; the next pass compared all 60 GiB again (845 s,
// nothing had changed). A block compared then is only worth something now
// if the source still holds what was read then:
//
//   - the disk's state token is the same (Stater: a powered-off VM whose
//     disk file is unchanged): every block compared then still stands;
//   - or the source's record of writes says what was written between the
//     state read then and the state read now (ChangeTracker, asked from the
//     stopped pass's change token): every block compared then still stands
//     but those areas, which are read again.
//
// Otherwise (a running source without such a record, another disk set or
// block size, a compare that tests the source's record) the compare starts
// from the first block, as before, and one line says why.
//
// On the new VM's side nothing has to be kept: a block is skipped only when
// the hash the new VM gives for it now is the hash read from the source
// then (as between the attempts of one pass, Seen), so a block the new VM
// no longer holds, or never received, is read and sent again.
//
// It lives in the reading program's memory: a program that was started
// again has none, and its next pass compares from the first block.
// EarlierPass is what the manager says, in the order of a pass, of the
// job's last pass when that one ended unfinished: when, and how ("paused"
// by the manager, "stopped" by a person, "broke off"). A reader that keeps
// nothing of it (it was started again since) says so in its first lines
// instead of a silent compare from the first block (the lab, release 145).
type EarlierPass struct {
	At  time.Time `json:"at"`
	How string    `json:"how"`
}

// earlierWords: "paused at 07:53:42 UTC" (stopped, that broke off) for the
// lines of goOn. The reader does not know the manager's time zone: the
// time is written in UTC, a form every view of the record shows in its
// own zone.
func earlierWords(e *EarlierPass, at time.Time) string {
	how := "stopped"
	if e != nil && e.How != "" {
		how = e.How
	}
	if strings.Contains(how, " ") {
		how = "that " + how
	}
	return how + " at " + at.UTC().Format("15:04:05 MST")
}

// earlierCopy: "the paused copy", "the stopped copy", "the copy that broke
// off": the same word as the line of goOn before it (the lab, release 146:
// "the copy paused at ..." followed by "the part the stopped copy compared").
func earlierCopy(e *EarlierPass) string {
	how := "stopped"
	if e != nil && e.How != "" {
		how = e.How
	}
	if strings.Contains(how, " ") {
		return "the copy that " + how
	}
	return "the " + how + " copy"
}

type Unfinished struct {
	seen    *Seen
	disks   []DiskRef
	tokens  []string
	changes []string
	records map[string]string // RecordJudge, as in SendResult.Records
	at      time.Time
	used    bool
}

// Unfinish keeps what a pass that ended without its answer had compared.
// nil when it compared nothing.
func Unfinish(seen *Seen, disks []SourceDisk, at time.Time) *Unfinished {
	if seen == nil || seen.blocks() == 0 {
		return nil
	}
	u := &Unfinished{seen: seen, at: at, tokens: make([]string, len(disks)), changes: make([]string, len(disks)), records: seen.records}
	for i, d := range disks {
		info := d.Info()
		u.disks = append(u.disks, DiskRef{Name: info.Name, Size: info.Size, ID: info.Ident})
		if st, ok := d.(Stater); ok {
			u.tokens[i] = st.StateToken()
		}
		if ct, ok := d.(ChangeTracker); ok {
			u.changes[i] = ct.ChangeToken()
		}
	}
	return u
}

// Untouched is u while no later pass has taken anything of it over; nil
// afterwards.
func (u *Unfinished) Untouched() *Unfinished {
	if u == nil || u.used {
		return nil
	}
	return u
}

// Bytes is about how much of the source the stopped pass had read and kept
// the hashes of (whole blocks): what a later pass can go by. Less than what
// its disk lines call compared, which also counts the blocks it took as
// zeros without reading them (unused by the platform's list, free in the
// file system) and is not remembered (Seen.put).
func (u *Unfinished) Bytes() int64 {
	if u == nil {
		return 0
	}
	return u.seen.blocks() * int64(u.seen.bs)
}

// DiskReach is how far an unfinished pass got on one disk: the end of the
// last whole block it read and kept (UpTo, bytes from the start) and how
// much it kept in all (Kept). For a record on the source's side (a Hyper-V
// reference point kept for going on); the next pass goes by the blocks
// themselves, not by these figures.
type DiskReach struct {
	Name string
	UpTo int64
	Kept int64
}

// Reach says, per disk with at least one kept block, how far the pass got.
// nil when it kept nothing.
func (u *Unfinished) Reach() []DiskReach {
	if u == nil {
		return nil
	}
	s := u.seen
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []DiskReach
	for i, ref := range u.disks {
		d := s.disks[i]
		if d == nil {
			continue
		}
		var n, last int64 = 0, -1
		for w, bitsW := range d.have {
			if bitsW == 0 {
				continue
			}
			n += int64(bits.OnesCount64(bitsW))
			last = int64(w)*64 + int64(63-bits.LeadingZeros64(bitsW))
		}
		if n == 0 {
			continue
		}
		up := (last + 1) * int64(s.bs)
		if up > ref.Size {
			up = ref.Size
		}
		out = append(out, DiskReach{Name: ref.Name, UpTo: up, Kept: n * int64(s.bs)})
	}
	return out
}

// blocks counts the remembered blocks.
func (s *Seen) blocks() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, d := range s.disks {
		for _, w := range d.have {
			n += int64(bits.OnesCount64(w))
		}
	}
	return n
}

// diskBlocks counts the remembered blocks of one disk.
func (s *Seen) diskBlocks(disk int) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	if d := s.disks[disk]; d != nil {
		for _, w := range d.have {
			n += int64(bits.OnesCount64(w))
		}
	}
	return n
}

// areas: what is remembered of a disk, in order (AheadSkipper).
func (s *Seen) areas(disk int, size int64) (l []Extent) {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.disks[disk]
	if d == nil || d.size != size {
		return nil
	}
	bs := int64(s.bs)
	for w, left := range d.have {
		for ; left != 0; left &= left - 1 {
			off := (int64(w)*64 + int64(bits.TrailingZeros64(left))) * bs
			ln := bs
			if off+ln > size {
				ln = size - off
			}
			if n := len(l); n > 0 && l[n-1].Offset+l[n-1].Length == off {
				l[n-1].Length += ln
			} else {
				l = append(l, Extent{off, ln})
			}
		}
	}
	return l
}

// forget drops the remembered blocks of a disk that touch ext.
func (s *Seen) forget(disk int, ext []Extent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.disks[disk]
	if d == nil {
		return
	}
	n := int64(len(d.h))
	for _, b := range blocksOf(ext, int64(s.bs), n) {
		d.have[b/64] &^= 1 << uint(b%64)
		delete(s.lent[disk], b)
	}
}

// goOn takes over what an unfinished pass compared, where it still stands
// (see Unfinished), into this pass's Seen. It returns the line that says
// what was taken over and why, or why nothing was; "" when there was
// nothing. kept: the bytes taken over. doubts: what speaks against the source's
// record of writes (judgeRecords), also from before the stopped pass: that one
// compared what the record may leave out, and what was written to it since may
// be left out as well.
func goOn(o SendOptions, bs int, disks []SourceDisk, tokens, changes []string, doubts []RecordDoubt) (line string, kept int64) {
	u := o.Before
	if u == nil && o.Seen != nil && o.Earlier != nil && !o.Earlier.At.IsZero() {
		// The manager says a pass before this one ended unfinished, and
		// this reader keeps nothing of it: it was started again since, or
		// it is not the one that read then (a VM that moved to another host).
		return "this reader keeps nothing of what the copy " + earlierWords(o.Earlier, o.Earlier.At) + " had compared (that is kept only in the memory of the program that read it: it was started again since then, or another one reads now): this copy does not go on from it", 0
	}
	if u == nil || u.used || o.Seen == nil {
		return "", 0
	}
	u.used = true
	// The lab, release 144: "had compared 1.1 GiB" here while that pass's
	// disk line said 3.7 GiB compared; this figure is what it read (Bytes).
	// Release 145: "stopped at" of a pass the manager had paused.
	was := fmt.Sprintf("the copy %s had read %s of the source that a later copy can go by (what it took as unused without reading is not counted)", earlierWords(o.Earlier, u.at), human(u.Bytes()))
	refs := make([]DiskRef, len(disks))
	for i, d := range disks {
		info := d.Info()
		refs[i] = DiskRef{Name: info.Name, Size: info.Size, ID: info.Ident}
	}
	switch {
	case o.Audit:
		return was + "; this copy compares from the first block all the same: it tests the source's record of writes on every block", 0
	case u.seen.bs != bs:
		return was + fmt.Sprintf(" in blocks of %s; this copy uses %s and compares from the first block", human(int64(u.seen.bs)), human(int64(bs))), 0
	case !sameRefs(u.disks, refs):
		return was + " of other disks than this copy reads; this copy compares from the first block", 0
	}
	var same, recorded []string
	var why []string
	var reread int64
	for i, d := range disks {
		if u.seen.diskBlocks(i) == 0 {
			continue
		}
		if tokens[i] != "" && tokens[i] == u.tokens[i] {
			same = append(same, fmt.Sprint(i))
			u.seen.lend(i)
			continue
		}
		ct, isCT := d.(ChangeTracker)
		if !isCT || o.NoRecord || u.changes[i] == "" {
			u.seen.drop(i)
			why = append(why, fmt.Sprintf("disk %d: the source may have been written since and keeps no record of where", i))
			continue
		}
		if o.Sample > 0 {
			// A record not proven on real systems is tested by check
			// blocks in every pass that uses it; here nothing would test
			// it, so it is not used.
			u.seen.drop(i)
			why = append(why, fmt.Sprintf("disk %d: the source may have been written since, and its record of writes is not proven enough to say where", i))
			continue
		}
		if doubt := doubts[i].Why; doubt != "" {
			u.seen.drop(i)
			why = append(why, fmt.Sprintf("disk %d: the source's record of writes is not trusted (%s)", i, doubt))
			continue
		}
		// Only asked: from the point of a copy that did not finish.
		ask := ct.ChangedSince
		if a, ok := d.(ChangeAsker); ok {
			ask = a.AskChangedSince
		}
		ext, err := ask(u.changes[i])
		if err != nil {
			u.seen.drop(i)
			why = append(why, fmt.Sprintf("disk %d: the source's record could not say what was written since (%v)", i, err))
			continue
		}
		ext = normExtents(ext, refs[i].Size)
		before := u.seen.diskBlocks(i)
		u.seen.forget(i, ext)
		u.seen.lend(i)
		reread += (before - u.seen.diskBlocks(i)) * int64(bs)
		recorded = append(recorded, fmt.Sprint(i))
	}
	kept = u.seen.blocks() * int64(bs)
	if kept == 0 {
		return was + "; none of it is used, this copy compares from the first block (" + strings.Join(why, "; ") + ")", 0
	}
	o.Seen.take(u.seen)
	var how []string
	if len(same) > 0 {
		how = append(how, "disk "+strings.Join(same, ", ")+": the source is in the same state as then (powered off, its disk unchanged)")
	}
	if len(recorded) > 0 {
		how = append(how, fmt.Sprintf("disk %s: the source's record of writes names what was written since; %s of what was compared is read again for it", strings.Join(recorded, ", "), human(reread)))
	}
	how = append(how, why...)
	return fmt.Sprintf("%s; this copy goes on from there: %s of it is not read again where the new VM still holds it (%s)", was, human(kept), strings.Join(how, "; ")), kept
}

// drop forgets every remembered block of a disk.
func (s *Seen) drop(disk int) {
	s.mu.Lock()
	delete(s.disks, disk)
	delete(s.lent, disk)
	s.mu.Unlock()
}

// take makes this memory what from remembered (same block size).
func (s *Seen) take(from *Seen) {
	from.mu.Lock()
	ds, lent := from.disks, from.lent
	from.disks, from.lent = map[int]*seenDisk{}, nil
	from.mu.Unlock()
	s.mu.Lock()
	s.bs = from.bs
	s.disks, s.lent = ds, lent
	s.mu.Unlock()
}

// lend: what is remembered of this disk goes over to the next copy on the
// source's word: the state it names, or its record of writes.
func (s *Seen) lend(disk int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.disks[disk]
	if s.lent == nil {
		s.lent = map[int]map[int64][seenLen]byte{}
	}
	if s.lent[disk] == nil {
		s.lent[disk] = map[int64][seenLen]byte{}
	}
	// The copy that hands over had gone on from another one itself. What it
	// found unchanged is tested again, for the time since then; what it did
	// not come to judge stays.
	for b, was := range s.lent[disk] {
		if d != nil && d.has(b) && d.h[b] == was {
			delete(s.lent[disk], b)
		}
	}
}

// tookOver: some of this disk counts as copied on the source's word alone.
func (s *Seen) tookOver(disk int) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lent[disk] != nil
}

// readAgain: these blocks test the source's word. What an earlier copy read
// there says nothing about the time since then, for which that word was taken
// (lend), so they are read again, once in a copy.
func (s *Seen) readAgain(disk int, blocks []int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, was := s.disks[disk], s.lent[disk]
	if d == nil || was == nil {
		return
	}
	for _, b := range blocks {
		if _, done := was[b]; !done && d.has(b) {
			was[b] = d.h[b]
			d.have[b/64] &^= 1 << uint(b%64)
		}
	}
}

// changed: the blocks of readAgain that hold something else than the earlier
// copy had read there.
func (s *Seen) changed(disk int) (blocks []int64) {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.disks[disk]
	for b, was := range s.lent[disk] {
		if d != nil && d.has(b) && d.h[b] != was {
			blocks = append(blocks, b)
		}
	}
	return blocks
}

// giveBack: that word was proven wrong, and nothing counts that was taken over
// on it.
func (s *Seen) giveBack(disk int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.lent[disk] != nil {
		delete(s.disks, disk)
		delete(s.lent, disk)
	}
	s.mu.Unlock()
}

func sameRefs(a, b []DiskRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Size != b[i].Size || a[i].ID != b[i].ID {
			return false
		}
	}
	return true
}
