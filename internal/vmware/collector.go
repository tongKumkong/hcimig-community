package vmware

// A collector is a small VM that hcimig creates at the VMware site and boots
// from its own ISO. It reads VM disks over the local network and sends only
// what changed to the HCI site, so a slow link between the sites carries the
// differences and not every block that has to be compared.
//
// This file is everything the manager needs to put one there through the
// vSphere sign-in it already has: where a VM can go (Places), copying the
// ISO to a datastore (Upload) and creating, starting and removing the VM.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// CollectorNote marks the VMs hcimig created. RemoveCollector refuses to
// touch a VM without it.
const CollectorNote = "hcimig collector: created by hcimig, safe to delete when no migration is running"

// PlaceDatastore is a datastore a collector's ISO can be stored on.
type PlaceDatastore struct {
	Name      string
	Type      string
	FreeBytes int64
	ref       moRef
}

// PlaceNetwork is a network a collector can be connected to.
type PlaceNetwork struct {
	Name        string
	Distributed bool // a distributed port group
	VMs         int  // VMs connected to it (to suggest the busiest one)
	ref         moRef
}

// Place is one host or cluster a VM can be created on.
type Place struct {
	Name       string // host name, or cluster name
	Datacenter string
	Cluster    bool
	Datastores []PlaceDatastore
	Networks   []PlaceNetwork
	pool       moRef
	vmFolder   moRef
	hosts      []moRef // members of a cluster
	// HostCPUs: the logical CPUs of one of its hosts (an average of them),
	// 0 when not known. A VM with more does not start.
	HostCPUs int
}

// view runs fn's property spec over every object of one type.
func (c *Client) view(ctx context.Context, typ string, paths ...string) ([]objContent, error) {
	r, err := c.call(ctx, "CreateContainerView", c.sc.ViewManager.xml("_this")+c.sc.RootFolder.xml("container")+
		tag("type", typ)+tag("recursive", "true"))
	if err != nil {
		return nil, err
	}
	v := r.child("returnval").ref()
	defer func() {
		dctx, dcancel := ctxTimeout(time.Minute)
		c.call(dctx, "DestroyView", v.xml("_this"))
		dcancel()
	}()
	trav := `<selectSet xsi:type="TraversalSpec">` + tag("name", "traverseView") + tag("type", "ContainerView") +
		tag("path", "view") + tag("skip", "false") + `</selectSet>`
	return c.retrieve(ctx, propSpec(typ, paths...)+objSpec(v, true, trav))
}

// Places lists where a collector VM can be created: every host or cluster
// with its datastores and networks.
func (c *Client) Places() ([]Place, error) {
	ctx, cancel := ctxTimeout(5 * time.Minute)
	defer cancel()
	crs, err := c.view(ctx, "ComputeResource", "name", "resourcePool", "datastore", "network", "parent", "host", "summary.numCpuThreads", "summary.numHosts")
	if err != nil {
		return nil, fmt.Errorf("vmware: listing hosts and clusters: %w", err)
	}
	dss, err := c.view(ctx, "Datastore", "summary.name", "summary.type", "summary.freeSpace", "summary.accessible")
	if err != nil {
		return nil, fmt.Errorf("vmware: listing datastores: %w", err)
	}
	dsBy := map[string]PlaceDatastore{}
	for _, d := range dss {
		if a := d.Props["summary.accessible"]; a != nil && !a.bool() {
			continue
		}
		dsBy[d.Ref.Value] = PlaceDatastore{Name: d.Props["summary.name"].str(), Type: d.Props["summary.type"].str(),
			FreeBytes: d.Props["summary.freeSpace"].int64(), ref: d.Ref}
	}
	nets, err := c.view(ctx, "Network", "name", "vm")
	if err != nil {
		return nil, fmt.Errorf("vmware: listing networks: %w", err)
	}
	netBy := map[string]PlaceNetwork{}
	for _, n := range nets {
		pn := PlaceNetwork{Name: n.Props["name"].str(), Distributed: n.Ref.Type == "DistributedVirtualPortgroup", ref: n.Ref}
		if l := n.Props["vm"]; l != nil {
			pn.VMs = len(l.Kids)
		}
		netBy[n.Ref.Value] = pn
	}
	var out []Place
	for _, cr := range crs {
		p := Place{Name: cr.Props["name"].str(), pool: cr.Props["resourcePool"].ref(), Cluster: cr.Ref.Type == "ClusterComputeResource"}
		if p.pool.Value == "" {
			continue
		}
		if l := cr.Props["host"]; l != nil {
			for _, k := range l.Kids {
				p.hosts = append(p.hosts, k.ref())
			}
		}
		if n := cr.Props["summary.numHosts"].int64(); n > 0 {
			p.HostCPUs = int(cr.Props["summary.numCpuThreads"].int64() / n)
		}
		// Walk up to the datacenter: its vmFolder is where VMs are created.
		cur := cr.Props["parent"].ref()
		for i := 0; i < 64 && cur.Value != "" && cur.Value != c.sc.RootFolder.Value; i++ {
			if cur.Type == "Datacenter" {
				dp, err := c.props(ctx, cur, "name", "vmFolder")
				if err != nil {
					return nil, fmt.Errorf("vmware: reading datacenter %s: %w", cur.Value, err)
				}
				p.Datacenter, p.vmFolder = dp["name"].str(), dp["vmFolder"].ref()
				break
			}
			pp, err := c.props(ctx, cur, "parent")
			if err != nil {
				return nil, fmt.Errorf("vmware: finding the datacenter of %s: %w", p.Name, err)
			}
			cur = pp["parent"].ref()
		}
		if p.vmFolder.Value == "" {
			continue
		}
		if l := cr.Props["datastore"]; l != nil {
			for _, k := range l.Kids {
				if d, ok := dsBy[k.ref().Value]; ok {
					p.Datastores = append(p.Datastores, d)
				}
			}
		}
		if l := cr.Props["network"]; l != nil {
			for _, k := range l.Kids {
				if n, ok := netBy[k.ref().Value]; ok {
					p.Networks = append(p.Networks, n)
				}
			}
		}
		sort.Slice(p.Datastores, func(i, j int) bool { return p.Datastores[i].FreeBytes > p.Datastores[j].FreeBytes })
		sort.Slice(p.Networks, func(i, j int) bool { return strings.ToLower(p.Networks[i].Name) < strings.ToLower(p.Networks[j].Name) })
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func (p Place) datastore(name string) (PlaceDatastore, bool) {
	for _, d := range p.Datastores {
		if d.Name == name {
			return d, true
		}
	}
	return PlaceDatastore{}, false
}

func (p Place) network(name string) (PlaceNetwork, bool) {
	for _, n := range p.Networks {
		if n.Name == name {
			return n, true
		}
	}
	return PlaceNetwork{}, false
}

// fileManager asks the server for its FileManager: the client does not keep
// it because nothing else needs it.
func (c *Client) fileManager(ctx context.Context) (moRef, error) {
	r, err := c.call(ctx, "RetrieveServiceContent", `<_this type="ServiceInstance">ServiceInstance</_this>`)
	if err != nil {
		return moRef{}, err
	}
	fm := r.path("returnval", "fileManager").ref()
	if fm.Value == "" {
		return moRef{}, fmt.Errorf("the server has no file manager")
	}
	return fm, nil
}

// Upload stores a file on a datastore of place p, creating its folder. rel
// is the path inside the datastore, e.g. "hcimig/hcimig-collector.iso". The
// reader is consumed once: a failed upload is not retried here.
func (c *Client) Upload(p Place, dsName, rel string, r io.Reader, size int64) error {
	d, ok := p.datastore(dsName)
	if !ok {
		return fmt.Errorf("vmware: %s has no datastore %q", p.Name, dsName)
	}
	if d.FreeBytes > 0 && size > 0 && d.FreeBytes < size+(64<<20) {
		return fmt.Errorf("vmware: datastore %s has %d MB free, the file needs %d MB", dsName, d.FreeBytes>>20, size>>20)
	}
	ctx, cancel := ctxTimeout(2 * time.Hour)
	defer cancel()
	ds, err := c.datastore(ctx, d.ref)
	if err != nil {
		return fmt.Errorf("vmware: %w", err)
	}
	if i := strings.LastIndex(rel, "/"); i > 0 {
		fm, err := c.fileManager(ctx)
		if err != nil {
			return fmt.Errorf("vmware: creating folder %s: %w", rel[:i], err)
		}
		body := fm.xml("_this") + tag("name", "["+dsName+"] "+rel[:i])
		if p.vmFolder.Value != "" && c.sc.About.APIType != "HostAgent" {
			// vCenter needs the datacenter the datastore path is relative to.
			if dc, derr := c.datacenterOf(ctx, d.ref); derr == nil {
				body += dc.xml("datacenter")
			}
		}
		body += tag("createParentDirectories", "true")
		if _, err := c.call(ctx, "MakeDirectory", body); err != nil && !IsFault(err, "FileAlreadyExists") {
			return fmt.Errorf("vmware: creating folder %s on %s: %w", rel[:i], dsName, err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", c.folderURL(ds.DCPath, dsName, rel), r)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	if ck := c.getCookie(); ck != "" {
		req.Header.Set("Cookie", "vmware_soap_session="+ck)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("vmware: uploading %s to %s: %w", rel, dsName, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("vmware: uploading %s to %s: %w", rel, dsName, httpErr(resp))
	}
	return nil
}

// datacenterOf walks up from an object to its datacenter.
func (c *Client) datacenterOf(ctx context.Context, r moRef) (moRef, error) {
	cur := r
	for i := 0; i < 64 && cur.Value != ""; i++ {
		if cur.Type == "Datacenter" {
			return cur, nil
		}
		p, err := c.props(ctx, cur, "parent")
		if err != nil {
			return moRef{}, err
		}
		cur = p["parent"].ref()
	}
	return moRef{}, fmt.Errorf("no datacenter above %s", r)
}

// CollectorSpec describes the VM to create.
type CollectorSpec struct {
	Name      string
	CPUs      int   // default 4
	MemoryMB  int64 // default 4096
	Datastore string
	Network   string
	ISO       string // path inside Datastore, e.g. "hcimig/hcimig-collector.iso"
}

// collectorConfig builds the VirtualMachineConfigSpec. Elements are in the
// order of the vim25 schema; the server rejects other orders.
func collectorConfig(s CollectorSpec, n PlaceNetwork, dvsUUID, dvsPortgroupKey string) string {
	var nicBacking string
	if n.Distributed {
		nicBacking = `<backing xsi:type="VirtualEthernetCardDistributedVirtualPortBackingInfo"><port>` +
			tag("switchUuid", dvsUUID) + tag("portgroupKey", dvsPortgroupKey) + `</port></backing>`
	} else {
		nicBacking = `<backing xsi:type="VirtualEthernetCardNetworkBackingInfo">` + tag("deviceName", n.Name) + `</backing>`
	}
	connect := `<connectable>` + tag("startConnected", "true") + tag("allowGuestControl", "false") + tag("connected", "true") + `</connectable>`
	cd := `<deviceChange>` + tag("operation", "add") + `<device xsi:type="VirtualCdrom">` + tag("key", "-1") +
		`<backing xsi:type="VirtualCdromIsoBackingInfo">` + tag("fileName", "["+s.Datastore+"] "+s.ISO) + `</backing>` +
		connect + tag("controllerKey", "200") + tag("unitNumber", "0") + `</device></deviceChange>`
	// VMXNET3 (the image has its driver): an emulated E1000 costs the host
	// CPU for every packet and is the slower one.
	nic := `<deviceChange>` + tag("operation", "add") + `<device xsi:type="VirtualVmxnet3">` + tag("key", "-2") +
		nicBacking + connect + tag("addressType", "generated") + `</device></deviceChange>`
	// Where the host is short of CPU, the machines in production come before
	// more CPUs of a collector: it weighs what two CPUs weigh by default.
	shares := `<cpuAllocation><shares>` + tag("shares", "2000") + tag("level", "custom") + `</shares></cpuAllocation>`
	return tag("name", s.Name) + tag("guestId", "ubuntu64Guest") + tag("annotation", CollectorNote) +
		`<files>` + tag("vmPathName", "["+s.Datastore+"]") + `</files>` +
		tag("numCPUs", fmt.Sprint(s.CPUs)) + tag("memoryMB", fmt.Sprint(s.MemoryMB)) + cd + nic + shares
}

// CreateCollector creates the VM (not started) and returns its reference.
// It has no disk: the hcimig ISO runs from memory.
func (c *Client) CreateCollector(p Place, s CollectorSpec) (string, error) {
	if s.CPUs <= 0 {
		s.CPUs = 4
	}
	if s.MemoryMB <= 0 {
		s.MemoryMB = 4096
	}
	if s.Name == "" || s.ISO == "" {
		return "", fmt.Errorf("vmware: a collector needs a name and an ISO")
	}
	if _, ok := p.datastore(s.Datastore); !ok {
		return "", fmt.Errorf("vmware: %s has no datastore %q", p.Name, s.Datastore)
	}
	n, ok := p.network(s.Network)
	if !ok {
		return "", fmt.Errorf("vmware: %s has no network %q", p.Name, s.Network)
	}
	var uuid, key string
	if n.Distributed {
		ctx, cancel := ctxTimeout(2 * time.Minute)
		pg, err := c.props(ctx, n.ref, "key", "config.distributedVirtualSwitch")
		if err == nil {
			key = pg["key"].str()
			var sw map[string]*node
			if sw, err = c.props(ctx, pg["config.distributedVirtualSwitch"].ref(), "uuid"); err == nil {
				uuid = sw["uuid"].str()
			}
		}
		cancel()
		if err != nil || uuid == "" || key == "" {
			return "", fmt.Errorf("vmware: reading distributed port group %s: %v", n.Name, err)
		}
	}
	body := p.vmFolder.xml("_this") + "<config>" + collectorConfig(s, n, uuid, key) + "</config>" + p.pool.xml("pool")
	if p.Cluster {
		// A cluster without DRS needs the host named; with DRS it is allowed.
		h, err := c.pickHost(p, s.Datastore, n)
		if err != nil {
			return "", err
		}
		body += h.xml("host")
	}
	res, err := c.runTask("CreateVM_Task", body, "creating VM "+s.Name, 10*time.Minute)
	if err != nil {
		return "", fmt.Errorf("vmware: %w", err)
	}
	ref := res.ref()
	if ref.Value == "" {
		return "", fmt.Errorf("vmware: creating VM %s: the server returned no VM", s.Name)
	}
	return ref.Value, nil
}

// pickHost chooses a cluster member that is connected, not in maintenance
// mode and sees both the datastore and the network.
func (c *Client) pickHost(p Place, dsName string, n PlaceNetwork) (moRef, error) {
	d, _ := p.datastore(dsName)
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	has := func(l *node, r moRef) bool {
		if l == nil {
			return false
		}
		for _, k := range l.Kids {
			if k.ref().Value == r.Value {
				return true
			}
		}
		return false
	}
	for _, h := range p.hosts {
		hp, err := c.props(ctx, h, "name", "datastore", "network", "runtime.connectionState", "runtime.inMaintenanceMode")
		if err != nil {
			continue
		}
		if hp["runtime.connectionState"].str() != "connected" || hp["runtime.inMaintenanceMode"].bool() {
			continue
		}
		if has(hp["datastore"], d.ref) && has(hp["network"], n.ref) {
			return h, nil
		}
	}
	return moRef{}, fmt.Errorf("vmware: no connected host of cluster %s sees both datastore %s and network %s", p.Name, dsName, n.Name)
}

// RemoveCollector powers a collector VM off and deletes it. It refuses any
// VM that hcimig did not create. It returns the size the VM had, 0 when it
// was gone already.
func (c *Client) RemoveCollector(vm string) (cpus, memMB int, err error) {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	p, err := c.props(ctx, vmRef(vm), "config.annotation", "runtime.powerState", "name", "config.hardware.numCPU", "config.hardware.memoryMB")
	cancel()
	if IsFault(err, "ManagedObjectNotFound") {
		return 0, 0, nil // already deleted in vSphere
	}
	if err != nil {
		return 0, 0, fmt.Errorf("vmware: reading VM %s: %w", vm, err)
	}
	if p["name"].str() == "" {
		return 0, 0, nil // already gone
	}
	if !strings.Contains(p["config.annotation"].str(), "hcimig collector") {
		return 0, 0, fmt.Errorf("vmware: VM %s (%s) was not created by hcimig; not deleting it", vm, p["name"].str())
	}
	cpus, memMB = int(p["config.hardware.numCPU"].int64()), int(p["config.hardware.memoryMB"].int64())
	if p["runtime.powerState"].str() != "poweredOff" {
		if _, err := c.runTask("PowerOffVM_Task", vmRef(vm).xml("_this"), "powering off "+vm, 5*time.Minute); err != nil && !IsFault(err, "InvalidPowerState") {
			return cpus, memMB, fmt.Errorf("vmware: %w", err)
		}
	}
	if _, err := c.runTask("Destroy_Task", vmRef(vm).xml("_this"), "deleting "+vm, 5*time.Minute); err != nil {
		return cpus, memMB, fmt.Errorf("vmware: %w", err)
	}
	return cpus, memMB, nil
}

// ISORemoval says what DeleteCollectorISO did.
type ISORemoval struct {
	ISO         string // deleted | not-found
	Folder      string // removed | kept (other files in it) | not-found
	FolderFiles int    // files left in the folder when it is kept
}

// DeleteCollectorISO deletes the ISO file that was uploaded for a
// collector, rel inside datastore dsName ("hcimig/<name>.iso"), and then the
// folder "hcimig" if nothing else is in it. It refuses any other path: only
// an .iso file directly inside that folder. The folder is listed first and
// deleted only when the listing is empty (deleting a folder on a datastore
// deletes everything in it).
func (c *Client) DeleteCollectorISO(dsName, rel string) (ISORemoval, error) {
	var res ISORemoval
	dir, file := "", rel
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		dir, file = rel[:i], rel[i+1:]
	}
	if dir != "hcimig" || file == "" || !strings.HasSuffix(strings.ToLower(file), ".iso") || strings.ContainsAny(file, `\[]`) || strings.Contains(rel, "..") {
		return res, fmt.Errorf("vmware: %q is not a collector ISO (hcimig/<name>.iso); not deleting it", rel)
	}
	ctx, cancel := ctxTimeout(10 * time.Minute)
	defer cancel()
	dss, err := c.view(ctx, "Datastore", "summary.name", "browser")
	if err != nil {
		return res, fmt.Errorf("vmware: listing datastores: %w", err)
	}
	var ds, browser moRef
	for _, d := range dss {
		if d.Props["summary.name"].str() == dsName {
			ds, browser = d.Ref, d.Props["browser"].ref()
		}
	}
	if ds.Value == "" {
		return res, fmt.Errorf("vmware: no datastore named %q", dsName)
	}
	fm, err := c.fileManager(ctx)
	if err != nil {
		return res, fmt.Errorf("vmware: %w", err)
	}
	dcArg := ""
	if c.sc.About.APIType != "HostAgent" {
		// vCenter needs the datacenter the datastore path is relative to.
		dc, err := c.datacenterOf(ctx, ds)
		if err != nil {
			return res, fmt.Errorf("vmware: finding the datacenter of %s: %w", dsName, err)
		}
		dcArg = dc.xml("datacenter")
	}
	del := func(path string) error {
		_, err := c.runTask("DeleteDatastoreFile_Task", fm.xml("_this")+tag("name", path)+dcArg, "deleting "+path, 5*time.Minute)
		return err
	}
	isoPath := "[" + dsName + "] " + rel
	switch err := del(isoPath); {
	case err == nil:
		res.ISO = "deleted"
	case IsFault(err, "FileNotFound"):
		res.ISO = "not-found"
	default:
		return res, fmt.Errorf("vmware: %w", err)
	}
	if browser.Value == "" {
		res.Folder = "kept" // cannot list it: leave it
		return res, nil
	}
	folder := "[" + dsName + "] " + dir
	spec := `<searchSpec><details>` + tag("fileType", "true") + tag("fileSize", "false") + tag("modification", "false") + tag("fileOwner", "false") + `</details></searchSpec>`
	r, err := c.runTask("SearchDatastore_Task", browser.xml("_this")+tag("datastorePath", folder)+spec, "listing "+folder, 5*time.Minute)
	if IsFault(err, "FileNotFound") {
		res.Folder = "not-found"
		return res, nil
	}
	if err != nil {
		res.Folder = "kept"
		return res, fmt.Errorf("vmware: the ISO was deleted, but the folder could not be listed: %w", err)
	}
	if r != nil {
		res.FolderFiles = len(r.children("file"))
	}
	if res.FolderFiles > 0 {
		res.Folder = "kept"
		return res, nil
	}
	if err := del(folder); err != nil && !IsFault(err, "FileNotFound") {
		res.Folder = "kept"
		return res, fmt.Errorf("vmware: the ISO was deleted, but not the empty folder %s: %w", folder, err)
	}
	res.Folder = "removed"
	return res, nil
}
