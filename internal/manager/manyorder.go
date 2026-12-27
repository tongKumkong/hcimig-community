package manager

import "time"

// An order on many machines (act.go) is carried out machine by machine, each under
// the manager's lock for itself, so that the readers and the pages are answered in
// between. Three looks that go through the whole list are not made for each machine
// then: which copies run through which gate (twice for each start), which nodes a
// removed machine leaves behind, and which machines stand in for each other. With
// 5,000 machines the first two were most of the 8 seconds that a start of all of them
// took, and the third takes 31 ms each time.

// manyLook: how old the count of the running copies may get. A copy that starts is
// added at once (runIdxAdd), and one that is over is seen by its state.
const manyLook = 100 * time.Millisecond

// manyPairs: how old the index of the machines that stand in for each other may get
// (keepPairs). It holds who they are, not what they do now.
const manyPairs = 10 * time.Second

type manyOrders struct {
	n    int // orders under way
	at   time.Time
	idx  runIdx
	gone map[string]bool // machines removed: their nodes are looked for at the end

	pairs   *pairIdx
	pairsAt time.Time
}

// manyBegins: an order on many machines begins; the func it returns ends it.
func (m *Manager) manyBegins() (over func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.many == nil {
		m.many = &manyOrders{gone: map[string]bool{}}
	}
	m.many.n++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if o := m.many; len(o.gone) > 0 {
			for _, n := range m.Nodes {
				if o.gone[n.JobID] {
					n.JobID = ""
				}
			}
			o.gone = map[string]bool{}
		}
		if m.many.n--; m.many.n == 0 {
			m.many = nil
		}
	}
}

// index: what was counted last, nil when nothing was.
func (o *manyOrders) index() runIdx {
	if o == nil {
		return nil
	}
	return o.idx
}

// pairsKept: the index that the machines of the order share, made at the first question
// (pairsNow) and again when it is too old; nil without such an order. m.mu held.
func (o *manyOrders) pairsKept(now time.Time) *pairIdx {
	if o == nil {
		return nil
	}
	if o.pairs == nil || now.Sub(o.pairsAt) > manyPairs {
		o.pairs, o.pairsAt = &pairIdx{}, now
	}
	return o.pairs
}

// look: the count of the running copies, made again when it is too old. m.mu held.
func (o *manyOrders) look(m *Manager) runIdx {
	if o.idx == nil || time.Since(o.at) > manyLook {
		o.idx, o.at = m.buildRunIdx(), time.Now()
	}
	return o.idx
}

// nodesFree: machine j is removed, and no node belongs to it any more. m.mu held.
func (m *Manager) nodesFree(j *Job) {
	for _, id := range []string{j.SourceNode, j.Receiver} {
		if n := m.Nodes[id]; n != nil && n.JobID == j.ID {
			n.JobID = ""
			if n.putBack() {
				delete(m.Nodes, id) // nothing reports under it any more (hsLeaves)
			}
		}
	}
	if m.many != nil {
		m.many.gone[j.ID] = true
		return
	}
	for _, n := range m.Nodes {
		if n.JobID == j.ID {
			n.JobID = ""
		}
	}
}
