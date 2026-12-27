package manager

import (
	"sort"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// The day on which a licence of a source platform ends. From then on a VM that is off
// cannot be started there: a source that was shut down has no way back, and copies stop
// where hosts leave their vCenter. Who leaves a platform for its licence has such a day,
// and the platform says it to everybody who signs in (vmware.LicenceEnds).

const (
	licenceSoon = 60 * 24 * time.Hour // from then on: Today and the connection's card
	licenceNear = 30 * 24 * time.Hour // from then on: where a source is about to be shut down
)

// Licences is what the platform of a connection said of them.
type Licences struct {
	At   time.Time           `json:"at"`
	Ends []vmware.LicenceEnd `json:"ends,omitempty"` // the next one first
}

// ends: the end that counts for host, if it comes before until. nil: none is known. m.mu held.
func (c *Connection) ends(host string, until time.Time) *vmware.LicenceEnd {
	if c == nil || c.Licences == nil {
		return nil
	}
	for i := range c.Licences.Ends {
		e := &c.Licences.Ends[i]
		if e.At.After(until) {
			break
		}
		if len(e.Hosts) == 0 || contains(e.Hosts, host) {
			return e
		}
	}
	return nil
}

// licenceEnds: the same for the source of j. m.mu held.
func (m *Manager) licenceEnds(j *Job, within time.Duration) *vmware.LicenceEnd {
	src := m.Nodes[j.SourceNode]
	if src == nil {
		return nil
	}
	host, o := "", j.Origin
	if o == nil {
		o = src.Origin
	}
	if o != nil {
		host = o.Host
	}
	return m.Conns[src.Conn].ends(host, m.now().Add(within))
}

// licenceEndView is that for the pages: without the hosts, which can be hundreds.
type licenceEndView struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// licenceView: for a job's answer. m.mu held.
func (m *Manager) licenceView(j *Job) *licenceEndView {
	e := m.licenceEnds(j, licenceNear)
	if e == nil {
		return nil
	}
	return &licenceEndView{Name: e.Name, At: e.At}
}

// licenceWarning: a connection with machines that the end of a licence meets.
type licenceWarning struct {
	Connection string    `json:"connection"`
	Name       string    `json:"name"`
	At         time.Time `json:"at"`
	Hosts      []string  `json:"hosts,omitempty"` // where it is not for all of them: three names at most
	HostCount  int       `json:"host_count,omitempty"`
	Left       int       `json:"left"` // machines there that are not cut over yet
	Back       int       `json:"back"` // cut over, and their source is off: until then it can be started again
}

// licenceWarnings, for Today: one for each connection, the first end that meets a machine.
// may: whether the account sees that machine. m.mu held.
func (m *Manager) licenceWarnings(may func(*Job) bool) []licenceWarning {
	of := map[*vmware.LicenceEnd]*licenceWarning{}
	for _, j := range m.Jobs {
		e := m.licenceEnds(j, licenceSoon)
		if e == nil || !may(j) {
			continue
		}
		w := of[e]
		if w == nil {
			w = &licenceWarning{Connection: m.Nodes[j.SourceNode].Conn, Name: e.Name, At: e.At, Hosts: e.Hosts, HostCount: len(e.Hosts)}
			if len(w.Hosts) > 3 {
				w.Hosts = w.Hosts[:3]
			}
			of[e] = w
		}
		if j.State != "done" {
			w.Left++
		} else if m.wentOff(j) && (j.Origin == nil || !j.Origin.Gone) && m.now().Sub(doneAt(j)) < 30*24*time.Hour {
			w.Back++
		}
	}
	first := map[string]*licenceWarning{}
	for _, w := range of {
		if f := first[w.Connection]; w.Left+w.Back > 0 && (f == nil || w.At.Before(f.At)) {
			first[w.Connection] = w
		}
	}
	out := []licenceWarning{}
	for _, w := range first {
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].At.Before(out[j].At) || out[i].At.Equal(out[j].At) && out[i].Connection < out[j].Connection
	})
	return out
}

// wentOff: the source of a machine that is cut over is off, by what is known of it since or
// else by what the cutover did. m.mu held.
func (m *Manager) wentOff(j *Job) bool {
	switch m.oldState(j) {
	case "off", "going":
		return true
	case "":
		return j.after() == "shutdown" || finalOff(j)
	}
	return false
}

// licencesRead keeps what the platform of a connection said.
func (m *Manager) licencesRead(name string, l []vmware.LicenceEnd) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.Conns[name]; c != nil {
		c.Licences = &Licences{At: m.now().UTC(), Ends: l}
		m.save()
	}
}

// licenceTick asks again by itself, so that a licence that was renewed ends the line about
// it: once a day when the end is near, else once a week. m.mu held.
func (m *Manager) licenceTick() {
	now := m.now()
	for _, c := range m.Conns {
		every := 7 * 24 * time.Hour
		if c.Licences != nil && len(c.Licences.Ends) > 0 && c.Licences.Ends[0].At.Before(now.Add(licenceSoon)) {
			every = 24 * time.Hour
		}
		if c.Kind != "vsphere" || c.checking || !m.canList(c) || c.Licences != nil && now.Sub(c.Licences.At) < every || now.Sub(c.licenceAsk) < time.Hour {
			continue
		}
		c.licenceAsk = now
		go func(c *Connection) {
			cl, err := m.vsphere(c)
			if err == nil {
				defer cl.Close()
				var l []vmware.LicenceEnd
				if l, err = cl.LicenceEnds(); err == nil {
					m.licencesRead(c.Name, l)
					return
				}
			}
			m.tr.Event(trace.Debug, "connection", "when a licence of "+c.Name+" ends could not be asked: "+err.Error(), trace.F{"connection": c.Name})
		}(c)
	}
}
