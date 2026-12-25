package manager

// A collector is a small VM the manager puts at a VMware site or on a
// Nutanix AHV cluster, booted from the hcimig ISO in COLLECTOR mode. It runs
// the agentless readers there, next to vSphere or Prism, so a slow link to
// the HCI site carries only the blocks that changed. A vSphere or Nutanix
// connection has at most one; attaching a VM goes through it while it
// reports in, and is done by the manager itself otherwise. The platform
// calls are behind collectorSite (collectorsite.go).

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/compat"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// Collector is the collector of one vSphere or Nutanix connection. It is
// kept in state.json; the login it needs is not (see Connection). For a
// Nutanix one, Place is the cluster, Datastore the storage container, ISO
// the image's name in Prism and VMRef the VM's uuid (collectorsite.go).
type Collector struct {
	// Pending: an update or removal asked with wait (collectorask.go).
	Pending   *CollectorPending `json:"pending,omitempty"`
	Name      string            `json:"name"`
	VMRef     string            `json:"vm_ref,omitempty"` // the collector VM in vSphere (or its uuid in Prism)
	Place     string            `json:"place"`
	Datastore string            `json:"datastore"`
	Network   string            `json:"network"`
	ISO       string            `json:"iso,omitempty"` // path inside the datastore (Prism: the image's name)
	IP        string            `json:"ip,omitempty"`
	GW        string            `json:"gw,omitempty"`
	DNS       string            `json:"dns,omitempty"`
	// CPUs, MemoryMB: the size its VM is made with, as ordered (0: the
	// default) or as an update found it on the platform.
	CPUs     int `json:"cpus,omitempty"`
	MemoryMB int `json:"memory_mb,omitempty"`
	// Remote: the collector is at another site and reaches the manager
	// through the public listener with the join code JoinCode (an id).
	Remote   bool   `json:"remote,omitempty"`
	JoinCode string `json:"join_code,omitempty"`
	joinCode string // the code itself, until it is written into the ISO
	// State: uploading | creating | starting | waiting | ready | failed | removing
	State string `json:"state"`
	// Step: while removing, where the removal is: stopping-readers (the
	// collector is told to stop its readers; up to the detach wait) |
	// deleting-vm (its VM is powered off and deleted in vSphere).
	Step     string    `json:"step,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	Progress int       `json:"progress,omitempty"` // upload, percent
	Late     bool      `json:"late,omitempty"`     // waiting longer than expected
	NodeID   string    `json:"node_id,omitempty"`
	Started  time.Time `json:"started"`
	// VMs read through this collector. The manager sends them again when
	// the collector reports in without them (it rebooted) and the
	// connection's password is known.
	VMs  []CollectorVM        `json:"vms,omitempty"`
	sent map[string]time.Time // VM -> last attach sent
	// Enrolled: when its node last enrolled (a reboot, or the new VM of an
	// update reporting in).
	Enrolled time.Time `json:"enrolled,omitempty"`
	// Built: the manager version whose image its VM was last started from.
	Built string `json:"built,omitempty"`
	// Rebuild: its settings changed after it was deployed (an address typed
	// on its console): the image is built again with them when it is idle.
	Rebuild bool `json:"rebuild,omitempty"`
	// updateAfter: an automatic update put off (collectorgate.go) is not
	// tried again before this.
	updateAfter time.Time
	// Update: the collector VM is being replaced by one started from the
	// manager's current image, or that failed (collectorupdate.go).
	Update *CollectorUpdate `json:"update,omitempty"`
}

// CollectorVM is one VM read through a collector.
type CollectorVM struct {
	VM   string `json:"vm"`
	Name string `json:"name,omitempty"`
}

func (col *Collector) wants(vm string) bool {
	for _, v := range col.VMs {
		if v.VM == vm {
			return true
		}
	}
	return false
}

func (col *Collector) deploying() bool {
	switch col.State {
	case "uploading", "creating", "starting":
		return true
	}
	return false
}

// restoreCollectors runs at start-up: a deployment or removal that was cut
// short by the restart cannot continue (it needs the password).
func (m *Manager) restoreCollectors() {
	for _, c := range m.Conns {
		col := c.Collector
		if col == nil {
			continue
		}
		if c.Kind == "hyperv" {
			if col.State == "removing" {
				col.State = "ready" // asked again from the console if still wanted
				if n := m.Nodes[col.NodeID]; n != nil {
					n.Removal = nil // and is told again then
				}
			}
			continue
		}
		if u := col.Update; u != nil && u.State == "running" {
			u.State, u.Late, u.Progress = "failed", false, 0
			u.Detail = fmt.Sprintf("the manager restarted while updating the collector (step: %s); sign in to %s again, then try again", u.Step, c.Name)
			if col.VMRef == "" {
				// The old VM was deleted and the new one not created yet.
				col.State, col.Detail = "failed", u.Detail
			}
			continue
		}
		if col.deploying() || col.State == "removing" {
			what := "deploying"
			if col.State == "removing" {
				what = "removing"
			}
			col.State, col.Detail, col.Progress = "failed", fmt.Sprintf("the manager restarted while %s the collector; sign in again, then remove it and try again", what), 0
		}
	}
}

// curConn is the connection object stored under c's name now: signing in
// again replaces it. m.mu held.
func (m *Manager) curConn(c *Connection) *Connection {
	if cur := m.Conns[c.Name]; cur != nil {
		return cur
	}
	return c
}

// collectorStatus reads what a collector node last reported.
func collectorStatus(n *Node) collector.Status {
	var st collector.Status
	if n != nil && len(n.Status) > 0 {
		json.Unmarshal(n.Status, &st)
	}
	return st
}

// collectorOf returns the collector of a connection and its node. m.mu held.
func (m *Manager) collectorOf(c *Connection) (*Collector, *Node) {
	if c == nil || c.Collector == nil {
		return nil, nil
	}
	n := m.Nodes[c.Collector.NodeID]
	if n != nil && n.Kind != "collector" && n.Kind != "hyperv-host" {
		n = nil
	}
	return c.Collector, n
}

// collectorEnrolled binds a collector node to the connection that deployed
// it (by name) and makes sure its VMs are sent again. m.mu held.
func (m *Manager) collectorEnrolled(n *Node, code *JoinCode) {
	for _, c := range m.Conns {
		col := c.Collector
		if col == nil || col.Name != n.Name {
			continue
		}
		if col.NodeID != n.ID && (code == nil || code.Collector != col.Name) {
			// Only the node itself, or one that enrolled with a code the
			// manager made for this collector, reads its VMs (nodeidentity.go).
			m.tr.Event(trace.Warn, "enroll", fmt.Sprintf("a collector called %q enrolled without the join code of the collector of %s; it is not given that connection", n.Name, c.Name),
				trace.F{"node_id": n.ID, "connection": c.Name, "remote": n.Remote})
			continue
		}
		switch col.State {
		case "starting", "waiting", "ready", "failed":
		default:
			continue
		}
		was := col.State
		if old := m.Nodes[col.NodeID]; old != nil && old != n && old.Kind == n.Kind && old.Name == n.Name {
			// The same collector under a new identity (a remote one that
			// joined with the new join code of an update): forget the old one.
			delete(m.Nodes, old.ID)
		}
		col.NodeID, col.sent, col.Enrolled = n.ID, nil, time.Now()
		col.State, col.Late, col.Progress = "ready", false, 0
		if was != "ready" {
			col.Detail = ""
		}
		if u := col.Update; u != nil && u.State == "failed" && u.To != "" && n.Version == u.To {
			// An update that was given up on reported in after all.
			col.Update = nil
		}
		m.tr.Done("collector.enroll", fmt.Sprintf("collector %q reported in from %s and reads VMs of %s", n.Name, n.Remote, c.Name),
			trace.F{"collector": n.Name, "node_id": n.ID, "connection": c.Name, "remote": n.Remote, "ips": n.IPs, "version": n.Version, "was": was, "vms": len(col.VMs)})
	}
}

// reconcileCollector sends attach again for VMs the collector should read
// but does not report (it rebooted, or the password was entered again
// after a manager restart). m.mu held.
func (m *Manager) reconcileCollector(n *Node) {
	for _, c := range m.Conns {
		col := c.Collector
		if col == nil || col.NodeID != n.ID || col.State != "ready" || (c.password == "" && c.Kind != "hyperv") || c.needsPin() || len(col.VMs) == 0 {
			continue
		}
		have := map[string]bool{}
		for _, v := range collectorStatus(n).VMs {
			have[v.VM] = true
		}
		if col.sent == nil {
			col.sent = map[string]time.Time{}
		}
		for _, v := range col.VMs {
			if have[v.VM] || time.Since(col.sent[v.VM]) < 2*time.Minute {
				continue
			}
			col.sent[v.VM] = time.Now()
			m.enqueue(n, Command{Cmd: "attach", Attach: m.attachSpec(c, v.VM, v.Name)})
			m.tr.Event(trace.Info, "collector.attach", fmt.Sprintf("VM %s sent again to collector %q (it did not report it)", v.VM, col.Name),
				trace.F{"vm": v.VM, "connection": c.Name, "collector": col.Name})
		}
	}
}

func (m *Manager) attachSpec(c *Connection, ref, name string) *collector.Attach {
	a := m.attachOf(c, ref, name)
	a.Ran = m.readerRan(c, ref)
	return a
}

func (m *Manager) attachOf(c *Connection, ref, name string) *collector.Attach {
	if c.Kind == "hyperv" {
		return &collector.Attach{Kind: "hyperv", Connection: c.Name, VM: ref, Name: name}
	}
	if c.Kind == "nutanix" {
		// The reader the manager would start (nutanixKind.agentArgs), with
		// the same address, login and certificate pin.
		return &collector.Attach{Kind: "nutanix", Connection: c.Name, URL: c.URL, Thumbprint: c.Thumbprint, User: c.User, Password: c.password, VM: ref, Name: name}
	}
	if c.Kind == "scp" {
		// The reader the manager would start (scpKind.agentArgs): the same
		// address, keys or password, certificate pin and server name.
		auth := "keys"
		if c.Auth == "password" {
			auth = "password"
		}
		return &collector.Attach{Kind: "scp", Connection: c.Name, URL: c.URL, Thumbprint: c.Thumbprint, ServerName: c.ServerName, Auth: auth,
			User: c.User, Password: c.password, VM: ref, Name: name, EnableCBT: !m.Options.NoChangeTracking}
	}
	return &collector.Attach{Connection: c.Name, URL: c.URL, Thumbprint: c.Thumbprint, User: c.User, Password: c.password, VM: ref, Name: name,
		EnableCBT: !m.Options.NoChangeTracking, SkipUnused: !m.Options.NoChangeTracking && m.Options.SkipUnused}
}

// attachViaCollector decides whether a VM is read through the connection's
// collector. It returns handled=false when the manager reads it itself.
func (m *Manager) attachViaCollector(c *Connection, ref, name string) (handled bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	col, n := m.collectorOf(c)
	if col != nil && col.Update != nil && col.Update.State == "running" {
		return true, fmt.Errorf("the collector %s is being updated; add the VM again when it reports in (a few minutes)", col.Name)
	}
	if col == nil || col.State != "ready" {
		return false, nil
	}
	if n == nil || !n.online() {
		if c.Kind == "hyperv" {
			return true, errors.New(hostSilentText(col.Name))
		}
		if col.wants(ref) {
			return true, fmt.Errorf("VM %s is read through the collector %s %s, which is not reporting in: check that its VM is on; its console in %s shows the network state", ref, col.Name, siteWhere(c.Kind), siteConsole(c.Kind))
		}
		return false, nil // as without a collector
	}
	if col.wants(ref) {
		for _, v := range collectorStatus(n).VMs {
			if v.VM == ref && v.Running {
				return true, errAlreadyAdded
			}
		}
	} else {
		col.VMs = append(col.VMs, CollectorVM{VM: ref, Name: name})
	}
	if col.sent == nil {
		col.sent = map[string]time.Time{}
	}
	col.sent[ref] = time.Now()
	m.enqueue(n, Command{Cmd: "attach", Attach: m.attachSpec(c, ref, name)})
	where := fmt.Sprintf("collector %q %s", col.Name, siteWhere(c.Kind))
	if c.Kind == "hyperv" {
		where = fmt.Sprintf("the hcimig host agent on Hyper-V host %q", col.Name)
	}
	m.tr.Done("collector.attach", fmt.Sprintf("VM %s handed to %s", ref, where),
		trace.F{"vm": ref, "name": name, "connection": c.Name, "collector": col.Name, "node_id": n.ID})
	m.save()
	return true, nil
}

// collectorView is the connection's collector for the console. m.mu held.
func (m *Manager) collectorView(c *Connection) (map[string]interface{}, []map[string]interface{}) {
	col, n := m.collectorOf(c)
	if col == nil {
		return nil, nil
	}
	v := map[string]interface{}{"name": col.Name, "state": col.State, "detail": col.Detail, "progress": col.Progress, "late": col.Late,
		"vm_ref": col.VMRef, "place": col.Place, "datastore": col.Datastore, "network": col.Network, "iso": col.ISO,
		"online": n != nil && n.online(), "node_id": col.NodeID, "vms": len(col.VMs), "started": col.Started}
	if n != nil {
		v["ips"], v["last_seen"], v["version"] = n.IPs, n.LastSeen, n.Version
	}
	v["manager_version"] = m.cfg.Version
	// Where it runs, as it was put there: the address it was given (none:
	// it asks DHCP), and whether it is at another site.
	if col.IP != "" {
		v["address"] = map[string]string{"ip": col.IP, "gw": col.GW, "dns": col.DNS}
	}
	if col.Remote {
		v["remote"] = true
	}
	if col.State == "removing" {
		// Where the removal is: stopping-readers | deleting-vm.
		step := col.Step
		if step == "" {
			step = "stopping-readers"
		}
		v["step"] = step
	}
	if col.Pending != nil {
		v["pending"] = col.Pending
	}
	if u := m.updateView(c, col, n); u != nil {
		v["update"] = u
	}
	st := map[string]collector.VMStatus{}
	if n != nil {
		for _, s := range collectorStatus(n).VMs {
			st[s.VM] = s
		}
	}
	var src []map[string]interface{}
	for _, w := range col.VMs {
		s := st[w.VM]
		src = append(src, map[string]interface{}{"vm": w.VM, "name": w.Name, "running": s.Running && n != nil && n.online(), "error": s.Error,
			"last_error": s.LastError, "restarts": s.Restarts, "via": col.Name, "added": true})
	}
	return v, src
}

// ---------------------------------------------------------------------------
// Where a collector can go

func placesJSON(ps []vmware.Place) map[string]interface{} {
	out := []map[string]interface{}{}
	best, bestFree := "", int64(-1)
	for _, p := range ps {
		dss := []map[string]interface{}{}
		for _, d := range p.Datastores {
			dss = append(dss, map[string]interface{}{"name": d.Name, "type": d.Type, "free_bytes": d.FreeBytes})
			if d.FreeBytes > bestFree {
				best, bestFree = p.Name, d.FreeBytes
			}
		}
		nets := []map[string]interface{}{}
		defNet, most := "", -1
		for _, n := range p.Networks {
			nets = append(nets, map[string]interface{}{"name": n.Name, "distributed": n.Distributed, "vms": n.VMs})
			if n.VMs > most {
				defNet, most = n.Name, n.VMs
			}
		}
		defDS := ""
		if len(p.Datastores) > 0 {
			defDS = p.Datastores[0].Name // largest free space first
		}
		out = append(out, map[string]interface{}{"name": p.Name, "datacenter": p.Datacenter, "cluster": p.Cluster, "datastores": dss, "networks": nets,
			"default_datastore": defDS, "default_network": defNet, "default_cpus": collectorCPUs(p)})
	}
	return map[string]interface{}{"places": out, "default_place": best}
}

// collectorCPUs is what a collector gets unless somebody says otherwise. All
// copies of its site are hashed, compressed and encrypted there: its CPUs
// are what limits them first.
func collectorCPUs(p vmware.Place) int {
	if p.HostCPUs > 0 && p.HostCPUs < 4 {
		return p.HostCPUs
	}
	return 4
}

func findPlace(ps []vmware.Place, name string) (vmware.Place, bool) {
	for _, p := range ps {
		if p.Name == name {
			return p, true
		}
	}
	return vmware.Place{}, false
}

// CollectorReq is the body of POST /api/connections/<name>/collector. Empty
// place, datastore, network or cpus take the recommended default.
type CollectorReq struct {
	Place     string `json:"place"`
	Datastore string `json:"datastore"`
	Network   string `json:"network"`
	IP        string `json:"ip"`
	GW        string `json:"gw"`
	DNS       string `json:"dns"`
	CPUs      int    `json:"cpus"`
	// MemoryMB: 0: 4096. Every VM that is read keeps some of it (room.go in
	// internal/collector).
	MemoryMB int `json:"memory_mb"`
	// Remote: the collector is at another site (public address + join code).
	Remote bool `json:"remote"`
}

// deployCollector checks the request and starts the deployment in the
// background; its progress is the connection's collector state.
func (m *Manager) deployCollector(c *Connection, in CollectorReq) (*Collector, error) {
	if !collectorKind(c.Kind) {
		return nil, errors.New("a collector is for vCenter, ESXi, Nutanix AHV or Sangfor SCP connections")
	}
	if in.CPUs < 0 || in.CPUs > 32 {
		return nil, errors.New("cpus: 1 to 32 for a collector")
	}
	if in.MemoryMB != 0 && (in.MemoryMB < 2048 || in.MemoryMB > 262144 || in.MemoryMB%4 != 0) {
		return nil, errors.New("memory_mb: 2048 to 262144 for a collector, in steps of 4")
	}
	m.mu.Lock()
	if old := c.Collector; old != nil {
		if old.State != "failed" || old.VMRef != "" {
			wasFailed, oldName := old.State == "failed", old.Name // read under the lock: its deployment may still write them
			m.mu.Unlock()
			if wasFailed {
				return nil, fmt.Errorf("remove the collector %s that failed first (its VM exists in %s)", oldName, siteConsole(c.Kind))
			}
			return nil, fmt.Errorf("this connection already has the collector %s", oldName)
		}
	}
	m.mu.Unlock()
	cl, err := m.openSite(c)
	if err != nil {
		return nil, err
	}
	ps, err := cl.places()
	if err != nil {
		cl.close()
		return nil, err
	}
	pj := placesJSON(ps)
	if in.Place == "" {
		in.Place, _ = pj["default_place"].(string)
	}
	p, ok := findPlace(ps, in.Place)
	if !ok {
		cl.close()
		if c.Kind == "nutanix" {
			return nil, fmt.Errorf("this connection is the cluster %q, not %q", pj["default_place"], in.Place)
		}
		if c.Kind == "scp" {
			return nil, fmt.Errorf("SCP has no HCI resource pool named %q", in.Place)
		}
		return nil, fmt.Errorf("no host or cluster named %q", in.Place)
	}
	for _, x := range pj["places"].([]map[string]interface{}) {
		if x["name"] == p.Name {
			if in.Datastore == "" {
				in.Datastore, _ = x["default_datastore"].(string)
			}
			if in.Network == "" {
				in.Network, _ = x["default_network"].(string)
			}
		}
	}
	dsOK, netOK := false, false
	for _, d := range p.Datastores {
		dsOK = dsOK || d.Name == in.Datastore
	}
	for _, n := range p.Networks {
		netOK = netOK || n.Name == in.Network
	}
	if !dsOK || !netOK {
		cl.close()
		if c.Kind == "nutanix" {
			return nil, fmt.Errorf("the cluster %s has no storage container %q or no network %q", p.Name, in.Datastore, in.Network)
		}
		if c.Kind == "scp" {
			return nil, fmt.Errorf("resource pool %s has no datastore %q or the admin project has no network %q there", p.Name, in.Datastore, in.Network)
		}
		return nil, fmt.Errorf("%s has no datastore %q or no network %q", p.Name, in.Datastore, in.Network)
	}
	if in.CPUs == 0 {
		in.CPUs = collectorCPUs(p)
	}
	if in.MemoryMB == 0 {
		in.MemoryMB = 4096
	}
	in.IP, in.GW, in.DNS = strings.TrimSpace(in.IP), strings.TrimSpace(in.GW), strings.TrimSpace(in.DNS)
	if in.IP != "" && !strings.Contains(in.IP, "/") {
		in.IP += "/24"
	}
	name := "hcimig-collector-" + proto.NewToken()[:4]
	col := &Collector{Name: name, Place: p.Name, Datastore: in.Datastore, Network: in.Network, CPUs: in.CPUs, MemoryMB: in.MemoryMB,
		IP: in.IP, GW: in.GW, DNS: in.DNS, State: "uploading", Started: time.Now(), Remote: in.Remote, Built: m.cfg.Version}
	col.ISO = cl.isoName(col, nil, "")
	m.mu.Lock()
	if c.Collector != nil && c.Collector.State != "failed" {
		m.mu.Unlock()
		cl.close()
		return nil, errors.New("a collector is already being deployed for this connection")
	}
	{
		// One code for the deployment, for this collector only; it may rejoin
		// with it after a restart (it runs from RAM) until it is removed.
		// The enrollment secret cannot make a collector (nodeidentity.go).
		code, jc, err := m.collectorCodeLocked(name, in.Remote)
		if err != nil {
			m.mu.Unlock()
			cl.close()
			return nil, err
		}
		col.JoinCode, col.joinCode = jc.ID, code
	}
	if old := c.Collector; old != nil {
		// A failed one without a VM is replaced: its VMs are kept.
		col.VMs = old.VMs
	}
	c.Collector = col
	m.save()
	m.mu.Unlock()
	m.tr.Event(trace.Info, "collector.upload", fmt.Sprintf("deploying collector %s on %s (%s, %s, network %s, %d CPU, %d MB)", name, c.Name, p.Name, in.Datastore, in.Network, in.CPUs, in.MemoryMB),
		trace.F{"collector": name, "connection": c.Name, "place": p.Name, "datastore": in.Datastore, "network": in.Network, "cpus": in.CPUs, "memory_mb": in.MemoryMB, "ip": in.IP, "gw": in.GW})
	go m.runDeploy(c, col, cl)
	return col, nil
}

type progressReader struct {
	r     io.Reader
	done  int64
	size  int64
	last  int
	every func(pct int)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if p.size > 0 {
		if pct := int(p.done * 100 / p.size); pct != p.last {
			p.last = pct
			p.every(pct)
		}
	}
	return n, err
}

func (m *Manager) runDeploy(c *Connection, col *Collector, cl collectorSite) {
	defer cl.close()
	f := trace.F{"collector": col.Name, "connection": c.Name, "place": col.Place, "datastore": col.Datastore, "network": col.Network, "platform": cl.console()}
	set := func(state string) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		if col.State == "ready" || col.State == "removing" || m.curConn(c).Collector != col {
			return false
		}
		col.State, col.Progress = state, 0
		m.save()
		return true
	}
	failed := func(err error) {
		m.mu.Lock()
		if m.curConn(c).Collector == col && col.State != "ready" {
			col.State, col.Detail, col.Progress = "failed", err.Error(), 0
			m.save()
		}
		m.mu.Unlock()
		m.nudge()
	}

	sp := m.tr.Step("collector.upload", f)
	extra := map[string]string{"mode": "collector", "name": col.Name, "ip": col.IP, "gw": col.GW, "dns": col.DNS}
	m.mu.Lock()
	extra["enroll"] = col.joinCode
	col.joinCode = ""
	if col.Remote {
		extra["manager"] = m.publicURL()
		sp.Set("remote", true)
	}
	m.mu.Unlock()
	sp.Set("join_code_id", col.JoinCode)
	iso, err := m.SiteISO(extra)
	if err != nil {
		failed(sp.End(fmt.Errorf("preparing the collector ISO: %v", err)))
		return
	}
	sp.Set("bytes", len(iso))
	sp.Set("path", cl.isoShown(col, col.ISO))
	every := func(pct int) {
		m.mu.Lock()
		col.Progress = pct
		m.mu.Unlock()
		sp.Progress(fmt.Sprintf("uploading the collector ISO: %d%%", pct), trace.F{"percent": pct}, false)
		if pct%5 == 0 {
			m.nudge()
		}
	}
	if err := sp.End(cl.upload(col, col.ISO, iso, every)); err != nil {
		failed(err)
		return
	}

	if !set("creating") {
		return
	}
	m.nudge()
	sp = m.tr.Step("collector.create", f)
	ref, err := cl.create(col, col.ISO)
	sp.Set("vm_ref", ref)
	if err := sp.End(err); err != nil {
		// Its ISO is of no use without the VM: a new try uploads its own.
		m.removeCollectorISO(cl, nil, col, c.Kind)
		failed(err)
		return
	}
	m.mu.Lock()
	col.VMRef = ref
	m.save()
	m.mu.Unlock()

	if !set("starting") {
		return
	}
	m.nudge()
	sp = m.tr.Step("collector.power-on", trace.F{"collector": col.Name, "vm_ref": ref})
	if err := sp.End(cl.powerOn(ref)); err != nil {
		failed(err)
		return
	}
	if !set("waiting") {
		return // it already reported in
	}
	m.nudge()
	m.mu.Lock()
	wait := m.collectorWait
	m.mu.Unlock()
	deadline := time.Now().Add(wait)
	for {
		time.Sleep(200 * time.Millisecond)
		m.mu.Lock()
		if col.State != "waiting" || m.curConn(c).Collector != col {
			m.mu.Unlock()
			return
		}
		if time.Now().After(deadline) {
			col.Late = true
			col.Detail = fmt.Sprintf("The collector VM %s was started %s ago and has not reported in. Open its console in %s: "+
				"it shows the network state, and you can set its IP address there (key 2) or the manager's address (key 3).", col.Name, roundMin(m.collectorWait), siteConsole(c.Kind))
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Warn, "collector.enroll", col.Detail, trace.F{"collector": col.Name, "connection": c.Name, "vm_ref": ref})
			m.nudge()
			return // it is still bound when it reports in later
		}
		m.mu.Unlock()
	}
}

// removeCollector stops every reader on the collector, deletes its VM and
// forgets the node. It runs in the background (state "removing").
func (m *Manager) removeCollector(c *Connection) error {
	_, err := m.removeCollectorAsk(c, false, false)
	return err
}

// removeCollectorAsk: force goes ahead over running copies; wait keeps the
// removal pending until they end (collectorask.go).
func (m *Manager) removeCollectorAsk(c *Connection, force, wait bool) (pending bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	col, n := m.collectorOf(c)
	if col == nil || !collectorKind(c.Kind) {
		return false, errors.New("this connection has no collector")
	}
	if col.deploying() || col.State == "removing" {
		return false, fmt.Errorf("the collector is %s; wait until that is finished", col.State)
	}
	if col.Update != nil && col.Update.State == "running" {
		return false, errors.New("the collector is being updated; wait until that is finished")
	}
	if col.VMRef != "" && c.password == "" {
		return false, errors.New(noPasswordText)
	}
	if pending, err := m.askCollector(c, col, "remove", force, wait); pending || err != nil {
		return pending, err
	}
	col.State, col.Step, col.Detail, col.Late = "removing", "stopping-readers", "", false
	m.save()
	go m.runRemove(c, col, n)
	return false, nil
}

func (m *Manager) runRemove(c *Connection, col *Collector, n *Node) {
	sp := m.tr.Step("collector.detach", trace.F{"collector": col.Name, "connection": c.Name, "vms": len(col.VMs)})
	m.mu.Lock()
	online := n != nil && n.online()
	if online {
		m.enqueue(n, Command{Cmd: "detach", Connection: c.Name})
	}
	col.VMs = nil
	m.save()
	m.mu.Unlock()
	stopped := !online
	// Its readers have stopped when a status it reported after it took the
	// detach says nothing runs: a status from before (even one saying
	// nothing runs, as a reader may just be starting) proves nothing.
	for deadline := time.Now().Add(m.detachWait); online && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		m.mu.Lock()
		running := 0
		for _, v := range collectorStatus(n).VMs {
			if v.Running {
				running++
			}
		}
		on := n.online()
		told := !n.ordered("detach") && n.statusSeq > n.takenSeq
		m.mu.Unlock()
		if told && running == 0 || !on {
			stopped = true
			break
		}
	}
	switch {
	case !online:
		sp.Skip("the collector is not reporting in: its readers stop when its VM is powered off")
	case !stopped:
		sp.Event(trace.Warn, "readers did not stop in time; the VM is powered off anyway", nil)
		sp.End(nil)
	default:
		sp.EndMsg(nil, "every reader on the collector stopped")
	}
	m.mu.Lock()
	cur := m.curConn(c)
	col.Step = "deleting-vm"
	m.save()
	m.mu.Unlock()
	m.nudge()
	var cl collectorSite
	var connErr error
	if col.VMRef != "" || (col.ISO != "" && cur.password != "") {
		var err error
		cl, err = m.openSite(cur)
		connErr = err
		if err != nil && col.VMRef != "" {
			m.tr.Step("collector.remove", trace.F{"collector": col.Name, "vm_ref": col.VMRef}).End(err)
			m.mu.Lock()
			col.State, col.Step, col.Detail = "failed", "", "could not delete the collector VM: "+err.Error()
			m.save()
			m.mu.Unlock()
			m.nudge()
			return
		}
	}
	if cl != nil {
		defer cl.close()
	}
	if col.VMRef != "" {
		rs := m.tr.Step("collector.remove", trace.F{"collector": col.Name, "vm_ref": col.VMRef})
		if err := rs.End(cl.removeVM(col.VMRef)); err != nil {
			m.mu.Lock()
			col.State, col.Step, col.Detail = "failed", "", "could not delete the collector VM: "+err.Error()
			m.save()
			m.mu.Unlock()
			m.nudge()
			return
		}
	}
	isoNote := m.removeCollectorISO(cl, connErr, col, c.Kind)
	m.mu.Lock()
	if n != nil && m.Nodes[n.ID] == n {
		delete(m.Nodes, n.ID)
	}
	if cur := m.curConn(c); cur.Collector == col {
		cur.Collector = nil
	}
	if jc := m.Codes[col.JoinCode]; jc != nil && !jc.Revoked {
		jc.Revoked = true
		m.tr.Event(trace.Info, "wan.code", "join code "+jc.ID+" of the removed collector "+col.Name+" revoked", trace.F{"code_id": jc.ID})
	}
	m.save()
	m.mu.Unlock()
	m.tr.Event(trace.Info, "collector.remove", fmt.Sprintf("collector %s removed; %s", col.Name, isoNote),
		trace.F{"collector": col.Name, "connection": c.Name})
	m.nudge()
}

// removeCollectorISO deletes the ISO the manager uploaded for this collector
// (exactly that file) and then the hcimig folder on the datastore when
// nothing else is in it; on Prism, the collector's ISO image. A failure is
// a warning: the collector is gone either way. It returns what happened,
// for the closing event.
func (m *Manager) removeCollectorISO(cl collectorSite, connErr error, col *Collector, kind string) string {
	if col.ISO == "" {
		return "it had no ISO file on the datastore"
	}
	con := siteConsole(kind)
	path := "[" + col.Datastore + "] " + col.ISO
	if cl != nil {
		path = cl.isoShown(col, col.ISO)
	} else if kind == "nutanix" {
		path = (&nutanixSite{}).isoShown(col, col.ISO)
	} else if kind == "scp" {
		path = (&scpSite{}).isoShown(col, col.ISO)
	}
	sp := m.tr.Step("cleanup.collector-iso", trace.F{"collector": col.Name, "datastore": col.Datastore, "path": path})
	if cl == nil {
		if connErr != nil {
			sp.Skip("cannot sign in to " + con + " (" + connErr.Error() + "): the ISO is left on the datastore; delete " + path + " in " + con)
			return "its ISO " + path + " is left on the datastore (" + con + " could not be reached)"
		}
		sp.Skip("the " + con + " password is not known (manager restarted): the ISO is left on the datastore; delete " + path + " in " + con)
		return "its ISO " + path + " is left on the datastore (sign in again to have it deleted)"
	}
	res, err := cl.deleteISO(col, col.ISO)
	sp.Set("iso", res.ISO)
	sp.Set("folder", res.Folder)
	sp.Set("folder_files", res.FolderFiles)
	if err != nil {
		sp.Event(trace.Warn, "the collector's ISO could not be deleted: "+err.Error()+"; delete "+path+" in "+con, nil)
		sp.EndMsg(nil, "ISO left on the datastore")
		return "its ISO " + path + " could not be deleted: " + err.Error()
	}
	msg := "ISO " + path + " deleted"
	if res.ISO == "not-found" {
		msg = "ISO " + path + " was already gone"
	}
	switch res.Folder {
	case "removed":
		msg += "; the empty folder hcimig removed"
	case "kept":
		msg += fmt.Sprintf("; the folder hcimig is kept (%d other file(s) in it)", res.FolderFiles)
	}
	sp.EndMsg(nil, msg)
	return msg
}

// hCollector: POST deploys, DELETE removes, GET shows; POST .../update
// replaces it with one from the manager's current image.
func (m *Manager) hCollector(w http.ResponseWriter, r *http.Request, c *Connection) {
	if strings.HasSuffix(r.URL.Path, "/collector/update") {
		m.hCollectorUpdate(w, r, c)
		return
	}
	switch r.Method {
	case http.MethodPost:
		var in CollectorReq
		if r.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil && err != io.EOF {
				fail(w, 400, err)
				return
			}
		}
		m.mu.Lock()
		rep := c.Check
		m.mu.Unlock()
		if err := gate(rep, compat.NeedCollector); err != nil {
			fail(w, 400, err)
			return
		}
		col, err := m.deployCollector(c, in)
		if err == errWANOff {
			writeJSON(w, 400, map[string]string{"error": err.Error(), "code": "wan_off"})
			return
		}
		if err != nil {
			fail(w, 400, err)
			return
		}
		out := map[string]interface{}{"name": col.Name, "place": col.Place, "datastore": col.Datastore, "network": col.Network, "cpus": col.CPUs, "memory_mb": col.MemoryMB, "remote": col.Remote}
		m.mu.Lock()
		if jc := m.Codes[col.JoinCode]; jc != nil {
			out["join_expires"] = jc.Expires
		}
		m.mu.Unlock()
		writeJSON(w, 200, out)
	case http.MethodDelete:
		q := r.URL.Query()
		pending, err := m.removeCollectorAsk(c, q.Get("force") == "1", q.Get("wait") == "1")
		if collectorRefused(w, err) {
			return
		}
		m.audit(r, "collector.remove", c.Name, trace.F{"force": q.Get("force") == "1", "wait": q.Get("wait") == "1", "pending": pending})
		writeJSON(w, 200, map[string]bool{"ok": true, "pending": pending})
	case http.MethodGet:
		m.mu.Lock()
		v, src := m.collectorView(c)
		var out json.RawMessage
		if v != nil {
			v["sources"] = src
			out = lockedJSON(v)
		}
		m.mu.Unlock()
		if v == nil {
			fail(w, 404, errors.New("this connection has no collector"))
			return
		}
		writeJSON(w, 200, out)
	default:
		wrongMethod(w, "GET, POST or DELETE")
	}
}
