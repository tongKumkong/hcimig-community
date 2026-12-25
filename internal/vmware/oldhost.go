package vmware

// A host whose NFC service is too old for reading disks over it (ESXi before
// 6.7). It answers on port 902 and takes the ticket, and then names a version
// hcimig does not speak (nfc.ErrOldHost).
//
// For most VMs nothing is lost: such a host gives their disks out as files
// (/folder), also those of a running VM. A disk that only NFC can read
// (onlyNFC) has no way from outside there. That is asked for before anything
// is done to the VM: to find it out with a snapshot in place costs the VM the
// snapshot, and its clock may be set at that (hostclock.go).

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/vmware/nfc"
)

// nfcAsk opens an NFC session for the VM without a disk and ends it. Tests
// replace it.
var nfcAsk = func(ctx context.Context, c *Client, vm moRef) error {
	conn, where, err := c.nfcSession(ctx, vm, nfc.Options{})
	if err != nil {
		return fmt.Errorf("NFC (%s): %w", orStr(where, "port 902"), err)
	}
	conn.Close()
	return nil
}

// tooOld: the host said so. Or it does not answer from here, and VMware
// documents this way of reading for later releases only: to open its port would
// be for nothing.
func tooOld(err error, version string) bool {
	if !errors.Is(err, nfc.ErrConnect) {
		return errors.Is(err, nfc.ErrOldHost)
	}
	major, minor := 0, 0
	n, _ := fmt.Sscanf(version, "%d.%d", &major, &minor)
	return n == 2 && (major < 6 || major == 6 && minor < 7)
}

// nfcServes asks the NFC service of the VM's host whether it can be read from:
// ErrOldHost, ErrConnect when it is not reached from here, else nil: anything
// else shows when a disk is opened. What it said holds as long as the host runs
// the same build of ESXi, or until a disk could not be read (openDisk).
func (c *Client) nfcServes(ctx context.Context, v *vmInfo) error {
	if said, known := c.nfcSaid.Load(v.hostKey()); known {
		err, _ := said.(error)
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := nfcAsk(ctx, c, v.Ref)
	switch {
	case tooOld(err, v.HostVersion):
		c.logf("vmware: disks on %s (%s) are read as files only: %v", v.Host, release(v.HostVersion, v.HostBuild), err)
		err = nfc.ErrOldHost
	case errors.Is(err, nfc.ErrConnect):
		return err // the port may be opened at any time
	case err != nil:
		c.logf("vmware: %s was asked whether disks can be read over NFC there: %v", v.Host, err)
		return nil
	}
	if v.HostBuild != "" {
		c.nfcSaid.Store(v.hostKey(), err)
	}
	return err
}

func (v *vmInfo) hostKey() string { return v.Host + " " + v.HostBuild }

func release(version, build string) string {
	s := "ESXi"
	if version != "" {
		s += " " + version
	}
	if build != "" {
		s += " build " + build
	}
	return s
}

// noWay says why the VM cannot be read from outside where only NFC could and
// its host does not serve it, and what works instead; nil when it can be read.
func (c *Client) noWay(ctx context.Context, v *vmInfo) error {
	why := ""
	for _, d := range v.Devices.disks {
		switch {
		case !v.onlyNFC(d):
			continue
		case d.HasParent:
			why = v.standing()
		case d.Encrypted:
			why = "the VM has a disk that vSphere encrypted"
		case d.BackingType == seSparse:
			why = "the VM has a disk in the SE sparse format"
		default:
			why = "the VM has a disk on vSAN or vVol"
		}
		break
	}
	if why == "" {
		return nil
	}
	err := c.nfcServes(ctx, v)
	if err == nil {
		return nil
	}
	why += ", so it can be read only over the NFC service of its host"
	if errors.Is(err, nfc.ErrOldHost) {
		return fmt.Errorf("%s, and that of %s (%s) is too old for it. %s", why, v.Host, release(v.HostVersion, v.HostBuild), v.otherWays(true))
	}
	return fmt.Errorf("%s: %w", why, err)
}

// otherWays: what works for a VM that cannot be read over NFC. old: because of
// the release of its host.
func (v *vmInfo) otherWays(old bool) string {
	s := "What works for this VM: the agent inside it, the boot image, "
	if old {
		s += "moving it to a host with ESXi 6.7 or later, "
	}
	s += "or a full clone of it, made in vCenter on a VMFS or NFS datastore"
	chain := len(v.foreign()) > 0
	for _, d := range v.Devices.disks {
		if d.Encrypted {
			s += " without encryption"
			chain = false
			break
		}
	}
	for _, d := range v.Devices.disks {
		chain = chain && d.BackingType != seSparse && !objectStore(v.Datastores[d.Datastore.Value].Type)
	}
	if chain {
		s += ". Or delete its snapshots in vSphere if nobody needs them (Snapshot Manager, Delete All); that does not help a linked clone"
	}
	return s
}

// oldRelease is a release of ESXi whose NFC service is too old, with its hosts
// and the VMs on them that only NFC could read.
type oldRelease struct {
	name, version string
	hosts, vms    []string
}

var oldHostCheck = compat.Spec{ID: "nfc-old", Title: "VMs with a snapshot on older ESXi hosts"}

// oldReleases asks one host of every release of ESXi before 7 (later ones all
// serve NFC) through one of its VMs.
func (c *Client) oldReleases(ctx context.Context, hosts []esxHost, vms []VMSummary) (old []oldRelease) {
	on := map[string][]VMSummary{}
	for _, v := range vms {
		if !v.Template && v.Disks > 0 {
			on[v.Host] = append(on[v.Host], v)
		}
	}
	by := map[string]*oldRelease{}
	ask := map[string]string{} // a VM there
	for _, h := range hosts {
		if h.needsNFC() || h.build == "" {
			continue
		}
		name := release(h.version, h.build)
		if by[name] == nil {
			by[name] = &oldRelease{name: name, version: h.version}
		}
		by[name].hosts = append(by[name].hosts, h.name)
		if l := on[h.name]; len(l) > 0 && ask[name] == "" {
			ask[name] = l[0].Ref
		}
	}
	var names []string
	for name := range ask {
		names = append(names, name)
	}
	sort.Strings(names)
	errs := make([]error, len(names))
	atOnce(len(names), 8, func(i int) {
		actx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		errs[i] = nfcAsk(actx, c, vmRef(ask[names[i]]))
	})
	var objects map[string]bool
	for i, name := range names {
		if !tooOld(errs[i], by[name].version) {
			continue
		}
		if objects == nil {
			objects = c.objectStores(ctx)
		}
		r := by[name]
		for _, h := range r.hosts {
			for _, v := range on[h] {
				only := v.OnlyNFC
				for _, ds := range v.diskOn {
					only = only || objects[ds]
				}
				if only {
					r.vms = append(r.vms, v.Name)
				}
			}
		}
		old = append(old, *r)
	}
	return old
}

// objectStores names the datastores that keep disks as objects.
func (c *Client) objectStores(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	l, err := c.view(ctx, "Datastore", "summary.name", "summary.type")
	if err != nil {
		c.logf("vmware: the kinds of the datastores could not be read: %v", err)
	}
	for _, d := range l {
		if objectStore(d.Props["summary.type"].str()) {
			out[d.Props["summary.name"].str()] = true
		}
	}
	return out
}

// checkOldHosts words what oldReleases found.
func checkOldHosts(ck *compat.Check, old []oldRelease) {
	var said, vms []string
	for _, r := range old {
		said = append(said, fmt.Sprintf("%s (%s)", r.name, firstFew(r.hosts)))
		vms = append(vms, r.vms...)
	}
	ck.Detail = "the NFC service of these hosts is too old for reading disks over it (it works from ESXi 6.7 on): " + strings.Join(said, "; ") +
		". The disks of their VMs are read as files over HTTPS"
	if len(vms) == 0 {
		ck.Detail += "; no VM there needs NFC now (one with a snapshot, a linked clone, disks on vSAN or vVol or encrypted by vSphere)"
		return
	}
	sort.Strings(vms)
	ck.Status = compat.Warn
	ck.Detail += fmt.Sprintf(", but %d VM(s) there cannot be read so (with a snapshot, a linked clone, or with disks on vSAN or vVol or encrypted by vSphere): %s", len(vms), firstFew(vms))
	ck.Blocks = "these VMs cannot be copied from outside as they are now; all others on these hosts can"
	ck.Fix = "for such a VM use the agent inside it or the boot image, move it to a host with ESXi 6.7 or later, or copy a full clone made in vCenter on a VMFS or NFS datastore. Snapshots that nobody needs can be deleted instead (Snapshot Manager, Delete All); that does not help a linked clone"
}

// firstFew names three and counts the rest.
func firstFew(l []string) string {
	if len(l) <= 3 {
		return strings.Join(l, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(l[:3], ", "), len(l)-3)
}
