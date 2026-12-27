package manager

// Disks that the new VM gets new and empty (inventory/newdisk.go).
//
// The recordings of a camera server or the target of a backup need not always
// move. A person can choose for such a disk that the new VM gets it new and empty,
// when the machine is set up or later, until its cutover. hcimig never chooses that
// by itself, and it refuses it for a disk that the system needs. An agent says so of
// each of its disks (inventory.Disk.NotEmpty). Of a VM that is read through its
// platform it shows later: when its reader opens the disk for a copy, or in the
// settings of the copied system, which the new VM's boot image reads after one. Then
// no cutover begins before the disk is copied (emptyHold).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// KnowsEmptyDisks: a reader describes these disks, and a boot image makes them
// (RegisterReq.Knows, Command.EmptyDisks).
const KnowsEmptyDisks = "empty-disks"

// copied: this migration's copies read that disk of its source.
func (j *Job) copied(name string) bool {
	return (len(j.Disks) == 0 || contains(j.Disks, name)) && !containsFold(j.EmptyDisks, name)
}

// newVMDisks: the disks of its source mc that the new VM of j has, in their order.
func (j *Job) newVMDisks(mc *inventory.Machine) (out []inventory.Disk) {
	for _, d := range jobMachine(j, mc).Disks {
		if len(j.Disks) == 0 || contains(j.Disks, d.Name) {
			out = append(out, d)
		}
	}
	return out
}

// whyNotEmpty: why a disk of src cannot be new and empty (nil: nothing is known that
// speaks against it). place: which of the new VM's disks it is; it starts from the
// first.
func whyNotEmpty(src *Node, place int, d inventory.Disk) *inventory.Need {
	switch {
	case place == 0:
		return &inventory.Need{Why: inventory.NeedStart}
	case !contains(src.Knows, KnowsEmptyDisks):
		return &inventory.Need{Why: inventory.NeedOld}
	case d.NotEmpty != nil:
		return d.NotEmpty
	case d.Encrypted != "":
		return &inventory.Need{Why: inventory.NeedEncrypted, Who: d.Encrypted}
	case d.Plain != nil:
		return &inventory.Need{Why: inventory.NeedJoined, Who: d.Plain.Level}
	}
	return nil
}

// notEmptyText is the refusal of a choice, and the reason why a cutover waits.
func notEmptyText(l []inventory.DiskNeed) string {
	var s []string
	for _, n := range l {
		s = append(s, fmt.Sprintf("disk %s cannot be new and empty on the new VM: %s", n.Disk, n.Text()))
	}
	return strings.Join(s, ". ") + ". Choose to copy it"
}

// checkEmpty refuses a choice of new and empty disks that cannot be. disks: those of
// the new VM, in their order.
func checkEmpty(src *Node, disks []inventory.Disk, empty []string) error {
	var bad []inventory.DiskNeed
	for _, name := range empty {
		at := -1
		for i, d := range disks {
			if strings.EqualFold(d.Name, name) {
				at = i
			}
		}
		if at < 0 {
			return chosenDisksExist([]string{name}, disks)
		}
		if n := whyNotEmpty(src, at, disks[at]); n != nil {
			bad = append(bad, inventory.DiskNeed{Disk: disks[at].Name, Need: *n})
		}
	}
	if len(bad) > 0 {
		return errors.New(notEmptyText(bad))
	}
	return nil
}

// namedDisks: `Hard disk 2 (8.0 TiB)`, for a sentence.
func namedDisks(disks []inventory.Disk, which []string) string {
	var s []string
	for _, d := range disks {
		if containsFold(which, d.Name) {
			s = append(s, fmt.Sprintf("%s (%s)", d.Name, transfer.Human(d.Size)))
		}
	}
	return strings.Join(s, ", ")
}

// emptyMeans says what is to do on these disks after the cutover.
func emptyMeans(disks []inventory.Disk, empty []string) string {
	var shares []string
	for _, d := range disks {
		if containsFold(empty, d.Name) {
			shares = append(shares, d.Shares...)
		}
	}
	s := "Its folders have to be made again by the program that uses it"
	if len(shares) > 0 {
		s += ", and after the cutover by hand those that others reach over the network: " + strings.Join(shares, ", ")
	}
	return s
}

// emptyLine is the record's line for such a choice at set-up.
func emptyLine(disks []inventory.Disk, empty []string) string {
	return "as chosen, the new VM gets " + namedDisks(disks, empty) + " new and empty: what is on it now is not copied. " + emptyMeans(disks, empty)
}

// chosenEmpty is a change of that choice after the set-up, worked out before anything is
// changed: empty is the whole list from now on. m.mu held.
func (m *Manager) chosenEmpty(j *Job, empty []string) (said []string, apply func(), err error) {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil {
		return nil, nil, errors.New("empty_disks: the source is not known now: try again when it is online")
	}
	if j.State == "syncing" {
		return nil, nil, errors.New("empty_disks: a copy of this machine is running. Change this when it has ended, or stop the copy first")
	}
	disks := j.newVMDisks(src.Machine)
	var on, off []string
	for _, d := range disks {
		switch is, was := containsFold(empty, d.Name), containsFold(j.EmptyDisks, d.Name); {
		case is && !was:
			on = append(on, d.Name)
		case was && !is:
			off = append(off, d.Name)
		}
	}
	for _, n := range empty {
		if err := checkEmpty(src, disks, []string{n}); err != nil && !containsFold(j.EmptyDisks, n) {
			return nil, nil, err
		}
	}
	if len(on)+len(off) == 0 {
		return nil, func() {}, nil
	}
	if why := tooOldForEmpty(on, nil, m.Nodes[j.Receiver]); why != "" {
		return nil, nil, errors.New("empty_disks: " + why)
	}
	if len(on) > 0 {
		said = append(said, "the new VM gets "+namedDisks(disks, on)+" new and empty: what is on it now is not copied any more. "+emptyMeans(disks, on))
	}
	if len(off) > 0 {
		said = append(said, namedDisks(disks, off)+" is copied, from the next copy on")
	}
	return said, func() {
		if len(j.Disks) == 0 {
			for _, d := range disks {
				j.Disks = append(j.Disks, d.Name)
			}
		}
		j.EmptyDisks = nil
		var set []transfer.DiskRef // Job.SrcDisks, which has the disks that are copied
		known := map[string]transfer.DiskRef{}
		for _, r := range j.SrcDisks {
			known[strings.ToLower(r.Name)] = r
		}
		for i, r := range transfer.DiskRefs(disks) {
			if containsFold(empty, r.Name) {
				j.EmptyDisks = append(j.EmptyDisks, disks[i].Name)
				continue
			}
			if was, ok := known[strings.ToLower(r.Name)]; ok {
				r = was
			}
			set = append(set, r)
		}
		if len(j.SrcDisks) > 0 && transfer.DisksNamed(j.SrcDisks) {
			j.SrcDisks = set
		} else {
			j.SrcDisks = nil // the next good copy says it anew
		}
		copiedNow := func(l []string) (rest []string) {
			for _, n := range l {
				if j.copied(n) {
					rest = append(rest, n)
				}
			}
			return rest
		}
		if lastCopy(j) != nil {
			j.DisksToCome = append(copiedNow(j.DisksToCome), off...)
		}
		j.emptyNeeds(nil)
		if len(on) > 0 {
			j.LookedAt = nil // whether the copied system needs one of them is looked at again (lookWanted)
		}
	}, nil
}

// emptyNeeds keeps of the disks that are needed those that are to be new and empty, with
// those that were found now, and returns these where they were not known before.
func (j *Job) emptyNeeds(found []inventory.DiskNeed) (added []inventory.DiskNeed) {
	var keep []inventory.DiskNeed
	known := map[string]bool{}
	for _, n := range j.EmptyNeeded {
		if containsFold(j.EmptyDisks, n.Disk) {
			keep = append(keep, n)
			known[strings.ToLower(n.Disk)] = true
		}
	}
	for _, n := range found {
		if k := strings.ToLower(n.Disk); containsFold(j.EmptyDisks, n.Disk) && !known[k] {
			known[k] = true
			keep, added = append(keep, n), append(added, n)
		}
	}
	j.EmptyNeeded = keep
	return added
}

// emptyFound takes a word that disks which were to be new and empty are needed: from the
// copied system's settings (a look at the copied disks), or from the reader that opened
// them. Said once. m.mu held.
func (m *Manager) emptyFound(j *Job, found []inventory.DiskNeed) {
	added := j.emptyNeeds(found)
	if len(added) == 0 {
		return
	}
	why := notEmptyText(added)
	m.logEvent(j, "WARNING: "+why, trace.Event{Level: trace.Warn, Step: "source.empty-disk", Msg: why, F: trace.F{"needed": added}})
	m.save()
}

// emptyHoldView is cutover-check's empty_hold: disks that are to be new and empty and are
// needed. No cutover begins before the choice is another one.
type emptyHoldView struct {
	Why   string               `json:"why"`
	Disks []inventory.DiskNeed `json:"disks"`
	// Size: how large they are. Seconds: about how long the copy of them takes that a
	// cutover then makes first.
	Size    int64   `json:"size"`
	Seconds float64 `json:"seconds,omitempty"`
}

func (j *Job) emptyHoldOf() *emptyHoldView {
	if len(j.EmptyNeeded) == 0 {
		return nil
	}
	v := &emptyHoldView{Why: notEmptyText(j.EmptyNeeded), Disks: j.EmptyNeeded}
	for _, n := range v.Disks {
		for _, d := range j.EmptyAs {
			if d.Name == n.Disk {
				v.Size += d.Size
			}
		}
	}
	v.Seconds = firstCopyTime(j, v.Size).Seconds()
	return v
}

// emptyHold: why no cutover of j can begin for them ("": nothing is in the way).
func (j *Job) emptyHold() string {
	if v := j.emptyHoldOf(); v != nil {
		return v.Why
	}
	return ""
}

// emptySize: how large the disks are that the new VM of j gets new and empty. m.mu held.
func (m *Manager) emptySize(j *Job) (n int64) {
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil && len(j.EmptyDisks) > 0 {
		for _, d := range src.Machine.WithUSB(j.Disks).Disks {
			if containsFold(j.EmptyDisks, d.Name) {
				n += d.Size
			}
		}
	}
	return n
}

// tooOldForEmpty: why no copy of j can be made with its new and empty disks ("": it can):
// the program at one end is from a release that does not know them, and would write another
// disk into their place.
func tooOldForEmpty(empty []string, src, rcv *Node) string {
	switch {
	case len(empty) == 0:
	case rcv != nil && !contains(rcv.Knows, KnowsEmptyDisks):
		return "the boot image that the new VM runs is too old to make disks new and empty. Start the new VM from the boot image again, or choose to copy these disks"
	case src != nil && !contains(src.Knows, KnowsEmptyDisks):
		return "the hcimig program that reads this machine is too old for disks that are to be new and empty. Update it, or choose to copy these disks"
	}
	return ""
}

// comesFirst: disks that no copy has yet: they were new and empty until a person chose to
// have them copied. A cutover makes a copy with them before its final one.
func comesFirst(j *Job) bool {
	return len(j.DisksToCome) > 0 && lastCopy(j) != nil && j.Params["catch_up"] != "off"
}

// firstCopyTime: about how long a first copy of so many bytes takes, as fast as the latest
// copy that read everything (0: not known).
func firstCopyTime(j *Job, bytes int64) time.Duration {
	if p := fullCopy(j); p != nil && p.Compared > 0 {
		return time.Duration(float64(bytes) / float64(p.Compared) * p.Seconds * float64(time.Second))
	}
	return 0
}

// toComeTime: that time for the disks that no copy has yet.
func toComeTime(j *Job) time.Duration {
	var bytes int64
	for _, r := range j.SrcDisks {
		if containsFold(j.DisksToCome, r.Name) {
			bytes += r.Size
		}
	}
	if t := firstCopyTime(j, bytes); t > 0 {
		return t
	}
	return catchUpUnknown
}

// WrittenOver is a disk that is nearly full and of which every copy brings a large part
// again: recordings are written in a circle like that. The machine's page says so, with
// the way to have the disk new and empty.
type WrittenOver struct {
	Disk   string `json:"disk"`
	Day    int64  `json:"day"`    // bytes in a day
	Copies int    `json:"copies"` // how many copies in a row showed it
}

// The part of a disk that is in use, and the part that is written in a day, from which on
// that is said. First values.
const (
	nearlyFull = 0.9
	overADay   = 0.05
)

// noteWrittenOver learns that from the good copy p, where the agent says what lies on a
// disk and that the system does not need it. m.mu held.
func (m *Manager) noteWrittenOver(j *Job, p *Pass, res *transfer.SendResult) {
	src, before := m.Nodes[j.SourceNode], copyBefore(j, p)
	if src == nil || src.Machine == nil || res == nil || p.Final || before == nil || p.Start.Sub(before.Start) < time.Hour {
		return // the last: too short to tell
	}
	days, sent := p.Start.Sub(before.Start).Hours()/24, map[string]int64{}
	for _, d := range res.Disks {
		if d.Disk >= 0 && d.Disk < len(res.Sent) {
			sent[res.Sent[d.Disk].Name] = d.SentBytes
		}
	}
	was := map[string]int{}
	for _, w := range j.WrittenOver {
		was[w.Disk] = w.Copies
	}
	j.WrittenOver = nil
	for i, d := range j.newVMDisks(src.Machine) {
		var size, used int64
		for _, v := range d.Holds {
			size, used = size+v.Size, used+v.Used
		}
		day := int64(float64(sent[d.Name]) / days)
		if size > 0 && float64(used) >= nearlyFull*float64(size) && float64(day) >= overADay*float64(d.Size) && !containsFold(j.DisksToCome, d.Name) && whyNotEmpty(src, i, d) == nil {
			j.WrittenOver = append(j.WrittenOver, WrittenOver{d.Name, day, was[d.Name] + 1})
		}
	}
}
