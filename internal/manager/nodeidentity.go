package manager

// Who a node is, and what it may claim to be (round 10, security review).
//
// Round 11 (credentials.go): no credential creates both kinds any more. An
// install code (or the source image's code) creates agents in its account's
// scope until it expires; the new VMs' key admits a receiver only together
// with the MACs of a new VM the manager created that still waits for its
// first report. A new VM is never taken back by name and address: a
// restarted one is admitted again by its image's key and its MACs while
// the bound one is silent, and only from the very address the bound one
// reported from, or when hcimig restarted it or a person says that it is it
// (restartedReceiverJob, newvmback.go); a second machine pauses the job
// (claimProblem). One a person started from the image of its migration is
// taken back by that image's own code (ownimage.go).
//
//   - A node's kind and name are fixed at its first enrolment. Enrolling
//     again (with its own id and secret, or found by name or addresses) as
//     another kind, or a collector / Hyper-V host under another name, is
//     refused and audited.
//   - A collector enrols only with the join code the manager made for
//     exactly that collector (one use, baked into its own image; it may
//     rejoin with it after a restart, as the same node only, while that
//     node is silent and from the network it reported from, or in the same
//     VM: codeReclaim).
//     A Hyper-V host enrols only with a join code made for a Hyper-V host;
//     one made for an account binds only a Hyper-V connection in that
//     account's scope. Re-enrolling otherwise needs the node's own secret.
//   - A known agent found again by its name and addresses (it restarted and
//     lost its secret) is taken back, while it is live or in a job, from the
//     network (/24, /64) it reported from before; from another one only with
//     proof of what it is, or on a person's word (elsewhere.go).
//   - A new VM is bound to a job once: the first node reporting the MACs of
//     the VM the manager created wins; a later claim for a VM already bound
//     is refused, audited and shown on the job as a problem.
//   - Secrets reach a collector only in the answer to a poll that proved its
//     node id and present secret (poll checks again after its wait).
//   - A new collector or Hyper-V host may not take the name of one that is
//     reporting, and a collector is given its connection only when it is
//     that node or enrolled with the code made for that collector.

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// enrolOnlyByCode: kinds the enrollment secret may not create.
func enrolOnlyByCode(kind string) bool {
	return kind == "collector" || kind == "hyperv-host"
}

// codeAdmits: what a join code may enrol. m.mu held.
func codeAdmits(c *JoinCode, r *RegisterReq) error {
	switch {
	case c.For == "collector":
		// A code of a deployment names its collector; one an admin made by
		// hand admits one collector (one use), whose name is then fixed.
		if r.Kind != "collector" || (c.Collector != "" && r.Name != c.Collector) {
			return errEnrol{"code-misuse", "this join code is for a collector" + map[bool]string{true: " (" + c.Collector + ")", false: ""}[c.Collector != ""] + " only"}
		}
	case c.For == "hyperv":
		if r.Kind != "hyperv-host" && r.Kind != "agent" {
			return errEnrol{"code-misuse", "this join code is for a Hyper-V host"}
		}
	case enrolOnlyByCode(r.Kind):
		return errEnrol{"code-misuse", "a " + r.Kind + " enrolls only with the join code made for it"}
	}
	return nil
}

// sameIdentity refuses a node that names another kind (or, for a collector
// or a Hyper-V host, another name) than the one it first enrolled as.
// An agent keeps the name it was first given unless it is a machine started
// from the boot image (its name then comes from its disks). m.mu held.
func (m *Manager) sameIdentity(n *Node, r *RegisterReq, remote string) error {
	if n.Kind != "" && r.Kind != n.Kind {
		why := fmt.Sprintf("this machine enrolled as %s %q and may not enrol again as %s", n.Kind, n.Name, r.Kind)
		m.identityRefused(r, remote, n.ID, why)
		return errEnrol{"identity", why}
	}
	if n.Name != "" && r.Name != n.Name {
		switch {
		case enrolOnlyByCode(n.Kind):
			why := fmt.Sprintf("this %s enrolled as %q and may not enrol again as %q", n.Kind, n.Name, r.Name)
			m.identityRefused(r, remote, n.ID, why)
			return errEnrol{"identity", why}
		case n.Kind == "agent" && r.Machine != nil && r.Machine.BootImage:
			n.Name = r.Name // named from its disks
		case n.Kind == "agent" || n.Kind == "receiver":
			// Kept: the first name stays (the new one is logged).
			m.tr.Event(trace.Info, "enroll", fmt.Sprintf("%s %q now calls itself %q; it keeps its first name", n.Kind, n.Name, r.Name), trace.F{"node_id": n.ID, "said": r.Name})
		}
	}
	return nil
}

// mayReclaim: a known node found again without its secret (by name and
// addresses) is taken back, while it is live or in a job, from the network it
// reported from; from another one as fromElsewhere says. Collectors and
// Hyper-V hosts are found only through their own join code. m.mu held.
func (m *Manager) mayReclaim(n *Node, r *RegisterReq, remote string, s *enrolScope) error {
	if enrolOnlyByCode(n.Kind) && s != nil && s.code != nil {
		return m.codeReclaim(n, r, remote)
	}
	if s != nil && s.how == "receiver-key" {
		// A restarted new VM: its image's key and its MACs, its receiver
		// silent (restartedReceiverJob). Never by name and address alone.
		m.auditNode(remote, "node.reclaimed", n.ID, "", trace.F{"kind": n.Kind, "name": n.Name, "by": "new VM key and MACs"})
		return nil
	}
	if s != nil && s.node == n {
		m.auditNode(remote, "node.reclaimed", n.ID, "", trace.F{"kind": n.Kind, "name": n.Name, "by": "the boot image of its migration", "was": hostOf(n.Remote)})
		return nil
	}
	if n.Kind == "receiver" {
		why := fmt.Sprintf("new VM %q is not taken back by its name and address: if it was recreated, recreate the new VM of its migration", n.Name)
		m.identityRefused(r, remote, n.ID, why)
		return errEnrol{"identity", why}
	}
	if (n.online() || n.JobID != "") && n.Remote != "" && !sameNet(n.Remote, remote) {
		return m.fromElsewhere(n, r, remote, s)
	}
	m.auditNode(remote, "node.reclaimed", n.ID, "", trace.F{"kind": n.Kind, "name": n.Name})
	return nil
}

// codeReclaim: a collector or Hyper-V host that comes back with only its
// join code (its own code: codeAdmits, admit), not its node secret. Once
// enrolled, its standing identity is its node secret; the code takes the
// node back only as a restart would: the node it names is silent (no
// report for 90 seconds) and the claim comes from the network (/24, /64)
// that node reported from, or from the very VM that it is (sameBoard: its
// site's line may have got another address meanwhile). A collector keeps its secret over a restart of
// its program (a file in its memory, cmd/hcimig collector --node-file);
// only a restart of its VM, which starts again from its image, needs the
// code. Every such reclaim is audited and said in the manager's events.
// m.mu held.
func (m *Manager) codeReclaim(n *Node, r *RegisterReq, remote string) error {
	what := "collector"
	if n.Kind == "hyperv-host" {
		what = "Hyper-V host agent"
	}
	if n.online() {
		why := fmt.Sprintf("%s %q is running and reporting from %s: its join code does not take its place. If it was restarted a moment ago, this passes by itself: it counts as stopped 90 seconds after its last report (%d s ago)",
			what, n.Name, hostOf(n.Remote), int(time.Since(n.LastSeen).Seconds()))
		m.identityRefused(r, remote, n.ID, why)
		return errEnrol{"identity", why}
	}
	if n.Remote != "" && !sameNet(n.Remote, remote) && !sameBoard(n, r) {
		why := fmt.Sprintf("%s %q reported from %s; its join code is not accepted from %s. If it was moved to another network, update it (or remove it and deploy it again) from its connection in the console",
			what, n.Name, hostOf(n.Remote), hostOf(remote))
		if n.Kind == "hyperv-host" {
			why = fmt.Sprintf("%s %q reported from %s; its join code is not accepted from %s. If it was moved to another network, run the Hyper-V host command of Add a machine on it again",
				what, n.Name, hostOf(n.Remote), hostOf(remote))
		}
		m.identityRefused(r, remote, n.ID, why)
		return errEnrol{"identity", why}
	}
	m.auditNode(remote, "node.reclaimed", n.ID, "", trace.F{"kind": n.Kind, "name": n.Name, "by": "join code", "was": hostOf(n.Remote)})
	m.tr.Event(trace.Warn, "enroll.reclaimed", fmt.Sprintf("%s %q enrolled again with its join code from %s (it had been silent since %s): it was restarted, or another machine with a copy of its join code took its place. If it was not restarted, remove it and deploy it again",
		what, n.Name, hostOf(remote), n.LastSeen.UTC().Format("2006-01-02 15:04:05 UTC")), trace.F{"node_id": n.ID, "kind": n.Kind, "remote": remote, "was": n.Remote})
	return nil
}

// sameMachineAgain finds the known source an agent installed again belongs
// to when its install command is not the one that enrolled it (an install
// code finds only the nodes it enrolled itself). The lab, 2026-12-10: the
// cutover removed hcimig from a source that was kept, a person went back,
// and the agent installed again with a fresh command enrolled as a NEW
// node; the job stayed bound to the old one and could neither copy nor be
// made again. It is the same source when:
//
//   - both carry the same machine identity (inventory.Machine.MachineID): the
//     hardware UUID and the system's own id. The id that Windows gave itself
//     at setup is in every copy of its disks: alone it counts only together
//     with a network card's MAC address. So does the pair when the disks are
//     others: one finished disk copied to many PCs whose boards all give the
//     same UUID, and the second PC took the place of the first. A new VM that was
//     given the hardware id of its source has the pair too (notItsNewVM); or
//   - the known one is from an agent too old to report it, hcimig was removed
//     from it while it had a migration, and the name and a network card's MAC
//     address are the same (never the name alone); or
//   - both were started from the boot image, which reports no machine identity,
//     and a network card's MAC address and the disks are the same. The lab,
//     2026-12-25: a source started from an image that was downloaded again (each
//     download has a code of its own) became a second source, and its migration
//     waited for the first.
//
// One that still counts as running (online) is found by its identity and a
// network card: the caller waits for it, or asks it (registerWith), and takes
// its place only when it is silent. The lab, 2026-12-25: hcimig was removed
// and installed again within the 90 seconds, and the machine became a second
// source while its migration waited for the first. A copy that runs beside it
// has network cards of its own.
//
// Only a source of the account that made the command, or any for an
// administrator's. An image file is the same source only as sameImage
// says. mayReclaim then checks the network it reports from. m.mu held.
func (m *Manager) sameMachineAgain(r *RegisterReq, s *enrolScope) *Node {
	if r.Kind != "agent" || r.Machine == nil || s == nil || s.how != "code" {
		return nil
	}
	var best *Node
	for _, e := range m.Nodes {
		if e.Kind != "agent" || e.Machine == nil || e.Machine.BootImage != r.Machine.BootImage || s.account != "" && e.Account != s.account || e.MigratedFrom != "" || r.asked[e.ID] {
			continue
		}
		id, card, same := e.Machine.MachineID, sameMACs(e.Machine, r.Machine), false
		switch {
		case r.Machine.BootImage:
			same = card && sameDisks(e.Machine, r.Machine)
		case r.Machine.Platform == "image" || e.Machine.Platform == "image":
			same = e.Name == r.Name && sameImage(e.Machine, r.Machine)
		case id == "":
			same = card && e.Removal != nil && e.Removal.Job != "" && e.Name == r.Name
		case id == r.Machine.MachineID:
			same = (card || !e.online() && strings.HasPrefix(id, "dmi=") && !otherDisks(e.Machine, r.Machine)) && m.notItsNewVM(e, r)
		}
		if !same {
			continue
		}
		// One that a migration still waits for first, then the latest seen.
		if w, b := m.jobOfSource(e.ID) != nil, best != nil && m.jobOfSource(best.ID) != nil; best == nil || w && !b || w == b && e.LastSeen.After(best.LastSeen) {
			best = e
		}
	}
	return best
}

// otherDisks: both name disks by numbers of their own, and none is in both.
func otherDisks(a, b *inventory.Machine) bool {
	same, told := ownDisks(a, b)
	return told && !same
}

// twinSaid: r, which is listed as a source of its own, has the identity of another one.
// m.mu held.
func (m *Manager) twinSaid(r *RegisterReq) {
	if r.Kind != "agent" || r.Machine == nil || !strings.HasPrefix(r.Machine.MachineID, "dmi=") {
		return
	}
	for _, e := range m.Nodes {
		if e.Kind == "agent" && e.Machine != nil && e.Machine.MachineID == r.Machine.MachineID && otherDisks(e.Machine, r.Machine) {
			m.tr.Event(trace.Info, "enroll", fmt.Sprintf("%q has the machine identity of the source %q (last heard from %s), but other disks and another network card: it is a source of its own. Machines made from one disk image, whose boards all give the same number, look like this",
				r.Name, e.Name, clockAt(e.LastSeen)), trace.F{"node": r.Name, "node_id": e.ID})
			return
		}
	}
}

// errEarlier: the machine that enrols is the source node, which reported a
// moment ago and may run still. It is told to ask again: that is no failed try
// of its address.
type errEarlier struct {
	errEnrol
	node  string
	until time.Time // from then on that one counts as stopped
	bye   bool      // it said that it was removed: gone, unless it answers
}

func (e errEarlier) Unwrap() error { return e.errEnrol }

// earlierRuns: the refusal of a machine that is e, while e counts as running.
func earlierRuns(e *Node) error {
	return errEarlier{errEnrol{"agent-earlier", fmt.Sprintf("the hcimig that was on this machine before (%s) reported %d seconds ago and may still run. Nothing has to be done: this one asks again by itself when that one has been silent for 90 seconds, to go on as the same source",
		e.Name, int(time.Since(e.LastSeen).Seconds()))}, e.ID, e.LastSeen.Add(91 * time.Second), !e.online()}
}

// saidBye: n reported a moment ago and then said that it was removed. A machine
// with a copy of its disks (a clone, a test VM) says that with n's id and
// secret, while n runs on: n is asked before its place is taken.
func (n *Node) saidBye() bool {
	return !n.offAt.IsZero() && !n.LastSeen.After(n.offAt) && time.Since(n.LastSeen) < 90*time.Second
}

// poke ends n's open poll: an agent that runs asks for work again at once.
func (n *Node) poke() {
	n.pokedAt = time.Now()
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// earlierAnswers: how long an agent has to answer. One that runs asks for work
// again as soon as its open poll ends.
var earlierAnswers = 5 * time.Second

// answers: the agent of node id still runs: its open poll is ended, and it
// asks for work again, or says something else. Called without the lock.
func (m *Manager) answers(id string) (yes bool) {
	at := time.Now()
	m.locked(func() {
		if n := m.Nodes[id]; n != nil {
			n.poke()
		}
	})
	// Looked at less and less often: a script may install many machines at once.
	for wait := 10 * time.Millisecond; !yes && time.Since(at) < earlierAnswers && !m.closedNow(); wait *= 2 {
		time.Sleep(wait)
		m.locked(func() {
			n := m.Nodes[id]
			yes = n != nil && n.LastSeen.After(at) && n.online()
		})
	}
	return yes
}

// machineAgain says that the agent installed again on r's machine goes on as
// the source n, found by sameMachineAgain. m.mu held.
func (m *Manager) machineAgain(n *Node, r *RegisterReq) {
	what, how := "the hcimig agent installed again on", "the same machine identity (hardware UUID and system id)"
	switch id := n.Machine.MachineID; {
	case r.Machine.BootImage:
		what, how = "the machine started from another boot image as", "the same network card and disks"
	case n.Machine.Platform == "image":
		how = "the same image file on the same computer, not written since"
	case id == "":
		how = "the same name and network card, and hcimig had been removed from it"
	case !strings.HasPrefix(id, "dmi="):
		how = "the same machine identity (the id Windows gave itself at setup) and network card"
	}
	text := fmt.Sprintf("%s %q is source %s (%s): it takes that source's place, with its migrations", what, r.Name, n.ID, how)
	m.tr.Event(trace.Info, "enroll", text, trace.F{"node_id": n.ID, "node": r.Name})
	if j := m.jobOfSource(n.ID); j != nil {
		j.logStep(trace.Info, "enroll", trace.PhOK, text+". The next copy reads the source through it", trace.F{"node_id": n.ID})
	}
}

// sameDisks: b has a disk of a, by what the disk says of itself. Where one of them
// reports nothing of the kind (an older boot image): as many disks, of the same sizes.
// A disk on USB says nothing of the machine it is plugged into; the older image counted
// it among the others.
func sameDisks(a, b *inventory.Machine) bool {
	told := false
	for _, x := range a.Disks {
		for _, y := range b.Disks {
			if x.Place != "" && y.Place != "" {
				if told = true; x.Place == y.Place {
					return true
				}
			}
		}
	}
	return !told && len(a.Disks) > 0 && (sameSizes(a.Disks, b.Disks) || sameSizes(a.Disks, everyDisk(b, false)))
}

func sameSizes(a, b []inventory.Disk) bool {
	n := map[int64]int{}
	for _, d := range a {
		n[d.Size]++
	}
	for _, d := range b {
		if n[d.Size]--; n[d.Size] < 0 {
			return false
		}
	}
	return len(a) == len(b)
}

// sameImage: a and b are the same image file, not written in between. Readers of older
// releases say which computer they run on, and nothing of the file: the image of another
// machine, sent from the same computer, was then written over the first one's new VM (the
// lab, 2026-12-25). What such a reader sends is always a source of its own.
func sameImage(a, b *inventory.Machine) bool {
	return a.Platform == "image" && b.Platform == "image" && a.MachineID == b.MachineID && strings.HasPrefix(a.MachineID, inventory.ImageID)
}

// sourceAgain: an agent installed again, or a reader of a VM its host
// started again (it came without its id and secret), was found as a
// source hcimig knows by its name and network cards, among the nodes its
// install command enrolled before. Its
// migration's record says so, as it does the first time (sameMachineAgain):
// the lab, release 141, saw only "enrolled (id …)" from the second
// install on, because the same command now finds the node itself. m.mu
// held.
func (m *Manager) sourceAgain(n *Node, r *RegisterReq) {
	if n.Kind != "agent" || r.Machine == nil || r.Machine.BootImage {
		return
	}
	j := m.jobOfSource(n.ID)
	if j == nil {
		return
	}
	text := fmt.Sprintf("the hcimig agent installed again on %q is this migration's source again (source %s: the same name and network cards, enrolled before by the same install command). The next copy reads the source through it", r.Name, n.ID)
	via := r.Via
	if via == "" {
		via = n.Via
	}
	if via != "" {
		// A VM read from outside: nothing is installed in it, and nobody
		// installed anything now. Its reader was started again by the
		// host that runs it (the lab, release 143: after the host service
		// started a reader the manager asked for, the trail said "the
		// hcimig agent installed again").
		text = fmt.Sprintf("the reader of %q was started again by %s and is this migration's source again (source %s: the same VM, by its name and network cards). Nothing was installed. The next copy reads the source through it", r.Name, via, n.ID)
	}
	j.logStep(trace.Info, "enroll", trace.PhOK, text, trace.F{"node_id": n.ID})
}

// jobOfSource: the job whose source is node id and that is not finished,
// else nil. m.mu held.
func (m *Manager) jobOfSource(id string) *Job {
	for _, j := range m.Jobs {
		if j.SourceNode == id && j.State != "done" {
			return j
		}
	}
	return nil
}

// adoptWentBack is the safety net behind sameMachineAgain: a source that
// enrolled as a new node, or as an older one for which nothing waits, is given
// a migration that went back and whose own source node is gone or no longer
// reports, when the machine identity recorded at that cutover
// (Job.SrcMachineID) is that node's. Never by name, and never the new VM of a
// migration, which can have its source's hardware id. m.mu held.
func (m *Manager) adoptWentBack(n *Node) {
	if n.Kind != "agent" || n.MigratedFrom != "" || n.Machine == nil || n.Machine.MachineID == "" || n.Machine.BootImage || n.Machine.Platform == "image" && !strings.HasPrefix(n.Machine.MachineID, inventory.ImageID) {
		return
	}
	var its *Job // of several, the one that went back last
	for _, j := range m.Jobs {
		if j.Back == nil || j.State != "failed" || j.FailedStep != stepGoBack || j.SrcMachineID != n.Machine.MachineID || j.Account != n.Account || j.SourceNode == n.ID {
			continue
		}
		old := m.Nodes[j.SourceNode]
		if old != nil && (old.online() || old.Machine != nil && !sameMACs(old.Machine, n.Machine) && otherDisks(old.Machine, n.Machine)) {
			continue
		}
		if its == nil || j.Back.At.After(its.Back.At) {
			its = j
		}
	}
	if its == nil {
		return
	}
	was := its.SourceNode
	if old := m.Nodes[was]; old != nil && old.JobID == its.ID {
		old.JobID = ""
	}
	its.SourceNode, n.JobID = n.ID, its.ID
	its.logStep(trace.Info, "enroll", trace.PhOK, fmt.Sprintf("the hcimig agent installed again on %q has the machine identity this migration's source had at its cutover: it is this migration's source from now on (it was node %s, which no longer reports). The next copy reads the source through it", n.Name, was),
		trace.F{"node_id": n.ID, "was": was})
	m.save()
}

// nameTaken: a new collector or Hyper-V host may not take the name of one
// that is still reporting (its connection follows the name), unless the
// manager made its code for that collector (an update). m.mu held.
func (m *Manager) nameTaken(r *RegisterReq, remote string, s *enrolScope) error {
	if !enrolOnlyByCode(r.Kind) || (s != nil && s.code != nil && s.code.Collector != "" && s.code.Collector == r.Name) {
		return nil
	}
	for _, e := range m.Nodes {
		if e.Kind == r.Kind && e.Name == r.Name && e.online() {
			// The wait is named: an agent stopped a moment ago still
			// counts as running, and an install right after it was refused
			// for a minute without a word why (the lab, 2026-12-07).
			why := fmt.Sprintf("%s %q is running and reporting from %s: another machine may not enrol under its name. If that one was stopped a moment ago, this passes by itself: it counts as stopped 90 seconds after its last report (%d s ago)",
				e.Kind, e.Name, hostOf(e.Remote), int(time.Since(e.LastSeen).Seconds()))
			m.identityRefused(r, remote, e.ID, why)
			return errEnrol{"identity", why}
		}
	}
	return nil
}

// claimProblem: someone claimed to be the new VM of job j. It is a problem
// on the job until the job is cut over. m.mu held.
func (m *Manager) claimProblem(j *Job, r *RegisterReq, remote string) {
	was, silent := j.Claimed, m.newVMSilent(j)
	j.Claimed = &ClaimNote{At: time.Now().UTC(), From: hostOf(remote), Name: r.Name, MACs: r.MACs, IPs: r.IPs, silent: silent}
	if b := j.NewVMBack; b != nil && b.From != "" {
		j.NewVMBack = nil // a person's word was for another address
	}
	if was == nil {
		if j.State == "syncing" {
			// The copy under way stops: until a person chooses, nothing is
			// sent to either machine.
			m.stopPass(j)
		}
		if j.QueuedAt != nil {
			j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = nil, "", "", 0, 0, ""
		}
	}
	if was == nil || was.silent != silent || !sameHost(was.From, remote) {
		// Said once: it tries again by itself, at least every two minutes.
		who, th := "another machine", claimedTextTH
		if silent {
			who, th = "a machine", claimedSilentTextTH
		}
		j.logStep(trace.Error, "bind.claimed", trace.PhFail, fmt.Sprintf("%s claimed to be the new VM of %s (%q from %s): refused. %s",
			who, j.Name, r.Name, hostOf(remote), m.claimText(j)), trace.F{"remote": remote, "macs": r.MACs, "text_th": th})
	}
	m.save()
}

// What a person reads on a job that two machines claim (EN, TH).
const (
	claimedText = "Two machines say that they are the new VM of this migration: nothing is copied until you choose. " +
		"Keep the first one, if you know the other (a clone, a test). If not, create the new VM again: then everything is copied again."
	claimedTextTH = "มีสองเครื่องอ้างว่าเป็น VM ใหม่ของการย้ายนี้ จะไม่คัดลอกจนกว่าคุณจะเลือก " +
		"เก็บเครื่องแรก ถ้ารู้ว่าอีกเครื่องคืออะไร (เช่น clone หรือเครื่องทดสอบ) ถ้าไม่รู้ ให้สร้าง VM ใหม่อีกครั้ง ซึ่งต้องคัดลอกทั้งหมดใหม่"
	claimedSilentTextTH = "VM ใหม่ขาดการติดต่อ และมีเครื่องที่มีการ์ดเครือข่ายและ boot image เดียวกันติดต่อเข้ามาจาก IP อื่น น่าจะเป็น VM เดิมที่รีสตาร์ตแล้วได้ IP ใหม่ จะไม่คัดลอกจนกว่าคุณจะเลือก " +
		"เปิด console ของ VM ใหม่ ถ้าเห็น IP นั้น ให้เลือก เป็น VM เดิม (ข้อมูลที่คัดลอกแล้วยังอยู่) ถ้าไม่ใช่ ให้เริ่มจาก boot image อีกครั้ง"
)

// resolveClaim: a person's choice for a job whose new VM another machine
// claims to be. claim-take: it is the new VM, restarted (takeClaim).
// claim-keep: the bound new VM stays and copying goes on; not when that one
// is silent, because nothing would be kept. claim-recreate: the new VM (only
// the one the manager created for this job) is deleted on the destination and
// created again; it gets new network addresses, so the other machine no
// longer fits. m.mu held; released during the platform calls.
func (m *Manager) resolveClaim(j *Job, choice string) error {
	if j.Claimed == nil {
		return errors.New("no other machine claims to be this machine's new VM")
	}
	switch choice {
	case "claim-take":
		return m.takeClaim(j)
	case "claim-keep":
		if m.newVMSilent(j) {
			return errors.New("there is no running new VM to keep. " + m.claimText(j))
		}
		c := j.Claimed
		j.Claimed = nil
		j.logStep(trace.Info, "bind.claimed", trace.PhOK, fmt.Sprintf("kept the new VM that reported first; the claim from %s was set aside", c.From), trace.F{"from": c.From, "choice": "keep"})
		m.save()
		return nil
	}
	switch j.State {
	case "provisioned", "ready", "synced", "failed":
	default:
		return fmt.Errorf("the new VM cannot be created again now: this machine is %s", stateWords(j.State))
	}
	if j.busy != "" {
		return errBusy(j.busy)
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	rm, ok := drv.(dest.Remover)
	if !ok || drv.Manual() {
		return errors.New("hcimig does not operate this destination: delete the new VM on the platform, create it again from a fresh boot image (the machine's page), then choose to keep it")
	}
	m.traceDriver(drv, j)
	old, kept := j.VM, ""
	if old != nil {
		err := m.platform(j, "deleting the claimed new VM", func() error { return rm.Remove(old) })
		gone := errors.Is(err, dest.ErrVMGone)
		if err != nil && !gone {
			j.logStep(trace.Warn, "bind.claimed", trace.PhFail, "the new VM could not be deleted: "+err.Error(), trace.F{"vmid": old.ID})
			return fmt.Errorf("the new VM could not be deleted: %v", err)
		}
		kept = m.copyDeleted(j, drv, old, copyEarlier, gone)
	}
	if rcv := m.Nodes[j.Receiver]; rcv != nil {
		rcv.JobID = ""
		rcv.switchedOff()
	}
	j.VM, j.Receiver, j.Claimed, j.Passes, j.Made, j.Memo, j.SrcDisks, j.VMCardsOff = nil, "", nil, nil, nil, nil, nil, nil // the memo belongs to the deleted disks
	j.GivenUpSwitched, j.ImageAgain, j.ImageTries = false, nil, 0
	j.NewVMBack, j.NewVMAddr = nil, nil
	m.newJobToken(j, "the claimed new VM was deleted")
	j.State, j.Detail = "new", ""
	j.logStep(trace.Info, "bind.claimed", trace.PhOK, "the claimed new VM was deleted; a new one is created"+kept, trace.F{"choice": "recreate"})
	m.save()
	return m.provisionNow(j)
}

// ClaimNote: a refused claim to be a job's new VM.
type ClaimNote struct {
	At   time.Time `json:"at"`
	From string    `json:"from"`
	Name string    `json:"name,omitempty"`
	MACs []string  `json:"macs,omitempty"`
	// IPs: the machine's own addresses, as it said (behind NAT not From).
	IPs    []string `json:"ips,omitempty"`
	silent bool     // the new VM was silent when it was last said (claimProblem)
}

// identityRefused audits a refused enrolment. m.mu held (or not).
func (m *Manager) identityRefused(r *RegisterReq, remote, nodeID, why string) {
	m.tr.Event(trace.Warn, "enroll", "enrolment refused: "+why, trace.F{"kind": r.Kind, "node": r.Name, "node_id": nodeID, "remote": remote})
	m.auditNode(remote, "node.refused", nodeID, why, trace.F{"kind": r.Kind, "name": r.Name, "macs": r.MACs})
}

// sameNet: two addresses in the same /24 (IPv4) or /64 (IPv6).
func sameNet(a, b string) bool {
	ia, ib := net.ParseIP(hostOf(a)), net.ParseIP(hostOf(b))
	if ia == nil || ib == nil {
		return strings.EqualFold(hostOf(a), hostOf(b))
	}
	if a4, b4 := ia.To4(), ib.To4(); a4 != nil && b4 != nil {
		return a4.Mask(net.CIDRMask(24, 32)).Equal(b4.Mask(net.CIDRMask(24, 32)))
	}
	return ia.Mask(net.CIDRMask(64, 128)).Equal(ib.Mask(net.CIDRMask(64, 128)))
}

// claimedBound: n names the MACs of a job's VM that is bound to another
// node already: refused, audited, a problem on the job. m.mu held.
func (m *Manager) claimedBound(n *Node) bool {
	for _, j := range m.Jobs {
		if j.Receiver == "" || j.Receiver == n.ID || j.VM == nil || j.State == "done" {
			continue
		}
		for _, a := range j.VM.MACs {
			for _, b := range n.MACs {
				if strings.EqualFold(a, b) {
					why := fmt.Sprintf("%q claimed to be the new VM of %s, which is bound already", n.Name, j.Name)
					m.identityRefused(&RegisterReq{Kind: n.Kind, Name: n.Name, MACs: n.MACs}, n.Remote, n.ID, why)
					m.claimProblem(j, &RegisterReq{Name: n.Name, MACs: n.MACs}, n.Remote)
					return true
				}
			}
		}
	}
	return false
}
