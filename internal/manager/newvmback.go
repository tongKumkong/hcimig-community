package manager

// A new VM that comes back with another address.
//
// A new VM runs from its memory: after a restart it has no node secret and
// reports in with the key of its boot image and its network cards, which does
// not tell it from a stranger (restartedReceiverJob). Its address did, and
// that is wrong where DHCP gives it another one. Seen on 2026-12-25: a new VM
// that had been off for a while was restarted by hcimig itself, came back
// with another address and was refused as a second machine. "Keep the one
// that reported first" ended in the same refusal, because that one was this
// one, and "recreate" would have thrown away what was copied.
//
// So the job notes that its new VM is expected back (Job.NewVMBack): when
// hcimig restarts it, or when a person says that the machine that claims to
// be the new VM is that VM (claim-take). Whatever else restarts it (the
// platform after a host failure, a person) is asked about. While the bound
// new VM still reports there are two machines, and nothing here applies.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// NewVMBack is Job.NewVMBack: the new VM was restarted and has not reported
// in since. It goes with the report that is taken, or when the run from
// before still asks for work.
type NewVMBack struct {
	// At: when it was restarted: what it reported until then was the run
	// before. Written before the platform is asked, so that a manager that
	// is stopped meanwhile still knows it.
	At time.Time `json:"at"`
	// From: a person said that the machine at this address is the new VM:
	// only that address is taken. "": hcimig restarted it, any address is.
	From string `json:"from,omitempty"`
}

// NewVMAddr is Job.NewVMAddr: the new VM's address changed when it was
// restarted (the last time it did).
type NewVMAddr struct {
	At   time.Time `json:"at"`
	From string    `json:"from"`
	To   string    `json:"to"`
}

// sameHost: a and b (with or without a port) are the same address.
func sameHost(a, b string) bool { return strings.EqualFold(hostOf(a), hostOf(b)) }

// newVMSilent: the new VM bound to j does not run any more as it reported
// last: it is silent, or was restarted after its last report. m.mu held.
func (m *Manager) newVMSilent(j *Job) bool {
	rcv := m.Nodes[j.Receiver]
	return rcv == nil || !rcv.online() || j.NewVMBack != nil && !rcv.LastSeen.After(j.NewVMBack.At)
}

// restarting: hcimig is restarting j's new VM now.
func (j *Job) restarting() bool {
	return j.NewVMBack != nil && j.NewVMBack.From == "" && j.busy != ""
}

// backAt: j's new VM is expected back, and the machine at remote may be it.
// Not one that claimed to be the new VM while that still reported: this one
// is known to be another.
func (j *Job) backAt(remote string) bool {
	b := j.NewVMBack
	if b == nil || b.From != "" && !sameHost(b.From, remote) {
		return false
	}
	return b.From != "" || j.Claimed == nil || !sameHost(j.Claimed.From, remote)
}

// itsBoard: r comes from the VM that rcv, j's new VM, is, by its hardware UUID.
// Not one that claimed to be it while that one still reported (backAt). m.mu held.
func (m *Manager) itsBoard(j *Job, rcv *Node, r *RegisterReq, remote string) bool {
	return sameBoard(rcv, r) && m.idTells(j) && (j.Claimed == nil || !sameHost(j.Claimed.From, remote))
}

// newVMSeen: the new VM asks for work with the identity it had before it was
// to be restarted, so it was not: it is not expected back. m.mu held.
func (m *Manager) newVMSeen(n *Node) {
	if n.Kind != "receiver" || n.JobID == "" {
		return
	}
	if j := m.Jobs[n.JobID]; j != nil && j.NewVMBack != nil && j.Receiver == n.ID && j.busy == "" {
		j.NewVMBack = nil
		m.save()
	}
}

// newVMReturned: j's new VM n was taken back after a restart; it reports from
// remote now. m.mu held; before n has its new address.
func (m *Manager) newVMReturned(j *Job, n *Node, remote string) {
	j.NewVMBack = nil
	if j.Claimed != nil && sameHost(j.Claimed.From, remote) {
		j.Claimed = nil // it was the one that claimed
	}
	if n.Remote == "" || sameHost(n.Remote, remote) {
		return
	}
	a := &NewVMAddr{At: time.Now().UTC(), From: hostOf(n.Remote), To: hostOf(remote)}
	j.NewVMAddr = a
	j.logStep(trace.Info, "bind.address", trace.PhOK, fmt.Sprintf("the new VM was restarted and has another address now: %s, before %s. It is the same VM: what was copied is still on its disks", a.To, a.From), trace.F{"from": a.From, "to": a.To})
}

// claimText: what a person reads on a job whose new VM another machine claims
// to be, and what they can choose. m.mu held.
func (m *Manager) claimText(j *Job) string {
	if !m.newVMSilent(j) || j.Claimed == nil {
		return claimedText
	}
	was, at := "", "an unknown time"
	if rcv := m.Nodes[j.Receiver]; rcv != nil {
		was, at = hostOf(rcv.Remote), clockAt(rcv.LastSeen)
	}
	return fmt.Sprintf(claimedSilentText, orText(was, "?"), at, j.Claimed.addr())
}

// claimedSilentText: the claim comes while the new VM is silent: its address,
// since when it is silent, and the address of the machine that claims.
const claimedSilentText = "The new VM (%s) is not reporting in since %s, and a machine with its network cards and boot image reports from another IP address, %s. " +
	"It is probably the same VM, restarted. Nothing is copied until you choose. Open the new VM's console: " +
	"if it shows that address, say that it is the same VM (what was copied stays). " +
	"If not, start the new VM from the boot image again"

// addr: the address to look for on the VM's console: its own one where that
// is not the one it reports from (behind NAT).
func (c *ClaimNote) addr() string {
	if len(c.IPs) == 0 || containsFold(c.IPs, c.From) {
		return c.From
	}
	return strings.Join(c.IPs, ", ") + " (reported through " + c.From + ")"
}

// takeClaim: a person says that the machine that claims to be j's new VM is
// that VM, restarted. It is bound with its next report, from that address
// only, with the key and the network cards as always. m.mu held.
func (m *Manager) takeClaim(j *Job) error {
	c := j.Claimed
	if !m.newVMSilent(j) {
		return errors.New("the first new VM still reports in, so the machine at " + c.From + " is another one. " + claimedText)
	}
	j.NewVMBack, j.Claimed = &NewVMBack{At: time.Now().UTC(), From: c.From}, nil
	j.logStep(trace.Info, "bind.claimed", trace.PhOK, fmt.Sprintf("a person said that the machine at %s is this migration's new VM, restarted: it is taken with its next report, within about two minutes. What was copied stays; the next copy compares the disks once", c.addr()), trace.F{"from": c.From, "choice": "take"})
	m.save()
	return nil
}
