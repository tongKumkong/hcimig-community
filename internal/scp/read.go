package scp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"hcimig/internal/askonce"
	"hcimig/internal/platform"
)

// page is SCP's list answer (document §2.5.3). next_page_num is "" on the
// last page.
type page struct {
	TotalSize   num               `json:"total_size"`
	PageNum     num               `json:"page_num"`
	NextPageNum str               `json:"next_page_num"`
	Data        []json.RawMessage `json:"data"`
}

// maxPages stops a list that never ends (100 rows a page: 100 000 rows).
const maxPages = 1000

// pagesAhead: so many pages are asked for beside those whose turn it is, over all lists of
// a client.
const pagesAhead = 2

// pages fetches every page of a list, page numbers counting from 0, and
// decodes each row with add, in SCP's order. A page takes SCP 6.12 1 to 2 s:
// once the first one has said how many rows there are, the next ones are
// asked for while the one before them is under way.
func (c *Client) pages(ctx context.Context, path string, query url.Values, add func(json.RawMessage) error) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop() // for what was asked ahead and is not needed any more
	type answer struct {
		page
		err error
	}
	ask := func(n int) (a answer) {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("page_num", strconv.Itoa(n))
		q.Set("page_size", strconv.Itoa(maxPageSize))
		a.err = c.call(ctx, http.MethodGet, path, q, nil, &a.page)
		return a
	}
	ahead := map[int]chan answer{}
	got, total := 0, 0
	for n := 0; ; n++ {
		if n >= maxPages {
			return fmt.Errorf("SCP's list %s did not end after %d pages", path, maxPages)
		}
		for k := n + 1; k <= n+pagesAhead && k*maxPageSize < total; k++ {
			if ahead[k] != nil {
				continue
			}
			select {
			case c.ahead <- struct{}{}:
				k, ch := k, make(chan answer, 1)
				ahead[k] = ch
				go func() {
					ch <- ask(k)
					<-c.ahead
				}()
			default: // other lists are at it: this one goes on page by page
			}
		}
		var p answer
		if ahead[n] != nil {
			p = <-ahead[n]
		} else {
			p = ask(n)
		}
		if p.err != nil {
			return p.err
		}
		for _, row := range p.Data {
			if err := add(row); err != nil {
				return oddRow(path, err)
			}
		}
		got, total = got+len(p.Data), p.TotalSize.Int()
		next := strings.TrimSpace(string(p.NextPageNum))
		if len(p.Data) == 0 || next == "" || (total > 0 && got >= total) {
			return nil
		}
		if nn, err := strconv.Atoi(next); err == nil && nn > n+1 {
			n = nn - 1 // SCP says which page is next; follow it
		}
	}
}

func oddRow(path string, err error) error {
	return fmt.Errorf("SCP's list %s has a row in a form this version of hcimig does not understand: %v", path, err)
}

func listOf[T any](ctx context.Context, c *Client, path string, query url.Values) ([]T, error) {
	var out []T
	err := c.list(ctx, path, query, func(raw json.RawMessage) error {
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		out = append(out, v)
		return nil
	})
	return out, err
}

func filter(kv ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Set(kv[i], kv[i+1])
		}
	}
	return q
}

// ---------------------------------------------------------------------------
// Version

// Version is SCP's build.
type Version struct {
	Build  string // e.g. "SCP6.12.0-2026-08-27_18:16:05"
	Number string // e.g. "6.12.0" ("" when Build has no number)
}

var versionNumber = regexp.MustCompile(`\d+\.\d+(\.\d+)*`)

// Version reads SCP's build (GET /janus/20180725/system/version).
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v struct {
		Build str `json:"build_version"`
	}
	if err := c.call(ctx, http.MethodGet, "/janus/20180725/system/version", nil, nil, &v); err != nil {
		return Version{}, err
	}
	return Version{Build: string(v.Build), Number: versionNumber.FindString(string(v.Build))}, nil
}

// ---------------------------------------------------------------------------
// Resource pools, clusters, hosts

// Pool is a resource pool ("az" in the API): one or more HCI clusters, or a
// vCenter.
type Pool struct {
	ID      string
	Name    string
	Type    string // "hci" or "vmware"
	Status  string // "normal" when healthy
	Version string // of the platform behind it, e.g. "6.12.0"
}

// Pools lists the resource pools (GET /janus/20180725/azs).
func (c *Client) Pools(ctx context.Context) ([]Pool, error) {
	rows, err := listOf[struct {
		ID      str `json:"id"`
		Name    str `json:"name"`
		Type    str `json:"type"`
		Status  str `json:"status"`
		Version str `json:"version"`
	}](ctx, c, "/janus/20180725/azs", nil)
	out := make([]Pool, 0, len(rows))
	for _, r := range rows {
		out = append(out, Pool{ID: string(r.ID), Name: string(r.Name), Type: string(r.Type), Status: string(r.Status), Version: string(r.Version)})
	}
	return out, err
}

type usage struct {
	TotalMHz num `json:"total_mhz"`
	UsedMHz  num `json:"used_mhz"`
	TotalMB  num `json:"total_mb"`
	UsedMB   num `json:"used_mb"`
}

// Cluster is one HCI cluster (or vCenter cluster) and its totals.
type Cluster struct {
	ID        string
	PoolID    string
	Name      string
	IP        string
	Type      string // "hci" or "vmware"
	Version   string
	Status    string
	TenantIDs []string

	CPUTotalMHz, CPUUsedMHz       float64
	MemoryTotalMB, MemoryUsedMB   float64
	StorageTotalMB, StorageUsedMB float64
}

// Clusters lists the clusters of all pools (GET /janus/20210725/clusters).
func (c *Client) Clusters(ctx context.Context) ([]Cluster, error) {
	rows, err := listOf[struct {
		ID         str   `json:"id"`
		AZ         str   `json:"az_id"`
		Name       str   `json:"name"`
		IP         str   `json:"ip"`
		Type       str   `json:"type"`
		Version    str   `json:"version"`
		Status     str   `json:"status"`
		ProjectIDs []str `json:"project_ids"`
		CPU        usage `json:"cpu"`
		Memory     usage `json:"memory"`
		Storage    usage `json:"storage"`
	}](ctx, c, "/janus/20210725/clusters", nil)
	out := make([]Cluster, 0, len(rows))
	for _, r := range rows {
		cl := Cluster{ID: string(r.ID), PoolID: string(r.AZ), Name: string(r.Name), IP: string(r.IP), Type: string(r.Type),
			Version: string(r.Version), Status: string(r.Status),
			CPUTotalMHz: float64(r.CPU.TotalMHz), CPUUsedMHz: float64(r.CPU.UsedMHz),
			MemoryTotalMB: float64(r.Memory.TotalMB), MemoryUsedMB: float64(r.Memory.UsedMB),
			StorageTotalMB: float64(r.Storage.TotalMB), StorageUsedMB: float64(r.Storage.UsedMB)}
		for _, p := range r.ProjectIDs {
			cl.TenantIDs = append(cl.TenantIDs, string(p))
		}
		out = append(out, cl)
	}
	return out, err
}

// Host is one physical node.
type Host struct {
	ID        string
	Name      string
	IP        string
	PoolID    string
	ClusterID string
	Status    string // "running" when up

	CPUCores         int
	CPUSockets       int // processors
	CoresPerCPU      int // cores of each
	CPUTotalMHz      float64
	CPUUsedMHz       float64
	CPUAllocRatio    float64 // overcommit ratio of virtual to physical cores
	MemoryTotalMB    float64
	MemoryUsedMB     float64
	MemoryAllocMaxMB float64 // memory VMs may be given on this host
}

// Hosts lists the physical nodes of all pools (GET /janus/20190725/hosts).
func (c *Client) Hosts(ctx context.Context) ([]Host, error) {
	rows, err := listOf[struct {
		ID        str `json:"id"`
		Name      str `json:"name"`
		IP        str `json:"ip"`
		AZ        str `json:"az_id"`
		ClusterID str `json:"cluster_id"`
		Status    str `json:"status"`
		CPU       struct {
			Cores      num `json:"core_count"`
			Sockets    num `json:"socket_count"`
			PerSocket  num `json:"cores_per_socket"`
			TotalMHz   num `json:"total_mhz"`
			UsedMHz    num `json:"used_mhz"`
			AllocRatio num `json:"allocation_ratio"`
		} `json:"cpu"`
		Memory struct {
			TotalMB  num `json:"total_mb"`
			UsedMB   num `json:"used_mb"`
			AllocMax num `json:"allocation_max"`
		} `json:"memory"`
	}](ctx, c, "/janus/20190725/hosts", nil)
	out := make([]Host, 0, len(rows))
	for _, r := range rows {
		out = append(out, Host{ID: string(r.ID), Name: string(r.Name), IP: string(r.IP), PoolID: string(r.AZ), ClusterID: string(r.ClusterID),
			Status: string(r.Status), CPUCores: r.CPU.Cores.Int(), CPUSockets: r.CPU.Sockets.Int(), CoresPerCPU: r.CPU.PerSocket.Int(), CPUTotalMHz: float64(r.CPU.TotalMHz), CPUUsedMHz: float64(r.CPU.UsedMHz),
			CPUAllocRatio: float64(r.CPU.AllocRatio), MemoryTotalMB: float64(r.Memory.TotalMB), MemoryUsedMB: float64(r.Memory.UsedMB),
			MemoryAllocMaxMB: float64(r.Memory.AllocMax)})
	}
	return out, err
}

// ---------------------------------------------------------------------------
// Tenants

// Tenant is an SCP tenant ("project" in the API) and the pools it may use.
type Tenant struct {
	ID       string
	Name     string
	UserName string // the tenant's administrator
	Role     string // "tenant", or "admin" for SCP's own admin project
	Enabled  bool
	Pools    []TenantPool
}

// TenantPool is a pool linked to a tenant.
type TenantPool struct {
	ID   string
	Name string
	Type string
}

// HasPool reports whether the tenant may use the pool.
func (t Tenant) HasPool(poolID string) bool {
	for _, p := range t.Pools {
		if p.ID == poolID {
			return true
		}
	}
	return false
}

// Tenants lists the tenants (GET /janus/20190725/projects).
func (c *Client) Tenants(ctx context.Context) ([]Tenant, error) {
	rows, err := listOf[struct {
		ID       str `json:"id"`
		Name     str `json:"name"`
		UserName str `json:"user_name"`
		Role     str `json:"role_type"`
		Enabled  num `json:"enabled"`
		AZs      []struct {
			ID   str `json:"az_id"`
			Name str `json:"az_name"`
			Type str `json:"type"`
		} `json:"azs"`
	}](ctx, c, "/janus/20190725/projects", nil)
	out := make([]Tenant, 0, len(rows))
	for _, r := range rows {
		t := Tenant{ID: string(r.ID), Name: string(r.Name), UserName: string(r.UserName), Role: string(r.Role), Enabled: r.Enabled != 0}
		for _, a := range r.AZs {
			t.Pools = append(t.Pools, TenantPool{ID: string(a.ID), Name: string(a.Name), Type: string(a.Type)})
		}
		out = append(out, t)
	}
	return out, err
}

// AdminTenant finds SCP's own admin project (role_type "admin"). VMs made
// directly on HCI sit there; with no tenant hand-over their groups belong to
// it (Groups, CreateGroup).
func (c *Client) AdminTenant(ctx context.Context) (Tenant, error) {
	all, err := c.Tenants(ctx)
	if err != nil {
		return Tenant{}, err
	}
	var hits []Tenant
	for _, t := range all {
		if t.Role == "admin" {
			hits = append(hits, t)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return Tenant{}, errors.New("SCP lists no admin project (role_type \"admin\") among its tenants: the account in use may not be SCP's administrator")
	}
	return Tenant{}, fmt.Errorf("SCP lists %d projects with role_type \"admin\"; pick the tenant explicitly", len(hits))
}

// ---------------------------------------------------------------------------
// Networks

// VPC is a tenant's VPC network in one pool.
type VPC struct {
	ID       string
	Name     string
	TenantID string
	PoolID   string
	Status   string
	Shared   bool
}

// VPCs lists VPCs, of one tenant and pool when given ("" = all)
// (GET /janus/20180725/vpcs).
func (c *Client) VPCs(ctx context.Context, tenantID, poolID string) ([]VPC, error) {
	rows, err := listOf[struct {
		ID      str `json:"id"`
		Name    str `json:"name"`
		Project str `json:"project_id"`
		AZ      str `json:"az_id"`
		Status  str `json:"status"`
		Shared  num `json:"shared"`
	}](ctx, c, "/janus/20180725/vpcs", filter("project_id", tenantID, "az_id", poolID))
	var out []VPC
	for _, r := range rows {
		if !match(string(r.Project), tenantID) || !match(string(r.AZ), poolID) {
			continue
		}
		out = append(out, VPC{ID: string(r.ID), Name: string(r.Name), TenantID: string(r.Project), PoolID: string(r.AZ), Status: string(r.Status), Shared: r.Shared != 0})
	}
	return out, err
}

// Subnet is a subnet of a VPC.
type Subnet struct {
	ID       string
	Name     string
	VPCID    string
	TenantID string
	PoolID   string
	CIDR     string
	Gateway  string
	DHCP     bool
	Visible  bool // false for the hidden "WAN Subnet" SCP adds to each VPC
	Ranges   []AddressRange
}

// AddressRange is a range of addresses SCP hands out in a subnet.
type AddressRange struct {
	Start, End string
}

// Subnets lists subnets, of one tenant and VPC when given ("" = all)
// (GET /janus/20180725/subnets).
func (c *Client) Subnets(ctx context.Context, tenantID, vpcID string) ([]Subnet, error) {
	rows, err := listOf[struct {
		ID      str  `json:"id"`
		Name    str  `json:"name"`
		VPC     str  `json:"vpc_id"`
		Project str  `json:"project_id"`
		AZ      str  `json:"az_id"`
		CIDR    str  `json:"cidr"`
		Gateway str  `json:"gateway_ip"`
		DHCP    num  `json:"enable_dhcp"`
		Visible *num `json:"is_visible"`
		Pools   []struct {
			Start str `json:"start"`
			End   str `json:"end"`
		} `json:"allocation_pools"`
	}](ctx, c, "/janus/20180725/subnets", filter("project_id", tenantID, "vpc_id", vpcID))
	var out []Subnet
	for _, r := range rows {
		if !match(string(r.Project), tenantID) || !match(string(r.VPC), vpcID) {
			continue
		}
		s := Subnet{ID: string(r.ID), Name: string(r.Name), VPCID: string(r.VPC), TenantID: string(r.Project), PoolID: string(r.AZ),
			CIDR: string(r.CIDR), Gateway: string(r.Gateway), DHCP: r.DHCP != 0, Visible: r.Visible == nil || *r.Visible != 0}
		for _, p := range r.Pools {
			s.Ranges = append(s.Ranges, AddressRange{Start: string(p.Start), End: string(p.End)})
		}
		out = append(out, s)
	}
	return out, err
}

// Switch is a classic-network virtual switch. Tenants own them too.
type Switch struct {
	ID       string
	Name     string
	TenantID string
	PoolID   string
}

// ClassicSwitches lists classic-network switches, of one tenant and pool
// when given ("" = all) (GET /janus/20180725/classic-dvswitches).
func (c *Client) ClassicSwitches(ctx context.Context, tenantID, poolID string) ([]Switch, error) {
	rows, err := listOf[struct {
		ID      str `json:"id"`
		Name    str `json:"name"`
		Project str `json:"project_id"`
		AZ      str `json:"az_id"`
	}](ctx, c, "/janus/20180725/classic-dvswitches", filter("project_id", tenantID, "az_id", poolID))
	var out []Switch
	for _, r := range rows {
		if !match(string(r.Project), tenantID) || !match(string(r.AZ), poolID) {
			continue
		}
		out = append(out, Switch{ID: string(r.ID), Name: string(r.Name), TenantID: string(r.Project), PoolID: string(r.AZ)})
	}
	return out, err
}

// Edge is a classic network's physical edge: HCI's edge, with its VLAN
// port groups. SCP lists them per pool, owned by a tenant (on the lab's
// SCP 6.12 every edge belongs to the admin project). A card on an edge is
// device_id = the edge, port_id = the port group (seen on admin VMs on
// an edge of the lab's SCP, 2026-12-04).
type Edge struct {
	ID, Name         string
	TenantID, PoolID string
	Enabled          bool
	Groups           []PortGroup
}

// PortGroup is a VLAN group of an edge: "access" with one VLAN, or a trunk.
type PortGroup struct {
	ID, Name, Type string
	VLAN           string // access: the VLAN id (vlan_id, or vlan_range when SCP leaves that empty)
	Range          string // trunk: the VLANs it carries ("all")
	Native         int    // trunk: the VLAN of what comes without a tag (pvid); 0: not told
}

// Edges lists the classic network's edges, of one tenant and pool when
// given ("" = all) (GET /janus/20180725/classic-bvswitches, SCP 6.3.80+).
func (c *Client) Edges(ctx context.Context, tenantID, poolID string) ([]Edge, error) {
	rows, err := listOf[struct {
		ID      str  `json:"id"`
		Name    str  `json:"name"`
		Project str  `json:"project_id"`
		AZ      str  `json:"az_id"`
		Enable  *num `json:"enable"`
		Groups  []struct {
			ID    str `json:"id"`
			Name  str `json:"name"`
			Type  str `json:"type"`
			VLAN  str `json:"vlan_id"`
			Range str `json:"vlan_range"`
			PVID  str `json:"pvid"`
		} `json:"vlan_group"`
	}](ctx, c, "/janus/20180725/classic-bvswitches", filter("project_id", tenantID, "az_id", poolID))
	var out []Edge
	for _, r := range rows {
		if !match(string(r.Project), tenantID) || !match(string(r.AZ), poolID) {
			continue
		}
		e := Edge{ID: string(r.ID), Name: string(r.Name), TenantID: string(r.Project), PoolID: string(r.AZ), Enabled: r.Enable == nil || *r.Enable != 0}
		for _, g := range r.Groups {
			pg := PortGroup{ID: string(g.ID), Name: string(g.Name), Type: string(g.Type), VLAN: string(g.VLAN), Range: string(g.Range)}
			pg.Native, _ = strconv.Atoi(string(g.PVID))
			if pg.VLAN == "" && pg.Type == "access" {
				pg.VLAN = pg.Range // SCP 6.12 leaves vlan_id empty: an access group's VLAN is its range ("41")
			}
			e.Groups = append(e.Groups, pg)
		}
		out = append(out, e)
	}
	return out, err
}

// match is a client-side filter: SCP is asked to filter too, but an SCP
// that ignores a parameter must not hand back other tenants' objects.
func match(have, want string) bool { return want == "" || have == want }

// ---------------------------------------------------------------------------
// VM groups

// Group is a tenant's VM group in one pool.
type Group struct {
	ID       string
	Name     string
	TenantID string
	PoolID   string
	ParentID string
}

type groupRow struct {
	ID       str `json:"id"`
	Name     str `json:"name"`
	Project  str `json:"project_id"`
	AZ       str `json:"az_id"`
	ParentID str `json:"parent_id"`
}

func (r groupRow) group() Group {
	return Group{ID: string(r.ID), Name: string(r.Name), TenantID: string(r.Project), PoolID: string(r.AZ), ParentID: string(r.ParentID)}
}

// Groups lists the VM groups of a tenant in a pool
// (GET /janus/20180725/server-groups).
func (c *Client) Groups(ctx context.Context, tenantID, poolID string) ([]Group, error) {
	rows, err := listOf[groupRow](ctx, c, "/janus/20180725/server-groups", filter("project_id", tenantID, "az_id", poolID))
	var out []Group
	for _, r := range rows {
		if !match(string(r.Project), tenantID) || !match(string(r.AZ), poolID) {
			continue
		}
		out = append(out, r.group())
	}
	return out, err
}

// ---------------------------------------------------------------------------
// VMs

// Server is a VM as SCP sees it.
type Server struct {
	ID          string // SCP's own id: neither HCI's vmid nor its uuid
	Name        string
	Description string
	PoolID      string
	TenantID    string
	TenantName  string
	GroupID     string
	GroupName   string
	Status      string // e.g. "running", "stopped"
	PowerState  string // "on" or "off"
	HostName    string // the node it runs on ("<自动选择>" = automatic, when stopped)
	Cores       int
	MemoryMB    int64
	Disks       []Disk
	Cards       []Card
	CDs         []CD
	TagIDs      []string // the VM's tags, by id (tags.go)
	// TPM: the VM's virtual TPM as its record says it: "2.0"
	// (advance_param.tpm 1), "none" (the field is there and 0), "" (the
	// record does not carry it: not known).
	TPM string
	// UUID: the hardware id it was made with (advance_param.uuid with use_uuid 1); ""
	// for one that the platform chose, which its record does not say.
	UUID string
	// UEFI: its firmware (advance_param.bios.bios_type).
	UEFI bool
	// CDFirst: the VM starts from its CD drive before its disk; BootKnown: its
	// record says so (advance_param.boot_order).
	CDFirst, BootKnown bool
	// VirtIO: the disks are VirtIO disks, by what the first of them says itself; BusKnown: it
	// says so. The VM's use_vblk does not tell (SwitchToDisk).
	VirtIO, BusKnown bool
	// ToolsInstalled: vtool_installed is 1. The same flag HCI shows as
	// "vmTools: Running"; ToolsKnown when the record has the field.
	ToolsInstalled, ToolsKnown bool

	// Encrypted: the platform keeps the VM's disks encrypted, and hands them to
	// a reader from outside as they lie there (its guide for backup products).
	Encrypted bool

	// For a VM that is read as a source (source.go).
	PoolName    string
	Kind        string // "vm"; templates and others are not VMs to migrate
	Arch        string // "vmware" for a VM on a VMware pool SCP only manages
	OSType      string // the platform's code: "l2664", "ws1964", ...
	OSName      string
	StorageName string
	// Protection: what the platform itself already does with this VM
	// regularly. A copy made from outside must not get in its way.
	Protected      bool   // a backup or disaster-recovery policy covers it
	ProtectionName string // the policy's name
	ProtectionType string
	Schedules      int // scheduled-snapshot policies
	BackupFiles    int // backups the platform keeps of it
}

// CD is one CD drive of a VM as SCP reads it.
type CD struct {
	ID       string // "ide2"
	ImageID  string // the SCP image in it, when it is one
	Location string // "<datastore>:iso/<file>.iso", "" = empty
}

// truthy reads a flag SCP sends as 1, "1", true or "true" (0, "", null and
// false are no).
func truthy(raw json.RawMessage) bool {
	switch strings.ToLower(strings.Trim(strings.TrimSpace(string(raw)), `"`)) {
	case "", "0", "false", "null", "no", "off", "disable", "disabled":
		return false
	}
	return true
}

// recordTPM: a VM's TPM from its record's advance_param (GET
// /janus/20220725/servers/{id}): "tpm", seen on SCP 6.12 as 1 on VMs with
// a TPM and 0 on the others (a VM made with advanced_option.tpm_enabled 1
// reads back tpm 1), or "tpm_enabled" in the same block as a second name.
// The value may be a number, a bool or a string. "2.0" on, "none" off, ""
// when the block carries neither (the older reads carry no TPM field at
// all) or the value is not one of those. As a source read: not yet run on
// a real SCP.
func recordTPM(advParam json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(advParam, &m) != nil {
		return ""
	}
	for _, k := range []string{"tpm", "tpm_enabled"} {
		switch strings.ToLower(strings.Trim(strings.TrimSpace(string(m[k])), `"`)) {
		case "1", "true":
			return "2.0"
		case "0", "false":
			return "none"
		}
	}
	return ""
}

// recordUUID: the hardware id that a VM was given, from its record's advance_param (seen
// on a real SCP: {"use_uuid": 1, "uuid": "..."} after a creation with one, use_uuid 0
// and no id without).
func recordUUID(advParam json.RawMessage) string {
	var m struct {
		Use  str `json:"use_uuid"`
		UUID str `json:"uuid"`
	}
	if json.Unmarshal(advParam, &m) != nil || m.Use != "1" && !strings.EqualFold(string(m.Use), "true") {
		return ""
	}
	return strings.ToLower(string(m.UUID))
}

// countItems is the length of a JSON list (0 for anything else).
func countItems(raw json.RawMessage) int {
	var l []json.RawMessage
	if json.Unmarshal(raw, &l) != nil {
		return 0
	}
	return len(l)
}

// BackingUp reports whether the platform shows the VM as being backed up
// right now (by its own policy, by other backup software, or by a reader
// of hcimig whose lock has not ended yet).
func (s Server) BackingUp() bool { return strings.Contains(strings.ToLower(s.Status), "backup") }

// Disk is one VM disk.
type Disk struct {
	ID           string
	SizeMB       int64
	StorageTagID string
	Allocation   string // "metadata" (dynamic), "off" (thin), "full"; "" not said
	// Kind: "share_disk", "physical_disk" or "rdm_disk" for a disk that the
	// platform hands to no reader from outside (keptDisks); anything else ("",
	// "new_disk", "derive_disk") is an ordinary one.
	Kind string
	// The datastore it lies on: Datastore.ID, and its name. One of them may be
	// missing.
	StorageID, StorageName string
}

// Card is a VM network card. Servers and Server fill it from SCP; Place
// takes it to say where each card goes.
//
// A card goes EITHER onto a VPC (VPCID and SubnetID, optionally a fixed IP)
// OR onto a classic switch (SwitchID, and SwitchName for SCP's display).
// The VPC form was run on a real SCP 6.12. The classic form is from the
// document (§4.11.2.4.4 networks and the §4.11.2.5.3 edit example:
// device_id, name, port_id "12345678"), not yet tried on a real SCP.
type Card struct {
	VIFID     string // "net0", "net1", ...
	Connected bool
	Model     string // "virtio", "e1000", ...; "" leaves it as it is
	MAC       string // kept as it is: the guest's network setup follows it

	VPCID    string
	SubnetID string
	IP       string // fixed address in the subnet; "" = DHCP / unchanged

	SwitchID   string // classic switch or edge ("device_id" in the API)
	SwitchName string
	PortID     string // an edge's VLAN port group ("port_id"); "" on a switch

	NetworkType string // read only: "vpc", or "" for classic

	// Extra: every field SCP returned for this card, as it returned it.
	// An edit sends them back unchanged except the network's own, so a
	// place never changes a setting nobody asked about (seen on SCP 6.12:
	// an edit without them turned the card's jumbo frames off).
	Extra map[string]interface{}
}

// seat is where a system inside the VM finds the card (inventory.NIC.Seat). HCI puts
// its first six cards on the first PCI bus, "net0" as device 18, "net1" as 19 (both
// read in a Windows on HCI 6.x, 2026-12-25); of further ones nothing is said.
func (c Card) seat() string {
	n, err := strconv.Atoi(strings.TrimPrefix(c.VIFID, "net"))
	if err != nil || n < 0 || n > 5 || !strings.HasPrefix(c.VIFID, "net") {
		return ""
	}
	id := map[string]string{"virtio": "1af4:", "e1000": "8086:100e", "rtl8139": "10ec:8139"}[strings.ToLower(c.Model)]
	return strings.TrimSpace(fmt.Sprintf("pci:0000:00:%02x.0 %s", 18+n, id))
}

type serverRow struct {
	Description str             `json:"description"`
	ID          str             `json:"id"`
	Name        str             `json:"name"`
	AZ          str             `json:"az_id"`
	Project     str             `json:"project_id"`
	ProjectName str             `json:"project_name"`
	GroupID     str             `json:"group_id"`
	GroupName   str             `json:"group_name"`
	Status      str             `json:"status"`
	PowerState  str             `json:"power_state"`
	HostName    str             `json:"host_name"`
	Cores       num             `json:"cores"`
	MemoryMB    num             `json:"memory_mb"`
	AZName      str             `json:"az_name"`
	VMType      str             `json:"vmtype"`
	Arch        str             `json:"arch_type"`
	OSType      str             `json:"os_type"`
	OSName      str             `json:"os_name"`
	StorageName str             `json:"storage_name"`
	InProt      json.RawMessage `json:"in_protection"`
	ProtEnable  json.RawMessage `json:"protection_enable"`
	ProtName    str             `json:"protection_name"`
	ProtType    str             `json:"protection_type"`
	Schedules   json.RawMessage `json:"schedule_policies"`
	BackupFiles num             `json:"backup_file_count"`
	VTool       json.RawMessage `json:"vtool_installed"`
	Encrypted   json.RawMessage `json:"encrypted"`
	// The VM's TPM is in advance_param (recordTPM).
	AdvParam json.RawMessage `json:"advance_param"`
	CDRoms   []struct {
		ID       str `json:"id"`
		ImageID  str `json:"image_id"`
		Location str `json:"location"`
	} `json:"cdroms"`
	Disks []struct {
		ID     str `json:"id"`
		SizeMB num `json:"size_mb"`
		Tag    str `json:"storage_tag_id"`
		Alloc  str `json:"preallocate"`
		Store  str `json:"storage_id"`
		On     str `json:"storage_name"`
		Kind   str `json:"physical_disk_type"` // in the list
		Type   str `json:"type"`               // in the VM's own record

		VirtIO json.RawMessage `json:"use_virtio"`
	} `json:"disks"`
	// Tags: the VM's tags, by id (tags.go; from the document only).
	Tags []struct {
		ID str `json:"id"`
	} `json:"tags"`
	Networks []struct {
		VIFID       str `json:"vif_id"`
		Connect     num `json:"connect"`
		Model       str `json:"model"`
		MAC         str `json:"mac_address"`
		VPCID       str `json:"vpc_id"`
		SubnetID    str `json:"subnet_id"`
		IP          str `json:"ip_address"`
		DeviceID    str `json:"device_id"`
		PortID      str `json:"port_id"`
		Name        str `json:"name"`
		NetworkType str `json:"network_type"`
	} `json:"networks"`
	rawNets []map[string]interface{}
}

// UnmarshalJSON keeps each card's fields as SCP sent them (Card.Extra).
func (r *serverRow) UnmarshalJSON(b []byte) error {
	type plain serverRow
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var raw struct {
		Networks []map[string]interface{} `json:"networks"`
	}
	json.Unmarshal(b, &raw)
	*r = serverRow(p)
	r.rawNets = raw.Networks
	return nil
}

func (r serverRow) server() Server {
	s := Server{ID: string(r.ID), Name: string(r.Name), Description: string(r.Description), PoolID: string(r.AZ), TenantID: string(r.Project), TenantName: string(r.ProjectName),
		GroupID: string(r.GroupID), GroupName: string(r.GroupName), Status: string(r.Status), PowerState: string(r.PowerState),
		HostName: string(r.HostName), Cores: r.Cores.Int(), MemoryMB: r.MemoryMB.Int64(), Encrypted: truthy(r.Encrypted),
		PoolName: string(r.AZName), Kind: string(r.VMType), Arch: string(r.Arch), OSType: string(r.OSType), OSName: string(r.OSName), StorageName: string(r.StorageName),
		Protected:      truthy(r.InProt) || truthy(r.ProtEnable),
		ProtectionName: string(r.ProtName), ProtectionType: string(r.ProtType), Schedules: countItems(r.Schedules), BackupFiles: r.BackupFiles.Int()}
	if len(r.VTool) > 0 && string(r.VTool) != "null" {
		s.ToolsKnown, s.ToolsInstalled = true, strings.Trim(strings.TrimSpace(string(r.VTool)), `"`) == "1" // -1 failed, -2 not supported
	}
	s.TPM, s.UUID = recordTPM(r.AdvParam), recordUUID(r.AdvParam)
	s.UEFI = strings.Contains(strings.ToUpper(recordBIOS(r.AdvParam)), "UEFI")
	var boot struct {
		Order str `json:"boot_order"`
	}
	json.Unmarshal(r.AdvParam, &boot)
	s.CDFirst, s.BootKnown = string(boot.Order) == bootOrder(true), boot.Order != ""
	if len(r.Disks) > 0 {
		v := r.Disks[0].VirtIO
		s.VirtIO, s.BusKnown = truthy(v), len(v) > 0 && string(v) != "null"
	}
	for _, cd := range r.CDRoms {
		s.CDs = append(s.CDs, CD{ID: string(cd.ID), ImageID: string(cd.ImageID), Location: string(cd.Location)})
	}
	for _, d := range r.Disks {
		s.Disks = append(s.Disks, Disk{ID: string(d.ID), SizeMB: d.SizeMB.Int64(), Kind: orText(string(d.Kind), string(d.Type)),
			StorageID: string(d.Store), StorageName: string(d.On), StorageTagID: string(d.Tag), Allocation: string(d.Alloc)})
	}
	for _, t := range r.Tags {
		if t.ID != "" {
			s.TagIDs = append(s.TagIDs, string(t.ID))
		}
	}
	for i, n := range r.Networks {
		cd := Card{VIFID: string(n.VIFID), Connected: n.Connect != 0, Model: string(n.Model), MAC: string(n.MAC),
			VPCID: string(n.VPCID), SubnetID: string(n.SubnetID), IP: string(n.IP), SwitchID: string(n.DeviceID),
			SwitchName: string(n.Name), PortID: string(n.PortID), NetworkType: string(n.NetworkType)}
		if i < len(r.rawNets) {
			cd.Extra = r.rawNets[i]
			if cd.IP == "" {
				// The address may come back as it is sent: ip_info.ip_address.
				if ii, ok := cd.Extra["ip_info"].(map[string]interface{}); ok {
					cd.IP, _ = ii["ip_address"].(string)
				}
			}
		}
		s.Cards = append(s.Cards, cd)
	}
	return s
}

// Servers lists VMs, of one pool and tenant when given ("" = all)
// (GET /janus/20180725/servers). VMs made directly on HCI appear here too,
// under the admin tenant.
func (c *Client) Servers(ctx context.Context, poolID, tenantID string) ([]Server, error) {
	rows, err := listOf[serverRow](ctx, c, "/janus/20180725/servers", filter("az_id", poolID, "project_id", tenantID))
	var out []Server
	for _, r := range rows {
		if !match(string(r.AZ), poolID) || !match(string(r.Project), tenantID) {
			continue
		}
		out = append(out, r.server())
	}
	if err == nil && tenantID == "" {
		c.vmPages.Store(int32(len(rows)/maxPageSize + 1))
	}
	return out, err
}

// Named lists the VMs of a pool ("" = all) that have one of these names. SCP is asked for each
// name (6.12 gives the VMs whose name holds it, in any case: the lab, 2026-12-27), or once for
// all of the pool's VMs, when that is less: at this moment more names are looked for than that
// list had pages the last time. All who look then share it.
func (c *Client) Named(ctx context.Context, poolID string, names ...string) ([]Server, error) {
	n := int32(len(names))
	now := c.looking.Add(n)
	defer c.looking.Add(-n)
	single := now <= 1 || now <= c.vmPages.Load()
	want := map[string]bool{}
	for _, name := range names {
		want[name] = true
		single = single && isASCII(name) // how SCP compares others was not seen
	}
	var out []Server
	for name := range want {
		if !single {
			break
		}
		rows, err := listOf[serverRow](ctx, c, "/janus/20180725/servers", filter("az_id", poolID, "name", name))
		if err != nil && !Refused(err) {
			return nil, err
		}
		single = err == nil // else it takes no name
		for _, r := range rows {
			if string(r.Name) == name && match(string(r.AZ), poolID) {
				out = append(out, r.server())
			}
		}
	}
	if single {
		return out, nil
	}
	all, err := c.Servers(Sharing(ctx, askonce.Anew), poolID, "")
	out = nil
	for _, s := range all {
		if want[s.Name] {
			out = append(out, s)
		}
	}
	return out, err
}

func isASCII(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r > '~' }) < 0
}

// Server reads one VM (GET /janus/20220725/servers/{id}).
func (c *Client) Server(ctx context.Context, id string) (Server, error) {
	if id == "" {
		return Server{}, errors.New("scp: no VM id given")
	}
	_, s, err := c.record(ctx, id)
	return s, err
}

// FindVM finds the VM with this id or, among all, the only one with this name.
// One that is gone is not looked for in the list of all: some pages, each of which
// SCP takes seconds for.
func (c *Client) FindVM(ctx context.Context, ref string) (Server, error) {
	s, err := c.Server(ctx, ref)
	switch {
	case !IsNotFound(err):
		return s, err
	case platform.IsUUID(ref) && noSuch(err):
		return s, platform.NoVM("it has no VM with the id " + ref)
	case platform.IsUUID(ref):
		return s, err
	}
	all, err := c.Named(ctx, "", ref)
	if err != nil {
		return s, err
	}
	n := 0
	for _, v := range all {
		if v.Name == ref {
			s = v
			n++
		}
	}
	switch n {
	case 0:
		return s, platform.NoVM(fmt.Sprintf("no VM with the id or exact name %q (--list-vms shows them)", ref))
	case 1:
		return s, nil
	}
	return Server{}, fmt.Errorf("%d VMs are named %q; use the id", n, ref)
}

// Load is what SCP shows of a VM's work.
func (c *Client) Load(ctx context.Context, id string) (platform.Load, error) {
	l := platform.NoLoad
	var r struct {
		Cores num `json:"cores"`
		CPU   struct {
			Ratio *num `json:"ratio"` // of all its processors, 0 to 1
		} `json:"cpu_status"`
		IO struct {
			Writes *num `json:"write_iops"`
		} `json:"io_status"`
	}
	if err := c.call(ctx, http.MethodGet, "/janus/20220725/servers/"+url.PathEscape(id), nil, nil, &r); err != nil {
		return l, err
	}
	if l.Of = r.Cores.Int(); r.CPU.Ratio != nil {
		l.CPUs = float64(*r.CPU.Ratio) * float64(l.Of)
	}
	if r.IO.Writes != nil {
		l.Writes = float64(*r.IO.Writes)
	}
	return l, nil
}

// anyMAC: at least one card carries a MAC address.
func anyMAC(cards []Card) bool {
	for _, cd := range cards {
		if cd.MAC != "" {
			return true
		}
	}
	return false
}

// normMAC makes "FE-FC-FE-00-00-01" and "fe:fc:fe:00:00:01" equal.
func normMAC(m string) string {
	return strings.ToLower(strings.NewReplacer("-", ":", ".", "", " ", "").Replace(strings.TrimSpace(m)))
}

// FindServer finds the SCP record of a VM hcimig made on an HCI cluster:
// SCP's id is its own, so the match is the exact name inside the pool,
// confirmed by the MAC address of one of its cards (any case). With no MACs
// given the name alone must be unique.
//
// owners, when given, are the projects the VM may be in (the admin
// project, where a VM made on HCI appears, and the tenant it is handed
// to): a match in any other project is never the VM. When only such
// matches are found the error is an *ElsewhereError, which names them.
func (c *Client) FindServer(ctx context.Context, poolID, name string, macs []string, owners ...string) (Server, error) {
	if poolID == "" || name == "" {
		return Server{}, errors.New("scp: FindServer needs the pool and the VM name")
	}
	all, err := c.Named(ctx, poolID, name)
	if err != nil {
		return Server{}, err
	}
	return c.FindIn(ctx, all, poolID, name, macs, owners...)
}

// FindIn is FindServer in a list of VMs that the caller has (Named).
func (c *Client) FindIn(ctx context.Context, all []Server, poolID, name string, macs []string, owners ...string) (Server, error) {
	want := map[string]bool{}
	for _, m := range macs {
		if m = normMAC(m); m != "" {
			want[m] = true
		}
	}
	mayBe := func(s Server) bool {
		if len(owners) == 0 {
			return true
		}
		for _, o := range owners {
			if o != "" && s.TenantID == o {
				return true
			}
		}
		return false
	}
	var named, hits, elsewhere []Server
	for _, s := range all {
		if s.Name != name {
			continue
		}
		// SCP's list can return a VM without its network cards while the
		// VM's own record has them (seen on SCP 6.12: 1 VM of 138, a VM
		// just edited on HCI, still so minutes later). The VM's own record
		// decides then.
		if len(want) > 0 && !anyMAC(s.Cards) {
			if one, err := c.Server(ctx, s.ID); err == nil && anyMAC(one.Cards) {
				s.Cards = one.Cards
			}
		}
		named = append(named, s)
		hit := len(want) == 0
		for _, cd := range s.Cards {
			hit = hit || want[normMAC(cd.MAC)]
		}
		switch {
		case !hit:
		case mayBe(s):
			hits = append(hits, s)
		default:
			elsewhere = append(elsewhere, s)
		}
	}
	switch {
	case len(hits) == 0 && len(elsewhere) > 0:
		return Server{}, &ElsewhereError{Name: name, Pool: poolID, Servers: elsewhere}
	case len(hits) == 1:
		return hits[0], nil
	case len(hits) > 1:
		ids := make([]string, 0, len(hits))
		for _, s := range hits {
			ids = append(ids, s.ID)
		}
		sort.Strings(ids)
		return Server{}, fmt.Errorf("SCP has %d VMs named %q in pool %s that match (ids %s): rename the extra ones in HCI or SCP so the VM to hand over is unique, then try again",
			len(hits), name, poolID, strings.Join(ids, ", "))
	case len(named) == 0:
		return Server{}, fmt.Errorf("SCP has no VM named %q in pool %s: check that the VM exists on the HCI cluster of this pool and that SCP has picked it up (it can take a few minutes after the VM is made)", name, poolID)
	default:
		var seen []string
		for _, s := range named {
			for _, cd := range s.Cards {
				if cd.MAC != "" {
					seen = append(seen, cd.MAC)
				}
			}
		}
		return Server{}, fmt.Errorf("SCP has a VM named %q in pool %s, but none of its network cards (%s) has the MAC address of the migrated VM (%s): it may be another VM with the same name",
			name, poolID, orText(strings.Join(seen, ", "), "no MAC"), strings.Join(macs, ", "))
	}
}

// ElsewhereError: FindServer found VMs of that name and MAC only in
// projects the VM may not be in. None of them is the VM looked for.
type ElsewhereError struct {
	Name, Pool string
	Servers    []Server
}

func (e *ElsewhereError) Error() string {
	var at []string
	for _, s := range e.Servers {
		at = append(at, fmt.Sprintf("%s in project %s", s.ID, orText(s.TenantName, orText(s.TenantID, "not given"))))
	}
	return fmt.Sprintf("SCP lists a VM named %q in pool %s with the new VM's MAC address only in another project (%s), neither the admin project, where a VM made on HCI appears, nor the target tenant: it is not taken as the new VM and nothing is handed over. If the new VM is still to appear in SCP, hand over again later; otherwise look in SCP at who made that VM",
		e.Name, e.Pool, strings.Join(at, "; "))
}

// Node is the node the VM runs on, "" for one that has none: SCP writes "<Auto>" there for a
// VM that is off, in the language of the question. Taken for a host, all VMs that were off
// were read one after the other (the lab, 2026-12-27).
func (s Server) Node() string {
	if strings.HasPrefix(s.HostName, "<") {
		return ""
	}
	return s.HostName
}

// OnVMware: the VM lives on a VMware pool that SCP only manages. Its disks
// are VMware's; the platform's backup interface does not hand them out.
func (s Server) OnVMware() bool { return strings.EqualFold(s.Arch, "vmware") }

// Running: the VM is switched on. The list says so in power_state; the
// record of one VM (seen on 6.12.0) only in status, which is "running", or
// "run_backup" while it is locked for a backup.
func (s Server) Running() bool {
	return s.runs()
}

// Off: SCP says that the VM is switched off. Every other word (starting,
// backup, snapshotting, migrate, suspend, paused_io_error, one this build
// does not know) is not off: a source is taken as off only when it is.
func (s Server) Off() bool {
	st := strings.ToLower(strings.TrimSpace(s.Status))
	return st == "stopped" || st == "" && strings.EqualFold(s.PowerState, "off")
}

// On: SCP says that the VM runs, and nothing else about it.
func (s Server) On() bool {
	st := strings.ToLower(strings.TrimSpace(s.Status))
	return st == "running" || st == "" && strings.EqualFold(s.PowerState, "on")
}

func (s Server) runs() bool {
	st := strings.ToLower(s.Status)
	return s.PowerState == "on" || strings.HasPrefix(st, "run")
}
