package manager

// The services of a machine's own programs, on its new VM.
//
// A migration is a restart. What somebody once started by hand on the source is not there
// after it, and a service that starts with the system can fail on the new VM: its licence,
// its device or its share is not there. The looks at the ports find one that serves a port
// (answerports.go, servesudp.go). One that only calls others, or works for the programs of
// its own machine, nobody missed before its users did.
//
// So the agent on the source tells the new system with the final copy which of them run
// (internal/source, ran.go). The program of the first start starts those that are set to
// start by hand, and says which of them all do not run (cmd/hcimig-report, services.go).
// Not started is what another machine can take over while this one is off: it may run there
// by then. A person is asked to look only where a service failed. One that ended without
// an error, as one does whose work is done, is named and no more.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// rowOwn: the services that ran on the source run on the new VM. Only where there were
// some, and the new system says it.
const rowOwn = "own-services"

const (
	// KnowsOwnServices: the new system of this boot image does that (RegisterReq.Knows).
	KnowsOwnServices = "own-services"
	// OwnServicesLook, OwnServicesStart: Command.OwnServices.
	OwnServicesLook  = "look"
	OwnServicesStart = "start"
)

const (
	// ownSettles: what starts with a system, and what hcimig starts after it, is up by
	// then. ownLate: so is one that takes long to start, or it does not come up.
	ownSettles = 10 * time.Minute
	ownLate    = 20 * time.Minute
	// ownFirst: a restart of the new system in this time starts them again.
	ownFirst = time.Hour
	ownMost  = 64 // more names are not taken from a report
)

// NewServices is Job.NewServices: what the new system said of these services.
type NewServices struct {
	inventory.OwnServices
	// Placed: the adaptation told it which services ran.
	Placed bool `json:"placed,omitempty"`
	// FirstAt, At: when it was heard of them first and last.
	FirstAt time.Time `json:"first_at"`
	At      time.Time `json:"at"`
}

// startByHandView: what the Cut over dialog says of them. Off: a person chose that the new
// VM does not start them.
type startByHandView struct {
	Services []string `json:"services"`
	Off      bool     `json:"off,omitempty"`
}

// byHandStarts: does the new VM of this source start what is set to start by hand there?
// Not where another machine may do its work by then.
func byHandStarts(l []inventory.StandIn) bool {
	for _, s := range l {
		if s.Kind != inventory.StandDomain {
			return false
		}
	}
	return true
}

// byHandLeft: what runs on this machine now, is not there after its next start, and is not
// started by the new VM either.
func byHandLeft(mach *inventory.Machine, starts bool) (out []inventory.ByHand) {
	for _, h := range mach.ByHand {
		if h.Service == "" || !starts {
			out = append(out, h)
		}
	}
	return out
}

// startsByHand: can the new VM of j start what is set to start by hand on the source? Not
// from a boot image that does not know it. m.mu held.
func (m *Manager) startsByHand(j *Job) bool {
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	return agentInside(src) && !j.Plain && (rcv == nil || contains(rcv.Knows, KnowsOwnServices)) && byHandStarts(standIns(src)) && m.notAdaptedAhead(j) == ""
}

// startByHandOf: nil when there is nothing to choose. m.mu held.
func (m *Manager) startByHandOf(j *Job) *startByHandView {
	if !m.startsByHand(j) {
		return nil
	}
	v := &startByHandView{Off: j.Params["start_by_hand"] == "off"}
	for _, h := range m.Nodes[j.SourceNode].Machine.ByHand {
		if h.Service != "" {
			v.Services = append(v.Services, h.Service)
		}
	}
	if v.Services == nil {
		return nil
	}
	return v
}

// ownServicesOrder asks for them with the order of a final copy. m.mu held.
func (m *Manager) ownServicesOrder(j *Job, src *Node, c *Command) {
	j.NewServices = nil
	rcv := m.Nodes[j.Receiver]
	if !agentInside(src) || rcv == nil || !contains(rcv.Knows, KnowsOwnServices) {
		return
	}
	c.OwnServices, j.NewServices = OwnServicesLook, &NewServices{}
	if m.startsByHand(j) && j.Params["start_by_hand"] != "off" {
		c.OwnServices = OwnServicesStart
	}
}

// newSvcSaid takes what the new system said of them at now. m.mu held.
func (m *Manager) newSvcSaid(j *Job, s *inventory.OwnServices, now time.Time) {
	c, n := j.Check, j.NewServices
	if s == nil || s.All <= 0 || c == nil || n == nil || !n.Placed {
		return
	}
	if n.At = now.UTC(); n.FirstAt.IsZero() {
		n.FirstAt = n.At
	}
	n.All, n.For, n.Down, n.More = s.All, s.For, nil, s.More
	for i, d := range s.Down {
		if i == ownMost {
			n.More += len(s.Down) - i
			break
		}
		d.Name, d.Error = clean(d.Name, 200, false), clean(d.Error, 80, false)
		n.Down = append(n.Down, d)
	}
	for i, name := range s.Started { // (after a restart of the system it knows only those of this start)
		if name = clean(name, 200, false); i < ownMost && !contains(n.Started, name) {
			n.Started = append(n.Started, name)
		}
	}
	m.newSvcJudge(j, now)
	if c.Closed && j.newSvcOpen() {
		m.checkReopen(j)
	}
}

// newSvcJudge says in the check's row what is known of them now. m.mu held.
func (m *Manager) newSvcJudge(j *Job, now time.Time) {
	n := j.NewServices
	age := time.Duration(n.For)*time.Second + now.Sub(n.At) // since that system was started: it may be again
	var all, failed, quiet []string
	waits := false
	for _, d := range n.Down {
		all, waits = append(all, d.Name), waits || d.Waits
		switch {
		case d.Error != "":
			failed = append(failed, d.Name+" ("+d.Error+")")
		case d.Waits:
			failed = append(failed, d.Name)
		default:
			quiet = append(quiet, d.Name)
		}
	}
	down, state, text := len(all)+n.More, rowChecked, ""
	switch {
	case down == 0:
		text = fmt.Sprintf("all %d services that ran on the old machine run on the new VM", n.All)
		if n.All == 1 {
			text = "the service that ran on the old machine runs on the new VM"
		}
		if len(n.Started) > 0 {
			text += ". Set to start by hand, and started by hcimig: " + some(n.Started)
		}
	case age >= ownSettles && len(failed) == 0:
		text = fmt.Sprintf("%d of %d services that ran on the old machine run on the new VM. Not running, without an error: %s", n.All-down, n.All, some(quiet))
	case now.Sub(n.At) > 2*openAgainLate: // nothing was heard since
		state = rowLook
		text = fmt.Sprintf("services that ran on the old machine and did not run on the new VM when it reported last: %s (%d of %d). Look whether they run now", some(all), down, n.All)
	case age < ownSettles || waits && age < ownLate:
		state = rowUnknown
		text = fmt.Sprintf("services that ran on the old machine and do not run on the new VM yet: %s (%d of %d). hcimig looks again", some(all), down, n.All)
	case len(failed) == 1:
		state = rowLook
		text = fmt.Sprintf("a service that ran on the old machine does not run on the new VM: %s. Look at its log there, and start it", failed[0])
	default:
		state = rowLook
		text = fmt.Sprintf("%d services that ran on the old machine do not run on the new VM: %s. Look at their logs there, and start them", len(failed), some(failed))
	}
	m.wayRow(j, rowOwn, state, text, false, trace.F{"services": n.All, "not_running": all, "started": n.Started})
}

// newSvcOpen: it is not decided yet whether they run.
func (j *Job) newSvcOpen() bool {
	r := j.Check.row(rowOwn)
	return r != nil && r.State == rowUnknown && j.NewServices != nil
}

// newSvcTick decides when no more is heard of them. m.mu held.
func (m *Manager) newSvcTick(j *Job, now time.Time) {
	if j.newSvcOpen() && now.Sub(j.NewServices.At) > 2*openAgainLate {
		m.newSvcJudge(j, now)
	}
}

// newSvcAgain: when the program in the new system is to say it again; 0: it need not. m.mu
// held.
func (m *Manager) newSvcAgain(j *Job, now time.Time) time.Duration {
	n, r := j.NewServices, j.Check.row(rowOwn)
	if n == nil || r == nil || n.FirstAt.IsZero() {
		return 0
	}
	switch age := now.Sub(n.FirstAt); {
	case j.newSvcOpen():
		return openAgain
	case r.State == rowLook && age < checkStopAfter, len(n.Started) > 0 && age < ownFirst:
		return openAgainLate
	}
	return 0
}

// newSvcPlaced: what the adaptation's log says of it. m.mu held.
func (j *Job) newSvcPlaced(log string) {
	if j.NewServices != nil {
		j.NewServices.Placed = strings.Contains(log, "RESULT services=placed")
	}
}
