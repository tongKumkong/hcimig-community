package manager

// A copy that this manager did not order.
//
// A source that was set back to a snapshot with its memory goes on with the
// copy that it was at then, with the token that it had: transfer/passover.go
// says how that was found and how the new VM refuses it. The manager's part:
// it tells the new VM which copies are over, with every answer to its polls,
// and its relay takes no session of one of them. And a new VM that still runs
// an older boot image, and that the source reaches directly, takes such a
// session: the manager sees it in what that VM says of itself (strayCopy).

import (
	"encoding/json"
	"errors"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// CopiesOver (in the answer to a new VM's poll): every copy of the job up to
// this number is over.
type CopiesOver struct {
	Job  string `json:"job"`
	Pass int    `json:"pass"`
}

// copiesOver: the copies of j up to this number are over. Not one whose end
// was not heard, and not one that was given up while its source may still be
// at it (LostPass), until that source reads a later one. m.mu held.
func (j *Job) copiesOver() int {
	n := j.PassNo
	if l := len(j.Passes); l == 0 || j.Passes[l-1].Seconds == 0 {
		n--
	}
	if j.LostPass == n && (n == j.PassNo || j.progPass != j.PassNo) {
		n--
	}
	if n < 0 {
		return 0
	}
	return n
}

// copiesOver is what the new VM id is told; nil: it has no job.
func (m *Manager) copiesOver(id string) *CopiesOver {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.Nodes[id]; n != nil {
		if j := m.Jobs[n.JobID]; j != nil && j.Receiver == id {
			return &CopiesOver{Job: j.ID, Pass: j.copiesOver()}
		}
	}
	return nil
}

// overNow has j's new VM ask for work at once: a copy of j is over, and the
// answer says so. m.mu held.
func (m *Manager) overNow(j *Job) {
	if n := m.Nodes[j.Receiver]; n != nil {
		select {
		case n.wake <- struct{}{}:
		default:
		}
	}
}

// mayCopy: why the relay does not hand on the session of j that begins with
// hello; nil: it does. One that says no number comes from an older source: it
// is taken while a copy is under way. m.mu held.
func (m *Manager) mayCopy(j *Job, hello []byte, from string) error {
	var h struct {
		Pass int `json:"pass"`
	}
	json.Unmarshal(hello, &h)
	if over := j.copiesOver(); h.Pass > over && h.Pass <= j.PassNo || h.Pass <= 0 && over < j.PassNo {
		return nil
	}
	err := transfer.NotOrdered(h.Pass)
	m.refusedCopy(j, h.Pass, err.Error()+". It came to the relay from "+hostOf(from))
	return err
}

// refusedCopy writes a refusal into j's record, once for each copy: an older
// source tries twenty times. m.mu held.
func (m *Manager) refusedCopy(j *Job, pass int, text string) {
	if j.refusedPass == pass+1 {
		return
	}
	j.refusedPass = pass + 1
	j.logStep(trace.Warn, "relay", trace.PhSkip, text, trace.F{"pass": pass, "under_way": j.PassNo})
	m.save()
}

// vmAfter is what j's new VM said of itself first after copy number pass.
type vmAfter struct {
	pass    int
	run     string
	passes  int
	written int64
}

// strayCopy: n, a new VM, had another session and wrote to its disks although
// no copy was under way. They are a mixture of two states of the source until
// the next copy, which compares everything. m.mu held.
func (m *Manager) strayCopy(n *Node) {
	j := m.Jobs[n.JobID]
	var st struct {
		Run     string `json:"run"`
		Passes  int    `json:"passes"`
		Written int64  `json:"written"`
	}
	if j == nil || j.Receiver != n.ID || json.Unmarshal(n.Status, &st) != nil {
		return
	}
	if j.copiesOver() < j.PassNo || j.State == "done" || j.PassNo == 0 {
		j.vmAfter = nil
		return
	}
	now := &vmAfter{j.PassNo, st.Run, st.Passes, st.Written}
	was := j.vmAfter
	if was == nil || was.pass != now.pass || was.run != now.run {
		j.vmAfter = now
		return
	}
	if now.passes <= was.passes || now.written <= was.written {
		return
	}
	j.vmAfter = now
	// That VM asks for no number: only another token keeps the machine out that
	// sent it. The session that it may have still ends with the order to drop.
	m.newJobToken(j, "a copy that this manager did not order was sent with it")
	m.serve(j, n)
	if j.strayWrote() == nil {
		m.strayTold(j, now.written-was.written)
	}
	m.enqueue(n, Command{Cmd: "drop", Job: j.ID, Pass: j.PassNo})
	m.save()
}

// strayTold notes it in j and has the copy made that puts it right. m.mu held.
func (m *Manager) strayTold(j *Job, bytes int64) {
	j.Memo, j.RecordLost = nil, &RecordLost{At: m.now().UTC(), Stray: true}
	msg := j.strayWrote().Error()
	f := trace.F{"written_bytes": bytes}
	if j.State != "synced" || j.busy != "" {
		j.logStep(trace.Error, "destination.stray-copy", trace.PhFail, msg, f)
		return
	}
	j.State, j.Detail, j.FailedStep = "failed", msg, "pass.done"
	then := "It is made when copies of this machine go on"
	if !j.Paused && !m.groupKeepsCopies(j) {
		then, j.RecordLost.Copy = "It starts now", true
		if err := m.startPass(j, false); err != nil {
			then = "It could not be started now: " + err.Error()
			m.scheduleRetry(j, false, "the source or the new VM is not reporting in (connection lost): "+err.Error())
		} else if j.State == "failed" {
			then = "It waits its turn and then starts by itself"
		}
	}
	j.logStep(trace.Error, "destination.stray-copy", trace.PhFail, msg+". "+then, f)
}

// strayWrote: why the new VM of j is neither tested nor started from its own
// disk now; nil: nothing speaks against it.
func (j *Job) strayWrote() error {
	if r := j.RecordLost; r == nil || !r.Stray {
		return nil
	}
	return errors.New(recordLostWords(j) + ": its disks are a mixture of two states of the source, and nothing is started from them. The next copy compares everything and puts it right")
}
