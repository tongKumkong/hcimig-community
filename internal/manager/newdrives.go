package manager

// The drives of the old machine, on its new VM.
//
// A Windows can keep a disk offline that it meets in a new place, BitLocker a drive locked,
// and a Linux goes on without a file system that it could not mount. The new VM is up then,
// and may answer on every port: that files are not there is seen when somebody needs them.
// So the program in the new system says which disks and volumes it has (cmd/hcimig-report,
// internal/drives), and that is compared here with what the source had on the disks of this
// migration.
//
// What it had is known from an agent in its running system. Of another source only that is
// a finding which the new system knows by itself: a disk is offline, a drive is locked. A
// drive that was there is not looked for again: what somebody does with it since is their
// own doing. And one that a person took away before that is said once, until a word of
// theirs settles it (reportmarks.go, checkword.go).

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// NewDrives is Job.NewDrives.
type NewDrives struct {
	// Of: so many disks the new VM has; 0: the new machine is a server, which can have others.
	Of int `json:"of,omitempty"`
	// Had: the volumes of the source that lie on disks of the new VM, as they were when the
	// cutover started; none: no agent ran in it. ByHand: where somebody had mounted one that
	// the system does not mount at its start.
	Had    []inventory.DiskVolume `json:"had,omitempty"`
	ByHand []string               `json:"by_hand,omitempty"`
	// Pooled: some of its disks are in a storage pool of Windows, which does not show them.
	Pooled bool `json:"pooled,omitempty"`
	// Now, SaidAt: the last word of the new system.
	Now    *inventory.Drives `json:"now,omitempty"`
	SaidAt *time.Time        `json:"said_at,omitempty"`
}

const (
	// drivesLate: from its first word on, the new system has so long for a disk whose driver
	// comes with the first start, for a drive that BitLocker opens by itself, and for a file
	// system that is checked before it is mounted.
	drivesLate = 5 * time.Minute
	drivesMost = 200 // more of a kind are not taken from a report
)

// drivesBefore: what the source has when its cutover starts. m.mu held.
func (m *Manager) drivesBefore(j *Job, src *Node) *NewDrives {
	n := &NewDrives{}
	if rcv := m.Nodes[j.Receiver]; j.Spec != nil && !(rcv != nil && rcv.Hardware != nil && rcv.Hardware.Physical) {
		n.Of = len(j.Spec.DiskMB)
	}
	if !agentInside(src) {
		return n
	}
	// on: the disks of the source that the new VM has, by their names of today.
	mc := src.Machine
	names, sets, on := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, d := range j.newVMDisks(mc) {
		names[d.Name] = true
		if d.Plain != nil {
			sets[d.Plain.Dev] = true
			for _, u := range d.Plain.Under {
				on[u] = true
			}
		}
	}
	disks, named := everyDisk(mc, false), everyDisk(disksAsNamed(mc, j.DiskPlaces), false)
	for i, d := range disks {
		on[d.Name] = on[d.Name] || names[named[i].Name]
	}
	for _, d := range everyDisk(mc, true) {
		if j.Plain && d.Plain != nil && !sets[d.Plain.Dev] { // left out: which of the volumes on its disks were in it is not known here
			for _, u := range d.Plain.Under {
				on[u] = false
			}
		}
	}
	var all []inventory.DiskVolume
	whole := map[string]bool{} // every disk that this volume lies on is there
	for _, d := range disks {
		for _, v := range d.Holds {
			if was, seen := whole[v.At]; seen {
				whole[v.At] = was && on[d.Name]
				continue
			}
			whole[v.At], all = on[d.Name], append(all, v)
		}
		n.Pooled = n.Pooled || on[d.Name] && d.NotEmpty != nil && d.NotEmpty.Who == "Storage Spaces"
	}
	for _, v := range all {
		if whole[v.At] && v.Size > 0 && !inventory.MountsItself(v.At) { // (of no size: its own system could not use it)
			n.Had = append(n.Had, cleanVolume(v))
		}
	}
	for _, h := range mc.ByHand {
		if at, is := strings.CutPrefix(h.What, "file system "); is {
			at, _, _ = strings.Cut(at, " (")
			n.ByHand = append(n.ByHand, clean(at, 300, false))
		}
	}
	return n
}

func cleanVolume(v inventory.DiskVolume) inventory.DiskVolume {
	return inventory.DiskVolume{At: clean(v.At, 300, false), Label: clean(v.Label, 64, false), Size: v.Size}
}

// cleanDrives: what a report says of them, as untrusted as the rest of it.
func cleanDrives(in *inventory.Drives) *inventory.Drives {
	d := &inventory.Drives{Disks: in.Disks, Pooled: in.Pooled}
	if in.More > 0 && in.More < 1<<16 {
		d.More = in.More
	}
	for i, o := range in.Offline {
		if i < drivesMost {
			d.Offline = append(d.Offline, o)
		}
	}
	for i, v := range in.Here {
		if i < drivesMost {
			d.Here = append(d.Here, cleanVolume(v))
		}
	}
	for i, at := range in.Locked {
		if i < drivesMost {
			d.Locked = append(d.Locked, clean(at, 300, false))
		}
	}
	for i, n := range in.NotMounted {
		if i < drivesMost {
			n.At, n.Dev = clean(n.At, 300, false), clean(n.Dev, 300, false)
			d.NotMounted = append(d.NotMounted, n)
		}
	}
	return d
}

// driveWords: a drive as people know it: "E: "Data" (2.0 TiB)", "/srv/rec (2.0 TiB)".
func driveWords(v inventory.DiskVolume, size bool) string {
	s := v.At
	if v.Label != "" {
		s += ` "` + strings.ReplaceAll(v.Label, `"`, "'") + `"`
	}
	if size && v.Size > 0 {
		s += " (" + humanBytes(v.Size) + ")"
	}
	return s
}

// driveNames: those that somebody looks for by name; what a Linux starts from is not one.
func driveNames(l []inventory.DiskVolume) (names []string) {
	for _, v := range l {
		if v.At != "" && !v.StartsFrom() {
			names = append(names, driveWords(v, false))
		}
	}
	return names
}

// drivesLack: what is not on the new VM as the source had it.
type drivesLack struct {
	gone, locked, bare, moved []string // bare: without a letter
	// Of those that are gone: the devices that a Linux does not find, the places that are in
	// its list, and those where somebody had mounted by hand.
	lost, listed, byHand []string
	unsure               bool // the report did not name all of them
}

func (n *NewDrives) lack() (l drivesLack) {
	d, had := n.Now, map[string]inventory.DiskVolume{}
	for _, v := range n.Had {
		had[v.At] = v
	}
	same := func(a, b inventory.DiskVolume) bool { return a.Size > 0 && a.Size == b.Size && a.Label == b.Label }
	other := map[string]inventory.DiskVolume{} // by the place, a volume that the source did not have there
	var bare []inventory.DiskVolume
	for _, h := range d.Here {
		switch {
		case same(h, had[h.At]):
			delete(had, h.At)
		case h.At == "":
			bare = append(bare, h)
		default:
			other[h.At] = h
		}
	}
	missing := func(v inventory.DiskVolume) bool { _, is := had[v.At]; return is }
	for _, h := range d.Here { // a drive that is there by another letter
		if _, is := other[h.At]; !is {
			continue
		}
		for _, v := range n.Had {
			if missing(v) && same(h, v) {
				l.moved = append(l.moved, driveWords(v, false)+" -> "+h.At)
				delete(had, v.At)
				delete(other, h.At)
				break
			}
		}
	}
	list, asks := map[string]inventory.NotMounted{}, []string{}
	for _, f := range d.NotMounted {
		if list[f.At] = f; f.Dev == "" {
			asks = append(asks, f.At)
		}
	}
	automounts := func(at string) bool {
		for _, a := range asks {
			if at == a || strings.HasPrefix(at, a+"/") {
				return true
			}
		}
		return false
	}
	for _, v := range n.Had {
		if !missing(v) {
			continue
		}
		if _, is := other[v.At]; is { // renamed, or larger
			continue
		}
		at := -1
		for i, h := range bare {
			if at < 0 && same(h, v) {
				at = i
			}
		}
		switch f, listed := list[v.At]; {
		case at >= 0:
			l.bare, bare = append(l.bare, driveWords(v, true)), append(bare[:at:at], bare[at+1:]...)
		case listed && f.OnDemand, automounts(v.At):
		case contains(d.Locked, v.At):
			l.locked = append(l.locked, driveWords(v, true))
		case d.More > 0:
			l.unsure = true
		default:
			l.gone = append(l.gone, driveWords(v, true))
			switch {
			case listed && f.Gone:
				l.lost = append(l.lost, f.Dev)
			case listed:
				l.listed = append(l.listed, v.At)
			case contains(n.ByHand, v.At):
				l.byHand = append(l.byHand, v.At)
			}
		}
	}
	if len(n.Had) == 0 { // of another source this is known all the same
		l.locked = d.Locked
	}
	return l
}

// lacks says it, and what to do; "" where nothing is missing.
func (n *NewDrives) lacks(windows bool) (what, do string, unsure bool) {
	l, d := n.lack(), n.Now
	var offline, fewer string
	if k := len(d.Offline); k == 1 {
		o := inventory.DiskVolume{At: fmt.Sprintf("disk %d", d.Offline[0].Disk), Size: d.Offline[0].Size}
		offline = driveWords(o, true) + " is offline on the new VM. Bring it online in Disk Management"
	} else if k > 1 {
		var disks []string
		for _, o := range d.Offline {
			disks = append(disks, fmt.Sprint(o.Disk))
		}
		offline = "disks " + some(disks) + " are offline on the new VM. Bring them online in Disk Management"
	}
	if d.Disks > 0 && d.Disks < n.Of && !n.Pooled && !d.Pooled {
		fewer = fmt.Sprintf("its system sees %d of %d disks of the new VM. Look on the platform whether a disk of the new VM is missing", d.Disks, n.Of)
	}
	switch {
	case len(l.gone) > 0:
		if what = "not mounted on the new VM: " + some(l.gone); windows {
			what = "missing on the new VM: " + some(l.gone)
		}
		switch {
		case offline != "":
			do = offline
		case fewer != "":
			do = fewer
		case windows && n.Pooled:
			do = "Look in Server Manager there, under Storage Pools"
		case windows:
			do = "Look in Disk Management there"
		case len(l.lost) > 0:
			do = "/etc/fstab there names what the new VM does not have: " + some(l.lost) + `. Run "lsblk" there: it shows the disks that it has`
		case len(l.listed) > 0:
			do = `Run "mount -a" there: it says why`
		case len(l.byHand) > 0:
			do = "Mounted by hand on the old machine: " + some(l.byHand) + ". Mount it again, and add it to /etc/fstab"
		default:
			do = "Mount there what is missing"
		}
	case offline != "" && n.Of > 0:
		what, do, _ = strings.Cut(offline, ". ")
	case len(l.locked) > 0:
		what, do = "locked by BitLocker on the new VM: "+some(l.locked), "Unlock there with the password or the recovery key"
	case len(l.bare) > 0:
		what, do = "without a drive letter on the new VM: "+some(l.bare), oldLetter
	case len(l.moved) > 0:
		what, do = "by another drive letter on the new VM: "+some(l.moved), oldLetter
	case fewer != "":
		what, do, _ = strings.Cut(fewer, ". ")
	}
	return what, do, l.unsure
}

const oldLetter = "Give each its old letter in Disk Management: programs look for it there"

// there says which drives the new VM has, where none is known to be missing; "": nothing
// that is worth a row. unsure: there are more than the report names.
func (n *NewDrives) there(unsure bool) (state, text string) {
	if had := driveNames(n.Had); len(had) > 0 && !unsure {
		return rowChecked, "every drive of the old machine is there: " + some(had)
	}
	d, not := n.Now, []string{}
	has, sees := some(append(driveNames(d.Here), make([]string, d.More)...)), n.Of > 1 && d.Disks >= n.Of
	switch state = rowChecked; {
	case sees && has != "":
		text = fmt.Sprintf("its system sees all %d disks of the new VM, with these drives: %s", n.Of, has)
	case sees:
		text = fmt.Sprintf("its system sees all %d disks of the new VM", n.Of)
	case has != "":
		if text = "its system has these drives: " + has; n.Of != 1 {
			state, text = rowUnknown, text+". Whether it sees every disk is not known"
		}
	}
	for _, l := range d.NotMounted {
		if !l.Gone && !l.OnDemand { // (of a name that nothing has, the adaptation told)
			not = append(not, l.At)
		}
	}
	if text != "" && len(not) > 0 {
		state, text = rowUnknown, text+". In /etc/fstab there, but not mounted: "+some(not)
	}
	return state, text
}

// drivesJudge says in the check's row what is known of them now. m.mu held.
func (m *Manager) drivesJudge(j *Job, now time.Time) {
	c, n := j.Check, j.NewDrives
	r := c.row(rowDisks)
	c.WaitsDrives = ""
	if j.IDEHidden > 0 {
		if n.Now.Disks < n.Of {
			return // the row says already which disks IDE hides
		}
		j.Detail = strings.Replace(j.Detail, ideHiddenNote(j), "", 1)
		j.IDEHidden = 0
	}
	if r != nil && r.State == rowChecked {
		return
	}
	what, do, unsure := n.lacks(m.windowsThere(j))
	state, text := rowLook, what+". "+upperFirst(do)
	switch {
	case what == "" && r == nil && n.Of <= 1 && len(driveNames(n.Had)) <= 1: // one disk with one drive: the system started from it
		return
	case what == "":
		state, text = n.there(unsure)
	case hasRole(j, m.Nodes[j.SourceNode], inventory.RoleCluster):
		state, text = rowUnknown, what+". Another machine of its cluster can have what is missing here"
	case now.Sub(j.newFrom()) < drivesLate:
		state, text = rowUnknown, what+". hcimig looks again"
		c.WaitsDrives = text
	}
	if text == "" {
		return
	}
	m.wayRow(j, rowDisks, state, text, false, trace.F{"disks": n.Now.Disks, "of": n.Of, "had": driveNames(n.Had), "here": driveNames(n.Now.Here)})
}

// drivesSaid takes what the new system says of them, and returns when it is to say it again;
// 0: it need not. m.mu held.
func (m *Manager) drivesSaid(j *Job, in *inventory.Drives, now time.Time) time.Duration {
	c, n, at := j.Check, j.NewDrives, now.UTC()
	switch {
	case in == nil || n == nil: // the program of an older boot image does not know the question
		return 0
	case in.Asked && now.Sub(j.newFrom()) < drivesLate:
		return openAgain
	case in.Asked: // a disk there does not answer: the row stays as it is
		return 0
	}
	n.Now, n.SaidAt = cleanDrives(in), &at
	m.drivesJudge(j, now)
	switch r := c.row(rowDisks); {
	case j.drivesOpen():
		if c.Closed {
			m.checkReopen(j)
		}
		return openAgain
	case r != nil && r.State == rowLook && !c.settled(rowDisks):
		return openAgainLate // the program itself ends after four days
	}
	return 0
}

// drivesOpen: something is missing, and may still come by itself.
func (j *Job) drivesOpen() bool { return j.Check != nil && j.Check.WaitsDrives != "" }

// drivesTick decides when no more is heard of them. m.mu held.
func (m *Manager) drivesTick(j *Job, now time.Time) {
	if j.drivesOpen() && now.Sub(*j.NewDrives.SaidAt) > 2*openAgainLate {
		m.drivesJudge(j, now)
	}
}
