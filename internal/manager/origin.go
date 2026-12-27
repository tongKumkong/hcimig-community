package manager

import (
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

// Origin is where a machine comes from: the site and connection it is read
// through and its place on that platform. Every listed VM, source node and
// job carries one. It is refreshed by each listing of the connection and
// kept on the job (Gone) when the source is no longer listed.
type Origin struct {
	// Site: "local" (this manager's site), a collector's or Hyper-V host's
	// name, or the address a source at another site reaches the manager
	// from.
	Site       string `json:"site"`
	Connection string `json:"connection,omitempty"`
	// Platform: vsphere | hyperv | nutanix | hci, or "agent" (an hcimig
	// agent inside the machine, not read through a platform).
	Platform   string   `json:"platform,omitempty"`
	Datacenter string   `json:"datacenter,omitempty"`
	Cluster    string   `json:"cluster,omitempty"`
	Host       string   `json:"host,omitempty"`
	Folder     string   `json:"folder,omitempty"`   // "Finance/Web"
	Networks   []string `json:"networks,omitempty"` // per network card, in card order
	// Carries: what each of those hands to its card beside its name; null: the
	// platform does not say. Never changed in place.
	Carries    []*inventory.Carries `json:"carries,omitempty"`
	Datastores []string             `json:"datastores,omitempty"`
	// Reports: for an agent inside a machine, what it can say about where
	// it is (it does not see its platform's cluster, host or datastores).
	Reports []string `json:"reports,omitempty"`
	// What the source platform calls the machine and what people wrote
	// about it there (handoff.go), read with the listing; all empty for a
	// platform that does not say. ServerID: the platform's own id (a
	// vCenter's instance UUID). VMUUID: the VM's id that is unique on that
	// platform (VMware's instance UUID; elsewhere the reference itself, so
	// left empty). BIOSUUID: the id the guest system sees as its hardware
	// (VMware's config.uuid). Notes: the VM's notes or description, at most
	// 2,000 characters. Attrs: custom attributes by name. Tags: tags as
	// "category=name", sorted.
	ServerID string            `json:"server_id,omitempty"`
	VMUUID   string            `json:"vm_uuid,omitempty"`
	BIOSUUID string            `json:"bios_uuid,omitempty"`
	Notes    string            `json:"notes,omitempty"`
	Attrs    map[string]string `json:"attributes,omitempty"`
	Tags     []string          `json:"tags,omitempty"`
	// At: when the platform last listed it. Gone: the last listing of its
	// connection no longer had it; the fields are as last seen.
	At   *time.Time `json:"at,omitempty"`
	Gone bool       `json:"gone,omitempty"`
}

// lean is a copy without the VM's notes: for answers that carry many
// machines (a dry run of the rules). Tags and attributes stay: they say
// why a rule took the machine.
func (o *Origin) lean() *Origin {
	c := o.clone()
	if c != nil {
		c.Notes = ""
	}
	return c
}

// agentReports is what an agent inside a machine reports about itself.
var agentReports = []string{"hostname", "os", "disks", "network cards and addresses"}

func (o *Origin) clone() *Origin {
	if o == nil {
		return nil
	}
	c := *o
	c.Networks = append([]string(nil), o.Networks...)
	c.Carries = append([]*inventory.Carries(nil), o.Carries...)
	c.Datastores = append([]string(nil), o.Datastores...)
	c.Reports = append([]string(nil), o.Reports...)
	c.Tags = append([]string(nil), o.Tags...)
	if o.Attrs != nil {
		c.Attrs = make(map[string]string, len(o.Attrs))
		for k, v := range o.Attrs {
			c.Attrs[k] = v
		}
	}
	return &c
}

// vmRow is one VM in a connection's list, the same shape for every kind.
type vmRow struct {
	Ref       string   `json:"ref"`
	Name      string   `json:"name"`
	Power     string   `json:"power"`
	Guest     string   `json:"guest"`
	NoSystem  bool     `json:"-"` // Guest is not a system's name (Hyper-V: the VM's guest does not say it)
	CPUs      int      `json:"cpus"`
	MemoryMB  int64    `json:"memory_mb"`
	DiskBytes int64    `json:"disk_bytes"`
	Disks     int      `json:"disks,omitempty"` // 0: the list does not say (HCI and a VM that is off)
	Snapshots bool     `json:"snapshots"`
	Notes     []string `json:"notes,omitempty"`
	// ManagedBy (vSphere): the product that made this VM and looks after it.
	ManagedBy string `json:"managed_by,omitempty"`
	// Dynamic: MemoryMB is what the VM needs, not a fixed size of it.
	Dynamic *inventory.DynamicMemory `json:"dynamic_memory,omitempty"`
	// Blocked / Error (HCI sources): why it cannot be picked.
	Blocked string  `json:"blocked,omitempty"`
	Error   string  `json:"error,omitempty"`
	Origin  *Origin `json:"origin,omitempty"`
	// Added: the job (or, without one yet, the source node) this VM is
	// already added as.
	Added string `json:"added,omitempty"`
	// UUID, BIOSUUID: the ids a list of machines names a VM by (plan.go);
	// not sent in the list of VMs.
	UUID     string `json:"-"`
	BIOSUUID string `json:"-"`
}

// listing is the last VM list of one connection, kept in memory (not in
// state.json): the console pages and searches it without asking the
// platform each time; a refresh asks again.
type listing struct {
	At    time.Time
	Took  time.Duration
	Rows  []vmRow // sorted by name
	Extra map[string]interface{}
	Err   string
	byRef map[string]int
}

type listings struct {
	mu sync.Mutex
	m  map[string]*listing
	// busy: a listing of that connection is under way; others wait for it
	// instead of asking the platform again.
	busy map[string]chan struct{}
}

// connSite is the site a connection's VMs are read at. m.mu held.
func (m *Manager) connSite(c *Connection) string {
	if c.Collector != nil && c.Collector.Name != "" {
		return c.Collector.Name
	}
	if c.Kind == "hyperv" {
		return strings.TrimSuffix(c.Name, " (Hyper-V)")
	}
	return "local"
}

// nodeSite is the site a source node is read at.
func nodeSite(n *Node) string {
	if k := siteKey(n); k != "" {
		return strings.TrimPrefix(k, "@site:")
	}
	return "local"
}

// sourceConn finds the connection a reader reads through, from what it
// said when it enrolled. m.mu held.
func (m *Manager) sourceConn(url, via string) *Connection {
	if url != "" {
		u := strings.ToLower(strings.TrimRight(url, "/"))
		for _, c := range m.Conns {
			if strings.ToLower(strings.TrimRight(c.URL, "/")) == u && c.Kind != "hci" {
				return c
			}
		}
	}
	if via != "" {
		for _, c := range m.Conns {
			if c.Collector != nil && c.Collector.Name == via {
				return c
			}
		}
		for _, name := range []string{via, via + " (Hyper-V)"} {
			if c := m.Conns[name]; c != nil && c.Kind == "hyperv" {
				return c
			}
		}
	}
	return nil
}

// readerConn finds the connection a reader that enrolled reads through.
// When several connections have its address, the address alone does not
// decide: the connection whose collector started it (via), or that started
// that VM's reader itself (ref), is taken; then the one the reader was
// bound to before (prev); then the admin's. Between connections of
// different accounts with nothing to tell them apart, none is taken: a
// connection someone else added with the same address never gains a
// reader it did not start. m.mu held.
func (m *Manager) readerConn(url, via, ref, prev string) *Connection {
	if url == "" {
		return m.sourceConn("", via)
	}
	u := strings.ToLower(strings.TrimRight(url, "/"))
	var cands []*Connection
	for _, c := range m.Conns {
		if strings.ToLower(strings.TrimRight(c.URL, "/")) == u && c.Kind != "hci" {
			cands = append(cands, c)
		}
	}
	switch len(cands) {
	case 0:
		return m.sourceConn("", via)
	case 1:
		return cands[0]
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].Name < cands[j].Name })
	// one: the only candidate for which ok holds (nil: none, or several).
	one := func(ok func(*Connection) bool) *Connection {
		var hit *Connection
		for _, c := range cands {
			if ok(c) {
				if hit != nil {
					return nil
				}
				hit = c
			}
		}
		return hit
	}
	if via != "" {
		if c := one(func(c *Connection) bool { return c.Collector != nil && c.Collector.Name == via }); c != nil {
			return c
		}
	}
	if ref != "" {
		conns.mu.Lock()
		c := one(func(c *Connection) bool { return conns.children[c.Name+"/"+ref] != nil })
		conns.mu.Unlock()
		if c != nil {
			return c
		}
	}
	if c := one(func(c *Connection) bool { return c.Name == prev }); c != nil {
		return c
	}
	if c := one(func(c *Connection) bool { return c.Account == "" }); c != nil {
		return c
	}
	for _, c := range cands[1:] {
		if c.Account != cands[0].Account {
			return nil
		}
	}
	return cands[0] // all added by one account: the same scope either way
}

// nodeOrigin sets n.Origin: from the last listing of its connection when it
// is read through one, otherwise what an agent inside the machine knows.
// m.mu held.
func (m *Manager) nodeOrigin(n *Node) {
	if n.Kind != "agent" {
		return
	}
	if n.Conn != "" && n.VMRef != "" {
		if o := m.listedOrigin(n.Conn, n.VMRef); o != nil {
			n.Origin = o
			return
		}
		if n.Origin == nil || n.Origin.Connection != n.Conn {
			o := &Origin{Site: nodeSite(n), Connection: n.Conn}
			if c := m.Conns[n.Conn]; c != nil {
				o.Platform = c.Kind
			}
			if n.Machine != nil {
				o.Host = n.Machine.Host
			}
			n.Origin = o
		}
		return
	}
	o := &Origin{Site: nodeSite(n), Platform: "agent", Reports: agentReports}
	if n.Machine != nil {
		o.Host = n.Machine.Host
		switch n.Machine.Platform {
		case "vmware", "hyperv", "nutanix", "scp":
			o.Platform = n.Machine.Platform
		}
		// Nobody names its networks: the subnets of its cards stand for them,
		// so that each card can get a network of its own.
		o.Networks = inventory.CardNets(n.Machine.NICs)
	}
	n.Origin = o
}

// listedOrigin is a copy of the origin of ref in the last listing of conn,
// nil when it is not there.
func (m *Manager) listedOrigin(conn, ref string) *Origin {
	m.lists.mu.Lock()
	defer m.lists.mu.Unlock()
	l := m.lists.m[conn]
	if l == nil {
		return nil
	}
	i, ok := l.byRef[ref]
	if !ok {
		return nil
	}
	return l.Rows[i].Origin.clone()
}

// listedPower: the power of ref in the last listing of conn ("" when it is
// not there).
func (m *Manager) listedPower(conn, ref string) string {
	m.lists.mu.Lock()
	defer m.lists.mu.Unlock()
	l := m.lists.m[conn]
	if l == nil {
		return ""
	}
	if i, ok := l.byRef[ref]; ok {
		return l.Rows[i].Power
	}
	return ""
}

// listedPowerAt: listedPower and when that listing was taken.
func (m *Manager) listedPowerAt(conn, ref string) (string, time.Time) {
	m.lists.mu.Lock()
	defer m.lists.mu.Unlock()
	l := m.lists.m[conn]
	if l == nil {
		return "", time.Time{}
	}
	if i, ok := l.byRef[ref]; ok {
		return l.Rows[i].Power, l.At
	}
	return "", time.Time{}
}

// refreshOrigins brings the origin of every source node and job of conn up
// to date after a listing. A source no longer listed keeps what was last
// seen, marked Gone. m.mu held.
func (m *Manager) refreshOrigins(conn string, l *listing) {
	for _, n := range m.Nodes {
		if n.VMRef == "" {
			continue
		}
		i, ok := l.byRef[n.VMRef]
		if n.Conn != conn && (!ok || m.movedHere(n, m.Conns[conn]) == nil) {
			continue
		}
		if ok {
			n.Origin = l.Rows[i].Origin.clone()
			if n.Conn != conn && n.Origin != nil {
				n.Origin.Connection = n.Conn // read through that one still: who may see it stays as it was (jobKeys)
			}
		} else if _, to := m.movedTo(n); to != nil {
			continue // on another host of its cluster: its place is in that one's list
		} else if n.Origin != nil && !n.Origin.Gone {
			n.Origin = n.Origin.clone()
			n.Origin.Gone = true
		}
		if n.JobID != "" {
			if j := m.Jobs[n.JobID]; j != nil && j.SourceNode == n.ID {
				j.Origin = n.Origin.clone()
			}
		}
	}
	for _, j := range m.Jobs {
		if j.Origin == nil || j.Origin.Connection != conn || j.Origin.Gone {
			continue
		}
		if n := m.Nodes[j.SourceNode]; n == nil || n.Conn != conn {
			// The source node is gone: the VM's place stays on the job.
			if _, listed := l.byRef[j.SourceRef]; !listed || j.SourceRef == "" {
				j.Origin = j.Origin.clone()
				j.Origin.Gone = true
			}
		}
	}
}
