package manager

// The orders a node gets with the answer to its poll, and what becomes of
// them when that answer does not arrive.
//
// An order left the queue when it was put into an answer. An answer can be
// lost on its way (a link that breaks, a firewall that forgot the
// connection, a program that ends at that moment), and its orders were lost
// with it: a copy that never began stayed "copying" for ever, a stop
// stopped nothing, services stayed stopped on a source.
//
// So every order has a mark (Command.Order), and a node says with each poll
// which order it took last. What it was given after that one did not
// arrive: it is given again, in its order and before anything new. A node
// takes an answer whole or not at all and polls again only when it has
// taken it, so it never gets an order twice. A program from before the
// marks says none, and nothing is kept for it.
//
// A reader also says with each poll which copy it runs. A job that counts
// as copying while its reader says twice in a row that it runs nothing has
// lost its copy (the end of it was never heard, the reader was started
// anew): the copy is ended here and ordered again (passwatch.go). A final
// copy is ordered with the number it had, and a new VM that finished it
// already answers so: nothing is copied or adapted twice.

import (
	"encoding/json"
	"strconv"
)

// nodeWord is what a node says with a poll. Order, Runs and Record are nil
// from a program that does not say them.
type nodeWord struct {
	Status json.RawMessage `json:"status"`
	// Order: the mark of the order it took last ("": none since it was
	// started).
	Order *string `json:"order"`
	// Runs: the copy a reader runs.
	Runs *NodeRuns `json:"runs"`
	// Record: the session of the record of writes an agent holds in its
	// memory ("": none; agentrecord.go).
	Record *string `json:"record"`
	// Managers: the addresses that it knows this manager at (addresses.go).
	Managers *Addresses `json:"managers"`
}

// NodeRuns is the copy a reader runs, from the moment it takes the order
// until the manager has its report of the end. An empty Job: none.
type NodeRuns struct {
	Job  string `json:"job"`
	Pass int    `json:"pass"`
}

// enqueue gives n an order, which goes out with the answer to its poll, and
// returns its mark. m.mu held.
func (m *Manager) enqueue(n *Node, c Command) string {
	m.orderNo++
	c.no = m.orderNo
	c.Order = m.runID + "-" + strconv.FormatInt(m.orderNo, 10)
	n.queue = append(n.queue, c)
	select {
	case n.wake <- struct{}{}:
	default:
	}
	return c.Order
}

// ordered: an order of one of these kinds waits for n to fetch it, or was
// given to it and may not have arrived. m.mu held.
func (n *Node) ordered(cmds ...string) bool {
	for _, q := range [][]Command{n.given, n.queue} {
		for i := range q {
			if contains(cmds, q[i].Cmd) {
				return true
			}
		}
	}
	return false
}

// without: the orders of q that are not of this kind.
func without(q []Command, cmd string) (left []Command) {
	for _, c := range q {
		if c.Cmd != cmd {
			left = append(left, c)
		}
	}
	return left
}

// notFetched: n has not seen the order for this copy of the job. m.mu held.
func (n *Node) notFetched(job string, pass int) bool {
	for i := range n.queue {
		if c := &n.queue[i]; c.Cmd == "sync" && c.Job == job && c.Pass == pass {
			return true
		}
	}
	return false
}

// nodeSaid takes n's word on its last order and on what it runs. m.mu held.
func (n *Node) nodeSaid(w *nodeWord) {
	sent := len(n.given) > 0
	n.marks = w.Order != nil
	if !n.marks {
		n.given = nil
	}
	for i := range n.given {
		if n.given[i].Order == *w.Order {
			n.given = n.given[i+1:]
			break
		}
	}
	switch {
	case w.Runs == nil:
		n.runs, n.runsSaid = nil, 0
	case n.runs == nil || *n.runs != *w.Runs || sent:
		n.runs, n.runsSaid = w.Runs, 1 // its first word after the orders it was given
	default:
		n.runsSaid++
	}
}

// takeOrders hands n what it was given and did not take, and what waits for
// it; upTo: an order with a higher number that changes a machine for good
// stays, with all that follow it (ordersOnDisk). m.mu held.
func (m *Manager) takeOrders(n *Node, upTo int64) []Command {
	var q []Command
	for i := range n.given {
		if m.orderStands(n, &n.given[i]) {
			q = append(q, n.given[i])
		}
	}
	var later []Command // of a job whose source is looked at (lookfirst.go)
	for i := range n.queue {
		c := &n.queue[i]
		if !m.orderStands(n, c) {
			continue
		}
		if m.waitsForLook(c) || behind(later, c.Job) {
			later = append(later, *c)
			continue
		}
		if c.no > upTo && lasting(*c) {
			n.queue = append(later, n.queue[i:]...)
			if n.given = nil; n.marks {
				n.given = q
			}
			return q
		}
		q = append(q, *c)
	}
	n.queue, n.given = later, nil
	if n.marks {
		n.given = q
	}
	return q
}

// behind: an order of this job is among those that wait, so its next ones wait too.
func behind(later []Command, job string) bool {
	for i := range later {
		if job != "" && later[i].Job == job {
			return true
		}
	}
	return false
}

// orderStands: c is still to be carried out. An order can reach its node
// long after it was given (the node was out of reach, or its answer was
// lost), when what it was for is over: a source is not started beside the
// new VM that took over, a copy that was given up is not begun. m.mu held.
func (m *Manager) orderStands(n *Node, c *Command) bool {
	j := m.Jobs[c.Job]
	switch c.Cmd {
	case "sync":
		return j != nil && (j.State == "syncing" || j.State == "cutover") && j.PassNo == c.Pass && j.Stopping == nil
	case "drop":
		// The new VM's session is made by the source: the one a later copy
		// has now is not the one that was to end.
		return j != nil && j.PassNo == c.Pass
	case "serve":
		return j != nil && j.Receiver == n.ID
	case CmdMomentGo:
		return j != nil && j.State == "cutover" && j.PassNo == c.Pass
	case CmdCutPower:
		return j != nil && j.SrcShutting != nil && j.SrcShutting.CutOrdered != nil
	case "start-source", "reconnect-source":
		// Asked for again after the copy that runs, when it is still to be
		// done (srcBackAgainTick).
		return j == nil || j.State != "syncing" && j.State != "cutover" && j.State != "done"
	case CmdRecordOff:
		return !m.oldRecordOn(n)
	case CmdTidySource:
		return j != nil && (j.SourceLeft != nil || j.LeftAgain != nil)
	case CmdKeepServices:
		return j != nil && (j.State == "done" || j.svcLookID != "") // (servicesAsk)
	case "start-services":
		return j == nil || j.SourceNode != n.ID || j.State != "done" && (j.State != "cutover" || len(j.SrcServices) == 0 || j.SrcSvcAgain != "" && finalOver(j) && j.StartOrdered == nil)
	case CmdServicesLook:
		return j != nil && j.svcLookID == c.Options["id"] // else nobody waits for the answer any more
	}
	if j != nil && offOrder(j, c) {
		return !wentBackNow(j) // (a cutover that is given up takes it back: offOrderBack)
	}
	return true
}

// ordersOverEnrol: the orders n has not taken that are for its machine, not
// for the program that ran on it: they are kept when it enrolls again (its
// program was started anew). A copy and everything about one ended with
// that program (readerEnrolled), and an order to go off is not carried out
// by a machine that may just have been started again by a person. m.mu held.
func (n *Node) ordersOverEnrol() []Command {
	var keep []Command
	for _, q := range [][]Command{n.given, n.queue} {
		for _, c := range q {
			switch c.Cmd {
			case "start-source", "reconnect-source", "start-services", CmdKeepServices:
				keep = append(keep, c)
			case "uninstall":
				if !c.Shutdown && !c.Disconnect {
					keep = append(keep, c)
				}
			}
		}
	}
	return keep
}

// removalOver: hcimig was installed again on n's machine. The removal that was
// asked for was that of the one before, and so is an order for it that waits.
// m.mu held.
func (n *Node) removalOver() {
	n.Removal, n.given, n.queue = nil, without(n.given, "uninstall"), without(n.queue, "uninstall")
}
