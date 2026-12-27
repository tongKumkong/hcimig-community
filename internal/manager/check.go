package manager

// Connection and destination checks (internal/compat): every read-only call
// hcimig needs later is tried when a platform connection is added, when
// its password is entered again and when an HCI destination is saved, so a
// missing permission, an unsupported licence or an unreachable piece shows
// up at once instead of in the middle of a migration. The last report is
// stored with the connection or destination (no secrets), shown in the
// console and in /api/state, kept in the diagnostics bundle, and a job
// that needs what a failed check blocks is refused with that check's
// sentence. An HCI destination also gets its boot image put on its
// datastore in the background, so creating the first VM does not wait for
// the upload.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/dest"
	"hcimig/internal/dest/hci"
	"hcimig/internal/dest/scpdest"
	"hcimig/internal/inventory"
	"hcimig/internal/nutanix"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// checkOpts are the choices of one check.
type checkOpts struct {
	VM   string       // deep vSphere check: the VM to snapshot
	Dest *Destination // HCI: check this destination's settings too
	// RemoveLeftOver: a Hyper-V host first removes hcimig's checkpoints
	// that no copy holds, and the reference points with hcimig's name that
	// its record does not hold.
	RemoveLeftOver bool
}

// ImageState is the boot image of an HCI destination: put on its datastore
// in the background when the destination is saved or checked.
type ImageState struct {
	// State: preparing | ready | failed
	State     string    `json:"state"`
	Name      string    `json:"name,omitempty"`
	Datastore string    `json:"datastore,omitempty"`
	Result    string    `json:"result,omitempty"` // listed | present | uploaded | named
	Detail    string    `json:"detail,omitempty"`
	Progress  int       `json:"progress,omitempty"`
	When      time.Time `json:"when"`
}

// noPassword is the report of a connection whose password the manager
// does not hold (it keeps it in memory only).
func noPassword(kind, name string) *compat.Report {
	r := &compat.Report{Kind: kind, Target: name, When: time.Now().UTC(), Checks: []compat.Check{{ID: "signin", Title: "Sign in",
		Status: compat.Fail, Core: true, Detail: "this manager does not have the password any more (it was restarted while sign-ins are not kept, or the kept one could not be opened)",
		Blocks: "nothing can be done with this connection", Fix: "enter the password for this connection again"}}}
	r.Finish()
	return r
}

// ---------------------------------------------------------------------------
// The check of each kind (connKind.check)

func (vsphereKind) check(m *Manager, c *Connection, deep bool, o checkOpts) *compat.Report {
	if c.password == "" {
		return noPassword("vsphere", c.Name)
	}
	m.mu.Lock()
	floor := m.spaceFloor() // the free space kept on a source datastore (spacefloor.go)
	m.mu.Unlock()
	var hosts []vmware.NFCHost
	r := vmware.Probe(vmware.Config{URL: c.URL, User: c.User, Password: c.password, Thumbprint: c.Thumbprint, Logf: m.logf, Trace: m.tr},
		vmware.ProbeOptions{Target: c.Name, Deep: deep, VM: o.VM, Space: floor, NFCHosts: &hosts,
			LicenceEnds: func(l []vmware.LicenceEnd) { m.licencesRead(c.Name, l) }})
	// A collector at the site reads the VMs: it must reach the server too.
	m.mu.Lock()
	col, n := m.collectorOf(c)
	switch {
	case col == nil || col.State != "ready":
	case n == nil || !n.online():
		r.Set(compat.Check{ID: "collector-reach", Title: "The collector reaches the vSphere server", Status: compat.Warn,
			Detail: fmt.Sprintf("the collector %s is not reporting in, so it could not be asked", col.Name),
			Fix:    "check that the collector's VM is on; its console shows the network state"})
	default:
		m.enqueue(n, Command{Cmd: "check", Connection: c.Name, CheckURL: c.URL, CheckThumbprint: c.Thumbprint, CheckHosts: hosts})
		r.Set(compat.Check{ID: "collector-reach", Title: "The collector reaches the vSphere server", Status: compat.Running,
			Detail: fmt.Sprintf("asked the collector %s; its answer appears here", col.Name)})
	}
	m.mu.Unlock()
	return r
}

func (nutanixKind) check(m *Manager, c *Connection, deep bool, o checkOpts) *compat.Report {
	if c.password == "" {
		return noPassword("nutanix", c.Name)
	}
	return nutanix.Probe(nutanix.Config{URL: c.URL, User: c.User, Password: c.password, Thumbprint: c.Thumbprint,
		Logf: m.logf, Trace: m.tr}, c.Name)
}

// The host agent checks its own host when it enrolls and when asked; the
// manager asks and waits a little for the answer.
func (hypervKind) check(m *Manager, c *Connection, deep bool, o checkOpts) *compat.Report {
	start := time.Now().UTC()
	m.mu.Lock()
	col, n := m.collectorOf(c)
	if col == nil || n == nil || !n.online() {
		last := c.Check
		m.mu.Unlock()
		r := &compat.Report{Kind: "hyperv", Target: c.Name, When: start, Checks: []compat.Check{{ID: "host-agent", Title: "The hcimig host agent reports in",
			Status: compat.Fail, Core: true, Detail: "the host agent on " + c.Name + " is not reporting in",
			Blocks: "nothing can be read on this host", Fix: hostSilentFix}}}
		if last != nil {
			for _, x := range last.Checks {
				if x.ID != "host-agent" {
					r.Checks = append(r.Checks, x)
				}
			}
		}
		r.Finish()
		return r
	}
	cmd := Command{Cmd: "check"}
	if o.RemoveLeftOver {
		// The jobs that copy now: on a cluster the checkpoint of a VM on
		// this host can be read by the reader of another one.
		var copying []string
		for _, j := range m.Jobs {
			if src := m.Nodes[j.SourceNode]; src != nil && m.agentPassBusy(src) {
				copying = append(copying, j.ID)
			}
		}
		sort.Strings(copying)
		cmd.Options = map[string]string{"remove_left_over": "1", "copying": strings.Join(copying, ",")}
	}
	m.enqueue(n, cmd)
	m.mu.Unlock()
	for deadline := time.Now().Add(m.hostListWait); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		// The answer is the report the manager took in after it asked, by
		// the manager's own clock (nodeChecks): the report's own time is
		// the host's clock, which may be behind.
		m.mu.Lock()
		var fresh *compat.Report
		if cur := m.Conns[c.Name]; cur != nil && cur.Check != nil && cur.Check.Got != nil && !cur.Check.Got.Before(start) {
			r := *cur.Check
			r.Checks = append([]compat.Check(nil), cur.Check.Checks...)
			fresh = &r
		}
		m.mu.Unlock()
		if fresh != nil {
			return fresh
		}
	}
	m.mu.Lock()
	last := c.Check
	m.mu.Unlock()
	if last != nil {
		return last
	}
	r := &compat.Report{Kind: "hyperv", Target: c.Name, When: start, Checks: []compat.Check{{ID: "host-agent", Title: "The hcimig host agent reports in",
		Status: compat.Running, Detail: "asked the host agent to check its host; its answer appears here"}}}
	r.Finish()
	return r
}

// hciKind is an HCI sign-in (a destination platform): it has no VMs to
// pick; destinations name it.
type hciKind struct{}

func (hciKind) signIn(m *Manager, c *Connection) (string, error) {
	cl, err := m.hsSignIn(c, true)
	if err != nil {
		return "", err
	}
	return "Sangfor HCI " + cl.Version(), nil
}

// listVMs: the VMs that can be read as a source (hcisource.go).
func (hciKind) listVMs(m *Manager, c *Connection) ([]vmRow, map[string]interface{}, error) {
	return m.hciSourceList(c)
}

func (hciKind) agentArgs(*Manager, *Connection, string, string) ([]string, string, error) {
	return nil, "", errors.New("an HCI connection is where VMs go; it has no VMs to read")
}

func (hciKind) check(m *Manager, c *Connection, deep bool, o checkOpts) *compat.Report {
	if c.password == "" {
		return noPassword("hci", c.Name)
	}
	po := hci.ProbeOptions{URL: c.URL, User: c.User, Password: c.password, Thumbprint: c.Thumbprint, Target: c.Name, Deep: deep, Trace: m.tr,
		Nets: func(k map[string]*inventory.Carries) { m.hciNetsRead(c.Name, k) }}
	if o.Dest != nil {
		po.Target = o.Dest.Name
		po.Params = map[string]string{}
		for k, v := range o.Dest.Params {
			po.Params[k] = v
		}
	}
	return hci.Probe(po)
}

// ---------------------------------------------------------------------------
// Running checks

// checkConnection runs the check of a connection and stores its report.
func (m *Manager) checkConnection(name string, deep bool, o checkOpts) (*compat.Report, error) {
	m.mu.Lock()
	c := m.Conns[name]
	if c == nil {
		m.mu.Unlock()
		return nil, errors.New("no such connection")
	}
	k := connKinds[c.Kind]
	if k == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("a %s connection cannot be checked", c.Kind)
	}
	if c.checking {
		m.mu.Unlock()
		return nil, errors.New("a check of this connection is already running; wait for it")
	}
	c.checking = true
	unpinned := c.needsPin()
	m.mu.Unlock()
	m.nudge()
	m.tr.Event(trace.Info, "check", fmt.Sprintf("checking %s connection %s (%s)", c.Kind, name, map[bool]string{true: "deep", false: "read-only"}[deep]),
		trace.F{"connection": name, "kind": c.Kind, "deep": deep, "vm": o.VM})
	var r *compat.Report
	if unpinned {
		r = m.pinWanted(c) // its sign-in goes nowhere until a certificate is pinned
	} else {
		r = k.check(m, c, deep, o)
	}
	if r != nil && r.Verdict != compat.Ready && !unpinned {
		// A changed certificate is said as such (certpin.go).
		if retry, cerr := m.certCheck(c); cerr != nil {
			r.Checks = append([]compat.Check{{ID: "certificate", Title: "The server shows the certificate pinned when it was added", Core: true,
				Status: compat.Fail, Detail: cerr.Error(), Blocks: "nothing is sent to this server",
				Fix: "if the change is expected, an admin accepts the new certificate on the connection's card"}}, r.Checks...)
			r.Finish()
		} else if retry {
			r = k.check(m, c, deep, o)
		}
	}
	m.plainReport(r, c.URL)
	m.mu.Lock()
	c.checking = false
	if cur := m.Conns[name]; cur != nil && cur.Kind == c.Kind {
		cur.Check = r
		cur.keptInCheck()
		r = cur.Check
		cur.checking = false
		m.planRecheck(cur, r)
	}
	m.save()
	m.mu.Unlock()
	m.nudge()
	if c.Kind == "hci" || c.Kind == "scp" {
		// Destinations that use this HCI or SCP are checked with it.
		for _, d := range m.destsOf(name) {
			m.checkDestinationLater(d)
		}
	}
	return r, nil
}

// recheckAfter: how long after a check that got no answer the next one
// runs by itself; after the last entry a person has to press "Check again".
var recheckAfter = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// noAnswer: the check failed because the server could not be reached in
// time, not because of anything it said. That passes by itself (a link that
// was down, a server or collector still starting after a power loss), and a
// red "cannot be used" that nobody clears would stay until someone presses
// "Check again" (seen on the lab, 2026-12-02).
func noAnswer(r *compat.Report) bool {
	if r == nil || r.Verdict != compat.Blocked {
		return false
	}
	for _, c := range r.Checks {
		if c.Status != compat.Fail {
			continue
		}
		d := strings.ToLower(c.Detail)
		if strings.Contains(d, "no answer within") || strings.Contains(d, "timeout") || strings.Contains(d, "timed out") ||
			strings.Contains(d, "connection refused") || strings.Contains(d, "no route to host") || strings.Contains(d, "network is unreachable") {
			return true
		}
	}
	return false
}

// planRecheck sets or clears the automatic repeat of a check. m.mu held.
func (m *Manager) planRecheck(c *Connection, r *compat.Report) {
	if !noAnswer(r) {
		c.recheckAt, c.rechecks = nil, 0
		return
	}
	if c.rechecks >= len(recheckAfter) {
		c.recheckAt = nil
		return
	}
	t := time.Now().Add(recheckAfter[c.rechecks])
	c.recheckAt = &t
	c.rechecks++
	m.tr.Event(trace.Info, "check", fmt.Sprintf("the %s connection %s did not answer; it is checked again by itself at %s (try %d of %d)", c.Kind, c.Name, t.UTC().Format("15:04:05 UTC"), c.rechecks, len(recheckAfter)),
		trace.F{"connection": c.Name})
}

// recheckTick starts the checks whose time has come. m.mu held.
func (m *Manager) recheckTick() {
	now := time.Now()
	for _, c := range m.Conns {
		if c.recheckAt != nil && !c.checking && !now.Before(*c.recheckAt) {
			c.recheckAt = nil
			m.checkLater(c.Name)
		}
	}
}

// checkLater runs the normal check of a connection in the background.
func (m *Manager) checkLater(name string) {
	go func() {
		if _, err := m.checkConnection(name, false, checkOpts{}); err != nil {
			m.logf("check of %s: %v", name, err)
		}
	}()
}

// destsOf names the HCI destinations that use a connection.
func (m *Manager) destsOf(conn string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, d := range m.Dests {
		if (d.Driver == "hci" || d.Driver == "scp") && d.Params["connection"] == conn {
			out = append(out, d.Name)
		}
	}
	return out
}

// checkDestination checks an HCI destination: the HCI with exactly the
// datastore, policy and network it names, and its boot image, which is
// prepared in the background (the report has a "boot-image" check that
// runs until it is there).
func (m *Manager) checkDestination(name string, deep bool) (*compat.Report, error) {
	m.mu.Lock()
	d := m.Dests[name]
	if d == nil {
		m.mu.Unlock()
		return nil, errors.New("no such destination")
	}
	if d.Driver == "scp" {
		m.mu.Unlock()
		return m.checkSCPDestination(name, 0, deep)
	}
	if d.Driver != "hci" {
		m.mu.Unlock()
		return nil, fmt.Errorf("only HCI and SCP destinations can be checked (%s is %s)", name, d.Driver)
	}
	if d.checking {
		m.mu.Unlock()
		return nil, errors.New("a check of this destination is already running; wait for it")
	}
	d.checking = true
	dc := *d
	c := m.Conns[d.Params["connection"]]
	m.mu.Unlock()
	m.nudge()
	var r *compat.Report
	switch {
	case c == nil:
		r = &compat.Report{Kind: "hci-destination", Target: name, When: time.Now().UTC(), Checks: []compat.Check{{ID: "signin", Title: "Sign in",
			Status: compat.Fail, Core: true, Detail: fmt.Sprintf("the destination names the HCI connection %q, which does not exist", d.Params["connection"]),
			Blocks: "nothing can be created on this destination", Fix: "sign in to the HCI again in Destinations and save the destination"}}}
		r.Finish()
	case c.password == "":
		r = noPassword("hci-destination", name)
	case c.needsPin():
		r = m.pinWanted(c)
	default:
		m.tr.Event(trace.Info, "check", fmt.Sprintf("checking HCI destination %s (%s)", name, map[bool]string{true: "deep", false: "read-only"}[deep]),
			trace.F{"destination": name, "connection": c.Name, "deep": deep})
		r = hciKind{}.check(m, c, deep, checkOpts{Dest: &dc})
		m.plainReport(r, c.URL)
	}
	img := imageCheck(r, dc.Image)
	r.Set(img)
	m.mu.Lock()
	d.checking = false
	if cur := m.Dests[name]; cur != nil && sameParams(cur.Params, dc.Params) {
		cur.checking = false
		cur.Check = r
		if img.Status == compat.Running {
			cur.Image = &ImageState{State: "preparing", When: time.Now().UTC()}
		}
	}
	m.save()
	m.mu.Unlock()
	m.nudge()
	if img.Status == compat.Running {
		go m.prepareImage(name)
	}
	return r, nil
}

// scpFix: what to do about a failed line of an SCP destination's check.
var scpFix = map[string]string{
	"scp-datastore":   "change the destination's settings (Destinations, the pool's row) to a datastore the pool has, or leave it automatic",
	"scp-network":     "change the destination's settings (Destinations, the pool's row) to a classic network or an edge port group of the admin project in this pool",
	"scp-image":       "check that this SCP account may list and upload images (Images in SCP), then check again",
	"scp-room":        "look at the cluster's memory and CPU in SCP before a large wave goes there: free memory, add a host, or send machines to another pool",
	"scp-policy":      "change the destination's settings (Destinations, the pool's row) to a storage policy the datastore has, or to SCP's default",
	"scp-image-named": "upload this manager's boot image in SCP as an ISO image for this pool, or change the destination's settings (Destinations, the pool's row) so that the manager uploads it",
}

// scpDeepLine: the line of the deep check of an SCP destination. Making a
// VM shows what reading cannot (the host name SCP takes, the boot image
// in the drive): it is made as a migration makes one, never started, and
// deleted again. Skipped unless asked for, and when a line before it
// failed (the VM could not be made anyway).
func scpDeepLine(r *compat.Report, drv dest.Driver, deep bool) compat.Check {
	c := compat.Check{ID: "scp-vm", Title: "Make, read and delete a test VM through SCP", Core: true, Status: compat.Skip, Needs: []string{compat.NeedCreate}}
	if !deep {
		c.Detail = "only the deep check makes a test VM (it is off by default)"
		return c
	}
	for _, x := range r.Checks {
		if x.Status == compat.Fail {
			c.Detail = "not tried: " + x.Title + " failed, so a VM could not be made"
			return c
		}
	}
	dc, ok := drv.(interface {
		DeepCheck() (string, string, error)
	})
	if !ok {
		c.Detail = "this destination's driver has no deep check"
		return c
	}
	detail, leftover, err := dc.DeepCheck()
	r.Leftover = leftover
	if err != nil {
		c.Status, c.Detail = compat.Fail, err.Error()
		c.Blocks = "new VMs cannot be made in this resource pool through SCP"
		c.Fix = "read SCP's sentence above: it names what it refused (the datastore, the network, the boot image, a right of this account). Fix it in SCP or change the destination's settings (Destinations, the pool's row), then run the deep check again"
		if leftover != "" {
			c.Fix = fmt.Sprintf("delete the test VM %s in SCP yourself, then run the deep check again", leftover)
		}
		return c
	}
	c.Status, c.Detail = compat.OK, detail
	return c
}

// checkSCPDestination looks at an SCP destination through SCP without
// making or changing anything: the sign-in, the datastore, each network it
// names and the boot image (scpdest.Checkup). It is what the first machine
// would otherwise be the first to find; a failed line holds VM creation
// back as on an HCI destination (gateDestination). A check that got no
// answer is repeated by itself (recheckAfter[again]).
// deep also makes a small test VM through SCP and deletes it again (only
// when a person asks: POST .../check {"deep": true}).
func (m *Manager) checkSCPDestination(name string, again int, deep bool) (*compat.Report, error) {
	m.mu.Lock()
	d := m.Dests[name]
	if d == nil || d.Driver != "scp" {
		m.mu.Unlock()
		return nil, errors.New("no such SCP destination")
	}
	if d.checking {
		m.mu.Unlock()
		return nil, errors.New("a check of this destination is already running; wait for it")
	}
	d.checking = true
	dc := *d
	params, err := m.destParams(d, nil)
	var drv dest.Driver
	if err == nil {
		dest.SetSiteImage(m.siteImage)
		drv, err = m.newDriver(d, params)
	}
	m.mu.Unlock()
	m.nudge()
	m.tr.Event(trace.Info, "check", fmt.Sprintf("checking SCP destination %s (%s)", name, map[bool]string{true: "deep", false: "read-only"}[deep]),
		trace.F{"destination": name, "connection": dc.Params["connection"], "pool": dc.Params["pool"], "deep": deep})
	r := &compat.Report{Kind: "scp-destination", Target: name, When: time.Now().UTC(), Deep: deep}
	si := compat.Check{ID: "signin", Title: "Sign in to SCP", Status: compat.OK, Core: true, Detail: "SCP connection " + dc.Params["connection"]}
	cu, _ := drv.(interface{ Checkup() []scpdest.Finding })
	if err == nil && cu == nil {
		err = errors.New("this destination's driver has no check")
	}
	if err != nil {
		si.Status, si.Detail = compat.Fail, err.Error()
		si.Blocks = "no new VM can be made through this SCP destination"
		si.Fix = "sign in to the SCP again (Destinations, Change sign-in on the SCP's card), then check again"
		r.Checks = append(r.Checks, si)
	} else {
		r.Checks = append(r.Checks, si)
		for _, f := range cu.Checkup() {
			c := compat.Check{ID: f.ID, Title: f.Title, Status: compat.OK, Detail: f.Detail}
			switch {
			case f.Err != nil && (f.ID == "scp-image" || f.ID == "scp-room"):
				// Making a VM does not need the list: it uploads the
				// image when it cannot see it. A cluster short of memory
				// or busy is for a person to weigh. Said, never a block.
				c.Status, c.Detail, c.Fix = compat.Warn, f.Err.Error(), scpFix[f.ID]
			case f.Err != nil:
				c.Status, c.Detail = compat.Fail, f.Err.Error()
				c.Needs = []string{compat.NeedCreate}
				c.Blocks = "new VMs cannot be made in this resource pool through SCP"
				c.Fix = scpFix[f.ID]
			}
			r.Checks = append(r.Checks, c)
		}
		r.Checks = append(r.Checks, scpDeepLine(r, drv, deep))
	}
	r.Finish()
	if r.Verdict == compat.Limited {
		r.Verdict = compat.Blocked // every line of this check is needed to make a VM
	}
	for _, c := range r.Checks {
		lvl := trace.Info
		if c.Status == compat.Fail {
			lvl = trace.Warn
		}
		m.tr.Event(lvl, "check", fmt.Sprintf("SCP destination %s: %s: %s", name, c.Title, c.Detail), trace.F{"destination": name, "check": c.ID, "status": c.Status})
	}
	retry := noAnswer(r) && again < len(recheckAfter)
	m.mu.Lock()
	d.checking = false
	if cur := m.Dests[name]; cur != nil && sameParams(cur.Params, dc.Params) {
		cur.checking = false
		cur.Check = r
	} else {
		retry = false // changed or removed meanwhile: its own save checks it
	}
	m.save()
	m.mu.Unlock()
	m.nudge()
	if retry {
		time.AfterFunc(recheckAfter[again], func() {
			if _, err := m.checkSCPDestination(name, again+1, false); err != nil {
				m.logf("check of destination %s: %v", name, err)
			}
		})
	}
	return r, nil
}

func sameParams(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// imageCheck is the boot image check before the image is prepared:
// skipped when the HCI cannot be used, running otherwise.
func imageCheck(r *compat.Report, was *ImageState) compat.Check {
	ck := compat.Check{ID: "boot-image", Title: "Boot image on the datastore", Needs: []string{compat.NeedBootImage}}
	for _, id := range []string{"signin", "datastores", "iso-list"} {
		if x := r.Get(id); x == nil || x.Status == compat.Fail || x.Status == compat.Skip {
			ck.Status, ck.Detail = compat.Skip, "needs a working sign-in, datastore and image list"
			return ck
		}
	}
	ck.Status, ck.Detail = compat.Running, "putting hcimig's boot image on the datastore (new VMs start from it)"
	return ck
}

func (m *Manager) checkDestinationLater(name string) {
	go func() {
		if _, err := m.checkDestination(name, false); err != nil {
			m.logf("check of destination %s: %v", name, err)
		}
	}()
}

// destParams are a destination's settings with the login of the connection
// it names (memory only). extra (a job's params and target) may only change
// the job's own settings (jobparams.go): where the manager signs in and
// what it boots stay the destination's, also for a job stored before the
// API refused such keys.
func (m *Manager) destParams(d *Destination, extra map[string]string) (map[string]string, error) {
	params := map[string]string{}
	for k, v := range d.Params {
		params[k] = v
	}
	for k, v := range extra {
		if jobParamKeys[k] {
			params[k] = v
		}
	}
	if cn := params["connection"]; cn != "" {
		c := m.Conns[cn]
		if c == nil {
			return nil, fmt.Errorf("connection %q no longer exists", cn)
		}
		if c.password == "" {
			return nil, fmt.Errorf("sign in to %s again in the console: this manager does not have its password any more", cn)
		}
		if txt := c.signInHoldText(); txt != "" {
			return nil, errors.New(txt)
		}
		params["url"], params["_user"], params["_pass"] = c.URL, c.User, c.password
		if c.Thumbprint != "" {
			params["thumbprint"] = c.Thumbprint
		}
	}
	return params, nil
}

// imagePreparer is a driver that can put the boot image in place ahead of
// the first VM.
type imagePreparer interface {
	PrepareImage(progress func(sent, total int64)) (*hci.ImageResult, error)
}

// prepareImage puts the boot image on a destination's datastore (step
// check.boot-image) and records the result in the destination and its
// report. Provision uses an image that is there and uploads on demand
// when it is not.
func (m *Manager) prepareImage(name string) {
	m.mu.Lock()
	d := m.Dests[name]
	if d == nil {
		m.mu.Unlock()
		return
	}
	params, err := m.destParams(d, nil)
	drv := dest.Driver(nil)
	if err == nil {
		dest.SetSiteImage(m.siteImage)
		drv, err = m.newDriver(d, params)
	}
	m.mu.Unlock()
	var res *hci.ImageResult
	sp := m.tr.Step("check.boot-image", trace.F{"destination": name})
	// An SCP destination: the image goes into SCP for its resource pool
	// (asked for by a person; its check alone never uploads).
	sb, viaSCP := drv.(interface {
		PrepareBootImage() (name, where, state string, err error)
	})
	if err == nil && viaSCP {
		if t, ok := drv.(interface{ SetTrace(*trace.Logger) }); ok {
			t.SetTrace(m.tr)
		}
		var n, where, state string
		if n, where, state, err = sb.PrepareBootImage(); err == nil {
			res = &hci.ImageResult{Name: n, Datastore: where, State: state}
		}
	} else if err == nil {
		p, ok := drv.(imagePreparer)
		if !ok {
			err = fmt.Errorf("the %s driver cannot prepare a boot image", d.Driver)
		} else {
			if t, ok := drv.(interface{ SetTrace(*trace.Logger) }); ok {
				t.SetTrace(m.tr)
			}
			last := time.Now()
			res, err = p.PrepareImage(func(sent, total int64) {
				if time.Since(last) < time.Second || total <= 0 {
					return
				}
				last = time.Now()
				pct := int(sent * 100 / total)
				m.mu.Lock()
				if cur := m.Dests[name]; cur != nil && cur.Image != nil {
					cur.Image.Progress = pct
					if ck := cur.Check.Get("boot-image"); ck != nil {
						ck.Progress, ck.Detail = pct, fmt.Sprintf("uploading hcimig's boot image to the datastore: %d%%", pct)
					}
				}
				m.mu.Unlock()
				sp.Progress(fmt.Sprintf("boot image upload %d%%", pct), trace.F{"sent": sent, "total": total}, false)
				m.nudge()
			})
		}
	}
	st := &ImageState{State: "ready", When: time.Now().UTC()}
	ck := compat.Check{ID: "boot-image", Title: "Boot image on the datastore", Status: compat.OK, Needs: []string{compat.NeedBootImage},
		DurMS: sp.Elapsed().Milliseconds()}
	if viaSCP {
		ck.ID, ck.Title = "scp-image", "Boot image in SCP"
	}
	if res != nil {
		st.Name, st.Datastore, st.Result = res.Name, res.Datastore, res.State
	}
	if err != nil {
		st.State, st.Detail = "failed", trace.Redact(err.Error())
		ck.Status, ck.Detail, ck.Core = compat.Fail, st.Detail, true
		ck.Blocks = "new VMs cannot start from hcimig's boot image on this datastore"
		ck.Fix = "check that this HCI account may upload images to the datastore (Storage > the datastore > image folder) and that the datastore is reachable from every node; or choose another datastore"
		if viaSCP {
			// Not a block: making a VM uploads the image itself and says
			// then what SCP refused.
			ck.Status, ck.Core, ck.Needs = compat.Warn, false, nil
			ck.Blocks = ""
			ck.Fix = scpFix["scp-image"]
		}
		sp.End(err)
	} else {
		st.Detail = map[string]string{"listed": "already there", "present": "already there", "uploaded": "uploaded now", "named": "the image named in the destination is there"}[res.State]
		ck.Detail = fmt.Sprintf("%s on %s: %s", res.Name, res.Datastore, st.Detail)
		if viaSCP {
			ck.Detail = fmt.Sprintf("%s is in SCP for %s: %s", res.Name, res.Datastore, st.Detail)
		}
		sp.EndMsg(nil, "boot image "+ck.Detail)
	}
	m.mu.Lock()
	if err == nil && res != nil && res.State == "uploaded" {
		m.noteImage(name, res.Name, res.Datastore)
	}
	if cur := m.Dests[name]; cur != nil {
		cur.Image = st
		if cur.Check != nil {
			cur.Check.Set(ck)
		}
	}
	m.save()
	m.mu.Unlock()
	m.nudge()
}

// ---------------------------------------------------------------------------
// Results reported by nodes

// leftOverRecord: a host check that carries the result of an operator's
// clean-up of what is left over (ctl check --remove-left-over) gets one line
// in the record for the connection, each removed checkpoint and reference
// point named; until then only the host's own log said it. m.mu held.
func (m *Manager) leftOverRecord(c *Connection, r *compat.Report) {
	what := map[string]string{"left-over-removed": "reference points left over from an earlier copy or job, removed on request",
		"left-checkpoints-removed": "checkpoints left by an earlier copy, removed on request"}
	for _, x := range r.Checks {
		if what[x.ID] == "" {
			continue
		}
		lvl := trace.Info
		if x.Status != compat.OK {
			lvl = trace.Warn
		}
		m.tr.Event(lvl, "check", "connection "+c.Name+": "+what[x.ID]+": "+x.Detail,
			trace.F{"connection": c.Name, "left_over": x.Status})
	}
}

// nodeChecks stores what a collector or Hyper-V host reported about its
// checks. m.mu held.
func (m *Manager) nodeChecks(n *Node) {
	st := collectorStatus(n)
	changed := false
	for _, c := range m.Conns {
		if c.Collector == nil || c.Collector.NodeID != n.ID {
			continue
		}
		if h := st.Host; h != nil && h.Check != nil && c.Kind == "hyperv" {
			// A report is new when its time differs from the last one taken
			// from this host. That time is the host's clock: it is compared
			// with itself only, never with the manager's (a host behind the
			// manager's clock was never "after" what the manager had made).
			same := h.Check.When.Equal(c.hostCheckWhen)
			if c.hostCheckWhen.IsZero() && c.Check != nil && c.Check.Kind == "hyperv" && h.Check.When.Equal(c.Check.When) {
				same = true // the one stored before the manager was started again
			}
			if !same {
				now := time.Now().UTC()
				r := *h.Check
				r.Checks = append([]compat.Check(nil), h.Check.Checks...)
				r.Target = c.Name
				r.Got = &now
				c.hostCheckWhen = h.Check.When
				c.Check = &r
				changed = true
				m.leftOverRecord(c, &r)
			}
		}
		if c.Kind == "hyperv" {
			// A build older than the manager's that cannot update itself
			// (hostupdate.go).
			if m.hostBuildCheck(c, n) {
				changed = true
			}
			continue
		}
		if c.Check == nil {
			continue
		}
		for _, rc := range st.Reach {
			if rc.URL != c.URL || rc.At.Before(c.Check.When) {
				continue
			}
			if old := c.Check.Get(rc.Check.ID); old != nil && old.Status == rc.Check.Status && old.Detail == rc.Check.Detail {
				continue
			}
			c.Check.Set(rc.Check)
			changed = true
		}
	}
	if changed {
		m.save()
		go m.nudge()
	}
}

// ---------------------------------------------------------------------------
// Refusing what a failed check blocks

// gate refuses work that needs what a failed check of the report blocks.
// Warnings never block.
func gate(r *compat.Report, needs ...string) error {
	if c := r.Blocking(needs...); c != nil {
		return errors.New(r.Sentence(c))
	}
	return nil
}

// gateSource refuses to start reading a VM of a connection whose last
// check found that this cannot work. A failure that only blocks copies of
// running VMs refuses only a running VM.
func (m *Manager) gateSource(c *Connection, ref string) error {
	m.mu.Lock()
	r := c.Check
	m.mu.Unlock()
	if r == nil {
		return nil
	}
	if err := gate(r, compat.NeedList, compat.NeedRead); err != nil {
		return err
	}
	if r.Blocking(compat.NeedLive) == nil {
		return nil
	}
	runs := func(age time.Duration) bool {
		l, err := m.listConn(c, age)
		if err != nil {
			return false // the reader itself will say what is wrong
		}
		i, listed := l.byRef[ref]
		return listed && l.Rows[i].Power == "poweredOn"
	}
	// One list for all the VMs of an order for many. A VM that runs by that may have been
	// switched off just now, for this: it is refused by a new one.
	if runs(time.Minute) && runs(10*time.Second) {
		return gate(r, compat.NeedLive)
	}
	return nil
}

// gateDestination refuses a job whose destination's last check found that
// its VM cannot be created or started. m.mu held.
func (m *Manager) gateDestination(name string) error {
	d := m.Dests[name]
	if d == nil || d.Check == nil {
		return nil
	}
	return gate(d.Check, compat.NeedCreate, compat.NeedBootImage)
}

// ---------------------------------------------------------------------------
// HTTP

// hConnCheck: GET /api/connections/<name>/check (the last report), POST
// with {"deep": bool, "vm": ref} to check again.
func (m *Manager) hConnCheck(w http.ResponseWriter, r *http.Request, c *Connection) {
	switch r.Method {
	case http.MethodGet:
		m.mu.Lock()
		out := lockedJSON(map[string]interface{}{"report": c.Check, "checking": c.checking})
		m.mu.Unlock()
		writeJSON(w, 200, out)
	case http.MethodPost:
		var in struct {
			Deep           bool   `json:"deep"`
			VM             string `json:"vm"`
			RemoveLeftOver bool   `json:"remove_left_over"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil && err != io.EOF {
				fail(w, 400, err)
				return
			}
		}
		if in.RemoveLeftOver && c.Kind != "hyperv" {
			fail(w, 400, errors.New("only a Hyper-V host keeps checkpoints and reference points: removing those left over is asked of a Hyper-V connection"))
			return
		}
		m.mu.Lock()
		c.rechecks, c.recheckAt = 0, nil // a person asked: the automatic repeats start over
		m.mu.Unlock()
		// asked: a report made before it is not the answer to this request
		// (a host agent answers on its own time; ctl check waits for one).
		asked := time.Now().UTC()
		rep, err := m.checkConnection(c.Name, in.Deep, checkOpts{VM: in.VM, RemoveLeftOver: in.RemoveLeftOver})
		if err != nil {
			fail(w, 400, err)
			return
		}
		m.mu.Lock() // the report is the connection's own now: others change it
		out := lockedJSON(map[string]interface{}{"report": rep, "asked": asked})
		m.mu.Unlock()
		writeJSON(w, 200, out)
	default:
		wrongMethod(w, "GET or POST")
	}
}

// namesOf says a list of names as a person reads it: the first few, then
// how many more.
func namesOf(names []string) string {
	sort.Strings(names)
	if len(names) <= 5 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:5], ", "), len(names)-5)
}

// usesOf lists what still sends machines somewhere: the machines not cut
// over, the mapping rules and site defaults, and the waves for which hit
// is true (it is given a job's or a rule's target; a job's destination is
// in its own argument). One sentence part per kind, "" when nothing does.
// m.mu held.
func (m *Manager) usesOf(hit func(destination string, t *Target) bool) string {
	var jobs, rules, waves, looks []string
	for _, j := range m.Jobs {
		if j.State != "done" && hit(j.Destination, j.Target) {
			jobs = append(jobs, j.Name)
		} else if j.nsKept() && hit(j.Destination, j.Target) {
			looks = append(looks, j.Name)
		}
	}
	if mp := m.Mappings; mp != nil {
		for _, r := range mp.Rules {
			if hit(r.Target.Destination, &r.Target) {
				rules = append(rules, "rule "+r.Name)
			}
		}
		for site, t := range mp.Defaults {
			if t != nil && hit(t.Destination, t) {
				if site == "*" {
					site = "every site"
				}
				rules = append(rules, "the default for "+site)
			}
		}
	}
	for _, wv := range m.Waves {
		if wv.Target != nil && hit(wv.Target.Destination, wv.Target) {
			waves = append(waves, wv.Name)
		}
	}
	var out []string
	if n := len(jobs); n > 0 {
		out = append(out, fmt.Sprintf("%d machine(s) not cut over go there (%s): change where they go, or remove them", n, namesOf(jobs)))
	}
	if len(rules) > 0 {
		out = append(out, "the mapping rules send machines there ("+namesOf(rules)+"): change the rules")
	}
	if len(waves) > 0 {
		out = append(out, "wave "+namesOf(waves)+" sends its machines there: change the wave")
	}
	if len(looks) > 0 {
		out = append(out, "hcimig is looking why the new VM of "+namesOf(looks)+" does not start, and gives it its own disk back there: wait until it is done")
	}
	return strings.Join(out, "; ")
}

// removeDestination forgets a destination: new VMs can no longer be made
// there. Refused while anything still sends machines to it. Nothing on the
// platform is touched (the VMs made there and the boot image stay), and the
// sign-in it used stays as a connection. Finished machines keep their
// record. Returns the destination removed.
func (m *Manager) removeDestination(name string) (*Destination, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.Dests[name]
	if d == nil {
		return nil, errNoSuchDest
	}
	if why := m.usesOf(func(dst string, _ *Target) bool { return dst == name }); why != "" {
		return nil, fmt.Errorf("destination %s is still in use: %s. Then remove it", name, why)
	}
	delete(m.Dests, name)
	if d.Driver == "scp" {
		// Removed by a person: not made again by itself (scpauto.go).
		m.noteRouteRemoved(d.Params["connection"], d.Params["pool"])
	}
	m.save()
	return d, nil
}

var errNoSuchDest = errors.New("no such destination")

// hDestination: GET /api/destinations/<name>/check, POST ... {"deep": bool};
// DELETE /api/destinations/<name>.
func (m *Manager) hDestination(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/api/destinations/"), "/", 2)
	if len(parts) == 1 && r.Method == http.MethodDelete {
		d, err := m.removeDestination(parts[0])
		if err != nil {
			code := 409
			if err == errNoSuchDest {
				code = 404
			} else {
				m.auditResult(r, "destination.remove", parts[0], err.Error(), nil)
			}
			fail(w, code, err)
			return
		}
		m.Flush()
		m.audit(r, "destination.remove", d.Name, trace.F{"driver": d.Driver, "connection": d.Params["connection"]})
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if len(parts) == 2 && parts[1] == "rename" && r.Method == http.MethodPost {
		// POST /api/destinations/<name>/rename {"to": "..."}
		var in struct {
			To string `json:"to"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in)
		to := strings.TrimSpace(in.To)
		m.auditAs(r, "destination.rename", parts[0], trace.F{"to": to})
		m.mu.Lock()
		n, err := m.renameDestination(parts[0], to)
		if err == nil {
			m.save()
		}
		m.mu.Unlock()
		if err != nil {
			code := 400
			if err == errNoSuchDest {
				code = 404
			} else if strings.HasPrefix(err.Error(), "there is already") || strings.Contains(err.Error(), "when the check has finished") || strings.Contains(err.Error(), "still being added") {
				code = 409
			}
			fail(w, code, err)
			return
		}
		m.Flush()
		m.auditAs(r, "destination.rename", parts[0], trace.F{"to": to, "machines": n})
		writeJSON(w, 200, map[string]interface{}{"name": to, "was": parts[0], "machines": n})
		return
	}
	m.mu.Lock()
	d := m.Dests[parts[0]]
	m.mu.Unlock()
	if d == nil {
		fail(w, 404, errors.New("no such destination"))
		return
	}
	switch {
	case len(parts) == 1:
		wrongMethod(w, "DELETE")
		return
	case parts[1] == "rename":
		wrongMethod(w, "POST")
		return
	case parts[1] != "check":
		noSuchCall(w, r, "a destination has GET or POST .../check, POST .../rename and DELETE")
		return
	}
	switch r.Method {
	case http.MethodGet:
		m.mu.Lock()
		out := lockedJSON(map[string]interface{}{"report": d.Check, "checking": d.checking, "image": d.Image})
		m.mu.Unlock()
		writeJSON(w, 200, out)
	case http.MethodPost:
		var in struct {
			Deep bool `json:"deep"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil && err != io.EOF {
				fail(w, 400, err)
				return
			}
		}
		rep, err := m.checkDestination(d.Name, in.Deep)
		if err != nil {
			fail(w, 400, err)
			return
		}
		m.mu.Lock()
		out := lockedJSON(map[string]interface{}{"report": rep})
		m.mu.Unlock()
		writeJSON(w, 200, out)
	default:
		wrongMethod(w, "GET or POST")
	}
}

// checksText is the checks of every connection and destination, for the
// diagnostics bundle (checks.txt). m.mu held.
func (m *Manager) checksText() string {
	var b strings.Builder
	write := func(what, name string, r *compat.Report) {
		if r == nil {
			fmt.Fprintf(&b, "%s %s: not checked\n\n", what, name)
			return
		}
		fmt.Fprintf(&b, "%s %s (%s): %s, checked %s%s\n", what, name, r.About, r.Summary(), r.When.Format(time.RFC3339), map[bool]string{true: " (deep)"}[r.Deep])
		for _, c := range r.Checks {
			fmt.Fprintf(&b, "  %-7s %-45s %s\n", strings.ToUpper(c.Status), c.Title, c.Detail)
			if c.Status == compat.Fail || c.Status == compat.Warn {
				if c.Blocks != "" {
					fmt.Fprintf(&b, "          blocks: %s\n", c.Blocks)
				}
				if c.Fix != "" {
					fmt.Fprintf(&b, "          fix:    %s\n", c.Fix)
				}
			}
		}
		if r.Leftover != "" {
			fmt.Fprintf(&b, "  LEFTOVER of the deep check: %s\n", r.Leftover)
		}
		b.WriteString("\n")
	}
	for _, c := range sortedConns(m.Conns) {
		write("connection", c.Name, c.Check)
	}
	for _, d := range sortedDests(m.Dests) {
		if d.Driver == "hci" || d.Driver == "scp" {
			write("destination", d.Name, d.Check)
		}
	}
	return trace.Redact(b.String())
}
