package manager

// The order to shut an old machine down after its cutover.
//
// Most cutovers leave the source running: nobody wants to touch it before the new VM
// has shown that it works. Later somebody signed in to every platform, looked each old
// VM up by its name and shut it down there. For two hundred machines that is a day's
// work, with the chance to pick the wrong one. hcimig has the way to the source: the
// one it uses at a cutover.
//
// So a person can order it here, for one machine or for all that the list shows. The
// source's own system is asked to shut down, nothing is deleted, and "Go back" starts a
// VM again that is read through its platform. Readers that ended with their migration
// are started for it, a few at a time, and end again right after.

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/trace"
)

// CmdOldOff is the action that orders it.
const CmdOldOff = "old-off"

const (
	stepOldOff    = "power.old-off"
	oldOrdersMost = 20                      // VMs of one connection that are shut down at a time
	oldOffTries   = 3                       // a reader that says nothing is told so often
	oldOffQuiet   = OffUsual + offWaitHeard // ... after so long
	oldOffRoom    = 4                       // times readerWaitMax for one that finds no memory
)

// OldOrder is a person's order to shut a source down after its cutover.
type OldOrder struct {
	At time.Time `json:"at"`
	By string    `json:"by,omitempty"`
	// Turn: it is carried out since then (a few at a time). Told: its reader, or the
	// hcimig on it, was given the order last then; Tries: how often.
	Turn  *time.Time `json:"turn,omitempty"`
	Told  *time.Time `json:"told,omitempty"`
	Tries int        `json:"tries,omitempty"`
}

// ordered: the order that is not carried out yet, or nil.
func (o *OldMachine) ordered() *OldOrder {
	if o == nil {
		return nil
	}
	return o.Order
}

// atWork: that order has its turn: the reader of its source is needed.
func (o *OldMachine) atWork() bool { return o.ordered() != nil && o.Order.Turn != nil }

// readThrough: the source is a VM that hcimig reads through its platform, not a
// machine with hcimig on it.
func readThrough(src *Node) bool { return src != nil && src.VMRef != "" && src.AgentFiles == nil }

// oldOffRefused: why the source of j cannot be shut down from here, or nil. One that
// is off, or at it already, needs nothing (nothingToStop). m.mu held.
func (m *Manager) oldOffRefused(j *Job) error {
	if j.State != "done" {
		return errors.New("the source can be shut down here once this machine is cut over: until then it is the one at work")
	}
	if !tookOver(j) {
		return errors.New("the new VM is not started yet (its hand-over to SCP failed): the source can be shut down here once it runs")
	}
	src := m.Nodes[j.SourceNode]
	switch {
	case src == nil:
		return errors.New("the source was removed from hcimig: shut it down on its own platform")
	case leftAloneFor(src) == leftAloneFiles:
		return nothingToStop("the source is a disk image file: there is no machine to shut down")
	case j.Origin != nil && j.Origin.Gone:
		return nothingToStop("the source VM is no longer on its platform")
	case j.Old.ordered() != nil:
		return nothingToStop("the source is being shut down already")
	case !j.oldOff().IsZero():
		return nothingToStop("the source is off already")
	}
	switch o := m.Jobs[src.JobID]; {
	case o == nil:
		return errors.New("hcimig no longer knows this source: shut it down on its own platform")
	case o != j && !tookOver(o):
		return fmt.Errorf("the source is being migrated once more (%s): it is the one at work", o.Name)
	case o != j:
		return fmt.Errorf("the source was migrated once more after that: shut it down on the page of %s", o.Name)
	}
	if src.online() {
		return nil
	}
	return m.oldNoWay(j, src)
}

// oldNoWay: why nothing can tell j's source to shut down, which does not report; nil:
// its reader can be started for it. m.mu held.
func (m *Manager) oldNoWay(j *Job, src *Node) error {
	c := m.Conns[src.Conn]
	switch {
	case !readThrough(src) && agentRemovedBy(src, j):
		return errors.New("hcimig was removed from the source at the cutover: shut it down on the machine itself, or on its platform")
	case !readThrough(src):
		return fmt.Errorf("the hcimig on the source does not report (last heard %s): shut it down on the machine itself, or on its platform", clockDay(src.LastSeen))
	case c == nil:
		return errors.New("the connection that this source was read through was removed from hcimig: shut it down on its own platform")
	case c.Kind == "hci":
		return errors.New("the source does not run the hcimig image any more, and only through that hcimig can shut it down: do it on its own platform")
	}
	if why := m.noNewReader(c); why != "" {
		return errors.New(why)
	}
	return nil
}

// noNewReader: why no reader of a VM of connection c can be started now, "" when one
// can. m.mu held.
func (m *Manager) noNewReader(c *Connection) string {
	if c.Collector != nil {
		if _, n := m.collectorOf(c); n == nil || !n.online() {
			what := "the collector"
			if c.Kind == "hyperv" {
				what = "the Hyper-V host"
			}
			return fmt.Sprintf("%s %q, through which the source is read, does not report: check that it is on and that hcimig runs there", what, c.Collector.Name)
		}
	}
	if c.needsSignIn() {
		return fmt.Sprintf("hcimig has no sign-in that %s takes: sign in again on that connection's card", c.Name)
	}
	return ""
}

// noReader: why the reader of src does not report, "" while it is being started. It is
// asked for again where that is needed. m.mu held.
func (m *Manager) noReader(src *Node) string {
	c := m.Conns[src.Conn]
	if c == nil {
		return "the connection that it was read through was removed from hcimig"
	}
	if why := m.readerSays(c, src.VMRef); strings.HasPrefix(why, collector.NoRoomWords) {
		return why
	}
	if why := m.noNewReader(c); why != "" {
		return why
	}
	_, off := m.readerBack(src)
	return off
}

// orderOldOff: a person has the source of j shut down. m.mu held.
func (m *Manager) orderOldOff(j *Job) error {
	if err := m.oldOffRefused(j); err != nil {
		return err
	}
	if j.Old == nil {
		j.Old = &OldMachine{}
	}
	now := m.now().UTC()
	j.Old.Order, j.Old.Failed = &OldOrder{At: now}, ""
	if m.oldOrders != nil {
		m.oldOrders[j.ID] = true
	}
	back, src := "To use it again, start it yourself", m.Nodes[j.SourceNode]
	if readThrough(src) {
		back = "\"Go back\" starts it again"
	}
	src.woken, src.wokenErr = time.Time{}, "" // what kept its reader from starting may be over
	f := trace.F{"on_again": j.SrcUnsure.later() && j.SrcUnsure.Off == nil}
	if c := j.Check; c != nil {
		f["check"] = c.State
	}
	j.logStep(trace.Info, stepOldOff, trace.PhStart, "a person has the source shut down now that the new VM has taken over: its system is asked to shut down, and nothing is deleted. "+back, f)
	m.save()
	return nil
}

// oldOffBy records who ordered it. m.mu held.
func (m *Manager) oldOffBy(j *Job, who string) {
	if o := j.Old.ordered(); o != nil && o.By == "" && who != "" {
		o.By = who
		j.logStep(trace.Info, stepOldOff, "", "ordered by "+who, trace.F{"by": who})
		m.save()
	}
}

// oldOrderTick carries the orders out, in the order they were given. m.mu held.
func (m *Manager) oldOrderTick() {
	if m.oldOrders == nil {
		m.oldOrders = map[string]bool{}
		for id, j := range m.Jobs {
			if j.Old.ordered() != nil {
				m.oldOrders[id] = true
			}
		}
	}
	if len(m.oldOrders) == 0 {
		return
	}
	var l []*Job
	work := map[string]int{} // by connection: those that have their turn
	for id := range m.oldOrders {
		j := m.Jobs[id]
		if j == nil || !tookOver(j) || j.Old.ordered() == nil {
			delete(m.oldOrders, id)
			continue
		}
		if src := m.Nodes[j.SourceNode]; src != nil && j.Old.atWork() {
			work[src.Conn]++
		}
		l = append(l, j)
	}
	sort.Slice(l, func(a, b int) bool {
		x, y := l[a].Old.Order.At, l[b].Old.Order.At
		return x.Before(y) || x.Equal(y) && l[a].ID < l[b].ID
	})
	for _, j := range l {
		if j.busy == "" {
			m.oldOrderStep(j, work)
		}
	}
}

// oldOrderStep takes one such order a step further. m.mu held.
func (m *Manager) oldOrderStep(j *Job, work map[string]int) {
	o, src, now := j.Old.Order, m.Nodes[j.SourceNode], m.now()
	if src == nil || src.JobID != j.ID {
		m.oldOffFailed(j, "it was removed from hcimig")
		return
	}
	if o.Turn == nil {
		if readThrough(src) && work[src.Conn] >= oldOrdersMost {
			return
		}
		work[src.Conn]++
		o.Turn = ptrTime(now.UTC())
		src.restSoon = src.Rest != nil // it ends again right after
		m.save()
	}
	switch {
	case o.Told == nil && src.Rest == nil && src.online():
		o.Told, o.Tries = ptrTime(now.UTC()), o.Tries+1
		j.srcToldAt = time.Now()
		m.enqueue(src, Command{Cmd: "shutdown-source", Job: j.ID, Pass: j.PassNo, OffWait: offWaitAny})
		m.save()
	case o.Told == nil:
		why, most := "the hcimig on it does not report", readerWaitMax
		if readThrough(src) {
			why = "its reader could not be started"
			if s := m.noReader(src); s != "" {
				if why = s; strings.HasPrefix(s, collector.NoRoomWords) {
					most *= oldOffRoom // others end, and leave theirs
				}
			}
		}
		if now.Sub(*o.Turn) >= most {
			m.oldOffFailed(j, why)
		}
	case j.SrcShutting != nil:
		// It is at it. A person can have its power cut.
	case offOrderWaits(j, src):
		if now.Sub(*o.Told) >= readerWaitMax {
			m.oldOffFailed(j, "it did not take the order")
		}
	case now.Sub(*o.Told) < oldOffQuiet && !src.startedAt.After(*o.Told) && !(o.Told.Before(m.upSince) && time.Since(m.upSince) > offWaitHeard):
		// (A manager that was started again may have had the order still to give; a reader
		// that is at it says so twice a minute.)
	case o.Tries >= oldOffTries:
		m.oldOffFailed(j, "nothing came back on the order")
	default:
		o.Told, o.Turn = nil, ptrTime(now.UTC()) // told again
		m.save()
	}
}

// oldOffSaid takes the word on that order: from the reader, or from the hcimig on the
// source, which goes off in so long. m.mu held.
func (m *Manager) oldOffSaid(j *Job, e *trace.Event, in time.Duration) {
	if e.Ph != trace.PhOK {
		if j.Old.ordered() != nil {
			m.oldOffFailed(j, orText(e.Err, e.Msg))
		}
		return
	}
	var cut *PowerCut
	if b, err := json.Marshal(e.F["cut"]); err == nil {
		json.Unmarshal(b, &cut)
	}
	m.oldIsOff(j, m.now().Add(in), cut)
}

// oldIsOff: the source of j is off, as a person had ordered. m.mu held.
func (m *Manager) oldIsOff(j *Job, at time.Time, cut *PowerCut) {
	at = at.UTC()
	if j.Old == nil {
		j.Old = &OldMachine{}
	}
	by, src := "", m.Nodes[j.SourceNode]
	if o := j.Old.Order; o != nil {
		by = o.By
	}
	j.Old.Order, j.Old.ShutAt, j.Old.ShutBy, j.Old.Failed = nil, &at, by, ""
	m.offOrderBack(j, src)
	m.srcShuttingOver(j)
	if readThrough(src) {
		m.notePower(src, true, at)
	}
	said := "the source is off since " + clockDay(at) + ", as a person ordered"
	if cut != nil {
		said += ": " + cut.String()
	}
	j.logStep(trace.Info, stepOldOff, trace.PhOK, said, trace.F{"by": by, "cut": cut})
	if u := j.SrcUnsure; u != nil && u.Off == nil {
		m.oldOver(j, "", at)
		return
	}
	m.verdictWanted(j)
	m.save()
}

// oldOffFailed: that order could not be carried out. m.mu held.
func (m *Manager) oldOffFailed(j *Job, why string) {
	src := m.Nodes[j.SourceNode]
	if j.Old == nil {
		j.Old = &OldMachine{}
	}
	why = strings.TrimSuffix(strings.TrimSpace(why), ".")
	j.Old.Order, j.Old.Failed = nil, why
	m.offOrderBack(j, src)
	m.srcShuttingOver(j)
	u := &SrcUnsure{At: m.now().UTC(), On: true, Found: foundNotShut, Text: "the source could not be shut down: " + why}
	j.logStep(trace.Warn, stepOldOff, trace.PhFail, u.Text+". Try again, or shut it down on its own platform", nil)
	if was := j.SrcUnsure; was != nil && was.Off == nil && was.Found == foundOnAgain {
		u.Found = foundOnAgain // it is still the one that came on again
	}
	j.SrcUnsure = u
	m.oldFound(j)
}

// oldOffBack: a person goes back to the old machine. An order to shut it down is
// taken back, and one that is off by such an order, or that somebody else shut down
// after the cutover, is started again as one that the cutover shut down. m.mu held.
func (m *Manager) oldOffBack(j *Job) {
	o, src, off := j.Old, m.Nodes[j.SourceNode], j.oldOff()
	if o == nil {
		return
	}
	told := false
	if w := o.Order; w != nil {
		told = w.Told != nil && !m.offOrderBack(j, src) // it has taken it
		o.Order = nil
	}
	if (told || !off.IsZero()) && j.CutSrc != "was-off" {
		j.CutAfter, j.CutSrc, j.SrcWasOff = "shutdown", "off", false
		if j.oldShut = off; told {
			j.oldShut = m.now()
		}
	}
	j.Old = nil
}
