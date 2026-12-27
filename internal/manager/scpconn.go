package manager

// The SCP connection kind, the cache of what SCP holds, and the pickers'
// calls (docs/api-reference.md, "SCP").

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hcimig/internal/tlscompat"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/scp"
	"hcimig/internal/trace"
)

const (
	// scpMaxAge: how long SCP's figures are used before they are read again.
	scpMaxAge = 10 * time.Minute
	// scpPlaceLists: how many lists the figures of one tenant in one pool are: its groups,
	// its quota, and four for its networks.
	scpPlaceLists = 6
)

// scpInv is what one SCP connection holds overall, read in one go.
type scpInv struct {
	At       time.Time
	Took     time.Duration
	Version  string
	Pools    []scp.Pool
	Clusters []scp.Cluster
	Tenants  []scp.Tenant
	Err      string
}

// scpPlace is one tenant (or the admin project) in one pool.
type scpPlace struct {
	At       time.Time
	Groups   []scp.Group
	Networks []scp.Network
	Quota    *scp.Quotas
	Err      string
	again    bool // too old, and ordered anew (scpCache.old)
}

type scpConnCache struct {
	key    string
	client *scp.Client
	inv    *scpInv
	places map[string]*scpPlace
	next   map[string]time.Time // by pool: its VMs are not listed for scpFindAhead before
}

// scpCache: per SCP connection, its client and figures. Its own lock;
// taken after m.mu when both are, never the other way round.
type scpCache struct {
	mu    sync.Mutex
	conns map[string]*scpConnCache
	busy  map[string]chan struct{} // a read under way, by key
	// auto: one pass of scpauto.go at a time per connection.
	auto map[string]*sync.Mutex
}

func (s *scpCache) entry(conn string) *scpConnCache {
	if s.conns == nil {
		s.conns = map[string]*scpConnCache{}
	}
	e := s.conns[conn]
	if e == nil {
		e = &scpConnCache{places: map[string]*scpPlace{}, next: map[string]time.Time{}}
		s.conns[conn] = e
	}
	return e
}

func (s *scpCache) inventory(conn string) *scpInv {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entry(conn).inv
}

func placeKey(tenant, pool string) string { return tenant + "|" + pool }

func (s *scpCache) place(conn, tenant, pool string) *scpPlace {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entry(conn).places[placeKey(tenant, pool)]
}

// adminID is SCP's own project in the figures; "": not there, ask SCP (AdminTenant).
func (s *scpCache) adminID(conn string) (id string) {
	inv := s.inventory(conn)
	if inv == nil {
		return ""
	}
	for _, t := range inv.Tenants {
		if t.Role == "admin" {
			if id != "" {
				return ""
			}
			id = t.ID
		}
	}
	return id
}

// change puts other figures of a tenant in a pool in place of those that are there.
func (s *scpCache) change(conn, tenant, pool string, f func(*scpPlace)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	places := s.entry(conn).places
	if pl := places[placeKey(tenant, pool)]; pl != nil {
		now := *pl // others may be reading the old one
		f(&now)
		places[placeKey(tenant, pool)] = &now
	}
}

// old: a place's figures are older than scpMaxAge, and this is the first to say so.
func (s *scpCache) old(conn, tenant, pool string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	pl := s.entry(conn).places[placeKey(tenant, pool)]
	if pl == nil || pl.again || time.Since(pl.At) < scpMaxAge {
		return false
	}
	pl.again = true
	return true
}

// cachedQuota is a tenant's quota as last read, and when.
type cachedQuota struct {
	q  *scp.Quotas
	at time.Time
}

// quotas: each tenant's latest cached quota on one SCP connection, no
// older than scpMaxAge (a quota is per tenant over all its pools, kept
// with whichever place read it).
func (s *scpCache) quotas(conn string) map[string]cachedQuota {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]cachedQuota{}
	for k, pl := range s.entry(conn).places {
		if pl == nil || pl.Quota == nil || time.Since(pl.At) > scpMaxAge {
			continue
		}
		tenant := k
		if i := strings.IndexByte(k, '|'); i >= 0 {
			tenant = k[:i]
		}
		if o, ok := out[tenant]; !ok || pl.At.After(o.at) {
			out[tenant] = cachedQuota{q: pl.Quota, at: pl.At}
		}
	}
	return out
}

// quotaLeft is what a tenant may still take in one pool (-1: no limit).
type quotaLeft struct {
	Pool         string        `json:"pool"`
	PoolName     string        `json:"pool_name,omitempty"`
	CoresLeft    int64         `json:"cores_left"`
	MemoryMBLeft int64         `json:"memory_mb_left"`
	Storage      []storageLeft `json:"storage"`
}

type storageLeft struct {
	Class  string `json:"storage_class"`
	Name   string `json:"name,omitempty"`
	MBLeft int64  `json:"mb_left"`
}

func quotaLeftOf(pq scp.PoolQuota, poolName string) quotaLeft {
	if pq.PoolName != "" {
		poolName = pq.PoolName
	}
	q := quotaLeft{Pool: pq.PoolID, PoolName: poolName, CoresLeft: pq.Cores.Left(), MemoryMBLeft: pq.MemoryMB.Left(), Storage: []storageLeft{}}
	for tag, s := range pq.Storage {
		q.Storage = append(q.Storage, storageLeft{Class: tag, Name: s.Name, MBLeft: s.Left()})
	}
	sort.Slice(q.Storage, func(i, j int) bool { return q.Storage[i].Class < q.Storage[j].Class })
	return q
}

func (s *scpCache) forget(conn string) {
	s.mu.Lock()
	delete(s.conns, conn)
	s.mu.Unlock()
}

// once runs read for key unless one is under way, in which case it waits
// for that one.
func (s *scpCache) once(key string, read func()) {
	s.mu.Lock()
	if s.busy == nil {
		s.busy = map[string]chan struct{}{}
	}
	if ch := s.busy[key]; ch != nil {
		s.mu.Unlock()
		<-ch
		return
	}
	ch := make(chan struct{})
	s.busy[key] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.busy, key)
		s.mu.Unlock()
		close(ch)
	}()
	read()
}

// scpConfig is the client configuration of a connection. m.mu held.
func (m *Manager) scpConfig(c *Connection) scp.Config {
	// Without a pin the client verifies the certificate under the system's
	// authorities; such a connection is refused before it gets here
	// (needsPin, scpConnSnapshot).
	cfg := scp.Config{URL: c.URL, Fingerprint: c.Thumbprint, ServerName: c.ServerName, Trace: m.tr}
	if c.Auth == "password" {
		cfg.User, cfg.Password = c.User, c.password
	} else {
		cfg.AccessKey, cfg.SecretKey = c.User, c.password
		trace.Secret(cfg.AccessKey) // masked like the secret key (also after a restart)
	}
	if m.scpTune != nil {
		m.scpTune(&cfg)
	}
	return cfg
}

// scpClient is the connection's client, made again when its sign-in changed.
func (m *Manager) scpClient(conn string, cfg scp.Config) (*scp.Client, error) {
	key := strings.Join([]string{cfg.URL, cfg.AccessKey, cfg.SecretKey, cfg.User, cfg.Password, cfg.Fingerprint, cfg.ServerName}, "\x00")
	sum := sha256.Sum256([]byte(key))
	key = hex.EncodeToString(sum[:])
	m.scpc.mu.Lock()
	e := m.scpc.entry(conn)
	if e.client != nil && e.key == key {
		cl := e.client
		m.scpc.mu.Unlock()
		return cl, nil
	}
	m.scpc.mu.Unlock()
	cl, err := scp.New(cfg)
	if err != nil {
		return nil, err
	}
	m.scpc.mu.Lock()
	e.client, e.key = cl, key
	m.scpc.mu.Unlock()
	return cl, nil
}

// scpConnSnapshot: the connection and its client configuration. Takes m.mu.
func (m *Manager) scpConnSnapshot(name string) (scp.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.Conns[name]
	if c == nil || c.Kind != "scp" {
		return scp.Config{}, fmt.Errorf("there is no SCP connection called %q", name)
	}
	if c.password == "" {
		return scp.Config{}, fmt.Errorf("sign in to SCP %s again: this manager does not have its secret key any more", c.Name)
	}
	if txt := c.signInHoldText(); txt != "" {
		return scp.Config{}, errors.New(txt)
	}
	return m.scpConfig(c), nil
}

// scpReadInventory reads pools, clusters and tenants when the cached ones
// are older than maxAge. Not with m.mu held.
func (m *Manager) scpReadInventory(conn string, maxAge time.Duration) (*scpInv, error) {
	if inv := m.scpc.inventory(conn); inv != nil && time.Since(inv.At) < maxAge && inv.Err == "" {
		return inv, nil
	}
	cfg, err := m.scpConnSnapshot(conn)
	if err != nil {
		return nil, err
	}
	var inv *scpInv
	for try := 0; inv == nil && try < 3; try++ { // none: another's read, thrown away since (forget)
		inv = m.scpInventoryOnce(conn, cfg, maxAge)
	}
	if inv == nil {
		return nil, errors.New("SCP could not be read")
	}
	if inv.Err != "" {
		return inv, errors.New(inv.Err)
	}
	return inv, nil
}

func (m *Manager) scpInventoryOnce(conn string, cfg scp.Config, maxAge time.Duration) (got *scpInv) {
	m.scpc.once("inv|"+conn, func() {
		if inv := m.scpc.inventory(conn); inv != nil && time.Since(inv.At) < maxAge && inv.Err == "" {
			got = inv
			return
		}
		inv := &scpInv{}
		defer func() { got = inv }()
		t0 := time.Now()
		cl, err := m.scpClient(conn, cfg)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			var v scp.Version
			if v, err = cl.Version(ctx); err == nil {
				inv.Version = orText(v.Number, v.Build)
				if inv.Pools, err = cl.Pools(ctx); err == nil {
					if inv.Clusters, err = cl.Clusters(ctx); err == nil {
						inv.Tenants, err = cl.Tenants(ctx)
					}
				}
			}
		}
		m.signInResult(conn, cfg.Password+cfg.SecretKey, err) // one of the two is set
		if err != nil {
			inv.Err = m.plainReach(err, cfg.URL, "reading SCP "+conn)
		}
		inv.At, inv.Took = time.Now().UTC(), time.Since(t0)
		m.scpc.mu.Lock()
		m.scpc.entry(conn).inv = inv
		m.scpc.mu.Unlock()
	})
	if inv := m.scpc.inventory(conn); inv != nil {
		got = inv
	}
	return got
}

// scpReadPlace reads the groups, networks and quota of a tenant ("": the
// admin project) in a pool when the cached ones are older than maxAge.
// Not with m.mu held.
func (m *Manager) scpReadPlace(conn, tenant, pool string, maxAge time.Duration) (*scpPlace, error) {
	if pl := m.scpc.place(conn, tenant, pool); pl != nil && time.Since(pl.At) < maxAge && pl.Err == "" {
		return pl, nil
	}
	cfg, err := m.scpConnSnapshot(conn)
	if err != nil {
		return nil, err
	}
	var pl *scpPlace
	for try := 0; pl == nil && try < 3; try++ {
		pl = m.scpPlaceOnce(conn, cfg, tenant, pool, maxAge)
	}
	if pl == nil {
		return nil, errors.New("SCP could not be read")
	}
	if pl.Err != "" {
		return pl, errors.New(pl.Err)
	}
	return pl, nil
}

func (m *Manager) scpPlaceOnce(conn string, cfg scp.Config, tenant, pool string, maxAge time.Duration) (got *scpPlace) {
	m.scpc.once("place|"+conn+"|"+placeKey(tenant, pool), func() {
		if pl := m.scpc.place(conn, tenant, pool); pl != nil && time.Since(pl.At) < maxAge && pl.Err == "" {
			got = pl
			return
		}
		pl := &scpPlace{}
		defer func() { got = pl }()
		cl, err := m.scpClient(conn, cfg)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			gt := orText(tenant, m.scpc.adminID(conn))
			if gt == "" {
				var adm scp.Tenant
				if adm, err = cl.AdminTenant(ctx); err == nil {
					gt = adm.ID
				}
			}
			var tenants []scp.Tenant // as they were read just before: SCP is not asked for them again
			if inv := m.scpc.inventory(conn); inv != nil {
				tenants = inv.Tenants
			}
			if err == nil {
				// Groups, networks and the quota at once: a tenant's first
				// look waited for each in turn (about 1.5 s on the lab).
				var gErr, nErr, qErr error
				var wg sync.WaitGroup
				wg.Add(2)
				go func() { defer wg.Done(); pl.Groups, gErr = cl.Groups(ctx, gt, pool) }()
				go func() { defer wg.Done(); pl.Networks, nErr = cl.Networks(ctx, gt, pool) }()
				if tenant != "" {
					wg.Add(1)
					go func() { defer wg.Done(); pl.Quota, qErr = cl.Quotas(ctx, tenant, tenants...) }()
				}
				wg.Wait()
				err = firstErr(gErr, nErr, qErr)
			}
		}
		if err != nil {
			pl.Err = m.plainReach(err, cfg.URL, "reading SCP "+conn)
		}
		pl.At = time.Now().UTC()
		m.scpc.mu.Lock()
		was := m.scpc.entry(conn).places[placeKey(tenant, pool)]
		m.scpc.entry(conn).places[placeKey(tenant, pool)] = pl
		m.scpc.mu.Unlock()
		if pl.Err == "" {
			m.scpNetsRead(conn, tenant, pool, was, pl)
		}
	})
	if pl := m.scpc.place(conn, tenant, pool); pl != nil {
		got = pl
	}
	return got
}

// scpFetch reads what a *needSCP asks for. Not with m.mu held.
func (m *Manager) scpFetch(n *needSCP) error {
	inv, err := m.scpReadInventory(n.conn, scpMaxAge)
	if err != nil {
		return err
	}
	if n.pool == "" {
		return nil
	}
	tenant := n.tenant
	if tenant != "" {
		if t, err := findTenant(inv, tenant); err == nil {
			tenant = t.ID
		}
	}
	_, err = m.scpReadPlace(n.conn, tenant, n.pool, scpMaxAge)
	return err
}

// scpWarmTick keeps the figures of jobs not yet handed over fresh, so the
// check before a cutover has them (scpCheckBeforeCutover). They are six lists
// for each tenant and pool: with many of those, one after the other
// (restTurn), but for a cutover that is planned for the next minutes at
// once. Called by the scheduler; m.mu held; the reads run in the background.
func (m *Manager) scpWarmTick() {
	type place struct {
		needSCP
		soon bool
	}
	now, was, places := m.now(), m.scpWarmAt, map[string]*place{}
	m.scpFindAhead(time.Now())
	for _, j := range m.Jobs {
		if j.Target == nil || j.Target.Pool == "" || j.SCP == nil || j.SCP.State == "done" || j.State == "done" {
			continue
		}
		k := j.Target.SCP + "|" + placeKey(j.Target.Tenant, j.Target.Pool)
		if places[k] == nil {
			places[k] = &place{needSCP: needSCP{conn: j.Target.SCP, tenant: j.Target.Tenant, pool: j.Target.Pool}}
		}
		if at := m.plannedAt(j); at != nil && at.Sub(now) < scpMaxAge {
			places[k].soon = true
		}
	}
	m.scpWarmAt = map[string]time.Time{}
	var need []*place
	for k, p := range places {
		m.scpWarmAt[k] = was[k]
		if pl := m.scpc.place(p.conn, p.tenant, p.pool); pl != nil && time.Since(pl.At) < scpMaxAge || now.Sub(was[k]) < scpMaxAge/2 {
			continue // (an SCP that does not answer is not asked in every round)
		}
		if p.soon || m.restTurn(p.conn, "place "+k, scpMaxAge/2, scpPlaceLists) {
			m.scpWarmAt[k] = now
			need = append(need, p)
		}
	}
	if len(need) == 0 {
		return
	}
	go func() {
		for _, p := range need {
			m.scpFetch(&p.needSCP)
			if !p.soon {
				m.mu.Lock()
				m.restOver(p.conn)
				m.mu.Unlock()
			}
		}
	}()
}

// scpFindAhead looks up in SCP the new VMs that were made on an HCI, while their sources
// serve: the hand-over then reads one record and not, with the source off, the list of the
// whole pool, which SCP takes minutes to have a new VM in. One list for all machines of a
// pool, and the next one after oldListShare times what this one took.
//
// It goes by the addresses that the new VM has until its switch, and not by those of the
// source: before SCP lists the new VM, those are on another one of that name (the VM of a
// trial, or the source itself). m.mu held.
func (m *Manager) scpFindAhead(now time.Time) {
	type lost struct {
		j    *Job
		vm   *dest.VM
		macs []string
	}
	need := map[[2]string][]lost{}
	for _, j := range m.Jobs {
		if j.Target == nil || j.Target.Pool == "" || j.VM == nil || j.SCP == nil || j.SCP.State != "waiting" || j.SCP.ServerID != "" || j.State == "done" || len(j.VM.MACs) == 0 {
			continue
		}
		if d := m.Dests[j.Destination]; d == nil || d.Driver == "scp" {
			continue // made through SCP: its id is SCP's
		}
		k := [2]string{j.Target.SCP, j.Target.Pool}
		need[k] = append(need[k], lost{j, j.VM, append([]string(nil), j.VM.MACs...)})
	}
	for k, vms := range need {
		conn, pool := k[0], k[1]
		if !m.scpc.mayList(conn, pool, now) {
			continue
		}
		vms := vms
		go func() {
			t0 := time.Now()
			defer func() {
				next := oldListShare * time.Since(t0)
				if next < scpMaxAge/2 { // an SCP that refuses does so at once
					next = scpMaxAge / 2
				}
				m.scpc.listed(conn, pool, time.Now().Add(next))
			}()
			cfg, err := m.scpConnSnapshot(conn)
			if err != nil {
				return
			}
			cl, err := m.scpClient(conn, cfg)
			if err != nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			adm := m.scpc.adminID(conn)
			if adm == "" {
				t, err := cl.AdminTenant(ctx)
				if err != nil {
					return
				}
				adm = t.ID
			}
			names := make([]string, len(vms))
			for i, v := range vms {
				names[i] = v.vm.Name
			}
			all, err := cl.Named(ctx, pool, names...)
			if err != nil {
				return
			}
			ids := make([]string, len(vms)) // "": not listed yet, or not clear; the hand-over says it
			for i, v := range vms {
				if s, err := cl.FindIn(ctx, all, pool, v.vm.Name, v.macs, adm); err == nil {
					ids[i] = s.ID
				}
			}
			m.locked(func() {
				for i, v := range vms {
					if h := v.j.SCP; ids[i] != "" && v.j.VM == v.vm && h != nil && h.State == "waiting" {
						h.ServerID = ids[i]
					}
				}
				m.save()
			})
		}()
	}
}

// mayList: the VMs of a pool may be listed for scpFindAhead now; the next one waits for
// this one (listed).
func (s *scpCache) mayList(conn, pool string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entry(conn)
	if now.Before(e.next[pool]) {
		return false
	}
	e.next[pool] = now.Add(time.Hour)
	return true
}

func (s *scpCache) listed(conn, pool string, next time.Time) {
	s.mu.Lock()
	s.entry(conn).next[pool] = next
	s.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Pools and their HCI

type scpPoolHCI struct {
	Connection   string   `json:"connection,omitempty"`
	Address      string   `json:"address,omitempty"`
	LinkedBy     string   `json:"linked_by,omitempty"`
	Unlocked     bool     `json:"unlocked"`
	Destinations []string `json:"destinations,omitempty"`
}

type scpClusterView struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	IP             string  `json:"ip"`
	CPUTotalMHz    float64 `json:"cpu_total_mhz"`
	CPUUsedMHz     float64 `json:"cpu_used_mhz"`
	MemoryTotalMB  float64 `json:"memory_total_mb"`
	MemoryUsedMB   float64 `json:"memory_used_mb"`
	StorageTotalMB float64 `json:"storage_total_mb"`
	StorageUsedMB  float64 `json:"storage_used_mb"`
}

type scpPoolView struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Type    string          `json:"type"`
	Status  string          `json:"status"`
	Version string          `json:"version"`
	Target  bool            `json:"target"`
	State   string          `json:"state"`
	Text    string          `json:"text"`
	Cluster *scpClusterView `json:"cluster,omitempty"`
	HCI     scpPoolHCI      `json:"hci"`
	Tenants int             `json:"tenants"`
	// Route: how VMs get into the pool when it is ready: "hci" (made on
	// the pool's HCI with an HCI sign-in, the default when there is one)
	// or "scp" (made through SCP alone, an SCP destination of the pool).
	Route string `json:"route,omitempty"`
	// SCPDests: the SCP destinations of this pool (Destination driver
	// "scp", parameters connection and pool).
	SCPDests []string `json:"scp_destinations,omitempty"`
	// RouteRemoved: a person removed an SCP destination of this pool: the
	// manager makes none by itself here again (scpauto.go).
	RouteRemoved bool `json:"route_removed,omitempty"`
}

// Destinations a VM for the pool can be made by, the route's.
func (v scpPoolView) destinations() []string {
	if v.Route == "scp" {
		return v.SCPDests
	}
	return v.HCI.Destinations
}

// throughSCP makes v ready through SCP when it has an SCP destination; says
// so in its text when it does not. Returns whether it did.
func (v *scpPoolView) throughSCP() bool {
	if len(v.SCPDests) == 0 {
		if v.State != "ready" {
			v.Text += ", or add an SCP destination for this pool: VMs are then made through SCP"
		}
		return false
	}
	v.State, v.Target, v.Route = "ready", true, "scp"
	on := ""
	if v.HCI.Address != "" {
		on = " on HCI " + v.HCI.Address
	}
	v.Text = fmt.Sprintf("VMs are made through SCP (destination %s)%s and handed over at the cutover", strings.Join(v.SCPDests, ", "), on)
	return true
}

// urlHost is the host of an address ("https://10.0.0.1:443" -> "10.0.0.1").
func urlHost(addr string) string {
	if !strings.Contains(addr, "://") {
		addr = "https://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return addr
	}
	return u.Hostname()
}

// scpPoolState says whether hcimig can migrate into a pool. m.mu held.
func (m *Manager) scpPoolState(c *Connection, inv *scpInv, p scp.Pool) scpPoolView {
	v := scpPoolView{ID: p.ID, Name: p.Name, Type: p.Type, Status: p.Status, Version: p.Version}
	for _, t := range inv.Tenants {
		if t.HasPool(p.ID) {
			v.Tenants++
		}
	}
	if p.Type != "hci" {
		v.State, v.Text = "not-a-target", "a "+orText(p.Type, "non-HCI")+" pool: not a target"
		return v
	}
	for _, cl := range inv.Clusters {
		if cl.PoolID == p.ID {
			v.Cluster = &scpClusterView{ID: cl.ID, Name: cl.Name, IP: cl.IP, CPUTotalMHz: cl.CPUTotalMHz, CPUUsedMHz: cl.CPUUsedMHz,
				MemoryTotalMB: cl.MemoryTotalMB, MemoryUsedMB: cl.MemoryUsedMB, StorageTotalMB: cl.StorageTotalMB, StorageUsedMB: cl.StorageUsedMB}
			v.HCI.Address = cl.IP
			break
		}
	}
	for n, d := range m.Dests {
		if d.Driver == "scp" && d.Params["connection"] == c.Name && d.Params["pool"] == p.ID {
			v.SCPDests = append(v.SCPDests, n)
		}
	}
	sort.Strings(v.SCPDests)
	v.RouteRemoved = c.routeRemoved(p.ID)
	var hc *Connection
	if name := c.PoolLinks[p.ID]; name != "" {
		if x := m.Conns[name]; x != nil && x.Kind == "hci" {
			hc, v.HCI.LinkedBy = x, "override"
			v.HCI.Address = urlHost(x.URL)
		}
	}
	if hc == nil && v.HCI.Address != "" {
		var names []string
		for n, x := range m.Conns {
			if x.Kind == "hci" && urlHost(x.URL) == v.HCI.Address {
				names = append(names, n)
			}
		}
		if len(names) > 0 {
			sort.Strings(names)
			hc, v.HCI.LinkedBy = m.Conns[names[0]], "address"
		}
	}
	if hc == nil {
		v.State = "needs-sign-in"
		if v.HCI.Address == "" {
			v.Text = "SCP does not say the address of this pool's HCI cluster: link it to an HCI connection by hand"
		} else {
			v.Text = "sign in to HCI " + v.HCI.Address + " to migrate into this pool"
		}
		v.throughSCP()
		return v
	}
	v.HCI.Connection, v.HCI.Unlocked = hc.Name, hc.password != ""
	for n, d := range m.Dests {
		if d.Driver != "manual" && d.Params["connection"] == hc.Name {
			v.HCI.Destinations = append(v.HCI.Destinations, n)
		}
	}
	sort.Strings(v.HCI.Destinations)
	switch {
	case !v.HCI.Unlocked:
		v.State, v.Text = "locked", "sign in to HCI "+v.HCI.Address+" again (connection "+hc.Name+"): this manager does not have its password any more"
	case len(v.HCI.Destinations) == 0:
		v.State, v.Text = "needs-destination", "add a destination on HCI connection "+hc.Name+": it gives the datastore and the network the copy uses"
	default:
		v.State, v.Target, v.Route = "ready", true, "hci"
		v.Text = fmt.Sprintf("VMs are made on HCI %s (connection %s, destination %s) and handed over at the cutover", v.HCI.Address, hc.Name, strings.Join(v.HCI.Destinations, ", "))
	}
	if v.State != "ready" {
		v.throughSCP()
	}
	return v
}

// ---------------------------------------------------------------------------
// The connection kind

type scpKind struct{}

func (scpKind) signIn(m *Manager, c *Connection) (string, error) {
	if c.Thumbprint == "" {
		// The certificate seen now is pinned for every later call.
		fp, err := peerFingerprint(c.URL, c.ServerName)
		if err != nil {
			return "", err
		}
		c.Thumbprint = fp
	}
	m.mu.Lock()
	cfg := m.scpConfig(c)
	m.mu.Unlock()
	cl, err := scp.New(cfg)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := cl.SignIn(ctx); err != nil {
		return "", err
	}
	v, err := cl.Version(ctx)
	if err != nil {
		return "", err
	}
	return "Sangfor SCP " + orText(v.Number, v.Build), nil
}

// listVMs: the VMs of every resource pool, to pick sources from. A running
// VM is read from outside through the platform's backup interface (SCP and
// HCI 6.11.3 and newer; internal/scp/source.go), so nothing here is
// refused for being switched on. Whether the platform has that interface
// is asked first, read-only, for one VM.
func (scpKind) listVMs(m *Manager, c *Connection) ([]vmRow, map[string]interface{}, error) {
	m.mu.Lock()
	cfg, only := m.scpConfig(c), c.EncryptedOnly
	m.mu.Unlock()
	cl, err := m.scpClient(c.Name, cfg)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	vms, err := cl.Servers(ctx, "", "")
	if err != nil {
		return nil, nil, err
	}
	blockedBy := scpPoolRule(ctx, cl)
	out := []vmRow{}
	var probes []string
	for _, v := range vms {
		if v.Kind != "" && v.Kind != "vm" {
			continue
		}
		blocked, why := blockedBy(v)
		if blocked == "" && len(probes) < scpProbes {
			probes = append(probes, v.ID)
		}
		power := "poweredOff"
		if v.Running() {
			power = "poweredOn"
		}
		var bytes int64
		for _, d := range v.Disks {
			bytes += d.SizeMB << 20
		}
		o := &Origin{Cluster: v.PoolName, Host: v.Node(), Folder: v.GroupName, Notes: clipRunes(v.Description, notesMax)}
		if v.StorageName != "" {
			o.Datastores = []string{v.StorageName}
		}
		for _, cd := range v.Cards {
			if cd.SwitchName != "" {
				o.Networks = append(o.Networks, cd.SwitchName)
			}
		}
		row := vmRow{Ref: v.ID, Name: v.Name, Power: power, Guest: orText(v.OSName, v.OSType),
			CPUs: v.Cores, MemoryMB: v.MemoryMB, DiskBytes: bytes, Disks: len(v.Disks), Origin: o}
		// What the platform itself does with the VM regularly (a backup or
		// DR policy): shown before it is picked.
		if n := v.ProtectionNote(); n != "" && blocked == "" {
			row.Notes = []string{n}
		}
		row.Blocked, row.Error = blocked, why
		out = append(out, row)
	}
	extra := map[string]interface{}{}
	if len(probes) > 0 {
		if why, _ := scpLiveRead(ctx, cl, probes, only); why != "" {
			return nil, nil, errors.New(why)
		}
	}
	return out, extra, nil
}

// scpProbes: how many VMs are asked about before an SCP that knows none of
// them is called too old: one VM may have been deleted since the list.
const scpProbes = 3

// scpPoolRule: which of SCP's VMs cannot be read from outside, because their
// disks are encrypted or because of the resource pool they are in, as the
// interface's key and the reason in words ("" = nothing speaks against it).
// A resource pool is a cluster of
// its own, with its own release: one SCP can hold clusters that can be read
// from outside, older ones that cannot, and VMware it only manages. Each VM
// says which it is. (The list of VMs does not always say that a VM is
// VMware's; its pool does: seen on SCP 6.12.0.)
func scpPoolRule(ctx context.Context, cl *scp.Client) func(scp.Server) (string, string) {
	old, vmware := map[string]string{}, map[string]bool{}
	if pools, err := cl.Pools(ctx); err == nil {
		for _, p := range pools {
			if strings.EqualFold(p.Type, "vmware") {
				vmware[p.ID] = true
			} else if scp.VersionBefore(p.Version, scp.MinSourceVersion) {
				old[p.ID] = p.Version
			}
		}
	}
	return func(v scp.Server) (string, string) {
		switch {
		case v.OnVMware() || vmware[v.PoolID]:
			return "ss.blk.vmware", scp.ErrOnVMware.Error()
		case old[v.PoolID] != "":
			return "ss.blk.old", "its cluster runs HCI " + old[v.PoolID] + ": a running VM can be read from outside from " + scp.MinSourceVersion + " on. Use the agent inside the VM instead"
		case v.Encrypted:
			return "ss.blk.enc", scp.ErrEncryptedVM.Error()
		}
		return "", ""
	}
}

// scpLiveRead asks SCP, read-only, whether a VM can be read from outside
// while it runs, about the first of these VMs it knows. "" = yes; otherwise
// the reason in words.
// clear: it offers their disks only without encryption, which is a reason where the
// connection is read encrypted only.
func scpLiveRead(ctx context.Context, cl *scp.Client, serverIDs []string, encryptedOnly bool) (why string, clear bool) {
	var sup scp.BackupSupport
	var err error
	for _, id := range serverIDs {
		if sup, err = cl.BackupSupport(ctx, id); !scp.IsNotFound(err) {
			break
		}
	}
	switch {
	case scp.IsNotFound(err):
		return "this SCP is older than " + scp.MinSourceVersion + ": it cannot hand a running VM's disks to a reader. Its VMs can still be migrated with the agent inside the guest (Add a machine > Linux or Windows), or powered off from the hcimig boot image", false
	case err != nil:
		return "SCP did not say whether its VMs can be read from outside: " + err.Error(), false
	case !sup.Plain() && !sup.Encrypted():
		return "this SCP offers no way to read a VM's disks from outside. Its VMs can still be migrated with the agent inside the guest", false
	case !sup.Encrypted() && encryptedOnly:
		return scp.ErrClearOnly.Error(), true
	}
	return "", !sup.Encrypted()
}

func (scpKind) agentArgs(m *Manager, c *Connection, ref, name string) ([]string, string, error) {
	args := []string{"agent", "--scp", c.URL, "--vm", ref, "--scp-cred-stdin", "--manager", m.localURL()}
	if c.Thumbprint != "" {
		args = append(args, "--scp-fingerprint", c.Thumbprint)
	}
	if c.ServerName != "" {
		args = append(args, "--scp-server-name", c.ServerName)
	}
	if name != "" {
		args = append(args, "--name", name)
	}
	if !m.Options.NoChangeTracking {
		args = append(args, "--enable-cbt")
	}
	kind := "keys"
	if c.Auth == "password" {
		kind = "password"
	}
	return args, kind + "\n" + c.User + "\n" + c.password + "\n", nil
}

func (scpKind) check(m *Manager, c *Connection, deep bool, o checkOpts) *compat.Report {
	if c.password == "" {
		return noPassword("scp", c.Name)
	}
	t0 := time.Now()
	r := &compat.Report{Kind: "scp", Target: c.Name, When: t0.UTC()}
	m.scpc.forget(c.Name)
	inv, err := m.scpReadInventory(c.Name, 0)
	ck := compat.Check{ID: "signin", Title: "Sign in and read the resource pools and tenants", Core: true, DurMS: time.Since(t0).Milliseconds()}
	if err != nil {
		ck.Status, ck.Detail, ck.Blocks, ck.Fix = compat.Fail, err.Error(), "nothing can be done with this connection", "check the address, the keys and that this account is SCP's admin"
	} else {
		ck.Status, ck.Detail = compat.OK, fmt.Sprintf("SCP %s: %d resource pools, %d tenants", inv.Version, len(inv.Pools), len(inv.Tenants))
	}
	r.Checks = append(r.Checks, ck)
	if err == nil {
		r.Checks = append(r.Checks, m.scpLiveReadCheck(c))
	}
	r.Finish()
	return r
}

// scpLiveReadCheck: can this SCP's running VMs be picked as sources? One
// read-only question about one VM; nothing is created.
func (m *Manager) scpLiveReadCheck(c *Connection) compat.Check {
	t0 := time.Now()
	ck := compat.Check{ID: "live-read", Title: "Read a running VM's disks from outside (to migrate VMs away from this SCP without an agent)"}
	m.mu.Lock()
	cfg, only := m.scpConfig(c), c.EncryptedOnly
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cl, err := m.scpClient(c.Name, cfg)
	var vms []scp.Server
	if err == nil {
		vms, err = cl.Servers(ctx, "", "")
	}
	var probes []string
	why := ""
	if err == nil {
		blockedBy := scpPoolRule(ctx, cl)
		for _, v := range vms {
			if v.Kind != "" && v.Kind != "vm" {
				continue
			}
			if key, reason := blockedBy(v); key == "" {
				if probes = append(probes, v.ID); len(probes) == scpProbes {
					break
				}
			} else if key != "ss.blk.vmware" && why == "" {
				why = reason
			}
		}
	}
	switch {
	case err != nil:
		ck.Status, ck.Detail = compat.Warn, err.Error()
	case len(probes) == 0 && why != "":
		ck.Status, ck.Detail, ck.Blocks = compat.Warn, "no VM of this SCP can be read from outside: "+why, "this SCP's VMs cannot be picked as sources without an agent"
	case len(probes) == 0:
		ck.Status, ck.Detail = compat.Skip, "this SCP lists no VM of a Sangfor cluster to ask about"
	default:
		if why, clear := scpLiveRead(ctx, cl, probes, only); why != "" {
			ck.Status, ck.Detail, ck.Blocks = compat.Warn, why, "this SCP's VMs cannot be picked as sources without an agent"
		} else {
			ck.Status, ck.Detail = compat.OK, "SCP answered that it can (it has the backup interface of "+scp.MinSourceVersion+" and newer). It does not say whether the cluster hands the disks out: "+scp.PortService+", before the first copy"
			if clear {
				ck.Detail += ". It offers them only without encryption, up to the program that reads them"
			}
		}
	}
	ck.DurMS = time.Since(t0).Milliseconds()
	return ck
}

// peerFingerprint is the SHA-256 of the certificate a server shows.
func peerFingerprint(addr, serverName string) (string, error) {
	u, err := url.Parse(addr)
	if err != nil {
		return "", err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	d := &net.Dialer{Timeout: 15 * time.Second}
	conn, err := tlscompat.Dial(context.Background(), d, "tcp", host, &tls.Config{InsecureSkipVerify: true, ServerName: serverName}) // read, then pinned
	if err != nil {
		return "", fmt.Errorf("could not reach %s: %v", host, err)
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("the server showed no certificate")
	}
	sum := sha256.Sum256(certs[0].Raw)
	return hex.EncodeToString(sum[:]), nil
}

// ---------------------------------------------------------------------------
// HTTP: GET /api/connections/<scp>/scp[...]

func (m *Manager) hSCP(w http.ResponseWriter, r *http.Request, c *Connection, sub string) {
	if c.Kind != "scp" {
		fail(w, 400, fmt.Errorf("%s is not an SCP connection", c.Name))
		return
	}
	q := r.URL.Query()
	age := scpMaxAge
	if q.Get("refresh") == "1" {
		age = 0
	}
	switch {
	case sub == "scp" && r.Method == http.MethodGet:
		inv, err := m.scpReadInventory(c.Name, age)
		if inv == nil {
			fail(w, 502, err)
			return
		}
		// The pools made ready through SCP by themselves (scpauto.go): at
		// the first read after the connection was added, and on "List
		// again"; the list below then shows them ready.
		m.mu.Lock()
		ar := c.AutoRoute
		m.mu.Unlock()
		if err == nil && (ar == "new" || (ar != "" && age == 0)) {
			m.scpAutoRoutes(c.Name, age != 0)
		}
		m.mu.Lock()
		pools := []scpPoolView{}
		for _, p := range inv.Pools {
			pools = append(pools, m.scpPoolState(c, inv, p))
		}
		m.mu.Unlock()
		writeJSON(w, 200, map[string]interface{}{"connection": c.Name, "version": inv.Version, "at": inv.At, "age_s": int(time.Since(inv.At).Seconds()),
			"took_ms": inv.Took.Milliseconds(), "error": inv.Err, "tenants": len(inv.Tenants), "pools": pools})
	case sub == "scp/tenants" && r.Method == http.MethodGet:
		inv, err := m.scpReadInventory(c.Name, age)
		if inv == nil {
			fail(w, 502, err)
			return
		}
		off, _ := strconv.Atoi(q.Get("offset"))
		lim, _ := strconv.Atoi(q.Get("limit"))
		if lim <= 0 {
			lim = 50
		}
		if lim > 500 {
			lim = 500
		}
		needle, pool := strings.ToLower(strings.TrimSpace(q.Get("q"))), q.Get("pool")
		type tv struct {
			ID      string   `json:"id"`
			Name    string   `json:"name"`
			Enabled bool     `json:"enabled"`
			Pools   []string `json:"pools"`
			// Quota left per pool, when the cache holds the tenant's
			// quota (read for a place or a check); absent otherwise.
			Quota   []quotaLeft `json:"quota,omitempty"`
			QuotaAt *time.Time  `json:"quota_at,omitempty"`
		}
		quotas := m.scpc.quotas(c.Name)
		items := []tv{}
		total := 0
		for _, t := range inv.Tenants {
			if t.Role == "admin" {
				continue // "no tenant"
			}
			if needle != "" && !strings.Contains(strings.ToLower(t.Name), needle) && !strings.Contains(strings.ToLower(t.ID), needle) {
				continue
			}
			if pool != "" && !t.HasPool(pool) {
				continue
			}
			if total >= off && len(items) < lim {
				v := tv{ID: t.ID, Name: t.Name, Enabled: t.Enabled, Pools: []string{}}
				for _, p := range t.Pools {
					v.Pools = append(v.Pools, p.ID)
				}
				if cq, ok := quotas[t.ID]; ok {
					at := cq.at.UTC()
					v.QuotaAt = &at
					for _, p := range t.Pools {
						if pool == "" || p.ID == pool {
							v.Quota = append(v.Quota, quotaLeftOf(cq.q.Pool(p.ID), p.Name))
						}
					}
				}
				items = append(items, v)
			}
			total++
		}
		writeJSON(w, 200, map[string]interface{}{"total": total, "items": items})
	case sub == "scp/place" && r.Method == http.MethodGet:
		m.hSCPPlace(w, r, c, age)
	case strings.HasPrefix(sub, "scp/pools/") && strings.HasSuffix(sub, "/route"):
		m.hSCPRoute(w, r, c, strings.TrimSuffix(strings.TrimPrefix(sub, "scp/pools/"), "/route"))
	case strings.HasPrefix(sub, "scp/pools/") && r.Method == http.MethodPut:
		az := strings.TrimPrefix(sub, "scp/pools/")
		var in struct {
			HCI string `json:"hci_connection"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		m.mu.Lock()
		if in.HCI != "" {
			if x := m.Conns[in.HCI]; x == nil || x.Kind != "hci" {
				m.mu.Unlock()
				fail(w, 400, fmt.Errorf("there is no HCI connection called %q", in.HCI))
				return
			}
			if c.PoolLinks == nil {
				c.PoolLinks = map[string]string{}
			}
			c.PoolLinks[az] = in.HCI
		} else {
			delete(c.PoolLinks, az)
		}
		m.save()
		m.mu.Unlock()
		m.audit(r, "scp.link", c.Name, trace.F{"pool": az, "hci_connection": in.HCI})
		writeJSON(w, 200, map[string]interface{}{"pool": az, "hci_connection": in.HCI})
	default:
		switch {
		case sub == "scp" || sub == "scp/tenants" || sub == "scp/place":
			wrongMethod(w, "GET")
		case strings.HasPrefix(sub, "scp/pools/") && !strings.Contains(strings.TrimPrefix(sub, "scp/pools/"), "/"):
			wrongMethod(w, "PUT")
		default:
			noSuchCall(w, r, "an SCP connection has GET .../scp, .../scp/tenants and .../scp/place, and PUT .../scp/pools/{az}")
		}
	}
}

type scpAmountView struct {
	Limit   int64 `json:"limit"`
	InUse   int64 `json:"in_use"`
	Left    int64 `json:"left"`
	Waiting int64 `json:"waiting"`
}

type scpStorageView struct {
	Tag  string `json:"tag"`
	Name string `json:"name"`
	scpAmountView
}

func amountView(a scp.Amount, waiting int64) scpAmountView {
	return scpAmountView{Limit: a.Limit, InUse: a.InUse, Left: a.Left(), Waiting: waiting}
}

func (m *Manager) hSCPPlace(w http.ResponseWriter, r *http.Request, c *Connection, age time.Duration) {
	q := r.URL.Query()
	pool, tenant := q.Get("pool"), q.Get("tenant")
	if pool == "" {
		fail(w, 400, errors.New("pool is required"))
		return
	}
	inv, err := m.scpReadInventory(c.Name, scpMaxAge)
	if inv == nil {
		fail(w, 502, err)
		return
	}
	p, ok := findPool(inv, pool)
	if !ok {
		fail(w, 404, fmt.Errorf("SCP %s has no resource pool %q", c.Name, pool))
		return
	}
	out := map[string]interface{}{"pool": p.ID, "pool_name": p.Name, "tenant": "", "tenant_name": "", "linked": true, "error": ""}
	if tenant != "" {
		t, err := findTenant(inv, tenant)
		if err != nil {
			fail(w, 404, fmt.Errorf("SCP %s %v", c.Name, err))
			return
		}
		tenant = t.ID
		out["tenant"], out["tenant_name"] = t.ID, t.Name
		if !t.HasPool(p.ID) {
			out["linked"] = false
			out["error"] = fmt.Sprintf("tenant %s is not linked to resource pool %s", t.Name, p.Name)
			writeJSON(w, 200, out)
			return
		}
	}
	pl, err := m.scpReadPlace(c.Name, tenant, p.ID, age)
	if pl == nil {
		fail(w, 502, err)
		return
	}
	type gv struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	type nv struct {
		Ref     string `json:"ref"`
		Kind    string `json:"kind"`
		Label   string `json:"label"`
		VPC     string `json:"vpc,omitempty"`
		Subnet  string `json:"subnet,omitempty"`
		CIDR    string `json:"cidr,omitempty"`
		Gateway string `json:"gateway,omitempty"`
		DHCP    bool   `json:"dhcp,omitempty"`
		Switch  string `json:"switch,omitempty"`
		Port    string `json:"port_group,omitempty"`
		VLAN    string `json:"vlan,omitempty"`
		// Carries: what it hands to a card; absent: SCP does not say.
		Carries *inventory.Carries `json:"carries,omitempty"`
	}
	groups, nets := []gv{}, []nv{}
	for _, g := range pl.Groups {
		groups = append(groups, gv{g.ID, g.Name})
	}
	for _, n := range pl.Networks {
		v := nv{Ref: netRef(n), Kind: n.Kind, Label: n.Label(), Carries: n.Carries}
		if n.Kind == "vpc" {
			v.VPC, v.Subnet, v.CIDR, v.Gateway, v.DHCP = n.VPCName, n.SubnetName, n.CIDR, n.Gateway, n.DHCP
		} else {
			v.Switch = n.SwitchName
			v.Port, v.VLAN = n.PortName, n.VLAN
		}
		nets = append(nets, v)
	}
	out["at"], out["age_s"], out["groups"], out["networks"] = pl.At, int(time.Since(pl.At).Seconds()), groups, nets
	out["error"] = pl.Err
	out["no_network_text"] = ""
	if len(nets) == 0 {
		out["no_network_text"] = scp.NoNetworkText(orText(fmt.Sprint(out["tenant_name"]), "admin"), p.Name)
	}
	m.mu.Lock()
	waiting, sum := m.scpWaiting(tenant, p.ID, "")
	m.mu.Unlock()
	out["waiting_jobs"] = waiting
	out["quota"] = nil
	if tenant != "" && pl.Quota != nil {
		pq := pl.Quota.Pool(p.ID)
		st := []scpStorageView{}
		var tags []string
		for k := range pq.Storage {
			tags = append(tags, k)
		}
		sort.Strings(tags)
		for _, k := range tags {
			s := pq.Storage[k]
			wt := int64(0)
			if len(tags) == 1 {
				wt = sum.diskMB
			}
			st = append(st, scpStorageView{Tag: k, Name: s.Name, scpAmountView: amountView(s.Amount, wt)})
		}
		out["quota"] = map[string]interface{}{"cores": amountView(pq.Cores, int64(sum.cores)), "memory_mb": amountView(pq.MemoryMB, sum.memMB), "storage": st}
	}
	writeJSON(w, 200, out)
}

func sortedStrings(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// firstErr: the first of errs that is not nil.
func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// HTTP: the SCP route of a pool

// scpRouteChoices: what an SCP destination of a pool can be given, read
// from SCP: the pool's datastores, the admin project's classic networks
// and VM groups there (the VM is made under the admin project and handed
// over at the cutover).
type scpRouteChoices struct {
	Pool       string          `json:"pool"`
	PoolName   string          `json:"pool_name"`
	Datastores []scpRouteStore `json:"datastores"`
	Networks   []scpRouteItem  `json:"networks"`
	Groups     []scpRouteItem  `json:"groups"`
	Existing   []string        `json:"destinations"`
	// Images: the ISO images SCP has for this pool that are not one the
	// manager uploaded: one of them can be named as the boot image, for a
	// site where the manager's own upload is not wanted.
	Images []scpRouteItem `json:"images"`
	// ImageNow: the name the manager's boot image has in SCP (uploaded by
	// itself at the first new VM).
	ImageNow string `json:"image_now,omitempty"`
}

type scpRouteStore struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	FreeMB int64  `json:"free_mb"`
	// Type is SCP's ("vs" = the virtual datastore, aSAN; "local", "vmfs",
	// "iscsi", ...); Virtual: what an automatic choice may take.
	Type    string `json:"type"`
	Virtual bool   `json:"virtual"`
	// Policies: the storage policies the datastore supports (none: SCP
	// older than 6.9.0, or it did not list them; the choice is then not
	// offered and SCP takes its default).
	Policies []scpRoutePolicy `json:"policies,omitempty"`
}

type scpRoutePolicy struct {
	ID      string `json:"id"` // the policy id a VM is made with
	Name    string `json:"name"`
	Replica string `json:"replica,omitempty"`
	Default bool   `json:"default,omitempty"`
}

type scpRouteItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (m *Manager) scpRouteRead(conn, pool string) (*scpRouteChoices, error) {
	cfg, err := m.scpConnSnapshot(conn)
	if err != nil {
		return nil, err
	}
	inv, err := m.scpReadInventory(conn, scpMaxAge)
	if inv == nil {
		return nil, err
	}
	p, ok := findPool(inv, pool)
	if !ok {
		return nil, fmt.Errorf("SCP %s has no resource pool %q", conn, pool)
	}
	if p.Type != "hci" {
		return nil, fmt.Errorf("resource pool %s is a %s pool: VMs are made only in HCI pools", p.Name, orText(p.Type, "non-HCI"))
	}
	cl, err := m.scpClient(conn, cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out := &scpRouteChoices{Pool: p.ID, PoolName: p.Name, Datastores: []scpRouteStore{}, Networks: []scpRouteItem{}, Groups: []scpRouteItem{}, Existing: []string{}}
	var errs [3]error
	var ds []scp.Datastore
	var sw []scp.Switch
	var gs []scp.Group
	var edges []scp.Edge
	adm, err := cl.AdminTenant(ctx)
	if err != nil {
		return nil, err
	}
	var pols []scp.StoragePolicy
	var ims []scp.Image
	var wg sync.WaitGroup
	wg.Add(6)
	// Both are extras of the form: without them it offers what it did.
	go func() { defer wg.Done(); pols, _ = cl.StoragePolicies(ctx, p.ID, "") }()
	go func() { defer wg.Done(); ims, _ = cl.Images(ctx, "") }()
	go func() { defer wg.Done(); ds, errs[0] = cl.Datastores(ctx, p.ID) }()
	go func() { defer wg.Done(); sw, errs[1] = cl.ClassicSwitches(ctx, adm.ID, p.ID) }()
	go func() { defer wg.Done(); edges, _ = cl.Edges(ctx, adm.ID, p.ID) }() // none before SCP 6.3.80
	go func() { defer wg.Done(); gs, errs[2] = cl.Groups(ctx, adm.ID, p.ID) }()
	wg.Wait()
	if err := firstErr(errs[:]...); err != nil {
		return nil, err
	}
	for _, d := range ds {
		st := scpRouteStore{ID: d.ID, Name: d.Name, FreeMB: d.FreeMB(), Type: d.Type, Virtual: d.Virtual()}
		for _, pl := range pols {
			if pl.StorageID == d.ID && pl.Supported {
				st.Policies = append(st.Policies, scpRoutePolicy{ID: pl.PolicyID, Name: pl.Name, Replica: pl.Replica, Default: pl.Default()})
			}
		}
		sort.Slice(st.Policies, func(i, j int) bool { return st.Policies[i].Name < st.Policies[j].Name })
		out.Datastores = append(out.Datastores, st)
	}
	out.Images = []scpRouteItem{}
	if site := dest.SiteImage(); site != nil {
		if img, err := site(); err == nil {
			out.ImageNow = strings.TrimSuffix(img.Name, ".iso")
		}
	}
	for _, im := range ims {
		// The manager's own uploads are named hcimig-site-...: they come
		// and go with its builds and are never a choice. Nor is the
		// manager installer: new VMs started from it become managers.
		if !strings.EqualFold(im.DiskFormat, "ISO") || im.Status != "active" || !im.InPool(p.ID) || strings.HasPrefix(im.Name, "hcimig-site-") || dest.ManagerInstaller(im.Name) != "" {
			continue
		}
		out.Images = append(out.Images, scpRouteItem{ID: im.ID, Name: im.Name})
	}
	sort.Slice(out.Images, func(i, j int) bool { return strings.ToLower(out.Images[i].Name) < strings.ToLower(out.Images[j].Name) })
	for _, x := range sw {
		out.Networks = append(out.Networks, scpRouteItem{ID: x.ID, Name: x.Name})
	}
	// Edges: "Edge/port group", the id is the port group's (the scp
	// destination takes either).
	var edgeItems []scpRouteItem
	for _, n := range scp.EdgeNetworks(edges, adm.ID, p.ID) {
		edgeItems = append(edgeItems, scpRouteItem{ID: n.PortID, Name: n.SwitchName + "/" + n.PortName})
	}
	for _, g := range gs {
		out.Groups = append(out.Groups, scpRouteItem{ID: g.ID, Name: g.Name})
	}
	sort.Slice(out.Networks, func(i, j int) bool {
		return strings.ToLower(out.Networks[i].Name) < strings.ToLower(out.Networks[j].Name)
	})
	out.Networks = append(out.Networks, edgeItems...)
	m.mu.Lock()
	for n, d := range m.Dests {
		if d.Driver == "scp" && d.Params["connection"] == conn && d.Params["pool"] == p.ID {
			out.Existing = append(out.Existing, n)
		}
	}
	m.mu.Unlock()
	sort.Strings(out.Existing)
	return out, nil
}

// hSCPRoute: GET /api/connections/<scp>/scp/pools/<pool>/route lists the
// choices; POST {"storage", "network", "group", "name"} adds the SCP
// destination of the pool (its datastore and the network the copy uses).
func (m *Manager) hSCPRoute(w http.ResponseWriter, r *http.Request, c *Connection, pool string) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		wrongMethod(w, "GET or POST")
		return
	}
	var in struct {
		Name    string `json:"name"`
		Storage string `json:"storage"`
		Network string `json:"network"`
		Group   string `json:"group"`
		// StoragePolicy: a policy of the named datastore (id or name).
		// Image: an ISO image already in SCP to boot the new VMs from.
		StoragePolicy string `json:"storage_policy"`
		Image         string `json:"image"`
	}
	if r.Method == http.MethodPost {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
	}
	ch, err := m.scpRouteRead(c.Name, pool)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, ch)
		return
	}
	pick := func(items []scpRouteItem, want, what string) (scpRouteItem, error) {
		for _, x := range items {
			if x.ID == want || strings.EqualFold(x.Name, want) {
				return x, nil
			}
		}
		return scpRouteItem{}, fmt.Errorf("the admin project has no %s %q in resource pool %s", what, want, ch.PoolName)
	}
	if strings.TrimSpace(in.Network) == "" {
		fail(w, 400, errors.New("choose the network the new VMs use while they copy (network): a classic network or an edge port group of the admin project in this pool that reaches this manager"))
		return
	}
	net, err := pick(ch.Networks, in.Network, "classic network or edge port group")
	if err != nil {
		fail(w, 400, err)
		return
	}
	// The names beside the ids, for the destination's card (the driver
	// reads only the ids).
	params := map[string]string{"connection": c.Name, "pool": ch.Pool, "network": net.ID, "network_name": net.Name, "pool_name": ch.PoolName}
	if in.Storage != "" {
		found := false
		for _, d := range ch.Datastores {
			if d.ID == in.Storage || strings.EqualFold(d.Name, in.Storage) {
				params["storage"], params["storage_name"], found = d.ID, d.Name, true
			}
		}
		if !found {
			fail(w, 400, fmt.Errorf("resource pool %s has no datastore %q", ch.PoolName, in.Storage))
			return
		}
	}
	if in.StoragePolicy != "" {
		// A policy belongs to a datastore: with the automatic choice the
		// datastore is not known until a VM is made.
		if params["storage"] == "" {
			fail(w, 400, errors.New("a storage policy is chosen together with its datastore: choose the datastore too (storage), or leave the policy empty for SCP's default"))
			return
		}
		found := false
		var names []string
		for _, d := range ch.Datastores {
			if d.ID != params["storage"] {
				continue
			}
			for _, pl := range d.Policies {
				names = append(names, pl.Name)
				if pl.ID == in.StoragePolicy || strings.EqualFold(pl.Name, in.StoragePolicy) {
					params["storage_policy"], params["storage_policy_name"], found = pl.ID, pl.Name, true
				}
			}
		}
		if !found {
			fail(w, 400, fmt.Errorf("datastore %s has no storage policy %q (SCP lists: %s)", params["storage_name"], in.StoragePolicy, orText(strings.Join(names, ", "), "none")))
			return
		}
	}
	if in.Image != "" {
		im, err := pick(ch.Images, in.Image, "ISO image")
		if err != nil {
			fail(w, 400, fmt.Errorf("SCP has no ISO image %q for resource pool %s: upload this manager's boot image in SCP as an ISO image for the pool first, or leave the image empty and the manager uploads it", in.Image, ch.PoolName))
			return
		}
		if why := dest.ManagerInstaller(im.Name); why != "" {
			fail(w, 400, errors.New(why))
			return
		}
		params["image"], params["image_name"] = im.ID, im.Name
	}
	if in.Group != "" {
		g, err := pick(ch.Groups, in.Group, "VM group")
		if err != nil {
			fail(w, 400, err)
			return
		}
		params["group"], params["group_name"] = g.ID, g.Name
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = "scp-" + slugName(ch.PoolName)
	}
	m.mu.Lock()
	if old := m.Dests[name]; old != nil && !(old.Driver == "scp" && old.Params["connection"] == c.Name && old.Params["pool"] == ch.Pool) {
		m.mu.Unlock()
		fail(w, 409, fmt.Errorf("there is a destination called %s already: give this one another name", name)) // as a rename to a name in use
		return
	}
	d := &Destination{Name: name, Driver: "scp", Params: params}
	if old := m.Dests[name]; old != nil {
		d.Times = old.Times
	}
	m.Dests[name] = d
	m.save()
	m.mu.Unlock()
	m.Flush()
	m.tr.Infof("SCP destination %s saved: resource pool %s of SCP %s, network %s", name, ch.PoolName, c.Name, net.Name)
	// Looked at through SCP now, in the background, with exactly these
	// settings: not at the first machine.
	m.checkDestinationLater(name)
	writeJSON(w, 200, map[string]interface{}{"ok": true, "name": name, "checking": true})
}

// slugName: a name as a destination name part ("Pool-A" -> "pool-a").
func slugName(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
