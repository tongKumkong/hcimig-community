package manager

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// listMaxAge: a listing younger than this is answered from memory unless a
// refresh is asked for.
const listMaxAge = 10 * time.Minute

// listConn returns the VM list of c: the one in memory when it is younger
// than maxAge (maxAge < 0: always ask the platform). Several callers at
// once share one listing. Each new listing refreshes the origins of the
// connection's sources and jobs.
func (m *Manager) listConn(c *Connection, maxAge time.Duration) (*listing, error) {
	k := connKinds[c.Kind]
	if k == nil {
		return nil, fmt.Errorf("a %s connection has no VMs to pick", c.Kind)
	}
	if c.Kind == "hyperv" {
		// The host agent sends its list itself and listVMs asks it again
		// when it is older than 30 s: nothing to keep here.
		maxAge = -1
	}
	name := c.Name
	var ch chan struct{}
	for waited := false; ; {
		m.lists.mu.Lock()
		l := m.lists.m[name]
		if l != nil && (waited || maxAge >= 0 && time.Since(l.At) <= maxAge) {
			m.lists.mu.Unlock()
			return l, nil
		}
		if b := m.lists.busy[name]; b != nil {
			m.lists.mu.Unlock()
			<-b
			waited = true
			continue
		}
		ch = make(chan struct{})
		m.lists.busy[name] = ch
		m.lists.mu.Unlock()
		break
	}
	defer func() {
		m.lists.mu.Lock()
		delete(m.lists.busy, name)
		close(ch)
		m.lists.mu.Unlock()
	}()
	start := time.Now()
	rows, extra, err := k.listVMs(m, c)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool { return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name) })
	m.mu.Lock()
	site := m.connSite(c)
	m.mu.Unlock()
	now := time.Now().UTC()
	l := &listing{At: now, Took: time.Since(start), Rows: rows, Extra: extra, byRef: make(map[string]int, len(rows))}
	for i := range rows {
		o := rows[i].Origin
		if o == nil {
			o = &Origin{}
			rows[i].Origin = o
		}
		o.Site, o.Connection, o.Platform, o.At = site, name, c.Kind, &now
		l.byRef[rows[i].Ref] = i
	}
	m.lists.mu.Lock()
	m.lists.m[name] = l
	m.lists.mu.Unlock()
	m.mu.Lock()
	m.refreshOrigins(name, l)
	m.oldPower(c, l)
	m.offListed(c, l)
	m.save()
	m.mu.Unlock()
	return l, nil
}

// forgetListing drops the list of a removed connection.
func (m *Manager) forgetListing(name string) {
	m.lists.mu.Lock()
	delete(m.lists.m, name)
	m.lists.mu.Unlock()
}

// addedOf maps the VMs of conn already added to their job (or source node
// without a job). m.mu held.
func (m *Manager) addedOf(conn string) map[string]string {
	out := map[string]string{}
	for _, n := range m.Nodes {
		if n.Conn != conn || n.VMRef == "" || n.Kind != "agent" {
			continue
		}
		if j := m.Jobs[n.JobID]; j != nil && j.SourceNode == n.ID {
			out[n.VMRef] = j.ID
		} else if out[n.VMRef] == "" {
			out[n.VMRef] = n.ID
		}
	}
	for _, j := range m.Jobs {
		if j.SourceRef != "" && j.Origin != nil && j.Origin.Connection == conn && out[j.SourceRef] == "" {
			out[j.SourceRef] = j.ID
		}
	}
	return out
}

// vmFilter is the filter of GET /api/connections/<name>/vms.
type vmFilter struct {
	q, datacenter, cluster, host, folder, power, added string
}

func vmFilterOf(r *http.Request) vmFilter {
	q := r.URL.Query()
	return vmFilter{q: strings.ToLower(strings.TrimSpace(q.Get("q"))), datacenter: q.Get("datacenter"), cluster: q.Get("cluster"),
		host: q.Get("host"), folder: strings.Trim(q.Get("folder"), "/"), power: q.Get("power"), added: q.Get("added")}
}

// filter: a scope of a batch, a dry run or a rule's networks as that filter.
func (s BatchSelect) filter() vmFilter {
	return vmFilter{q: strings.ToLower(strings.TrimSpace(s.Q)), datacenter: s.Datacenter, cluster: s.Cluster, host: s.Host,
		folder: strings.Trim(s.Folder, "/"), power: s.Power}
}

func (f vmFilter) match(v *vmRow, added string) bool {
	o := v.Origin
	if o == nil {
		o = &Origin{}
	}
	switch {
	case f.datacenter != "" && o.Datacenter != f.datacenter,
		f.cluster != "" && o.Cluster != f.cluster,
		f.host != "" && o.Host != f.host,
		f.folder != "" && o.Folder != f.folder && !strings.HasPrefix(o.Folder, f.folder+"/"),
		f.power != "" && v.Power != f.power,
		f.added == "yes" && added == "",
		f.added == "no" && added != "":
		return false
	}
	return f.q == "" || strings.Contains(strings.ToLower(v.Name), f.q) || strings.ToLower(v.Ref) == f.q ||
		strings.Contains(strings.ToLower(v.Guest), f.q)
}

// pageOf reads page (from 1) and page_size (0, the default: everything).
func pageOf(r *http.Request, max int) (page, size int, err error) {
	q := r.URL.Query()
	page, size = 1, 0
	if s := q.Get("page"); s != "" {
		if page, err = strconv.Atoi(s); err != nil || page < 1 {
			return 0, 0, errors.New("page is a number from 1")
		}
	}
	if s := q.Get("page_size"); s != "" {
		if size, err = strconv.Atoi(s); err != nil || size < 1 || size > max {
			return 0, 0, fmt.Errorf("page_size is a number from 1 to %d", max)
		}
	}
	return page, size, nil
}

func listAge(r *http.Request) time.Duration {
	if r.URL.Query().Get("refresh") == "1" {
		return -1
	}
	return listMaxAge
}

// hConnVMs is GET /api/connections/<name>/vms.
func (m *Manager) hConnVMs(w http.ResponseWriter, r *http.Request, c *Connection) {
	page, size, err := pageOf(r, 5000)
	if err != nil {
		fail(w, 400, err)
		return
	}
	l, err := m.listConn(c, listAge(r))
	if err != nil {
		failKind(w, err)
		return
	}
	f := vmFilterOf(r)
	m.mu.Lock()
	added := m.addedOf(c.Name)
	m.mu.Unlock()
	if r.URL.Query().Get("format") == "csv" {
		m.connVMsCSV(w, r, c, l, f, added)
		return
	}
	out := []vmRow{}
	total := 0
	from, to := 0, -1
	if size > 0 {
		from, to = (page-1)*size, page*size
	}
	for i := range l.Rows {
		v := &l.Rows[i]
		a := added[v.Ref]
		if !f.match(v, a) {
			continue
		}
		if total >= from && (to < 0 || total < to) {
			row := *v
			row.Added = a
			out = append(out, row)
		}
		total++
	}
	res := map[string]interface{}{}
	for k, v := range l.Extra {
		res[k] = v
	}
	res["vms"], res["total"], res["listed"] = out, total, len(l.Rows)
	res["page"], res["page_size"] = page, size
	res["listed_at"], res["age_seconds"], res["took_ms"] = l.At, int(time.Since(l.At).Seconds()), l.Took.Milliseconds()
	writeJSON(w, 200, res)
}

type treeNode struct {
	Name     string      `json:"name"`
	VMs      int         `json:"vms"`
	Added    int         `json:"added"`
	Path     string      `json:"path,omitempty"` // by=folder: the folder's path, as select.folder takes it
	Children []*treeNode `json:"children,omitempty"`
	idx      map[string]*treeNode
}

func (t *treeNode) child(name string) *treeNode {
	if t.idx == nil {
		t.idx = map[string]*treeNode{}
	}
	c := t.idx[name]
	if c == nil {
		c = &treeNode{Name: name}
		t.idx[name] = c
		t.Children = append(t.Children, c)
	}
	return c
}

func (t *treeNode) sort() {
	sort.Slice(t.Children, func(i, j int) bool { return strings.ToLower(t.Children[i].Name) < strings.ToLower(t.Children[j].Name) })
	for _, c := range t.Children {
		c.sort()
	}
}

// hConnTree is GET /api/connections/<name>/tree: datacenter > cluster >
// host, with VM counts and how many are already added.
func (m *Manager) hConnTree(w http.ResponseWriter, r *http.Request, c *Connection) {
	l, err := m.listConn(c, listAge(r))
	if err != nil {
		failKind(w, err)
		return
	}
	m.mu.Lock()
	added := m.addedOf(c.Name)
	m.mu.Unlock()
	root := &treeNode{Name: c.Name}
	by := r.URL.Query().Get("by")
	switch by {
	case "", "host":
		by = "host"
	case "folder":
	default:
		fail(w, 400, fmt.Errorf("by is host (datacenter > cluster > host) or folder (datacenter > VM folders)"))
		return
	}
	for i := range l.Rows {
		v := &l.Rows[i]
		a := 0
		if added[v.Ref] != "" {
			a = 1
		}
		if by == "folder" {
			// Datacenter > each level of the VM folder; a VM counts in its
			// folder and in every folder above it. "" : not in a folder.
			t := root.child(v.Origin.Datacenter)
			t.VMs++
			t.Added += a
			root.VMs++
			root.Added += a
			path := ""
			for _, seg := range strings.Split(strings.Trim(v.Origin.Folder, "/"), "/") {
				if path == "" {
					path = seg
				} else {
					path += "/" + seg
				}
				t = t.child(seg)
				t.Path = path
				t.VMs++
				t.Added += a
			}
			continue
		}
		dc := root.child(v.Origin.Datacenter)
		cl := dc.child(v.Origin.Cluster)
		h := cl.child(v.Origin.Host)
		for _, t := range []*treeNode{root, dc, cl, h} {
			t.VMs++
			t.Added += a
		}
	}
	root.sort()
	writeJSON(w, 200, map[string]interface{}{"connection": c.Name, "by": by, "vms": root.VMs, "added": root.Added,
		"datacenters": root.Children, "listed_at": l.At, "age_seconds": int(time.Since(l.At).Seconds())})
}
