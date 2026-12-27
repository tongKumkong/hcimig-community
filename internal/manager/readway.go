package manager

// How the disks of a source cross the network.
//
// From the reader to the new VM they are always encrypted. So are they before that where
// hcimig reads in the machine itself, from VMware or on a Hyper-V host. Two ways are not:
// a Nutanix cluster gives its disks over iSCSI, which has no encryption (its other way, the
// image download, is HTTPS, but says nothing of what changed: every copy then compares whole
// disks), and an SCP may offer the disks of a VM only without. The reader says which way it
// took, the report says it of the machine, and an administrator can rule the unencrypted way
// out for a connection.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// KnowsEncryptedOnly: the reader obeys Command.EncryptedOnly (RegisterReq.Knows).
const KnowsEncryptedOnly = "encrypted-only"

// tooOldForEncrypted is the refusal of a copy that would be read without encryption by a
// reader that does not know better.
const tooOldForEncrypted = "the disks of this connection are to be read encrypted only, and the hcimig program that reads this machine is too old to obey that. Update it"

// mayBeClear: a connection of this kind can give disks without encryption.
func mayBeClear(kind string) bool { return kind == "nutanix" || kind == "scp" }

// encryptedOnly: the disks of n are read over encrypted connections or not at all. m.mu held.
func (m *Manager) encryptedOnly(n *Node) bool {
	if n == nil || n.Machine == nil || !mayBeClear(n.Machine.Platform) || agentInside(n) {
		return false
	}
	c := m.Conns[n.Conn]
	return c != nil && c.EncryptedOnly
}

// noteWay keeps with the copy how its disks were read. m.mu held.
func noteWay(j *Job, r *Report) {
	w := r.SourceWay
	if w == nil || r.Pass != 0 && r.Pass != j.PassNo || len(j.Passes) == 0 {
		return
	}
	j.Passes[len(j.Passes)-1].Way = &platform.Way{How: clip(w.How, 20), Clear: w.Clear, From: clip(w.From, 200), To: clip(w.To, 60)}
}

// diskWay is how the disks of j crossed the network in all of its copies: the way that was
// not encrypted, or nil when every one was. known is false when a copy does not say it.
// m.mu held.
func (m *Manager) diskWay(j *Job) (clear *platform.Way, known bool) {
	src := m.Nodes[j.SourceNode]
	kind := ""
	if src != nil && src.Machine != nil && !agentInside(src) && !src.Machine.BootImage {
		kind = src.Machine.Platform
	}
	switch {
	case src == nil || src.Machine == nil || kind == "image": // a file, wherever it lies
		return nil, false
	case !mayBeClear(kind):
		return nil, len(j.Passes) > 0
	}
	known = len(j.Passes) > 0
	for i := range j.Passes {
		switch p := &j.Passes[i]; {
		case p.FromCopy:
		case p.Way == nil:
			known = known && !p.OK && p.Compared == 0 // nothing was read in it
		case p.Way.Clear:
			clear = p.Way
		}
	}
	return clear, known || clear != nil
}

// hEncryptedOnly: POST /api/connections/{name}/encrypted-only {"on": true}. An administrator.
func (m *Manager) hEncryptedOnly(w http.ResponseWriter, r *http.Request, c *Connection) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var in struct {
		On *bool `json:"on"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in); err != nil || in.On == nil {
		fail(w, 400, errors.New(`give {"on": true} or {"on": false}`))
		return
	}
	m.mu.Lock()
	if !mayBeClear(c.Kind) {
		m.mu.Unlock()
		fail(w, 400, errors.New("the disks of this connection are always read encrypted: there is nothing to choose"))
		return
	}
	c.EncryptedOnly = *in.On
	m.save()
	m.mu.Unlock()
	m.auditResult(r, "connection.encrypted-only", c.Name, "", trace.F{"on": *in.On})
	writeJSON(w, 200, map[string]interface{}{"name": c.Name, "encrypted_only": *in.On})
}
