package manager

// Two machines that stand in for each other (pairs.go), and their new VMs run on one
// node: when that one fails, both are off. The platform chooses the node, and what kept
// the two apart on the old platform was a rule there. So it is asked once both are cut
// over, and where both are on one node that is said until a later answer is another one.
// hcimig moves no VM.

import (
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// SameNode: the new VM of a job and that of a machine that stands in for it.
type SameNode struct {
	PairWait
	Node string    `json:"node"`
	At   time.Time `json:"at"` // since when that is known
}

const (
	sameNodeEvery = time.Hour           // between two questions, while they are on one node or one is off
	sameNodeFor   = 14 * 24 * time.Hour // after the later cutover: then only while they are on one, once a day
	sameNodeMost  = 20                  // machines a round
)

// sameNodeTick asks for the machines whose pair is complete now, each of them for itself
// and those that were cut over before it. m.mu held; the platform is asked without it.
func (m *Manager) sameNodeTick() {
	if m.nodesAsked {
		return
	}
	type ask struct {
		job, row string
		vm       dest.VM
		with     map[string]dest.VM // by their jobs
		drv      dest.Driver
	}
	var asks []ask
	drivers, now := map[string]dest.Driver{}, m.now()
	for _, j := range m.Jobs {
		if len(j.PairJobs) == 0 || j.State != "done" || j.VM == nil || j.Check == nil || now.Before(j.nodeAsk) {
			continue
		}
		gap := sameNodeEvery
		if now.Sub(j.Check.Since) > sameNodeFor {
			gap = 24 * time.Hour
		}
		if j.nodeAsk = now.Add(gap); gap > sameNodeEvery && j.SameNode == nil {
			continue
		}
		a := ask{job: j.ID, row: m.restPlat(j), vm: *j.VM, with: map[string]dest.VM{}}
		for _, id := range j.PairJobs {
			if k := m.Jobs[id]; k != nil && k.State == "done" && k.VM != nil && k.Check != nil && k.Destination == j.Destination && !k.Check.Since.After(j.Check.Since) {
				a.with[id] = *k.VM
			}
		}
		if len(a.with) == 0 {
			j.SameNode = nil // the other one went back to its source, or is gone
			continue
		}
		if a.drv = drivers[j.Destination]; a.drv == nil {
			var err error
			if a.drv, err = m.driverFor(j); err != nil {
				continue
			}
			drivers[j.Destination] = a.drv
		}
		if !m.restTurn(a.row, "node "+j.ID, gap, len(a.with)+2) { // the node of each, and the cluster
			j.nodeAsk = now
			continue
		}
		if asks = append(asks, a); len(asks) == sameNodeMost {
			break
		}
	}
	if len(asks) == 0 {
		return
	}
	m.nodesAsked = true
	go func() {
		for _, a := range asks {
			node, with, known := sameNodeOf(a.drv, a.vm, a.with)
			m.mu.Lock()
			m.restOver(a.row)
			if j := m.Jobs[a.job]; j != nil && known {
				m.sameNodeSaid(j, node, with)
			}
			m.mu.Unlock()
		}
		m.mu.Lock()
		m.nodesAsked = false
		m.mu.Unlock()
	}()
}

// sameNodeOf: the node on which vm runs together with one of the others, and the job of
// that one; "" when it does with none. known: the platform said of all of them where they
// run, and has another node.
func sameNodeOf(drv dest.Driver, vm dest.VM, others map[string]dest.VM) (node, with string, known bool) {
	pr, ok := drv.(dest.PlacementReporter)
	if !ok {
		return "", "", false
	}
	mine, err := pr.RunningNode(&vm)
	if err != nil || mine == "" {
		return "", "", false
	}
	known = true
	for id, o := range others {
		o := o
		switch at, err := pr.RunningNode(&o); {
		case err != nil || at == "":
			known = false
		case at == mine && (with == "" || id < with):
			node, with = mine, id
		}
	}
	if cr, ok := drv.(dest.ClusterReporter); ok && with != "" {
		if c, err := cr.Cluster(); err != nil || c.Nodes < 2 {
			return "", "", false // there is no other node
		}
	}
	return node, with, known || with != ""
}

// sameNodeSaid keeps an answer. m.mu held.
func (m *Manager) sameNodeSaid(j *Job, node, with string) {
	k := m.Jobs[with]
	if with != "" && k == nil {
		return
	}
	var now SameNode
	if k != nil {
		now = SameNode{PairWait: *m.pairNamed(j, k), Node: node, At: m.now().UTC()}
	}
	switch was := j.SameNode; {
	case k == nil && was == nil:
		j.nodeAsk = m.now().Add(sameNodeFor) // on two nodes: not asked again
		return
	case k == nil:
		j.SameNode, j.nodeAsk = nil, m.now().Add(sameNodeFor)
		j.logStep(trace.Info, "pair.node", trace.PhOK, "the new VM and that of "+orText(was.Name, "another machine")+" run on two nodes now", nil)
	case was != nil && was.Job == now.Job && was.Node == node:
		return
	default:
		j.SameNode = &now
		j.logStep(trace.Warn, "pair.node", trace.PhOK, "the new VM and that of "+orText(j.SameNode.Name, "another machine")+", which stands in for it, run on one node ("+node+"): when that node fails, both are off. Move one of them to another node", trace.F{"node": node})
	}
	m.save()
}
