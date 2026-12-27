package manager

// A node secret that was replaced.
//
// An agent inside its machine gets a new node secret after each copy
// (rekeySource): the one before is on the copied disks. A machine that was set
// back to a snapshot, or restored from a backup, comes with the one that it had
// then, and is refused for good. Until 2026-12-25 the page said only that the
// source does not report (the lab, release 184), and nobody could know why.
//
// So a secret tells the manager that gave it when that was: after its random
// part it carries the time, and a check value that nobody else can make. No list
// of the replaced ones is needed. A secret is still compared as a whole
// (secretOK); this only finds the words for one that is refused.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

const (
	secretRandom = 40 // proto.NewToken
	secretStamp  = secretRandom + 8
	secretAll    = secretStamp + 16
)

// newSecret is a secret for node id, given now.
func (m *Manager) newSecret(id string, now time.Time) string {
	s := proto.NewToken() + fmt.Sprintf("%08x", uint32(now.Unix()))
	return s + m.secretCheck(id, s)
}

func (m *Manager) secretCheck(id, stamped string) string {
	h := hmac.New(sha256.New, []byte("node secrets "+m.AgentKey))
	h.Write([]byte(id + " " + stamped))
	return hex.EncodeToString(h.Sum(nil))[:secretAll-secretStamp]
}

// secretFrom: secret was given to node id by this manager, and when.
func (m *Manager) secretFrom(id, secret string) (time.Time, bool) {
	if len(secret) != secretAll || !eq(m.secretCheck(id, secret[:secretStamp]), secret[secretStamp:]) {
		return time.Time{}, false
	}
	at, err := strconv.ParseUint(secret[secretRandom:secretStamp], 16, 32)
	return time.Unix(int64(at), 0), err == nil
}

// SetBack (Node): a machine asked to sign in as this source with a secret that
// the source has replaced since.
type SetBack struct {
	At   time.Time `json:"at"`   // when it asked last
	From string    `json:"from"` // from where
	// Before: when the first copy ended after the state that it is in; nil: none.
	Before *time.Time `json:"before,omitempty"`
}

// was: which state of the source that machine is in.
func (b *SetBack) was() string {
	if b.Before == nil {
		return "earlier"
	}
	return "before the copy that ended at " + b.Before.In(showZone()).Format("2006-01-02 15:04 MST")
}

func (b *SetBack) words() string {
	return "a machine that is this source as it was " + b.was() + " asks to sign in: it was set back to a snapshot or restored, or a copy of it was started. If it is the source, install the agent again"
}

// newVMOf: the migration whose new VM holds, on its disks, what the source id had
// before its cutover: the latest one. m.mu held.
func (m *Manager) newVMOf(id string) (last *Job) {
	for _, j := range m.Jobs {
		if j.SourceNode == id && (j.State == "done" || j.State == "cutover") && (last == nil || j.Created.After(last.Created)) {
			last = j
		}
	}
	return last
}

// Which of the two machines that hold a replaced secret after a cutover asks.
type askedBy int

const (
	cannotTell askedBy = iota
	theSource
	theNewVM
)

// whichAsks: by its hardware's UUID, else by a network card that only one of the two has,
// else, where the new VM of j was given that UUID (hwid.go), by the maker of the machine
// and its disks. r: what it showed (nil: nothing was read).
func whichAsks(n *Node, j *Job, r *RegisterReq) askedBy {
	if r == nil || r.Machine == nil || n.Machine == nil {
		return cannotTell
	}
	given := j.VM != nil && j.VM.GivenUUID != ""
	if hw, was := hardwareUUID(r.Machine), hardwareUUID(n.Machine); hw != "" && was != "" {
		if hw != was {
			return theNewVM
		}
		if !given {
			return theSource
		}
	}
	mine := map[string]bool{}
	for _, c := range append(append([]string{}, r.Cards...), nicMACs(r.Machine)...) {
		mine[strings.ToLower(c)] = c != ""
	}
	src := map[string]bool{}
	for _, c := range nicMACs(n.Machine) {
		src[strings.ToLower(c)] = true
	}
	if j.VM != nil {
		for _, c := range j.VM.MACs {
			if c = strings.ToLower(c); mine[c] && !src[c] {
				return theNewVM
			}
			delete(mine, c)
		}
	}
	for c := range src {
		if mine[c] {
			return theSource
		}
	}
	if given {
		return byHardware(n.Machine, r.Machine)
	}
	return cannotTell
}

func nicMACs(mc *inventory.Machine) (macs []string) {
	for _, n := range mc.NICs {
		macs = append(macs, n.MAC)
	}
	return macs
}

// setBack takes the answer to a machine that enrols as node id: a refusal of
// one that holds a replaced secret of that node says what it is, to the machine
// and in its migration. r: what the machine showed of itself (nil at the public
// door, where nothing is read of one that is refused). m.mu held.
//
// After a cutover the new VM holds such a secret too, with the agent that came over
// with the disks. Until the lab met it (2026-12-25) every holder was taken for that one,
// and a source that was set back during its second migration was told to remove its agent.
func (m *Manager) setBack(id, secret, remote string, r *RegisterReq, refused error) error {
	n := m.Nodes[id]
	if n == nil || n.Kind != "agent" || refused == nil {
		return refused
	}
	given, ok := m.secretFrom(id, secret)
	if !ok || m.secretOK(n, secret) {
		return refused
	}
	moved, by := m.newVMOf(id), theSource
	if moved != nil {
		if by = whichAsks(n, moved, r); by == theNewVM {
			return errEnrol{"copied-agent", copyWhy(moved, r.AgentFiles, hasCardOf(moved, r))}
		}
	}
	b := &SetBack{At: time.Now().UTC(), From: hostOf(remote)}
	j := m.jobOfSource(id)
	if j != nil {
		for _, p := range j.Passes {
			if end := p.Start.Add(time.Duration(p.Seconds * float64(time.Second))); p.Seconds > 0 && end.After(given.Add(time.Second)) {
				b.Before = &end
				break
			}
		}
	}
	if by == cannotTell && (j == nil || j == moved) {
		// Nothing is being copied that waits for the source: the machine is told, and
		// the console is not.
		return errEnrol{"copied-agent", eitherWhy(n, moved, b)}
	}
	n.SetBack = b
	if !n.backSaid.Equal(given) { // once: a clone beside the source asks for days
		n.backSaid = given
		m.tr.Event(trace.Warn, "enroll", n.Name+": "+b.words(), trace.F{"node_id": id, "node": n.Name, "remote": remote})
		if j != nil {
			j.logStep(trace.Warn, "enroll", trace.PhSkip, b.words()+" (it asks from "+b.From+")", trace.F{"node_id": id, "remote": remote})
		}
	}
	m.save()
	if by == cannotTell {
		return errEnrol{"set-back", eitherWhy(n, moved, b)}
	}
	return errEnrol{"set-back", fmt.Sprintf("this machine is the source %s as it was %s: it was set back to a snapshot or restored, or it is a copy of the source. If it is the source, install the agent again (the console shows the command under Add a machine)", n.Name, b.was())}
}

func eitherWhy(n *Node, moved *Job, b *SetBack) string {
	return fmt.Sprintf("this machine is either the source %s as it was %s (set back to a snapshot or restored), or the new VM of its migration %s with the agent that came over with the disks. "+
		"If it is the source, install the agent again (the console shows the command under Add a machine). If it is the new VM, remove the agent there (hcimig agent --uninstall)", n.Name, b.was(), moved.Name)
}
