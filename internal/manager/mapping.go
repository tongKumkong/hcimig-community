package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"hcimig/internal/dest"
)

// Target says where a machine goes: a destination (and its datastore and
// networks), and for an SCP resource pool the tenant, group and networks
// it is handed to at the cutover (scpjob.go). Rules, site defaults, a job
// request and the job itself use this shape (docs/api-reference.md, "Mappings").
type Target struct {
	Destination  string            `json:"destination,omitempty"`
	Datastore    string            `json:"datastore,omitempty"`
	Pool         string            `json:"pool,omitempty"`
	Tenant       string            `json:"tenant,omitempty"`
	Group        string            `json:"group,omitempty"`
	CreateGroup  bool              `json:"create_group,omitempty"`
	StorageClass string            `json:"storage_class,omitempty"`
	SCP          string            `json:"scp,omitempty"`
	Networks     map[string]string `json:"networks,omitempty"`
	Cards        []CardTarget      `json:"cards,omitempty"`
	// Set when resolved.
	Rule       string `json:"rule,omitempty"`
	PoolName   string `json:"pool_name,omitempty"`
	TenantName string `json:"tenant_name,omitempty"`
	GroupName  string `json:"group_name,omitempty"`
	// NetworkNames: for an SCP rule, the name of each destination network
	// of Networks (same keys), as SCP shows it.
	NetworkNames map[string]string `json:"network_names,omitempty"`
}

// CardTarget is where one network card of the new VM goes.
type CardTarget struct {
	SourceNetwork string `json:"source_network,omitempty"`
	Network       string `json:"network,omitempty"`
	IP            string `json:"ip,omitempty"`
	Label         string `json:"label,omitempty"`
}

func (t *Target) clone() *Target {
	if t == nil {
		return nil
	}
	c := *t
	if t.Networks != nil {
		c.Networks = map[string]string{}
		for k, v := range t.Networks {
			c.Networks[k] = v
		}
	}
	if t.NetworkNames != nil {
		c.NetworkNames = map[string]string{}
		for k, v := range t.NetworkNames {
			c.NetworkNames[k] = v
		}
	}
	c.Cards = append([]CardTarget(nil), t.Cards...)
	return &c
}

// empty: the target says nothing.
// errNeedsPool: see resolveTarget.
var errNeedsPool = errors.New("a tenant or a VM group is a place in SCP and needs the resource pool as well: name the pool, or leave tenant and group out to make the VM on the HCI itself")

// Words: where the target puts a machine, for the log and the command line.
func (t *Target) Words() string {
	if t == nil {
		return ""
	}
	var p []string
	add := func(what string, names ...string) {
		for _, n := range names {
			if n != "" {
				p = append(p, what+n)
				return
			}
		}
	}
	add("", t.Destination)
	add("datastore ", t.Datastore)
	add("resource pool ", t.PoolName, t.Pool)
	add("tenant ", t.TenantName, t.Tenant)
	add("VM group ", t.GroupName, t.Group)
	add("storage class ", t.StorageClass)
	for _, c := range t.Cards {
		n := orUnknown(firstOf(c.Label, c.Network))
		if c.IP != "" {
			n += " with IP " + c.IP
		}
		p = append(p, "network "+n)
	}
	var from []string
	for k := range t.Networks {
		from = append(from, k)
	}
	sort.Strings(from)
	for _, k := range from {
		p = append(p, fmt.Sprintf("network %s for %s", firstOf(t.NetworkNames[k], t.Networks[k]), k))
	}
	return strings.Join(p, ", ")
}

func (t *Target) empty() bool {
	return t == nil || (t.Destination == "" && t.Datastore == "" && t.Pool == "" && len(t.Networks) == 0 && len(t.Cards) == 0)
}

// MappingMatch: every field given must match; empty ones match anything.
type MappingMatch struct {
	Site       string `json:"site,omitempty"`
	Connection string `json:"connection,omitempty"`
	Cluster    string `json:"cluster,omitempty"`
	Host       string `json:"host,omitempty"`
	Folder     string `json:"folder,omitempty"`
	Network    string `json:"network,omitempty"`
	Name       string `json:"name,omitempty"` // pattern with * and ?
	// Tag, Attribute: what people wrote about the VM on the source
	// platform (handoff.go). Tag: "category=name" or just "name" (a tag of
	// that name in any category). Attribute: "name=value", or just "name"
	// (the VM has that custom attribute, whatever its value). * and ? in
	// either part; upper and lower case are the same. A machine whose
	// platform gave no tags or attributes matches no such rule.
	Tag       string `json:"tag,omitempty"`
	Attribute string `json:"attribute,omitempty"`
}

// wildMatch: s against a pattern with * (any run of characters) and ?
// (any one), upper and lower case the same. Unlike path.Match, * also
// passes a slash: tag and attribute values may hold one.
func wildMatch(pat, s string) bool {
	p, t := []rune(strings.ToLower(pat)), []rune(strings.ToLower(s))
	pi, ti, star, mark := 0, 0, -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]):
			pi++
			ti++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, ti
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			ti = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// pairMatch: one "key=value" of a machine against a rule's "key=value" or
// "value"/"key" alone (keyOnly: the part given alone is the key, as for an
// attribute; otherwise the value, as for a tag's name).
func pairMatch(want, have string, keyOnly bool) bool {
	hk, hv := have, ""
	if i := strings.IndexByte(have, '='); i >= 0 {
		hk, hv = have[:i], have[i+1:]
	} else if !keyOnly {
		hk, hv = "", have
	}
	i := strings.IndexByte(want, '=')
	if i < 0 {
		if keyOnly {
			return wildMatch(strings.TrimSpace(want), hk)
		}
		return wildMatch(strings.TrimSpace(want), hv)
	}
	return wildMatch(strings.TrimSpace(want[:i]), hk) && wildMatch(strings.TrimSpace(want[i+1:]), hv)
}

// MappingRule is one rule: the first that matches wins.
type MappingRule struct {
	Name   string       `json:"name"`
	Note   string       `json:"note,omitempty"`
	Match  MappingMatch `json:"match"`
	Target Target       `json:"target"`
	// AppGroup, AppTier: a machine this rule matches first goes into this
	// application group, at this place of its start order, when it is
	// added without a group of its own (appgroup.go). "" = none.
	AppGroup string `json:"app_group,omitempty"`
	AppTier  int    `json:"app_tier,omitempty"`
}

// groupOf: the application group the rules give a machine: that of the
// first rule that matches it ("" when that rule names none).
func (mp *Mappings) groupOf(o *Origin, name string) (group string, tier int, rule string) {
	if mp == nil {
		return "", 0, ""
	}
	for _, r := range mp.Rules {
		if r.matches(o, name) {
			return r.AppGroup, r.AppTier, r.Name
		}
	}
	return "", 0, ""
}

// Mappings: the rules in order and the defaults per site ("*": every site).
type Mappings struct {
	Version  int                `json:"version"`
	Rules    []*MappingRule     `json:"rules"`
	Defaults map[string]*Target `json:"defaults,omitempty"`
}

func (mp *Mappings) any() bool { return mp != nil && (len(mp.Rules) > 0 || len(mp.Defaults) > 0) }

// matches says whether a machine with this origin and name is one of the
// rule's.
func (r *MappingRule) matches(o *Origin, name string) bool {
	if o == nil {
		o = &Origin{}
	}
	mt := r.Match
	eq := func(want, have string) bool { return want == "" || strings.EqualFold(want, have) }
	if !eq(mt.Site, o.Site) || !eq(mt.Connection, o.Connection) || !eq(mt.Cluster, o.Cluster) || !eq(mt.Host, o.Host) {
		return false
	}
	if f := strings.Trim(mt.Folder, "/"); f != "" {
		have := strings.Trim(o.Folder, "/")
		if !strings.EqualFold(have, f) && !strings.HasPrefix(strings.ToLower(have), strings.ToLower(f)+"/") {
			return false
		}
	}
	if mt.Network != "" {
		found := false
		for _, n := range o.Networks {
			if strings.EqualFold(n, mt.Network) {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	if mt.Name != "" {
		ok, err := path.Match(strings.ToLower(mt.Name), strings.ToLower(name))
		if err != nil || !ok {
			return false
		}
	}
	if mt.Tag != "" {
		found := false
		for _, tg := range o.Tags {
			found = found || pairMatch(mt.Tag, tg, false)
		}
		if !found {
			return false
		}
	}
	if mt.Attribute != "" {
		found := false
		for k, v := range o.Attrs {
			found = found || pairMatch(mt.Attribute, k+"="+v, true)
		}
		if !found {
			return false
		}
	}
	return true
}

// pick applies the rules and defaults to one machine: the target (a copy)
// and what chose it; nil when nothing does.
func (mp *Mappings) pick(o *Origin, name string) (*Target, string) {
	if t, rule := mp.pickRule(o, name); t != nil {
		return t, rule
	}
	return mp.pickDefault(o)
}

var ruleLabelRE = regexp.MustCompile(`^rule (.*) \(\d+ of \d+\)$`)

// ruleName: the name of the rule in a target's label ("rule web (1 of 3)"
// is "web"): the same after the rules are put in another order. Other
// labels (a default, the wave's target) as they are.
func ruleName(label string) string {
	if m := ruleLabelRE.FindStringSubmatch(label); m != nil {
		return m[1]
	}
	return label
}

// pickRule: the first rule that matches.
func (mp *Mappings) pickRule(o *Origin, name string) (*Target, string) {
	if mp == nil {
		return nil, ""
	}
	for i, r := range mp.Rules {
		if r.matches(o, name) {
			t := r.Target.clone()
			return t, fmt.Sprintf("rule %s (%d of %d)", r.Name, i+1, len(mp.Rules))
		}
	}
	return nil, ""
}

// pickDefault: the default of the origin's site, else of every site.
func (mp *Mappings) pickDefault(o *Origin) (*Target, string) {
	if mp == nil {
		return nil, ""
	}
	site := ""
	if o != nil {
		site = o.Site
	}
	for k, t := range mp.Defaults {
		if site != "" && strings.EqualFold(k, site) && !t.empty() {
			return t.clone(), "default for site " + site
		}
	}
	if t := mp.Defaults["*"]; !t.empty() {
		return t.clone(), "default for every site"
	}
	return nil, ""
}

// validate checks the rules against what is configured. m.mu held.
func (m *Manager) validateMappings(mp *Mappings) error {
	seen := map[string]bool{}
	check := func(what string, t *Target) error {
		if t.Destination != "" && m.Dests[t.Destination] == nil {
			return fmt.Errorf("%s: destination %q is not configured", what, t.Destination)
		}
		if t.SCP != "" {
			if c := m.Conns[t.SCP]; c == nil || c.Kind != "scp" {
				return fmt.Errorf("%s: there is no SCP connection called %q", what, t.SCP)
			}
		}
		if (t.Tenant != "" || t.Group != "") && t.Pool == "" {
			return fmt.Errorf("%s: a tenant or group needs the SCP pool (pool)", what)
		}
		if len(t.Cards) > 0 {
			return fmt.Errorf("%s: a rule gives networks per source network (networks), not cards", what)
		}
		return nil
	}
	for i, r := range mp.Rules {
		if r == nil {
			return fmt.Errorf("rule %d is empty", i+1)
		}
		r.Name = strings.TrimSpace(r.Name)
		if r.Name == "" {
			return fmt.Errorf("rule %d has no name", i+1)
		}
		if seen[strings.ToLower(r.Name)] {
			return fmt.Errorf("there are two rules called %q", r.Name)
		}
		seen[strings.ToLower(r.Name)] = true
		if r.Match.Name != "" {
			if _, err := path.Match(r.Match.Name, ""); err != nil {
				return fmt.Errorf("rule %s: the name pattern %q is not valid", r.Name, r.Match.Name)
			}
		}
		r.Match.Tag, r.Match.Attribute = strings.TrimSpace(r.Match.Tag), strings.TrimSpace(r.Match.Attribute)
		for what, v := range map[string]string{"tag": r.Match.Tag, "attribute": r.Match.Attribute} {
			if i := strings.IndexByte(v, '='); i >= 0 && (strings.TrimSpace(v[:i]) == "" || strings.TrimSpace(v[i+1:]) == "") {
				return fmt.Errorf("rule %s: the %s %q has an empty side: write it as name=value (* for any)", r.Name, what, v)
			}
		}
		if r.AppGroup = strings.TrimSpace(r.AppGroup); r.AppGroup == "" {
			r.AppTier = 0
		} else if !appGroupName.MatchString(r.AppGroup) || r.AppTier < 0 || r.AppTier > appGroupMaxTier {
			return fmt.Errorf("rule %s: an application group needs a name of letters, digits, . _ - (at most 64, no spaces) and a tier from 1 to %d", r.Name, appGroupMaxTier)
		}
		if r.Target.empty() {
			return fmt.Errorf("rule %s says nowhere to go: give a destination, datastore, pool or networks", r.Name)
		}
		r.Target.Rule, r.Target.PoolName, r.Target.TenantName, r.Target.GroupName, r.Target.NetworkNames = "", "", "", "", nil
		if err := check("rule "+r.Name, &r.Target); err != nil {
			return err
		}
	}
	for site, t := range mp.Defaults {
		if t == nil || t.empty() {
			delete(mp.Defaults, site)
			continue
		}
		if err := check("the default for "+orDash(site), t); err != nil {
			return err
		}
	}
	return nil
}

// scpRuleTargets: every rule and default with an SCP pool names its SCP
// connection (required once there are several; filled in when there is
// one) and is stored by id: pool, tenant, group and networks given by
// name are turned into SCP's ids, their names kept as *_name. m.mu held; a
// *needSCP error when SCP's figures must be read first.
func (m *Manager) scpRuleTargets(mp *Mappings) error {
	var scps []string
	for _, c := range m.Conns {
		if c.Kind == "scp" {
			scps = append(scps, c.Name)
		}
	}
	scps = sortedStrings(scps)
	one := func(what string, t *Target) error {
		if t == nil || t.Pool == "" {
			return nil
		}
		if t.SCP = m.scpNamed(t); t.SCP == "" {
			switch len(scps) {
			case 0:
				return fmt.Errorf("%s: an SCP pool needs an SCP connection: add one first (Connections, kind scp)", what)
			case 1:
				t.SCP = scps[0]
			default:
				return fmt.Errorf("%s: there are %d SCP connections (%s): say which one this rule uses (scp)", what, len(scps), strings.Join(scps, ", "))
			}
		}
		c := m.Conns[t.SCP]
		if c == nil || c.Kind != "scp" {
			return fmt.Errorf("%s: there is no SCP connection called %q (there are: %s)", what, t.SCP, orText(strings.Join(scps, ", "), "none"))
		}
		inv := m.scpc.inventory(c.Name)
		if inv == nil {
			return &needSCP{conn: c.Name}
		}
		if inv.Err != "" && len(inv.Pools) == 0 {
			return &needSCP{conn: c.Name}
		}
		pool, ok := findPool(inv, t.Pool)
		if !ok {
			return fmt.Errorf("%s: SCP %s has no resource pool %q", what, c.Name, t.Pool)
		}
		t.Pool, t.PoolName = pool.ID, pool.Name
		tenantName := "admin"
		if t.Tenant != "" {
			tn, err := findTenant(inv, t.Tenant)
			if err != nil {
				return fmt.Errorf("%s: SCP %s %v", what, c.Name, err)
			}
			t.Tenant, t.TenantName, tenantName = tn.ID, tn.Name, tn.Name
		}
		if t.Group == "" && len(t.Networks) == 0 {
			return nil
		}
		pl := m.scpc.place(c.Name, t.Tenant, pool.ID)
		if pl == nil || pl.Err != "" {
			return &needSCP{conn: c.Name, tenant: t.Tenant, pool: pool.ID}
		}
		if t.Group != "" {
			found := false
			for _, g := range pl.Groups {
				if g.ID == t.Group || strings.EqualFold(g.Name, t.Group) {
					t.Group, t.GroupName, found = g.ID, g.Name, true
					break
				}
			}
			if !found && !t.CreateGroup {
				return fmt.Errorf("%s: tenant %s has no group %q in resource pool %s: choose one of its groups, or let hcimig create it (create_group)", what, tenantName, t.Group, pool.Name)
			}
			if !found {
				t.GroupName = t.Group // made at the cutover, by this name
			}
		}
		if len(t.Networks) > 0 {
			t.NetworkNames = map[string]string{}
			for src, v := range t.Networks {
				n, ok := findNetwork(pl.Networks, v)
				if !ok {
					return fmt.Errorf("%s: network %q (for %s) is not one of tenant %s's networks in pool %s (%s)", what, v, orText(src, "every other network"), tenantName, pool.Name, orText(netLabels(pl.Networks), "it has none"))
				}
				t.Networks[src], t.NetworkNames[src] = netRef(n), n.Label()
			}
		}
		return nil
	}
	for _, r := range mp.Rules {
		if err := one("rule "+r.Name, &r.Target); err != nil {
			return err
		}
	}
	for site, t := range mp.Defaults {
		if err := one("the default for "+orDash(site), t); err != nil {
			return err
		}
	}
	return nil
}

func orDash(s string) string {
	if s == "*" {
		return "every site"
	}
	return "site " + s
}

// resolveTarget decides where a machine goes and completes the target:
// given (the request's target and destination) wins, then the rules, the
// defaults, and the one real destination. nics are the new VM's cards
// (their Network is the source's network), o its origin. Returns nil
// target only for a plain destination with nothing else to say (dst).
// m.mu held; SCP figures come from the cache (a *needSCP error asks the
// caller to read them first). a: the account asking (nil: an admin); an
// SCP target must name a tenant in its scope before anything SCP says
// about the target is looked at (scpTargetInScope). With an error of SCP's
// about the rest of the target, dst is the pool's destination all the same.
func (m *Manager) resolveTarget(mp *Mappings, given *Target, destination string, o *Origin, name string, nics []dest.NICSpec, waveT *Target, a *Account) (t *Target, dst string, err error) {
	if given != nil && given.Pool == "" && (given.Tenant != "" || given.Group != "" || given.CreateGroup) {
		return nil, "", errNeedsPool
	}
	switch {
	case !given.empty():
		t = given.clone()
		if destination != "" && t.Destination != "" && t.Destination != destination {
			return nil, "", fmt.Errorf("destination %q and target destination %q differ: give one", destination, t.Destination)
		}
		if t.Destination == "" {
			t.Destination = destination
		}
		if t.Rule == "" {
			t.Rule = "given"
		}
	case destination != "":
		return nil, destination, nil
	default:
		var rule string
		if t, rule = mp.pickRule(o, name); t != nil {
			t.Rule = rule
			break
		}
		if !waveT.empty() {
			t = waveT.clone()
			t.Rule = "the wave's target"
			break
		}
		if t, rule = mp.pickDefault(o); t != nil {
			t.Rule = rule
			break
		}
		d, err := m.defaultDestination()
		if err != nil {
			if mp.any() {
				return nil, "", errors.New("no rule matches and " + err.Error())
			}
			return nil, "", err
		}
		return nil, d, nil
	}
	if t.Pool != "" {
		if err := m.scpTargetInScope(a, t); err != nil {
			return nil, "", err
		}
		if err := m.scpComplete(t, nics); err != nil {
			return nil, t.Destination, err
		}
	} else {
		// A tenant or a VM group is a place in SCP, reached through a
		// resource pool. Without the pool the VM is made on the HCI
		// directly and they were dropped without a word (the lab,
		// 2026-12-05).
		if t.Tenant != "" || t.Group != "" || t.CreateGroup {
			return nil, "", errNeedsPool
		}
		if t.Destination == "" {
			d, err := m.defaultDestination()
			if err != nil {
				return nil, "", err
			}
			t.Destination = d
		}
		t.Cards = cardsFor(t, nics, o)
	}
	if m.Dests[t.Destination] == nil {
		return nil, "", fmt.Errorf("destination %q is not configured", t.Destination)
	}
	return t, t.Destination, nil
}

// cardsFor turns the per-source-network map into one entry per card
// (given cards are kept, as many as the VM has).
func cardsFor(t *Target, nics []dest.NICSpec, o *Origin) []CardTarget {
	n := len(nics)
	if n == 0 {
		n = 1
	}
	out := make([]CardTarget, n)
	for i := range out {
		src := ""
		if i < len(nics) {
			src = nics[i].Network
		}
		if src == "" && o != nil && i < len(o.Networks) {
			src = o.Networks[i]
		}
		out[i].SourceNetwork = src
		if i < len(t.Cards) {
			out[i].Network, out[i].IP = t.Cards[i].Network, t.Cards[i].IP
			continue
		}
		if v, ok := lookupFold(t.Networks, src); ok && src != "" {
			out[i].Network = v
		} else if v, ok := t.Networks["*"]; ok {
			out[i].Network = v
		}
	}
	return out
}

func lookupFold(m map[string]string, k string) (string, bool) {
	if v, ok := m[k]; ok {
		return v, true
	}
	for kk, v := range m {
		if strings.EqualFold(kk, k) {
			return v, true
		}
	}
	return "", false
}

// targetParams: what a job's target changes in its destination's
// parameters (the datastore, the HCI networks per card). An SCP target's
// networks are applied at the cutover, not here.
func targetParams(t *Target, params map[string]string) {
	if t == nil {
		return
	}
	if t.Datastore != "" {
		params["storage"] = t.Datastore
	}
	if t.Pool != "" {
		return
	}
	var nets []string
	any := false
	for _, c := range t.Cards {
		nets = append(nets, c.Network)
		any = any || c.Network != ""
	}
	if any {
		params["networks"] = strings.Join(nets, "\n")
	}
}

// ---------------------------------------------------------------------------
// HTTP

// hMappings: GET and PUT /api/mappings.
func (m *Manager) hMappings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		m.mu.Lock()
		out := m.mappingsView()
		b, err := json.Marshal(out)
		m.mu.Unlock()
		if err != nil {
			fail(w, 500, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	case http.MethodPut:
		var in Mappings
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		// SCP targets are stored by id: names are looked up in SCP's
		// figures, read first when not cached (the lock is not held
		// while SCP is read).
		readSCP := true
		for round := 0; ; round++ {
			m.mu.Lock()
			err := m.validateMappings(&in)
			if err == nil && readSCP {
				err = m.scpRuleTargets(&in)
			}
			var ns *needSCP
			if !errors.As(err, &ns) {
				if err != nil {
					m.mu.Unlock()
					fail(w, 400, err)
					return
				}
				break // m.mu held
			}
			m.mu.Unlock()
			if round >= 4 || m.scpFetch(ns) != nil {
				readSCP = false // SCP cannot be read now: stored as written, resolved when used
			}
		}
		cur := 0
		if m.Mappings != nil {
			cur = m.Mappings.Version
		}
		if in.Version != cur {
			m.mu.Unlock()
			writeJSON(w, 409, map[string]interface{}{"error": fmt.Sprintf("the rules were changed meanwhile (version %d, you sent %d): read them again", cur, in.Version), "version": cur})
			return
		}
		in.Version = cur + 1
		m.Mappings = &in
		m.save()
		out := m.mappingsView()
		b, _ := json.Marshal(out)
		m.mu.Unlock()
		m.audit(r, "mappings.set", "", map[string]interface{}{"version": in.Version, "rules": len(in.Rules), "defaults": len(in.Defaults)})
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	default:
		wrongMethod(w, "GET or PUT")
	}
}

// mappingsView is never nil-shaped. m.mu held.
func (m *Manager) mappingsView() *Mappings {
	if m.Mappings == nil {
		return &Mappings{Rules: []*MappingRule{}, Defaults: map[string]*Target{}}
	}
	out := *m.Mappings
	if out.Rules == nil {
		out.Rules = []*MappingRule{}
	}
	if out.Defaults == nil {
		out.Defaults = map[string]*Target{}
	}
	return &out
}

// ResolveReq is the body of POST /api/mappings/resolve.
type ResolveReq struct {
	Connection string        `json:"connection,omitempty"`
	Refs       []string      `json:"refs,omitempty"`
	Select     *BatchSelect  `json:"select,omitempty"`
	Selects    []BatchSelect `json:"selects,omitempty"`
	Nodes      []string      `json:"nodes,omitempty"`
	Mappings   *Mappings     `json:"mappings,omitempty"`
	Target     *Target       `json:"target,omitempty"` // what a batch's setup would give
	Wave       string        `json:"wave,omitempty"`   // the wave's target applies after the rules
}

type resolveNeed struct {
	CPUs     int   `json:"cpus"`
	MemoryMB int64 `json:"memory_mb"`
	DiskMB   int64 `json:"disk_mb"`
}

type resolveItem struct {
	Ref    string      `json:"ref,omitempty"`
	Name   string      `json:"name"`
	Node   string      `json:"node,omitempty"`
	Origin *Origin     `json:"origin,omitempty"`
	Rule   string      `json:"rule"`
	Target *Target     `json:"target"`
	Need   resolveNeed `json:"need"`
	// Off: it is switched off, and its new VM is left off too with off_stays_off.
	Off      bool     `json:"off,omitempty"`
	Problems []string `json:"problems"`
	// Networks: each card's source network and where it goes, also when
	// the target as a whole could not be resolved (round 5).
	Networks []resolveCard `json:"networks"`
	Unmapped int           `json:"unmapped_cards"`
	nics     []dest.NICSpec
	diskMB   []int64
}

type resolveCapacity struct {
	Known        bool       `json:"known"`
	Checked      *time.Time `json:"checked,omitempty"`
	MemoryFreeMB int64      `json:"memory_free_mb,omitempty"`
	DiskFreeMB   int64      `json:"disk_free_mb,omitempty"`
	Fits         bool       `json:"fits"`
	Note         string     `json:"note,omitempty"`
}

type resolveQuota struct {
	Fits bool   `json:"fits"`
	Text string `json:"text,omitempty"`
}

type resolveTotal struct {
	Destination  string          `json:"destination"`
	Pool         string          `json:"pool,omitempty"`
	Tenant       string          `json:"tenant,omitempty"`
	TenantName   string          `json:"tenant_name,omitempty"`
	StorageClass string          `json:"storage_class,omitempty"`
	Machines     int             `json:"machines"`
	CPUs         int             `json:"cpus"`
	MemoryMB     int64           `json:"memory_mb"`
	DiskMB       int64           `json:"disk_mb"`
	Capacity     resolveCapacity `json:"capacity"`
	Quota        *resolveQuota   `json:"quota"`
	scp          string
	class        string
	need         []scpNeedItem
}

// resolveCard is one network card of a machine in a dry run.
type resolveCard struct {
	Card          int    `json:"card"` // from 1
	SourceNetwork string `json:"source_network"`
	Network       string `json:"network,omitempty"` // the destination network (an id or ref for SCP)
	Label         string `json:"label,omitempty"`   // SCP: its name and kind
	Mapped        bool   `json:"mapped"`
	Text          string `json:"text,omitempty"` // "not mapped" when no rule says where it goes
}

// rawTarget is the target resolveTarget starts from (the request's, a
// rule's, the wave's or a site default), not checked or completed. m.mu
// held.
func rawTarget(mp *Mappings, given *Target, o *Origin, name string, waveT *Target) *Target {
	if !given.empty() {
		return given
	}
	if t, _ := mp.pickRule(o, name); t != nil {
		return t
	}
	if !waveT.empty() {
		return waveT
	}
	t, _ := mp.pickDefault(o)
	return t
}

// cardViews: per card, the source network and the destination network,
// from a resolved target's cards or, when it could not be resolved, from
// the raw target's map.
func cardViews(t *Target, nics []dest.NICSpec, o *Origin) ([]resolveCard, int) {
	var cards []CardTarget
	if t != nil && len(t.Cards) > 0 {
		cards = t.Cards
	} else {
		if t == nil {
			t = &Target{}
		}
		cards = cardsFor(t, nics, o)
	}
	out := make([]resolveCard, len(cards))
	n := 0
	for i, c := range cards {
		out[i] = resolveCard{Card: i + 1, SourceNetwork: c.SourceNetwork, Network: c.Network, Label: c.Label, Mapped: c.Network != ""}
		if !out[i].Mapped {
			out[i].Text = "not mapped"
			n++
		}
	}
	return out, n
}

// hResolve: POST /api/mappings/resolve, a dry run.
func (m *Manager) hResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var req ResolveReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&req); err != nil {
		fail(w, 400, err)
		return
	}
	var items []*resolveItem
	a := acctOf(r)
	limited := a != nil && a.Role != RoleAdmin
	if limited && req.Mappings != nil {
		fail(w, 403, fmt.Errorf("your account %s may not try other mapping rules", a.Name))
		return
	}
	if req.Connection != "" {
		m.mu.Lock()
		c := m.Conns[req.Connection]
		if c != nil && limited && !m.connIn(a, c.Name) {
			c = nil
		}
		m.mu.Unlock()
		if c == nil {
			fail(w, 404, fmt.Errorf("no connection called %q", req.Connection))
			return
		}
		l, err := m.listConn(c, listMaxAge)
		if err != nil {
			failKind(w, err)
			return
		}
		add := func(v *vmRow) {
			it := &resolveItem{Ref: v.Ref, Name: v.Name, Origin: v.Origin.lean(), Need: resolveNeed{CPUs: v.CPUs, MemoryMB: v.MemoryMB, DiskMB: v.DiskBytes >> 20},
				Off: c.Kind != "hci" && powerSays(v.Power) == "off"} // (a VM of an HCI has to be off to be read)
			if it.Origin == nil {
				it.Origin = &Origin{Connection: c.Name}
			}
			for _, n := range it.Origin.Networks {
				it.nics = append(it.nics, dest.NICSpec{Network: n})
			}
			it.diskMB = []int64{it.Need.DiskMB}
			items = append(items, it)
		}
		sels := req.Selects
		if req.Select != nil {
			sels = append([]BatchSelect{*req.Select}, sels...)
		}
		if len(req.Refs) == 0 && len(sels) == 0 {
			fail(w, 400, errors.New("give refs, select or selects with the connection"))
			return
		}
		seen := map[string]bool{}
		for _, ref := range req.Refs {
			if seen[ref] {
				continue
			}
			seen[ref] = true
			if i, ok := l.byRef[ref]; ok {
				add(&l.Rows[i])
			} else {
				items = append(items, &resolveItem{Ref: ref, Problems: []string{fmt.Sprintf("not in the list of %s", c.Name)}})
			}
		}
		fs := make([]vmFilter, 0, len(sels))
		for _, s := range sels {
			if s == (BatchSelect{}) {
				fail(w, 400, errors.New("a scope in selects is empty: name a datacenter, cluster, host, folder, q or power, or say all"))
				return
			}
			fs = append(fs, s.filter())
		}
		for i := range l.Rows {
			if seen[l.Rows[i].Ref] {
				continue
			}
			for k := range fs {
				if fs[k].match(&l.Rows[i], "") {
					seen[l.Rows[i].Ref] = true
					add(&l.Rows[i])
					break
				}
			}
		}
	}
	m.mu.Lock()
	for _, id := range req.Nodes {
		n := m.Nodes[id]
		if n != nil && limited && (n.Origin == nil || !m.connIn(a, n.Origin.Connection)) {
			n = nil
		}
		if n == nil || n.Machine == nil {
			items = append(items, &resolveItem{Node: id, Problems: []string{"no such source"}})
			continue
		}
		m.nodeOrigin(n)
		// What the default gives: software RAID as plain disks.
		spec := dest.SpecFor(jobMachine(&Job{Plain: n.Machine.Plain.HasChanges(), CardsLeft: cardsLeftOf(n.Machine)}, n.Machine), n.Name, false)
		it := &resolveItem{Node: id, Name: n.Name, Origin: n.Origin.lean(), nics: spec.NICs, diskMB: spec.DiskMB,
			Need: resolveNeed{CPUs: spec.CPUs, MemoryMB: spec.MemoryMB}, Off: canBeFoundOff(n) && m.srcKnownOff(&Job{SourceNode: id})}
		for _, d := range spec.DiskMB {
			it.Need.DiskMB += d
		}
		items = append(items, it)
	}
	mp := m.Mappings
	var waveT *Target
	if req.Wave != "" {
		wv := m.Waves[req.Wave]
		if limited && !listHas(a.Scope.Waves, req.Wave) {
			wv = nil
		}
		if wv == nil {
			m.mu.Unlock()
			fail(w, 400, fmt.Errorf("there is no wave called %q", req.Wave))
			return
		}
		waveT = wv.Target
	}
	if req.Mappings != nil {
		if err := m.validateMappings(req.Mappings); err != nil {
			m.mu.Unlock()
			fail(w, 400, err)
			return
		}
		mp = req.Mappings
	}
	m.mu.Unlock()
	if len(items) == 0 {
		fail(w, 400, errors.New("nothing to resolve: give connection with refs or select, or nodes"))
		return
	}
	// The SCP figures the targets need are read first (cached 10 min).
	for round := 0; round < 3; round++ {
		var need *needSCP
		m.mu.Lock()
		for _, it := range items {
			if it.Name == "" && it.Origin == nil {
				continue
			}
			_, _, err := m.resolveTarget(mp, req.Target, "", it.Origin, it.Name, it.nics, waveT, a)
			if ns := (*needSCP)(nil); errors.As(err, &ns) {
				need = ns
				break
			}
		}
		m.mu.Unlock()
		if need == nil {
			break
		}
		if err := m.scpFetch(need); err != nil {
			break // said per item below
		}
	}
	m.mu.Lock()
	totals := map[string]*resolveTotal{}
	var keys []string
	unmatched := 0
	for _, it := range items {
		if it.Problems == nil {
			it.Problems = []string{}
		}
		if it.Networks == nil {
			it.Networks = []resolveCard{}
		}
		if len(it.Problems) > 0 {
			unmatched++
			continue
		}
		t, d, err := m.resolveTarget(mp, req.Target, "", it.Origin, it.Name, it.nics, waveT, a)
		if err != nil {
			it.Networks, it.Unmapped = cardViews(rawTarget(mp, req.Target, it.Origin, it.Name, waveT).clone(), it.nics, it.Origin)
			it.Problems = append(it.Problems, err.Error())
			unmatched++
			continue
		}
		it.Networks, it.Unmapped = cardViews(t, it.nics, it.Origin)
		if t == nil {
			t = &Target{Destination: d, Rule: "the only destination"}
		}
		if limited {
			if err := m.mayUse(a, &Job{Target: t, Destination: d}, &Node{Origin: it.Origin}); err != nil {
				it.Problems = append(it.Problems, err.Error())
				unmatched++
				continue
			}
		}
		it.Target, it.Rule = t, t.Rule
		k := t.Destination + "\x00" + t.Pool + "\x00" + t.Tenant + "\x00" + t.StorageClass
		tt := totals[k]
		if tt == nil {
			tt = &resolveTotal{Destination: t.Destination, Pool: t.Pool, Tenant: t.Tenant, TenantName: t.TenantName, StorageClass: t.StorageClass, scp: t.SCP, class: t.StorageClass}
			totals[k] = tt
			keys = append(keys, k)
		}
		tt.Machines++
		cores := m.takesCores(t.Destination, it.Need.CPUs)
		tt.CPUs += cores
		tt.MemoryMB += it.Need.MemoryMB
		tt.DiskMB += it.Need.DiskMB
		if t.Pool != "" {
			tt.need = append(tt.need, scpNeedItem{cores: cores, memMB: it.Need.MemoryMB, diskMB: it.Need.DiskMB})
		}
	}
	sort.Strings(keys)
	out, off := []*resolveTotal{}, 0
	for _, it := range items {
		if it.Off && it.Target != nil && len(it.Problems) == 0 {
			off++
		}
	}
	for _, k := range keys {
		tt := totals[k]
		tt.Capacity = m.capacityFor(tt.Destination, tt.MemoryMB, tt.DiskMB)
		if tt.Pool != "" && tt.Tenant != "" {
			ok, text := m.scpQuotaFor(tt.scp, tt.Tenant, tt.Pool, tt.class, tt.need, "", fmt.Sprintf("%d machines here", tt.Machines))
			tt.Quota = &resolveQuota{Fits: ok, Text: text}
			if !ok {
				for _, it := range items {
					if it.Target != nil && it.Target.Pool == tt.Pool && it.Target.Tenant == tt.Tenant {
						it.Problems = append(it.Problems, text)
					}
				}
			}
		}
		out = append(out, tt)
	}
	m.mu.Unlock()
	writeJSON(w, 200, map[string]interface{}{"items": items, "totals": out, "unmatched": unmatched, "off": off})
}

// capacityFor: the destination's last known room against a total. m.mu held.
func (m *Manager) capacityFor(name string, memMB, diskMB int64) resolveCapacity {
	d := m.Dests[name]
	if d == nil || d.Capacity == nil || !d.Capacity.Known {
		return resolveCapacity{}
	}
	c := d.Capacity
	rc := resolveCapacity{Known: true, Fits: true, Note: c.Note}
	at := c.Checked
	rc.Checked = &at
	if c.Cluster != nil {
		rc.MemoryFreeMB = (c.MemTotal - c.MemUsed - c.PlannedMemory) >> 20
		if memMB > rc.MemoryFreeMB {
			rc.Fits = false
		}
	}
	if c.DiskFree > 0 {
		rc.DiskFreeMB = (c.DiskFree - c.PlannedDisk) >> 20
		if diskMB > rc.DiskFreeMB {
			rc.Fits = false
		}
	}
	return rc
}
