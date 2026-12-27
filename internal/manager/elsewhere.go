package manager

// A known machine that comes back from another network.
//
// A machine that was started from the boot image, a reader of a VM and an agent
// that was installed again come without the id and the secret they had: they are
// found by their network cards. Everybody in their network sees those, so one
// with a migration was taken back only from the network (/24, /64) that it had
// reported from.
//
// At another site that network is the public address of the site's line. A line
// gets another one after a power cut, a restart of its router, a change of the
// provider. From then on the machine was refused at every start: "install hcimig
// on it while it is in the network it was in, or delete its migration first".
// The one cannot be done, the other throws a first copy of days away. It met a
// server that was started from its stick again after a power cut, one that was
// carried to the head office for its last copy, and every VM that the site's
// Hyper-V host or collector reads, because a reader comes anew each time that it
// is started.
//
// So it counts what the machine says of itself that its network does not see
// (proof): the number of its board, of one of its disks, the identity of its
// system. A reader is vouched for by the host or collector that started it. With
// that, a silent machine is taken back from any address. Where a machine says
// nothing of the kind (an older boot image in a VM whose platform gives its disks
// no numbers), a person is asked on the page of its migration and nothing is lost.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// SrcElsewhere is Job.SrcElsewhere: a machine with the source's network card asks
// from another network to go on as the source, and nothing that it says of itself
// shows that it is the source. A person knows (source-take).
type SrcElsewhere struct {
	At   time.Time `json:"at"`            // when it asked last
	From string    `json:"from"`          // its address
	Was  string    `json:"was,omitempty"` // the one the source reported from
	Name string    `json:"name,omitempty"`
	IPs  []string  `json:"ips,omitempty"` // its own ones (behind NAT not From)
	// Taken: a person said that it is the source: it is taken when it asks again,
	// from that network (as one that reported from there would be).
	Taken *time.Time `json:"taken,omitempty"`
}

const (
	// elsewhereAsks: how soon such a machine asks again. Somebody who has just said
	// that it is the source watches the page.
	elsewhereAsks = 20 * time.Second
	// elsewhereGone: one that has not asked for so long has another address again, or
	// is off. What a person said of it does not keep another one from being shown.
	elsewhereGone = 2 * time.Minute
)

// sameBoard: r comes from the very hardware (or VM) that n is, by the firmware's
// UUID: it stays over a restart, and only the machine itself and its platform see it.
// An agent names it in the machine's identity.
func sameBoard(n *Node, r *RegisterReq) bool {
	of := func(board string, mc *inventory.Machine) string {
		if board == "" && mc != nil {
			board = hardwareUUID(mc)
		}
		return strings.ToLower(board)
	}
	b := of(r.Board, r.Machine)
	return b != "" && of(n.Board, n.Machine) == b && inventory.UsableUUID(b)
}

// ownDisks: a and b have a disk in common, by what it says of itself (Disk.OwnID).
// told: each of them has disks that say something.
func ownDisks(a, b *inventory.Machine) (same, told bool) {
	ids := map[string]bool{}
	for _, d := range a.Disks {
		if id := d.OwnID(); id != "" {
			ids[id] = true
		}
	}
	for _, d := range b.Disks {
		if id := d.OwnID(); id != "" {
			told = told || len(ids) > 0
			same = same || ids[id]
		}
	}
	return same, told
}

// proof is what shows that the source which asks (r) is n, apart from what others
// in its network see of it: "" for nothing.
func proof(n *Node, r *RegisterReq) string {
	a, b := n.Machine, r.Machine
	if a == nil || b == nil {
		return ""
	}
	if a.Platform == "image" || b.Platform == "image" {
		if sameImage(a, b) {
			return "the same image file on the same computer"
		}
		return ""
	}
	if !sameMACs(a, b) {
		return ""
	}
	if sameBoard(n, r) {
		return "the same network card and hardware UUID"
	}
	if same, _ := ownDisks(a, b); same {
		return "the same network card and disk"
	}
	if b.MachineID != "" && a.MachineID == b.MachineID {
		return "the same network card and machine identity"
	}
	return ""
}

// fromElsewhere: whether the machine at remote, which was found as the source n by
// its name or network cards, is taken for it although it comes from another network
// than n did. m.mu held.
func (m *Manager) fromElsewhere(n *Node, r *RegisterReq, remote string, s *enrolScope) error {
	was, from, by := hostOf(n.Remote), hostOf(remote), ""
	j := m.jobOfSource(n.ID)
	// Refused, with what to do instead. Said once for an address: it asks again
	// every two minutes.
	refuse := func(why string) error {
		why = fmt.Sprintf("hcimig knows a machine with this name and network card: %s, which reported from %s. ", n.Name, was) + why
		if n.elsewhere != from {
			n.elsewhere = from
			m.identityRefused(r, remote, n.ID, why)
		}
		return errEnrol{"source-other", why}
	}
	switch {
	case s != nil && s.how == "child":
		// The code was made for this host or collector, which proved who it is.
		by = "its reader was started by " + s.code.ParentName
	case n.online() && !r.asked[n.ID]:
		return earlierRuns(n) // it may be the one before its restart: asked first
	case n.online():
		if r.Machine != nil && r.Machine.BootImage {
			return refuse("That one runs, so this is another one. To copy this one too, start it from a new boot image (Add a machine)")
		}
		return refuse("hcimig runs there already. If this is a copy of that machine that is to be migrated too, install hcimig on it with a new command (Add a machine)")
	default:
		if by = proof(n, r); by != "" && m.notItsNewVM(n, r) {
			break
		}
		if j == nil {
			return refuse("Its migration is finished, and nothing this one says of itself shows that it is the same machine. To copy it again, remove the finished migration in hcimig first")
		}
		if e := j.SrcElsewhere; e == nil || e.Taken == nil || !sameNet(e.From, remote) {
			return m.askElsewhere(j, n, r, remote)
		}
		by = "a person said that it is the same machine"
	}
	n.elsewhere = ""
	m.auditNode(remote, "node.reclaimed", n.ID, "", trace.F{"kind": n.Kind, "name": n.Name, "by": by, "was": was})
	if j != nil {
		j.logStep(trace.Info, "enroll", trace.PhOK, fmt.Sprintf("the source reports from another address now: %s, before %s (%s). What was copied stays", from, was, by),
			trace.F{"node_id": n.ID, "from": was, "to": from})
	}
	return nil
}

// askElsewhere puts the question on the page of the migration. The machine is told
// what it waits for, and asks again. m.mu held.
func (m *Manager) askElsewhere(j *Job, n *Node, r *RegisterReq, remote string) error {
	e := &SrcElsewhere{At: time.Now().UTC(), From: hostOf(remote), Was: hostOf(n.Remote), Name: r.Name, IPs: r.IPs}
	why := fmt.Sprintf("hcimig knows this machine from another address (%s). If it is the same machine, somebody has to say so in hcimig, on the page of %s: \"It is the same machine\". This one asks again by itself", e.Was, j.Name)
	was := j.SrcElsewhere
	if was != nil && was.Taken != nil && time.Since(was.last()) < elsewhereGone {
		return errEnrol{"source-elsewhere", why} // a person has answered for another one, which is awaited
	}
	j.SrcElsewhere = e
	if was == nil || !sameHost(was.From, remote) {
		j.logStep(trace.Warn, "enroll", trace.PhSkip, fmt.Sprintf("a machine with the source's network card reports from %s, before it was %s, and nothing it says of itself shows that it is the source: a person has to say whether it is", e.addr(), e.Was),
			trace.F{"node_id": n.ID, "remote": remote})
		m.identityRefused(r, remote, n.ID, why)
		m.save()
	}
	return errEnrol{"source-elsewhere", why}
}

// last: when it asked last, or a person answered.
func (e *SrcElsewhere) last() time.Time {
	if e.Taken != nil && e.Taken.After(e.At) {
		return *e.Taken
	}
	return e.At
}

// addr is the address to look for on that machine's screen.
func (e *SrcElsewhere) addr() string { return (&ClaimNote{From: e.From, IPs: e.IPs}).addr() }

// takeElsewhere is the job action source-take: a person says that the machine that
// asks from another network is j's source. m.mu held.
func (m *Manager) takeElsewhere(j *Job) error {
	e := j.SrcElsewhere
	if e == nil {
		return errors.New("no machine asks from another network to go on as this migration's source any more")
	}
	if n := m.Nodes[j.SourceNode]; n != nil && n.online() {
		return errors.New("the source reports in, so the machine at " + e.From + " is another one")
	}
	now := time.Now().UTC()
	e.Taken = &now
	j.logStep(trace.Info, "enroll", trace.PhOK, fmt.Sprintf("a person said that the machine at %s is this migration's source: it is taken when it asks again, within about half a minute", e.addr()), trace.F{"from": e.From, "choice": "take"})
	m.save()
	return nil
}

// elsewhereAsked: j waits for that word. m.mu held.
func (m *Manager) elsewhereAsked(j *Job) bool {
	e := j.SrcElsewhere
	n := m.Nodes[j.SourceNode]
	return e != nil && e.Taken == nil && j.State != "done" && (n == nil || !n.online())
}

// elsewhereTick ends a question nobody needs to answer any more: the source reports,
// the migration is over, or the machine that asked was switched off. m.mu held.
func (m *Manager) elsewhereTick() {
	for _, j := range m.Jobs {
		e := j.SrcElsewhere
		if e == nil {
			continue
		}
		n := m.Nodes[j.SourceNode]
		if j.State == "done" || n != nil && n.online() || time.Since(e.last()) > refusedFor {
			j.SrcElsewhere = nil
			m.save()
		}
	}
}
