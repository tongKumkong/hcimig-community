package manager

import "time"

// SignedIn is the word of the agent inside a Windows, with a poll, on who works
// there: a number of people and a time, no names. A person whose documents are
// open loses what was not saved when the source is shut down, and what they
// save after the final copy is not on the new VM, so the console says it before
// a cutover.
type SignedIn struct {
	People int `json:"people"`
	// IdleS: seconds since the last of them did something; negative: Windows
	// does not say.
	IdleS int64 `json:"idle_s"`
}

// NodePeople is what the manager keeps of it.
type NodePeople struct {
	People   int        `json:"people"`
	ActiveAt *time.Time `json:"active_at,omitempty"`
}

// noteSignedIn takes it from a poll; nil: this agent does not say it, or not
// any more.
func (m *Manager) noteSignedIn(id, secret string, s *SignedIn) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || n.Kind != "agent" || !m.secretOK(n, secret) {
		return
	}
	if s == nil || s.People <= 0 {
		n.SignedIn = nil
		return
	}
	n.SignedIn = &NodePeople{People: s.People}
	if s.IdleS >= 0 && s.IdleS < 10*365*24*3600 {
		at := m.now().Add(-time.Duration(s.IdleS) * time.Second).UTC().Truncate(time.Second)
		n.SignedIn.ActiveAt = &at
	}
}
