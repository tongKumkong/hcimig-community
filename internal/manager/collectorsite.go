package manager

// Where a collector VM is put: a vSphere connection (a host or cluster,
// a datastore for its ISO, a port group), a Nutanix AHV connection (the
// cluster, a storage container for its ISO image, an AHV network) or a
// Sangfor SCP connection (a resource pool, a datastore, a classic network:
// collectorscp.go). The deployment, update and removal (collector.go,
// collectorupdate.go) run the same steps on each through collectorSite.
//
// A Nutanix collector keeps the same fields as a vSphere one: Place is the
// cluster's name, Datastore the storage container, Network the AHV
// network, ISO the name of the ISO image in Prism (hcimig-collector-xxxx),
// VMRef the VM's uuid.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"hcimig/internal/nutanix"
	"hcimig/internal/vmware"
)

// collectorKind: a connection a collector can be put on.
func collectorKind(kind string) bool { return kind == "vsphere" || kind == "nutanix" || kind == "scp" }

// siteConsole is where a person looks at a collector VM of that kind.
func siteConsole(kind string) string {
	switch kind {
	case "nutanix":
		return "Prism"
	case "scp":
		return "SCP"
	}
	return "vSphere"
}

// siteWhere names the site in sentences ("at the VMware site").
func siteWhere(kind string) string {
	switch kind {
	case "nutanix":
		return "on the Nutanix cluster"
	case "scp":
		return "on the source platform (SCP)"
	}
	return "at the VMware site"
}

// collectorSite is one signed-in platform a collector VM is managed on.
type collectorSite interface {
	// console: vSphere | Prism (for the sentences a person reads).
	console() string
	places() ([]vmware.Place, error)
	// findPlace: whether the collector's place still exists.
	findPlace(name string) (bool, error)
	// isoName: the name of the collector's ISO (an update: data is the new
	// image, old the ISO the VM runs from; deploy: data nil).
	isoName(col *Collector, data []byte, old string) string
	// isoShown: the ISO as a person finds it on the platform.
	isoShown(col *Collector, iso string) string
	upload(col *Collector, iso string, data []byte, every func(pct int)) error
	create(col *Collector, iso string) (string, error)
	powerOn(ref string) error
	removeVM(ref string) error
	// size: what the VM had that removeVM deleted (0: not known), so that
	// the new one of an update gets what a person set on the platform.
	size() (cpus, memMB int)
	deleteISO(col *Collector, iso string) (vmware.ISORemoval, error)
	close()
}

// vmSize is collectorSite.size.
type vmSize struct{ cpus, memMB int }

func (s *vmSize) size() (int, int) { return s.cpus, s.memMB }

// openSite signs in to the platform of a collector's connection.
func (m *Manager) openSite(c *Connection) (collectorSite, error) {
	switch c.Kind {
	case "vsphere":
		cl, err := m.vsphere(c)
		if err != nil {
			return nil, err
		}
		return &vsphereSite{cl: cl}, nil
	case "nutanix":
		cl, err := m.nutanixClient(c)
		if err != nil {
			return nil, err
		}
		return &nutanixSite{cl: cl}, nil
	case "scp":
		if c.password == "" {
			return nil, fmt.Errorf("sign in to SCP %s again: this manager does not have its secret key any more", c.Name)
		}
		cl, err := m.scpClient(c.Name, m.scpConfig(c))
		if err != nil {
			return nil, err
		}
		return &scpSite{cl: cl}, nil
	}
	return nil, fmt.Errorf("a collector is for vCenter, ESXi, Nutanix AHV or Sangfor SCP connections, not %s", c.Kind)
}

// ---------------------------------------------------------------------------
// vSphere

type vsphereSite struct {
	cl *vmware.Client
	ps []vmware.Place
	vmSize
}

func (s *vsphereSite) console() string { return "vSphere" }

func (s *vsphereSite) places() ([]vmware.Place, error) {
	if s.ps == nil {
		ps, err := s.cl.Places()
		if err != nil {
			return nil, err
		}
		s.ps = ps
	}
	return s.ps, nil
}

func (s *vsphereSite) findPlace(name string) (bool, error) {
	ps, err := s.places()
	if err != nil {
		return false, err
	}
	_, ok := findPlace(ps, name)
	return ok, nil
}

func (s *vsphereSite) place(name string) (vmware.Place, error) {
	ps, err := s.places()
	if err != nil {
		return vmware.Place{}, err
	}
	p, ok := findPlace(ps, name)
	if !ok {
		return vmware.Place{}, fmt.Errorf("the host or cluster %s is not in vSphere any more", name)
	}
	return p, nil
}

func (s *vsphereSite) isoName(col *Collector, data []byte, old string) string {
	if data == nil {
		return "hcimig/" + col.Name + ".iso"
	}
	return collectorISOName(col.Name, data, old)
}

func (s *vsphereSite) isoShown(col *Collector, iso string) string {
	return "[" + col.Datastore + "] " + iso
}

func (s *vsphereSite) upload(col *Collector, iso string, data []byte, every func(int)) error {
	p, err := s.place(col.Place)
	if err != nil {
		return err
	}
	pr := &progressReader{r: bytes.NewReader(data), size: int64(len(data)), every: every}
	return s.cl.Upload(p, col.Datastore, iso, pr, int64(len(data)))
}

func (s *vsphereSite) create(col *Collector, iso string) (string, error) {
	p, err := s.place(col.Place)
	if err != nil {
		return "", err
	}
	return s.cl.CreateCollector(p, vmware.CollectorSpec{Name: col.Name, CPUs: col.CPUs, MemoryMB: int64(col.MemoryMB),
		Datastore: col.Datastore, Network: col.Network, ISO: iso})
}

func (s *vsphereSite) powerOn(ref string) error { return s.cl.PowerOn(ref, 5*time.Minute) }
func (s *vsphereSite) removeVM(ref string) (err error) {
	s.cpus, s.memMB, err = s.cl.RemoveCollector(ref)
	return err
}
func (s *vsphereSite) deleteISO(col *Collector, iso string) (vmware.ISORemoval, error) {
	return s.cl.DeleteCollectorISO(col.Datastore, iso)
}
func (s *vsphereSite) close() { s.cl.Close() }

// ---------------------------------------------------------------------------
// Nutanix AHV (Prism Element): one place, the cluster.

type nutanixSite struct {
	cl *nutanix.Client
	vmSize
}

func (s *nutanixSite) console() string { return "Prism" }

func nxCtx(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

func (s *nutanixSite) places() ([]vmware.Place, error) {
	ctx, cancel := nxCtx(5 * time.Minute)
	defer cancel()
	cp, err := s.cl.CollectorPlaces(ctx)
	if err != nil {
		return nil, err
	}
	p := vmware.Place{Name: cp.Cluster, Cluster: true}
	if p.Name == "" {
		p.Name = "cluster"
	}
	for _, ct := range cp.Containers {
		p.Datastores = append(p.Datastores, vmware.PlaceDatastore{Name: ct.Name, Type: "container", FreeBytes: ct.FreeBytes})
	}
	for _, n := range cp.Networks {
		p.Networks = append(p.Networks, vmware.PlaceNetwork{Name: n.Name, VMs: n.VMs})
	}
	return []vmware.Place{p}, nil
}

// findPlace: the connection is the cluster; it is there while Prism answers.
func (s *nutanixSite) findPlace(string) (bool, error) { return true, nil }

func (s *nutanixSite) isoName(col *Collector, data []byte, old string) string {
	if data == nil {
		return col.Name
	}
	return strings.TrimSuffix(path.Base(collectorISOName(col.Name, data, old)), ".iso")
}

func (s *nutanixSite) isoShown(col *Collector, iso string) string {
	return "image " + iso + " (storage container " + col.Datastore + ")"
}

func (s *nutanixSite) upload(col *Collector, iso string, data []byte, every func(int)) error {
	ctx, cancel := nxCtx(3 * time.Hour)
	defer cancel()
	body := func() io.Reader {
		return &progressReader{r: bytes.NewReader(data), size: int64(len(data)), every: every}
	}
	_, err := s.cl.UploadCollectorImage(ctx, iso, col.Datastore, body, int64(len(data)))
	return err
}

func (s *nutanixSite) create(col *Collector, iso string) (string, error) {
	ctx, cancel := nxCtx(15 * time.Minute)
	defer cancel()
	return s.cl.CreateCollectorVM(ctx, nutanix.CollectorVMSpec{Name: col.Name, Image: iso, Network: col.Network, CPUs: col.CPUs, MemoryMB: col.MemoryMB})
}

func (s *nutanixSite) powerOn(ref string) error {
	ctx, cancel := nxCtx(10 * time.Minute)
	defer cancel()
	return s.cl.PowerOn(ctx, ref)
}

func (s *nutanixSite) removeVM(ref string) error {
	ctx, cancel := nxCtx(15 * time.Minute)
	defer cancel()
	if cpus, mem, err := s.cl.CollectorVMSize(ctx, ref); err == nil && cpus > 0 {
		s.cpus, s.memMB = cpus, mem
	}
	return s.cl.RemoveCollectorVM(ctx, ref)
}

func (s *nutanixSite) deleteISO(col *Collector, iso string) (vmware.ISORemoval, error) {
	ctx, cancel := nxCtx(15 * time.Minute)
	defer cancel()
	n, err := s.cl.DeleteCollectorImage(ctx, iso)
	if err != nil {
		return vmware.ISORemoval{}, err
	}
	if n == 0 {
		return vmware.ISORemoval{ISO: "not-found"}, nil
	}
	return vmware.ISORemoval{ISO: "deleted"}, nil
}

func (s *nutanixSite) close() { s.cl.Close() }
