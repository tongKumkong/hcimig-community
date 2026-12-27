package manager

// What differs between the kinds of platform connection that VMs are picked
// from (vsphere, hyperv, nutanix). The HTTP handlers, the console and the
// persistence are shared; each kind only says how to sign in, how to list
// its VMs and how to start a reader for one VM.

import (
	"errors"
	"fmt"
	"hcimig/internal/nutanix"
	"net/http"
	"strings"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/compat"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// connKind is one kind of source connection.
type connKind interface {
	// signIn proves the login of c works and returns what the platform
	// says it is ("VMware vCenter Server 7.0.3 ...").
	signIn(m *Manager, c *Connection) (about string, err error)
	// listVMs returns the VMs to pick from and extra top-level fields.
	listVMs(m *Manager, c *Connection) ([]vmRow, map[string]interface{}, error)
	// agentArgs is the command line of a reader started by the manager
	// itself (after "hcimig"), and what goes to its standard input (the
	// login, never on the command line). Kinds read only through their own
	// node (hyperv) return an error.
	agentArgs(m *Manager, c *Connection, ref, name string) (args []string, stdin string, err error)
	// check tries, read-only, every call hcimig will need from this
	// connection (deep: also the writes, on a test object it removes) and
	// returns the report (check.go). It never fails: what went wrong is in
	// the report.
	check(m *Manager, c *Connection, deep bool, o checkOpts) *compat.Report
}

// connKinds is every kind that can be added in the console.
var connKinds = map[string]connKind{
	"vsphere": vsphereKind{},
	"hyperv":  hypervKind{},
	"nutanix": nutanixKind{},
	"hci":     hciKind{}, // a destination platform: no VMs to pick
	"scp":     scpKind{}, // a cloud platform over HCI clusters: where VMs go (scpconn.go)
}

// errNotInBuild answers 501: the kind exists but this build cannot use it.
var errNotInBuild = errors.New("not available in this build of hcimig yet")

// ---------------------------------------------------------------------------
// vSphere

type vsphereKind struct{}

func (vsphereKind) signIn(m *Manager, c *Connection) (string, error) {
	cl, err := m.vsphere(c)
	if err != nil {
		return "", err
	}
	defer cl.Close()
	return cl.About().FullName, nil
}

// managedNote: the line of a VM that another product made and looks after. That
// product may be a broker of virtual desktops, which throws them away and makes
// new ones, or one that only runs ordinary VMs for its users.
func managedNote(key string) string {
	return "made and managed by another product (" + key + "), which can change it, or delete it and make a new one, also while it is copied. Desktops of a pool: leave them, move their golden image and build the pool new. Others: ask who runs that product first"
}

func (vsphereKind) listVMs(m *Manager, c *Connection) ([]vmRow, map[string]interface{}, error) {
	cl, err := m.vsphere(c)
	if err != nil {
		return nil, nil, err
	}
	defer cl.Close()
	vms, err := cl.ListVMs()
	if err != nil {
		return nil, nil, err
	}
	cl.ReadCarries(vms)
	out := []vmRow{}
	server := cl.About().InstanceUUID
	for _, v := range vms {
		if v.Template {
			continue
		}
		var notes []string
		if len(v.Filters) > 0 {
			notes = []string{"its disks run through an I/O filter of another product (" + strings.Join(v.Filters, ", ") + "): a snapshot can stop such a VM. Its pre-check says what to do first"}
		}
		if v.ManagedBy != "" {
			notes = append(notes, managedNote(v.ManagedBy))
		}
		out = append(out, vmRow{Ref: v.Ref, Name: v.Name, Power: v.PowerState, Guest: v.GuestFullName, Notes: notes, ManagedBy: v.ManagedBy,
			CPUs: v.CPUs, MemoryMB: v.MemoryMB, DiskBytes: v.DiskBytes, Disks: v.Disks, Snapshots: v.HasSnapshots,
			UUID: v.InstanceUUID, BIOSUUID: v.UUID,
			Origin: &Origin{Datacenter: v.Datacenter, Cluster: v.Cluster, Host: v.Host, Folder: v.Folder, Networks: v.Networks, Carries: v.Carries, Datastores: v.Datastores,
				ServerID: server, VMUUID: v.InstanceUUID, BIOSUUID: v.UUID, Notes: v.Notes, Attrs: v.Attrs, Tags: vmware.TagStrings(v.Tags)}})
	}
	// How the reading of the tags went, for the listing's answer; nothing
	// on a standalone host (it has no tags).
	var extra map[string]interface{}
	if n := cl.TagsNote(); n != "" {
		extra = map[string]interface{}{"tags": n}
	}
	return out, extra, nil
}

func (vsphereKind) agentArgs(m *Manager, c *Connection, ref, name string) ([]string, string, error) {
	args := []string{"agent", "--vsphere", c.URL, "--vm", ref, "--vsphere-cred-stdin", "--manager", m.localURL()}
	if c.Thumbprint != "" {
		args = append(args, "--vsphere-thumbprint", c.Thumbprint)
	}
	if name != "" {
		args = append(args, "--name", name)
	}
	if !m.Options.NoChangeTracking {
		args = append(args, "--enable-cbt")
		if m.Options.SkipUnused {
			args = append(args, "--skip-unused")
		}
	}
	// A floor from Settings, for the pre-check line a machine gets when it
	// is added: a reader has no order yet then (every copy gets the floor
	// again with its order, spacefloor.go).
	if m.Options.SourceFreePct > 0 {
		args = append(args, "--source-free-pct", fmt.Sprint(m.Options.SourceFreePct))
	}
	if m.Options.SourceFreeGiB > 0 {
		args = append(args, "--source-free-gib", fmt.Sprint(m.Options.SourceFreeGiB))
	}
	return args, c.User + "\n" + c.password + "\n", nil
}

// ---------------------------------------------------------------------------
// Hyper-V: the connection is made by the host agent when it enrolls (no
// login); its VMs are read by readers that the host agent starts.

type hypervKind struct{}

// hostSilentFix: what to look at when a Hyper-V host's agent does not report
// in. The command is for a host that has lost it, not for one that is off.
const hostSilentFix = "check that the host is on and that the task hcimig-hyperv-host runs in its Task Scheduler. If the task is missing, run the command of Add a machine > Hyper-V VM there again"

func hostSilentText(name string) string {
	return "the host agent on " + name + " is not reporting in: " + hostSilentFix
}

func (hypervKind) signIn(*Manager, *Connection) (string, error) {
	return "", errors.New("a Hyper-V host is added by running the command from Add a machine > Hyper-V VM on it")
}

func (hypervKind) agentArgs(*Manager, *Connection, string, string) ([]string, string, error) {
	return nil, "", errors.New("VMs of a Hyper-V host are read by the hcimig host agent on that host")
}

// listVMs answers from the list the host last reported. A list older than
// 30 s is refreshed first (the host is asked and given up to 10 s).
func (hypervKind) listVMs(m *Manager, c *Connection) ([]vmRow, map[string]interface{}, error) {
	m.mu.Lock()
	col, n := m.collectorOf(c)
	if col == nil || n == nil {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("the Hyper-V host %s has not reported in", c.Name)
	}
	if !n.online() {
		m.mu.Unlock()
		return nil, nil, errors.New(hostSilentText(c.Name))
	}
	h := collectorStatus(n).Host
	stale := h == nil || time.Since(h.ListedAt) > 30*time.Second
	if stale {
		m.enqueue(n, Command{Cmd: "list-vms"})
	}
	m.mu.Unlock()
	for deadline := time.Now().Add(m.hostListWait); stale && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		m.mu.Lock()
		h2 := collectorStatus(n).Host
		m.mu.Unlock()
		if h2 != nil && (h == nil || h2.ListedAt.After(h.ListedAt)) {
			h, stale = h2, false
		}
	}
	if h == nil {
		return nil, nil, fmt.Errorf("the Hyper-V host %s has not sent its VM list yet; try again in a moment", c.Name)
	}
	m.mu.Lock()
	most := c.MemMost
	m.mu.Unlock()
	return hostRows(c.Name, h, most), map[string]interface{}{"listed_at": h.ListedAt, "list_error": h.ListError}, nil
}

// hostRows: the VMs of the Hyper-V host of connection conn as it sent them. most: the
// most memory that each was seen with.
func hostRows(conn string, h *collector.HostInfo, most map[string]int64) []vmRow {
	out := []vmRow{}
	for _, v := range h.VMs {
		power := v.State
		switch strings.ToLower(v.State) {
		case "running":
			power = "poweredOn"
		case "off":
			power = "poweredOff"
		}
		o := &Origin{Host: h.Name, Networks: v.Networks, Carries: v.Carries}
		if o.Host == "" {
			o.Host = strings.TrimSuffix(conn, " (Hyper-V)")
		}
		row := vmRow{Ref: v.ID, Name: v.Name, Power: power, Guest: v.System, CPUs: v.CPUs, MemoryMB: v.MemoryMB, DiskBytes: v.DiskBytes, Disks: v.Disks, Snapshots: v.Checkpoints > 0, Notes: v.Notes,
			Origin: o}
		if v.System == "" {
			row.Guest, row.NoSystem = fmt.Sprintf("Generation %d", v.Generation), true
		}
		if v.Dynamic != nil {
			row.Dynamic = v.Dynamic.With(most[strings.ToLower(v.ID)])
			row.MemoryMB = row.Dynamic.Need()
			if row.Dynamic.Unknown() {
				row.Notes = append(append([]string{}, v.Notes...), memoryUnseen(row.Dynamic))
			}
		}
		out = append(out, row)
	}
	return out
}

// hypervConnName: the name of the Hyper-V connection of the host called
// host (a connection of another kind may have that name already). m.mu
// held.
func (m *Manager) hypervConnName(host string) string {
	if c := m.Conns[host]; c != nil && c.Kind != "hyperv" {
		return host + " (Hyper-V)"
	}
	return host
}

// hypervScopeAdmits: a Hyper-V host join code made for an account (Add a
// machine, opened by that account) binds only a Hyper-V connection that
// is in that account's scope: one granted to it or one it added. A host
// whose connection does not exist yet is admitted; its connection is then
// the account's own (hypervEnrolled). An admin's code binds any. m.mu
// held.
func (m *Manager) hypervScopeAdmits(c *JoinCode, r *RegisterReq) error {
	if c.Account == "" || r.Kind != "hyperv-host" {
		return nil
	}
	a := m.Accounts[c.Account]
	if a == nil || a.Disabled {
		return errEnrol{"code-account", "the account that made this join code no longer exists or is disabled: copy the Hyper-V host command again from Add a machine"}
	}
	if a.Role == RoleAdmin {
		return nil
	}
	name := m.hypervConnName(r.Name)
	if m.Conns[name] != nil && !m.connIn(a, name) {
		return errEnrol{"code-scope", fmt.Sprintf("the Hyper-V host %q belongs to a connection outside the scope of the account %s, whose join code this is: an administrator, or an account with that connection in its scope, gives the command for it", r.Name, a.Name)}
	}
	return nil
}

// hypervEnrolled makes (or finds) the connection of a Hyper-V host and binds
// it to the node, so the attached VMs are sent again. A connection it makes
// belongs to the account whose join code enrolled the host (Node.Account;
// "" an admin's). m.mu held.
func (m *Manager) hypervEnrolled(n *Node) {
	name := m.hypervConnName(n.Name)
	c := m.Conns[name]
	if c == nil {
		c = &Connection{Name: name, Kind: "hyperv", Account: n.Account}
	}
	fresh := c.Collector == nil
	if fresh {
		c.Collector = &Collector{Name: n.Name, Started: time.Now()}
	}
	col := c.Collector
	col.Name, col.NodeID, col.State, col.sent, col.Detail = n.Name, n.ID, "ready", nil, ""
	if fresh {
		// A host this manager does not know (any more). Migrations that
		// are not finished and were read through a host of this name get
		// their reader back: when hcimig is removed from a host the
		// manager forgets the host with its list of VMs (forgetHost), and
		// after a new install those migrations stayed without a reader
		// for ever, with nothing saying so (the lab, 2026-12-07: the
		// service removed by hand, installed again two hours later).
		for _, j := range m.Jobs {
			s := m.Nodes[j.SourceNode]
			if s == nil || s.Via != n.Name || s.VMRef == "" || j.State == "done" || col.wants(s.VMRef) {
				continue
			}
			if s.Conn != "" && s.Conn != c.Name {
				continue
			}
			col.VMs = append(col.VMs, CollectorVM{VM: s.VMRef, Name: s.Name})
			j.addLog(fmt.Sprintf("the Hyper-V host %s reported in again: the reader of this migration's VM is started on it again", n.Name))
		}
	}
	c.About = "Hyper-V"
	m.Conns[c.Name] = c
	m.tr.Done("collector.enroll", fmt.Sprintf("Hyper-V host %q reported in from %s; it reads %d VM(s)", n.Name, n.Remote, len(col.VMs)),
		trace.F{"hyperv_host": n.Name, "node_id": n.ID, "connection": c.Name, "vms": len(col.VMs)})
}

// hypervView adds what the console shows for a Hyper-V host. m.mu held.
func (m *Manager) hypervView(c *Connection, cv map[string]interface{}) {
	col, n := m.collectorOf(c)
	hv := map[string]interface{}{"name": c.Name, "online": false, "vms": 0}
	if col != nil {
		hv["name"] = col.Name
		cv["node_id"] = col.NodeID
	}
	if n != nil {
		hv["online"], hv["last_seen"], hv["ips"], hv["version"] = n.online(), n.LastSeen, n.IPs, n.Version
		if h := collectorStatus(n).Host; h != nil {
			hv["listed_at"], hv["list_error"], hv["vms"] = h.ListedAt, h.ListError, len(h.VMs)
			if h.OS != "" {
				cv["about"] = "Hyper-V on " + h.OS
			}
		}
	}
	if n != nil && n.Removal != nil && n.Removal.State == "removing" {
		cv["removing"] = true
	}
	if u := m.hostUpdateView(n); u != nil {
		hv["update"] = u
	}
	cv["online"] = hv["online"]
	cv["host"] = hv
	delete(cv, "collector")
}

// ===========================================================================
// NUTANIX PLUG-IN POINT (manager).
//
// internal/nutanix does the work; this is the glue, the same shape as
// vsphereKind. Readers are started as
// "hcimig agent --nutanix <url> --vm <uuid> --nutanix-cred-stdin"
// (cmd/hcimig/nutanix.go). The route's level is in platform.Routes,
// the versions really run in platform.TestedVersions.
// ===========================================================================

type nutanixKind struct{}

// nutanixClient signs in to Prism Element with the login the connection
// holds in memory. The fingerprint pins the certificate; a connection
// without one is not signed in to (needsPin).
func (m *Manager) nutanixClient(c *Connection) (*nutanix.Client, error) {
	if c.password == "" {
		return nil, errors.New(noPasswordText)
	}
	if err := m.signInHeld(c); err != nil {
		return nil, err
	}
	pw := c.password
	cl, err := nutanix.Connect(nutanix.Config{URL: c.URL, User: c.User, Password: pw, Thumbprint: c.Thumbprint,
		Logf: m.logf, Trace: m.tr})
	m.signInResult(c.Name, pw, err)
	return cl, err
}

func (nutanixKind) signIn(m *Manager, c *Connection) (string, error) {
	cl, err := m.nutanixClient(c)
	if err != nil {
		return "", err
	}
	defer cl.Close()
	a := cl.About()
	return strings.TrimSpace("Nutanix AHV, AOS " + a.Version + " (cluster " + a.Name + ")"), nil
}

func (nutanixKind) listVMs(m *Manager, c *Connection) ([]vmRow, map[string]interface{}, error) {
	cl, err := m.nutanixClient(c)
	if err != nil {
		return nil, nil, err
	}
	defer cl.Close()
	vms, err := cl.ListVMs()
	if err != nil {
		return nil, nil, err
	}
	out := []vmRow{}
	for _, v := range vms {
		power := "poweredOff"
		if v.PoweredOn() {
			power = "poweredOn"
		}
		guest := v.GuestOS
		if guest == "" {
			guest = v.Description
		}
		out = append(out, vmRow{Ref: v.UUID, Name: v.Name, Power: power, Guest: guest,
			CPUs: v.CPUs, MemoryMB: v.MemoryMB, DiskBytes: v.DiskBytes, Disks: v.Disks,
			Origin: &Origin{Cluster: v.Cluster, Host: v.Host, Networks: v.Networks, Carries: v.Carries, Datastores: v.Datastores, Notes: clipRunes(v.Description, notesMax)}})
	}
	return out, nil, nil
}

func (nutanixKind) agentArgs(m *Manager, c *Connection, ref, name string) ([]string, string, error) {
	args := []string{"agent", "--nutanix", c.URL, "--vm", ref, "--nutanix-cred-stdin", "--manager", m.localURL()}
	if c.Thumbprint != "" {
		args = append(args, "--nutanix-thumbprint", c.Thumbprint)
	}
	if name != "" {
		args = append(args, "--name", name)
	}
	return args, c.User + "\n" + c.password + "\n", nil
}

// failKind answers an error of a kind: 501 with code not_available when the
// build cannot use the kind.
func failKind(w http.ResponseWriter, err error) {
	if errors.Is(err, errNotInBuild) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": err.Error(), "code": "not_available"})
		return
	}
	fail(w, 400, err)
}

// platformsView is the support table for the console.
func platformsView() []platform.Route { return platform.Routes }
