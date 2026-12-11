package vmware

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// VMSummary is one line of ListVMs.
type VMSummary struct {
	Ref            string // managed object id, e.g. "vm-42" (vCenter) or "12" (ESXi)
	Name           string
	PowerState     string // poweredOn | poweredOff | suspended
	GuestFullName  string
	CPUs           int
	MemoryMB       int64
	DiskBytes      int64 // sum of virtual disk capacities
	Disks          int
	HasSnapshots   bool
	Template       bool
	ChangeTracking bool
	// Where it lives (origin.go): "" / nil when not known.
	Datacenter, Cluster, Host string
	Folder                    string   // folder path below the datacenter, "a/b"
	Networks                  []string // the network of each card, in card order
	Datastores                []string
	// What the platform calls it and what people wrote about it
	// (metadata.go): the BIOS UUID (config.uuid, what the guest sees as its
	// hardware id), the instance UUID (config.instanceUuid, unique in a
	// vCenter), the notes, the custom attributes and the tags. Empty when
	// not set or not readable. The UUIDs are lower case; a list of machines
	// names a VM by them (the manager's plan lists).
	UUID, InstanceUUID string
	Notes              string
	Attrs              map[string]string
	Tags               []Tag
}

func vmRef(id string) moRef { return moRef{Type: "VirtualMachine", Value: id} }

// ListVMs lists every virtual machine visible to the user.
func (c *Client) ListVMs() ([]VMSummary, error) {
	ctx, cancel := ctxTimeout(10 * time.Minute)
	defer cancel()
	r, err := c.call(ctx, "CreateContainerView", c.sc.ViewManager.xml("_this")+c.sc.RootFolder.xml("container")+
		tag("type", "VirtualMachine")+tag("recursive", "true"))
	if err != nil {
		return nil, fmt.Errorf("vmware: listing VMs: %w", err)
	}
	view := r.child("returnval").ref()
	defer func() {
		dctx, dcancel := ctxTimeout(time.Minute)
		c.call(dctx, "DestroyView", view.xml("_this"))
		dcancel()
	}()
	trav := `<selectSet xsi:type="TraversalSpec">` + tag("name", "traverseView") + tag("type", "ContainerView") +
		tag("path", "view") + tag("skip", "false") + `</selectSet>`
	spec := propSpec("VirtualMachine", "name", "runtime.powerState", "config.guestFullName", "config.guestId", "config.hardware.numCPU",
		"config.hardware.memoryMB", "config.hardware.device", "config.template", "config.changeTrackingEnabled", "snapshot",
		"runtime.host", "parent", "datastore", "config.uuid", "config.instanceUuid", "config.annotation", "customValue") +
		objSpec(view, true, trav)
	fields := c.fieldNames(ctx)
	ents, eerr := c.entities(ctx)
	if eerr != nil {
		c.logf("vmware: listing folders, hosts and networks for the VMs' places: %v (left empty)", eerr)
		ents = nil
	}
	var out []VMSummary
	err = c.retrieveEach(ctx, spec, func(oc objContent) error {
		p := oc.Props
		s := VMSummary{
			Ref:            oc.Ref.Value,
			Name:           p["name"].str(),
			PowerState:     p["runtime.powerState"].str(),
			GuestFullName:  GuestWords(p["config.guestFullName"].str(), p["config.guestId"].str()),
			CPUs:           int(p["config.hardware.numCPU"].int64()),
			MemoryMB:       p["config.hardware.memoryMB"].int64(),
			Template:       p["config.template"].bool(),
			ChangeTracking: p["config.changeTrackingEnabled"].bool(),
			HasSnapshots:   p["snapshot"] != nil && len(p["snapshot"].children("rootSnapshotList")) > 0,
			UUID:           strings.ToLower(p["config.uuid"].str()),
			InstanceUUID:   strings.ToLower(p["config.instanceUuid"].str()),
			Notes:          clipText(p["config.annotation"].str(), NotesMax),
			Attrs:          customValues(p["customValue"], fields),
		}
		var nics []nicDev
		if dv := p["config.hardware.device"]; dv != nil {
			devs := parseDevices(dv.Kids)
			for _, d := range devs.disks {
				s.DiskBytes += d.Capacity
				s.Disks++
			}
			nics = devs.nics
		}
		var dss []*node
		if d := p["datastore"]; d != nil {
			dss = d.Kids
		}
		place(&s, ents, p["parent"].ref(), p["runtime.host"].ref(), dss, nics)
		out = append(out, s)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("vmware: listing VMs: %w", err)
	}
	c.readTags(ctx, out)
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// readTags adds the tags of the listed VMs (tags.go). Only vCenter has
// tags. A failure leaves them empty and says why, once: in TagsNote and in
// the log.
func (c *Client) readTags(ctx context.Context, vms []VMSummary) {
	if !c.sc.About.IsVCenter() {
		c.setTagsNote("")
		return
	}
	var refs []string
	for i := range vms {
		if !vms[i].Template {
			refs = append(refs, vms[i].Ref)
		}
	}
	tags, note, err := c.vmTags(ctx, refs)
	if err != nil {
		c.setTagsNote("not read: " + err.Error())
		c.logf("vmware: the VMs' tags were not read: %v (the list is complete without them)", err)
		return
	}
	for i := range vms {
		vms[i].Tags = tags[vms[i].Ref]
	}
	c.setTagsNote(note)
}

// controller is a disk controller device.
type controller struct {
	Key    int32
	Bus    int
	Type   string // xsi:type, e.g. ParaVirtualSCSIController
	Kind   string // ide | scsi | sata | nvme
	Shared string // SCSI bus sharing: noSharing | virtualSharing | physicalSharing
}

// vdisk is a VirtualDisk device.
type vdisk struct {
	Key         int32
	CtrlKey     int32
	Unit        int
	Label       string
	Capacity    int64
	BackingType string
	FileName    string // "[ds] dir/name.vmdk"
	Datastore   moRef
	DiskMode    string
	Sharing     string
	HasParent   bool
	Encrypted   bool
	ChangeID    string
	ContentID   string // backing contentId as the API reports it (may lag behind the descriptor)
	Ctrl        controller
}

type devices struct {
	disks []vdisk
	nics  []nicDev
	ctrls map[int32]controller
	// tpm: the VM has a virtual TPM (a VirtualTPM device; vSphere's is
	// always version 2.0).
	tpm bool
}

type nicDev struct {
	Key       int32
	Label     string
	MAC       string
	Backing   string
	Network   string // deviceName (standard port group)
	PGKey     string // distributed port group key
	OpaqueID  string
	NetworkMo moRef
}

func ctrlKind(t string) string {
	switch t {
	case "VirtualIDEController":
		return "ide"
	case "VirtualNVMEController":
		return "nvme"
	case "VirtualAHCIController", "VirtualSATAController":
		return "sata"
	case "VirtualLsiLogicController", "VirtualLsiLogicSASController", "VirtualBusLogicController",
		"ParaVirtualSCSIController", "VirtualSCSIController":
		return "scsi"
	}
	return ""
}

// parseDevices reads config.hardware.device entries.
func parseDevices(list []*node) devices {
	ds := devices{ctrls: map[int32]controller{}}
	for _, d := range list {
		t := d.typ()
		key := int32(d.int64("key"))
		label := d.str("deviceInfo", "label")
		switch {
		case t == "VirtualDisk":
			b := d.child("backing")
			vd := vdisk{
				Key: key, CtrlKey: int32(d.int64("controllerKey")), Unit: int(d.int64("unitNumber")), Label: label,
				BackingType: b.typ(), FileName: b.str("fileName"), Datastore: b.child("datastore").ref(),
				DiskMode: b.str("diskMode"), Sharing: b.str("sharing"), HasParent: b.child("parent") != nil,
				Encrypted: b.child("keyId") != nil, ChangeID: b.str("changeId"), ContentID: b.str("contentId"),
			}
			if v := d.int64("capacityInBytes"); v > 0 {
				vd.Capacity = v
			} else {
				vd.Capacity = d.int64("capacityInKB") * 1024
			}
			if vd.Label == "" {
				vd.Label = fmt.Sprintf("disk %d", key)
			}
			ds.disks = append(ds.disks, vd)
		case d.child("macAddress") != nil || strings.Contains(t, "Ethernet") || strings.Contains(t, "Vmxnet") || strings.Contains(t, "E1000"):
			b := d.child("backing")
			n := nicDev{Key: key, Label: label, MAC: strings.ToLower(d.str("macAddress")), Backing: b.typ(),
				Network: b.str("deviceName"), PGKey: b.str("port", "portgroupKey"), OpaqueID: b.str("opaqueNetworkId"),
				NetworkMo: b.child("network").ref()}
			ds.nics = append(ds.nics, n)
		case t == "VirtualTPM":
			ds.tpm = true
		default:
			if k := ctrlKind(t); k != "" && d.child("busNumber") != nil {
				ds.ctrls[key] = controller{Key: key, Bus: int(d.int64("busNumber")), Type: t, Kind: k, Shared: d.str("sharedBus")}
			}
		}
	}
	for i := range ds.disks {
		ds.disks[i].Ctrl = ds.ctrls[ds.disks[i].CtrlKey]
	}
	// Controller order, then unit order: IDE (200+), SCSI (1000+), SATA
	// (15000+), NVMe (31000+) keys sort the way the BIOS enumerates them.
	sort.SliceStable(ds.disks, func(i, j int) bool {
		a, b := ds.disks[i], ds.disks[j]
		if a.CtrlKey != b.CtrlKey {
			return a.CtrlKey < b.CtrlKey
		}
		return a.Unit < b.Unit
	})
	sort.SliceStable(ds.nics, func(i, j int) bool { return ds.nics[i].Key < ds.nics[j].Key })
	return ds
}

type snapInfo struct {
	Ref  moRef
	Name string
	Desc string
}

func walkSnapshots(list []*node, out *[]snapInfo) {
	for _, s := range list {
		*out = append(*out, snapInfo{Ref: s.child("snapshot").ref(), Name: s.str("name"), Desc: s.str("description")})
		walkSnapshots(s.children("childSnapshotList"), out)
	}
}

// vmInfo is everything Inventory and Open need about a VM.
type vmInfo struct {
	Ref      moRef
	Name     string
	Host     string // the ESXi host it runs on
	Power    string
	Guest    string
	CPUs     int
	MemoryMB int64
	Firmware string
	Template bool
	CBT      bool
	// HW: the virtual hardware version ("vmx-04" = 4), 0 when not said.
	HW          int
	Tools       string // guest.toolsRunningStatus
	BootDiskKey int32  // from bootOptions.bootOrder, 0 if none
	Devices     devices
	Snapshots   []snapInfo
	Datastores  map[string]datastore // by moref value
	Networks    map[string]string    // DV port group key or network moref -> name
	// AllStores: every datastore the VM has a file on; SnapDir: its
	// snapshot directory, "[datastore] dir" (space.go).
	AllStores []moRef
	SnapDir   string
}

type datastore struct {
	Ref    moRef
	Name   string
	Type   string // VMFS | NFS | NFS41 | vsan | VVOL | ...
	DCPath string // inventory path of the datacenter, for /folder URLs
}

var vmPaths = []string{"name", "runtime.host", "runtime.powerState", "config.guestFullName", "config.guestId", "config.hardware", "config.firmware",
	"config.template", "config.changeTrackingEnabled", "config.bootOptions", "snapshot", "guest.toolsRunningStatus", "network",
	"datastore", "config.files.snapshotDirectory", "config.version"}

func (c *Client) vmInfo(ctx context.Context, id string) (*vmInfo, error) {
	ref := vmRef(id)
	p, err := c.props(ctx, ref, vmPaths...)
	if err != nil {
		return nil, fmt.Errorf("vmware: reading VM %s: %w", id, err)
	}
	if p["name"] == nil {
		return nil, fmt.Errorf("vmware: VM %s not found", id)
	}
	hw := p["config.hardware"]
	if hw == nil {
		return nil, fmt.Errorf("vmware: VM %s (%s) has no readable configuration (inaccessible or orphaned?)", id, p["name"].str())
	}
	v := &vmInfo{
		Ref: ref, Name: p["name"].str(), Power: p["runtime.powerState"].str(), Guest: GuestWords(p["config.guestFullName"].str(), p["config.guestId"].str()),
		CPUs: int(hw.int64("numCPU")), MemoryMB: hw.int64("memoryMB"), Template: p["config.template"].bool(),
		CBT: p["config.changeTrackingEnabled"].bool(), Tools: p["guest.toolsRunningStatus"].str(),
		Datastores: map[string]datastore{}, Networks: map[string]string{},
		SnapDir: p["config.files.snapshotDirectory"].str(),
		HW:      hwVersion(p["config.version"].str()),
	}
	if ds := p["datastore"]; ds != nil {
		for _, k := range ds.Kids {
			if r := k.ref(); r.Value != "" {
				v.AllStores = append(v.AllStores, r)
			}
		}
	}
	// The ESXi host the VM runs on, by name; its id when the name cannot
	// be read (that still tells two hosts apart).
	if h := p["runtime.host"]; h != nil && h.ref().Value != "" {
		v.Host = h.ref().Value
		if hp, err := c.props(ctx, h.ref(), "name"); err == nil && hp["name"].str() != "" {
			v.Host = hp["name"].str()
		}
	}
	v.Firmware = "bios"
	if p["config.firmware"].str() == "efi" {
		v.Firmware = "uefi"
	}
	v.Devices = parseDevices(hw.children("device"))
	if bo := p["config.bootOptions"]; bo != nil {
		for _, e := range bo.children("bootOrder") {
			if strings.Contains(e.typ(), "BootableDiskDevice") {
				v.BootDiskKey = int32(e.int64("deviceKey"))
				break
			}
		}
	}
	if s := p["snapshot"]; s != nil {
		walkSnapshots(s.children("rootSnapshotList"), &v.Snapshots)
	}
	// Datastores of the disks: type (vSAN/vVol detection), name and the
	// datacenter path needed for /folder URLs.
	for _, d := range v.Devices.disks {
		if d.Datastore.Value == "" {
			continue
		}
		if _, ok := v.Datastores[d.Datastore.Value]; ok {
			continue
		}
		ds, err := c.datastore(ctx, d.Datastore)
		if err != nil {
			return nil, fmt.Errorf("vmware: VM %s: %w", v.Name, err)
		}
		v.Datastores[d.Datastore.Value] = ds
	}
	// Distributed port group names (standard port groups carry their name
	// in the NIC backing). Best effort: a failure leaves the key.
	if nets := p["network"]; nets != nil {
		var objs strings.Builder
		n := 0
		for _, m := range nets.Kids {
			if r := m.ref(); r.Type == "DistributedVirtualPortgroup" {
				objs.WriteString(objSpec(r, false, ""))
				n++
			}
		}
		if n > 0 {
			res, err := c.retrieve(ctx, propSpec("DistributedVirtualPortgroup", "name", "key")+objs.String())
			if err == nil {
				for _, oc := range res {
					if k := oc.Props["key"].str(); k != "" {
						v.Networks[k] = oc.Props["name"].str()
					}
				}
			} else {
				c.logf("vmware: reading port group names: %v", err)
			}
		}
	}
	return v, nil
}

// datastore reads a datastore and walks up to its datacenter.
func (c *Client) datastore(ctx context.Context, r moRef) (datastore, error) {
	p, err := c.props(ctx, r, "summary.name", "summary.type", "parent")
	if err != nil {
		return datastore{}, fmt.Errorf("reading datastore %s: %w", r.Value, err)
	}
	ds := datastore{Ref: r, Name: p["summary.name"].str(), Type: p["summary.type"].str()}
	if c.sc.About.APIType == "HostAgent" {
		ds.DCPath = "ha-datacenter"
		return ds, nil
	}
	// Walk parents: datastore folder(s) / storage pod -> Datacenter ->
	// folders -> root folder. dcPath is the datacenter's inventory path.
	var names []string
	cur := p["parent"].ref()
	found := false
	for i := 0; i < 64 && cur.Value != "" && cur.Value != c.sc.RootFolder.Value; i++ {
		pp, err := c.props(ctx, cur, "name", "parent")
		if err != nil {
			return ds, fmt.Errorf("finding the datacenter of datastore %s: %w", ds.Name, err)
		}
		if cur.Type == "Datacenter" {
			found = true
		}
		if found {
			names = append(names, pp["name"].str())
		}
		cur = pp["parent"].ref()
	}
	if !found {
		return ds, fmt.Errorf("could not find the datacenter of datastore %s", ds.Name)
	}
	for i, j := 0, len(names)-1; i < j; i, j = i+1, j-1 {
		names[i], names[j] = names[j], names[i]
	}
	ds.DCPath = strings.Join(names, "/")
	return ds, nil
}

// diskProblem explains why a disk cannot be read agentlessly, or "".
func (v *vmInfo) diskProblem(d vdisk, needSnapshot bool) string {
	ds := v.Datastores[d.Datastore.Value]
	dst := strings.ToLower(ds.Type)
	switch {
	case strings.Contains(d.BackingType, "RawDiskMapping"):
		return "is a raw device mapping (RDM); its data is on a LUN, not in a VMDK file, and cannot be read through the datastore. Migrate this VM with the in-guest agent, or Storage vMotion the RDM to a VMDK first"
	case strings.Contains(d.BackingType, "RawDisk") || strings.Contains(d.BackingType, "PartitionedRaw"):
		return "is backed by a raw host device; only VMDK files can be read agentlessly"
	case strings.HasPrefix(dst, "vsan"):
		return fmt.Sprintf("is on vSAN datastore %q; vSAN stores disks as objects without a -flat.vmdk file, so it cannot be read over /folder. Storage vMotion it to VMFS/NFS or use the in-guest agent", ds.Name)
	case dst == "vvol":
		return fmt.Sprintf("is on vVol datastore %q; vVol disks have no -flat.vmdk file to read. Storage vMotion it to VMFS/NFS or use the in-guest agent", ds.Name)
	case dst == "pmem":
		return fmt.Sprintf("is on persistent-memory datastore %q, which cannot be read over /folder", ds.Name)
	case d.BackingType != "" && d.BackingType != "VirtualDiskFlatVer2BackingInfo":
		return fmt.Sprintf("has backing %s; only flat VMDK disks (VirtualDiskFlatVer2BackingInfo) are supported", d.BackingType)
	case d.Sharing == "sharingMultiWriter":
		return "is a multi-writer (shared) disk; a snapshot cannot freeze it and other VMs may write it. Detach it or use the in-guest agent"
	case d.Ctrl.Shared != "" && d.Ctrl.Shared != "noSharing":
		return fmt.Sprintf("is on a SCSI controller with bus sharing %q (cluster shared disk); snapshots are not possible", d.Ctrl.Shared)
	case d.Encrypted:
		return "is encrypted with VM encryption; its -flat.vmdk holds ciphertext. Decrypt the VM first"
	case d.HasParent:
		return "is a delta or linked-clone disk (its backing has a parent); consolidate or clone it to a full disk first"
	case strings.HasPrefix(d.DiskMode, "independent") && needSnapshot:
		return fmt.Sprintf("is an independent disk (mode %s); snapshots do not include independent disks, so it would be read while it changes. Power the VM off or change the disk mode to dependent", d.DiskMode)
	case d.FileName == "":
		return "has no backing file name"
	}
	return ""
}

// machine builds the inventory. Disks are in controller/unit order with the
// boot disk marked (bootOrder setting if present, else disk 0 of the lowest
// controller) but not yet moved to the front.
func (v *vmInfo) machine() (*inventory.Machine, []vdisk) {
	m := &inventory.Machine{
		Platform: "vmware", Host: v.Host, Hostname: v.Name, OS: v.Guest, Firmware: v.Firmware, CPUs: v.CPUs, MemoryMB: v.MemoryMB,
		AgentInfo: "agentless vSphere",
		Tracking: &inventory.Tracking{Short: true, How: "VMware changed-block tracking",
			Why: "VMware records what is written between copies (turned on by the first copy when it is off): the final copy reads only that; a VM that is off is checked in 256 places per disk"},
	}
	// The device list is the VM's whole hardware: no VirtualTPM in it is
	// no TPM.
	m.TPM = "none"
	if v.Devices.tpm {
		m.TPM = "2.0"
	}
	disks := v.Devices.disks
	boot := 0
	for i, d := range disks {
		if v.BootDiskKey != 0 && d.Key == v.BootDiskKey {
			boot = i
		}
	}
	for i, d := range disks {
		m.Disks = append(m.Disks, inventory.Disk{
			Index: i, Name: d.Label, Path: d.FileName, Size: d.Capacity, SectorSize: 512,
			Bus: d.Ctrl.Kind, Model: d.Ctrl.Type, Boot: i == boot,
		})
		if p := v.diskProblem(d, v.Power != "poweredOff"); p != "" {
			m.Notes = append(m.Notes, fmt.Sprintf("disk %q (%s) %s", d.Label, d.FileName, p))
		}
	}
	for _, n := range v.Devices.nics {
		net := n.Network
		if net == "" && n.PGKey != "" {
			net = v.Networks[n.PGKey]
			if net == "" {
				net = n.PGKey
			}
		}
		if net == "" {
			net = n.OpaqueID
		}
		m.NICs = append(m.NICs, inventory.NIC{Name: n.Label, MAC: n.MAC, Network: net})
	}
	if v.Template {
		m.Notes = append(m.Notes, "this VM is a template")
	}
	return m, disks
}

// Inventory describes a VM without opening it. The boot disk is the one
// named in the VM's boot order, else disk 0 of the lowest controller; Open
// refines this by looking at the disk contents.
func (c *Client) Inventory(vm string) (*inventory.Machine, error) {
	ctx, cancel := ctxTimeout(5 * time.Minute)
	defer cancel()
	v, err := c.vmInfo(ctx, vm)
	if err != nil {
		return nil, err
	}
	m, _ := v.machine()
	m.Disks = inventory.OrderBootFirst(m.Disks)
	// A datastore of a running VM that is already under the floor hcimig
	// keeps free: said when the machine is added, not at its first copy.
	m.Notes = append(m.Notes, c.spaceNotes(ctx, v)...)
	return m, nil
}

// GuestWords is the guest type vSphere set for a VM, in the platform's own
// words, where those do not claim more than the type says. The type of
// Windows Server 2016 (windows9Server64Guest) is also the type of every
// later Windows Server on a vSphere that has no type of their own, and
// vSphere 6.5 calls it "Microsoft Windows Server 2016 (64-bit)": a Windows
// Server 2022 VM was listed as Windows Server 2016 (the lab, 2026-12-11).
// Later vSphere releases say "2016 or later" themselves; so does hcimig for
// that type, and for Windows 10's (windows9_64Guest), which is also
// Windows 11's there. What the copied disks say replaces it once they were
// looked at (the manager).
func GuestWords(full, id string) string {
	for _, k := range []struct{ id, was string }{{"windows9Server64Guest", "Windows Server 2016"}, {"windows9_64Guest", "Windows 10"}} {
		if id == k.id && strings.Contains(full, k.was) && !strings.Contains(full, "or later") {
			return strings.Replace(full, k.was, k.was+" or later", 1)
		}
	}
	return full
}

// hwVersion reads a virtual hardware version: "vmx-04" is 4, anything else 0.
func hwVersion(s string) int {
	if !strings.HasPrefix(s, "vmx-") {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimPrefix(s, "vmx-"))
	if err != nil || n < 0 {
		return 0
	}
	return n
}
