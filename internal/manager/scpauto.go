package manager

// Pools made ready through SCP by themselves (owner, 2026-12-11: "when it
// can, default to SCP"). A pool of an SCP connection that has no HCI route
// ready and no SCP destination needs exactly one choice for the SCP route:
// the network the new VMs copy on. When the admin project has exactly one
// such network in the pool there is nothing to choose, and the manager
// saves the pool's SCP destination itself, as POST .../route would with
// only that network (automatic datastore, the name scp-<pool>), marked
// "auto": "1" in its parameters. Done once when the connection was added
// (its first read of the pools) and again on "List again" (?refresh=1).
//
// Never:
//   - for a connection added before this release (Connection.AutoRoute
//     empty): a job created without a destination takes the one real
//     destination there is (defaultDestination), and a destination that
//     appears by itself would turn that into "say which";
//   - while the manager has exactly one real destination, for the same
//     reason (a pass that would make some leaves them all to the person);
//   - for a pool whose SCP destination a person removed
//     (Connection.RouteRemoved), or that has one already;
//   - when the name scp-<pool> belongs to another destination;
//   - for a connection added by an account that is not an admin (it may
//     not add destinations itself).

import (
	"fmt"
	"sort"
	"sync"

	"hcimig/internal/scp"
	"hcimig/internal/trace"
)

// autoRouteCandidate: a pool the console shows as needing someone, with no
// SCP destination.
func autoRouteCandidate(v scpPoolView) bool {
	switch v.State {
	case "needs-sign-in", "locked", "needs-destination":
		return len(v.SCPDests) == 0
	}
	return false
}

// routeRemoved: whether a person removed an SCP destination of pool.
func (c *Connection) routeRemoved(pool string) bool {
	for _, p := range c.RouteRemoved {
		if p == pool {
			return true
		}
	}
	return false
}

// noteRouteRemoved keeps pool in the list of the SCP connection named
// conn: an SCP destination of it was removed by a person. m.mu held.
func (m *Manager) noteRouteRemoved(conn, pool string) {
	c := m.Conns[conn]
	if c == nil || c.Kind != "scp" || pool == "" || c.routeRemoved(pool) {
		return
	}
	c.RouteRemoved = append(c.RouteRemoved, pool)
	sort.Strings(c.RouteRemoved)
}

// scpAutoRoutes runs the pass for one SCP connection, one at a time per
// connection (a second caller waits for the first, then looks again: the
// first may have stopped at a read that failed). first: only when the
// connection's first pass has not run yet (after the add); otherwise on
// "List again". Returns the names of the destinations it made. Not with
// m.mu held.
func (m *Manager) scpAutoRoutes(conn string, first bool) []string {
	m.scpc.mu.Lock()
	if m.scpc.auto == nil {
		m.scpc.auto = map[string]*sync.Mutex{}
	}
	mu := m.scpc.auto[conn]
	if mu == nil {
		mu = &sync.Mutex{}
		m.scpc.auto[conn] = mu
	}
	m.scpc.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	return m.scpAutoRoutesNow(conn, first)
}

func (m *Manager) scpAutoRoutesNow(conn string, first bool) []string {
	m.mu.Lock()
	c := m.Conns[conn]
	on := c != nil && c.Kind == "scp" && (c.AutoRoute == "new" || (!first && c.AutoRoute != ""))
	m.mu.Unlock()
	if !on {
		return nil
	}
	inv, err := m.scpReadInventory(conn, scpMaxAge)
	if err != nil || inv == nil {
		return nil // "new" stays: tried again at the next read of the pools
	}
	m.mu.Lock()
	c = m.Conns[conn]
	if c == nil || c.Kind != "scp" || c.AutoRoute == "" || (first && c.AutoRoute != "new") {
		m.mu.Unlock()
		return nil
	}
	// "on" once this pass is over (not before: a read of the pools that
	// comes meanwhile waits for it and answers with what it made).
	defer func() {
		m.mu.Lock()
		if c := m.Conns[conn]; c != nil && c.AutoRoute == "new" {
			c.AutoRoute = "on"
			m.save()
		}
		m.mu.Unlock()
	}()
	var cands []scp.Pool
	for _, p := range inv.Pools {
		if !c.routeRemoved(p.ID) && autoRouteCandidate(m.scpPoolState(c, inv, p)) {
			cands = append(cands, p)
		}
	}
	var real []string
	for n, d := range m.Dests {
		if d.Driver != "manual" {
			real = append(real, n)
		}
	}
	m.mu.Unlock()
	if len(cands) == 0 {
		return nil
	}
	if len(real) == 1 {
		m.tr.Event(trace.Info, "scp.route", fmt.Sprintf("SCP %s: %d pool(s) without an HCI sign-in are left for a person to set up through SCP: "+
			"this manager has one destination (%s), which a machine added without a destination goes to, and a second one made by itself would change that",
			conn, len(cands), real[0]), trace.F{"connection": conn})
		return nil
	}
	var made []string
	for _, p := range cands {
		ch, err := m.scpRouteRead(conn, p.ID)
		if err != nil {
			m.tr.Event(trace.Info, "scp.route", fmt.Sprintf("SCP %s: the choices of resource pool %s could not be read, so it is left for a person: %v", conn, p.Name, err), trace.F{"connection": conn, "pool": p.ID})
			continue
		}
		if len(ch.Networks) != 1 {
			// None: the HCI sign-in is the only way. Several: a person chooses.
			continue
		}
		net := ch.Networks[0]
		slug := slugName(ch.PoolName)
		if slug == "" {
			continue
		}
		name := "scp-" + slug
		m.mu.Lock()
		c = m.Conns[conn]
		why := ""
		switch {
		case c == nil || c.Kind != "scp":
			why = "gone"
		case c.routeRemoved(ch.Pool):
			why = "removed"
		case m.Dests[name] != nil:
			why = "the name " + name + " belongs to another destination"
		default:
			for _, d := range m.Dests {
				if d.Driver == "scp" && d.Params["connection"] == conn && d.Params["pool"] == ch.Pool {
					why = "it has an SCP destination already"
				}
			}
		}
		if why != "" {
			m.mu.Unlock()
			if why != "gone" && why != "removed" {
				m.tr.Event(trace.Info, "scp.route", fmt.Sprintf("SCP %s: resource pool %s is left for a person to set up through SCP: %s", conn, ch.PoolName, why), trace.F{"connection": conn, "pool": ch.Pool})
			}
			continue
		}
		m.Dests[name] = &Destination{Name: name, Driver: "scp", Params: map[string]string{"connection": conn, "pool": ch.Pool, "pool_name": ch.PoolName,
			"network": net.ID, "network_name": net.Name, "auto": "1"}}
		m.save()
		m.mu.Unlock()
		m.Flush()
		m.tr.Event(trace.Info, "scp.route", fmt.Sprintf("SCP destination %s made by itself: resource pool %s of SCP %s has no HCI sign-in, and %s is the only network of the admin project there to copy on; datastore automatic",
			name, ch.PoolName, conn, net.Name), trace.F{"connection": conn, "pool": ch.Pool, "destination": name, "network": net.Name})
		m.auditActor("manager", "", "destination.add", name, "", trace.F{"driver": "scp", "connection": conn, "pool": ch.Pool, "network": net.Name, "auto": true})
		m.checkDestinationLater(name)
		made = append(made, name)
	}
	return made
}
