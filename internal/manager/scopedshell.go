package manager

import (
	"encoding/json"
	"time"

	"hcimig/internal/compat"
)

// What the console of a named account (operator, read-only) starts from.
//
// The admin's console reads GET /api/state?jobs=0 (the shell). A named
// account was given only its connections, so its console knew no
// destination: it took every machine for one whose new VM a person builds
// ("You start it", "shut it down before starting the new VM", no Test
// start), offered no place to a new machine, and never asked for an install
// command (2026-12-22). The same call now answers a named account with the
// same fields, held to its scope; the whole state stays with the admins.

// scopedDest is a destination as a named account is told it: what it is and
// whether its last check was good; none of its settings.
type scopedDest struct {
	Name     string     `json:"name"`
	Driver   string     `json:"driver"`
	Checking bool       `json:"checking,omitempty"`
	Check    *leanCheck `json:"check,omitempty"`
	// SeenOnly: a machine the account sees goes there, but the account may
	// not choose it for a new one.
	SeenOnly bool `json:"seen_only,omitempty"`
}

// scopedOptions: the settings the pages of a named account speak of.
var scopedOptions = []string{"guest_tools", "restore_ip", "remove_old_tools", "address_check", "copies_per_host", "copies_per_host_max",
	"track_changes", "skip_unused", "agent_auto_update", "keep_signins", "time_zone", "answer_look"}

// scopedShell is GET /api/state?jobs=0 for a named account.
func (m *Manager) scopedShell(a *Account) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	used := map[string]bool{}
	for _, j := range m.Jobs {
		if j.Destination != "" && !used[j.Destination] && m.seesJob(a, j) {
			used[j.Destination] = true
		}
	}
	dests := []scopedDest{}
	for _, d := range sortedDests(m.Dests) {
		mine := listHas(a.Scope.Destinations, d.Name)
		if mine || used[d.Name] {
			dests = append(dests, scopedDest{Name: d.Name, Driver: d.Driver, Checking: d.checking, Check: leanReport(d.Check), SeenOnly: !mine})
		}
	}
	conns := []map[string]interface{}{}
	for _, c := range m.connView() {
		if n, _ := c["name"].(string); m.connIn(a, n) {
			conns = append(conns, c)
		}
	}
	leanConns(conns)
	all, opts := m.optionsView(), map[string]interface{}{}
	for _, k := range scopedOptions {
		if v, ok := all[k]; ok {
			opts[k] = v
		}
	}
	b, _ := json.Marshal(map[string]interface{}{"scoped": true, "nodes": []interface{}{}, "jobs": []interface{}{}, "destinations": dests, "connections": conns,
		"platforms": platformsView(), "options": opts, "now": time.Now()})
	return b
}

// seesNode: whether a named account is told of a source machine: the rule
// for its row in GET /api/machines (seesRow). Only sources: not collectors,
// Hyper-V hosts or new VMs. m.mu held.
func (m *Manager) seesNode(a *Account, n *Node) bool {
	if a == nil || a.Role == RoleAdmin {
		return true
	}
	if n.Kind != "agent" {
		return false
	}
	if j := m.Jobs[n.JobID]; n.JobID != "" && j != nil {
		return m.seesJob(a, j)
	}
	conn := n.Conn
	if conn == "" && n.Origin != nil {
		conn = n.Origin.Connection
	}
	return inScope(a, scopeKeys{owner: n.Account, conn: conn, shared: m.tenantShared},
		func(c string) bool { cc := m.Conns[c]; return cc != nil && cc.Account == a.Name })
}

// leanConns takes from connections what the shell does not carry: the lines
// of their checks and the list of the VMs being read (GET /api/connections
// has both).
func leanConns(conns []map[string]interface{}) {
	for _, c := range conns {
		if r, ok := c["check"].(*compat.Report); ok && r != nil {
			c["check"] = leanReport(r)
		}
		if b, _ := c["checking"].(bool); !b {
			delete(c, "checking")
		}
		if s, _ := c["about"].(string); s == "" {
			delete(c, "about")
		}
		if s, ok := c["sources"].([]map[string]interface{}); ok {
			c["source_count"] = len(s)
			delete(c, "sources")
		}
	}
}
