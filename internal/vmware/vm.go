package vmware

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
)

// VMSummary is one line of ListVMs.
type VMSummary struct {
	Ref           string // managed object id, e.g. "vm-42" (vCenter) or "12" (ESXi)
	Name          string
	PowerState    string // poweredOn | poweredOff | suspended
	GuestFullName string
	CPUs          int
	MemoryMB      int64
	DiskBytes     int64 // sum of virtual disk capacities
	Disks         int
	HasSnapshots  bool
	// OnlyNFC: a disk's own settings leave no way to it but the host's NFC
	// service (isFile). So does a datastore that keeps disks as objects:
	// diskOn names those its disks are on.
	OnlyNFC        bool
	diskOn         []string
	Template       bool
	ChangeTracking bool
	Filters        []string // the I/O filters of its disks (vdisk.Filters)
	// ManagedBy: the product that made this VM and looks after it, by the key it
	// is registered under in vCenter (config.managedBy); "" for most.
	ManagedBy string
	// Where it lives (origin.go): "" / nil when not known.
	Datacenter, Cluster, Host string
	Folder                    string   // folder path below the datacenter, "a/b"
	Networks                  []string // the network of each card, in card order
	Datastores                []string
	// Carries: what those networks hand to the cards, in the same order (ReadCarries;
	// nil: not read, or the server does not say). on: how it finds them.
	Carries []*inventory.Carries
	on      []cardOn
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

// speaks: the interface spoken with this server is of this major version or
// later. A server refuses a whole question for one property it does not know.
func (c *Client) speaks(major int) bool {
	n, err := strconv.Atoi(strings.SplitN(c.version, ".", 2)[0])
	return err == nil && n >= major
}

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
	paths := []string{"name", "runtime.powerState", "config.guestFullName", "config.guestId", "config.hardware.numCPU",
		"config.hardware.memoryMB", "config.hardware.device", "config.template", "config.changeTrackingEnabled", "snapshot",
		"runtime.host", "parent", "datastore", "config.uuid", "config.instanceUuid", "config.annotation", "customValue"}
	if c.speaks(5) {
		paths = append(paths, "config.managedBy")
	}
	spec := propSpec("VirtualMachine", paths...) + objSpec(view, true, trav)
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
		if by := p["config.managedBy"]; by != nil {
			s.ManagedBy = clipText(by.str("extensionKey"), 100)
		}
		var nics []nicDev
		if dv := p["config.hardware.device"]; dv != nil {
			devs := parseDevices(dv.Kids)
			var on vmInfo
			if sn := p["snapshot"]; sn != nil {
				walkSnapshots(sn.children("rootSnapshotList"), &on.Snapshots)
			}
			for _, d := range devs.disks {
				s.DiskBytes += d.Capacity
				s.Disks++
				d.HasParent = d.HasParent && !on.onlyOurs()
				s.OnlyNFC = s.OnlyNFC || !d.isFile()
				if ds, _, err := parseDSPath(d.FileName); err == nil {
					s.diskOn = append(s.diskOn, ds)
				}
			}
			s.Filters = devs.filters()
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

// FindVM finds the one VM with this id or name. name is what the caller knows
// it by ("" when it does not): when the VM with that id has it, there is no
// doubt which one is meant, and the inventory is not listed (5,000 VMs are 49
// calls and 53 MiB, for every reader at once when a collector starts again).
// Nor is it for an id that the server does not have any more.
func (c *Client) FindVM(ref, name string) (v VMSummary, err error) {
	if name != "" {
		v, err := c.vmByID(ref)
		switch {
		case err == nil && !v.Template && strings.EqualFold(v.Name, name):
			return v, nil
		case vmID.MatchString(ref) && IsFault(err, "ManagedObjectNotFound"):
			return v, platform.NoVM(fmt.Sprintf("VM %q: this server has no VM with this id", ref))
		}
	}
	vms, err := c.ListVMs()
	if err != nil {
		return v, err
	}
	n := 0
	for _, x := range vms {
		if x.Ref == ref || strings.EqualFold(x.Name, ref) {
			v = x
			n++
		}
	}
	if n != 1 {
		err = fmt.Errorf("VM %q: %d matches on this server (use --list-vms to see names and ids)", ref, n)
		if n == 0 {
			err = platform.NoVM(err.Error())
		}
		return v, err
	}
	if v.Template {
		return v, fmt.Errorf("%q is a template, not a VM", ref)
	}
	return v, nil
}

// vmID: a VM's id as a vCenter ("vm-41") and an ESXi host ("41") give it.
var vmID = regexp.MustCompile(`^(vm-)?\d+$`)

// vmByID reads what a reader has to know of the VM with this id before its
// first copy.
func (c *Client) vmByID(ref string) (v VMSummary, err error) {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	p, err := c.props(ctx, vmRef(ref), "name", "runtime.powerState", "config.template", "config.changeTrackingEnabled")
	if err != nil {
		return v, err
	}
	return VMSummary{Ref: ref, Name: p["name"].str(), PowerState: p["runtime.powerState"].str(), Template: p["config.template"].bool(),
		ChangeTracking: p["config.changeTrackingEnabled"].bool()}, nil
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
	// Filters: the ids of the I/O filters in the host that its reads and writes
	// go through, as a product for replication or continuous backup puts them
	// there; without ESXi's own for the limits of a storage policy.
	Filters []string
	Limit   inventory.Limit // of its reads and writes in a second
}

// filters names the I/O filters of all disks, each once.
func (ds devices) filters() (ids []string) {
	seen := map[string]bool{}
	for _, d := range ds.disks {
		for _, id := range d.Filters {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

type devices struct {
	disks []vdisk
	nics  []nicDev
	ctrls map[int32]controller
	// tpm: the VM has a virtual TPM (a VirtualTPM device; vSphere's is
	// always version 2.0).
	tpm bool
	// attached: what the VM has of its host and does not take along.
	attached []inventory.Attached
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
	Slot      int64    // its PCI slot in the VM; 0 or less: not said
	Seen      []string // the addresses VMware Tools saw on it
	DHCP      string   // and the first of them that a DHCP server gave it
	Model     string   // its device type ("VirtualVmxnet3")
	Limit     inventory.Limit
}

// slotName is what Linux calls the network card in that slot, where it names
// cards by their slot. The number holds a function, a bridge and a device
// (FFF.BBBBB.DDDDD); each function of a bridge is a slot of its own, the next
// one: 192 is "ens192", 1184 (function 1 of the bridge with 160) "ens161".
func slotName(slot int64) string {
	if n := slotNumber(slot); n > 0 {
		return fmt.Sprintf("ens%d", n)
	}
	return ""
}

func slotNumber(slot int64) int64 {
	if slot <= 0 || slot >= 1<<13 {
		return 0
	}
	return slot&0x3ff + slot>>10
}

// cardIDs: what each kind of card is on the PCI bus.
var cardIDs = map[string]string{"VirtualVmxnet3": "15ad:07b0", "VirtualVmxnet3Vrdma": "15ad:07b0", "VirtualVmxnet2": "15ad:0720",
	"VirtualE1000": "8086:100f", "VirtualE1000e": "8086:10d3", "VirtualPCNet32": "1022:2000"}

// seat is where a system inside the VM finds the card (inventory.NIC.Seat):
// Windows keeps the number of the slot of each of its cards, and it is the one
// VMware gives out (a Server 2019 on ESXi 6.5, slot 192, 2026-12-25).
func (n nicDev) seat() string {
	s := slotNumber(n.Slot)
	if s == 0 {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("slot:%d %s", s, cardIDs[n.Model]))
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
			for _, f := range d.children("iofilter") {
				if id := f.str(); id != "" && !strings.HasPrefix(id, "VMW_spm") {
					vd.Filters = append(vd.Filters, id)
				}
			}
			vd.Limit = limitOf(d.child("storageIOAllocation"), inventory.Limit{Of: "disk", Name: label, Unit: "IOPS"})
			ds.disks = append(ds.disks, vd)
		case d.child("macAddress") != nil || strings.Contains(t, "Ethernet") || strings.Contains(t, "Vmxnet") || strings.Contains(t, "E1000"):
			b := d.child("backing")
			n := nicDev{Key: key, Label: label, MAC: strings.ToLower(d.str("macAddress")), Backing: b.typ(),
				Network: b.str("deviceName"), PGKey: b.str("port", "portgroupKey"), OpaqueID: b.str("opaqueNetworkId"),
				NetworkMo: b.child("network").ref(), Slot: d.int64("slotInfo", "pciSlotNumber"), Model: t}
			n.Limit = limitOf(d.child("resourceAllocation"), inventory.Limit{Of: "card", Name: label, Unit: "Mbit/s"})
			ds.nics = append(ds.nics, n)
		case t == "VirtualTPM":
			ds.tpm = true
		default:
			if k := ctrlKind(t); k != "" && d.child("busNumber") != nil {
				ds.ctrls[key] = controller{Key: key, Bus: int(d.int64("busNumber")), Type: t, Kind: k, Shared: d.str("sharedBus")}
			}
			ds.attached = append(ds.attached, attached(d, label)...)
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
	Ref     moRef
	Name    string
	Desc    string
	Created time.Time // zero: not said
}

// limitOf fills x with what a resource allocation of the VM holds: at most, kept for it, and
// its shares where they are not the usual ones.
func limitOf(n *node, x inventory.Limit) inventory.Limit {
	if n == nil {
		return x
	}
	x.Max, x.Min = n.int64("limit"), n.int64("reservation")
	sh := n.child("shares")
	if sh == nil {
		sh = n.child("share") // a network card's
	}
	switch l := sh.str("level"); l {
	case "", "normal":
	case "custom":
		x.Shares = sh.str("shares")
	default:
		x.Shares = l
	}
	return x
}

func walkSnapshots(list []*node, out *[]snapInfo) {
	for _, s := range list {
		at, _ := time.Parse(time.RFC3339, s.str("createTime"))
		*out = append(*out, snapInfo{Ref: s.child("snapshot").ref(), Name: s.str("name"), Desc: s.str("description"), Created: at})
		walkSnapshots(s.children("childSnapshotList"), out)
	}
}

// vmInfo is everything Inventory and Open need about a VM.
type vmInfo struct {
	Ref  moRef
	Name string
	Host string // the ESXi host it runs on
	// HostRef: that host's object.
	HostRef moRef
	// HostVersion, HostBuild: of that host ("6.0.0", "3029758"); "" when it
	// cannot be read.
	HostVersion, HostBuild string
	Power                  string
	Guest                  string
	CPUs                   int
	Limits                 []inventory.Limit
	MemoryMB               int64
	Firmware               string
	Template               bool
	CBT                    bool
	// HW: the virtual hardware version ("vmx-04" = 4), 0 when not said.
	HW int
	// ID: its hardware id (config.uuid).
	ID *inventory.HardwareID
	// Replicated: vSphere Replication is set up for it, by its advanced settings.
	Replicated  bool
	Tools       string // guest.toolsRunningStatus
	BootDiskKey int32  // from bootOptions.bootOrder, 0 if none
	Devices     devices
	Snapshots   []snapInfo
	// Now: the server's clock, which dated them; asked for when one is another
	// program's (young).
	Now        time.Time
	Datastores map[string]datastore // by moref value
	Networks   map[string]string    // DV port group key or network moref -> name
	// AllStores: every datastore the VM has a file on; SnapDir: its
	// snapshot directory, "[datastore] dir" (space.go); LogDir: that of its
	// own log (stood.go).
	AllStores       []moRef
	SnapDir, LogDir string
	// Tasks: what vSphere did or does with the VM lately; NoSnapshot: the
	// call that takes a snapshot is switched off for it now (busy.go).
	Tasks      []moRef
	NoSnapshot bool
	raw        map[string]*node // the answer itself, without the tasks (look.go)
}

type datastore struct {
	Ref    moRef
	Name   string
	Type   string // VMFS | NFS | NFS41 | vsan | VVOL | ...
	DCPath string // inventory path of the datacenter, for /folder URLs
}

var vmPaths = []string{"name", "runtime.host", "runtime.powerState", "config.guestFullName", "config.guestId", "config.hardware", "config.cpuAllocation", "config.memoryAllocation", "config.firmware",
	"config.template", "config.changeTrackingEnabled", "config.bootOptions", "snapshot", "guest.toolsRunningStatus", "guest.net", "network",
	"datastore", "config.files.snapshotDirectory", "config.files.logDirectory", "config.version", "config.uuid", "recentTask", "disabledMethod"}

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
		SnapDir: p["config.files.snapshotDirectory"].str(), LogDir: p["config.files.logDirectory"].str(),
		HW: hwVersion(p["config.version"].str()),
	}
	more := c.extraConfig(ctx, ref)
	if v.ID = inventory.VMwareHardwareID(p["config.uuid"].str(), v.HW); v.ID != nil && !v.ID.Old && !strings.Contains(v.Guest, "Windows") {
		// A VM whose hardware version was raised in vCenter keeps the SMBIOS 2.4 of its
		// old one, and with it the way in which a Linux shows its hardware id
		// (https://access.redhat.com/solutions/4497111).
		v.ID.Old = strings.EqualFold(more["acpi.smbiosversion2.7"], "false")
	}
	// The group that vSphere Replication keeps the VM in (Broadcom KB 439520: a VM with
	// its filter does not start without one).
	v.Replicated = more["hbr_filter.gid"] != ""
	if ds := p["datastore"]; ds != nil {
		for _, k := range ds.Kids {
			if r := k.ref(); r.Value != "" {
				v.AllStores = append(v.AllStores, r)
			}
		}
	}
	for _, k := range p["recentTask"].children("ManagedObjectReference") {
		v.Tasks = append(v.Tasks, k.ref())
	}
	delete(p, "recentTask") // a task of another program is no change of the VM (LookAgain)
	v.raw = p
	for _, k := range p["disabledMethod"].children("string") {
		v.NoSnapshot = v.NoSnapshot || k.str() == "CreateSnapshot_Task"
	}
	// The ESXi host the VM runs on, by name; its id when the name cannot
	// be read (that still tells two hosts apart).
	if h := p["runtime.host"]; h != nil && h.ref().Value != "" {
		v.Host, v.HostRef = h.ref().Value, h.ref()
		if hp, err := c.props(ctx, h.ref(), "name", "summary.config.product"); err == nil {
			if n := hp["name"].str(); n != "" {
				v.Host = n
			}
			v.HostVersion, v.HostBuild = hp["summary.config.product"].str("version"), hp["summary.config.product"].str("build")
		}
	}
	v.Limits = inventory.AddLimit(nil, limitOf(p["config.cpuAllocation"], inventory.Limit{Of: "cpu", Unit: "MHz"}))
	v.Limits = inventory.AddLimit(v.Limits, limitOf(p["config.memoryAllocation"], inventory.Limit{Of: "memory", Unit: "MB"}))
	v.Firmware = "bios"
	if p["config.firmware"].str() == "efi" {
		v.Firmware = "uefi"
	}
	v.Devices = parseDevices(hw.children("device"))
	for _, d := range v.Devices.disks {
		v.Limits = inventory.AddLimit(v.Limits, d.Limit)
	}
	for _, n := range v.Devices.nics {
		v.Limits = inventory.AddLimit(v.Limits, n.Limit)
	}
	for _, g := range p["guest.net"].children("GuestNicInfo") {
		for i := range v.Devices.nics {
			if n := &v.Devices.nics[i]; g.int64("deviceConfigId") == int64(n.Key) {
				for _, a := range g.children("ipAddress") {
					n.Seen = append(n.Seen, inventory.SeenAddrs(a.str())...)
				}
				// Where they are from, which not the Tools of every system say.
				for _, a := range g.child("ipConfig").children("ipAddress") {
					if ip := net.ParseIP(a.str("ipAddress")); n.DHCP == "" && ip.To4() != nil && a.str("origin") == "dhcp" {
						n.DHCP = ip.String()
					}
				}
			}
		}
	}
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
	if len(v.foreign()) > 0 {
		v.Now, _ = time.Parse(time.RFC3339, c.serverTime(ctx))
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

// seSparse: the thin format of linked clones (Horizon).
const seSparse = "VirtualDiskSeSparseBackingInfo"

// onlyNFC: no file holds what the VM sees on this disk. vSAN and vVol keep a
// disk as an object, the file of an encrypted one is ciphertext, and one with
// a parent holds only what was written since. The host's NFC service opens the
// disk itself, whatever it is made of.
func (v *vmInfo) onlyNFC(d vdisk) bool {
	return !d.isFile() || objectStore(v.Datastores[d.Datastore.Value].Type)
}

// isFile: as far as the disk's own settings tell, a file holds what the VM sees.
func (d vdisk) isFile() bool { return !d.Encrypted && !d.HasParent && d.BackingType != seSparse }

// objectStore: a datastore of this type (summary.type) keeps disks as objects.
func objectStore(t string) bool {
	t = strings.ToLower(t)
	return strings.HasPrefix(t, "vsan") || t == "vvol"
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
	case dst == "pmem":
		return fmt.Sprintf("is on persistent-memory datastore %q, which cannot be read over /folder", ds.Name)
	case d.BackingType != "" && d.BackingType != "VirtualDiskFlatVer2BackingInfo" && d.BackingType != seSparse:
		return fmt.Sprintf("has backing %s; only flat VMDK disks (VirtualDiskFlatVer2BackingInfo) are supported", d.BackingType)
	case d.Sharing == "sharingMultiWriter":
		return "is a multi-writer (shared) disk; a snapshot cannot freeze it and other VMs may write it. Detach it or use the in-guest agent"
	case d.Ctrl.Shared != "" && d.Ctrl.Shared != "noSharing":
		return fmt.Sprintf("is on a SCSI controller with bus sharing %q (cluster shared disk); snapshots are not possible", d.Ctrl.Shared)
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
		AgentInfo: "agentless vSphere", HardwareID: v.ID,
		Tracking: &inventory.Tracking{Short: true, How: "VMware changed-block tracking",
			Why: "VMware records what is written between copies (turned on by the first copy when it is off): the final copy reads only that; a VM that is off is checked in 256 places per disk"},
	}
	if v.Power == "poweredOn" && v.Tools == "guestToolsNotRunning" {
		m.ShutdownNeeds = "VMware Tools"
	}
	// The device list is the VM's whole hardware: no VirtualTPM in it is
	// no TPM.
	m.TPM = "none"
	if v.Devices.tpm {
		m.TPM = "2.0"
	}
	m.Attached = inventory.CleanAttached(v.Devices.attached)
	m.Limits = v.Limits
	if v.Replicated {
		m.SecondCopy = "vSphere Replication"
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
		} else if d.Encrypted {
			m.Notes = append(m.Notes, fmt.Sprintf("disk %q is encrypted by vSphere (VM encryption): it is read decrypted, and the new VM's disk is not encrypted", d.Label))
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
		m.NICs = append(m.NICs, inventory.NIC{Name: n.Label, MAC: n.MAC, Network: net, Slot: slotName(n.Slot), Seat: n.seat(), Seen: n.Seen, DHCP: n.DHCP})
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
	if !v.onlyOurs() { // those go before the next copy, and the disks are the plain ones then
		if err := c.noWay(ctx, v); err != nil {
			m.Notes = append(m.Notes, "it cannot be copied from outside as it is now: "+err.Error())
		} else if on := v.standing(); on != "" && !v.CBT {
			m.Notes = append(m.Notes, on+": it is copied as it is and that stays, but VMware's change tracking is not switched on for such a VM, so every copy compares the whole disks, the final one too. "+
				"A snapshot that nobody needs any more is best deleted before the first copy")
		}
	}
	if ids := v.Devices.filters(); len(ids) > 0 && v.Power != "poweredOff" {
		// The filter has to answer when the disks go to a snapshot and back.
		// One that does not can take the VM down with it.
		m.Notes = append(m.Notes, fmt.Sprintf("the disks of this VM run through an I/O filter in ESXi (%s), from a product for replication or continuous backup. Every copy of the running VM takes a snapshot and removes it, and a filter that does not fit its host can make the VM hang or stop then. "+
			"Before the first copy, take the VM out of that product, or copy it while it is off. If it has to stay protected, ask the maker whether this filter is supported on this ESXi build", strings.Join(ids, ", ")))
	}
	if h := c.startsWithHost(ctx, v); h != "" {
		m.StartsWithHost = true
		m.Notes = append(m.Notes, fmt.Sprintf("this VM starts with its host also when it was off (it is on the start list of %s). A cutover that shuts it down takes it off that list and writes it into the VM's notes; if you shut it down yourself, take it off too, or it comes back beside the new VM when the host restarts", h))
	}
	// A datastore of a running VM that is already under the floor hcimig
	// keeps free: said when the machine is added, not at its first copy.
	m.Notes = append(m.Notes, c.spaceNotes(ctx, v)...)
	c.looked.Store(&looked{vm: vm, raw: v.raw, m: m.Copy(), at: time.Now()})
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

// extraConfig: the VM's advanced settings, by their names in lower case. Empty when they
// cannot be read.
func (c *Client) extraConfig(ctx context.Context, vm moRef) map[string]string {
	out := map[string]string{}
	if p, err := c.props(ctx, vm, "config.extraConfig"); err == nil {
		for _, o := range p["config.extraConfig"].children("OptionValue") {
			out[strings.ToLower(o.str("key"))] = o.str("value")
		}
	}
	return out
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
