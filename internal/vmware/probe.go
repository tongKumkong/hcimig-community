package vmware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/spaceguard"
	"hcimig/internal/vmware/nfc"
)

// ProbeOptions says what to check on one vCenter or ESXi host.
type ProbeOptions struct {
	Target string // the connection's name, for the report
	// Deep also takes and removes a snapshot of VM (its ref or name), the
	// way a copy of a running VM does.
	Deep bool
	VM   string
	// Space: the free space hcimig keeps on a source datastore
	// (internal/spaceguard; the zero value is the default floor): the
	// datastores under it are named.
	Space spaceguard.Config
	// NFCHosts, when set, gets the hosts whose NFC port was looked at.
	NFCHosts *[]NFCHost
	// LicenceEnds, when set, gets the licences that end, when they could be read.
	LicenceEnds func([]LicenceEnd)
}

// The privileges of the signed-in account that hcimig's calls need, by
// what they are for. The ids are vSphere's privilege ids.
var (
	// Reading disk files: asked about a datastore, which is not below the VMs
	// in the inventory: a role on a VM folder does not reach it.
	privRead = []string{"System.Read", "Datastore.Browse", "Datastore.FileManagement"}
	// The ticket for the hosts' NFC service.
	privNFC      = []string{"VirtualMachine.Provisioning.GetVmFiles"}
	privSnapshot = []string{"VirtualMachine.State.CreateSnapshot", "VirtualMachine.State.RemoveSnapshot"}
	// Switching the tracking on, and asking it.
	privCBT      = []string{"VirtualMachine.Config.ChangeTracking", "VirtualMachine.Provisioning.DiskRandomRead"}
	privShutdown = []string{"VirtualMachine.Interact.PowerOff"}
	// Switching a network card's "Connected" and "Connect at power on" off.
	privNetOff    = []string{"VirtualMachine.Interact.DeviceConnection", "VirtualMachine.Config.EditDevice"}
	privCollector = []string{"VirtualMachine.Inventory.Create", "VirtualMachine.Inventory.Delete", "VirtualMachine.Interact.PowerOn",
		"VirtualMachine.Interact.PowerOff", "Datastore.FileManagement", "Datastore.AllocateSpace", "Network.Assign", "Resource.AssignVMToPool"}
)

// Probe tries, read-only, every call hcimig makes on vSphere: the service
// content, the sign-in, what the server is (ESXi or vCenter, version,
// build), its licence, the privileges of the account for what hcimig
// does (snapshots, disk reads, changed-block tracking, the collector VM),
// the VM and datastore listings, and the HTTP datastore file access the
// disk reads use (on a small file: a disk descriptor). The deep check
// adds a snapshot taken and removed on a VM the person picks.
func Probe(cfg Config, o ProbeOptions) *compat.Report {
	rn := compat.NewRunner("vsphere", o.Target, o.Deep, cfg.Trace)
	r := rn.R
	var c *Client
	defer func() {
		if c != nil {
			c.Close()
		}
	}()
	rn.Run(compat.Spec{ID: "reach", Title: "The server answers as vSphere", Core: true,
		Blocks: "nothing can be read from this server",
		Fix:    "check the address of the vCenter or ESXi host, that the manager can reach its port 443, and the certificate fingerprint if one is set"},
		func(ck *compat.Check) error {
			cl, err := newClient(cfg)
			if err != nil {
				return err
			}
			if err := cl.serviceContent(); err != nil {
				var te *ErrThumbprint
				if errors.As(err, &te) {
					ck.Fix = "if the change is expected, an admin accepts the new certificate on the connection's card"
				}
				return err
			}
			c = cl
			a := cl.sc.About
			kind := "standalone ESXi host"
			if a.IsVCenter() {
				kind = "vCenter"
			}
			ck.Detail = fmt.Sprintf("%s (%s, API %s)", a.FullName, kind, a.APIVersion)
			return nil
		})
	signed := false
	rn.Run(compat.Spec{ID: "signin", Title: "Sign in", Core: true,
		Blocks: "nothing can be read from this server",
		Fix:    "check the user name and password (vCenter users are usually user@vsphere.local)"},
		func(ck *compat.Check) error {
			if c == nil {
				ck.Status, ck.Detail = compat.Skip, "the server did not answer"
				return nil
			}
			ctx, cancel := ctxTimeout(time.Minute)
			defer cancel()
			if err := c.login(ctx); err != nil {
				return err
			}
			signed = true
			ck.Detail = "signed in as " + cfg.User
			return nil
		})
	skip := func(s compat.Spec) bool {
		if !signed {
			rn.Skip(s, "needs a working sign-in")
			return true
		}
		return false
	}

	vs := compat.Spec{ID: "version", Title: "Product and version"}
	if c != nil {
		a := c.sc.About
		r.Product, r.Version = a.Name, a.Version
		r.About = a.FullName
		rn.Run(vs, func(ck *compat.Check) error {
			*ck = r.VersionCheck("vmware")
			kind := "standalone ESXi host"
			if a.IsVCenter() {
				kind = "vCenter"
			}
			ck.Detail += fmt.Sprintf("; build %s, API %s, %s", a.Build, a.APIVersion, kind)
			return nil
		})
	} else {
		rn.Skip(vs, "the server did not answer")
	}

	ls := compat.Spec{ID: "licence", Title: "Licence", Needs: []string{compat.NeedLive, compat.NeedCollector, compat.NeedShutdown},
		Blocks: "the free ESXi licence makes the vSphere API read-only: running VMs cannot be copied (no snapshot) and no collector VM can be deployed; powered-off VMs can still be read",
		Fix:    "apply a paid vSphere licence (or an evaluation licence) to the host, or shut the VM down before copying it"}
	if !skip(ls) {
		rn.Run(ls, func(ck *compat.Check) error {
			if c.sc.LicenseManager.Value == "" {
				ck.Status, ck.Detail = compat.Skip, "the server did not name its licence manager"
				return nil
			}
			ctx, cancel := ctxTimeout(time.Minute)
			defer cancel()
			p, err := c.props(ctx, c.sc.LicenseManager, "licenses")
			if err != nil {
				ck.Status, ck.Detail = compat.Skip, "could not read the licence: "+err.Error()
				return nil
			}
			var names []string
			free := false
			if l := p["licenses"]; l != nil {
				for _, li := range l.Kids {
					ed, name := li.str("editionKey"), li.str("name")
					if ed == "" && name == "" {
						continue
					}
					names = append(names, strings.TrimSpace(name+" ("+ed+")"))
					if freeEdition(ed, name) {
						free = true
					}
				}
			}
			if len(names) == 0 {
				ck.Status, ck.Detail = compat.Skip, "the server listed no licence"
				return nil
			}
			ends, err := c.LicenceEnds()
			if err == nil && o.LicenceEnds != nil {
				o.LicenceEnds(ends)
			}
			ck.Detail = strings.Join(names, ", ") + endsText(ends)
			if free && !c.sc.About.IsVCenter() {
				ck.Detail += ": the free licence"
				return errors.New("API is read-only")
			}
			return nil
		})
	}

	var vms []VMSummary
	lv := compat.Spec{ID: "list-vms", Title: "List the VMs", Core: true, Needs: []string{compat.NeedList},
		Blocks: "no VM can be picked from this server",
		Fix:    "give this account at least the read-only role on the VMs (in vCenter: on the datacenter, with Propagate)"}
	if !skip(lv) {
		rn.Run(lv, func(ck *compat.Check) error {
			l, err := c.ListVMs()
			if err != nil {
				return err
			}
			vms = l
			on := 0
			for _, v := range l {
				if v.PowerState == "poweredOn" {
					on++
				}
			}
			ck.Detail = fmt.Sprintf("%d VM(s), %d running", len(l), on)
			if len(l) == 0 {
				ck.Status = compat.Warn
				ck.Detail = "this account sees no VM"
				ck.Fix = "if there are VMs, give this account a role on them (in vCenter: on the datacenter, with Propagate)"
			}
			return nil
		})
	}

	// Privileges: on a VM for what is done to VMs, on the root folder for
	// the collector (it creates a VM). Skipped when the server cannot say.
	sample := pickSample(vms, "")
	never := func([]string) bool { return false }
	always := func([]string) bool { return true }
	objects := false // the datastore asked about is vSAN or vVol
	// warn: without these (the missing ones) hcimig still works.
	privs := func(s compat.Spec, entity moRef, ids []string, warn func(missing []string) bool) {
		if skip(s) {
			return
		}
		if c.sc.AuthorizationManager.Value == "" || c.sessionKey() == "" {
			rn.Skip(s, "this server did not give what is needed to ask about privileges; the other checks show what works")
			return
		}
		if entity.Value == "" {
			rn.Skip(s, "no VM to ask about")
			return
		}
		rn.Run(s, func(ck *compat.Check) error {
			ctx, cancel := ctxTimeout(time.Minute)
			defer cancel()
			has, err := c.hasPrivileges(ctx, entity, ids)
			if err != nil {
				ck.Status = compat.Skip
				ck.Detail = "this vSphere version could not be asked about privileges (" + err.Error() + "); the other checks show what works"
				return nil
			}
			var missing []string
			for _, id := range ids {
				if !has[id] {
					missing = append(missing, id)
				}
			}
			what := "the VM " + entity.Value
			if entity == c.sc.RootFolder {
				what = "the top of the inventory"
			} else if entity.Type == "Datastore" {
				what = "the datastore " + entity.Value
				if objects {
					what += " (vSAN or vVol: its disks are read over port 902, which needs no right on it; disks on VMFS and NFS need them)"
				}
			}
			if len(missing) == 0 {
				ck.Detail = fmt.Sprintf("granted on %s: %s", what, strings.Join(ids, ", "))
				return nil
			}
			ck.Detail = fmt.Sprintf("missing on %s: %s", what, strings.Join(missing, ", "))
			ck.Fix = "give this account a role with " + strings.Join(missing, ", ") + " (in vCenter: on the datacenter, with Propagate, so that it covers the VMs and the datastores)"
			if warn(missing) {
				ck.Status = compat.Warn
				return nil
			}
			return errors.New("privilege missing")
		})
	}
	vmEntity, dsEntity, major := moRef{}, moRef{}, 0
	if sample != nil {
		vmEntity = vmRef(sample.Ref)
		ctx, cancel := ctxTimeout(time.Minute)
		if p, err := c.props(ctx, vmEntity, "datastore"); err == nil {
			for _, r := range p["datastore"].children("ManagedObjectReference") {
				dsEntity = r.ref()
				break
			}
		}
		if dsEntity.Value == "" {
			dsEntity = vmEntity
		} else if p, err := c.props(ctx, dsEntity, "summary.type"); err == nil {
			objects = objectStore(p["summary.type"].str())
		}
		major = c.oldestHost(ctx)
		cancel()
	}
	privs(compat.Spec{ID: "priv-read", Title: "Privilege: read disks", Needs: []string{compat.NeedRead},
		Blocks: "no VM disk can be read"}, dsEntity, privRead, func(missing []string) bool {
		return objects || len(missing) == 1 && missing[0] == "Datastore.FileManagement" // the check that reads a file says whether this server wants it
	})
	privs(compat.Spec{ID: "priv-nfc", Title: "Privilege: read disks over port 902", Needs: []string{compat.NeedLive},
		Blocks: "running VMs on ESXi 7 and later, VMs with a snapshot and disks on vSAN or vVol cannot be copied"}, vmEntity, privNFC, func([]string) bool {
		return major < 7 // there the files of a running VM can be read too
	})
	privs(compat.Spec{ID: "priv-snapshot", Title: "Privilege: snapshots", Needs: []string{compat.NeedLive},
		Blocks: "running VMs cannot be copied (a copy takes a snapshot); powered-off VMs still work"}, vmEntity, privSnapshot, never)
	privs(compat.Spec{ID: "priv-cbt", Title: "Privilege: changed-block tracking",
		Blocks: "every copy reads the whole disks instead of only what changed"}, vmEntity, privCBT, always)
	privs(compat.Spec{ID: "priv-shutdown", Title: "Privilege: shut the source down",
		Blocks: "hcimig cannot shut the source VM down at cutover; shut it down yourself"}, vmEntity, privShutdown, always)
	privs(compat.Spec{ID: "priv-netoff", Title: "Privilege: take the source off the network",
		Blocks: "hcimig cannot disconnect the source VM's network cards at cutover; disconnect them yourself"}, vmEntity, privNetOff, always)
	rootEntity := moRef{}
	if c != nil {
		rootEntity = c.sc.RootFolder
	}
	privs(compat.Spec{ID: "priv-collector", Title: "Privilege: deploy a collector VM", Needs: []string{compat.NeedCollector},
		Blocks: "no collector VM can be deployed at this site; the manager can still read the VMs itself"}, rootEntity, privCollector, never)

	ds := compat.Spec{ID: "datastores", Title: "Datastores", Needs: []string{compat.NeedRead, compat.NeedCollector},
		Blocks: "VM disks cannot be located", Fix: "give this account at least the read-only role on the datastores"}
	if !skip(ds) {
		rn.Run(ds, func(ck *compat.Check) error {
			ctx, cancel := ctxTimeout(2 * time.Minute)
			defer cancel()
			l, err := c.view(ctx, "Datastore", "summary.name", "summary.freeSpace", "summary.capacity", "summary.accessible")
			if err != nil {
				return err
			}
			acc, off := 0, 0
			var free int64
			var low []string
			for _, d := range l {
				if a := d.Props["summary.accessible"]; a != nil && !a.bool() {
					off++
					continue
				}
				acc++
				f, capacity := d.Props["summary.freeSpace"].int64(), d.Props["summary.capacity"].int64()
				free += f
				if capacity > 0 && f < o.Space.Floor(capacity) {
					low = append(low, fmt.Sprintf("%s (%s free of %s)", d.Props["summary.name"].str(), spaceguard.Human(f), spaceguard.Human(capacity)))
				}
			}
			ck.Detail = fmt.Sprintf("%d datastore(s) accessible, %.0f GB free", acc, float64(free)/(1<<30))
			if len(low) > 0 {
				// Said, not warned about: most servers have a datastore that
				// is full by design (ISO files, a host's local disk). It
				// matters only for the VMs that live on one.
				sort.Strings(low)
				more := ""
				if len(low) > 5 {
					more, low = fmt.Sprintf(" and %d more", len(low)-5), low[:5]
				}
				ck.Detail += fmt.Sprintf("; under the free space hcimig keeps on a source datastore (%s): %s%s. A running VM on one of these is not copied until it has room (a copy takes a snapshot that grows there); VMs that are off are not concerned",
					o.Space.Rule(), strings.Join(low, ", "), more)
			}
			if off > 0 {
				ck.Status = compat.Warn
				ck.Detail += fmt.Sprintf("; %d not accessible", off)
				ck.Fix = "VMs on an inaccessible datastore cannot be read; look at it in vSphere"
			}
			if acc == 0 && len(l) > 0 {
				return errors.New("no datastore is accessible")
			}
			return nil
		})
	}

	dp := compat.Spec{ID: "disk-path", Title: "Read a disk through the datastore file access", Needs: []string{compat.NeedRead},
		Blocks: "no VM disk can be read (the copy reads them over HTTPS from the datastore)",
		Fix:    "give this account Datastore.Browse and Datastore.FileManagement on the datastore, and check that nothing between the manager and the server blocks /folder downloads"}
	if !skip(dp) {
		cold := pickSample(vms, "poweredOff")
		if cold == nil {
			cold = sample
		}
		if cold == nil {
			rn.Skip(dp, "no VM with a disk to try it on")
		} else {
			rn.Run(dp, func(ck *compat.Check) error {
				file, n, err := c.readDescriptor(cold.Ref)
				if errors.Is(err, errOnlyNFC) {
					ck.Status, ck.Detail = compat.Skip, fmt.Sprintf("the disks of VM %q %v", cold.Name, err)
					return nil
				}
				if err != nil {
					if cold.PowerState == "poweredOn" {
						ck.Status = compat.Warn
						ck.Detail = fmt.Sprintf("could not read the disk descriptor of the running VM %q: %v", cold.Name, err)
						ck.Fix = "a running VM may lock its files; try again when a powered-off VM exists, or use the deep check"
						return nil
					}
					ck.Detail = fmt.Sprintf("VM %q", cold.Name)
					return err
				}
				ck.Detail = fmt.Sprintf("read %s (%d bytes, the descriptor of a disk of VM %q) the way the copy reads disks", file, n, cold.Name)
				return nil
			})
		}
	}

	if !skip(nfcPortCheck) {
		var old []oldRelease
		rn.Run(nfcPortCheck, func(ck *compat.Check) error {
			ctx, cancel := ctxTimeout(2 * time.Minute)
			defer cancel()
			up, err := c.esxHosts(ctx)
			if err != nil {
				return err
			}
			if len(up) == 0 {
				ck.Status, ck.Detail = compat.Skip, "this account sees no connected ESXi host"
				return nil
			}
			old = c.oldReleases(ctx, up, vms)
			hosts := c.nfcHosts(ctx, up, old)
			if len(hosts) == 0 {
				ck.Status, ck.Detail = compat.Skip, "not needed: no host here is new enough for reading disks over this port"
				return nil
			}
			if o.NFCHosts != nil {
				*o.NFCHosts = hosts
			}
			*ck = CheckNFCHosts(hosts, "the manager")
			return nil
		})
		if len(old) > 0 {
			rn.Run(oldHostCheck, func(ck *compat.Check) error { checkOldHosts(ck, old); return nil })
		}
	}

	sn := compat.Spec{ID: "snapshot", Title: "Take and remove a snapshot", Needs: []string{compat.NeedLive},
		Blocks:  "running VMs cannot be copied (a copy takes a snapshot); powered-off VMs still work",
		Fix:     "give this account the snapshot privileges, and look at the VM in vSphere (disk mode, existing snapshots, free space on its datastore)",
		Timeout: 30 * time.Minute}
	switch {
	case !o.Deep:
		rn.Skip(sn, "only the deep check takes a snapshot (it is off by default)")
	case !signed:
		rn.Skip(sn, "needs a working sign-in")
	default:
		vm := findVM(vms, o.VM)
		if vm == nil {
			rn.Skip(sn, "pick a VM for the deep check")
			break
		}
		rn.Run(sn, func(ck *compat.Check) error {
			b := make([]byte, 3)
			rand.Read(b)
			name := SnapshotPrefix + "check-" + hex.EncodeToString(b)
			desc := "Test snapshot taken by the hcimig connection check; removed at once. Safe to delete."
			vctx, vcancel := ctxTimeout(2 * time.Minute)
			before, _ := c.vmInfo(vctx, vm.Ref)
			clock := c.hostClock(vctx, before)
			vcancel()
			if clock != nil {
				ck.Status = compat.Warn
				ck.Detail = fmt.Sprintf("no snapshot was taken of VM %q: %s, and VMware Tools can set the clock of a running VM to its host's time when a snapshot is taken or removed", vm.Name, clock)
				ck.Fix = "set the clock that is wrong (a host: its time server), or name a VM for the check that is powered off or has no VMware Tools running"
				return nil
			}
			res, err := c.runTask("CreateSnapshot_Task", vmRef(vm.Ref).xml("_this")+tag("name", name)+tag("description", desc)+
				tag("memory", "false")+tag("quiesce", "false"), fmt.Sprintf("creating snapshot %q", name), 10*time.Minute)
			if err != nil {
				if IsFault(err, "RestrictedVersion") {
					ck.Fix = "this host has the free ESXi licence, which does not allow snapshots through the API: apply a paid or evaluation licence"
				}
				return fmt.Errorf("VM %q: %w", vm.Name, err)
			}
			snap := res.ref()
			if snap.Type == "" {
				snap.Type = "VirtualMachineSnapshot"
			}
			way, rerr := c.readFrozen(before)
			if err := c.removeSnapshot(vmRef(vm.Ref), snap, name, 20*time.Minute, c.logf); err != nil {
				if disksLeft(err) {
					r.Leftover = fmt.Sprintf("disks of VM %q that VMware has not merged yet", vm.Name)
					ck.Fix = fmt.Sprintf("on VM %q in vSphere: Snapshots, Consolidate", vm.Name)
					return err
				}
				r.Leftover = fmt.Sprintf("snapshot %q of VM %q", name, vm.Name)
				ck.Fix = fmt.Sprintf("delete the snapshot %q of VM %q in vSphere (Snapshots > Manage); hcimig also removes it at the next copy of that VM", name, vm.Name)
				return fmt.Errorf("the snapshot %q of VM %q was taken but could not be removed: %w", name, vm.Name, err)
			}
			ck.Detail = fmt.Sprintf("snapshot %q of VM %q taken and removed", name, vm.Name) + way
			if rerr != nil {
				ck.Fix = "give this account VirtualMachine.Provisioning.GetVmFiles (Allow virtual machine download) on the VM"
				if major >= 7 {
					return fmt.Errorf("the snapshot %q of VM %q was taken and removed, but the disk it froze could not be read over NFC, the only way ESXi 7 and later allow: %w", name, vm.Name, rerr)
				}
				ck.Status = compat.Warn
				ck.Detail += fmt.Sprintf("; the disk it froze could not be read over NFC (%v), which VMs with a snapshot and disks on vSAN or vVol need", rerr)
			}
			return nil
		})
	}
	return rn.Done()
}

// oldestHost is the major version of the oldest ESXi host: a vCenter 7 or 8
// has hosts of version 6 too, whose running VMs are read without NFC. The
// server's own version when no host says one.
func (c *Client) oldestHost(ctx context.Context) int {
	oldest, _ := strconv.Atoi(strings.SplitN(c.sc.About.Version, ".", 2)[0])
	l, err := c.view(ctx, "HostSystem", "config.product.version")
	if err != nil {
		c.logf("vmware: the versions of the ESXi hosts could not be read: %v", err)
	}
	for _, h := range l {
		if n, _ := strconv.Atoi(strings.SplitN(h.Props["config.product.version"].str(), ".", 2)[0]); n > 0 && n < oldest {
			oldest = n
		}
	}
	return oldest
}

// readFrozen reads the first sector of a disk of a running VM over the host's
// NFC service, the way a copy does it while a snapshot holds the disk. way
// says what was done. A port that does not answer from here is no error: the
// check of that port says it, and the reader may stand elsewhere.
func (c *Client) readFrozen(v *vmInfo) (way string, err error) {
	if v == nil || v.Power != "poweredOn" {
		return "", nil
	}
	for _, d := range v.Devices.disks {
		if v.diskProblem(d, true) != "" || d.Encrypted {
			continue
		}
		done := make(chan struct{})
		defer close(done)
		p := newNFCPass(c, v.Ref, done, 0)
		defer p.close()
		err := p.disk(d.FileName).read(0, make([]byte, nfcSector))
		if errors.Is(err, nfc.ErrConnect) {
			return "; the disk it froze was not read: port 902 of the host does not answer from here", nil
		}
		if errors.Is(err, nfc.ErrOldHost) {
			return "; the disk it froze is read as a file: the NFC service of this host is too old", nil
		}
		if err != nil {
			return "", err
		}
		return "; the disk it froze was read over NFC", nil
	}
	return "", nil
}

// freeEdition recognises the free ESXi licence ("VMware vSphere 6
// Hypervisor", edition esxBasic). A guess from the licence names: there is
// no API flag that says "read-only".
func freeEdition(edition, name string) bool {
	e, n := strings.ToLower(edition), strings.ToLower(name)
	return strings.HasPrefix(e, "esxbasic") || strings.Contains(n, "hypervisor") && !strings.Contains(n, "evaluation")
}

// pickSample returns a VM with disks (in the given power state, "" = any),
// non-template, or nil.
func pickSample(vms []VMSummary, power string) *VMSummary {
	for i := range vms {
		v := &vms[i]
		if v.Template || v.Disks == 0 || (power != "" && v.PowerState != power) {
			continue
		}
		return v
	}
	return nil
}

// findVM finds a VM by ref or name.
func findVM(vms []VMSummary, ref string) *VMSummary {
	if ref == "" {
		return nil
	}
	for i := range vms {
		if vms[i].Ref == ref {
			return &vms[i]
		}
	}
	for i := range vms {
		if strings.EqualFold(vms[i].Name, ref) {
			return &vms[i]
		}
	}
	return nil
}

// hasPrivileges asks HasPrivilegeOnEntity (vSphere 5.5 and later) which of
// the privileges the current session has on entity.
func (c *Client) hasPrivileges(ctx context.Context, entity moRef, ids []string) (map[string]bool, error) {
	body := c.sc.AuthorizationManager.xml("_this") + entity.xml("entity") + tag("sessionId", c.sessionKey())
	for _, id := range ids {
		body += tag("privId", id)
	}
	r, err := c.call(ctx, "HasPrivilegeOnEntity", body)
	if err != nil {
		return nil, err
	}
	vals := r.children("returnval")
	if len(vals) != len(ids) {
		return nil, fmt.Errorf("HasPrivilegeOnEntity answered %d values for %d privileges", len(vals), len(ids))
	}
	out := map[string]bool{}
	for i, v := range vals {
		out[ids[i]] = strings.TrimSpace(v.Text) == "true"
	}
	return out, nil
}

func (c *Client) sessionKey() string {
	c.cmu.RLock()
	defer c.cmu.RUnlock()
	return c.session
}

var errOnlyNFC = errors.New("are read over TCP port 902 of the ESXi hosts only (vSAN, vVol or encrypted)")

// readDescriptor fetches the descriptor of the first disk of a VM through
// /folder, as Open does before reading a flat file, and returns its path
// and size.
func (c *Client) readDescriptor(ref string) (string, int, error) {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	v, err := c.vmInfo(ctx, ref)
	if err != nil {
		return "", 0, err
	}
	if len(v.Devices.disks) == 0 {
		return "", 0, fmt.Errorf("VM %q has no disk", v.Name)
	}
	d := v.Devices.disks[0]
	if v.onlyNFC(d) {
		return "", 0, errOnlyNFC
	}
	dsName, rel, err := parseDSPath(d.FileName)
	if err != nil {
		return "", 0, err
	}
	dcPath := v.Datastores[d.Datastore.Value].DCPath
	if dcPath == "" && c.sc.About.APIType == "HostAgent" {
		dcPath = "ha-datacenter"
	}
	if dcPath == "" {
		return "", 0, errors.New("datacenter of the datastore is unknown")
	}
	u := c.folderURL(dcPath, dsName, rel)
	resp, _, err := c.get(ctx, u, "")
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", 0, httpErr(resp)
	}
	buf := make([]byte, 64<<10)
	n := 0
	for n < len(buf) {
		k, err := resp.Body.Read(buf[n:])
		n += k
		if err != nil {
			break
		}
	}
	return "[" + dsName + "] " + path.Clean(rel), n, nil
}
