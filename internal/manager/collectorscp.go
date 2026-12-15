package manager

// A collector on a Sangfor SCP connection: a VM in one of SCP's HCI
// resource pools, made through SCP's OpenAPI with the calls the SCP
// destination (internal/dest/scpdest) already uses for new VMs:
//
//   - the ISO: scp.EnsureImage, a private image of the admin project
//     distributed to the pool (as the boot image);
//   - the VM: scp.CreateFromConfig in the admin project, the image in its
//     CD drive by path on the pool's datastores, by id (SetCDImage) when
//     SCP has it at none of them, as scpdest.Create does;
//   - power: scp.Start, then SCP read until it says running;
//   - removal: scp.Stop (forced) and scp.DeleteServer by id and name (to
//     SCP's recycle bin), scp.DeleteImage.
//
// Place is the resource pool's name, Datastore the datastore's name in that
// pool, Network a classic network (switch) of the admin project in the pool
// or an edge's port group ("Edge/port group"), ISO the image's name in SCP
// (hcimig-collector-xxxx), VMRef SCP's id of the VM.
//
// The collector reads every VM of the connection; a VM in another pool is
// read from there over the network between the pools.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"hcimig/internal/scp"
	"hcimig/internal/vmware"
)

// scpCollectorNote is the description of every collector VM and image hcimig
// makes in SCP (SCP keeps 100 characters).
const scpCollectorNote = "hcimig collector: created by hcimig, safe to delete when no migration runs"

// scpCollectorDiskMB: SCP makes no VM without a disk; the collector runs
// from its ISO in memory and does not use it.
const scpCollectorDiskMB = 2048

// scpCollectorWait: how long SCP is asked again until the VM runs or is off.
var scpCollectorWait = 3 * time.Minute

type scpPool struct {
	pool  scp.Pool
	dss   []scp.Datastore
	nets  []scpNet
	place vmware.Place
}

type scpNet struct {
	label, switchID, portID string
}

type scpSite struct {
	cl    *scp.Client
	pools []scpPool
	read  bool
	// cpus, memMB: what the collector VM had when removeVM read it before
	// deleting it (an update); 0 = 2 cores, 4 GB.
	cpus  int
	memMB int64
}

func (s *scpSite) console() string { return "SCP" }

func (s *scpSite) load() error {
	if s.read {
		return nil
	}
	ctx, cancel := nxCtx(5 * time.Minute)
	defer cancel()
	pools, err := s.cl.Pools(ctx)
	if err != nil {
		return fmt.Errorf("reading SCP's resource pools: %v", err)
	}
	adm, err := s.cl.AdminTenant(ctx)
	if err != nil {
		return err
	}
	var out []scpPool
	for _, p := range pools {
		if strings.EqualFold(p.Type, "vmware") {
			continue // SCP only manages it: no VM is made there through SCP
		}
		sp := scpPool{pool: p, place: vmware.Place{Name: p.Name, Cluster: true}}
		dss, err := s.cl.Datastores(ctx, p.ID)
		if err != nil {
			return fmt.Errorf("reading the datastores of resource pool %s: %v", p.Name, err)
		}
		// The virtual datastores (aSAN) first, most room first: the default.
		sort.SliceStable(dss, func(i, j int) bool {
			if dss[i].Virtual() != dss[j].Virtual() {
				return dss[i].Virtual()
			}
			return dss[i].FreeMB() > dss[j].FreeMB()
		})
		sp.dss = dss
		for _, d := range dss {
			sp.place.Datastores = append(sp.place.Datastores, vmware.PlaceDatastore{Name: d.Name, Type: d.Type, FreeBytes: d.FreeMB() << 20})
		}
		sws, err := s.cl.ClassicSwitches(ctx, adm.ID, p.ID)
		if err != nil {
			return fmt.Errorf("reading the admin project's networks in resource pool %s: %v", p.Name, err)
		}
		for _, w := range sws {
			sp.nets = append(sp.nets, scpNet{label: w.Name, switchID: w.ID})
		}
		edges, _ := s.cl.Edges(ctx, adm.ID, p.ID) // none before SCP 6.3.80
		for _, n := range scp.EdgeNetworks(edges, adm.ID, p.ID) {
			sp.nets = append(sp.nets, scpNet{label: n.SwitchName + "/" + n.PortName, switchID: n.SwitchID, portID: n.PortID})
		}
		for _, n := range sp.nets {
			sp.place.Networks = append(sp.place.Networks, vmware.PlaceNetwork{Name: n.label})
		}
		out = append(out, sp)
	}
	s.pools, s.read = out, true
	return nil
}

func (s *scpSite) places() ([]vmware.Place, error) {
	if err := s.load(); err != nil {
		return nil, err
	}
	var ps []vmware.Place
	for _, p := range s.pools {
		ps = append(ps, p.place)
	}
	return ps, nil
}

func (s *scpSite) pool(name string) (scpPool, error) {
	if err := s.load(); err != nil {
		return scpPool{}, err
	}
	for _, p := range s.pools {
		if p.pool.Name == name || p.pool.ID == name {
			return p, nil
		}
	}
	return scpPool{}, fmt.Errorf("SCP has no HCI resource pool %s any more", name)
}

func (s *scpSite) findPlace(name string) (bool, error) {
	if err := s.load(); err != nil {
		return false, err
	}
	_, err := s.pool(name)
	return err == nil, nil
}

func (s *scpSite) isoName(col *Collector, data []byte, old string) string {
	if data == nil {
		return col.Name
	}
	return strings.TrimSuffix(path.Base(collectorISOName(col.Name, data, old)), ".iso")
}

func (s *scpSite) isoShown(col *Collector, iso string) string {
	return "image " + iso + " (resource pool " + col.Place + ")"
}

// seekProgress is the ISO as SCP's upload reads it: once for its hash, then
// again to send it. Progress counts the sending only.
type seekProgress struct {
	*bytes.Reader
	size   int64
	passes int
	last   int
	every  func(int)
}

func (p *seekProgress) Seek(off int64, whence int) (int64, error) {
	if off == 0 && whence == io.SeekStart {
		p.passes++
	}
	return p.Reader.Seek(off, whence)
}

func (p *seekProgress) Read(b []byte) (int, error) {
	n, err := p.Reader.Read(b)
	if p.passes >= 2 && p.size > 0 && p.every != nil {
		done := p.size - int64(p.Reader.Len())
		if pct := int(done * 100 / p.size); pct != p.last {
			p.last = pct
			p.every(pct)
		}
	}
	return n, err
}

func (s *scpSite) upload(col *Collector, iso string, data []byte, every func(int)) error {
	p, err := s.pool(col.Place)
	if err != nil {
		return err
	}
	ctx, cancel := nxCtx(3 * time.Hour)
	defer cancel()
	spec := scp.ImageSpec{Name: iso, PoolIDs: []string{p.pool.ID}, Description: scpCollectorNote}
	r := &seekProgress{Reader: bytes.NewReader(data), size: int64(len(data)), every: every}
	_, err = s.cl.EnsureImage(ctx, spec, r, int64(len(data)))
	return err
}

func (s *scpSite) image(ctx context.Context, name, poolID string) (scp.Image, error) {
	ims, err := s.cl.Images(ctx, "")
	if err != nil {
		return scp.Image{}, fmt.Errorf("SCP did not list its images: %v", err)
	}
	adm, err := s.cl.AdminTenant(ctx)
	if err != nil {
		return scp.Image{}, err
	}
	// Only the image upload made: the admin project's, with the collector's
	// description. One of that name that someone else made is not booted.
	for _, im := range ims {
		if im.Name == name && im.OwnerID == adm.ID && im.Description == scpCollectorNote && im.Status == "active" && (poolID == "" || im.InPool(poolID)) {
			return im, nil
		}
	}
	return scp.Image{}, fmt.Errorf("SCP has no active image %s in the resource pool", name)
}

func (s *scpSite) create(col *Collector, iso string) (string, error) {
	p, err := s.pool(col.Place)
	if err != nil {
		return "", err
	}
	var ds *scp.Datastore
	for i := range p.dss {
		if p.dss[i].Name == col.Datastore || p.dss[i].ID == col.Datastore {
			ds = &p.dss[i]
		}
	}
	if ds == nil {
		return "", fmt.Errorf("resource pool %s has no datastore %s any more", p.pool.Name, col.Datastore)
	}
	var nw *scpNet
	for i := range p.nets {
		if p.nets[i].label == col.Network || p.nets[i].switchID == col.Network || (p.nets[i].portID != "" && p.nets[i].portID == col.Network) {
			nw = &p.nets[i]
		}
	}
	if nw == nil {
		return "", fmt.Errorf("the admin project has no network %s in resource pool %s any more", col.Network, p.pool.Name)
	}
	ctx, cancel := nxCtx(15 * time.Minute)
	defer cancel()
	im, err := s.image(ctx, iso, p.pool.ID)
	if err != nil {
		return "", err
	}
	cores, mem := 2, int64(4096)
	if s.cpus > 0 && s.memMB > 0 {
		cores, mem = s.cpus, s.memMB
	}
	cs := scp.ConfigSpec{Name: col.Name, Description: scpCollectorNote, PoolID: p.pool.ID, DatastoreID: ds.ID,
		Cores: cores, MemoryMB: mem, DiskMB: []int64{scpCollectorDiskMB}, VirtIO: true, CDFirst: true, OS: scp.LinuxOS,
		Cards: []scp.ConfigCard{{SwitchID: nw.switchID, PortID: nw.portID, Model: "virtio", Connected: true}}}
	// SCP does not say on which datastore it put the image's file: the
	// chosen one first, then the pool's others (as scpdest.Create).
	order := []scp.Datastore{*ds}
	for _, d := range p.dss {
		if d.ID != ds.ID {
			order = append(order, d)
		}
	}
	var srv scp.Server
	for i, where := range order {
		cs.CDs = []scp.CDPath{scp.ImagePath(where.ID, im)}
		srv, err = s.cl.CreateFromConfig(ctx, cs)
		if err == nil || !noSuchSCPImage(err) || i == len(order)-1 {
			break
		}
	}
	if noSuchSCPImage(err) {
		// At none of the paths: an empty drive, then the image by id.
		cs.CDs = []scp.CDPath{{}}
		if srv, err = s.cl.CreateFromConfig(ctx, cs); err == nil {
			if _, err = s.cl.SetCDImage(ctx, srv.ID, "ide2", im.ID); err != nil {
				return srv.ID, fmt.Errorf("SCP made VM %s but did not take image %s into its CD drive: %v", srv.Name, im.Name, err)
			}
		}
	}
	if err != nil {
		return "", err
	}
	return srv.ID, nil
}

// noSuchSCPImage: SCP refused a VM because a file named for its CD drive is
// not there (the wordings scpdest knows).
func noSuchSCPImage(err error) bool {
	if err == nil {
		return false
	}
	t := strings.ToLower(err.Error())
	return strings.Contains(t, "image") || strings.Contains(t, "iso file") || strings.Contains(t, "cd/dvd configuration")
}

func scpPower(sv scp.Server) string {
	switch {
	case sv.Status != "":
		return sv.Status
	case sv.PowerState == "on":
		return "running"
	case sv.PowerState == "off":
		return "stopped"
	}
	return "unknown"
}

func (s *scpSite) waitPower(ctx context.Context, ref, want string) error {
	deadline := time.Now().Add(scpCollectorWait)
	last := ""
	for {
		if sv, err := s.cl.Server(ctx, ref); err == nil {
			if last = scpPower(sv); last == want {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("SCP still says the collector VM is %s after %s, not %s", last, scpCollectorWait, want)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(scpCollectorWait / 60):
		}
	}
}

func (s *scpSite) powerOn(ref string) error {
	ctx, cancel := nxCtx(10 * time.Minute)
	defer cancel()
	if err := s.cl.Start(ctx, ref); err != nil {
		return err
	}
	return s.waitPower(ctx, ref, "running")
}

// removeVM powers the collector VM off and deletes it to SCP's recycle bin.
// Only a VM named hcimig-collector-...: any other is refused. One SCP no
// longer has is gone already.
func (s *scpSite) removeVM(ref string) error {
	ctx, cancel := nxCtx(15 * time.Minute)
	defer cancel()
	sv, err := s.cl.Server(ctx, ref)
	if scp.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !strings.HasPrefix(sv.Name, "hcimig-collector-") {
		return fmt.Errorf("refusing to delete SCP VM %s: it is %q, not a collector hcimig made", ref, sv.Name)
	}
	if sv.Cores > 0 && sv.MemoryMB > 0 {
		s.cpus, s.memMB = sv.Cores, sv.MemoryMB
	}
	if scpPower(sv) != "stopped" {
		if err := s.cl.Stop(ctx, ref, true); err != nil {
			// SCP 6.12.0 refused a power-off once and took it later
			// (scpdest.stop): read the state before giving up.
			if now, rerr := s.cl.Server(ctx, ref); rerr != nil || scpPower(now) != "stopped" {
				return fmt.Errorf("powering the collector VM off: %v", err)
			}
		} else if err := s.waitPower(ctx, ref, "stopped"); err != nil {
			return err
		}
	}
	err = s.cl.DeleteServer(ctx, ref, sv.Name, false)
	if scp.IsNotFound(err) {
		return nil
	}
	return err
}

// deleteISO deletes the collector's image (only one named
// hcimig-collector-... that hcimig uploaded: the admin project's, with the
// collector's description).
func (s *scpSite) deleteISO(col *Collector, iso string) (vmware.ISORemoval, error) {
	if !strings.HasPrefix(iso, "hcimig-collector-") {
		return vmware.ISORemoval{}, fmt.Errorf("refusing to delete SCP image %q: not a collector image hcimig made", iso)
	}
	ctx, cancel := nxCtx(15 * time.Minute)
	defer cancel()
	ims, err := s.cl.Images(ctx, "")
	if err != nil {
		return vmware.ISORemoval{}, err
	}
	adm, err := s.cl.AdminTenant(ctx)
	if err != nil {
		return vmware.ISORemoval{}, err
	}
	n := 0
	for _, im := range ims {
		if im.Name != iso || im.OwnerID != adm.ID || im.Description != scpCollectorNote {
			continue // not one upload made
		}
		if err := s.cl.DeleteImage(ctx, im.ID); err != nil && !scp.IsNotFound(err) {
			return vmware.ISORemoval{}, err
		}
		n++
	}
	if n == 0 {
		return vmware.ISORemoval{ISO: "not-found"}, nil
	}
	return vmware.ISORemoval{ISO: "deleted"}, nil
}

// close: the client is the connection's shared one (scpClient).
func (s *scpSite) close() {}

var _ collectorSite = (*scpSite)(nil)
