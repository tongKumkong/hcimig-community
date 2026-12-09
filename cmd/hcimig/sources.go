package main

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

// passSource is whatever is being migrated: this machine's own disks, image
// files, or a VMware VM read from outside. The rest of the agent does not
// care which.
type passSource struct {
	name      string
	platform  string // platform.Routes id when it is not this machine's own disks
	inventory func() (*inventory.Machine, error)
	// open prepares one consistent view (snapshot / freeze / shadow copies)
	// and returns a cleanup that must always run. Both record their step
	// (source.open / source.freeze / source.vss / source.snapshot, and
	// source.thaw / source.snapshot-remove for the cleanup) in tl.
	open func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error)
	// final is set while the cutover's final pass opens the source (a
	// reader that keeps something between passes gives it back after it).
	final    bool
	shutdown func() error
	// isOff: the source VM is powered off right now. nil: cannot tell.
	isOff func() (bool, error)
	// start powers the source VM on again: after a cutover that did not
	// happen although the source had been shut down for it. nil: cannot.
	start func() error
	// disconnect takes the source off the network without stopping it and
	// without changing where its network cards are connected; it returns
	// what it did, in words for the log. nil: this computer's own cards
	// (an agent), or a platform where this build cannot.
	disconnect func() (string, error)
	// held: set by open when the source is held by something that can run
	// out by itself (frozen file systems); see source.Session.Held.
	held func() error
	// storesLeft: set by open when stores of shadow copies were not read
	// ("31 file(s), 4.1 GiB"): the adaptation is told, and has Windows
	// remove them at its first start.
	storesLeft string
	// plain: set before open by a pass whose manager asked for the
	// source's software RAID as plain disks (inventory/plain.go); the
	// disks named to open are then disks of the reader's plan.
	plain bool
	// plainIDs: the sets' own ids from the manager, by the migration's
	// names for them (source.Options.PlainIDs).
	plainIDs map[string]string
	// pd: set before open from the manager's word on reading a Nutanix VM
	// through a protection domain (manager.Command.ProtectionDomain:
	// auto | existing | off; "" from a manager that does not say).
	pd string
}

func localSource(so source.Options) *passSource {
	var ps *passSource
	ps = &passSource{
		inventory: func() (*inventory.Machine, error) { return source.Inventory(so) },
		open: func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			o := so
			o.Freeze = so.Freeze || quiesce
			if ps.plain {
				o.Plain, o.PlainPick, o.PlainIDs = true, disks, ps.plainIDs
			} else if len(disks) > 0 {
				o.Disks = disks
			}
			step, closeStep := "source.open", ""
			switch {
			case len(o.Images) > 0:
			case runtime.GOOS == "linux" && o.Freeze:
				step, closeStep = "source.freeze", "source.thaw"
			case runtime.GOOS == "windows" && !o.NoSnapshot:
				step, closeStep = "source.vss", "source.vss"
			}
			sp := tl.Step(step, trace.F{"images": o.Images, "disks": o.Disks, "plain_disks": o.Plain, "plain_pick": o.PlainPick, "exclude": o.Exclude, "freeze": o.Freeze, "freeze_max_min": o.FreezeMaxMinutes, "os": runtime.GOOS})
			o.Logf = sp.Logf
			s, err := source.Open(o)
			if err != nil {
				return nil, nil, nil, sp.End(err)
			}
			var names []string
			for _, d := range s.Machine.Disks {
				names = append(names, fmt.Sprintf("%s(%s,%s)", d.Name, transfer.Human(d.Size), d.Table))
			}
			ps.held = s.Held
			sp.Set("opened", names)
			sp.Set("notes", s.Machine.Notes)
			if len(s.Volumes) > 0 {
				// Per volume: in use, free, and the free bytes not read.
				var notRead, files int64
				for _, v := range s.Volumes {
					notRead += v.NotRead
					files += v.FilesNotRead
				}
				sp.Set("volumes", s.Volumes)
				ps.storesLeft = ""
				if n, b := source.StoresNotRead(s.Volumes); n > 0 {
					ps.storesLeft = fmt.Sprintf("%d file(s), %s", n, transfer.Human(b))
				}
				sp.Set("fs_free_not_read", notRead)
				if files > 0 {
					// Page and hibernation files, not read either (fsfiles.go).
					sp.Set("fs_files_not_read", files)
				}
			}
			sp.End(nil)
			cleanup := func() error {
				if closeStep == "" {
					return s.Close()
				}
				if closeStep == "source.vss" {
					err := s.Close()
					lvl := trace.Info
					if err != nil {
						lvl = trace.Warn
					}
					tl.Event(lvl, "source.vss", "shadow copies released", trace.F{"error": trace.ErrString(err)})
					return err
				}
				cs := tl.Step(closeStep, nil)
				return cs.End(s.Close())
			}
			return s.Machine, s.Disks, cleanup, nil
		},
	}
	return ps
}

func env2(a, b string) string {
	if v := os.Getenv(a); v != "" {
		return v
	}
	return os.Getenv(b)
}

func vsphereConnect(a *agentFlags) *vmware.Client {
	user, pass := env2("HCIMIG_VSPHERE_USER", "VSPHERE_USER"), env2("HCIMIG_VSPHERE_PASS", "VSPHERE_PASS")
	if a.vsCredStdin {
		rd := bufio.NewReader(os.Stdin)
		u, _ := rd.ReadString('\n')
		p, _ := rd.ReadString('\n')
		user, pass = strings.TrimRight(u, "\r\n"), strings.TrimRight(p, "\r\n")
	}
	if user == "" || pass == "" {
		fatal("vSphere login: set VSPHERE_USER and VSPHERE_PASS in the environment, or use --vsphere-cred-stdin (never the command line)")
	}
	trace.Secret(pass)
	c, err := vmware.Connect(vmware.Config{URL: a.vsphere, User: user, Password: pass, Thumbprint: a.vsThumb, Logf: logf, Trace: tl()})
	if err != nil {
		fatal("vSphere %s: %v", a.vsphere, err)
	}
	return c
}

func findVM(c *vmware.Client, ref string) vmware.VMSummary {
	vms, err := c.ListVMs()
	if err != nil {
		fatal("listing VMs: %v", err)
	}
	var hit []vmware.VMSummary
	for _, v := range vms {
		if v.Ref == ref || strings.EqualFold(v.Name, ref) {
			hit = append(hit, v)
		}
	}
	if len(hit) != 1 {
		fatal("VM %q: %d matches on this server (use --list-vms to see names and ids)", ref, len(hit))
	}
	if hit[0].Template {
		fatal("%q is a template, not a VM", ref)
	}
	return hit[0]
}

func listVMs(a *agentFlags) {
	c := vsphereConnect(a)
	defer c.Close()
	vms, err := c.ListVMs()
	if err != nil {
		fatal("%v", err)
	}
	sort.Slice(vms, func(i, j int) bool { return strings.ToLower(vms[i].Name) < strings.ToLower(vms[j].Name) })
	fmt.Printf("%-10s %-36s %-11s %4s %7s %9s %-5s %-4s %s\n", "ID", "NAME", "POWER", "CPU", "MEM MB", "DISKS", "SNAP", "CBT", "GUEST")
	for _, v := range vms {
		if v.Template {
			continue
		}
		yn := func(b bool) string {
			if b {
				return "yes"
			}
			return "-"
		}
		fmt.Printf("%-10s %-36.36s %-11s %4d %7d %9s %-5s %-4s %s\n", v.Ref, v.Name, v.PowerState, v.CPUs, v.MemoryMB,
			transfer.Human(v.DiskBytes), yn(v.HasSnapshots), yn(v.ChangeTracking), v.GuestFullName)
	}
}

// vsphereSource reads a VM from outside: nothing is installed in the guest.
// A running VM is read from a temporary snapshot that is always removed.
func vsphereSource(a *agentFlags) *passSource {
	c := vsphereConnect(a)
	// "--vm NAME?power=on" starts the VM first (to rehearse a live copy on a
	// spare VM); "?power=off" turns it off again and exits.
	ref, power := a.vm, ""
	if i := strings.Index(ref, "?power="); i >= 0 {
		ref, power = ref[:i], ref[i+7:]
	}
	vm := findVM(c, ref)
	switch power {
	case "on":
		logf("powering on %q", vm.Name)
		if err := c.PowerOn(vm.Ref, 5*time.Minute); err != nil {
			fatal("%v", err)
		}
		vm.PowerState = "poweredOn"
	case "off":
		logf("powering off %q", vm.Name)
		if err := c.PowerOff(vm.Ref, 5*time.Minute); err != nil {
			fatal("%v", err)
		}
		c.Close()
		os.Exit(0)
	}
	logf("vSphere %s (%s): VM %q is %s", a.vsphere, c.About().FullName, vm.Name, vm.PowerState)
	return &passSource{
		name:      vm.Name,
		inventory: func() (*inventory.Machine, error) { return c.Inventory(vm.Ref) },
		open: func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			// A reader lives for days: the VM may have been started or stopped
			// since it was found (the lab's trail said poweredOff for a VM
			// that was running, 2026-12-03).
			if st, err := c.PowerState(vm.Ref); err == nil {
				vm.PowerState = st
			}
			sp := tl.Step("source.snapshot", trace.F{"vm": vm.Name, "vm_ref": vm.Ref, "power": vm.PowerState, "quiesce": quiesce || a.freeze,
				"cbt": vm.ChangeTracking, "server": c.About().FullName})
			owner, ownerName, adopt := getReaderOwner()
			s, err := c.Open(vm.Ref, vmware.Options{Quiesce: quiesce || a.freeze, EnableCBT: a.vsEnableCBT, IgnoreCBT: a.vsNoCBT || atomic.LoadInt32(&allocDistrust) == 1, SkipUnused: a.vsSkipUnused, Logf: sp.Logf,
				Owner: owner, OwnerName: ownerName, Adopt: adopt})
			if err != nil {
				return nil, nil, nil, sp.End(err)
			}
			for _, n := range s.Machine.Notes {
				sp.Infof("note: %s", n)
			}
			sp.Set("snapshot", s.SnapshotName())
			sp.Set("notes", s.Machine.Notes)
			if s.SnapshotName() == "" {
				sp.Skip("VM is powered off: disks read directly without a snapshot")
			} else {
				sp.End(nil)
			}
			cleanup := func() error {
				if s.SnapshotName() == "" {
					return s.Close()
				}
				rs := tl.Step("source.snapshot-remove", trace.F{"snapshot": s.SnapshotName()})
				return rs.End(s.Close())
			}
			return s.Machine, s.Disks, cleanup, nil
		},
		shutdown: func() error {
			logf("shutting down source VM %q", vm.Name)
			if err := c.ShutdownGuest(vm.Ref, 10*time.Minute); err != nil {
				logf("guest shutdown failed (%v); powering off", err)
				return c.PowerOff(vm.Ref, 5*time.Minute)
			}
			return nil
		},
		isOff: func() (bool, error) {
			st, err := c.PowerState(vm.Ref)
			return st == "poweredOff", err
		},
		start: func() error {
			logf("starting source VM %q again", vm.Name)
			return c.PowerOn(vm.Ref, 5*time.Minute)
		},
		// "Connected" and "Connect at power on" are switched off on every
		// network card; each card stays on its port group.
		disconnect: func() (string, error) {
			logf("disconnecting the network cards of source VM %q (each stays on its port group)", vm.Name)
			cards, err := c.SetNICsConnected(vm.Ref, false, 5*time.Minute)
			if err != nil {
				return "", err
			}
			if len(cards) == 0 {
				return "no network card was connected", nil
			}
			return "disconnected, each still on its network: " + strings.Join(cards, "; ") + ". To go back: tick Connected and Connect at power on again in the VM's settings", nil
		},
	}
}

// storesOption tells the adaptation that the copy left stores of shadow
// copies unread, and how many (finalize.sh, win_dead_stores).
const storesOption = "shadow_stores_not_read"
