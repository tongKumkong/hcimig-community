package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/nutanix"
	"hcimig/internal/scp"
	"hcimig/internal/source"
	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

// passSource is whatever is being migrated: this machine's own disks, image
// files, or a VMware VM read from outside. The rest of the agent does not
// care which.
// notePower keeps the source VM's power as an open found it.
func (ps *passSource) notePower(off bool) {
	v := int64(1)
	if off {
		v = 2
	}
	ps.powerAt.Store(time.Now().UnixNano())
	ps.power.Store(v)
}

// powerReport fills the report's word on the source VM's power, when an
// open found it.
func (ps *passSource) powerReport(r *manager.Report) {
	switch ps.power.Load() {
	case 1:
		r.SourcePower = "on"
	case 2:
		r.SourcePower = "off"
	default:
		return
	}
	r.SourcePowerAt = time.Unix(0, ps.powerAt.Load()).UTC()
}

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
	final bool
	// copied is set when this pass's data reached the new VM (every disk
	// stored, or the pass ended well); a reader that keeps a point to read
	// the next pass from keeps only such a pass's (Hyper-V, H4).
	copied atomic.Bool
	// stoppedPart is set when this pass ended part way by the manager's
	// pause or a person's stop (not a failure, not a source released while
	// it still read), after it had compared whole blocks: how it ended and
	// how far it got. A reader that can keep a point for the next copy to
	// go on from keeps it then (Hyper-V); nil otherwise.
	stoppedPart atomic.Pointer[stoppedPart]
	// power: the source VM's power as the last open found it (0: not
	// known, 1: on, 2: off) and when (unix ns): sent with the copy's report
	// (manager.Report.SourcePower), so the manager knows a source that is
	// off without a listing of its platform.
	power, powerAt atomic.Int64
	shutdown       func() error
	// isOff: the source VM is powered off right now. nil: cannot tell.
	isOff func() (bool, error)
	// look: what the platform says of the source VM right now (power
	// state, when it was started, which cards are connected), for the
	// manager's question before a cutover that waited with its source off
	// goes on (manager/srclook.go). nil: cannot.
	look func() (*manager.SourceLook, error)
	// start powers the source VM on again: after a cutover that did not
	// happen although the source had been shut down for it. nil: cannot.
	start func() error
	// disconnect takes the source off the network without stopping it and
	// without changing where its network cards are connected; it returns
	// what it did, in words for the log. nil: this computer's own cards
	// (an agent), or a platform where this build cannot. cards are the
	// cards it changed, with what reconnect needs to put each back.
	disconnect func() (did string, cards []manager.NetCard, err error)
	// reconnect connects exactly those cards again as they were: after a
	// cutover that did not happen although the source had been taken off
	// the network for it. nil: cannot.
	reconnect func(cards []manager.NetCard) (string, error)
	// held: set by open when the source is held by something that can run
	// out by itself (frozen file systems); see source.Session.Held.
	held func() error
	// pauses: opening it with this quiesce pauses the machine's writes (a
	// Linux machine read by its own agent, its file systems frozen): the
	// copy connects to the new VM first (connectfirst.go). nil: never.
	pauses func(quiesce bool) bool
	// storesLeft: set by open when stores of shadow copies were not read
	// ("31 file(s), 4.1 GiB"): the adaptation is told, and has Windows
	// remove them at its first start.
	storesLeft string
	// shadow: set by open on a Windows machine read by its own agent: how
	// its volumes were held for this pass (source.ShadowNote). nil elsewhere.
	shadow *source.ShadowNote
	// noShadowSet: set before open from the manager's order
	// (manager.Command.NoShadowSet).
	noShadowSet bool
	// resetTracking: set before open from the manager's order
	// (manager.Command.ResetTracking); trackingReset: what open made of it
	// (transfer.SendResult.TrackingReset).
	resetTracking bool
	trackingReset string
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
	// The free space kept on the platform's storage while a snapshot or
	// checkpoint of the source is held (space.go). spaceCfg: the floor,
	// set before open (the manager's order, or this reader's own).
	// space: set by open when it left something growing there: reads the
	// stores it grows on (nil stores: nothing is held any more).
	// spaceBefore: what open's own look found; spaceWord: "snapshot" or
	// "checkpoint".
	spaceCfg    spaceguard.Config
	space       func() ([]spaceguard.Store, error)
	spaceBefore []spaceguard.Store
	spaceWord   string
	// spaceCheck: the same look without opening anything, for a final
	// copy that would first take the source off the network: a source
	// that will be refused is not touched for it. nil: no such look.
	spaceCheck func() error
	// checkFirst: a reader through the platform, whose inventory is the
	// VM's description: the disk set is checked against it before a
	// snapshot or checkpoint is asked for (diskSetFirst).
	checkFirst bool
	// encSeen: what the last copy found encrypted on each disk it opened
	// (inventory.Disk.Encrypted, by the disk's name), for a reader through
	// the platform (checkFirst): its look at the VM reads the VM's
	// description and never opens a disk, so only a copy can tell. It is
	// put into every inventory taken from then on (withSeen) and so reaches
	// the manager as an agent's own inventory does (invwatch.go); encNews:
	// the last copy found something the inventory did not say yet.
	encMu   sync.Mutex
	encSeen map[string]string
	encNews atomic.Bool
}

// sawDisks keeps what the copy that opened m found encrypted on its disks.
func (ps *passSource) sawDisks(m *inventory.Machine) {
	if ps == nil || !ps.checkFirst || m == nil {
		return
	}
	ps.encMu.Lock()
	defer ps.encMu.Unlock()
	if ps.encSeen == nil {
		ps.encSeen = map[string]string{}
	}
	for _, d := range m.Disks {
		if was, ok := ps.encSeen[d.Name]; !ok || was != d.Encrypted {
			ps.encSeen[d.Name] = d.Encrypted
			if d.Encrypted != "" || ok {
				ps.encNews.Store(true)
			}
		}
	}
}

// encFound: what the copies found encrypted, by disk name (only the
// disks found encrypted); nil when nothing.
func (ps *passSource) encFound() map[string]string {
	if ps == nil {
		return nil
	}
	ps.encMu.Lock()
	defer ps.encMu.Unlock()
	var out map[string]string
	for k, v := range ps.encSeen {
		if v != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// withSeen puts what the copies found encrypted into m, a look at the VM
// that did not open its disks. m is returned.
func (ps *passSource) withSeen(m *inventory.Machine) *inventory.Machine {
	if ps == nil || m == nil {
		return m
	}
	ps.encMu.Lock()
	defer ps.encMu.Unlock()
	for i := range m.Disks {
		if e, ok := ps.encSeen[m.Disks[i].Name]; ok && m.Disks[i].Encrypted == "" {
			m.Disks[i].Encrypted = e
		}
	}
	return m
}

func localSource(so source.Options) *passSource {
	var ps *passSource
	ps = &passSource{
		inventory: func() (*inventory.Machine, error) { return source.Inventory(so) },
		open: func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			o := so
			o.Freeze = so.Freeze || quiesce
			o.NoShadowSet = so.NoShadowSet || ps.noShadowSet
			ps.shadow = nil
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
			ps.shadow = s.Shadow
			if s.Shadow != nil {
				sp.Set("shadow", s.Shadow)
			}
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
		pauses: func(quiesce bool) bool {
			return runtime.GOOS == "linux" && len(so.Images) == 0 && (so.Freeze || quiesce)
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
		fatal("%svSphere %s: %v", refusedMark(err), a.vsphere, err)
	}
	return c
}

// refusedMark is put before a reader's last words when its platform refused
// the user name and password themselves (wrong, changed, locked, disabled,
// expired): "SIGN-IN REFUSED: ". A collector that reads it stops trying that
// sign-in for a while instead of starting the reader again and again, which
// is what locks an account out (collector.RefusedMark). Only the platform's
// own, unmistakable answer counts, as for the manager's own sign-ins: a
// server that does not answer, a certificate or a missing right never does.
func refusedMark(err error) string {
	if err == nil {
		return ""
	}
	var s *scp.SignInRefused
	if vmware.IsFault(err, "InvalidLogin") || nutanix.IsStatus(err, 401) || errors.As(err, &s) {
		return collector.RefusedMark + ": "
	}
	return ""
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
	var ps *passSource
	ps = &passSource{
		checkFirst: true,
		name:       vm.Name,
		spaceCfg:   a.spaceDefault(),
		inventory: func() (*inventory.Machine, error) {
			// A datastore of the VM that is under the floor is a note of
			// the inventory: said when the machine is added.
			cfg := ps.spaceCfg
			c.SetSpace(&cfg)
			return c.Inventory(vm.Ref)
		},
		spaceCheck: func() error { return c.CheckSpace(vm.Ref, ps.spaceCfg, true) },
		open: func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			ps.space, ps.spaceBefore, ps.spaceWord = nil, nil, "snapshot"
			// A reader lives for days: the VM may have been started or stopped
			// since it was found (the lab's trail said poweredOff for a VM
			// that was running, 2026-12-03).
			if st, err := c.PowerState(vm.Ref); err == nil {
				vm.PowerState = st
				ps.notePower(strings.EqualFold(st, "poweredOff"))
			}
			sp := tl.Step("source.snapshot", trace.F{"vm": vm.Name, "vm_ref": vm.Ref, "power": vm.PowerState, "quiesce": quiesce || a.freeze,
				"cbt": vm.ChangeTracking, "server": c.About().FullName})
			owner, ownerName, adopt := getReaderOwner()
			cfg := ps.spaceCfg
			s, err := c.Open(vm.Ref, vmware.Options{Quiesce: quiesce || a.freeze, EnableCBT: a.vsEnableCBT, IgnoreCBT: a.vsNoCBT || atomic.LoadInt32(&allocDistrust) == 1, SkipUnused: a.vsSkipUnused, Logf: sp.Logf, ResetCBT: ps.resetTracking && !a.vsNoCBT,
				Owner: owner, OwnerName: ownerName, Adopt: adopt, Space: &cfg, Final: ps.final})
			if low := asSpaceLow(err); low != nil {
				// Not a failed snapshot: none was asked for. The step that
				// failed is the look at the datastore, with its numbers.
				sp.Skip("no snapshot was taken: a datastore of the VM is short of free space")
				return nil, nil, nil, tl.Step("source.space", spaceFields(low)).End(err)
			}
			if err != nil {
				return nil, nil, nil, sp.End(err)
			}
			ps.trackingReset = s.TrackingReset()
			if before := s.SpaceBefore(); len(before) > 0 && s.SnapshotName() != "" {
				ps.space, ps.spaceBefore = s.Space, before
				var free []string
				for _, st := range before {
					free = append(free, fmt.Sprintf("%s: %s free of %s (floor %s)", st.Name, transfer.Human(st.Free), transfer.Human(st.Capacity), transfer.Human(cfg.Floor(st.Capacity))))
				}
				sp.Set("datastores", free)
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
			// A job may copy only some of the VM's disks ("Disks to copy").
			// The other readers applied the choice; this one sent every
			// disk, and the new VM, made for the chosen ones, refused each
			// copy with a reason that pointed at a grown or added disk.
			m, sd, perr := pickForJob(s.Machine, s.Disks, disks, cleanup)
			if perr != nil {
				return nil, nil, nil, perr
			}
			return m, sd, cleanup, nil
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
		look: func() (*manager.SourceLook, error) {
			l, err := c.Look(vm.Ref)
			if err != nil {
				return nil, err
			}
			return &manager.SourceLook{On: l.State != "poweredOff", State: l.State, Since: l.Boot, Cards: true, CardsOn: l.CardsOn}, nil
		},
		start: func() error {
			logf("starting source VM %q again", vm.Name)
			return c.PowerOn(vm.Ref, 5*time.Minute)
		},
		// "Connected" and "Connect at power on" are switched off on every
		// network card; each card stays on its port group.
		disconnect: func() (string, []manager.NetCard, error) {
			logf("disconnecting the network cards of source VM %q (each stays on its port group)", vm.Name)
			was, err := c.DisconnectNICs(vm.Ref, 5*time.Minute)
			if err != nil {
				return "", nil, err
			}
			if len(was) == 0 {
				return "no network card was connected", nil, nil
			}
			var labels []string
			var cards []manager.NetCard
			for _, w := range was {
				labels = append(labels, w.Label)
				cards = append(cards, manager.NetCard{ID: w.Key, Name: w.Label, Was: fmt.Sprintf("start=%v conn=%v", w.Start, w.Conn)})
			}
			return "disconnected, each still on its network: " + strings.Join(labels, "; ") + ". To go back: tick Connected and Connect at power on again in the VM's settings", cards, nil
		},
		reconnect: func(cards []manager.NetCard) (string, error) {
			logf("connecting the network cards of source VM %q again", vm.Name)
			var was []vmware.NICState
			for _, k := range cards {
				was = append(was, vmware.NICState{Key: k.ID, Label: k.Name, Start: !strings.Contains(k.Was, "start=false"), Conn: !strings.Contains(k.Was, "conn=false")})
			}
			done, err := c.RestoreNICs(vm.Ref, was, 5*time.Minute)
			if err != nil {
				return "", err
			}
			if len(done) == 0 {
				return "every card hcimig had disconnected is connected already", nil
			}
			return "connected again as before: " + strings.Join(done, "; "), nil
		},
	}
	return ps
}

// storesOption tells the adaptation that the copy left stores of shadow
// copies unread, and how many (finalize.sh, win_dead_stores).
const storesOption = "shadow_stores_not_read"
