package manager

// What hcimig keeps on a Nutanix cluster for the next copy of a VM (its
// protection domain for the VM and the snapshots in it), once there is no next
// copy: the migration is done, or the VM is no longer read.
//
// Taking it away can take days. A cluster does not delete a protection domain
// with somebody else's snapshot in it, and a backup product keeps its own of a
// VM in the domain the VM is in. So it is a task in the connection's record,
// done again until nothing is left, also by a manager that was started again
// meanwhile. The platform check of the connection says what waits, and for
// what. A person is told once, and only when the cluster refuses hcimig: other
// people's snapshots end by themselves.
//
// The same VM may be migrated again at any time, and a new migration uses the
// same names on the cluster. A try that runs then ends, and the first copy waits
// for its end (keptGate): it would lose its snapshot to it.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/nutanix"
	"hcimig/internal/trace"
)

// KeptThere is one such task (Connection.Kept).
type KeptThere struct {
	VM    string    `json:"vm"` // its uuid
	Name  string    `json:"name,omitempty"`
	Next  time.Time `json:"next"`
	Tries int       `json:"tries,omitempty"`
	Why   string    `json:"why,omitempty"` // what the last try said
	// Refused: so many tries in a row the cluster refused hcimig, or did not
	// answer; 0 while the task only waits for snapshots that are not hcimig's.
	Refused int `json:"refused,omitempty"`
	busy    bool
}

// keptWaits: how long after the VM's reader was stopped the first try comes (the
// reader closes its copy first), and how long after each try that did not do it
// the next; the last one goes on.
var keptWaits = []time.Duration{2 * time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}

const (
	keptTold    = 4      // so many refused tries (about seven hours) and a person is told
	keptShown   = 5      // the platform check names so many VMs
	keptCheckID = "kept" // its line there
	keptByHand  = "delete it in Prism: the snapshots and protection domains whose names start with hcimig-"
)

func (k *KeptThere) who() string {
	if k.Name != "" {
		return k.Name
	}
	return k.VM
}

// nutanixRelease: no copy of VM ref follows, or it is no longer read. What was
// kept on the cluster for the next copy is taken away (keptTick). m.mu held.
func (m *Manager) nutanixRelease(c *Connection, ref string) {
	k := &KeptThere{VM: ref, Next: m.now().Add(keptWaits[0]).UTC()}
	for _, n := range m.Nodes {
		if n.Conn == c.Name && n.VMRef == ref {
			k.Name = n.Name
		}
	}
	c.dropKept(ref)
	c.Kept = append(c.Kept, k)
	m.save()
}

// dropKept ends the task for VM ref. m.mu held.
func (c *Connection) dropKept(ref string) {
	var keep []*KeptThere
	for _, k := range c.Kept {
		if k.VM != ref {
			keep = append(keep, k)
		}
	}
	c.Kept = keep
}

// readsOn: a migration that is not finished reads VM ref of conn. m.mu held.
func (m *Manager) readsOn(conn, ref string) bool {
	for _, j := range m.Jobs {
		if s := m.Nodes[j.SourceNode]; s != nil && s.Conn == conn && s.VMRef == ref && j.State != "done" {
			return true
		}
	}
	return false
}

// removingOn: the reader of VM ref of conn still removes what the last copy made
// there. What was kept for a next copy goes after that: the two would meet at the
// same snapshots. m.mu held.
func (m *Manager) removingOn(conn, ref string) bool {
	for _, j := range m.Jobs {
		if s := m.Nodes[j.SourceNode]; s != nil && s.Conn == conn && s.VMRef == ref && s.online() && j.removing() {
			return true
		}
	}
	return false
}

// readsVM: a migration that is not finished reads the Nutanix VM ref, through
// whatever connection (a removed one is often added again, under another name).
// m.mu held.
func (m *Manager) readsVM(ref string) bool {
	for _, j := range m.Jobs {
		if s := m.Nodes[j.SourceNode]; s != nil && s.VMRef == ref && s.Machine != nil && s.Machine.Platform == "nutanix" && j.State != "done" {
			return true
		}
	}
	return false
}

// keptRun is one try. used: a migration reads the VM (again), before the try or
// since it began; what is kept is its own now, and err says nothing then.
func (m *Manager) keptRun(c *Connection, ref string) (used bool, err error) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	m.mu.Lock()
	if m.readsVM(ref) {
		m.mu.Unlock()
		return true, nil
	}
	if m.keptRuns == nil {
		m.keptRuns = map[string]context.CancelFunc{}
	}
	m.keptRuns[ref] = stop
	m.mu.Unlock()
	err = nutanixGiveBack(ctx, m, c, ref)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.keptRuns, ref)
	return m.readsVM(ref), err
}

// keptGate: why a copy of src has to wait ("": it can start): what an earlier
// migration of the same VM kept on the cluster is being removed. That ends now;
// the copy starts when it has ended (sourceGate). m.mu held.
func (m *Manager) keptGate(src *Node) string {
	stop := m.keptRuns[src.VMRef]
	if stop == nil || src.VMRef == "" {
		return ""
	}
	stop()
	return "hcimig is still removing the snapshot that it kept on the cluster for an earlier migration of " + src.Name
}

// keptTick starts the tries that are due. m.mu held.
func (m *Manager) keptTick() {
	for _, c := range m.Conns {
		for _, k := range append([]*KeptThere(nil), c.Kept...) {
			switch {
			case k.busy || m.now().Before(k.Next) || m.removingOn(c.Name, k.VM):
			case m.readsOn(c.Name, k.VM):
				// Read by another reader, or migrated again: its copies need
				// what is kept, and the end of that migration comes here again.
				c.dropKept(k.VM)
				c.keptInCheck()
				m.save()
			default:
				k.busy = true
				cc := *c
				go m.keptTry(&cc, k)
			}
		}
	}
}

// keptTry is one try of task k.
func (m *Manager) keptTry(c *Connection, k *KeptThere) {
	used, err := m.keptRun(c, k.VM)
	m.mu.Lock()
	defer m.mu.Unlock()
	c = m.curConn(c)
	k.busy = false
	if used {
		return // keptTick looks whose it is
	}
	m.keptSaid(c, k, err)
	if err == nil {
		// Unless the VM was read, and its reader stopped, once more meanwhile.
		for _, x := range c.Kept {
			if x == k {
				c.dropKept(k.VM)
				break
			}
		}
	}
	c.keptInCheck()
	m.save()
}

// keptSaid records how a try of k ended, and when the next one is. m.mu held.
func (m *Manager) keptSaid(c *Connection, k *KeptThere, err error) {
	f := trace.F{"vm": k.VM, "connection": c.Name}
	if err == nil {
		m.tr.Event(trace.Info, "source.snapshot-remove", fmt.Sprintf("Nutanix VM %s is no longer read: what was kept on the cluster for its next copy is removed", k.who()), f)
		return
	}
	k.Tries++
	wait := keptWaits[len(keptWaits)-1]
	if k.Tries < len(keptWaits) {
		wait = keptWaits[k.Tries]
	}
	k.Next = m.now().Add(wait).UTC()
	k.Why = clip(trace.Redact(strings.TrimPrefix(err.Error(), "nutanix: ")), 500)
	lvl := trace.Warn
	if k.Refused++; strings.Contains(err.Error(), nutanix.HeldText) {
		lvl, k.Refused = trace.Info, 0
	}
	said := fmt.Sprintf("Nutanix VM %s is no longer read, and what was kept on the cluster for its next copy is not all removed (%s)", k.who(), k.Why)
	m.tr.Event(lvl, "source.snapshot-remove", said+"; it is tried again in "+wait.String(), f)
	if k.Refused == keptTold {
		m.notify("problem", "source.left", nil, said+". hcimig goes on trying once a day; or "+keptByHand)
	}
}

// nutanixGiveBack takes away what hcimig keeps on c's cluster for VM ref (a
// variable for tests).
var nutanixGiveBack = func(ctx context.Context, m *Manager, c *Connection, ref string) error {
	cl, err := m.nutanixClient(c)
	if err != nil {
		return err
	}
	defer cl.Close()
	return cl.RemoveKept(ctx, ref, m.ID)
}

// keptGoodbye: c is removed, and its sign-in with it. What still lies on its
// cluster is taken away with a copy of the sign-in in memory; after a few tries
// a person is told. m.mu held.
func (m *Manager) keptGoodbye(c *Connection) {
	for _, k := range c.Kept {
		cc, k, first := *c, *k, k.Next.Sub(m.now())
		if first > keptWaits[0] {
			first = 0 // tried before, and waiting for the next time
		}
		go func() {
			var err error
			for _, wait := range []time.Duration{first, keptWaits[1], keptWaits[2]} {
				time.Sleep(wait)
				var used bool
				if used, err = m.keptRun(&cc, k.VM); used {
					return // the cluster was added again: the end of that migration takes it away
				} else if err == nil {
					break
				}
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if err == nil {
				m.keptSaid(&cc, &k, nil)
				return
			}
			said := fmt.Sprintf("the connection %s was removed, and what hcimig kept on that cluster for VM %s is not all removed (%v)", cc.Name, k.who(), err)
			m.tr.Event(trace.Warn, "source.snapshot-remove", said, trace.F{"vm": k.VM, "connection": cc.Name})
			m.notify("problem", "source.left", nil, said+": "+keptByHand)
		}()
	}
}

// keptInCheck puts what waits on c's cluster into its platform check, or takes
// the line away when nothing does. m.mu held.
func (c *Connection) keptInCheck() {
	if c.Check == nil {
		return
	}
	r := *c.Check // the old one may be on its way to a browser
	r.Checks = nil
	for _, x := range c.Check.Checks {
		if x.ID != keptCheckID {
			r.Checks = append(r.Checks, x)
		}
	}
	if x := c.keptLine(); x != nil {
		r.Checks = append(r.Checks, *x)
	}
	r.Finish()
	c.Check = &r
}

// keptLine is that line: a quiet one while hcimig only waits, a warning when
// the cluster goes on refusing.
func (c *Connection) keptLine() *compat.Check {
	x := &compat.Check{ID: keptCheckID, Title: "What hcimig still has there for VMs it no longer reads", Status: compat.OK}
	refused := func(k *KeptThere) bool { return k.Refused >= keptTold }
	var l []*KeptThere
	for _, k := range c.Kept {
		if k.Tries > 0 {
			l = append(l, k)
		}
		if refused(k) {
			x.Status, x.Fix = compat.Warn, keptByHand+". This line goes when hcimig finds nothing more"
		}
	}
	if len(l) == 0 {
		return nil
	}
	sort.SliceStable(l, func(i, j int) bool { return refused(l[i]) && !refused(l[j]) })
	var s []string
	more := len(l) - keptShown
	if more > 0 {
		l = l[:keptShown]
	}
	for _, k := range l {
		s = append(s, fmt.Sprintf("%s: %s, tried again %s", k.who(), k.Why, k.Next.UTC().Format("2006-01-02 15:04 UTC")))
	}
	if more > 0 {
		s = append(s, fmt.Sprintf("and %d more VM(s)", more))
	}
	x.Detail = strings.Join(s, "; ")
	return x
}
