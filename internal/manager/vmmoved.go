package manager

// A VM that is on another Hyper-V host now.
//
// Its reader runs on one host and finds the VM only there. Updates, balancing
// and maintenance move the VMs of a cluster without a word to hcimig, and the
// first copy of a large VM takes long enough to meet that. Every later copy
// then said that Hyper-V was unable to find a virtual machine, and the only
// way on was to bring the VM back: added on its new host it was another
// source, with another new VM and a first copy from the beginning.
//
// Every host sends the list of its VMs, with their ids, every five minutes.
// When the host a source is read through does not have the VM any more and
// another one has it, the source is read through that one from then on. Its
// reader there is known by the VM's name and network cards, like any reader
// that was started again (findNode), and takes the source's place with its
// migration. That happens when a copy is to start, not at every move: a VM
// that is moved about between two copies costs nothing.
//
// A checkpoint that the copy left on the VM goes with it, and the next copy
// removes it wherever that is: it goes by the name (hyperv.Session). The record
// of what was written since the last copy stays on the old host, so the first
// copy on the new one compares whole disks; it sends only what differs. A
// cutover asked for before makes that copy first (Job.RecordLost).

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// retryWhyMoved: the VM was not on the host its reader runs on
// (transfer.MovedText).
const retryWhyMoved = "moved"

const movedWaits = "waits: the VM is on another Hyper-V host now"

var movedWait = &retryWait{
	why: retryWhyMoved, step: "source.moved", waits: movedWaits, backoff: func(final bool) []time.Duration {
		if final {
			return []time.Duration{time.Minute, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}
		}
		return []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour}
	},
	off:     []time.Duration{time.Minute, time.Minute, 2 * time.Minute},
	still:   "the VM is still not on a Hyper-V host whose agent reports in",
	again:   "run the Hyper-V host command of Add a machine on the host that has the VM now, then try again: this migration goes on there",
	over:    "the VM was found on its new host",
	unheard: "the VM has to be found on its new host",
}

// hostVM: the VM with this id in the last list of a Hyper-V host. known: that
// host reports in and its list came without an error, so that a VM that is not
// in it is not there.
func hostVM(n *Node, id string) (vm *collector.HostVM, known bool) {
	if n == nil || !n.online() {
		return nil, false
	}
	h := collectorStatus(n).Host
	if h == nil || h.ListError != "" || h.ListedAt.IsZero() {
		return nil, false
	}
	for i := range h.VMs {
		if strings.EqualFold(h.VMs[i].ID, id) {
			return &h.VMs[i], true
		}
	}
	return nil, true
}

// isReplica: a VM of that id is, or may be, the copy that Hyper-V Replica
// keeps on a second host. An agent from before 2026-12-24 says only that
// Replica is set up.
func isReplica(v *collector.HostVM) bool {
	if v.ReplicaMode != "" {
		return !strings.EqualFold(v.ReplicaMode, "Primary")
	}
	return strings.Contains(strings.Join(v.Notes, "\n"), "Hyper-V Replica")
}

// movedTo: the other Hyper-V host that has the VM of src now. nil: it is where
// it is read, or the hosts do not say it beyond doubt. The old host itself has
// to say that the VM is gone, and exactly one other that it is there: a VM that
// was imported a second time has the same id too. m.mu held.
func (m *Manager) movedTo(src *Node) (from, to *Connection) {
	if src == nil || src.Kind != "agent" || src.Via == "" || src.VMRef == "" {
		return nil, nil
	}
	c, _, hn, _ := m.readerHost(src)
	if c == nil || c.Kind != "hyperv" {
		return nil, nil
	}
	if vm, known := hostVM(hn, src.VMRef); vm != nil || !known {
		return nil, nil
	}
	for _, o := range m.Conns {
		if o == c || o.Kind != "hyperv" {
			continue
		}
		_, n := m.collectorOf(o)
		vm, _ := hostVM(n, src.VMRef)
		if vm == nil || isReplica(vm) {
			continue
		}
		if to != nil {
			return nil, nil
		}
		to = o
	}
	return c, to
}

// followVM makes the host that has the VM of src now the one it is read
// through. The reader on the old host is locked out and stopped; readerBack
// asks for one on the new host, as for any reader that does not report in.
// m.mu held.
func (m *Manager) followVM(src *Node) {
	from, to := m.movedTo(src)
	if to == nil {
		return
	}
	j := m.jobOfSource(src.ID)
	if j == nil {
		if j = m.Jobs[src.JobID]; j == nil || j.Old.ordered() == nil {
			return // nothing is copied from it: it can be added where it is now
		}
	}
	if copyRuns(j) {
		return // read to its end where it started: on a cluster's shared volume the files are where they were
	}
	if a := m.Accounts[j.Account]; a != nil && a.Role != RoleAdmin && !m.connIn(a, to.Name) {
		if j.movedTold == to.Name {
			return // asked again at every look while the copy waits
		}
		j.movedTold = to.Name
		j.logStep(trace.Warn, "source.moved", trace.PhFail, fmt.Sprintf("the VM is on the Hyper-V host %q now, which the account %s may not use: an administrator gives it that connection, then the copy goes on there", to.Name, a.Name),
			trace.F{"vm": src.VMRef, "from": from.Name, "to": to.Name})
		return
	}
	col, hn := m.collectorOf(from)
	var keep []CollectorVM
	for _, v := range col.VMs {
		if !strings.EqualFold(v.VM, src.VMRef) {
			keep = append(keep, v)
		}
	}
	col.VMs = keep
	m.enqueue(hn, Command{Cmd: "detach", Connection: from.Name, VM: src.VMRef, Options: map[string]string{"moved": "1"}})
	src.Via, src.Conn = to.Collector.Name, to.Name
	// The old reader is not the source any more, whatever it still says; the
	// new one comes from another address (mayReclaim).
	src.Secret, src.NextSecret, src.Remote = proto.NewToken(), "", ""
	src.offAt, src.wasOn = time.Now(), false
	goesOn := "this migration goes on there, with the same new VM. The next copy compares whole disks and sends what differs"
	if j.State == "done" {
		goesOn = "it is shut down there" // (oldoff.go)
	}
	j.logStep(trace.Info, "source.moved", trace.PhOK, fmt.Sprintf("the VM is on the Hyper-V host %q now (it was on %q): %s", to.Name, from.Name, goesOn),
		trace.F{"vm": src.VMRef, "from": from.Name, "to": to.Name, "node_id": src.ID})
	if !j.NoMemo && m.recordTrust(j).Mode != RecordOff && memoReads(j.Memo) == "written" {
		m.recordGone(j, src, true)
	}
	m.save()
}

// movedHere: c, when the VM of src, which is read through another connection, is on
// this Hyper-V host now; else nil. m.mu held.
func (m *Manager) movedHere(src *Node, c *Connection) *Connection {
	if c == nil || c.Kind != "hyperv" {
		return nil
	}
	if _, to := m.movedTo(src); to != c {
		return nil
	}
	return c
}

func copyRuns(j *Job) bool { return j.State == "syncing" || j.State == "cutover" }

// followTo: these VMs (their ids, lower case) are being added on the Hyper-V
// host c. The migration of one that moved there goes on: it is the same
// machine and does not get a second one. later: those whose copy runs at this
// moment, with the job and what to say: they come with their next copy.
// m.mu held.
func (m *Manager) followTo(c *Connection, vms map[string]bool) (later map[string]movedLater) {
	if c.Kind != "hyperv" {
		return nil
	}
	later = map[string]movedLater{}
	for _, n := range m.Nodes {
		id := strings.ToLower(n.VMRef)
		if id == "" || n.Conn == c.Name || !vms[id] {
			continue
		}
		if from, to := m.movedTo(n); to == c {
			if j := m.jobOfSource(n.ID); j != nil && copyRuns(j) {
				later[id] = movedLater{j.ID, fmt.Sprintf("its copy runs through the Hyper-V host %q at this moment, and the migration goes on here with the next one", from.Name)}
			}
		}
		m.followVM(n)
	}
	return later
}

type movedLater struct{ job, text string }

// askHostLists asks the Hyper-V hosts for new lists of their VMs. m.mu held.
func (m *Manager) askHostLists() {
	if time.Since(m.hostListsAsked) < 30*time.Second {
		return // a node that is emptied loses many VMs at once
	}
	m.hostListsAsked = time.Now()
	for _, c := range m.Conns {
		if c.Kind != "hyperv" {
			continue
		}
		if _, n := m.collectorOf(c); n != nil && n.online() {
			m.enqueue(n, Command{Cmd: "list-vms"})
		}
	}
}
