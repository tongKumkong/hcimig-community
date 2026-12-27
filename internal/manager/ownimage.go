package manager

// The boot image of one migration. A person downloads it (GET
// /dl/site.iso?job=) for the new VM they make by hand, or for a physical
// server; its code admits that one machine and nothing else.
//
// Such a machine runs from its memory: after a start it has nothing but the
// code of the image it was started from. Until 2026-12-25 it never came back.
// Started from the image it had, it was refused at its first question (hRoleOn)
// and "by its name and address"; started from one downloaded since, which the
// page asks for after an update of the manager, because "the new VM of this
// migration has reported in already" (the lab). Only the job could be deleted,
// with all that was copied.
//
// It is taken back now as a new VM is that hcimig made: what was copied stays,
// the next copy compares once in full (receiverRun), the secret of its earlier
// start ends. Not while the one that reported before still does: then two
// machines run. A machine with other network cards takes the place of the
// earlier one only when a person means it to and nothing can be overwritten:
// with an image downloaded after that one went silent, and empty disks.

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// freshImage: the way out of most refusals below.
const freshImage = "download its boot image again on the machine's page and start it from that one"

// errOwnImage: a machine with the right image of job, not taken because of the
// new VM that the migration has. It is no guess: it does not count toward the
// lockout of its address, which would keep it away for up to 15 minutes after
// a person has put it right.
type errOwnImage struct {
	errEnrol
	job *Job
	why string
	// wait: after that long a try can end otherwise by itself (0: a person
	// has to do something first).
	wait time.Duration
	// passing: most likely the new VM itself, back from a restart.
	passing bool
}

func (e errOwnImage) Unwrap() error { return e.errEnrol }

// RefusedVM (Job.NewVMRefused): a machine with the migration's boot image asks
// to be its new VM and is not taken. Gone when one is, or when none asks.
type RefusedVM struct {
	At   time.Time       `json:"at"` // its last try
	From string          `json:"from"`
	Text string          `json:"text"` // that, why, and what to do
	said map[string]bool // the texts that are in the record already
}

// refusedFor: so long after its last try a refused machine is gone (it tries
// at least every two and a half minutes).
const refusedFor = 10 * time.Minute

// ownImageScope: what the image with code c admits for its migration j. A
// machine that comes back is scope.node, its record from before. m.mu held.
func (m *Manager) ownImageScope(c *JoinCode, j *Job, r *RegisterReq, remote string) (*enrolScope, error) {
	was := m.Nodes[j.Receiver]
	if was == nil {
		// None is bound yet. This one may have asked before (its disks hold
		// data, so a person has to choose it) and was started again since.
		for _, id := range c.Nodes {
			if n := m.Nodes[id]; n != nil && sameCards(j, n, r) {
				was = n
			}
		}
	}
	refuse := func(reason, why string) errOwnImage {
		return errOwnImage{errEnrol: errEnrol{reason, "not taken as the new VM of " + j.Name + ": " + why}, job: j, why: why}
	}
	had := was != nil && c.has(was.ID)
	switch {
	case !had && c.Uses >= c.MaxUses:
		return nil, refuse("code-used", "this boot image was used before, by another machine. If this one is to be the new VM, "+freshImage)
	case !had && !m.now().Before(c.Expires):
		return nil, refuse("code-expired", fmt.Sprintf("this boot image is too old (it is good for %d days): %s", int(jobCodeLife/(24*time.Hour)), freshImage))
	}
	scope := &enrolScope{how: "code", code: c, job: j, node: was, match: func(e *Node) bool { return c.has(e.ID) }}
	if was == nil {
		return scope, nil
	}
	if was.online() {
		e := refuse("code-used", fmt.Sprintf("%s (%s), which was started from this migration's boot image before, still reports. If this is that machine, started again, it is taken by itself 90 seconds after its last report. If two machines run, switch off the one that is not to be the new VM", was.Name, hostOf(was.Remote)))
		if was.claimAt.IsZero() || time.Since(was.claimAt) > 10*time.Minute {
			was.claimAt = time.Now()
		}
		e.passing = !was.askedAt.After(was.claimAt)
		e.wait = 91*time.Second - time.Since(was.LastSeen)
		return nil, e
	}
	if sameCards(j, was, r) {
		if had && was.Remote != "" && !sameNet(was.Remote, remote) && !(sameBoard(was, r) && m.idTells(j)) {
			// Its code was used already: good for a restart where it ran, as
			// a collector's is (codeReclaim).
			return nil, refuse("code-used", fmt.Sprintf("it reported from %s before, and this boot image was used there already. If the new VM was moved to another network, %s", hostOf(was.Remote), freshImage))
		}
		return scope, nil
	}
	it := &Node{DiskMB: r.DiskMB, DiskData: r.DiskData}
	other := fmt.Sprintf("it is not the machine that reported before (%s, network card %s, last heard %s)", was.Name, orText(strings.Join(was.MACs, ", "), "not known"), stamp(was.LastSeen))
	switch {
	case j.VM != nil && len(j.VM.MACs) > 0:
		return nil, refuse("code-used", other+". hcimig made the new VM of this migration itself, and takes only that one")
	case had || !c.Created.After(was.LastSeen):
		return nil, refuse("code-used", other+", and this boot image is older than that. If it is to take that one's place, "+freshImage)
	case j.State == "syncing" || finalOn(j):
		// The copy under way, or the new VM's start after a final copy, is
		// for the disks of that one.
		return nil, refuse("code-used", other+", and a copy or the cutover to that one is not over. This machine is taken by itself when it has ended or was given up")
	case !it.emptyDisks():
		return nil, refuse("code-used", other+", and its disks hold data, which a copy would overwrite. If it is that machine with another network card, put the earlier card back or give this one its address. If it is another machine, start it with empty disks")
	case !fits(j.Spec, it):
		return nil, refuse("code-used", other+", and its disks are too small or too few for this migration")
	}
	return scope, nil
}

// finalOn: a cutover of j runs, or waits with what its final copy wrote.
func finalOn(j *Job) bool {
	if j.State == "cutover" || cutoverHeld(j) {
		return true
	}
	n := len(j.Passes)
	return n > 0 && j.Passes[n-1].Final && j.Passes[n-1].OK && !j.Passes[n-1].GivenUp
}

// sameCards: r comes from the machine that n is, or that was made for j, by
// a network card.
func sameCards(j *Job, n *Node, r *RegisterReq) bool {
	macs := lowerAll(r.MACs)
	return overlap(lowerAll(n.MACs), macs) || j.VM != nil && overlap(lowerAll(j.VM.MACs), macs)
}

// newVMBack: the machine that ownImageScope admitted goes on as s.node, whose
// secret is a new one already. m.mu held.
func (m *Manager) newVMBack(s *enrolScope, r *RegisterReq, remote string) {
	j, n := s.job, s.node
	if j.Receiver != n.ID {
		return // not chosen yet: matchReceiver
	}
	same := sameCards(j, n, r)
	step, msg := "bind.restarting", fmt.Sprintf("the new VM %q was started again from this migration's boot image and reports in from %s", n.Name, hostOf(remote))
	switch {
	case !same:
		step, msg = "bind", fmt.Sprintf("another machine (%q at %s) takes the place of the new VM %q, which is silent since %s: it was started from the boot image downloaded for it at %s, and its disks are empty. The next copy writes everything",
			r.Name, hostOf(remote), n.Name, stamp(n.LastSeen), stamp(s.code.Created))
		n.Name = r.Name
		m.newJobToken(j, "another machine took the place of its new VM")
	case !s.code.has(n.ID) && j.State != "syncing" && !finalOn(j):
		m.newJobToken(j, "its new VM was started from another boot image")
	}
	n.MACs = r.MACs
	if hadGoodCopy(j) {
		j.Memo = nil // receiverRun says it, and starts the copy that compares
		m.recordLost(j)
	}
	if !finalOn(j) {
		// It runs the image, not its own disk (reimage).
		j.GivenUpSwitched = false
		if j.VM != nil {
			j.VM.OwnDisk = false
		}
		if same {
			m.backReimaged(j)
		}
	}
	m.refusedOver(j)
	j.logStep(trace.Info, step, trace.PhOK, msg, trace.F{"receiver": n.ID, "remote": remote, "macs": r.MACs, "code_id": s.code.ID})
	if same {
		j.Claimed = nil // most likely this VM; another one is noticed when both report (reimage)
		m.newVMReturned(j, n, remote)
	}
}

// ownImageRefused says a refusal on its migration, each reason once and not
// at every try of the machine. m.mu held.
func (m *Manager) ownImageRefused(e errOwnImage, r *RegisterReq, remote string) {
	if e.passing {
		return
	}
	j, from := e.job, hostOf(remote)
	line := fmt.Sprintf("a machine started from this migration's boot image (%s) is not taken as its new VM: %s", from, e.why)
	now := &RefusedVM{At: time.Now().UTC(), From: from, Text: sentenceStart(line), said: map[string]bool{}}
	if was := j.NewVMRefused; was != nil && was.said != nil {
		now.said = was.said
	}
	m.refusedOver(j)
	j.NewVMRefused = now
	switch {
	case j.State == "syncing" || j.State == "cutover": // its detail says how far that is
	case j.Detail == "":
		j.Detail = now.Text
	default:
		j.Detail += ". " + now.Text
	}
	if now.said[now.Text] {
		return
	}
	now.said[now.Text] = true
	j.logStep(trace.Warn, "bind", trace.PhSkip, line, trace.F{"remote": remote, "macs": r.MACs})
	m.auditNode(remote, "node.refused", "", e.msg, trace.F{"kind": r.Kind, "name": r.Name, "macs": r.MACs, "job": j.ID})
	m.save()
}

// refusedOver takes a refusal off its migration again. m.mu held.
func (m *Manager) refusedOver(j *Job) {
	r := j.NewVMRefused
	if r == nil {
		return
	}
	j.NewVMRefused = nil
	if j.Detail == r.Text {
		j.Detail = ""
		return
	}
	j.Detail = strings.Replace(j.Detail, ". "+r.Text, "", 1)
}

// refusedTick: a refused machine that no longer asks was switched off, or its
// migration is over. m.mu held.
func (m *Manager) refusedTick() {
	for _, j := range m.Jobs {
		if r := j.NewVMRefused; r != nil && (j.State == "done" || time.Since(r.At) > refusedFor) {
			m.refusedOver(j)
			m.save()
		}
	}
}

// answer tells the machine why, and when to ask again.
func (e errOwnImage) answer(w http.ResponseWriter) {
	if e.wait > 0 {
		askAgain(w, e.wait, e.msg)
		return
	}
	fail(w, http.StatusUnauthorized, errors.New(e.msg))
}
