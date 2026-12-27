package scp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Unlimited is the limit SCP gives as -1: no limit.
const Unlimited = -1

// Amount is one quota: its limit (Unlimited = none, 0 = nothing allowed)
// and how much the tenant uses.
type Amount struct {
	Limit int64
	InUse int64
}

// Left is what may still be taken (-1 = no limit; never below 0 otherwise).
func (a Amount) Left() int64 {
	if a.Limit < 0 {
		return Unlimited
	}
	if l := a.Limit - a.InUse; l > 0 {
		return l
	}
	return 0
}

// StorageAmount is the quota of one storage class (storage tag).
type StorageAmount struct {
	Amount
	TagID string
	Name  string // SCP's display name of the storage class
}

// PoolQuota is a tenant's quota in one pool. Storage is in MB, keyed by
// storage tag id.
type PoolQuota struct {
	PoolID   string
	PoolName string
	Cores    Amount
	MemoryMB Amount
	Storage  map[string]StorageAmount
}

// Quotas is a tenant's quota in every pool. A resource SCP lists no row
// for has limit 0: a new tenant has no quota at all (seen on SCP 6.12).
type Quotas struct {
	TenantID   string
	TenantName string
	Pools      map[string]*PoolQuota
	PoolNames  map[string]string // pool id -> name, of the tenant's pools
}

// Pool returns the quota of one pool (all zero if SCP lists none).
func (q *Quotas) Pool(poolID string) PoolQuota {
	if p := q.Pools[poolID]; p != nil {
		return *p
	}
	return PoolQuota{PoolID: poolID}
}

// Quotas reads a tenant's quotas (GET /janus/20180725/quotas?project_id=)
// and reduces them per pool to cores, memory (MB) and each storage class
// ("storage_tag::<id>", MB): limit from az_quotas.hard_limit, in use from
// separated_quotas.in_use. Tenant and pool names are filled in from the
// tenant list: known, or read.
func (c *Client) Quotas(ctx context.Context, tenantID string, known ...Tenant) (*Quotas, error) {
	if tenantID == "" {
		return nil, errors.New("scp: Quotas needs a tenant id (with no tenant, no quota applies: see Room)")
	}
	type row struct {
		Project  str `json:"project_id"`
		Resource str `json:"resource"`
		Name     str `json:"name"`
		AZQuotas []struct {
			AZ    str `json:"az_id"`
			Limit num `json:"hard_limit"`
		} `json:"az_quotas"`
		Separated []struct {
			AZ    str `json:"az_id"`
			InUse num `json:"in_use"`
		} `json:"separated_quotas"`
	}
	rows, err := listOf[row](ctx, c, "/janus/20180725/quotas", filter("project_id", tenantID))
	if err != nil {
		return nil, err
	}
	q := &Quotas{TenantID: tenantID, Pools: map[string]*PoolQuota{}, PoolNames: map[string]string{}}
	pool := func(id string) *PoolQuota {
		p := q.Pools[id]
		if p == nil {
			p = &PoolQuota{PoolID: id, PoolName: id, Storage: map[string]StorageAmount{}}
			q.Pools[id] = p
		}
		return p
	}
	for _, r := range rows {
		if !match(string(r.Project), tenantID) {
			continue
		}
		res := string(r.Resource)
		apply := func(set func(p *PoolQuota, limit *int64, inUse *int64)) {
			for _, a := range r.AZQuotas {
				l := a.Limit.Int64()
				set(pool(string(a.AZ)), &l, nil)
			}
			for _, s := range r.Separated {
				u := s.InUse.Int64()
				set(pool(string(s.AZ)), nil, &u)
			}
		}
		put := func(a *Amount, limit, inUse *int64) {
			if limit != nil {
				a.Limit = *limit
				if a.Limit < 0 {
					a.Limit = Unlimited
				}
			}
			if inUse != nil {
				a.InUse = *inUse
			}
		}
		switch {
		case res == "cores":
			apply(func(p *PoolQuota, l, u *int64) { put(&p.Cores, l, u) })
		case res == "ram":
			apply(func(p *PoolQuota, l, u *int64) { put(&p.MemoryMB, l, u) })
		case strings.HasPrefix(res, "storage_tag::"):
			tag := strings.TrimPrefix(res, "storage_tag::")
			apply(func(p *PoolQuota, l, u *int64) {
				s := p.Storage[tag]
				s.TagID, s.Name = tag, orText(string(r.Name), tag)
				put(&s.Amount, l, u)
				p.Storage[tag] = s
			})
		}
	}
	if len(known) == 0 {
		known, _ = c.Tenants(ctx) // names only: best effort
	}
	for _, t := range known {
		if t.ID != tenantID {
			continue
		}
		q.TenantName = t.Name
		for _, tp := range t.Pools {
			q.PoolNames[tp.ID] = tp.Name
			if p := q.Pools[tp.ID]; p != nil && tp.Name != "" {
				p.PoolName = tp.Name
			}
		}
	}
	return q, nil
}

// Need is what a set of VMs asks for: Count VMs, each with Cores, MemoryMB
// and DiskMB per storage tag id.
type Need struct {
	Count    int
	Cores    int
	MemoryMB int64
	DiskMB   map[string]int64
}

func (n Need) count() int64 {
	if n.Count <= 0 {
		return 1
	}
	return int64(n.Count)
}

func (n Need) forWhat() string {
	if n.count() > 1 {
		return fmt.Sprintf(" for %d VMs", n.count())
	}
	return ""
}

// Fit says whether the VMs fit the tenant's quota in a pool and, if not,
// why, in sentences like SCP's own ("tenant X has 0 cores left in pool
// Demo: needs 2"). q nil means no tenant: the VM stays under the admin
// project and no quota applies (see Room for the pool's capacity).
func Fit(q *Quotas, poolID string, need Need) (bool, string) {
	if q == nil {
		return true, ""
	}
	p := q.Pool(poolID)
	tenant := orText(q.TenantName, q.TenantID)
	pool := orText(q.PoolNames[poolID], orText(p.PoolName, poolID))
	n := need.count()
	var short []string
	lacks := func(a Amount, want int64) bool { return want > 0 && a.Limit >= 0 && a.Left() < want }
	// Each sentence stands whole: the console knows it by its words (ms.tq* in i18n.js).
	if want := int64(need.Cores) * n; lacks(p.Cores, want) {
		short = append(short, fmt.Sprintf("tenant %s has %d cores left in pool %s: needs %d%s", tenant, p.Cores.Left(), pool, want, need.forWhat()))
	}
	if want := need.MemoryMB * n; lacks(p.MemoryMB, want) {
		short = append(short, fmt.Sprintf("tenant %s has %d MB of memory left in pool %s: needs %d MB%s", tenant, p.MemoryMB.Left(), pool, want, need.forWhat()))
	}
	tags := make([]string, 0, len(need.DiskMB))
	for t := range need.DiskMB {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	for _, t := range tags {
		s, ok := p.Storage[t]
		if !ok {
			s = StorageAmount{TagID: t, Name: t}
		}
		if want := need.DiskMB[t] * n; lacks(s.Amount, want) {
			short = append(short, fmt.Sprintf("tenant %s has %d MB of storage %s left in pool %s: needs %d MB%s", tenant, s.Left(), orText(s.Name, t), pool, want, need.forWhat()))
		}
	}
	if len(short) == 0 {
		return true, ""
	}
	return false, strings.Join(short, "; ")
}

// cpuBusy is the CPU use of a cluster above which Room says there is no
// room: vCPUs are overcommitted on HCI, so cores are no hard limit, but a
// cluster this busy should not take more VMs.
const cpuBusy = 0.9

// Room says whether the VMs fit the free capacity of a cluster (from
// Clusters): memory and storage (all disks together, MB) against total
// minus used, and CPU only as "not busier than 90%". Use it when no tenant
// quota applies.
func Room(cl Cluster, need Need) (bool, string) {
	n := need.count()
	name := orText(cl.Name, cl.ID)
	var short []string
	if mem := float64(need.MemoryMB * n); mem > 0 && cl.MemoryTotalMB > 0 {
		if free := cl.MemoryTotalMB - cl.MemoryUsedMB; free < mem {
			short = append(short, fmt.Sprintf("cluster %s has %.0f MB of memory free: needs %.0f MB%s", name, maxf(free, 0), mem, need.forWhat()))
		}
	}
	var disk int64
	for _, mb := range need.DiskMB {
		disk += mb
	}
	if d := float64(disk * n); d > 0 && cl.StorageTotalMB > 0 {
		if free := cl.StorageTotalMB - cl.StorageUsedMB; free < d {
			short = append(short, fmt.Sprintf("cluster %s has %.0f MB of storage free: needs %.0f MB%s", name, maxf(free, 0), d, need.forWhat()))
		}
	}
	if need.Cores > 0 && cl.CPUTotalMHz > 0 && cl.CPUUsedMHz/cl.CPUTotalMHz > cpuBusy {
		short = append(short, fmt.Sprintf("cluster %s's CPU is %.0f%% busy: more VMs would slow the ones there", name, 100*cl.CPUUsedMHz/cl.CPUTotalMHz))
	}
	if len(short) == 0 {
		return true, ""
	}
	return false, strings.Join(short, "; ")
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
