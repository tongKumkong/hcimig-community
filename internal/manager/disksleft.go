package manager

// The disks a migration does not copy.
//
// A job may copy only some of a machine's disks ("Disks to copy"). A disk
// added to the source after that choice was read by nobody and named
// nowhere: the copies went on with the chosen disks and no line said that
// the source now had one more (the lab, 2026-12-10: Hard disk 3 added
// between two copies). That is right for the copy (the new VM was made for
// the chosen disks), but a person must know it to decide.
//
// The job keeps the disks it leaves out (Job.DisksLeft): those not chosen
// when it was set up, which the person saw then, and those a copy found
// since. A disk found new is said once, as a record line of the job; the
// job's "Disks to copy" line names every disk left out. It is not a
// warning that stays: choosing it means adding the machine again.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// chosenDisksExist: every disk a job names must be on the source. A name
// that matches nothing is refused with the names asked for and those the
// source has, not dropped without a word (lab r139: `--disks "Hard disk 9"`
// was refused with "none of the selected disks exist on the source", which
// named neither).
func chosenDisksExist(want []string, have []inventory.Disk) error {
	var missing, names []string
	for _, d := range have {
		names = append(names, fmt.Sprintf("%q (%s)", d.Name, transfer.Human(d.Size)))
	}
	for _, w := range want {
		found := false
		for _, d := range have {
			if strings.EqualFold(w, d.Name) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, fmt.Sprintf("%q", w))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if len(names) == 0 {
		names = []string{"none"}
	}
	what := "none of the selected disks exist on the source"
	if len(missing) < len(want) {
		what = "a selected disk does not exist on the source"
	}
	return fmt.Errorf("%s: asked for %s; the source has %s. Give the disks by these names", what, strings.Join(missing, ", "), strings.Join(names, ", "))
}

// disksNotChosen: the disks of all that are not among keep.
func disksNotChosen(all, keep []inventory.Disk) []transfer.DiskRef {
	var out []transfer.DiskRef
	for _, d := range all {
		chosen := false
		for _, k := range keep {
			if k.Name == d.Name {
				chosen = true
				break
			}
		}
		if !chosen {
			out = append(out, transfer.DiskRef{Name: d.Name, Size: d.Size})
		}
	}
	return out
}

// DisksAtCut is Job.DisksCut: the source's disks when the final copy of
// the cutover started, those copied and those left out. The hand-off
// record and the report name these after the cutover, not what the source
// has by then (the lab, 2026-12-11: a disk removed from the source after
// its cutover vanished from disks_left_out).
type DisksAtCut struct {
	Copied []transfer.DiskRef `json:"copied"`
	// Empty: those that the new VM got new and empty, as chosen (emptydisks.go).
	Empty []EmptyAtCut `json:"empty,omitempty"`
	Left  []DiskLeft   `json:"left,omitempty"`
}

// EmptyAtCut is such a disk. At: its place among the new VM's disks.
type EmptyAtCut struct {
	DiskLeft
	At int `json:"at"`
}

// DiskLeft is a disk of the source that a migration does not copy.
type DiskLeft struct {
	transfer.DiskRef
	// USB: it is on USB, and nobody chose it. Shares: the shared folders on it.
	USB    bool     `json:"usb,omitempty"`
	Shares []string `json:"shares,omitempty"`
}

// freezeDisks records the source's disks as the final copy starts.
// m.mu held.
func (m *Manager) freezeDisks(j *Job, src *Node) {
	if src == nil {
		return
	}
	mc := jobMachine(j, src.Machine)
	if mc == nil {
		return
	}
	c := &DisksAtCut{}
	for _, d := range mc.Disks {
		r := transfer.DiskRef{Name: d.Name, Size: d.Size}
		switch {
		case containsFold(j.EmptyDisks, d.Name):
			c.Empty = append(c.Empty, EmptyAtCut{DiskLeft{DiskRef: r, Shares: d.Shares}, len(c.Copied) + len(c.Empty)})
		case j.copied(d.Name):
			c.Copied = append(c.Copied, r)
		default:
			c.Left = append(c.Left, DiskLeft{DiskRef: r})
		}
	}
	c.Left = append(append(c.Left, usbLeft(mc)...), stayLeft(mc)...)
	j.DisksCut = c
}

// everyDisk: the disks of a machine, or of its reader's plan, with those on USB
// that no migration copies unless it names them.
func everyDisk(mc *inventory.Machine, plain bool) []inventory.Disk {
	own, usb := mc.Disks, mc.USBDisks
	if plain && mc.Plain != nil {
		own, usb = mc.Plain.Disks, mc.Plain.USBDisks
	}
	return append(append([]inventory.Disk(nil), own...), usb...)
}

// usbLeft: the disks on USB that a migration leaves out, mc being the machine as
// it reads it (jobMachine).
func usbLeft(mc *inventory.Machine) []DiskLeft {
	var out []DiskLeft
	for _, d := range mc.USBDisks {
		out = append(out, DiskLeft{transfer.DiskRef{Name: d.Name, Size: d.Size}, true, d.Shares})
	}
	return out
}

// usbLines: the pre-check's lines for those of them that people work with.
func usbLines(mc *inventory.Machine) []string {
	var w []string
	for _, d := range usbLeft(mc) {
		switch n := len(d.Shares); {
		case n == 1:
			w = append(w, fmt.Sprintf("disk %s (%s, on USB) is not copied, and the shared folder %q is on it. Move the folder to a disk that is copied, or connect this disk to the new VM", d.Name, transfer.Human(d.Size), d.Shares[0]))
		case n > 1:
			w = append(w, fmt.Sprintf("disk %s (%s, on USB) is not copied, and %d shared folders are on it: %s. Move them to a disk that is copied, or connect this disk to the new VM", d.Name, transfer.Human(d.Size), n, strings.Join(d.Shares, ", ")))
		}
	}
	return w
}

// usbQuiet: the others of them, for the job's record.
func usbQuiet(mc *inventory.Machine) []string {
	var l []string
	for _, d := range usbLeft(mc) {
		if len(d.Shares) == 0 {
			l = append(l, fmt.Sprintf("%s (%s)", d.Name, transfer.Human(d.Size)))
		}
	}
	return l
}

// usbStays: a migration of all disks that was set up while its reader still
// called a disk on USB one of the machine's own goes on with it: its new VM has a
// disk for it. was, is: the machine as its reader said it before and says it now.
// m.mu held.
func (m *Manager) usbStays(j *Job, was, is *inventory.Machine) {
	if j == nil || j.State == "done" || len(j.Disks) > 0 || len(is.USBDisks) == 0 {
		return
	}
	then, now := jobMachine(j, was), jobMachine(j, is)
	var names, usb []string
	for _, d := range then.Disks {
		for _, u := range now.USBDisks {
			if u.Name == d.Name && (u.Place == d.Place || u.Size == d.Size) {
				usb = append(usb, fmt.Sprintf("%s (%s)", d.Name, transfer.Human(d.Size)))
			}
		}
		names = append(names, d.Name)
	}
	if len(usb) == 0 {
		return
	}
	j.Disks = names
	j.logStep(trace.Info, "source.disks-left", trace.PhOK, "this migration goes on copying "+strings.Join(usb, ", ")+", as it was set up. A migration that is set up now leaves a disk on USB out unless somebody chooses it", trace.F{"disks": names, "usb": usb})
	m.save()
}

// diskLater: a disk left out was added to the source after this
// migration was set up (noteDisksLeft), not left out by choice.
func diskLater(j *Job, name string) bool {
	for _, n := range j.DisksLater {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return saidLater(j, name)
}

// saidLater: the job's record has the line of a copy that found the disk
// added after the set-up (a job of release 141 kept no DisksLater).
func saidLater(j *Job, name string) bool {
	for _, l := range j.Log {
		if i := strings.Index(l, laterAddedWords); i > 0 && strings.Contains(l[:i], name+" (") {
			return true
		}
	}
	return false
}

// diskSplit: the disks a migration copied and those it left out, as the
// hand-off record and the report name them: as they were when the final
// copy started, once it has; before, as the source has them now (mc, nil
// when it is not known).
func diskSplit(j *Job, mc *inventory.Machine) (copied, left []HandoffDisk) {
	if c := j.DisksCut; c != nil {
		for _, d := range c.Copied {
			copied = append(copied, HandoffDisk{Name: d.Name, Bytes: d.Size})
		}
		for _, d := range c.Empty {
			if d.At > len(copied) {
				d.At = len(copied)
			}
			copied = append(copied[:d.At:d.At], append([]HandoffDisk{{Name: d.Name, Bytes: d.Size, Empty: true, Shares: d.Shares}}, copied[d.At:]...)...)
		}
		for _, d := range c.Left {
			left = append(left, d.handoff(diskLater(j, d.Name)))
		}
		return copied, left
	}
	if mc == nil {
		return nil, nil
	}
	have := map[string]bool{}
	for _, d := range mc.Disks {
		have[strings.ToLower(d.Name)] = true
		if len(j.Disks) > 0 && !contains(j.Disks, d.Name) {
			left = append(left, HandoffDisk{Name: d.Name, Bytes: d.Size, Later: diskLater(j, d.Name)})
			continue
		}
		h := HandoffDisk{Name: d.Name, Bytes: d.Size}
		if containsFold(j.EmptyDisks, d.Name) {
			h.Empty, h.Shares = true, d.Shares
		}
		copied = append(copied, h)
	}
	for _, d := range append(usbLeft(mc), stayLeft(mc)...) {
		have[strings.ToLower(d.Name)] = true
		left = append(left, d.handoff(false))
	}
	if j.State == "done" {
		// Cut over before the disks were kept at the cutover: a disk left
		// out that the source no longer has is named all the same.
		for _, d := range j.DisksLeft {
			if !have[strings.ToLower(d.Name)] {
				left = append(left, HandoffDisk{Name: d.Name, Bytes: d.Size, Later: diskLater(j, d.Name)})
			}
		}
	}
	return copied, left
}

// disksAdded: the disks among those left out that the source got after the set-up: no copy
// has them, and nobody chose that.
func disksAdded(left []HandoffDisk) (out []HandoffDisk) {
	for _, d := range left {
		if d.Later {
			out = append(out, d)
		}
	}
	return out
}

// disksAddedTo: those of j. m.mu held.
func (m *Manager) disksAddedTo(j *Job) []HandoffDisk {
	var mc *inventory.Machine
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil {
		mc = jobMachine(j, src.Machine)
	}
	_, left := diskSplit(j, mc)
	return disksAdded(left)
}

// rowAdded: the check's row, and the report's statement, for such disks. No other machine
// waits for it (wayRows).
const rowAdded = "added-disk"

// addedRowBegin puts the row into the check after the cutover. m.mu held.
func (m *Manager) addedRowBegin(j *Job, now time.Time) {
	if l := m.disksAddedTo(j); len(l) > 0 {
		j.Check.set(rowAdded, rowLook, "not on the new VM: "+disksSaid(l)+", added to the source after this machine was set up. Copy what is needed from there before the old machine is deleted", now)
	}
}

// disksSaid: disks in words, by name and size.
func disksSaid(l []HandoffDisk) string {
	var out []string
	for _, d := range l {
		out = append(out, d.Name+" ("+transfer.Human(d.Bytes)+")")
	}
	return strings.Join(out, ", ")
}

func (d DiskLeft) handoff(later bool) HandoffDisk {
	return HandoffDisk{Name: d.Name, Bytes: d.Size, Later: later, USB: d.USB, Shares: d.Shares}
}

// noteUnusedDisks: the new VM's disks that a good copy did not write. The
// new VM is made at set-up with a disk for each source disk to copy; a
// disk the source lost before the first good copy is not read by any copy
// (the disk set is held to what the first good copy read), and its disk on
// the new VM stays empty. The lab, release 144: vmware-11's new VM had an
// unused 1 GiB second disk (/dev/vdb) and the job's lines, the forecast and
// the report named only Hard disk 1. Said once (again when it changes) and
// kept for the report; nothing is deleted. m.mu held.
func (m *Manager) noteUnusedDisks(j *Job, res *transfer.SendResult) {
	rcv := m.Nodes[j.Receiver]
	if res == nil || len(res.Targets) == 0 || rcv == nil || len(rcv.DiskMB) <= len(res.Targets)+len(res.Empty) {
		if res != nil && len(res.Targets) > 0 && rcv != nil && len(rcv.DiskMB) > 0 {
			j.UnusedDisks = nil
		}
		return
	}
	left := append([]int64(nil), rcv.DiskMB...)
	written := append([]transfer.TargetInfo(nil), res.Targets...)
	for _, d := range res.Empty { // the new VM gets these new and empty: made for them
		written = append(written, transfer.TargetInfo{Size: d.Size})
	}
	for _, t := range written {
		for i, mb := range left {
			if mb == t.Size>>20 {
				left = append(left[:i], left[i+1:]...)
				break
			}
		}
	}
	var unused []int64
	for _, mb := range left {
		unused = append(unused, mb<<20)
	}
	if len(unused) != len(rcv.DiskMB)-len(written) {
		return // the sizes do not tell which (another size than reported)
	}
	same := len(unused) == len(j.UnusedDisks)
	for i := range unused {
		if same && unused[i] != j.UnusedDisks[i] {
			same = false
		}
	}
	j.UnusedDisks = unused
	if same {
		return
	}
	var sizes, read []string
	for _, b := range unused {
		sizes = append(sizes, transfer.Human(b))
	}
	for _, d := range res.Sent {
		read = append(read, d.Name)
	}
	j.logStep(trace.Info, "destination.disks", trace.PhOK, fmt.Sprintf("the new VM has %d disk(s) that no copy writes (%s): it was made with them at set-up for a disk the source no longer has, and the copies read only %s. They stay empty on the new VM; hcimig deletes nothing: remove them on its platform if they are not wanted",
		len(unused), strings.Join(sizes, ", "), strings.Join(read, ", ")), trace.F{"unused_bytes": unused, "copied": read})
}

// laterAddedWords is in the line a copy writes for a disk added after the
// set-up (noteDisksLeft); release 141 wrote it too, but kept no DisksLater.
const laterAddedWords = ", added since this migration was set up"

// laterFromLog: a job set up before release 142 kept the disks a copy
// found added later in DisksLeft only, with the ones left out at the
// set-up: such a disk was shown as "Not copied, as chosen". Its record
// line says which ones were found later; they are marked so (DisksLater).
func laterFromLog(j *Job) {
	for _, d := range j.DisksLeft {
		if !hasName(j.DisksLater, d.Name) && saidLater(j, d.Name) {
			j.DisksLater = append(j.DisksLater, d.Name)
		}
	}
}

func hasName(l []string, name string) bool {
	for _, n := range l {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

func dropName(l []string, name string) []string {
	var out []string
	for _, n := range l {
		if !strings.EqualFold(n, name) {
			out = append(out, n)
		}
	}
	return out
}

// noteDisksLeft takes what a copy says it left out. A disk the job did not
// know is said once. m.mu held.
func (m *Manager) noteDisksLeft(j *Job, res *transfer.SendResult) {
	if res == nil || len(j.Disks) == 0 {
		return
	}
	laterFromLog(j)
	known := map[string]int{}
	for i, d := range j.DisksLeft {
		known[strings.ToLower(d.Name)] = i + 1
	}
	inLeft := map[string]bool{}
	for _, d := range res.Left {
		inLeft[strings.ToLower(d.Name)] = true
	}
	// A disk left out that the source no longer has (the copy did not
	// name it, and the source's inventory has no disk by that name): kept
	// as gone, so that a disk added later under the same name (VMware
	// numbers a new disk with the free name) is said as added, not taken
	// for the one left out before (the lab, release 144: a disk added
	// again got no line at all).
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil && len(src.Machine.Disks) > 0 {
		have := map[string]bool{}
		for _, d := range jobMachine(j, src.Machine).Disks {
			have[strings.ToLower(d.Name)] = true
		}
		for _, d := range j.DisksLeft {
			k := strings.ToLower(d.Name)
			if !inLeft[k] && !have[k] && !hasName(j.DisksGone, d.Name) {
				j.DisksGone = append(j.DisksGone, d.Name)
				j.logStep(trace.Info, "source.disks-left", trace.PhOK, fmt.Sprintf("%s (%s), which this migration does not copy, is no longer on the source", d.Name, transfer.Human(d.Size)), trace.F{"gone": d.Name})
			}
		}
	}
	// Only added to: a reader older than this does not say what it left
	// out, and its silence must not make the next one's disks look new.
	var added []string
	for _, d := range res.Left {
		k := strings.ToLower(d.Name)
		i := known[k]
		switch {
		case i == 0:
			known[k] = len(j.DisksLeft) + 1
			j.DisksLeft = append(j.DisksLeft, d)
		case hasName(j.DisksGone, d.Name) || d.ID != "" && j.DisksLeft[i-1].ID != "" && d.ID != j.DisksLeft[i-1].ID:
			// Gone and here again, or another disk by the same name: a
			// disk added since, whatever was left out under that name.
			j.DisksLeft[i-1] = d
			j.DisksGone = dropName(j.DisksGone, d.Name)
		default:
			continue
		}
		if !diskLater(j, d.Name) {
			j.DisksLater = append(j.DisksLater, d.Name)
		}
		added = append(added, fmt.Sprintf("%s (%s)", d.Name, transfer.Human(d.Size)))
	}
	if len(added) == 0 {
		return
	}
	msg := fmt.Sprintf("the source has %s, added since this migration was set up: it is not copied, because this migration copies only the disks chosen then (%s). To copy it too, remove this migration and add the machine again with that disk chosen",
		strings.Join(added, ", "), strings.Join(j.Disks, ", "))
	j.logStep(trace.Info, "source.disks-left", trace.PhOK, msg, trace.F{"not_copied": added, "chosen": j.Disks})
}
