package nutanix

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

// VMSummary is one line of ListVMs.
type VMSummary struct {
	UUID        string
	Name        string
	PowerState  string // as Prism reports it: ON, OFF, PAUSED, SUSPENDED, ...
	Description string
	GuestOS     string // guest_os, often empty on AHV
	CPUs        int    // num_vcpus x num_cores_per_vcpu
	MemoryMB    int64
	Disks       int   // data disks (no CD-ROMs, no volume-group disks)
	DiskBytes   int64 // sum of their sizes
	HostUUID    string
	// Where it lives: the cluster (Prism Element) name, its host's name,
	// the network of each card and the storage containers of its disks.
	// Names are looked up best effort; a uuid stands in when one is not
	// known.
	Cluster    string
	Host       string
	Networks   []string
	Carries    []*inventory.Carries // what those hand to the cards
	Datastores []string
}

// PoweredOn reports whether the VM is running (any state but OFF).
func (v VMSummary) PoweredOn() bool { return !strings.EqualFold(v.PowerState, "OFF") }

// diskAddress is get.dto.acropolis.VMDiskAddressDTO.
type diskAddress struct {
	DeviceBus       string `json:"device_bus"`
	DeviceIndex     *num   `json:"device_index"`
	DeviceUUID      string `json:"device_uuid"`
	DiskLabel       string `json:"disk_label"`
	IsCDROM         bool   `json:"is_cdrom"`
	NDFSFilepath    string `json:"ndfs_filepath"`
	VMDiskUUID      string `json:"vmdisk_uuid"`
	VolumeGroupUUID string `json:"volume_group_uuid"`
}

func (a *diskAddress) bus() string {
	if a == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(a.DeviceBus))
}

func (a *diskAddress) index() int {
	if a == nil || a.DeviceIndex == nil {
		return -1
	}
	return int(*a.DeviceIndex)
}

// label is the name Prism shows, "scsi.0".
func (a *diskAddress) label() string {
	if a == nil {
		return "disk"
	}
	if i := a.index(); i >= 0 && a.bus() != "" {
		return a.bus() + "." + strconv.Itoa(i)
	}
	if a.DiskLabel != "" {
		return a.DiskLabel
	}
	return "disk " + a.VMDiskUUID
}

// vmDiskInfo is get.dto.uhura.VmDiskInfoDTO.
type vmDiskInfo struct {
	DiskAddress          *diskAddress `json:"disk_address"`
	IsCDROM              bool         `json:"is_cdrom"`
	IsEmpty              bool         `json:"is_empty"`
	Shared               bool         `json:"shared"`
	Size                 *num         `json:"size"`
	StorageContainerUUID string       `json:"storage_container_uuid"`
	// SourceDiskAddress is where the disk came from (in a snapshot: the
	// VM's live disk, per the v2.0 VmDiskInfoDTO).
	SourceDiskAddress *diskAddress `json:"source_disk_address"`
	// The create-spec shape (vm_disks of a snapshot's vm_create_spec) may
	// carry the address and size under vm_disk_clone or vm_disk_create.
	VMDiskClone  *vmDiskClone  `json:"vm_disk_clone"`
	VMDiskCreate *vmDiskCreate `json:"vm_disk_create"`
}

type vmDiskClone struct {
	DiskAddress          *diskAddress `json:"disk_address"`
	MinimumSize          *num         `json:"minimum_size"`
	StorageContainerUUID string       `json:"storage_container_uuid"`
}

type vmDiskCreate struct {
	Size *num `json:"size"`
}

// filled returns d with the address and size taken from vm_disk_clone or
// vm_disk_create where the entry itself gives none.
//
// Seen from a real cluster (2026-12-09): a snapshot's vm_create_spec lists
// vm_disks whose disk_address has only device_bus/device_index, while
// vm_disk_clone.disk_address.vmdisk_uuid names the VM's live disk and
// vm_disk_clone.storage_container_uuid its container; no size and no
// ndfs_filepath. The live vmdisk is cloned as it was in the snapshot by
// naming the snapshot's group_uuid with it.
func (d vmDiskInfo) filled() vmDiskInfo {
	if c := d.VMDiskClone; c != nil {
		if d.DiskAddress == nil {
			d.DiskAddress = c.DiskAddress
		} else if ca := c.DiskAddress; ca != nil {
			a := *d.DiskAddress
			if a.VMDiskUUID == "" {
				a.VMDiskUUID = ca.VMDiskUUID
			}
			if a.NDFSFilepath == "" {
				a.NDFSFilepath = ca.NDFSFilepath
			}
			d.DiskAddress = &a
		}
		if d.StorageContainerUUID == "" {
			d.StorageContainerUUID = c.StorageContainerUUID
		}
	}
	if d.Size == nil && d.VMDiskClone != nil {
		d.Size = d.VMDiskClone.MinimumSize
	}
	if d.Size == nil && d.VMDiskCreate != nil {
		d.Size = d.VMDiskCreate.Size
	}
	return d
}

func (d *vmDiskInfo) cdrom() bool {
	return d.IsCDROM || (d.DiskAddress != nil && d.DiskAddress.IsCDROM)
}

func (d *vmDiskInfo) size() int64 {
	if d.Size == nil {
		return 0
	}
	return int64(*d.Size)
}

// bootConfig is get.dto.acropolis.BootConfigDTO.
type bootConfig struct {
	BootDeviceType  string       `json:"boot_device_type"`
	BootDeviceOrder []string     `json:"boot_device_order"`
	DiskAddress     *diskAddress `json:"disk_address"`
	MacAddr         string       `json:"mac_addr"`
	UEFIBoot        bool         `json:"uefi_boot"`
	SecureBoot      bool         `json:"secure_boot"`
}

// vmNIC is get.dto.acropolis.VMNicSpecDTO.
type vmNIC struct {
	MacAddress  string `json:"mac_address"`
	NetworkUUID string `json:"network_uuid"`
	NICUUID     string `json:"nic_uuid"`
	Model       string `json:"model"`
	AdapterType string `json:"adapter_type"`
	IsConnected *bool  `json:"is_connected"`
	IP          string `json:"ip_address"` // the address the cluster saw on the card, or gave it
	VLANMode    string `json:"vlan_mode"`  // Access | Trunked
}

// carries: what the card's network hands to it; vlans: the VLAN of each network. Which
// ones a trunk adds to it v2.0 does not say.
func (n vmNIC) carries(vlans map[string]int) *inventory.Carries {
	v, ok := vlans[n.NetworkUUID]
	if !ok {
		return nil
	}
	k := &inventory.Carries{VLAN: v}
	if strings.HasPrefix(strings.ToLower(n.VLANMode), "trunk") {
		k.Tagged = inventory.SomeVLANs
	}
	return k
}

type vmGPU struct {
	DeviceName string `json:"device_name"`
	GPUType    string `json:"gpu_type"`
	GPUMode    string `json:"gpu_mode"`
	GPUVendor  string `json:"gpu_vendor"`
}

// vmConfig is get.dto.uhura.VmConfigDTO (GET v2.0 /vms and /vms/{uuid},
// and vm_create_spec of a snapshot).
type vmConfig struct {
	UUID            string       `json:"uuid"`
	Name            string       `json:"name"`
	Description     string       `json:"description"`
	GuestOS         string       `json:"guest_os"`
	PowerState      string       `json:"power_state"`
	NumVCPUs        num          `json:"num_vcpus"`
	NumCoresPerVCPU num          `json:"num_cores_per_vcpu"`
	MemoryMB        num          `json:"memory_mb"`
	MachineType     string       `json:"machine_type"`
	HostUUID        string       `json:"host_uuid"`
	Boot            *bootConfig  `json:"boot"`
	VMDiskInfo      []vmDiskInfo `json:"vm_disk_info"`
	VMDisks         []vmDiskInfo `json:"vm_disks"` // a snapshot's vm_create_spec lists them here
	VMNICs          []vmNIC      `json:"vm_nics"`
	GPUsAssigned    bool         `json:"gpus_assigned"`
	VMGPUs          []vmGPU      `json:"vm_gpus"`
	// CBRNot: why the cluster cannot say what changed on this VM's disks.
	CBRNot string `json:"cbr_not_capable_reason"`
}

// specDisks returns the disks of a snapshot's vm_create_spec, whichever
// of vm_disk_info or vm_disks the cluster filled.
func (v *vmConfig) specDisks() []vmDiskInfo {
	if v == nil {
		return nil
	}
	src := v.VMDiskInfo
	if len(src) == 0 {
		src = v.VMDisks
	}
	out := make([]vmDiskInfo, 0, len(src))
	for _, d := range src {
		out = append(out, d.filled())
	}
	return out
}

func (v *vmConfig) cpus() int {
	n, k := int(v.NumVCPUs), int(v.NumCoresPerVCPU)
	if n <= 0 {
		n = 1
	}
	if k <= 0 {
		k = 1
	}
	return n * k
}

// metadata is get.base.Metadata.
type metadata struct {
	TotalEntities      *num `json:"total_entities"`
	GrandTotalEntities *num `json:"grand_total_entities"`
	Count              *num `json:"count"`
}

type vmList struct {
	Entities []vmConfig `json:"entities"`
	Metadata *metadata  `json:"metadata"`
}

// busRank orders disks the way the inventory lists them and picks the boot
// disk when the VM's boot configuration names none: SCSI, SATA, IDE, PCI,
// then anything else.
func busRank(b string) int {
	switch b {
	case "scsi":
		return 0
	case "sata":
		return 1
	case "ide":
		return 2
	case "pci":
		return 3
	case "nvme":
		return 4
	}
	return 5
}

// vdisk is one data disk of the VM that this package reads.
type vdisk struct {
	Bus        string
	Index      int
	Label      string // scsi.0
	VMDiskUUID string
	Size       int64
	Shared     bool
	Container  string // storage_container_uuid
	// VolumeGroup: the uuid of the volume group it belongs to ("": the VM's own).
	VolumeGroup string
}

func diskKey(bus string, index int) string { return bus + "." + strconv.Itoa(index) }

// sortedDisks returns the data disks in bus/index order, those that belong to
// a volume group attached to the VM (volumeGroups), and the problems of the
// ones that are left out (CD-ROMs are skipped silently).
func sortedDisks(v *vmConfig) (disks []vdisk, vgDisks []vdisk, notes []string) {
	for i := range v.VMDiskInfo {
		d := &v.VMDiskInfo[i]
		if d.cdrom() {
			continue
		}
		a := d.DiskAddress
		vd := vdisk{Bus: a.bus(), Index: a.index(), Label: a.label(), Size: d.size(), Shared: d.Shared, Container: d.StorageContainerUUID}
		if a != nil {
			vd.VMDiskUUID = a.VMDiskUUID
		}
		switch {
		case a != nil && a.VolumeGroupUUID != "":
			vd.VolumeGroup = a.VolumeGroupUUID
			vgDisks = append(vgDisks, vd)
			continue
		case d.IsEmpty:
			notes = append(notes, fmt.Sprintf("disk %s is reported empty (no backing disk) and is skipped", vd.Label))
			continue
		}
		disks = append(disks, vd)
	}
	sort.SliceStable(disks, func(i, j int) bool {
		a, b := disks[i], disks[j]
		if ra, rb := busRank(a.Bus), busRank(b.Bus); ra != rb {
			return ra < rb
		}
		if a.Bus != b.Bus {
			return a.Bus < b.Bus
		}
		return a.Index < b.Index
	})
	return disks, vgDisks, notes
}

// bootIndex returns the position in disks of the disk named by the VM's
// boot configuration, or -1.
func bootIndex(v *vmConfig, disks []vdisk) int {
	b := v.Boot
	if b == nil || b.DiskAddress == nil || b.DiskAddress.IsCDROM {
		return -1
	}
	if t := strings.ToUpper(b.BootDeviceType); t != "" && t != "DISK" {
		return -1
	}
	a := b.DiskAddress
	for i, d := range disks {
		if a.VMDiskUUID != "" && d.VMDiskUUID != "" {
			if a.VMDiskUUID == d.VMDiskUUID {
				return i
			}
			continue
		}
		if a.bus() != "" && a.index() >= 0 && a.bus() == d.Bus && a.index() == d.Index {
			return i
		}
	}
	return -1
}

// ListVMs lists the VMs of the cluster (GET v2.0 /vms with disk and NIC
// configuration, paged with offset/length).
func (c *Client) ListVMs() ([]VMSummary, error) {
	return c.ListVMsContext(context.Background())
}

// ListVMsContext is ListVMs with a context.
func (c *Client) ListVMsContext(ctx context.Context) ([]VMSummary, error) {
	vms, err := c.allVMs(ctx)
	if err != nil {
		return nil, err
	}
	names, vlans := c.entityNames(ctx)
	name := func(uuid string) string {
		if n := names[uuid]; n != "" {
			return n
		}
		return uuid
	}
	var out []VMSummary
	for i := range vms {
		v := &vms[i]
		s := *v.summary()
		s.Cluster = c.about.Name
		if v.HostUUID != "" {
			s.Host = name(v.HostUUID)
		}
		disks, _, _ := sortedDisks(v)
		for _, d := range disks {
			s.Disks++
			s.DiskBytes += d.Size
		}
		seen := map[string]bool{}
		for _, d := range v.VMDiskInfo {
			if d.StorageContainerUUID != "" && !d.cdrom() && !seen[d.StorageContainerUUID] {
				seen[d.StorageContainerUUID] = true
				s.Datastores = append(s.Datastores, name(d.StorageContainerUUID))
			}
		}
		for _, n := range v.VMNICs {
			s.Networks, s.Carries = append(s.Networks, name(n.NetworkUUID)), append(s.Carries, n.carries(vlans))
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// summary: what the VM's description alone says.
func (v *vmConfig) summary() *VMSummary {
	return &VMSummary{UUID: v.UUID, Name: v.Name, PowerState: strings.ToUpper(v.PowerState), Description: v.Description,
		GuestOS: v.GuestOS, CPUs: v.cpus(), MemoryMB: int64(v.MemoryMB), HostUUID: v.HostUUID}
}

const pageSize = 200

func (c *Client) allVMs(ctx context.Context) ([]vmConfig, error) {
	var all []vmConfig
	seen := map[string]bool{}
	for page := 0; page < 10000; page++ {
		q := url.Values{}
		q.Set("include_vm_disk_config", "true")
		q.Set("include_vm_nic_config", "true")
		q.Set("offset", strconv.Itoa(len(all)))
		q.Set("length", strconv.Itoa(pageSize))
		var l vmList
		if _, err := c.call(ctx, "GET", v2Base, "/vms", q, nil, &l); err != nil {
			return nil, fmt.Errorf("nutanix: listing VMs: %w", err)
		}
		added := 0
		for _, v := range l.Entities {
			if v.UUID == "" {
				return nil, fmt.Errorf("nutanix: listing VMs: GET v2.0/vms returned an entity without a uuid (name %q)", v.Name)
			}
			if seen[v.UUID] {
				continue
			}
			seen[v.UUID] = true
			all = append(all, v)
			added++
		}
		total := -1
		if l.Metadata != nil {
			switch {
			case l.Metadata.TotalEntities != nil:
				total = int(*l.Metadata.TotalEntities)
			case l.Metadata.GrandTotalEntities != nil:
				total = int(*l.Metadata.GrandTotalEntities)
			}
		}
		switch {
		case added == 0:
			// Empty page, or the server ignored offset and sent the
			// same VMs again: nothing more to get.
			if total > len(all) {
				c.logf("nutanix: listing VMs: the cluster reports %d VMs but only %d could be paged through", total, len(all))
			}
			return all, nil
		case total >= 0 && len(all) >= total:
			return all, nil
		case total < 0 && len(l.Entities) < pageSize:
			return all, nil
		}
	}
	return all, nil
}

// vmInfo is everything Inventory and Open need about a VM.
type vmInfo struct {
	cfg      vmConfig
	disks    []vdisk               // data disks in bus/index order
	vgDisks  []vdisk               // of volume groups, as the VM's own disk list names them
	stay     []inventory.OtherDisk // the disks of its volume groups (attachedGroups)
	boot     int                   // index in disks of the configured boot disk, -1 if none
	notes    []string
	networks map[string]string
	vlans    map[string]int // of each network
	// pds: the cluster's protection domains (pdErr when they could not be
	// listed), read once for the notes and the protection-domain route.
	pds   []pdDTO
	pdErr error
	// vgs: its volume groups, for the notes and for what a copy before left.
	vgs   []vgDTO
	vgErr error
	// inPD: the protection domain hcimig did not make that holds the VM
	// (nil when none does, or the list could not be read).
	inPD *pdDTO
	// The cluster, for the turns of the copies (Client.storage).
	cluster string
	nodes   int
	partial bool // a list of the cluster could not be read
}

// cards: the graphics cards of its host that the VM has, or a part of one.
func (v *vmConfig) cards() []inventory.Attached {
	var devs []inventory.Device
	for _, g := range v.VMGPUs {
		devs = append(devs, inventory.Device{Bus: "pci", Passed: true, Name: g.DeviceName, Maker: g.GPUVendor})
	}
	out := inventory.Attach(devs)
	if v.GPUsAssigned && len(out) == 0 {
		out = []inventory.Attached{{Kind: inventory.AttachedCard, Name: "GPU"}}
	}
	return out
}

// vmConfig reads the VM's own description: one call.
func (c *Client) vmConfig(ctx context.Context, id string) (*vmConfig, error) {
	if id == "" {
		return nil, fmt.Errorf("nutanix: no VM uuid")
	}
	q := url.Values{}
	q.Set("include_vm_disk_config", "true")
	q.Set("include_vm_nic_config", "true")
	var v vmConfig
	if _, err := c.call(ctx, "GET", v2Base, "/vms/"+url0(id), q, nil, &v); err != nil {
		if IsStatus(err, 404) {
			return nil, fmt.Errorf("nutanix: VM %s not found on cluster %q: %w", id, c.about.Name, err)
		}
		return nil, fmt.Errorf("nutanix: reading VM %s: %w", id, err)
	}
	if v.UUID == "" {
		v.UUID = id
	}
	if v.UUID != id {
		return nil, fmt.Errorf("nutanix: GET v2.0/vms/%s answered with VM %s (%q)", id, v.UUID, v.Name)
	}
	return &v, nil
}

// vmInfo reads one VM (GET v2.0 /vms/{uuid} with disk and NIC
// configuration) plus, best effort, network names, volume groups and
// protection domains for the notes.
func (c *Client) vmInfo(ctx context.Context, id string) (*vmInfo, error) {
	cfg, err := c.vmConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	v := *cfg
	vi := &vmInfo{cfg: v, networks: map[string]string{}, vlans: map[string]int{}}
	vi.cluster, vi.nodes = c.storage()
	vi.disks, vi.vgDisks, vi.notes = sortedDisks(&v)
	vi.boot = bootIndex(&v, vi.disks)

	// Three lists, side by side: a final copy waits for them with its source off.
	need := false
	for _, n := range v.VMNICs {
		if n.NetworkUUID != "" {
			need = true
		}
	}
	var nl struct {
		Entities []struct {
			UUID   string `json:"uuid"`
			Name   string `json:"name"`
			VLanID *num   `json:"vlan_id"`
		} `json:"entities"`
	}
	var nerr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if need {
			_, nerr = c.call(ctx, "GET", v2Base, "/networks", nil, nil, &nl)
		}
	}()
	go func() {
		defer wg.Done()
		vi.vgs, vi.vgErr = c.listVGs(ctx)
	}()
	vi.pds, vi.pdErr = c.listPDs(ctx)
	wg.Wait()

	// Network names for the NICs.
	if need {
		if nerr != nil {
			vi.partial = true
			c.logf("nutanix: reading network names (NICs keep their network uuid): %v", nerr)
		} else {
			for _, n := range nl.Entities {
				if n.UUID != "" && n.Name != "" {
					vi.networks[n.UUID] = n.Name
				}
				if n.VLanID != nil {
					vi.vlans[n.UUID] = int(*n.VLanID)
				}
			}
		}
	}

	// Hardware a person must know about.
	for _, d := range vi.disks {
		if d.Shared {
			vi.notes = append(vi.notes, fmt.Sprintf("disk %s is shared with other VMs; it is copied as it is in the snapshot, but other VMs may be writing it", d.Label))
		}
	}
	if v.Boot != nil && v.Boot.SecureBoot {
		vi.notes = append(vi.notes, "Secure Boot is on at the source; the hcimig boot image needs Secure Boot off on the new VM while it runs")
	}
	if ps := strings.ToUpper(v.PowerState); ps != "" && ps != "ON" && ps != "OFF" {
		vi.notes = append(vi.notes, "power state is "+ps)
	}
	stay := attachedGroups(vi.vgs, id, vi.vgDisks)
	if vi.vgErr != nil {
		vi.partial = true
		vi.notes = append(vi.notes, "could not check for attached volume groups (their disks would not be copied): "+strings.TrimPrefix(vi.vgErr.Error(), "listing volume groups: "))
		// Those of the last whole look keep their names: a person's word that
		// they stay behind is for these names.
		c.kmu.Lock()
		if l := c.last; l.vm == id && l.m != nil && len(l.m.StayBehind) >= len(stay) {
			stay = l.m.StayBehind
		}
		c.kmu.Unlock()
	}
	vi.stay = stay
	vi.partial = vi.partial || vi.pdErr != nil
	vi.notes = append(vi.notes, protectionNotes(vi.pds, vi.pdErr, id)...)
	vi.inPD = foreignPD(vi.pds, id)
	return vi, nil
}

// attachedGroups gives the disks of the volume groups attached to the VM (GET
// v2.0 /volume_groups, attachment_list[].vm_uuid, or named by the VM's own
// disk list). They are no part of the VM: neither its snapshot nor its
// protection domain holds them, so no copy has them. What the VM's disk list
// alone names is among them also where the groups could not be listed.
func attachedGroups(vgs []vgDTO, vm string, vgDisks []vdisk) []inventory.OtherDisk {
	named := map[string][]vdisk{} // by volume group, not seen in the list yet
	var order []string
	for _, d := range vgDisks {
		if named[d.VolumeGroup] == nil {
			order = append(order, d.VolumeGroup)
		}
		named[d.VolumeGroup] = append(named[d.VolumeGroup], d)
	}
	var out []inventory.OtherDisk
	for _, vg := range vgs {
		mine := named[vg.UUID] != nil
		for _, a := range vg.Attachments {
			mine = mine || a.VM == vm
		}
		if !mine || len(vg.Disks) == 0 {
			continue
		}
		delete(named, vg.UUID)
		for _, d := range vg.Disks {
			o := inventory.OtherDisk{Name: fmt.Sprintf("%s disk %d", vg.Name, d.Index), On: fmt.Sprintf("volume group %q", vg.Name)}
			if d.Size != nil {
				o.Size = int64(*d.Size)
			}
			out = append(out, o)
		}
	}
	for _, id := range order {
		for _, d := range named[id] {
			out = append(out, inventory.OtherDisk{Name: d.Label, Size: d.Size, On: "volume group " + id})
		}
	}
	return out
}

// protectionNotes reports protection domains that list the VM (GET v2.0
// /protection_domains, vms[].vm_id / vm_name). hcimig's own (pd.go) are
// said by the pass that uses them.
func protectionNotes(pds []pdDTO, err error, vm string) []string {
	if err != nil {
		return []string{"could not check protection domains: " + strings.TrimPrefix(err.Error(), "listing protection domains: ")}
	}
	var notes []string
	for _, pd := range pds {
		if pd.holds(vm) && !isPDName(pd.Name, vm) {
			notes = append(notes, fmt.Sprintf("the VM is protected by protection domain %q (active=%v); its own snapshots and replication continue", pd.Name, pd.Active))
		}
	}
	return notes
}

// secondCopy: the protection domain that keeps the VM at another site too, "" for none.
func secondCopy(pds []pdDTO, vm string) string {
	for i := range pds {
		if to := pds[i].remote(); len(to) > 0 && pds[i].holds(vm) {
			return fmt.Sprintf("the Nutanix protection domain %q (to %s)", pds[i].Name, strings.Join(to, ", "))
		}
	}
	return ""
}

func (v *vmInfo) running() bool { return !strings.EqualFold(v.cfg.PowerState, "OFF") }

// machine builds the inventory: data disks in bus/index order, the boot
// disk marked (boot configuration, else the first disk) but not yet moved
// to the front.
func (v *vmInfo) machine() *inventory.Machine {
	cfg := &v.cfg
	m := &inventory.Machine{
		Platform: "nutanix", Hostname: cfg.Name, OS: cfg.GuestOS, Firmware: "bios", CPUs: cfg.cpus(), MemoryMB: int64(cfg.MemoryMB),
		AgentInfo: "agentless Nutanix AHV", HardwareID: inventory.NewHardwareID(cfg.UUID, false), StorageCluster: v.cluster, StorageNodes: v.nodes, OffFirst: true,
		Tracking: &inventory.Tracking{Short: false, How: "none (whole-disk compare)",
			Why: "Prism Element reports changed regions only between protection-domain snapshots (seen on AOS 7.3), and this copy was not read through one: it read the whole disk and sent only the blocks that differ"},
	}
	if p := v.inPD; p != nil {
		why := pdUnusable(p)
		m.ProtectionDomain = &inventory.ProtectionDomain{Name: p.Name, VMs: len(p.VMs), Usable: why == "", Why: why}
	}
	if cfg.Boot != nil && cfg.Boot.UEFIBoot {
		m.Firmware = "uefi"
	}
	boot := v.boot
	if boot < 0 {
		boot = 0
	}
	for i, d := range v.disks {
		path := d.VMDiskUUID
		if path == "" {
			path = d.Label
		}
		m.Disks = append(m.Disks, inventory.Disk{
			Index: i, Name: d.Label, Path: path, Ident: d.VMDiskUUID, Size: d.Size, SectorSize: 512,
			Bus: d.Bus, Model: "AHV " + strings.ToUpper(d.Bus), Boot: i == boot,
		})
	}
	for i, n := range cfg.VMNICs {
		net := v.networks[n.NetworkUUID]
		if net == "" {
			net = n.NetworkUUID
		}
		m.NICs = append(m.NICs, inventory.NIC{Name: fmt.Sprintf("nic%d", i), MAC: strings.ToLower(n.MacAddress), Network: net, Carries: n.carries(v.vlans), Seen: inventory.SeenAddrs(n.IP)})
	}
	m.StayBehind = v.stay
	m.Attached = cfg.cards()
	m.Notes = append(m.Notes, v.notes...)
	m.SecondCopy = secondCopy(v.pds, cfg.UUID)
	return m
}

// Inventory describes a VM without opening it. The boot disk is the one the
// VM's boot configuration names, else the lowest bus/index (SCSI, SATA,
// IDE, PCI); Open refines this by looking at the disk contents when the
// configuration names none.
func (c *Client) Inventory(vm string) (*inventory.Machine, error) {
	return c.InventoryContext(context.Background(), vm)
}

// InventoryContext is Inventory with a context.
func (c *Client) InventoryContext(ctx context.Context, vm string) (*inventory.Machine, error) {
	v, err := c.vmInfo(ctx, vm)
	if err != nil {
		return nil, err
	}
	m := v.machine()
	m.Disks = inventory.OrderBootFirst(m.Disks)
	m.TPM = c.vtpm(ctx, vm)
	if !v.partial {
		c.kmu.Lock()
		c.last = looked{vm: vm, cfg: v.cfg, m: m.Copy(), at: time.Now()}
		c.kmu.Unlock()
	}
	return m, nil
}

// vtpm says whether the VM has a virtual TPM: "2.0" or "none", "" when the
// cluster does not say. The v2.0 VM description has no word for it; the
// v3 one has spec.resources.vtpm_config on the AOS versions that offer a
// vTPM (6.5 and later). Best effort: a cluster without the call, or a
// VM description without vtpm_config, is "not known".
func (c *Client) vtpm(ctx context.Context, id string) string {
	var v struct {
		Spec struct {
			Resources struct {
				VTPM *struct {
					Enabled bool `json:"vtpm_enabled"`
				} `json:"vtpm_config"`
			} `json:"resources"`
		} `json:"spec"`
	}
	if _, err := c.call(ctx, "GET", v3Base, "/vms/"+url0(id), nil, nil, &v); err != nil {
		c.logf("nutanix: reading whether VM %s has a virtual TPM (not known): %v", id, err)
		return ""
	}
	switch {
	case v.Spec.Resources.VTPM == nil:
		return ""
	case v.Spec.Resources.VTPM.Enabled:
		return "2.0"
	}
	return "none"
}

// entityNames maps the uuids of hosts, networks and storage containers to
// their names, and those of the networks to their VLANs as well, best effort:
// what cannot be read is left out (and logged).
func (c *Client) entityNames(ctx context.Context) (out map[string]string, vlans map[string]int) {
	out, vlans = map[string]string{}, map[string]int{}
	for _, path := range []string{"/hosts", "/networks", "/storage_containers"} {
		var l struct {
			Entities []struct {
				UUID          string `json:"uuid"`
				ContainerUUID string `json:"storage_container_uuid"`
				Name          string `json:"name"`
				VLAN          *num   `json:"vlan_id"` // a network
			} `json:"entities"`
		}
		if _, err := c.call(ctx, "GET", v2Base, path, nil, nil, &l); err != nil {
			c.logf("nutanix: reading names of %s for the VM list (uuids shown instead): %v", strings.TrimPrefix(path, "/"), err)
			continue
		}
		for _, e := range l.Entities {
			id := e.UUID
			if id == "" {
				id = e.ContainerUUID
			}
			if id != "" && e.Name != "" {
				out[id] = e.Name
			}
			if e.VLAN != nil {
				vlans[id] = int(*e.VLAN)
			}
		}
	}
	return out, vlans
}
