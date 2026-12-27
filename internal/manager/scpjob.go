package manager

// SCP as a destination, the admin route (docs/api-reference.md, "The SCP route"): the new VM is
// made and copied on the HCI cluster of an SCP resource pool by that
// HCI's destination, as always; at the cutover, after it was switched to
// its own disk and before it is started, SCP finds it, hands it to the
// tenant (when there is one) and puts it into its group and onto its
// networks. Checks before anything is copied use SCP's figures, kept
// 10 minutes (scpconn.go).

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/scp"
	"hcimig/internal/trace"
)

// needSCP asks the caller to read SCP's figures (outside m.mu) and try
// again: the inventory of the connection, and for a pool the tenant's
// groups, networks and quota there.
type needSCP struct{ conn, tenant, pool string }

func (e *needSCP) Error() string {
	return "SCP's figures for this target have not been read yet; try again in a moment"
}

// scpNeedItem: what one machine takes of a tenant's quota.
type scpNeedItem struct {
	cores  int
	memMB  int64
	diskMB int64
}

func jobNeed(j *Job) scpNeedItem {
	n := scpNeedItem{}
	if j.Spec != nil {
		// What the VM is made with (dest.CopyCores): the quota is asked for that.
		n.cores, n.memMB = dest.CopyCores(j.Spec), j.Spec.MemoryMB
		for _, d := range j.Spec.DiskMB {
			n.diskMB += d
		}
	}
	return n
}

// Handover is the state of a job's hand-over to SCP (job.scp).
type Handover struct {
	Connection string     `json:"connection"`
	State      string     `json:"state"` // waiting | running | done | failed
	ServerID   string     `json:"server_id,omitempty"`
	FoundS     float64    `json:"found_s,omitempty"`
	Allocated  bool       `json:"allocated,omitempty"`
	Placed     bool       `json:"placed,omitempty"`
	Started    bool       `json:"started,omitempty"`
	Seconds    float64    `json:"seconds,omitempty"`
	TaskText   string     `json:"task_text,omitempty"`
	Error      string     `json:"error,omitempty"`
	At         *time.Time `json:"at,omitempty"`
	// Pending: the rest of the cutover (what was chosen for the source,
	// the start) waits for a hand-over that succeeds.
	Pending bool `json:"pending,omitempty"`
	// Verified: when SCP was last asked whether the started VM runs, and
	// its answer ("running", or what it said instead).
	Verified *time.Time `json:"verified,omitempty"`
	Verify   string     `json:"verify,omitempty"`
}

// scpConnOf is the SCP connection of a target: the one it names, else that of the SCP
// destination it names. m.mu held.
func (m *Manager) scpConnOf(t *Target) (*Connection, error) {
	return m.scpConnFor(m.scpNamed(t))
}

// scpNamed: the name of that connection, "" where the target says neither. m.mu held.
func (m *Manager) scpNamed(t *Target) string {
	if t.SCP == "" && t.Destination != "" {
		if d := m.Dests[t.Destination]; d != nil && d.Driver == "scp" {
			return d.Params["connection"]
		}
	}
	return t.SCP
}

// scpConnFor is the SCP connection of this name, or the only one. m.mu held.
func (m *Manager) scpConnFor(name string) (*Connection, error) {
	if name != "" {
		c := m.Conns[name]
		if c == nil || c.Kind != "scp" {
			return nil, fmt.Errorf("there is no SCP connection called %q", name)
		}
		return c, nil
	}
	var all []*Connection
	for _, c := range m.Conns {
		if c.Kind == "scp" {
			all = append(all, c)
		}
	}
	switch len(all) {
	case 0:
		return nil, errors.New("there is no SCP connection: add one first (Destinations, \"Add an SCP\")")
	case 1:
		return all[0], nil
	}
	var names []string
	for _, c := range all {
		names = append(names, c.Name)
	}
	return nil, fmt.Errorf("there are %d SCP connections (%s): say which one (scp)", len(all), strings.Join(sortedStrings(names), ", "))
}

// findTenant by id, or by exact name, in the cached list. A name is
// matched with its letter case, and a name more than one tenant has
// chooses none: the order SCP lists its tenants in never decides which
// project a machine goes to. The error is a *tenantLookupError, worded to
// follow "SCP <connection> ".
func findTenant(inv *scpInv, want string) (scp.Tenant, error) {
	for _, t := range inv.Tenants {
		if t.ID == want {
			return t, nil
		}
	}
	var hits []scp.Tenant
	var like []string
	for _, t := range inv.Tenants {
		switch {
		case t.Name == want:
			hits = append(hits, t)
		case strings.EqualFold(t.Name, want):
			like = append(like, fmt.Sprintf("%q", t.Name))
		}
	}
	switch {
	case len(hits) == 1:
		return hits[0], nil
	case len(hits) > 1:
		ids := make([]string, 0, len(hits))
		for _, t := range hits {
			ids = append(ids, t.ID)
		}
		sort.Strings(ids)
		return scp.Tenant{}, &tenantLookupError{text: fmt.Sprintf("has %d tenants named %q (ids %s): name the tenant by its id", len(hits), want, strings.Join(ids, ", "))}
	case len(like) > 0:
		return scp.Tenant{}, &tenantLookupError{text: fmt.Sprintf("has no tenant named exactly %q (tenant names are matched with their letter case; SCP has %s): write the name as SCP shows it, or the tenant's id",
			want, strings.Join(like, ", "))}
	}
	return scp.Tenant{}, &tenantLookupError{text: fmt.Sprintf("has no tenant %q", want), none: true}
}

// tenantLookupError: why findTenant chose no tenant. none: SCP has no
// tenant of that name in any letter case.
type tenantLookupError struct {
	text string
	none bool
}

func (e *tenantLookupError) Error() string { return e.text }

func findPool(inv *scpInv, want string) (scp.Pool, bool) {
	for _, p := range inv.Pools {
		if p.ID == want {
			return p, true
		}
	}
	for _, p := range inv.Pools {
		if strings.EqualFold(p.Name, want) {
			return p, true
		}
	}
	return scp.Pool{}, false
}

// netRef is how a network is named in a target: "vpc:<subnet id>" or
// "classic:<switch id>".
func netRef(n scp.Network) string {
	switch n.Kind {
	case "vpc":
		return "vpc:" + n.SubnetID
	case "edge":
		return "edge:" + n.PortID
	}
	return "classic:" + n.SwitchID
}

// findNetwork by ref, subnet or switch id, label, or name.
func findNetwork(nets []scp.Network, want string) (scp.Network, bool) {
	w := strings.TrimSpace(want)
	for _, n := range nets {
		if netRef(n) == w || (n.Kind == "vpc" && n.SubnetID == w) || (n.Kind == "classic" && n.SwitchID == w) || (n.Kind == "edge" && n.PortID == w) {
			return n, true
		}
	}
	// By name, as a person types it: the label of the list an error
	// prints ("demo-vpc / app-subnet (192.168.50.0/24)"), with or without
	// its bracket, "vpc/subnet", "vpc:subnet", any spacing and case; or
	// the subnet's name alone when only one network has it. The whole
	// name wins over the short one; two that fit equally fit none (the
	// error lists them). Seen from a real SCP, 2026-12-07: the label
	// without its bracket and the documented "vpc:subnet" were refused.
	k := netKey(w)
	var full, short []scp.Network
	for _, n := range nets {
		switch n.Kind {
		case "vpc":
			if netKey(n.VPCName+"/"+n.SubnetName) == k {
				full = append(full, n)
			} else if netKey(n.SubnetName) == k {
				short = append(short, n)
			}
		case "edge":
			if netKey(n.SwitchName+"/"+n.PortName) == k {
				full = append(full, n)
			}
		default:
			if netKey(n.SwitchName) == k {
				full = append(full, n)
			}
		}
	}
	if len(full) == 1 {
		return full[0], true
	}
	if len(full) == 0 && len(short) == 1 {
		return short[0], true
	}
	return scp.Network{}, false
}

// netKey makes a typed network name comparable: lower case, a bracket at
// the end dropped ("(192.168.50.0/24)", "(classic)", "(edge, VLAN 40)"),
// ":" read as "/", spaces around "/" and doubled spaces gone.
func netKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.LastIndex(s, "("); i > 0 && strings.HasSuffix(s, ")") {
		s = strings.TrimSpace(s[:i])
	}
	parts := strings.Split(strings.ReplaceAll(s, ":", "/"), "/")
	for i := range parts {
		parts[i] = strings.Join(strings.Fields(parts[i]), " ")
	}
	return strings.Join(parts, "/")
}

func netLabels(nets []scp.Network) string {
	var s []string
	for _, n := range nets {
		s = append(s, n.Label())
	}
	return strings.Join(s, "; ")
}

// scpTargetInScope: an account with a scope names only an SCP tenant in its
// scope (by the tenant's id or its name, as Scope.Tenants may list either).
// Asked before anything SCP says about the target is looked at, so that a
// pool, tenant, group, network or destination outside the scope gets one
// answer, whether it exists or not. Only the list of tenants is read (a
// *needSCP error asks for it first), to match an id with a name. m.mu held.
func (m *Manager) scpTargetInScope(a *Account, t *Target) error {
	if a == nil || a.Role == RoleAdmin || t == nil || t.Pool == "" {
		return nil
	}
	refuse := scopeErr{fmt.Errorf("your account %s may not migrate into that SCP resource pool and tenant: it is not in your account's scope", a.Name)}
	c, err := m.scpConnOf(t)
	if err != nil {
		return refuse
	}
	id, name := t.Tenant, t.TenantName
	if t.Tenant != "" {
		inv := m.scpc.inventory(c.Name)
		if inv == nil {
			return &needSCP{conn: c.Name}
		}
		if tn, err := findTenant(inv, t.Tenant); err == nil {
			id, name = tn.ID, tn.Name
		}
	}
	if !tenantKeyIn(a, c.Name+"/"+id+"/"+name, m.tenantShared) {
		if hint := m.tenantScopeHint(a, c.Name, name); hint != "" {
			// About the account's own scope entries: it says nothing of a
			// tenant the account may not see.
			return scopeErr{fmt.Errorf("%v%s", refuse.error, hint)}
		}
		return refuse
	}
	return nil
}

// scpComplete checks an SCP target against SCP's cached figures and fills
// in what it implies: the destination on the pool's HCI, the tenant's and
// group's ids, one network per card. m.mu held; a *needSCP error when the
// figures have not been read.
func (m *Manager) scpComplete(t *Target, nics []dest.NICSpec) error {
	c, err := m.scpConnOf(t)
	if err != nil {
		return err
	}
	t.SCP = c.Name
	inv := m.scpc.inventory(c.Name)
	if inv == nil {
		return &needSCP{conn: c.Name}
	}
	if inv.Err != "" && len(inv.Pools) == 0 {
		return fmt.Errorf("SCP %s could not be read: %s", c.Name, inv.Err)
	}
	pool, ok := findPool(inv, t.Pool)
	if !ok {
		return fmt.Errorf("SCP %s has no resource pool %q", c.Name, t.Pool)
	}
	t.Pool, t.PoolName = pool.ID, pool.Name
	ps := m.scpPoolState(c, inv, pool)
	if ps.State != "ready" {
		return fmt.Errorf("resource pool %s: %s", pool.Name, ps.Text)
	}
	dests := ps.destinations()
	where := "HCI " + ps.HCI.Address
	if ps.Route == "scp" {
		where = "SCP"
	}
	switch {
	case t.Destination == "" && len(dests) == 1:
		t.Destination = dests[0]
	case t.Destination == "":
		return fmt.Errorf("resource pool %s is reached through %s, which has %d destinations for it (%s): say which one (destination)", pool.Name, where,
			len(dests), strings.Join(dests, ", "))
	default:
		// Either route's destination may be named: both make the VM in
		// this pool.
		found := false
		for _, d := range append(append([]string(nil), ps.HCI.Destinations...), ps.SCPDests...) {
			found = found || d == t.Destination
		}
		if !found {
			return fmt.Errorf("destination %s does not make VMs in resource pool %s (its destinations: %s)", t.Destination, pool.Name,
				orText(strings.Join(dests, ", "), "none"))
		}
	}
	tenantName := "admin"
	if t.Tenant != "" {
		tn, err := findTenant(inv, t.Tenant)
		if err != nil {
			return fmt.Errorf("SCP %s %v", c.Name, err)
		}
		if !tn.HasPool(pool.ID) {
			return fmt.Errorf("tenant %s is not linked to resource pool %s: link it in SCP (Tenants, resource pools) or choose another tenant", tn.Name, pool.Name)
		}
		t.Tenant, t.TenantName, tenantName = tn.ID, tn.Name, tn.Name
	} else {
		t.TenantName = ""
	}
	pl := m.scpc.place(c.Name, t.Tenant, pool.ID)
	if pl == nil {
		return &needSCP{conn: c.Name, tenant: t.Tenant, pool: pool.ID}
	}
	if pl.Err != "" {
		return fmt.Errorf("SCP %s: reading tenant %s in pool %s: %s", c.Name, tenantName, pool.Name, pl.Err)
	}
	if t.Group != "" {
		found := false
		for _, g := range pl.Groups {
			if g.ID == t.Group || strings.EqualFold(g.Name, t.Group) {
				t.Group, t.GroupName, found = g.ID, g.Name, true
				break
			}
		}
		if !found {
			if !t.CreateGroup {
				return fmt.Errorf("tenant %s has no group %q in resource pool %s: choose one of its groups, or let hcimig create it (create_group)", tenantName, t.Group, pool.Name)
			}
			t.GroupName, t.Group = t.Group, "" // made at the cutover
		}
	}
	t.Cards = cardsFor(t, nics, nil)
	for i := range t.Cards {
		cd := &t.Cards[i]
		if cd.Network == "" {
			if t.Tenant != "" {
				if len(pl.Networks) == 0 {
					return errors.New(scp.NoNetworkText(tenantName, pool.Name))
				}
				return fmt.Errorf("card %d needs one of tenant %s's networks in pool %s: SCP detaches the cards when it hands a VM to a tenant (%s)", i+1, tenantName, pool.Name, netLabels(pl.Networks))
			}
			continue // stays on its network
		}
		n, ok := findNetwork(pl.Networks, cd.Network)
		if !ok {
			if len(pl.Networks) == 0 {
				return errors.New(scp.NoNetworkText(tenantName, pool.Name))
			}
			return fmt.Errorf("card %d: %q is not one of tenant %s's networks in pool %s (%s)", i+1, cd.Network, tenantName, pool.Name, netLabels(pl.Networks))
		}
		if cd.IP != "" && n.Kind != "vpc" {
			return fmt.Errorf("card %d: a fixed address is given for a VPC subnet only, %s is a classic switch", i+1, n.Label())
		}
		cd.Network, cd.Label = netRef(n), n.Label()
	}
	if t.Tenant != "" && pl.Quota != nil {
		pq := pl.Quota.Pool(pool.ID)
		var classes []string
		for tag, s := range pq.Storage {
			left := "unlimited"
			if l := s.Left(); l >= 0 {
				left = fmt.Sprintf("%d MB left", l)
			}
			classes = append(classes, fmt.Sprintf("%s (%s, %s)", orText(s.Name, tag), tag, left))
		}
		classes = sortedStrings(classes)
		switch {
		case t.StorageClass != "":
			found := false
			for tag, s := range pq.Storage {
				if tag == t.StorageClass || strings.EqualFold(s.Name, t.StorageClass) {
					t.StorageClass, found = tag, true
				}
			}
			if !found && len(pq.Storage) > 0 {
				return fmt.Errorf("tenant %s has no quota for storage class %q in pool %s: choose one of %s", tenantName, t.StorageClass, pool.Name, strings.Join(classes, "; "))
			}
		case len(pq.Storage) == 1:
			for tag := range pq.Storage {
				t.StorageClass = tag
			}
		case len(pq.Storage) > 1:
			return fmt.Errorf("tenant %s has quota for %d storage classes in pool %s: say which one the disks go on (storage_class): %s", tenantName, len(pq.Storage), pool.Name, strings.Join(classes, "; "))
		}
	}
	return nil
}

// scpWaiting: what the jobs of a tenant and pool not yet handed over will
// take, except the job exclude. m.mu held.
func (m *Manager) scpWaiting(tenant, pool, exclude string) (n int, sum scpNeedItem) {
	return m.scpWaitingClass(tenant, pool, exclude, "\x00")
}

// scpWaitingClass counts disks only of the jobs on storage class tag
// ("\x00": every job's).
func (m *Manager) scpWaitingClass(tenant, pool, exclude, tag string) (n int, sum scpNeedItem) {
	for _, j := range m.Jobs {
		if j.ID == exclude || j.Target == nil || j.Target.Pool != pool || j.Target.Tenant != tenant || j.SCP == nil || j.SCP.State == "done" || j.SCP.Allocated {
			continue
		}
		nd := jobNeed(j)
		n++
		sum.cores += nd.cores
		sum.memMB += nd.memMB
		if tag == "\x00" || j.Target.StorageClass == tag {
			sum.diskMB += nd.diskMB
		}
	}
	return n, sum
}

// scpQuotaFor checks items (and every job of that tenant and pool not yet
// handed over, but exclude) against the tenant's quota in the pool, from
// the cache. what names the items ("this machine"). m.mu held.
func (m *Manager) scpQuotaFor(conn, tenant, pool, tag string, items []scpNeedItem, exclude, what string) (bool, string) {
	if tenant == "" {
		return true, ""
	}
	pl := m.scpc.place(conn, tenant, pool)
	if pl == nil || pl.Quota == nil {
		return true, ""
	}
	others, sum := m.scpWaitingClass(tenant, pool, exclude, tag)
	for _, it := range items {
		sum.cores += it.cores
		sum.memMB += it.memMB
		sum.diskMB += it.diskMB
	}
	need := scp.Need{Count: 1, Cores: sum.cores, MemoryMB: sum.memMB}
	if tag != "" {
		need.DiskMB = map[string]int64{tag: sum.diskMB}
	}
	ok, text := scp.Fit(pl.Quota, pool, need)
	if ok {
		return true, ""
	}
	switch others {
	case 0:
		return false, fmt.Sprintf("%s (%s)", text, what)
	case 1:
		return false, fmt.Sprintf("%s (%s and 1 other waiting for this tenant and pool)", text, what)
	}
	return false, fmt.Sprintf("%s (%s and %d others waiting for this tenant and pool)", text, what, others)
}

// scpJobCheck: the checks of an SCP target at a job's creation, from the
// cache (scpComplete did the others). m.mu held.
func (m *Manager) scpJobCheck(j *Job) error {
	if j.Target == nil || j.Target.Pool == "" {
		return nil
	}
	if ok, text := m.scpQuotaFor(j.Target.SCP, j.Target.Tenant, j.Target.Pool, j.Target.StorageClass, []scpNeedItem{jobNeed(j)}, j.ID, "this machine"); !ok {
		return errors.New(text)
	}
	j.SCP = &Handover{Connection: j.Target.SCP, State: "waiting"}
	return nil
}

// scpCheckBeforeCutover repeats the checks with the figures that were read last
// (scpWarmTick). Those older than scpMaxAge are read again meanwhile, for the
// next check: that of the cutover itself after that of its page, as a rule. Not
// so for a report (read false), which may be open all day. m.mu held.
func (m *Manager) scpCheckBeforeCutover(j *Job, read bool) error {
	if j.Target == nil || j.Target.Pool == "" || j.SCP == nil || j.SCP.State == "done" {
		return nil
	}
	t := j.Target.clone()
	t.Group = orText(t.Group, t.GroupName)
	var nics []dest.NICSpec
	if j.Spec != nil {
		nics = j.Spec.NICs
	}
	err := m.scpComplete(t, nics)
	if read && m.scpc.old(t.SCP, t.Tenant, t.Pool) { // also where they say no: somebody may have changed that in SCP
		go m.scpFetch(&needSCP{conn: t.SCP, tenant: t.Tenant, pool: t.Pool})
	}
	var ns *needSCP
	if errors.As(err, &ns) {
		if read {
			go m.scpFetch(ns)
		}
		return nil // SCP checks again itself at the hand-over
	}
	if err != nil {
		return err
	}
	if ok, text := m.scpQuotaFor(t.SCP, t.Tenant, t.Pool, t.StorageClass, []scpNeedItem{jobNeed(j)}, j.ID, "this machine"); !ok {
		return errors.New(text)
	}
	return nil
}

// ---------------------------------------------------------------------------
// The route into a pool

// scpRoute is how a VM gets into an SCP pool, as steps. Both routes make,
// copy, switch and start the VM with the job's destination driver: on the
// HCI route an HCI destination (an HCI sign-in), on the SCP route an SCP
// destination (dest/scpdest, through SCP alone). Placing is the hand-over
// below for both.
type scpRoute interface {
	create(j *Job) error       // the VM the copy goes into
	waitReceiver(j *Job) error // its boot image reports in
	switchToDisk(j *Job) error // it boots from its own disk
	place(j *Job) error        // into the tenant, its group and networks
	start(j *Job) error
}

// adminRoute: the destination driver does all but place. m.mu held.
type adminRoute struct{ m *Manager }

func (adminRoute) create(*Job) error       { return nil } // the destination driver (create.go)
func (adminRoute) waitReceiver(*Job) error { return nil } // as for any HCI destination
func (adminRoute) switchToDisk(*Job) error { return nil } // switchDestination
func (adminRoute) start(*Job) error        { return nil } // startDestination
func (r adminRoute) place(j *Job) error    { return r.m.handOver(j) }

func (m *Manager) routeFor(*Job) scpRoute { return adminRoute{m} }

// ---------------------------------------------------------------------------
// The hand-over

// How the hand-over waits for SCP to list a VM made on HCI: asked again
// at first after scpPollFirst, then less often up to scpPollMax; given up
// after scpFindDeadline, or 4 times as long as it took before when that is
// longer (at most scpFindCeiling).
var (
	scpPollFirst    = 3 * time.Second
	scpPollMax      = 20 * time.Second
	scpFindDeadline = 3 * time.Minute
	scpFindCeiling  = 15 * time.Minute
	scpVerifyWait   = 2 * time.Minute
	scpStepTimeout  = 10 * time.Minute
)

func (m *Manager) scpFindWait() time.Duration {
	d := 4 * m.scpFindMax
	if d < scpFindDeadline {
		d = scpFindDeadline
	}
	if d > scpFindCeiling {
		d = scpFindCeiling
	}
	return d
}

// locked runs f with m.mu held, from inside a platform call.
func (m *Manager) locked(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}

// placeAtSwitch: the group and the networks that a new VM which stays in SCP's own project
// gets with the switch to its own disk. The hand-over finds it placed then: an order less,
// with the source off. What is not known here, or what SCP refuses there, the hand-over
// orders. m.mu held.
func (m *Manager) placeAtSwitch(j *Job) (group string, nets []scp.Network) {
	t := j.Target
	if t == nil || t.Pool == "" || t.Tenant != "" {
		return "", nil
	}
	group = t.Group
	if pl := m.scpc.place(t.SCP, "", t.Pool); pl != nil {
		if group == "" && t.CreateGroup {
			group = groupNamed(pl.Groups, t.GroupName)
		}
		for _, c := range t.Cards {
			n := scp.Network{}
			if c.Network != "" {
				n, _ = findNetwork(pl.Networks, c.Network)
			}
			nets = append(nets, n)
		}
	}
	return group, nets
}

// groupNamed: the id of the group with that name; "": none of them has it.
func groupNamed(groups []scp.Group, name string) string {
	for _, g := range groups {
		if name != "" && strings.EqualFold(g.Name, name) {
			return g.ID
		}
	}
	return ""
}

// newVMMACs: the addresses the new VM may have, its own and those of its source.
func (j *Job) newVMMACs() []string {
	macs := append([]string(nil), j.VM.MACs...)
	if j.KeepMAC && j.Spec != nil {
		for _, n := range j.Spec.NICs {
			if n.MAC != "" {
				macs = append(macs, n.MAC)
			}
		}
	}
	return macs
}

// handOver finds the new VM in SCP, hands it to the tenant and places it.
// Safe to repeat: what is done already is skipped. m.mu held; released
// during the calls to SCP.
func (m *Manager) handOver(j *Job) error {
	t := j.Target
	if j.SCP == nil {
		j.SCP = &Handover{Connection: t.SCP}
	}
	h := j.SCP
	h.State, h.Error = "running", ""
	now := time.Now().UTC()
	h.At = &now
	m.save()
	c := m.Conns[h.Connection]
	if c == nil {
		return m.handOverEnd(j, fmt.Errorf("the SCP connection %q no longer exists", h.Connection))
	}
	if c.password == "" {
		return m.handOverEnd(j, fmt.Errorf("sign in to SCP %s again: this manager does not have its secret key any more", c.Name))
	}
	cfg := m.scpConfig(c)
	if j.VM == nil {
		return m.handOverEnd(j, errors.New("this machine has no new VM"))
	}
	name, pool, tenant, macs := j.VM.Name, t.Pool, t.Tenant, j.newVMMACs()
	tenantLabel := orText(t.TenantName, "the admin project")
	findWait := m.scpFindWait()
	// A VM made through SCP (the SCP route) has SCP's id already.
	madeID := ""
	if d := m.Dests[j.Destination]; d != nil && d.Driver == "scp" {
		madeID = j.VM.ID
	}
	lt := m.jt(j)
	t0 := time.Now()
	var srv scp.Server
	old := false // SCP refused a group or networks that were read before the cutover
	hand := func() error {
		cl, err := m.scpClient(c.Name, cfg)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), findWait+3*scpStepTimeout)
		defer cancel()
		ctx = scp.Telling(ctx, func(msg string) { m.locked(func() { j.logf("%s", msg) }) })
		// scp.find
		var sp *trace.Span
		m.locked(func() {
			sp = lt.Step("scp.find", trace.F{"pool": pool, "name": name, "macs": macs})
		})
		// The new VM is only ever one the manager made: in the admin
		// project, where a VM made on HCI appears, or already in the target
		// tenant. A VM of that name and MAC in any other project is not it,
		// and is never allocated.
		adminID := m.scpc.adminID(c.Name)
		admin := func() (string, error) {
			if adminID == "" {
				adm, err := cl.AdminTenant(ctx)
				if err != nil {
					return "", err
				}
				adminID = adm.ID
			}
			return adminID, nil
		}
		owners := []string{tenant}
		if madeID == "" {
			adm, err := admin()
			if err != nil {
				m.locked(func() { sp.End(err) })
				return err
			}
			owners = append(owners, adm)
		}
		// Found while the source still served (scpFindAhead), or by a hand-over done
		// before: that one, by its SCP id, while SCP still has it.
		recorded := ""
		m.locked(func() { recorded = h.ServerID })
		if madeID == "" && recorded != "" {
			srv, err = cl.Server(ctx, recorded)
			switch {
			case err == nil && !inProjects(srv, owners):
				err = &scp.ElsewhereError{Name: srv.Name, Pool: orText(t.PoolName, pool), Servers: []scp.Server{srv}}
				m.locked(func() { sp.End(err) })
				return err
			case err == nil:
				madeID = recorded
			case !scp.IsNotFound(err):
				m.locked(func() { sp.End(err) })
				return err
			}
		}
		wait := scpPollFirst
		for asked := false; ; asked = true {
			known := false
			if madeID != "" && !asked {
				// The switch to its own disk has just read it back.
				srv, known = cl.Known(madeID, time.Minute)
			}
			if known {
				err = nil
			} else if madeID != "" {
				srv, err = cl.Server(ctx, madeID)
			} else if srv, err = cl.FindServer(ctx, pool, name, macs, owners...); err == nil && tenant == "" {
				// The list can be minutes old, and its cards the ones from before the switch on
				// HCI: they go back to SCP below. In a tenant the VM is read after it came there.
				srv, err = cl.Server(ctx, srv.ID)
			}
			if err == nil {
				break
			}
			var elsewhere *scp.ElsewhereError
			notYet := strings.Contains(err.Error(), "has no VM named") || errors.As(err, &elsewhere)
			if !notYet || time.Since(t0) > findWait {
				m.locked(func() { sp.End(err) })
				return err
			}
			m.locked(func() {
				if elsewhere != nil {
					j.logStep(trace.Info, "scp.find", trace.PhStart, fmt.Sprintf("SCP lists a VM named %q with the new VM's MAC address only in another project (%s): it is left alone; asking again in %s for the VM made on HCI", name, elsewhere.Servers[0].ID, wait.Round(time.Second)), nil)
					return
				}
				j.logStep(trace.Info, "scp.find", trace.PhStart, fmt.Sprintf("SCP does not list the new VM %q yet (SCP takes a moment to see a VM made on HCI); asking again in %s", name, wait.Round(time.Second)), nil)
			})
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			if wait = wait * 3 / 2; wait > scpPollMax {
				wait = scpPollMax
			}
		}
		found := time.Since(t0)
		m.locked(func() {
			sp.End(nil)
			h.ServerID, h.FoundS = srv.ID, found.Seconds()
			if found > m.scpFindMax {
				m.scpFindMax = found
			}
			j.logf("SCP lists the new VM as %s in pool %s (found after %s)", srv.ID, orText(t.PoolName, pool), found.Round(time.Second))
			m.save()
		})
		// scp.allocate
		if tenant != "" {
			if srv.TenantID == tenant {
				m.locked(func() {
					h.Allocated = true
					j.logStep(trace.Info, "scp.allocate", trace.PhSkip, "the new VM is already in tenant "+tenantLabel, nil)
				})
			} else {
				var sp *trace.Span
				m.locked(func() {
					sp = lt.Step("scp.allocate", trace.F{"server": srv.ID, "tenant": tenant})
					j.logf("handing the new VM to tenant %s (SCP checks its quota; about a minute)", tenantLabel)
				})
				t1 := time.Now()
				err := cl.Allocate(ctx, srv.ID, tenant)
				m.locked(func() {
					sp.End(err)
					if err == nil {
						h.Allocated = true
						j.logf("the new VM is in tenant %s (%s); SCP detached its network card, as it does: it is put on the tenant's network next", tenantLabel, time.Since(t1).Round(time.Second))
						m.save()
					}
				})
				if err != nil {
					return err
				}
			}
			if srv, err = cl.Server(ctx, srv.ID); err != nil {
				return err
			}
		}
		// The groups and networks as they were read for the check before the cutover, which
		// every machine of a wave shares: up to five lists less with the source off.
		kept := m.scpc.place(c.Name, tenant, pool)
		if kept != nil && (old || kept.Err != "" || time.Since(kept.At) > scpMaxAge) {
			kept = nil
		}
		// scp.group: a group the target names that does not exist yet.
		if old && t.Group != "" && !t.CreateGroup {
			// One of SCP's groups that a person chose. hcimig does not make it again.
			gt := tenant
			if gt == "" {
				if gt, err = admin(); err != nil {
					return err
				}
			}
			groups, err := cl.Groups(ctx, gt, pool)
			if err != nil {
				return err
			}
			if !hasGroup(groups, t.Group) {
				m.locked(func() {
					j.logStep(trace.Warn, "scp.group", trace.PhSkip, fmt.Sprintf("SCP has no group %s any more: the new VM is put into none (move it into another one in SCP)", orText(t.GroupName, t.Group)), nil)
					t.Group, t.GroupName = "", ""
					m.save()
				})
			}
		}
		groupID, keptGroup := t.Group, false
		if groupID == "" && t.CreateGroup && kept != nil {
			groupID = groupNamed(kept.Groups, t.GroupName)
			keptGroup = groupID != ""
		}
		if groupID == "" && t.CreateGroup && t.GroupName != "" {
			gt := tenant
			if gt == "" {
				if gt, err = admin(); err != nil {
					return err
				}
			}
			groups, err := cl.Groups(ctx, gt, pool)
			if err != nil {
				return err
			}
			if groupID = groupNamed(groups, t.GroupName); groupID == "" {
				g, err := cl.CreateGroup(ctx, gt, pool, t.GroupName)
				if err != nil {
					return err
				}
				groupID, groups = g.ID, append(groups, g)
				m.locked(func() {
					j.logStep(trace.Info, "scp.group", trace.PhOK, fmt.Sprintf("group %s made in tenant %s, pool %s", t.GroupName, tenantLabel, orText(t.PoolName, pool)), trace.F{"group": g.ID})
				})
			}
			m.scpc.change(c.Name, tenant, pool, func(pl *scpPlace) { pl.Groups = groups }) // for the next machine of the wave
		}
		if groupID != t.Group {
			m.locked(func() { t.Group = groupID; m.save() })
		}
		// scp.place: group and cards in one edit, MACs kept.
		var cards []scp.Card
		var nets []scp.Network
		needNets := false
		for _, cd := range t.Cards {
			needNets = needNets || cd.Network != ""
		}
		if needNets && kept != nil {
			nets = kept.Networks
			for _, cd := range t.Cards {
				if _, ok := findNetwork(nets, cd.Network); !ok && cd.Network != "" {
					nets = nil // made since
				}
			}
		}
		if needNets && nets == nil {
			kept = nil
			if nets, err = cl.Networks(ctx, tenant, pool); err != nil {
				return err
			}
		}
		same := groupID == "" || srv.GroupID == groupID
		var differs []string
		var own []int // of cards: those that keep the source's address, which nobody chose
		if !same {
			differs = append(differs, fmt.Sprintf("group %s, not %s", orText(srv.GroupName, orText(srv.GroupID, "none")), orText(t.GroupName, groupID)))
		}
		for i, card := range srv.Cards {
			if i >= len(t.Cards) || t.Cards[i].Network == "" {
				continue
			}
			n, ok := findNetwork(nets, t.Cards[i].Network)
			if !ok {
				if len(nets) == 0 {
					return errors.New(scp.NoNetworkText(tenantLabel, orText(t.PoolName, pool)))
				}
				return fmt.Errorf("card %d: %q is not one of tenant %s's networks in pool %s any more", i+1, t.Cards[i].Network, tenantLabel, orText(t.PoolName, pool))
			}
			nc := n.Apply(card)
			nc.Connected, nc.IP = true, t.Cards[i].IP
			if nc.IP == "" && n.Kind == "vpc" {
				m.locked(func() { nc.IP = m.staysInSubnet(j, i, n.CIDR, n.Gateway) })
				if nc.IP != "" {
					own = append(own, len(cards))
				}
			}
			if d := cardDiff(card, nc); d != "" {
				same = false
				differs = append(differs, fmt.Sprintf("card %d: %s", i+1, d))
			}
			cards = append(cards, nc)
		}
		if same {
			m.locked(func() {
				h.Placed = true
				j.logStep(trace.Info, "scp.place", trace.PhSkip, fmt.Sprintf("already in tenant %s, group %s, on its networks: nothing to do", tenantLabel, orText(srv.GroupName, orText(t.GroupName, "as it is"))), nil)
			})
		} else {
			var sp *trace.Span
			m.locked(func() {
				sp = lt.Step("scp.place", trace.F{"server": srv.ID, "group": groupID, "cards": cards, "differs": differs})
			})
			text, err := cl.Place(ctx, srv.ID, groupID, cards)
			if len(own) > 0 && scp.Refused(err) {
				// Taken there, or kept for something else. The new VM can have any other.
				var ips []string
				for _, k := range own {
					ips = append(ips, cards[k].IP)
					cards[k].IP = ""
				}
				m.locked(func() {
					j.logStep(trace.Warn, "scp.address", trace.PhFail, fmt.Sprintf("SCP does not give the new VM the source's address %s (%s), so it chooses another one. Its guest tools set that in the system; without them, set it on the new VM's console", strings.Join(ips, ", "), scpText(err)), trace.F{"addrs": ips})
				})
				text, err = cl.Place(ctx, srv.ID, groupID, cards)
			}
			if scp.Refused(err) && (kept != nil || keptGroup || !old && groupID != "") {
				old = true // the group or a network may be gone since
				m.scpc.change(c.Name, tenant, pool, func(pl *scpPlace) { pl.At = time.Time{} })
			}
			m.locked(func() {
				sp.End(err)
				if err != nil && old && t.CreateGroup {
					t.Group = "" // looked for by its name again, and made
				}
				if err == nil {
					h.Placed, h.TaskText = true, text
					j.logf("SCP placed the new VM: %s", orText(text, "done"))
					m.save()
				}
			})
			if err != nil {
				return err
			}
			for i := range srv.Cards {
				for _, k := range own {
					if ip := cards[k].IP; ip != "" && cards[k].VIFID == srv.Cards[i].VIFID {
						srv.Cards[i].IP = ip // for the record (afterHandOver)
					}
				}
			}
		}
		if len(srv.Disks) > 0 {
			m.locked(func() { t.StorageClass = orText(srv.Disks[0].StorageTagID, t.StorageClass) })
		}
		return nil
	}
	err := m.platform(j, "handing the new VM to SCP", hand)
	if old {
		j.logf("the groups and networks were read before the cutover: once more with those that SCP has now")
		err = m.platform(j, "handing the new VM to SCP", hand)
	}
	h.Seconds += time.Since(t0).Seconds()
	if err == nil {
		// The addresses SCP has for the cards, and the source's tags when
		// the setting says so (handoff.go). Never fails the hand-over.
		m.afterHandOver(j, c.Name, cfg, srv)
	}
	return m.handOverEnd(j, err)
}

func hasGroup(groups []scp.Group, id string) bool {
	for _, g := range groups {
		if g.ID == id {
			return true
		}
	}
	return false
}

// inProjects: the VM is in one of these projects ("" is none).
func inProjects(s scp.Server, projects []string) bool {
	for _, p := range projects {
		if p != "" && s.TenantID == p {
			return true
		}
	}
	return false
}

// cardDiff says how a card as SCP shows it (have) differs from where the
// target puts it (want): network, fixed address, MAC, connected; "" when
// it is there already. A VPC id SCP does not return is not a difference
// when the subnet is the same.
func cardDiff(have, want scp.Card) string {
	var d []string
	if want.SubnetID != "" {
		if have.SubnetID != want.SubnetID || have.VPCID != "" && want.VPCID != "" && have.VPCID != want.VPCID {
			d = append(d, fmt.Sprintf("subnet %s, not %s", orText(have.SubnetID, orText(have.SwitchID, "none")), want.SubnetID))
		}
	} else if want.SwitchID != "" && have.SwitchID != want.SwitchID {
		d = append(d, fmt.Sprintf("switch %s, not %s", orText(have.SwitchID, orText(have.SubnetID, "none")), want.SwitchID))
	} else if want.PortID != "" && have.PortID != want.PortID {
		d = append(d, fmt.Sprintf("edge port group %s, not %s", orText(have.PortID, "none"), want.PortID))
	}
	if want.IP != "" && have.IP != want.IP {
		d = append(d, fmt.Sprintf("address %s, not %s", orText(have.IP, "none"), want.IP))
	}
	if want.MAC != "" && !strings.EqualFold(strings.ReplaceAll(have.MAC, "-", ":"), strings.ReplaceAll(want.MAC, "-", ":")) {
		d = append(d, fmt.Sprintf("MAC %s, not %s", have.MAC, want.MAC))
	}
	if !have.Connected {
		d = append(d, "not connected")
	}
	return strings.Join(d, ", ")
}

// handOverEnd records how the hand-over ended. m.mu held.
func (m *Manager) handOverEnd(j *Job, err error) error {
	h := j.SCP
	if err != nil {
		h.State, h.Error = "failed", poolNamed(j.Target, scpText(err))
		m.auditResult(nil, "scp.handover", j.ID, h.Error, trace.F{"server": h.ServerID, "tenant": j.Target.TenantName})
		m.save()
		return errors.New(h.Error)
	}
	h.State = "done"
	m.audit(nil, "scp.handover", j.ID, trace.F{"server": h.ServerID, "tenant": j.Target.TenantName})
	m.save()
	return nil
}

// poolNamed: a sentence with the pool's id in it says its name instead
// ("in pool Pool-A", not "in pool 2ec9…").
func poolNamed(t *Target, s string) string {
	if t != nil && t.Pool != "" && t.PoolName != "" && t.Pool != t.PoolName {
		return strings.ReplaceAll(s, t.Pool, t.PoolName)
	}
	return s
}

// scpText is SCP's own message where there is one.
func scpText(err error) string {
	var te *scp.TaskError
	if errors.As(err, &te) && te.Error() != "" {
		return te.Error()
	}
	return err.Error()
}

// handOverHarmless: a failed hand-over left the VM on the network it was
// meant to be on (no tenant, no cards moved): it can be started.
func handOverHarmless(j *Job) bool {
	if j.Target == nil || j.Target.Tenant != "" {
		return false
	}
	for _, c := range j.Target.Cards {
		if c.Network != "" {
			return false
		}
	}
	return true
}

// handOverOpen: cut over, but the hand-over to SCP failed: the new VM is on
// its own disk and not started, and a person decides what is next.
func handOverOpen(j *Job) bool {
	return j.State == "done" && j.SCP != nil && j.SCP.State == "failed" && j.SCP.Pending
}

// handOverSrc: what the source is while a failed hand-over waits, and what
// can be chosen. One that was shut down or taken off the network before the
// final copy stays so (the final copy is what the new VM starts from), and
// then nothing of the machine runs: that is said, not "was not touched"
// (2026-12-22).
func handOverSrc(j *Job) string {
	const either = "hand over again, or start the new VM under the admin project (Start outside the tenant). What the source writes after the final copy is not on the new VM: if it was in use since, give this cutover up and cut over again"
	const giveUp = "hand over again, start the new VM under the admin project (Start outside the tenant), or give this cutover up, which brings the source back"
	switch {
	case j.SrcOffFirst:
		return "the source is off: it was " + j.switchedOff() + " before the final copy, so nobody can use this machine now. " + sentenceStart(giveUp)
	case j.SrcNetOffFirst:
		return "the source is off the network since before the final copy, so nobody can use this machine now. " + sentenceStart(giveUp)
	}
	if s := servicesOut(j); s != "" {
		return s + ". " + sentenceStart(giveUp)
	}
	return "nothing was done to the source. " + sentenceStart(either)
}

// handOverGiveUp ends a cutover whose hand-over failed without starting the
// new VM: the source comes back as it was (srcBackOnTick, now that the
// machine is no longer cut over), and the new VM is restarted from the
// hcimig image for the next copy. m.mu held.
func (m *Manager) handOverGiveUp(j *Job, why, step string, f trace.F) {
	j.SCP.Pending = false
	j.State, j.FailedStep = "failed", "scp.place"
	heldGivenUp(j)
	j.Detail = why + " after its hand-over to SCP had failed: the new VM was not started. " + m.heldSourceBack(j, "Nothing was done to the source") + ". " + givenUpVM
	j.logStep(trace.Info, "cutover.held", trace.PhSkip, j.Detail, f)
	m.givenUpReimage(j, why, step, f)
}

// handOverFailed: the cutover stays done; what is missing is said, and the
// rest of the cutover waits for "Hand over again". m.mu held.
func (m *Manager) handOverFailed(j *Job, err error) {
	j.State = "done"
	j.SCP.Pending = true
	j.Detail = fmt.Sprintf("cut over; not yet in %s: %s. The new VM is ready but not started, and %s", handOverTo(j), poolNamed(j.Target, err.Error()), handOverSrc(j))
	j.logStep(trace.Warn, "scp.place", trace.PhFail, j.Detail, trace.F{"error": err.Error()})
	m.save()
}

// verifyRunning asks SCP whether the started VM runs. m.mu held.
func (m *Manager) verifyRunning(j *Job) {
	h := j.SCP
	c := m.Conns[h.Connection]
	if c == nil || h.ServerID == "" {
		return
	}
	cfg := m.scpConfig(c)
	id := h.ServerID
	var st scp.Server
	var err error
	m.platform(j, "asking SCP whether the new VM runs", func() error {
		cl, e := m.scpClient(c.Name, cfg)
		if e != nil {
			err = e
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), scpVerifyWait+time.Minute)
		defer cancel()
		// The start through SCP ended with this very answer.
		if s, known := cl.Known(id, time.Minute); known && (s.Status == "running" || s.PowerState == "on") {
			st = s
			return nil
		}
		for deadline := time.Now().Add(scpVerifyWait); ; {
			st, err = cl.Server(ctx, id)
			if err == nil && (st.Status == "running" || st.PowerState == "on") {
				return nil
			}
			if time.Now().After(deadline) {
				return nil
			}
			time.Sleep(scpPollFirst)
		}
	})
	vt := time.Now().UTC()
	h.Verified = &vt
	if err == nil && (st.Status == "running" || st.PowerState == "on") {
		h.Started, h.Verify = true, "running"
		host := st.Node()
		j.logStep(trace.Info, "scp.verify", trace.PhOK, fmt.Sprintf("SCP says the new VM runs (on %s)", orText(host, "a node of the pool")), nil)
		m.checkStarted(j, "SCP took the order to start the new VM at")
		m.checkRow(j, rowStarted, rowChecked, "SCP says the new VM runs (asked "+vt.Format(checkTime)+")")
	} else {
		why := "it says " + orText(st.Status, "nothing")
		if err != nil {
			why = err.Error()
		}
		h.Verify = why
		j.logStep(trace.Warn, "scp.verify", trace.PhFail, fmt.Sprintf("SCP does not say that the new VM runs (%s): look at it in SCP", why), nil)
		m.checkRow(j, rowStarted, rowLook, fmt.Sprintf("SCP does not say that the new VM runs (%s; asked %s). Look at it in SCP", why, vt.Format(checkTime)))
	}
	m.save()
}

// handOverAgain is the action "handover": the hand-over again, then the
// rest of the cutover when it waited for it. m.mu held.
func (m *Manager) handOverAgain(j *Job) error {
	if j.Target == nil || j.Target.Pool == "" || j.SCP == nil {
		return errors.New("this machine does not go to an SCP tenant: there is nothing to hand over")
	}
	if j.SCP.State == "running" {
		return errors.New("the new VM is being handed over to SCP already")
	}
	if j.State != "done" {
		return errors.New("the hand-over to SCP is part of the cutover: this machine is not cut over yet")
	}
	// The last failure's words do not stand there while SCP works (the lab,
	// 2026-12-25: for a minute and a half, and it succeeded).
	waits := j.SCP.Pending
	if waits {
		if _, err := m.lastSteps(j); err != nil {
			return err // SCP is not asked for what could not go on
		}
		j.State, j.Detail = "cutover", "the last steps of the cutover: the new VM is handed over to "+handOverTo(j)
	} else {
		j.Detail = "cut over and started; the new VM is handed over to " + handOverTo(j) + " now"
	}
	t0 := time.Now()
	if err := m.routeFor(j).place(j); err != nil {
		if waits {
			m.handOverFailed(j, err)
		} else {
			handOverLater(j, poolNamed(j.Target, err.Error()))
			m.save()
		}
		return err
	}
	j.logf("hand-over to SCP done (%s)", time.Since(t0).Round(time.Second))
	if !waits {
		j.Detail = "cut over and started; handed over to " + handOverTo(j)
		m.save()
		return nil
	}
	j.State = "done" // (handOverGoesOn begins there)
	stale := m.noteFinalAge(j, "handover")
	if err := m.handOverGoesOn(j, nil); err != nil {
		return err
	}
	if stale != "" {
		j.Detail = strings.TrimSpace(j.Detail + ". Note: " + stale)
	}
	m.save()
	return nil
}

// handOverTo: where the new VM goes, in words.
func handOverTo(j *Job) string {
	if j.Target.Tenant == "" {
		return "its SCP group and networks"
	}
	return "tenant " + orText(j.Target.TenantName, j.Target.Tenant)
}

// startedWhere: where a new VM is that was started without its hand-over.
func startedWhere(j *Job) string {
	if j.SCP.Allocated {
		return "in " + handOverTo(j) + " without its network (SCP detached the card at the hand-over)"
	}
	return "under the admin project"
}

// handOverLater: a hand-over failed whose new VM runs since "start anyway". It is not
// pending: called "ready but not started" (until 2026-12-25) it could be given up in use.
func handOverLater(j *Job, why string) {
	j.Detail = fmt.Sprintf("cut over and started %s; not yet placed in SCP: %s. Hand over again when SCP can take it", startedWhere(j), strings.TrimRight(why, "."))
	j.logStep(trace.Warn, "scp.place", trace.PhFail, j.Detail, trace.F{"error": why})
}

// handOverGoesOn is the rest of a cutover that waited for its hand-over to
// SCP: what was chosen for the source, then the start, as at the end of every
// cutover (cutoverEnds). The machine counts as cutting over meanwhile: hours
// may have passed, so the source is looked at first; a source that does not
// go off, a start that fails and a manager that is stopped in between are
// dealt with as anywhere else. Until 2026-12-24 it stayed "done" in all of
// these, with both machines off, or both on. m.mu held; released during the
// platform calls.
func (m *Manager) handOverGoesOn(j *Job, scpErr error) error {
	st, err := m.lastSteps(j)
	if err != nil {
		return err
	}
	j.SCP.Pending = false
	j.State, j.Detail = "cutover", "the last steps of the cutover: the source, then the new VM"
	m.save()
	ended := m.cutoverEnds(j, &j.Passes[len(j.Passes)-1], st, true, scpErr, 0, nil)
	m.save()
	if !ended {
		return errors.New(j.Detail)
	}
	return nil
}

// lastSteps: what starts the new VM at the end of such a cutover (nil: nothing
// does), or why that end cannot be reached now. Known before the source is told
// to go off. m.mu held.
func (m *Manager) lastSteps(j *Job) (dest.Starter, error) {
	st := m.starterFor(j)
	switch {
	case len(j.Passes) == 0:
		return nil, errors.New("this machine has no final copy to go on from")
	case st == nil && j.StartDest:
		return nil, errors.New("the destination cannot start the new VM: start it on the platform")
	case st == nil:
		if _, err := m.driverFor(j); err != nil {
			return nil, needsDest(err)
		}
	}
	return st, nil
}

func needsDest(err error) error {
	return fmt.Errorf("the last steps of the cutover need the destination, and hcimig cannot use it now: %w. Nothing was done to the source", err)
}

// startAnyway is the action "start-anyway": a hand-over that failed is
// left for later and the rest of the cutover runs now (what was chosen for
// the source, then the start), so a night's cutover does not wait for a
// quota somebody else has to raise. m.mu held.
func (m *Manager) startAnyway(j *Job) error {
	if j.SCP == nil || !j.SCP.Pending || j.State != "done" {
		return errors.New("only a cutover whose hand-over to SCP failed waits to be started")
	}
	where := startedWhere(j)
	stale := m.noteFinalAge(j, "start-anyway")
	if err := m.handOverGoesOn(j, errors.New(orText(j.SCP.Error, "the hand-over failed"))); err != nil {
		return err
	}
	j.Detail = fmt.Sprintf("cut over and started %s; not yet placed in SCP: hand over again when SCP can take it", where)
	if stale != "" {
		j.Detail += ". Note: " + stale
	}
	j.logStep(trace.Warn, "power.dest-on", trace.PhOK, j.Detail, nil)
	m.save()
	return nil
}

// scpRestarted: a hand-over the manager's restart interrupted. The VM was
// switched to its own disk already: the cutover is not repeated.
func scpRestarted(j *Job) bool {
	if j.SCP == nil || j.SCP.State != "running" {
		return false
	}
	const why = "the manager restarted during the hand-over"
	j.SCP.State, j.SCP.Error = "failed", why
	if j.State == "done" && !j.SCP.Pending {
		handOverLater(j, why) // a later try, the new VM runs
		return true
	}
	j.State, j.SCP.Pending = "done", true
	j.Detail = fmt.Sprintf("cut over; not yet in %s: %s. The new VM is ready but not started, and %s", handOverTo(j), why, handOverSrc(j))
	j.logf("%s", j.Detail)
	return true
}

func orText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
