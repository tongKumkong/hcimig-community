package scp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"hcimig/internal/inventory"
)

// ServerSpec describes a VM to make through SCP: the route for a tenant
// with no HCI sign-in. It boots from an ISO image in SCP (EnsureImage).
type ServerSpec struct {
	Name        string
	Description string
	// TenantID makes the VM in that tenant; empty leaves it in the admin
	// project (no project_id is sent).
	TenantID     string
	PoolID       string
	GroupID      string // "" = the tenant's default group
	StorageTagID string // storage class of the disks
	Cores        int    // in total, not per socket
	Sockets      int    // default 1
	MemoryMB     int64
	Disks        []DiskSpec
	// Cards follow Place's rules (a VPC subnet or a classic switch); an
	// empty MAC lets SCP choose one.
	Cards   []Card
	ImageID string // the ISO, in the CD drive (ide2) and as image_id
	PowerOn bool
	// DiskFirst boots from the first disk before the CD. The default
	// (false) is CD first, then disk: what booting from the ISO needs.
	DiskFirst bool

	// UEFI asks for UEFI firmware (advance_param.bios.bios_type "UEFI";
	// default SeaBIOS). From the document (§4.11.1.25, §4.11.1.63), not
	// yet tried on a real SCP.
	UEFI bool
}

// DiskSpec is one new, thin disk. ID defaults to ide0, ide1, ide3, ...
// (ide2 is the CD drive).
type DiskSpec struct {
	ID     string
	SizeMB int64
	// VirtIO asks for a VirtIO disk (use_virtio 1). From the document
	// (§4.11.2.4.4 disks), not yet tried on a real SCP.
	VirtIO bool
}

const cdromID = "ide2"

// bootOrder is the one place that turns "CD first or disk first" into
// SCP's letters. SCP's letters are the REVERSE of HCI's: in SCP's
// advance_param.boot_order "d" is the disk and "c" the CD/DVD (seen on SCP
// 6.12 against the HCI config of the same VM: SCP "dc" became HCI
// boot "cd", and SCP's task text reads "dc" as "(disk, CD/DVD)").
func bootOrder(cdFirst bool) string {
	if cdFirst {
		return "cd" // CD/DVD, then disk
	}
	return "dc" // disk, then CD/DVD
}

// createBody is the body of POST /janus/20210725/servers as it worked on
// SCP 6.12 (observed.md, "Boot image into SCP").
func (s ServerSpec) createBody() (map[string]interface{}, error) {
	switch {
	case strings.TrimSpace(s.Name) == "":
		return nil, errors.New("scp: the VM needs a name")
	case s.PoolID == "":
		return nil, errors.New("scp: the VM needs a pool")
	case s.StorageTagID == "":
		return nil, errors.New("scp: the VM needs a storage class (storage tag)")
	case s.Cores <= 0 || s.MemoryMB <= 0:
		return nil, errors.New("scp: the VM needs cores and memory")
	case len(s.Disks) == 0:
		return nil, errors.New("scp: the VM needs at least one disk")
	case s.ImageID == "":
		return nil, errors.New("scp: the VM needs the ISO image it boots from")
	}
	sockets := s.Sockets
	if sockets <= 0 {
		sockets = 1
	}
	if s.Cores%sockets != 0 {
		return nil, fmt.Errorf("scp: %d cores cannot be split over %d sockets", s.Cores, sockets)
	}
	var disks []map[string]interface{}
	next := 0
	used := map[string]bool{cdromID: true}
	for i, d := range s.Disks {
		if d.SizeMB <= 1024 {
			return nil, fmt.Errorf("scp: disk %d: SCP wants more than 1024 MB", i+1)
		}
		id := d.ID
		if id == "" {
			for used[fmt.Sprintf("ide%d", next)] {
				next++
			}
			id = fmt.Sprintf("ide%d", next)
		}
		if used[id] {
			return nil, fmt.Errorf("scp: disk id %s is taken (ide2 is the CD drive)", id)
		}
		used[id] = true
		dm := map[string]interface{}{"id": id, "type": "new_disk", "preallocate": 0, "size_mb": d.SizeMB}
		if d.VirtIO {
			dm["use_virtio"] = 1
		}
		disks = append(disks, dm)
	}
	nets := []map[string]interface{}{}
	for i, cd := range s.Cards {
		n, err := cardBody(cd, false)
		if err != nil {
			return nil, fmt.Errorf("scp: card %d (%s): %v", i+1, orText(cd.VIFID, "no vif id"), err)
		}
		nets = append(nets, n)
	}
	adv := map[string]interface{}{"boot_order": bootOrder(!s.DiskFirst), "boot_disk": disks[0]["id"]}
	if s.UEFI {
		adv["bios"] = map[string]interface{}{"bios_type": "UEFI"}
	}
	power := 0
	if s.PowerOn {
		power = 1
	}
	body := map[string]interface{}{
		"name": s.Name, "az_id": s.PoolID, "storage_tag_id": s.StorageTagID,
		"cores": s.Cores, "sockets": sockets, "memory_mb": s.MemoryMB,
		"disks": disks, "networks": nets,
		"image_id": s.ImageID, "cdroms": []map[string]interface{}{{"id": cdromID, "image_id": s.ImageID}},
		"advance_param": adv,
		"location":      map[string]interface{}{"id": "cluster"}, // HCI picks the node; never pinned
		"power_on":      power,
	}
	if s.Description != "" {
		body["description"] = s.Description
	}
	if s.TenantID != "" {
		body["project_id"] = s.TenantID
	}
	if s.GroupID != "" {
		body["group_id"] = s.GroupID
	}
	return body, nil
}

// CreateServer makes a VM through SCP (POST /janus/20210725/servers),
// waits for the task and returns the VM as SCP then reads it. SCP checks
// the tenant's quota.
func (c *Client) CreateServer(ctx context.Context, spec ServerSpec) (Server, error) {
	body, err := spec.createBody()
	if err != nil {
		return Server{}, err
	}
	var r struct {
		UUIDs  []str `json:"uuids"`
		TaskID str   `json:"task_id"`
	}
	if err := c.call(ctx, http.MethodPost, "/janus/20210725/servers", nil, body, &r); err != nil {
		return Server{}, err
	}
	if r.TaskID != "" {
		if _, err := c.Wait(ctx, string(r.TaskID)); err != nil {
			return Server{}, err
		}
	}
	if len(r.UUIDs) == 0 || r.UUIDs[0] == "" {
		return Server{}, fmt.Errorf("SCP made VM %q but did not return its id: look for it with FindServer", spec.Name)
	}
	return c.Server(ctx, string(r.UUIDs[0]))
}

// DeleteServer deletes a VM (DELETE /janus/20180725/servers/{id}; force
// deletes at once, otherwise it goes to SCP's recycle bin). name must be
// the VM's name in SCP: a wrong id cannot delete someone else's VM. From
// the document (§4.11.2.1), not yet tried on a real SCP.
func (c *Client) DeleteServer(ctx context.Context, id, name string, force bool) error {
	if id == "" || name == "" {
		return errors.New("scp: DeleteServer needs the VM id and its name")
	}
	s, err := c.Server(ctx, id)
	if err != nil {
		return err
	}
	if s.Name != name {
		return fmt.Errorf("refusing to delete SCP VM %s: SCP calls it %q, not %q", id, s.Name, name)
	}
	f := 0
	if force {
		f = 1
	}
	_, err = c.runShown(ctx, http.MethodDelete, "/janus/20180725/servers/"+url.PathEscape(id), map[string]int{"force": f}, c.vmGone(id))
	return err
}

// ---------------------------------------------------------------------------
// Networks a card can go onto

// Network is one place a VM card can be put for a tenant in a pool: a VPC
// subnet or a classic switch.
type Network struct {
	Kind     string // "vpc", "classic" (a switch) or "edge"
	TenantID string
	PoolID   string

	VPCID, VPCName       string
	SubnetID, SubnetName string
	CIDR, Gateway        string
	DHCP                 bool
	Ranges               []AddressRange // addresses SCP hands out

	SwitchID, SwitchName string // the switch, or the edge

	// An edge's VLAN port group (Kind "edge").
	PortID, PortName, PortType, VLAN string
	Carries                          *inventory.Carries // what it hands to a card; nil: SCP does not say
}

// Label is a short text for a picker.
func (n Network) Label() string {
	if n.Kind == "vpc" {
		// Names as SCP gives them may end in a space ("Subnet 1 ").
		return fmt.Sprintf("%s / %s (%s)", strings.TrimSpace(n.VPCName), strings.TrimSpace(n.SubnetName), n.CIDR)
	}
	if n.Kind == "edge" {
		what := "edge, trunk"
		if n.VLAN != "" && n.PortType != "trunk" {
			what = "edge, VLAN " + n.VLAN
		}
		return fmt.Sprintf("%s / %s (%s)", n.SwitchName, n.PortName, what)
	}
	return n.SwitchName + " (classic)"
}

// Apply puts a card onto this network, keeping its vif id, model and MAC.
func (n Network) Apply(cd Card) Card {
	cd.VPCID, cd.SubnetID, cd.SwitchID, cd.SwitchName, cd.PortID = "", "", "", "", ""
	if n.Kind == "vpc" {
		cd.VPCID, cd.SubnetID = n.VPCID, n.SubnetID
	} else {
		cd.SwitchID, cd.SwitchName = n.SwitchID, n.SwitchName
		if n.Kind == "edge" {
			cd.PortID = n.PortID
		}
	}
	return cd
}

// Networks lists everything a card can go onto for a tenant in a pool: the
// visible subnets of its VPCs (the hidden "WAN Subnet" left out) and its
// classic switches. tenantID "" means the admin project. Nothing is ever
// created: a tenant gets the networks it has (SCP refuses a classic switch
// for a tenant whose classic network was not turned on in its console). An
// empty list is not an error: see NoNetworkText.
func (c *Client) Networks(ctx context.Context, tenantID, poolID string) ([]Network, error) {
	if poolID == "" {
		return nil, errors.New("scp: Networks needs the pool")
	}
	if tenantID == "" {
		adm, err := c.AdminTenant(ctx)
		if err != nil {
			return nil, err
		}
		tenantID = adm.ID
	}
	// The three lists at once (a tenant's first look waited for each in
	// turn, about a second and a half on the lab's SCP). The subnets are
	// read even when the tenant has no VPC: one read more, no wait more.
	var (
		vpcs                []VPC
		subs                []Subnet
		sws                 []Switch
		vErr, subErr, swErr error
		wg                  sync.WaitGroup
	)
	var edges []Edge
	wg.Add(4)
	go func() { defer wg.Done(); vpcs, vErr = c.VPCs(ctx, tenantID, poolID) }()
	go func() { defer wg.Done(); subs, subErr = c.Subnets(ctx, tenantID, "") }()
	go func() { defer wg.Done(); sws, swErr = c.ClassicSwitches(ctx, tenantID, poolID) }()
	// The edges: an SCP older than 6.3.80 has no such list, so an error
	// leaves them out instead of failing the rest.
	go func() { defer wg.Done(); edges, _ = c.Edges(ctx, tenantID, poolID) }()
	wg.Wait()
	if vErr != nil {
		return nil, vErr
	}
	var out []Network
	if len(vpcs) > 0 {
		if subErr != nil {
			return nil, subErr
		}
		for _, v := range vpcs {
			for _, s := range subs {
				if s.VPCID != v.ID || !s.Visible {
					continue
				}
				out = append(out, Network{Kind: "vpc", TenantID: tenantID, PoolID: poolID, VPCID: v.ID, VPCName: v.Name,
					SubnetID: s.ID, SubnetName: s.Name, CIDR: s.CIDR, Gateway: s.Gateway, DHCP: s.DHCP, Ranges: s.Ranges, Carries: &inventory.Carries{}})
			}
		}
	}
	if swErr != nil {
		return nil, swErr
	}
	for _, s := range sws {
		out = append(out, Network{Kind: "classic", TenantID: tenantID, PoolID: poolID, SwitchID: s.ID, SwitchName: s.Name})
	}
	return append(out, EdgeNetworks(edges, tenantID, poolID)...), nil
}

// EdgeNetworks: one network per VLAN port group of each usable edge, the
// port groups SCP made for itself ("acmp-...", for VPCs and public
// addresses) after the others.
func EdgeNetworks(edges []Edge, tenantID, poolID string) []Network {
	var own, scps []Network
	for _, e := range edges {
		if !e.Enabled {
			continue
		}
		for _, g := range e.Groups {
			vlans := g.VLAN
			if g.Type == "trunk" {
				vlans = g.Range
			}
			n := Network{Kind: "edge", TenantID: tenantID, PoolID: poolID, SwitchID: e.ID, SwitchName: e.Name,
				PortID: g.ID, PortName: g.Name, PortType: g.Type, VLAN: g.VLAN, Carries: inventory.PortGroupCarries(g.Name, g.Type, vlans, g.Native)}
			if strings.HasPrefix(g.Name, "acmp-") {
				scps = append(scps, n)
			} else {
				own = append(own, n)
			}
		}
	}
	return append(own, scps...)
}

// NoNetworkText is the sentence for a tenant with no network in a pool.
func NoNetworkText(tenant, pool string) string {
	return fmt.Sprintf("tenant %s has no network in pool %s: create one in SCP first (a VPC with a subnet, or a classic switch once the tenant's classic network is turned on in SCP's console)", tenant, pool)
}
