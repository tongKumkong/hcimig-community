package manager

// The job token is what the source and the new VM prove to the relay (and
// to each other on a direct path). It is valid for the new VM it was given
// to: when that VM is deleted, made again, restarted from a fresh boot
// image or replaced by another, the job gets a new token, so whoever read
// the old one from the earlier VM's boot image can no longer join the job.
// The bound new VM is served the new token when it reports in (serve), the
// source with its next copy order (startPass). A copy already joined on the
// relay goes on: the token is proved when a connection is made, not later.

import (
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// newJobToken gives j a new token and closes a relay connection parked
// with the old one. why says, for the job's log, what replaced the new VM.
// The report code of that VM's first start (toolsreport.go) ends with it:
// the code was written into the VM that is gone, and the next final copy
// gives the next VM its own. m.mu held.
func (m *Manager) newJobToken(j *Job, why string) {
	j.Token = proto.NewToken()
	trace.Secret(j.Token)
	j.ToolsKey = nil
	if p := m.parked[j.ID]; p != nil {
		p.pc.Close()
		delete(m.parked, j.ID)
	}
	j.logStep(trace.Debug, "job.token", trace.PhOK, "the job's token was renewed ("+why+"): a new VM that held the earlier one can no longer take a copy", nil)
}

// relayToken: the token a relay connection of job and role must prove,
// and whether the job takes one at all now: a finished job takes none, and
// the receiver's end only while a new VM is bound to the job. m.mu held.
func (m *Manager) relayToken(job, role string) (string, bool) {
	j := m.Jobs[job]
	if j == nil || j.Token == "" || j.State == "done" {
		return "", false
	}
	if role == proto.RoleReceiver {
		rcv := m.Nodes[j.Receiver]
		if j.Receiver == "" || rcv == nil || rcv.Kind != "receiver" {
			return "", false
		}
	}
	return j.Token, true
}
