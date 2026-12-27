package source

import (
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/track"
	"hcimig/internal/transfer"
	"hcimig/internal/wintrack"
)

// Volumes that are read while Windows writes to them, at the end of a final
// copy.
//
// A volume of a running Windows is read from a shadow copy. It is read as it
// lies on the disk where it has none: hcimig asks for none of its file system
// (FAT32, exFAT), Windows could not make one, or it cannot be opened, the
// volume's pieces cannot be placed on its disks (RAID-5), or the agent runs with
// --no-snapshot. What is written there while a copy reads goes into the next
// copy, by the record of writes. No copy follows the final one: the new VM could
// have a file's new entry in the file table beside its old clusters, and so the
// cutover was held until a person said that they accept that.
//
// The end of a final copy now does for such volumes what it does for a running
// Linux machine (transfer/settle.go): it reads again what was written meanwhile,
// until a round has gone by in which nothing of what it read was written to. The
// volume is then on the new VM as it was at one moment.
//
// It is what a power failure at that moment would have left, as a shadow copy
// without the applications' writers is. What Windows held in memory then is not
// there, so it is asked to write that out before the last rounds
// (FlushFileBuffers on the volume, which an administrator may; it does what
// Windows does by itself some seconds later). NTFS and ReFS change several places
// for one thing, some of them late; they write down first what they are about to
// do, and Windows completes it or takes it back when it opens the volume. FAT32
// and exFAT write nothing down: a file that was being written at that moment can
// be incomplete there, as after any power failure.
//
// The manager holds no cutover for a volume that this is possible for, so every
// copy finds out for which it is (able), and the final one keeps the word or is
// not used (missedMoment, transfer.MixedError). A manager that knows nothing of
// it says so by asking for nothing (Options.LiveRounds): all is as before then.
//
// Two things it does not do. The other volumes are of the moment of their shadow
// copies, some minutes earlier: an application with files on both kinds may find
// that they do not fit, and the outcome names the volumes it is about. And an area
// that a disk was told is unused (TRIM) reads as zeros, which no record has: a file
// that is deleted while the last round reads can be there again, empty.

// liveVol is a volume that people see, with a drive letter or a folder, and that
// this pass reads while Windows writes to it.
type liveVol struct {
	name, label, fs string // name: as Windows names it, \\?\Volume{...}\
	parts           []VolPiece
}

// endDisk is a disk of the pass, as the rounds see it.
type endDisk struct {
	num    int // VolPiece.Disk
	name   string
	cut    string       // the pass's own cut; "" = its writes are not recorded
	drives []uint32     // whose record that is
	pieces []plainPiece // of a volume read as a plain disk (winplain.go), volLen bytes long
	volLen int64
	live   []transfer.Extent // what is read of it while Windows writes to it
	known  bool              // its partition table could be read, so live is right
	copies bool              // it can copy by itself (offload.go)
	sealed []int64           // where a volume begins on it that lies there encrypted (sealed.go)
}

// liveEnd is what the end of a final copy does for vols.
type liveEnd struct {
	vols  []liveVol
	disks []endDisk // the session's, in its order
	later []string  // of vols: the final copy has a shadow copy of them (ShadowNote.Later)
	can   func(drives []uint32) error
	step  func(drives []uint32, since []string, before, after []func()) []wintrack.Stepped // wintrack.Tracker's CanStep and Step
}

// oneWriterFS: the file systems whose every write passes through this Windows. The
// other machines of a cluster write to its shared volumes (CSVFS) as well.
var oneWriterFS = map[string]bool{"NTFS": true, "ReFS": true, "FAT": true, "FAT32": true, "exFAT": true}

func (e *liveEnd) disk(num int) *endDisk {
	for i := range e.disks {
		if e.disks[i].num == num {
			return &e.disks[i]
		}
	}
	return nil
}

// able: the volumes that the end of a final copy can bring to one moment, by
// label, and why it cannot for the others.
func (e *liveEnd) able() (ok []string, not map[string]string) {
	not = map[string]string{}
	tried := map[int]error{}
	for _, v := range e.vols {
		if contains(e.later, v.label) {
			continue
		}
		why := ""
		for _, p := range v.parts {
			d := e.disk(p.Disk)
			if why = v.recorded(d, p); why != "" {
				break
			}
			err, done := tried[p.Disk]
			if !done {
				err = e.can(d.drives)
				tried[p.Disk] = err
			}
			if err != nil {
				why = err.Error()
				break
			}
		}
		if why != "" {
			not[v.label] = why
			continue
		}
		ok = append(ok, v.label)
	}
	return ok, not
}

// recorded: "", or why not everything that is written to the volume's part p is
// in the record.
func (v *liveVol) recorded(d *endDisk, p VolPiece) string {
	fs := v.fs
	if fs == "" {
		fs = "not named"
	}
	switch {
	case !oneWriterFS[v.fs]:
		return "its file system (" + fs + ") is not one that only this Windows writes to"
	case d == nil:
		return "a part of it lies on a disk that is not copied"
	case d.cut == "":
		return "the writes to " + d.name + " are not recorded"
	case !d.known:
		return "the partition table of " + d.name + " cannot be read"
	case d.copies && v.fs == "NTFS":
		return d.name + " can copy files by itself, which the record of writes does not show"
	}
	for _, start := range d.sealed {
		// BitLocker keeps the first 8 KiB of a volume elsewhere on the disk.
		// Nothing is written there on NTFS and ReFS while they run.
		if start == p.Start && v.fs != "NTFS" && v.fs != "ReFS" {
			return "it lies encrypted on " + d.name
		}
	}
	return ""
}

// decide says in the note which of the volumes the end of a final copy brings to
// one moment, and in the record what becomes of each (said). z: what the end of
// this copy needs for that (nil: nothing is done there). An error: this copy must
// not be made. others: as for settler.
func (e *liveEnd) decide(o *Options, n *ShadowNote, said []liveSaid, others bool) (z *settler, of string, err error) {
	if !o.TrackWrites {
		// A person looks at how this machine is opened (--try-open), or copies it by
		// hand before the final copy: what that one can do is not known here.
		for _, l := range said {
			o.logf("%s%s", l.text, settlesAhead)
		}
		return nil, "", nil
	}
	e.later = n.Later
	var ok []string
	var why map[string]string
	if o.LiveRounds {
		ok, why = e.able()
		if len(n.Live) >= shadowLiveMax {
			ok = nil // not all are named, and nothing would be said of the others
		}
	}
	for _, l := range ok {
		// Where some have to come to one moment, nothing else that writes keeps
		// them from it.
		if len(o.NeedMoment) == 0 || contains(o.NeedMoment, l) {
			n.Settles = append(n.Settles, l)
		}
	}
	for l, w := range why {
		for i, v := range n.Live {
			if liveIs(v, l) {
				// Who is asked to accept it, in the manager, reads it there.
				n.Live[i] = strings.TrimSuffix(v, ")") + "; " + clip(w, 200) + ")"
			}
		}
	}
	for _, l := range said {
		o.logf("%s", n.liveLine(l, why, o.Final))
	}
	if err = n.missedMoment(o.NeedMoment); err != nil {
		return nil, "", err
	}
	if len(n.Settles) == 0 {
		return nil, "", nil
	}
	o.logf("%s", n.settlesLine(o.Final))
	if o.Final {
		z, of = e.settler(n.Settles, others)
	}
	return z, of, nil
}

const notStepped = "-"

// settler brings the volumes ok to one moment at the end of this final copy. of:
// what that is about (transfer.Moment.Of). others: volumes are read from shadow
// copies, too.
func (e *liveEnd) settler(ok []string, others bool) (z *settler, of string) {
	z = &settler{step: func(names, since []string) []track.Stepped { return e.steps(names, since, nil, nil) }, stepAround: e.steps, state: func(int) string { return notStepped }}
	for i := range e.disks {
		d := &e.disks[i]
		q := settleDisk{name: d.name, as: d.name, opened: notStepped}
		var mine []transfer.Extent
		rest := d.live // the space outside the volumes, those that nobody sees
		for _, v := range e.vols {
			for _, p := range v.parts {
				if p.Disk != d.num {
					continue
				}
				x := []transfer.Extent{{Offset: p.Start, Length: p.Length}}
				if contains(ok, v.label) {
					mine = append(mine, x...)
				} else {
					rest, others = subtractExtents(rest, x), true
				}
			}
		}
		if len(mine) > 0 {
			not := subtractExtents([]transfer.Extent{{Length: math.MaxInt64}}, mergeExtents(append(mine, rest...)))
			q.cut, q.opened, q.wants = d.cut, "", func(l []transfer.Extent) []transfer.Extent { return subtractExtents(l, not) }
		} else if len(d.live) > 0 {
			others = true
		}
		z.disks = append(z.disks, q)
	}
	if others {
		of = strings.Join(ok, ", ")
	}
	return z, of
}

// steps is settler.stepAround over the records of the drives, which are cut together,
// each once: all disks on a drive ask from the same cut, the pass's own or that
// of the step before.
func (e *liveEnd) steps(names, since []string, before, after []func()) []track.Stepped {
	out := make([]track.Stepped, len(names))
	ds := make([]*endDisk, len(names))
	var drives []uint32
	var from []string
	at := map[uint32]int{}
	add := func(drive uint32, tok string) {
		if _, ok := at[drive]; !ok {
			at[drive] = len(drives)
			drives, from = append(drives, drive), append(from, tok)
		}
	}
	for i, name := range names {
		for k := range e.disks {
			if e.disks[k].name == name {
				ds[i] = &e.disks[k]
			}
		}
		d := ds[i]
		if d.pieces == nil {
			add(d.drives[0], since[i])
			continue
		}
		toks, err := plainTokenParts(since[i], d.pieces)
		if out[i].Err = err; err == nil {
			for k, p := range d.pieces {
				add(uint32(p.Disk), toks[k])
			}
		}
	}
	got := e.step(drives, from, before, after)
	for i, d := range ds {
		r := &out[i]
		take := func(drive uint32, own func([]transfer.Extent) []transfer.Extent) string {
			g := &got[at[drive]]
			if r.At = g.At; g.Err != nil {
				r.Err = g.Err
			}
			if g.Unseen != "" {
				r.Unseen = g.Unseen
			}
			r.Written, r.Begun = append(r.Written, own(g.Written)...), append(r.Begun, own(g.Begun)...)
			looks := func(all, of [][]transfer.Extent) [][]transfer.Extent {
				for p, l := range of {
					if p == len(all) {
						all = append(all, nil)
					}
					all[p] = append(all[p], own(l)...)
				}
				return all
			}
			r.Late, r.Soon = looks(r.Late, g.Late), looks(r.Soon, g.Soon)
			return g.Token
		}
		if d.pieces == nil {
			r.Token = take(d.drives[0], func(l []transfer.Extent) []transfer.Extent { return l })
		} else if r.Err == nil {
			toks := make([]string, len(d.pieces))
			for k, p := range d.pieces {
				toks[k] = take(uint32(p.Disk), func(l []transfer.Extent) []transfer.Extent { return plainWritten(p, l, d.volLen) })
			}
			r.Token = plainToken(d.pieces, toks)
			r.Written, r.Begun = mergeExtents(r.Written), mergeExtents(r.Begun)
		}
		if r.Err != nil {
			r.Err = &transfer.NoRecordError{Why: r.Err.Error(), Lost: true}
		}
	}
	return out
}

// liveFlush writes out what Windows holds in memory for volumes.
type liveFlush struct {
	vols []liveVol
	out  func(name string) error // of one volume
	// registry: the same for the registry, whose changes wait in memory of their
	// own (regflush.go). nil: it lies on none of them.
	registry func()
	logf     func(format string, args ...interface{})
	told     bool
}

func (f *liveFlush) all() error {
	if f.registry != nil {
		f.registry()
	}
	var not []string
	for _, v := range f.vols {
		if err := f.out(v.name); err != nil {
			not = append(not, v.label+" ("+err.Error()+")")
		}
	}
	if len(not) > 0 {
		return errors.New("Windows did not write out what it holds in memory for " + strings.Join(not, ", "))
	}
	return nil
}

// flushing is 1 while a flush of within runs.
var flushing int32

func (f *liveFlush) within(limit time.Duration) bool {
	var err error
	if !flushWithin(&flushing, limit, func() { err = f.all() }) {
		return false
	}
	if err != nil && !f.told {
		f.told = true
		f.logf("WARNING: %v: what programs wrote there in the last seconds may be missing on the new VM, as after a power failure", err)
	}
	return err == nil
}

// flushWithin runs flush and waits for it no longer than limit; false: it has
// not ended. One that did not end in time is not waited for a second time, nor
// is another begun beside it (running).
func flushWithin(running *int32, limit time.Duration, flush func()) bool {
	if !atomic.CompareAndSwapInt32(running, 0, 1) {
		return false
	}
	done := make(chan struct{})
	go func() { flush(); atomic.StoreInt32(running, 0); close(done) }()
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// liveSaid is a line about a volume that is read while Windows runs, kept until
// it is known whether a person has to do something about it.
type liveSaid struct{ label, text string }

// liveLine is that line for the record. why: liveEnd.able.
func (n *ShadowNote) liveLine(l liveSaid, why map[string]string, final bool) string {
	if contains(n.Later, l.label) || contains(n.Settles, l.label) {
		return l.text
	}
	s := "WARNING: " + l.text + ". What is written to it while a copy reads it may not fit together on the new VM"
	if w := why[l.label]; w != "" {
		s += ", and the end of the final copy cannot put that right (" + w + ")"
	}
	if final {
		return s
	}
	return s + ". A cutover is held until a person accepts that (accept-live yes). Stop what writes to it before the final copy"
}

// settlesAhead: what will become of such a volume, said before a copy knows.
const settlesAhead = ", and what is written there during the final copy is read again at its end. Where that is not possible the copies say so and the cutover is held"

// settlesLine: what becomes of the volumes that are read so and hold no cutover.
func (n *ShadowNote) settlesLine(final bool) string {
	l := strings.Join(n.Settles, ", ")
	if final {
		return "the end of this copy reads again what is written to " + l + " meanwhile, until all that was read there is as of one moment"
	}
	return "the end of the final copy reads again what is written to " + l + " while it runs, until all that was read there is as of one moment: no cutover is held because " + l + " has no shadow copy"
}

// missedMoment: this final copy was ordered on the word of the copy before it
// that these volumes can be brought to one moment, and they cannot.
func (n *ShadowNote) missedMoment(need []string) error {
	var not []string
	for _, l := range need {
		if !contains(n.Settles, l) {
			not = append(not, l)
		}
	}
	live := n.liveOf(not)
	if len(live) == 0 {
		return nil
	}
	return errors.New(notStarted + "it has to read " + strings.Join(live, "; ") + " while Windows runs, and cannot read again at its end what is written there meanwhile" + notStartedThen)
}
