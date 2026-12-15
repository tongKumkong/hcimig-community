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
// reported from (restartedReceiverJob); a second machine pauses the job
// (claimProblem).
//
//   - A node's kind and name are fixed at its first enrolment. Enrolling
//     again (with its own id and secret, or found by name or addresses) as
//     another kind, or a collector / Hyper-V host under another name, is
//     refused and audited.
//   - A collector enrols only with the join code the manager made for
//     exactly that collector (one use, baked into its own image; it may
//     rejoin with it after a restart, as the same node only, while that
//     node is silent and from the network it reported from: codeReclaim).
//     A Hyper-V host enrols only with a join code made for a Hyper-V host;
//     one made for an account binds only a Hyper-V connection in that
//     account's scope. Re-enrolling otherwise needs the node's own secret.
//   - A known agent or new VM found again by its name and addresses (it
//     restarted and lost its secret) is taken back, while it is live or in a
//     job, only from the network (/24, /64) it reported from before.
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
// addresses) is taken back, while it is live or in a job, only from the
// network it reported from. Collectors and Hyper-V hosts are found only
// through their own join code. m.mu held.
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
	if n.Kind == "receiver" {
		why := fmt.Sprintf("new VM %q is not taken back by its name and address: if it was recreated, recreate the new VM of its migration", n.Name)
		m.identityRefused(r, remote, n.ID, why)
		return errEnrol{"identity", why}
	}
	if (n.online() || n.JobID != "") && n.Remote != "" && !sameNet(n.Remote, remote) {
		why := fmt.Sprintf("%s %q reported from %s; a claim to be it from %s is not accepted", n.Kind, n.Name, hostOf(n.Remote), hostOf(remote))
		m.identityRefused(r, remote, n.ID, why)
		if j := m.Jobs[n.JobID]; j != nil {
			m.claimProblem(j, r, remote)
		}
		return errEnrol{"identity", why}
	}
	m.auditNode(remote, "node.reclaimed", n.ID, "", trace.F{"kind": n.Kind, "name": n.Name})
	return nil
}

// codeReclaim: a collector or Hyper-V host that comes back with only its
// join code (its own code: codeAdmits, admit), not its node secret. Once
// enrolled, its standing identity is its node secret; the code takes the
// node back only as a restart would: the node it names is silent (no
// report for 90 seconds) and the claim comes from the network (/24, /64)
// that node reported from. A collector keeps its secret over a restart of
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
	if n.Remote != "" && !sameNet(n.Remote, remote) {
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
		what, n.Name, hostOf(remote), n.LastSeen.Local().Format("2006-01-02 15:04:05")), trace.F{"node_id": n.ID, "kind": n.Kind, "remote": remote, "was": n.Remote})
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
//   - both carry the same machine identity (inventory.Machine.MachineID:
//     the hardware UUID and the system's own id), or
//   - the known one is from an agent too old to report it, hcimig removed
//     itself from it at a cutover, and the name and a network card's MAC
//     address are the same (never the name alone).
//
// Only a source that is not reporting, in the same account, and never one
// started from the boot image (findNode knows those by their cards).
// mayReclaim then checks the network it reports from. m.mu held.
func (m *Manager) sameMachineAgain(r *RegisterReq, s *enrolScope) *Node {
	if r.Kind != "agent" || r.Machine == nil || r.Machine.BootImage || s == nil || s.how != "code" {
		return nil
	}
	var best *Node
	for _, e := range m.Nodes {
		if e.Kind != "agent" || e.Machine == nil || e.Machine.BootImage || e.online() || e.Account != s.account || e.MigratedFrom != "" {
			continue
		}
		same := false
		switch {
		case r.Machine.MachineID != "" && e.Machine.MachineID != "":
			same = r.Machine.MachineID == e.Machine.MachineID
		case e.Machine.MachineID == "":
			same = e.Removal != nil && e.Removal.Job != "" && e.Name == r.Name && sameMACs(e.Machine, r.Machine)
		}
		if !same {
			continue
		}
		// One that a migration still waits for first, then the latest seen.
		if best == nil || (m.Jobs[e.JobID] != nil) && m.Jobs[best.JobID] == nil || (m.Jobs[e.JobID] != nil) == (m.Jobs[best.JobID] != nil) && e.LastSeen.After(best.LastSeen) {
			best = e
		}
	}
	if best == nil {
		return nil
	}
	how := "the same machine identity (hardware UUID and system id)"
	if !strings.HasPrefix(best.Machine.MachineID, "dmi=") {
		how = "the same machine identity (the id Windows gave itself at setup)"
	}
	if best.Machine.MachineID == "" {
		how = "the same name and network card, and hcimig had removed itself from it at a cutover"
	}
	text := fmt.Sprintf("the hcimig agent installed again on %q is source %s (%s): it takes that source's place, with its migrations", r.Name, best.ID, how)
	m.tr.Event(trace.Info, "enroll", text, trace.F{"node_id": best.ID, "node": r.Name})
	if j := m.jobOfSource(best.ID); j != nil {
		j.logStep(trace.Info, "enroll", trace.PhOK, text+". The next copy reads the source through it", trace.F{"node_id": best.ID})
	}
	return best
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
// enrolled as a new node is given a migration that went back and whose own
// source node is gone or no longer reports, when the machine identity
// recorded at that cutover (Job.SrcMachineID) is the new node's. Never by
// name. m.mu held.
func (m *Manager) adoptWentBack(n *Node) {
	if n.Kind != "agent" || n.Machine == nil || n.Machine.MachineID == "" || n.Machine.BootImage {
		return
	}
	for _, j := range m.Jobs {
		if j.Back == nil || j.State != "failed" || j.FailedStep != stepGoBack || j.SrcMachineID != n.Machine.MachineID || j.Account != n.Account || j.SourceNode == n.ID {
			continue
		}
		old := m.Nodes[j.SourceNode]
		if old != nil && old.online() {
			continue
		}
		was := j.SourceNode
		if old != nil && old.JobID == j.ID {
			old.JobID = ""
		}
		j.SourceNode, n.JobID = n.ID, j.ID
		j.logStep(trace.Info, "enroll", trace.PhOK, fmt.Sprintf("the hcimig agent installed again on %q has the machine identity this migration's source had at its cutover: it is this migration's source from now on (it was node %s, which no longer reports). The next copy reads the source through it", n.Name, was),
			trace.F{"node_id": n.ID, "was": was})
		m.save()
		return
	}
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
	now := time.Now().UTC()
	first := j.Claimed == nil
	j.Claimed = &ClaimNote{At: now, From: hostOf(remote), Name: r.Name, MACs: r.MACs}
	if first {
		if j.State == "syncing" {
			// The copy under way stops: until a person chooses, nothing is
			// sent to either machine.
			m.stopPass(j, false)
		}
		if j.QueuedAt != nil {
			j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = nil, "", "", 0, 0, ""
		}
	}
	j.logStep(trace.Error, "bind.claimed", trace.PhFail, fmt.Sprintf("another machine claimed to be the new VM of %s (%q from %s): refused. %s",
		j.Name, r.Name, hostOf(remote), claimedText), trace.F{"remote": remote, "macs": r.MACs, "text_th": claimedTextTH})
	m.save()
}

// What a person reads on a job that two machines claim (EN, TH).
const (
	claimedText = "Two machines claim to be the new VM of this migration, so copying is paused. " +
		"Choose: keep the new VM that reported first (if the other one is a mistake), or recreate the new VM (the copy starts again on a fresh VM)."
	claimedTextTH = "มีสองเครื่องอ้างว่าเป็น VM ใหม่ของการย้ายนี้ จึงหยุดการคัดลอกไว้ก่อน " +
		"เลือก: ใช้ VM ใหม่เครื่องที่รายงานตัวก่อน (ถ้าอีกเครื่องเป็นความผิดพลาด) หรือสร้าง VM ใหม่อีกครั้ง (การคัดลอกเริ่มใหม่บน VM ใหม่)"
)

// resolveClaim: a person's choice for a job two machines claimed. Keep: the
// bound new VM stays and copying goes on. Recreate: the new VM (only the
// one the manager created for this job) is deleted on the destination and
// created again; it gets new network addresses, so the other machine no
// longer fits. m.mu held; released during the platform calls.
func (m *Manager) resolveClaim(j *Job, recreate bool) error {
	if j.Claimed == nil {
		return errors.New("no other machine claims this job's new VM")
	}
	if !recreate {
		c := j.Claimed
		j.Claimed = nil
		j.logStep(trace.Info, "bind.claimed", trace.PhOK, fmt.Sprintf("kept the new VM that reported first; the claim from %s was set aside", c.From), trace.F{"from": c.From, "choice": "keep"})
		m.save()
		return nil
	}
	switch j.State {
	case "provisioned", "ready", "synced", "failed":
	default:
		return fmt.Errorf("the new VM cannot be recreated while the job is %s", j.State)
	}
	if j.busy != "" {
		return errors.New("the job is busy: " + j.busy)
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	rm, ok := drv.(dest.Remover)
	if !ok || drv.Manual() {
		return errors.New("hcimig does not operate this destination: delete the new VM on the platform, create it again from a fresh image (the job's download), then choose keep")
	}
	m.traceDriver(drv, j)
	old := j.VM
	if old != nil {
		if err := m.platform(j, "deleting the claimed new VM", func() error { return rm.Remove(old) }); err != nil {
			j.logStep(trace.Warn, "bind.claimed", trace.PhFail, "the new VM could not be deleted: "+err.Error(), trace.F{"vmid": old.ID})
			return fmt.Errorf("the new VM could not be deleted: %v", err)
		}
	}
	if rcv := m.Nodes[j.Receiver]; rcv != nil {
		rcv.JobID = ""
		rcv.switchedOff()
	}
	j.VM, j.Receiver, j.Claimed, j.Passes, j.Made, j.Memo, j.SrcDisks = nil, "", nil, nil, nil, nil, nil // the memo belongs to the deleted disks
	m.newJobToken(j, "the claimed new VM was deleted")
	j.State, j.Detail = "new", ""
	j.logStep(trace.Info, "bind.claimed", trace.PhOK, "the claimed new VM was deleted; a new one is created", trace.F{"choice": "recreate"})
	m.save()
	return m.provision(j)
}

// ClaimNote: a refused claim to be a job's new VM.
type ClaimNote struct {
	At   time.Time `json:"at"`
	From string    `json:"from"`
	Name string    `json:"name,omitempty"`
	MACs []string  `json:"macs,omitempty"`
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
