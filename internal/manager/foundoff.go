package manager

// A machine that is switched off when it is added: an old server that is kept for its
// papers, a spare, one that was replaced long ago. Its new VM was started like every
// other, without a word: an accounting system that had been off for years then sent its
// mails and its files once more. Where whoever adds it wants it so (off_stays_off, which
// the console and the command line send), its new VM is left off too.
//
// That goes by the machine, not by the day it was added. Once it is seen running before
// its cutover, its new VM is started like every other; one that goes off later, for the
// move, was a machine at work, and its new VM is started as well. What a person says in
// the machine's settings stands above all of it.

import (
	"time"

	"hcimig/internal/trace"
)

// FoundOff: the new VM is left off, because the source was switched off, as hcimig knew
// then.
type FoundOff struct {
	At time.Time `json:"at"`
}

// leftOffToo: why the check after such a cutover has nothing to look at.
const leftOffToo = "the source was switched off, so the new VM was left off too"

// offToo decides for a machine that is being added whether its new VM is left off with
// it. m.mu held.
func (m *Manager) offToo(j *Job, n *Node) {
	ask := j.OffStaysOff && j.StartDest
	j.OffStaysOff, j.FoundOff = false, nil
	if ask && !m.manualDest(j) && canBeFoundOff(n) && m.srcKnownOff(j) {
		j.StartDest, j.FoundOff = false, &FoundOff{At: time.Now().UTC()}
	}
}

// canBeFoundOff: that this source is off says something of the machine. Not so for one
// that has to be off to be read (the VMs of an HCI, from the boot image) and for a disk
// image file.
func canBeFoundOff(n *Node) bool {
	return n != nil && readThrough(n) && n.Machine != nil && !n.Machine.BootImage && n.Machine.Platform != "image"
}

// offNow: this source is switched off as far as is known, and a machine made of it now
// would have its new VM left off (with off_stays_off). m.mu held.
func (m *Manager) offNow(n *Node) bool {
	return canBeFoundOff(n) && m.srcKnownOff(&Job{SourceNode: n.ID})
}

// srcOffNow: the same of the source of j. m.mu held.
func (m *Manager) srcOffNow(j *Job) bool {
	return canBeFoundOff(m.Nodes[j.SourceNode]) && m.srcKnownOff(j)
}

// srcOffSaid is that for the views of j until it is cut over: nil where nothing is known
// of its source's power, or where that says nothing. m.mu held.
func (m *Manager) srcOffSaid(j *Job) *bool {
	if off, known := m.srcPower(j); known && j.State != "done" && canBeFoundOff(m.Nodes[j.SourceNode]) {
		return &off
	}
	return nil
}

// offAlready: the source of j is switched off without hcimig's doing: nothing is at work
// there that its final copy would miss. Of a machine that is cut over: it was, for that
// copy. m.mu held.
func (m *Manager) offAlready(j *Job) bool {
	if j.State == "done" {
		return finalOff(j)
	}
	return !j.SrcOffFirst && m.srcOffNow(j)
}

// finalOff: the source of j was switched off already when its last final copy read it.
func finalOff(j *Job) bool {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if j.Passes[i].Final {
			return j.Passes[i].SourceOff
		}
	}
	return false
}

// startedSince: why the cutover of j does not go on after its final copy: it was let
// begin because its source, a domain controller, was switched off (dcHold), and that
// copy found it running. wasOff: it was off when the copy was ordered. m.mu held.
func (m *Manager) startedSince(j *Job, p *Pass, wasOff bool) string {
	if !wasOff || p.SourceOff {
		return ""
	}
	why := m.dcHold(j)
	if why == "" {
		return ""
	}
	return "the cutover was stopped before anything was switched: the source was off when it began, and was started before the final copy read it. " + sentenceStart(why)
}

// offNoMore: the source of j was seen running, whose new VM was to be left off with it.
// Once the final copy is over that changes nothing: what is written on the source then is
// not on the new VM. m.mu held.
func (m *Manager) offNoMore(j *Job, at time.Time) {
	if j.FoundOff == nil || !at.After(j.FoundOff.At) || j.State == "done" || cutoverHeld(j) {
		return
	}
	j.FoundOff, j.StartDest = nil, true
	j.logStep(trace.Info, "job.option", trace.PhOK, "the source was seen running ("+clockAt(at)+"), so the new VM is started at the end of the cutover, like that of every machine that runs", trace.F{"start_destination": true, "seen": at.UTC()})
	m.save()
}

// offListed: what a new list of connection c has running, of the sources whose new VMs
// were to be left off with them. m.mu held.
func (m *Manager) offListed(c *Connection, l *listing) {
	for _, j := range m.Jobs {
		if j.FoundOff == nil || j.State == "cutover" { // there its reader's word counts
			continue
		}
		src := m.Nodes[j.SourceNode]
		if src == nil || src.Conn != c.Name {
			continue
		}
		if i, ok := l.byRef[src.VMRef]; ok && powerSays(l.Rows[i].Power) == "on" {
			m.offNoMore(j, l.At.Add(-l.Took))
		}
	}
}

// newOff: the new VM of a finished migration was left off with its source, and nothing
// says that it was started since.
func (j *Job) newOff() bool { return j.State == "done" && j.Check.newOff() }

// newOff: the same of its check. A person who says that the machine is in order has seen
// it run.
func (c *AfterCheck) newOff() bool { return c != nil && c.LeftOff && c.State != checkOK }
