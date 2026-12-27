package inventory

import (
	"fmt"
	"sort"
	"strings"
)

// Software RAID turned into plain disks on the way.
//
// A source that mirrors or stripes its data over several disks itself (an
// md RAID set of Linux, a dynamic volume of Windows) does not need that on
// the new platform, which keeps its own copies of every virtual disk: the
// guest's RAID on top writes everything twice, takes the space twice and
// rebuilds itself at the first start. So by default such a set arrives as
// ONE plain disk that holds what the set held, and the disks it was made
// of are not copied. The source is only read.
//
// The reader says beforehand what that gives (PlainPlan), because the new
// VM is made from the inventory before anything is copied. Whether a
// migration uses it is the job's choice; a reader that sends no plan, or a
// manager that does not ask for it, copies the disks as they are.

// PlainPlan is what the reader can turn, and what the disks are then.
type PlainPlan struct {
	// Disks: the whole list of disks in that case: the source's disks
	// that are still copied (some with Blank parts) and one disk per set
	// that was turned.
	Disks []Disk `json:"disks"`
	// USBDisks: as Machine.USBDisks, with their places among these Disks.
	USBDisks []Disk `json:"usb_disks,omitempty"`
	// Changes: one entry per set that becomes a plain disk.
	Changes []PlainChange `json:"changes,omitempty"`
	// Dropped: disks of the source that are not copied at all then
	// (everything on them belonged to sets that became plain disks).
	Dropped []string `json:"dropped,omitempty"`
	// Kept: sets that are copied as they are all the same, and why.
	Kept []PlainKept `json:"kept,omitempty"`
}

// PlainChange is one set that becomes a plain disk.
type PlainChange struct {
	Set  string   `json:"set"`  // as DiskSet names it: "md RAID set md0 (raid1)"
	Disk string   `json:"disk"` // the plain disk's name in PlainPlan.Disks: "md0"
	Size int64    `json:"size"`
	From []string `json:"from"` // what it was made of: "sdb1", "sdc1"
	// Note: the pre-check's line for this set when it is turned. AsIs: the
	// line of Machine.Notes that says it is copied as it is, which Note
	// takes the place of.
	Note string `json:"note"`
	AsIs string `json:"as_is,omitempty"`
}

// PlainKept is one set that stays software RAID on the new VM.
type PlainKept struct {
	Set string `json:"set"`
	Why string `json:"why"`
}

// PlainDisk says what a disk in PlainPlan.Disks is read from.
type PlainDisk struct {
	Kind string `json:"kind"` // md
	// Dev: the device of the running source that holds the set's content
	// (/dev/md0). Names: its other names there (/dev/md/data), which the
	// source's configuration may use.
	Dev   string   `json:"dev"`
	Names []string `json:"names,omitempty"`
	// ID: the set's own id (md: its UUID as mdadm writes it), "" when it
	// could not be read.
	ID    string `json:"id,omitempty"`
	Level string `json:"level,omitempty"` // raid1, raid5, ...
	// Under: the source disks whose writes are writes to this set.
	Under []string `json:"under,omitempty"`
}

// BlankPart is a part of a disk that is not copied: it arrives as zeros.
type BlankPart struct {
	Name   string `json:"name"` // sdb1
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	Of     string `json:"of,omitempty"` // the plain disk that holds its content now: md0
}

// HasChanges: there is something to turn.
func (p *PlainPlan) HasChanges() bool { return p != nil && len(p.Changes) > 0 }

// Summary: "3 sets: 5 disks become 4", for the one line that offers the
// choice. from: the number of disks copied as they are.
func (p *PlainPlan) Summary(from int) string {
	if !p.HasChanges() {
		return ""
	}
	s := "sets"
	if len(p.Changes) == 1 {
		s = "set"
	}
	return fmt.Sprintf("%d %s: %d disk(s) become %d", len(p.Changes), s, from, len(p.Disks))
}

// AsPlain returns the machine as a migration that turns its software RAID
// into plain disks sees it: the plan's disks (only those named in pick,
// when pick names any), the pre-check lines of the sets that are turned in
// place of those that say "copied as it is", and no warning left for a set
// that no longer travels on several disks. The machine itself is not
// changed. An error when there is no plan to use, or a name in pick is not
// one of the plan's disks: the source is no longer what the migration was
// set up with.
func (m *Machine) AsPlain(pick []string) (*Machine, error) {
	if !m.Plain.HasChanges() {
		return nil, fmt.Errorf("this machine has no software RAID set that can be turned into a plain disk now (its disks: %s)", diskNames(m.Disks))
	}
	c := *m
	c.Disks = nil
	disks, usb := joinUSB(m.Plain.Disks, m.Plain.USBDisks, pick)
	c.USBDisks = usb
	want := map[string]bool{}
	for _, n := range pick {
		if n = strings.TrimSpace(n); n != "" {
			want[strings.ToLower(n)] = true
		}
	}
	found := map[string]bool{}
	for _, d := range disks {
		if len(want) > 0 && !want[strings.ToLower(d.Name)] {
			continue
		}
		found[strings.ToLower(d.Name)] = true
		c.Disks = append(c.Disks, d)
	}
	var missing []string
	for _, n := range pick {
		if n = strings.TrimSpace(n); n != "" && !found[strings.ToLower(n)] {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 || len(c.Disks) == 0 {
		offered := append(append([]Disk(nil), disks...), usb...)
		return nil, fmt.Errorf("the disks of this migration (%s) are not all among what this machine offers now with its software RAID turned into plain disks (%s): missing %s. A RAID set was stopped, removed or changed on the source since the migration was set up",
			strings.Join(pick, ", "), diskNames(offered), strings.Join(missing, ", "))
	}
	c.Disks = OrderBootFirst(c.Disks)
	turned := map[string]bool{}
	swap := map[string]string{}
	for _, ch := range m.Plain.Changes {
		if !found[strings.ToLower(ch.Disk)] {
			continue // its plain disk is not in this migration
		}
		turned[ch.Set] = true
		if ch.AsIs != "" {
			swap[noteKey(ch.AsIs)] = ch.Note
		}
	}
	c.Notes = nil
	for _, n := range m.Notes {
		if r, ok := swap[noteKey(n)]; ok {
			c.Notes = append(c.Notes, r)
			delete(swap, noteKey(n))
			continue
		}
		c.Notes = append(c.Notes, n)
	}
	for _, ch := range m.Plain.Changes {
		if _, left := swap[noteKey(ch.AsIs)]; turned[ch.Set] && (ch.AsIs == "" || left) {
			c.Notes = append(c.Notes, ch.Note)
		}
	}
	for _, k := range m.Plain.Kept {
		c.Notes = append(c.Notes, k.Set+" stays software RAID on the new VM, copied with its disks as it is: "+k.Why)
	}
	c.Sets = nil
	for _, s := range m.Sets {
		if !turned[s.Name] {
			c.Sets = append(c.Sets, s)
		}
	}
	return &c, nil
}

func diskNames(d []Disk) string {
	if len(d) == 0 {
		return "none"
	}
	n := make([]string, len(d))
	for i := range d {
		n[i] = d[i].Name
	}
	return strings.Join(n, ", ")
}

// Clone: a copy of the plan that FollowIDs may change.
func (p *PlainPlan) Clone() *PlainPlan {
	if p == nil {
		return nil
	}
	c := *p
	c.Disks = append([]Disk(nil), p.Disks...)
	c.USBDisks = append([]Disk(nil), p.USBDisks...)
	for i := range c.Disks {
		c.Disks[i].Blank = append([]BlankPart(nil), c.Disks[i].Blank...)
	}
	c.Changes = append([]PlainChange(nil), p.Changes...)
	return &c
}

// FollowIDs keeps a migration's names for its plain disks when the system
// has numbered its sets anew. Linux gives a set that is put together
// without a number of its own (/dev/md/data) the next free one from md127
// down, in the order the sets turn up at that start: after a restart of
// the source "md127" can be another set (seen on the lab, Rocky 9, two
// sets, 2026-12-06). A migration names its disks by those names and pairs
// them with the new VM's disks by their order, so without this the content
// of one set would go to the disk made for another.
//
// ids: the migration's name of each plain disk and the set's own id at the
// time it was set up (PlainDisk.ID). A plain disk whose id is listed gets
// the migration's name whatever the system calls the set now (Path and
// Plain.Dev stay what the system says now: that is what is read), a disk
// that held such a name gets one that came free, and the plain disks stand
// in the order of their names again. moved: one line per set that is
// called otherwise now. An error when a name of the migration now belongs
// to another set and the migration's own set is not there.
// setNameLess orders device names of one kind by their number (md5, md126,
// md127), names of different kinds as text.
func setNameLess(a, b string) bool {
	pa, pb := strings.TrimRight(a, "0123456789"), strings.TrimRight(b, "0123456789")
	if pa != pb || len(pa) == len(a) || len(pb) == len(b) {
		return a < b
	}
	na, nb := strings.TrimLeft(a[len(pa):], "0"), strings.TrimLeft(b[len(pb):], "0")
	if len(na) != len(nb) {
		return len(na) < len(nb)
	}
	return na < nb
}

func (p *PlainPlan) FollowIDs(ids map[string]string) (moved []string, err error) {
	if p == nil || len(ids) == 0 {
		return nil, nil
	}
	if len(p.USBDisks) > 0 {
		// A set on USB can have changed its number with one of the others.
		usb := append([]Disk(nil), p.USBDisks...)
		var every []string
		for i := range usb {
			usb[i].Aside = true
			every = append(every, usb[i].Name)
		}
		p.Disks, _ = joinUSB(p.Disks, usb, every)
		defer func() { p.Disks, p.USBDisks = PartUSB(p.Disks) }()
	}
	byID := map[string]int{}
	for i, d := range p.Disks {
		if d.Plain != nil && d.Plain.ID != "" {
			byID[d.Plain.ID] = i
		}
	}
	var names []string
	for n := range ids {
		names = append(names, n)
	}
	sort.Strings(names)
	target := map[int]string{}
	taken := map[string]bool{}
	for _, name := range names {
		id := ids[name]
		if id == "" {
			continue
		}
		i, ok := byID[id]
		if !ok {
			for _, d := range p.Disks {
				if d.Plain != nil && d.Plain.ID != "" && strings.EqualFold(d.Name, name) {
					return nil, fmt.Errorf("the RAID set this migration copies as %s (its id: %s) is not on this machine now, and what the system calls %s now is another set (id %s). Nothing is read. Start the set again, or remove this machine and set it up again",
						name, id, d.Name, d.Plain.ID)
				}
			}
			continue // not offered now at all: AsPlain says so
		}
		target[i] = name
		taken[strings.ToLower(name)] = true
	}
	var free []string
	for i, name := range target {
		if old := p.Disks[i].Name; !strings.EqualFold(old, name) && !taken[strings.ToLower(old)] {
			free = append(free, old)
		}
	}
	sort.Strings(free)
	rename := map[string]string{}
	for i, d := range p.Disks {
		if d.Plain == nil {
			continue
		}
		if t, ok := target[i]; ok {
			if t != d.Name {
				rename[d.Name] = t
				moved = append(moved, fmt.Sprintf("the RAID set this migration copies as %s is called %s by the system now (the same set by its id %s): read from %s", t, d.Name, d.Plain.ID, d.Path))
			}
			continue
		}
		if taken[strings.ToLower(d.Name)] {
			if len(free) == 0 {
				return nil, fmt.Errorf("the system now calls another RAID set %s, a name this migration uses for a set of its own, and no name is left for it. Nothing is read. Remove this machine and set it up again", d.Name)
			}
			rename[d.Name] = free[0]
			free = free[1:]
		}
	}
	if len(rename) == 0 {
		return nil, nil
	}
	to := func(n string) string {
		if r, ok := rename[n]; ok {
			return r
		}
		return n
	}
	var at []int
	var plain []Disk
	for i := range p.Disks {
		d := &p.Disks[i]
		for k := range d.Blank {
			d.Blank[k].Of = to(d.Blank[k].Of)
		}
		if d.Plain != nil {
			d.Name = to(d.Name)
			at = append(at, i)
			plain = append(plain, *d)
		}
	}
	for i := range p.Changes {
		p.Changes[i].Disk = to(p.Changes[i].Disk)
	}
	// The order the reader lists them in: by name, numbers as numbers
	// (source/mdsets.go: md5 before md126). With the plain order of text
	// a renumbered machine got its disks in another order than the pass
	// before, and that pass's record of what was written fitted none of
	// them (seen on the lab, 2026-12-06: every disk compared in full).
	sort.SliceStable(plain, func(i, j int) bool { return setNameLess(plain[i].Name, plain[j].Name) })
	for k, i := range at {
		p.Disks[i] = plain[k]
	}
	return moved, nil
}

// noteKey: a set's line without its first bracket, which holds what moves
// while the set works ("raid1, 2 of 2 members: sdb1, sdc1; state active").
// The line of the machine's notes and the plan's copy of it come from two
// readings of the system, and a set under writes goes between "active",
// "clean" and "write-pending" all the time: compared word for word the
// two did not match, and a migration that copies the set as a plain disk
// was told it "is copied with its disks" (seen on the lab, 2026-12-07).
func noteKey(s string) string {
	i := strings.Index(s, " (")
	if i < 0 {
		return s
	}
	j := strings.Index(s[i:], ")")
	if j < 0 {
		return s
	}
	return s[:i] + s[i+j+1:]
}
