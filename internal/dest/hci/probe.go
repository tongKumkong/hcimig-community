package hci

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/compat"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// ProbeOptions says what to check on one HCI.
type ProbeOptions struct {
	URL, User, Password, Thumbprint string
	// Target names the connection or destination in the report.
	Target string
	// Params are a destination's settings (storage, storage_policy,
	// network, iso): the exact objects they name must resolve. nil checks
	// the HCI connection with the choices hcimig would make by default.
	Params map[string]string
	// Deep also creates a small powered-off test VM, reads it, edits it
	// and deletes it.
	Deep  bool
	Trace *trace.Logger
	// Nets is told what the networks hand to a card (Options.Carries), once they were read.
	Nets func(map[string]*inventory.Carries)
}

// An HCI is only used to create VMs, so every check whose failure stops
// that is Core: the destination is blocked, not limited.
//
// Probe tries, read-only, every call hcimig makes on an HCI before and
// while it creates a VM: sign-in, version, datastores, storage policies,
// networks, the ISO list and MAC generation (plan, Create, BootImage,
// BootDisk and the image upload read these). The deep check adds the
// writes: create, read, edit and delete a test VM. Each check runs on its
// own; one that fails does not hide the others.
func Probe(o ProbeOptions) *compat.Report {
	kind := "hci"
	if o.Params != nil {
		kind = "hci-destination"
	}
	rn := compat.NewRunner(kind, o.Target, o.Deep, o.Trace)
	r := rn.R
	r.Product = "Sangfor HCI"
	p := o.Params
	if p == nil {
		p = map[string]string{}
	}
	d := &driver{p: map[string]string{}, tl: o.Trace}
	for k, v := range p {
		d.p[k] = v
	}

	var c *Client
	rn.Run(compat.Spec{ID: "signin", Title: "Sign in", Core: true,
		Blocks: "nothing can be created on this HCI",
		Fix:    "check the address, the user name and the password (an account with two-factor sign-in cannot be used)"},
		func(ck *compat.Check) error {
			began := time.Now()
			cl, _, err := SignIn(o.URL, o.User, o.Password, o.Thumbprint, o.Trace)
			if err != nil {
				return err
			}
			c = cl.sharing(askonce.Since(began))
			ck.Detail = "signed in as " + o.User + " (session token received)"
			return nil
		})
	skip := func(s compat.Spec) bool {
		if c == nil {
			rn.Skip(s, "needs a working sign-in")
			return true
		}
		return false
	}

	vs := compat.Spec{ID: "version", Title: "Product and version"}
	if !skip(vs) {
		rn.Run(vs, func(ck *compat.Check) error {
			r.Version = c.Version()
			r.About = strings.TrimSpace("Sangfor HCI " + r.Version)
			*ck = r.VersionCheck("hci")
			return nil
		})
	}

	// Datastores: the one a destination names, or the default choice.
	var st *storage
	dss := compat.Spec{ID: "datastores", Title: "Datastores", Core: true, Needs: []string{compat.NeedCreate, compat.NeedBootImage},
		Blocks: "no VM can be created and the boot image cannot be stored",
		Fix:    "give this account access to the datastores in HCI, or choose another datastore in the destination"}
	if !skip(dss) {
		rn.Run(dss, func(ck *compat.Check) error {
			all, err := c.storages()
			if err != nil {
				return fmt.Errorf("listing datastores: %v", err)
			}
			if len(all) == 0 {
				return errors.New("this account sees no datastore")
			}
			var free float64
			for _, s := range all {
				free += float64(s.Free)
			}
			ck.Detail = fmt.Sprintf("%d datastore(s), %.0f GB free in total", len(all), free/(1<<30))
			s, err := c.pickStorage(p["storage"])
			if err != nil {
				if p["storage"] == "" && o.Params == nil {
					// A connection without a destination: say it, do not fail.
					ck.Status = compat.Warn
					ck.Detail += "; " + err.Error()
					ck.Fix = "name a datastore in the destination"
					return nil
				}
				ck.Fix = "choose one of the datastores listed in the destination"
				return err
			}
			st = s
			chosen := "default choice"
			if p["storage"] != "" {
				chosen = "named in the destination"
			}
			ck.Detail += fmt.Sprintf("; %s: %s (%s), %.0f GB free", chosen, s.Name, map[bool]string{true: "shared", false: "local to one node"}[s.Shared == 1], float64(s.Free)/(1<<30))
			if why := c.oneNode(s); why != "" {
				ck.Fix = "choose a datastore that every node uses in the destination"
				return errors.New(why)
			}
			switch {
			case !s.Status.online():
				ck.Status = compat.Warn
				ck.Detail += fmt.Sprintf("; HCI reports its status as %s, not online", s.Status)
				ck.Fix = "look at the datastore in HCI (Storage) before migrating to it"
			case s.Free > 0 && s.Free < 20<<30:
				ck.Status = compat.Warn
				ck.Detail += "; less than 20 GB free"
				ck.Fix = "free space on it or choose another datastore"
			}
			return nil
		})
	}

	ps := compat.Spec{ID: "storage-policy", Title: "Storage policy", Needs: []string{compat.NeedCreate},
		Blocks: "no VM can be created with the storage policy the destination names",
		Fix:    "choose one of the datastore's storage policies in the destination, or none"}
	switch {
	case c == nil:
		rn.Skip(ps, "needs a working sign-in")
	case st == nil:
		rn.Skip(ps, "needs a datastore")
	default:
		rn.Run(ps, func(ck *compat.Check) error {
			list, err := c.policies(st.ID)
			id, no := st.policy(list, err, p["storage_policy"])
			if no != nil {
				return no
			}
			if err != nil {
				ck.Status, ck.Detail = compat.Warn, "could not list the storage policies ("+err.Error()+"); new VMs get HCI's default policy"
				return nil
			}
			used := ""
			for _, x := range list {
				if x.ID == id {
					used = x.Name
				}
			}
			ck.Detail = fmt.Sprintf("%d policy(ies) on %s; new VMs use %q", len(list), st.Name, used)
			if len(list) == 0 {
				ck.Status, ck.Detail = compat.Warn, "no storage policy listed for "+st.Name+"; new VMs get HCI's default"
			}
			return nil
		})
	}

	// The CPU model new VMs get: the cluster's own, and whether a model
	// set in the destination is one every node runs (HCI takes any name
	// at the creation and refuses the VM when it starts).
	cs := compat.Spec{ID: "cpu-model", Title: "CPU model of the new VMs", Needs: []string{compat.NeedCreate},
		Blocks: "new VMs would be created and then not start"}
	if c == nil {
		rn.Skip(cs, "needs a working sign-in")
	} else {
		rn.Run(cs, func(ck *compat.Check) error {
			cc := c.cpuFor(p["cpu"], 0)
			runs := ""
			if len(cc.Supported) > 0 {
				runs = "; every node runs: " + strings.Join(cc.Supported, ", ")
			}
			switch {
			case !cc.ok():
				ck.Fix = "remove the CPU model from the destination's settings (parameter cpu) to use the cluster's own"
				if cc.Cluster != "" {
					ck.Fix += " (" + cc.Cluster + ")"
				}
				ck.Fix += ", or set one of the models every node runs"
				return fmt.Errorf("%s, %s, is not a model every node of this cluster runs%s", cc.Model, cc.why(), runs)
			case cc.From == "fallback":
				ck.Status = compat.Warn
				ck.Detail = fmt.Sprintf("%s: %s (%v). The deep check starts a test VM and shows whether the nodes run it", cc.Model, cc.why(), cc.Err)
				ck.Fix = "run the deep check; if the test VM does not start, set the CPU model the cluster's own VMs use in the destination's settings (parameter cpu)"
			default:
				ck.Detail = fmt.Sprintf("%s, %s%s", cc.Model, cc.why(), runs)
				if cc.lacks(currentLevel) {
					ck.Status = compat.Warn
					ck.Detail += fmt.Sprintf(". It has no %s: Windows Server 2025, Windows 11 24H2 and Red Hat Enterprise Linux 9 and later do not start on it", dest.CPULevelText(currentLevel))
					ck.Fix = "migrate such systems to a cluster whose nodes all run a newer model; others are not affected"
					if cc.From == "destination" {
						ck.Fix = "remove the CPU model from the destination's settings (parameter cpu), or set a newer one, before such systems are migrated; others are not affected"
					}
				}
			}
			return nil
		})
	}

	var net, copyNet *network
	ns := compat.Spec{ID: "networks", Title: "Networks (edges and virtual switches)", Core: true, Needs: []string{compat.NeedCreate},
		Blocks: "no VM can be created: its network card has nothing to connect to",
		Fix:    "choose one of the listed networks in the destination"}
	if !skip(ns) {
		rn.Run(ns, func(ck *compat.Check) error {
			var ev struct {
				List []edgeSwitch `json:"evswitches"`
			}
			if err := c.call("GET", pathEdges, nil, &ev); err != nil {
				return fmt.Errorf("listing edges: %v", err)
			}
			var vg struct {
				List []vlanGroup `json:"vlan_groups"`
			}
			if err := c.call("GET", pathGroups, nil, &vg); err != nil {
				return fmt.Errorf("listing port groups: %v", err)
			}
			if o.Nets != nil {
				_, k := edgeNets(ev.List, vg.List)
				o.Nets(k)
			}
			sw, err := c.switches()
			if err != nil {
				return fmt.Errorf("listing virtual switches: %v", err)
			}
			ck.Detail = fmt.Sprintf("%d edge(s), %d port group(s), %d virtual switch(es)", len(ev.List), len(vg.List), len(sw))
			want := p["network"]
			if want == "" {
				if o.Params != nil {
					ck.Fix = "choose the virtual switch new VMs connect to in the destination"
					return errors.New("the destination names no network")
				}
				if len(ev.List)+len(sw) == 0 {
					ck.Status, ck.Fix = compat.Warn, "create an edge or a virtual switch in HCI"
					ck.Detail += "; nothing a VM could connect to"
				}
				return nil
			}
			n, err := c.pickNetwork(want)
			if err != nil {
				return err
			}
			net = n
			if copyNet, err = d.copyNet(c); err != nil {
				return err
			}
			ck.Detail += fmt.Sprintf("; %q found", want)
			if copyNet != nil {
				ck.Detail += fmt.Sprintf("; %q found for the copies", p["copy_network"])
			}
			return nil
		})
	}

	is := compat.Spec{ID: "iso-list", Title: "Image (ISO) list of the datastore", Core: true, Needs: []string{compat.NeedBootImage},
		Blocks: "new VMs cannot be started from the hcimig boot image",
		Fix:    "give this account access to the image library in HCI"}
	switch {
	case c == nil:
		rn.Skip(is, "needs a working sign-in")
	case st == nil:
		rn.Skip(is, "needs a datastore")
	default:
		rn.Run(is, func(ck *compat.Check) error {
			var stores []struct {
				Access looseInt `json:"access"`
				ISOs   []struct {
					Name string `json:"name"`
				} `json:"isos"`
			}
			if err := c.call("GET", pathImages, url.Values{"vm_storeid": {st.ID}}, &stores); err != nil {
				return fmt.Errorf("listing ISO images: %v", err)
			}
			n, usable := 0, 0
			for _, s := range stores {
				n += len(s.ISOs)
				if s.Access == 1 {
					usable += len(s.ISOs)
				}
			}
			ck.Detail = fmt.Sprintf("%d image(s), %d usable by VMs on %s", n, usable, st.Name)
			if iso := p["iso"]; iso != "" {
				if _, err := c.findISO(st.ID, iso, false, 0); err != nil {
					ck.Fix = "remove the image name from the destination so hcimig uploads its own, or upload that file in HCI"
					return fmt.Errorf("the image %q named in the destination: %v", iso, err)
				}
				ck.Detail += fmt.Sprintf("; %q found", iso)
			}
			return nil
		})
	}

	ms := compat.Spec{ID: "mac", Title: "MAC address generation", Core: true, Needs: []string{compat.NeedCreate},
		Blocks: "no VM can be created with a network card",
		Fix:    "give this account the right to create VMs in HCI"}
	if !skip(ms) {
		rn.Run(ms, func(ck *compat.Check) error {
			m, err := c.macs(1)
			if err != nil {
				return err
			}
			ck.Detail = "HCI generated a MAC address (" + strings.ToLower(strings.TrimSpace(m[0])) + ")"
			return nil
		})
	}

	vc := compat.Spec{ID: "vm-config", Title: "Create, read, edit and delete a VM", Core: true, Needs: []string{compat.NeedCreate},
		Blocks: "VMs cannot be created, switched to their own disk at cutover, or removed on this HCI",
		Fix:    "give this account the right to create, edit and delete VMs in HCI (an administrator role)"}
	switch {
	case !o.Deep:
		rn.Skip(vc, "only the deep check creates a test VM (it is off by default)")
	case c == nil:
		rn.Skip(vc, "needs a working sign-in")
	case st == nil:
		rn.Skip(vc, "needs a datastore")
	default:
		deep(rn, d, c, &plan{st: st, net: net, copy: copyNet, iso: "none,media=cdrom"}, vc)
	}
	return rn.Done()
}

// deep creates a small VM the way Create does, reads its configuration,
// applies the edit a cutover makes, starts it for a moment (nothing boots:
// its disk and CD drive are empty), powers it off and deletes it. The
// delete is always attempted, also after a failure; a VM that could not
// be removed is named in the report.
func deep(rn *compat.Runner, d *driver, c *Client, p *plan, s compat.Spec) {
	st, net := p.st, p.net
	b := make([]byte, 4)
	rand.Read(b)
	name := "hcimig-check-" + hex.EncodeToString(b)
	s.Timeout = 25 * time.Minute
	var vm *dest.VM
	rn.Run(s, func(ck *compat.Check) (err error) {
		spec := &dest.VMSpec{Name: name, OS: "linux", CPUs: 1, MemoryMB: 512, DiskMB: []int64{1024}, Firmware: "bios", DiskBus: "virtio"} // VirtIO, as the VMs of a migration are created
		list, err := c.policies(st.ID)
		if p.policy, err = st.policy(list, err, d.p["storage_policy"]); err != nil {
			return err
		}
		if net != nil {
			spec.NICs = []dest.NICSpec{{Model: dest.CopyNICModel, Connect: false}} // as a migration creates its cards
		}
		var steps []string
		defer func() {
			if vm == nil || vm.ID == "" {
				return
			}
			if derr := c.Delete(vm.ID); derr != nil {
				rn.R.Leftover = fmt.Sprintf("%s (id %s)", name, vm.ID)
				ck.Fix = fmt.Sprintf("delete the test VM %s (id %s) in HCI yourself", name, vm.ID)
				err = fmt.Errorf("%s; the test VM %s (id %s) could not be removed: %v", strings.Join(steps, ", "), name, vm.ID, derr)
				return
			}
			steps = append(steps, "deleted")
			if err == nil {
				ck.Detail = fmt.Sprintf("test VM %s: %s", name, strings.Join(steps, ", "))
			} else {
				ck.Detail = fmt.Sprintf("test VM %s: %s (it was removed again)", name, strings.Join(steps, ", "))
			}
		}()
		v, cerr := d.createVM(c, p, spec)
		vm = v
		if cerr != nil {
			return fmt.Errorf("creating: %v", cerr)
		}
		steps = append(steps, fmt.Sprintf("created (id %s, 1 CPU, 512 MB, 1 GiB disk on %s)", vm.ID, st.Name))
		cfg, rerr := c.config(vm.ID)
		if rerr != nil {
			return fmt.Errorf("reading its configuration: %v", rerr)
		}
		if got, _ := cfg["name"].(string); got != "" && got != name {
			return fmt.Errorf("reading its configuration: HCI reports the name %q", got)
		}
		var keys []string
		for k := range cfg {
			if isSlot(k, "ide") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		steps = append(steps, "configuration read ("+strings.Join(keys, ", ")+")")
		// The edits a cutover applies: empty CD drive, disk first, and the
		// VM's real guest type and disk type. The VM was created the way a
		// migration creates it (Linux guest type, VirtIO). First what a
		// Windows system with the VirtIO driver gets (the usual case, and
		// the one an HCI could refuse: it gives a Windows guest type
		// without its tools no VirtIO disk from IDE; from the copy's VirtIO
		// it took it on 6.12), then what a Windows system without the
		// driver gets, then what a Linux system with it gets.
		if eerr := c.edit(vm.ID, map[string]string{"ide2": "none,media=cdrom", "boot": "cd", "bootdisk": "ide0", "use_vblk": "yes", "ostype": ostype("Windows Server 2019")}); eerr != nil {
			// Not a failure of the destination: a cutover then gives the
			// system an IDE disk and says so (BootDisk).
			steps = append(steps, fmt.Sprintf("HCI did not take a VirtIO disk for a Windows guest type (%v): migrated Windows systems will start from IDE disks, slower and with three disks at most, until HCI's tools are installed in them", eerr))
		} else {
			steps = append(steps, "edited as for a Windows system (VirtIO)")
		}
		if eerr := c.edit(vm.ID, map[string]string{"ide2": "none,media=cdrom", "boot": "cd", "bootdisk": "ide0", "use_vblk": "no", "ostype": ostype("Windows Server 2019")}); eerr != nil {
			return fmt.Errorf("editing it (the change a cutover makes for a Windows system: Windows guest type, IDE disk): %v", eerr)
		}
		steps = append(steps, "edited as for a Windows system (IDE)")
		if vm.CopyMAC != "" { // what the switch does with it
			if d.copyCardOut(c, vm, "no", "boot.switch-to-disk"); vm.CopyNote == "" {
				steps = append(steps, "the network card for the copy taken out")
			} else {
				steps = append(steps, "HCI kept the network card for the copy: after a cutover it is disconnected, and has to be removed by hand")
			}
		}
		// The network card of a system without the VirtIO network driver:
		// from the copy's VirtIO to e1000, the VM powered off (BootDisk,
		// nicModels). Not a failure of the destination when refused: the
		// cutover then says what to set by hand.
		if net != nil {
			if cfg, cerr := c.config(vm.ID); cerr == nil {
				if cur, ok := cfg["net0"].(string); ok {
					if eerr := c.edit(vm.ID, map[string]string{"net0": cardModel(cur, dest.FallbackNICModel), "use_vblk": "no"}); eerr != nil {
						steps = append(steps, fmt.Sprintf("HCI did not change the network card from %s to %s (%v): in a migrated system without the VirtIO network driver, set the type of its cards in HCI yourself", cardModelOf(cur), dest.FallbackNICModel, eerr))
					} else {
						steps = append(steps, fmt.Sprintf("network card changed from %s to %s (as for a system without the VirtIO network driver)", cardModelOf(cur), dest.FallbackNICModel))
					}
				}
			}
		}
		if eerr := c.edit(vm.ID, map[string]string{"use_vblk": "yes", "ostype": copyOSType}); eerr != nil {
			return fmt.Errorf("editing it (the change a cutover makes for a Linux system: Linux guest type, VirtIO disk): %v", eerr)
		}
		steps = append(steps, "edited as for a Linux system (VirtIO)")
		if st, serr := c.Status(vm.ID); serr != nil {
			return fmt.Errorf("reading its power state: %v", serr)
		} else {
			steps = append(steps, "state "+st)
		}
		// Started for a moment: only a start shows whether this cluster's
		// hosts run a VM made this way. The CPU model above all: HCI takes
		// any model when the VM is created and refuses it when the VM
		// starts on a host that does not have it (another vendor's CPU, an
		// older generation). Its disk and CD drive are empty: nothing
		// boots. It is powered off again before it is deleted.
		if perr := c.powerTo(vm.ID, "start", "running", 3*time.Minute); refused(perr) {
			ck.Fix = "read HCI's sentence: if it names the CPU, set the CPU model the cluster's own VMs use in this destination's settings (parameter cpu), then run the deep check again"
			return fmt.Errorf("starting it (a new VM made this way would not start either): %v", perr)
		} else if werr := perr; werr != nil {
			ck.Fix = "look at the test VM's task in HCI for why it did not start; if it names the CPU, set the CPU model the cluster's own VMs use in this destination's settings (parameter cpu), then run the deep check again"
			return fmt.Errorf("starting it (a new VM made this way would not start either): %v", werr)
		}
		steps = append(steps, "started (the hosts run a VM made this way)")
		if perr := c.PowerOff(vm.ID, 3*time.Minute); perr != nil {
			return fmt.Errorf("powering it off again: %v", perr)
		}
		steps = append(steps, "powered off")
		return nil
	})
}
