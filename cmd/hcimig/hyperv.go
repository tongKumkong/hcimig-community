package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/compat"
	"hcimig/internal/hyperv"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/platform"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

// announceOnce prints the support level of an untested route once.
var announceOnce sync.Once

// announceOut is where announceSupport prints (a test reads it).
var announceOut io.Writer = os.Stderr

// announceSupport prints platform.UntestedNote once for an untested source
// (and records it). Each pass also records it in the job's trail.
func announceSupport(id string) {
	if !platform.IsUntested(id) {
		return
	}
	announceOnce.Do(func() {
		fmt.Fprintf(announceOut, "%s   %s\n", time.Now().Format("15:04:05"), platform.UntestedNote)
		tl().Log(trace.Event{Level: trace.Info, Step: "platform", Msg: platform.UntestedNote, F: trace.F{"platform": id, "support": platform.Untested}})
	})
}

// hypervHostStarts: what the Hyper-V host agent says of its route when it
// starts or is installed: the untested note only while the route is marked
// untested (the lab, at a host install on a build where it is tested: the
// sentence was printed all the same).
func hypervHostStarts() { announceSupport("hyperv") }

// supportEvent records the support level in the trail of a pass.
func supportEvent(lt *trace.Logger, id string) {
	if platform.IsUntested(id) {
		lt.Log(trace.Event{Level: trace.Info, Step: "platform", Msg: platform.UntestedNote, F: trace.F{"platform": id, "support": platform.Untested}})
	}
}

// stopOnStdin stops the process cleanly when its supervisor writes "stop"
// or closes standard input (the supervisor ended): the checkpoint is removed
// first, as on Ctrl-C.
func stopOnStdin() {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "stop" {
			break
		}
	}
	logf("stop requested by the supervisor")
	requestStop()
}

// hypervClient talks to the Hyper-V of this host. HCIMIG_HYPERV_REPLAY (not
// documented: rehearsals only) answers from a JSON file instead of PowerShell.
func hypervClient() *hyperv.Client {
	var r hyperv.Runner = hyperv.PowerShell{}
	ledger := hypervLedgerDir()
	if f := os.Getenv("HCIMIG_HYPERV_REPLAY"); f != "" {
		rr, err := hyperv.ReplayRunner(f)
		if err != nil {
			fatal("%v", err)
		}
		logf("REHEARSAL: Hyper-V answers come from %s, not from PowerShell", f)
		r, ledger = rr, ""
	}
	return hyperv.New(hyperv.Config{Runner: r, Trace: tl(), LedgerDir: ledger})
}

// hypervLedgerDir is where this host keeps its record of the reference
// points hcimig made (resilient change tracking): beside the log spools,
// never on the VMs' storage. Shared by the host agent and its readers.
// It is in the cache folder of the account they run as: the system
// account's for the host service (hosttask.go).
func hypervLedgerDir() string { return hypervLedgerDirIn(userCacheBase()) }

func hypervLedgerDirIn(base string) string { return filepath.Join(base, "hcimig", "hyperv-refpoints") }

// hypervClientIn talks to the Hyper-V of this host with the record of
// reference points in dir (a removal by hand: the service's record).
func hypervClientIn(dir string) *hyperv.Client {
	return hyperv.New(hyperv.Config{Runner: hyperv.PowerShell{}, Trace: tl(), LedgerDir: dir})
}

// refPointDrops gives back, in the background, the reference points of VMs
// whose readers were detached; one loop at a time.
var refPointDrops sync.Mutex

func dropRefPoints(c *hyperv.Client) {
	if !refPointDrops.TryLock() {
		return
	}
	go func() {
		defer refPointDrops.Unlock()
		// A detached reader may still be closing its pass (a merge): try
		// for up to an hour.
		for i := 0; i < 120; i++ {
			if c.DropPending(context.Background(), time.Hour) == 0 && i > 0 {
				return
			}
			time.Sleep(30 * time.Second)
		}
	}()
}

func hypervListVMs() {
	c := hypervClient()
	h, vms, err := c.ListVMs(context.Background())
	if err != nil {
		fatal("%v", err)
	}
	fmt.Printf("Hyper-V host %s (%s)\n", h.Name, h.OS)
	fmt.Printf("%-36s %-32s %-8s %3s %4s %7s %9s %-32s %s\n", "ID", "NAME", "STATE", "GEN", "CPU", "MEM MB", "DISKS", "SYSTEM", "NOTES")
	for _, v := range vms {
		fmt.Printf("%-36s %-32.32s %-8s %3d %4d %7d %9s %-32.32s %s\n", v.ID, v.Name, v.State, v.Generation, v.CPUs, v.MemoryMB, transfer.Human(v.DiskBytes), orDash(v.System, ""), strings.Join(v.Notes, "; "))
	}
}

// hypervSource reads a VM of this Hyper-V host: a running VM from a
// checkpoint that is removed after each pass, a VM that is off directly.
func hypervSource(a *agentFlags) *passSource {
	ps := hypervSourceWith(hypervClient(), a.vm)
	ps.spaceCfg = a.spaceDefault()
	return ps
}

func hypervSourceWith(c *hyperv.Client, ref string) *passSource {
	ctx := context.Background()
	vm, err := c.Find(ctx, ref)
	if err != nil {
		fatal("%s%v", endMark(err), err)
	}
	logf("Hyper-V: VM %q (%s) is %s, generation %d", vm.Name, vm.ID, vm.State, vm.Generation)
	var ps *passSource
	job := "" // the job of the last open: its reference points are asked for
	// Its automatic start action (hyperv.AutoStart).
	autoOff := func(auto hyperv.AutoStart) {
		switch {
		case auto.Changed:
			tl().Event(trace.Info, "power.source-off", fmt.Sprintf("VM %q was set to start with its host also when it was off (\"always start\"): this is \"nothing\" now, so that it does not come back beside the new VM. It is written in the VM's notes in Hyper-V, and set back when hcimig starts the VM again", vm.Name), trace.F{"vm": vm.Name, "automatic_start": "nothing", "was": "always start"})
		case auto.Err != "":
			tl().Event(trace.Warn, "power.source-off", fmt.Sprintf("VM %q starts with its host also when it was off (\"always start\"), and hcimig could not change that (%s): set its automatic start action to \"nothing\" in Hyper-V, or it comes back beside the new VM when the host restarts", vm.Name, auto.Err), trace.F{"vm": vm.Name, "starts_with_host": nodeName("")})
		}
	}
	autoBack := func(auto hyperv.AutoStart) {
		switch {
		case auto.Err != "":
			tl().Event(trace.Warn, "power.source-on", fmt.Sprintf("the automatic start of VM %q could not be set back to \"always start\" (%s): the VM's notes in Hyper-V say what it was", vm.Name, auto.Err), trace.F{"vm": vm.Name})
		case auto.Changed:
			tl().Event(trace.Info, "power.source-on", fmt.Sprintf("the automatic start of VM %q is \"always start\" again", vm.Name), trace.F{"vm": vm.Name, "automatic_start": "always start"})
		}
	}
	ps = &passSource{
		checkFirst: true,
		name:       vm.Name,
		platform:   "hyperv",
		recordKept: func(token string) bool { return c.RecordKept(job, token) },
		inventory: func() (*inventory.Machine, error) {
			cfg := ps.spaceCfg
			c.SetSpace(&cfg)
			return c.Inventory(ctx, vm.ID)
		},
		// The free space of the volumes of the VM's disks, before anything
		// is done to the source for a final copy (space.go).
		spaceCheck: func() error { return c.CheckSpace(ctx, vm.ID, ps.spaceCfg, true) },
		refuses:    func(finalAsk) error { return c.WouldRefuse(ctx, vm.ID, vm.Name) },
		open: func(lt *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			supportEvent(lt, "hyperv")
			job = lt.Job()
			ps.space, ps.spaceBefore, ps.spaceWord = nil, nil, "checkpoint"
			sp := lt.Step("source.snapshot", trace.F{"vm": vm.Name, "vm_id": vm.ID, "generation": vm.Generation})
			cfg := ps.spaceCfg
			s, err := c.Open(ctx, vm.ID, hyperv.Options{Job: lt.Job(), Trace: lt, Space: &cfg, Final: ps.final, Stopped: ps.stopped,
				Waits: func(what string) { ps.opening.Store(what) }})
			if low := asSpaceLow(err); low != nil {
				sp.Skip("no checkpoint was taken: a volume of the VM's disks is short of free space")
				return nil, nil, nil, lt.Step("source.space", spaceFields(low)).End(err)
			}
			if err != nil && ps.stopped != nil && ps.stopped() {
				// A person stopped the copy while its opening waited, for a
				// merge for example: that is no failure.
				sp.Skip(strings.TrimPrefix(err.Error(), "hyperv: "))
				return nil, nil, nil, err
			}
			if err != nil {
				return nil, nil, nil, sp.End(err)
			}
			sp.Set("vm_runs", s.Running)
			ps.wasOff = !s.Running
			ps.notePower(ps.wasOff)
			if before := s.SpaceBefore(); len(before) > 0 {
				ps.space, ps.spaceBefore = s.Space, before
				var free []string
				for _, st := range before {
					free = append(free, fmt.Sprintf("%s: %s free of %s (floor %s)", st.Name, transfer.Human(st.Free), transfer.Human(st.Capacity), transfer.Human(cfg.Floor(st.Capacity))))
				}
				sp.Set("volumes", free)
			}
			for _, n := range s.Notes {
				sp.Infof("note: %s", n)
			}
			sp.Set("checkpoint", s.CheckpointName)
			sp.Set("checkpoint_id", s.CheckpointID)
			sp.Set("type", s.CheckpointType)
			sp.Set("notes", s.Machine.Notes)
			var files []string
			for _, d := range s.Disks {
				files = append(files, d.(*hyperv.Disk).File())
			}
			sp.Set("files", files)
			if s.CrashConsistent {
				sp.Set("consistency", "crash")
			} else if s.Consistency != "" {
				// Said for the good case too: a record that names only
				// the crash case leaves the other to be guessed.
				sp.Set("consistency", s.Consistency)
			}
			if !s.Running && s.CheckpointID == "" {
				sp.Skip("the VM does not run: disks read directly without a checkpoint")
			} else if !s.Running {
				sp.EndMsg(nil, fmt.Sprintf("the VM does not run; checkpoint %q taken so that the next copy can read only what was written", s.CheckpointName))
			} else {
				sp.EndMsg(nil, fmt.Sprintf("checkpoint %q taken; reading the disks as they were at that moment", s.CheckpointName))
			}
			m, sd, perr := pickForJob(s.Machine, s.Disks, disks, func() error { s.NothingCopied(); return s.Close() })
			if perr != nil {
				return nil, nil, nil, perr
			}
			looked := ps.looked
			cleanup := func() error {
				if !ps.copied.Load() {
					// Refused, or the VM could not be read: the last good
					// copy's reference point stays the one to read from.
					// Paused, stopped or broken off part way: the checkpoint
					// is kept besides, marked unfinished, for the next copy
					// to go on from (partEnd).
					if sp := ps.stoppedPart.Load(); sp != nil {
						s.KeepUnfinished(sp.how, sp.reach)
					} else {
						s.NothingCopied()
					}
				}
				if s.CheckpointName == "" {
					return s.Close() // checks that the VM stayed off
				}
				rs := lt.Step("source.snapshot-remove", trace.F{"checkpoint": s.CheckpointName, "checkpoint_id": s.CheckpointID})
				looked.tell(s.Sound(), []inventory.Left{{Kind: "checkpoint", Name: s.CheckpointName, ID: s.CheckpointID}})
				return rs.End(s.Close())
			}
			return m, sd, cleanup, nil
		},
		// Hyper-V asks the guest and never cuts its power by itself.
		shutdown: func(still stillFunc) (string, error) {
			logf("shutting down source VM %q through Hyper-V", vm.Name)
			auto, err := c.Shutdown(ctx, vm.ID)
			if off, why := askedLate(err, still); off {
				auto, err = c.StaysOff(ctx, vm.ID)
			} else {
				err = why
			}
			autoOff(auto)
			return "", err
		},
		load: func() (platform.Load, error) { return c.Load(ctx, vm.ID) },
		cut:  func() (bool, error) { return c.CutPower(ctx, vm.ID) },
		tidy: func(sp *trace.Span, left []inventory.Left) ([]inventory.Left, error) {
			return c.RemoveLeft(ctx, tl(), vm.ID, left)
		},
		isOff: func() (bool, error) { return c.IsOff(ctx, vm.ID) },
		look: func() (*manager.SourceLook, error) {
			l, err := c.LookAt(ctx, vm.ID)
			if err != nil {
				return nil, err
			}
			return &manager.SourceLook{On: !strings.EqualFold(l.State, "Off"), State: l.State, Since: l.Since, Cards: true, CardsOn: l.CardsOn}, nil
		},
		start: func() error {
			logf("starting source VM %q again through Hyper-V", vm.Name)
			auto, err := c.Start(ctx, vm.ID)
			autoBack(auto)
			return err
		},
		staysOff: func() {
			auto, err := c.StaysOff(ctx, vm.ID)
			if err != nil {
				tl().Event(trace.Info, "power.source-off", fmt.Sprintf("Hyper-V does not say whether VM %q starts with its host also when it was off (%v): look at its automatic start action, or it can come back beside the new VM when the host restarts", vm.Name, err), trace.F{"vm": vm.Name})
			}
			autoOff(auto)
		},
		worksAgain: func() {
			auto, err := c.WorksAgain(ctx, vm.ID)
			if err != nil {
				tl().Event(trace.Info, "power.source-on", fmt.Sprintf("Hyper-V does not say whether the automatic start of VM %q was changed for the cutover (%v): if it was, the VM's notes in Hyper-V say so", vm.Name, err), trace.F{"vm": vm.Name})
			}
			autoBack(auto)
		},
		// Hyper-V has no "connected" setting: an adapter is taken off its
		// virtual switch. Which switch that was is written into the VM's
		// notes and into the record.
		disconnect: func() (string, []manager.NetCard, error) {
			logf("disconnecting the network adapters of source VM %q through Hyper-V", vm.Name)
			was, noted, err := c.DisconnectNICs(ctx, vm.ID)
			var parts []string
			var cards []manager.NetCard
			for _, w := range was {
				parts = append(parts, w.String())
				cards = append(cards, manager.NetCard{ID: w.ID, Name: w.Name, Net: w.Switch})
			}
			if err != nil {
				return "", cards, err
			}
			if len(was) == 0 {
				return "no network adapter was connected", nil, nil
			}
			did := "disconnected: " + strings.Join(parts, "; ") + ". To go back, connect each to the same virtual switch (if the guest still shows the adapter as disconnected after that, disconnect and connect it once more: seen after the checkpoint of the final copy)"
			if noted {
				did += " (this is also written in the VM's notes in Hyper-V)"
			} else {
				did += ". The VM's notes in Hyper-V could not be written: keep this line"
			}
			return did, cards, nil
		},
		reconnect: func(cards []manager.NetCard) (string, error) {
			logf("connecting the network adapters of source VM %q again through Hyper-V", vm.Name)
			var was []hyperv.WasConnected
			for _, k := range cards {
				was = append(was, hyperv.WasConnected{ID: k.ID, Name: k.Name, Switch: k.Net})
			}
			done, err := c.ReconnectNICs(ctx, vm.ID, was)
			did := "every adapter hcimig had disconnected is on a virtual switch already"
			if len(done) > 0 {
				// Hyper-V cannot tell the host whether the guest's link is up, and a
				// first connect did not always reach it on the lab (scriptReconnect).
				did = "connected again: " + strings.Join(done, "; ") + " (each connected, disconnected and connected once more, because a first connect after the final copy's checkpoint does not always reach the guest: look inside the guest that its adapter is up; if it is not, disconnect and connect it once more in Hyper-V)"
			}
			return did, err
		},
	}
	return ps
}

// lostRecords takes out of a good copy's record (transfer.PassMemo) the disks
// whose platform cannot be asked what is written after it: whoever reads a
// name there, the manager that promises a short cutover as well as the next
// copy, takes it for one that can. Known only once the source is released
// (Hyper-V: its checkpoint has become a reference point, or has not). The
// record this process keeps for the next copy changes with the report's.
func lostRecords(lt *trace.Logger, job string, res *transfer.SendResult, kept func(token string) bool) {
	if kept == nil || res == nil || res.Memo == nil {
		return
	}
	m := *res.Memo
	m.Changes = append([]string(nil), m.Changes...)
	lost := 0
	for i, t := range m.Changes {
		if t != "" && !kept(t) {
			m.Changes[i] = ""
			lost++
		}
	}
	if lost == 0 {
		return
	}
	res.Memo = &m
	if _, ok := passMemos.Load(job); ok {
		passMemos.Store(job, &m)
	}
	lt.Event(trace.Info, "source.refpoint", fmt.Sprintf("%d of %d disk(s): the platform cannot be asked what is written after this copy; its record says so, and the next copy compares them whole", lost, len(m.Changes)), trace.F{"lost": lost, "disks": len(m.Changes)})
}

// pickDisks keeps the disks named in want (a job may send only some). Every
// wanted disk must be there: a name that matches nothing is an error that
// names it, and not a copy of fewer disks (the new VM would keep that disk
// at an old state, with no word) or of all of them (the new VM was made for
// the chosen ones, so the copy was refused with a reason that pointed at a
// grown or added disk).
func pickDisks(m *inventory.Machine, sd []transfer.SourceDisk, want []string) (*inventory.Machine, []transfer.SourceDisk, error) {
	mc := *m
	mc.Disks = nil
	var out []transfer.SourceDisk
	var missing, have []string
	for _, d := range sd {
		have = append(have, d.Info().Name)
	}
	for _, w := range want {
		found := false
		for _, d := range sd {
			if strings.EqualFold(w, d.Info().Name) {
				found = true
			}
		}
		if !found {
			missing = append(missing, w)
		}
	}
	if len(missing) > 0 {
		return nil, nil, fmt.Errorf("this migration copies the disks %s, but the source no longer has %s (it has: %s). A disk was removed or renamed on the source since the machine was added: look at the source, then remove this migration and add the machine again with the disks it has now",
			quoteList(want), quoteList(missing), quoteList(have))
	}
	mc.NotCopied = nil
	for _, d := range sd {
		chosen := false
		for _, w := range want {
			if strings.EqualFold(w, d.Info().Name) {
				mc.Disks = append(mc.Disks, d.Info())
				out = append(out, d)
				chosen = true
				break
			}
		}
		if !chosen {
			// Said, not silent: a disk added to the VM after the choice
			// is not copied (the lab, 2026-12-10).
			mc.NotCopied = append(mc.NotCopied, d.Info())
		}
	}
	return &mc, out, nil
}

// pickForJob is what every reader does with a job's choice of disks once
// the source is open: all disks when the job named none, the named ones
// otherwise. When a named disk is gone, undo takes back what opening made
// (the snapshot or checkpoint of this copy) before the error is returned.
func pickForJob(m *inventory.Machine, sd []transfer.SourceDisk, want []string, undo func() error) (*inventory.Machine, []transfer.SourceDisk, error) {
	if len(want) == 0 {
		return m, sd, nil
	}
	pm, pd, err := pickDisks(m, sd, want)
	if err != nil {
		if undo != nil {
			undo()
		}
		return nil, nil, err
	}
	return pm, pd, nil
}

// quoteList: "a", "b" for a sentence.
func quoteList(l []string) string {
	q := make([]string, len(l))
	for i, v := range l {
		q[i] = strconv.Quote(v)
	}
	return strings.Join(q, ", ")
}

// hypervVMID is the id of the VM a reader is attached for (by id or name);
// "" when it cannot be found.
func hypervVMID(c *hyperv.Client, ref string) string {
	if ref == "" {
		return ""
	}
	if hyperv.IsGUID(ref) {
		return ref
	}
	v, err := c.Find(context.Background(), ref)
	if err != nil {
		return ""
	}
	return v.ID
}

// passInvalid reports a cleanup error that makes the pass itself wrong: a
// VM that was off was started while it was read, or hcimig's snapshot was
// deleted by somebody else during the final copy. After an ordinary copy the
// latter is no loss: the next copy brings what it read too new or too old,
// because VMware's record names every block written since the snapshot.
func passInvalid(err error, final bool) bool {
	return errors.Is(err, hyperv.ErrStartedDuringRead) || final && errors.Is(err, vmware.ErrSnapshotDeleted)
}

// ---------------------------------------------------------------------------
// hcimig hyperv-host: the manager's reader on a Hyper-V host

func hypervHostMain(args []string) {
	fs := newFlags("hyperv-host")
	mgr := fs.String("manager", envOr("HCIMIG_MANAGER", ""), "manager URL with its fingerprint (https://host:8443#sha256=...)")
	enroll := fs.String("enroll", "", "enrollment secret of the manager (better: env HCIMIG_ENROLL)")
	name := fs.String("name", "", "name shown in the manager (default: the host name)")
	foreground := fs.Bool("foreground", false, "run in this window until it is closed and install nothing (default, in PowerShell as Administrator: install a service that starts with Windows, then exit)")
	nodeFile := fs.String("node-file", "", "set by the service: the file with this host agent's own id and secret")
	uninstall := fs.Bool("uninstall", false, "remove the host service from this Hyper-V host by hand (when the manager cannot): stop it, delete its task, node file, program and empty folders, then exit")
	proxy := proxyFlag(fs)
	var lo logOptions
	lo.flags(fs, false)
	fs.Parse(args)
	if *uninstall {
		startTrace("collector", nodeName(*name), &lo, "")
		hostUninstallByHand()
		return
	}
	if *enroll == "" {
		*enroll = os.Getenv("HCIMIG_ENROLL")
	}
	if *mgr == "" {
		fatal("hyperv-host needs --manager (the console shows the whole command)")
	}
	trace.Secret(*enroll, proto.NormJoinCode(*enroll))
	setProxy(*proxy)
	host := nodeName(*name)
	mode := hostRunMode(runtime.GOOS, *foreground, *nodeFile, os.Getenv("HCIMIG_HYPERV_REPLAY") != "", isAdmin)
	cred := *enroll
	var svc *hostSvc
	var ns *nodeState
	if mode == "service" {
		s, err := readNodeState(*nodeFile)
		if err != nil {
			fatal("%v", err)
		}
		// The node's own secret proves who it is, and nothing else does
		// (see managedAgent): a code in the environment is not used.
		ns, cred = s, nodeFileEnroll
		svc = &hostSvc{nodeFile: *nodeFile, spool: hostSpoolDirIn(userCacheBase(), *mgr, host)}
		// A request left for a service that has ended is not this one's
		// (hosttask.go); cleared before the lock, so that one left once
		// the lock is held is read.
		os.Remove(svc.requestFile())
		// One host service on a machine.
		if ok, err := serviceLockNamed(hostTask); err != nil {
			fatal("%v", err)
		} else if !ok {
			fmt.Fprintln(os.Stderr, "another hcimig host agent already runs as this host's service: this one ends")
			os.Exit(0)
		}
	}
	spool := ""
	if svc != nil {
		spool = svc.spool // no window to read: its log stays on the host
	}
	startTrace("collector", host, &lo, spool)
	if svc != nil {
		logStateCheck()
		go hostTask.refresh()
	}
	hypervHostStarts()
	c := newMgrClient(*mgr, cred)
	if ns != nil {
		c.id, c.secret, c.nodeFile = ns.ID, ns.Secret, *nodeFile
		c.placesFrom(ns)
	}
	switch mode {
	case "not-admin":
		logf("not run as Administrator: hcimig runs in this window only and installs no service; closing the window stops this host's copies (run the command in PowerShell as Administrator to install the service)")
	case "install":
		// Installed only when the service reached the manager
		// (installreport.go); this process then exits. A failed install
		// goes on in this window.
		c.nodeFile = hostNodeFile()
		// The command run again on a host whose service is installed (an
		// update, a repair): the host keeps its identity. With the console's
		// new code alone the manager would refuse it while the earlier
		// service still reports under the host's name (nameTaken). The id
		// and secret count only where that manager knows them; elsewhere
		// the code enrols as for a new host.
		if old, err := readNodeState(c.nodeFile); err == nil {
			c.id, c.secret = old.ID, old.Secret
		}
		c.afterEnrol = func() { finishHostInstall(newHostInstallFlow(c, *mgr, *name).run()) }
		c.register(hostInstallReg(*mgr, host))
		c.nodeFile = ""
	}
	self, err := os.Executable()
	if err != nil {
		fatal("%v", err)
	}
	hc := hypervClient()
	lister := &hostLister{c: hc, name: host}
	lister.selfCheck()
	lister.refresh()
	dropRefPoints(hc) // requests left by an earlier run of this agent
	sup := &collector.Supervisor{Exe: self, Manager: *mgr, Enroll: cred, Self: host, Trace: tl()}
	readerCodes(c, sup, cred)
	c.moved = sup.ManagerAt
	if at := c.pinnedAt(); at != *mgr {
		sup.ManagerAt(at) // the node file knew of another one
	}
	// Stopping the host agent stops its readers first: each removes its
	// checkpoint before it ends.
	onSignal(func() {
		sup.Detach("", "")
		waitReaders(sup, signalStopWait)
	})
	go func() {
		for range time.Tick(5 * time.Minute) {
			lister.refresh()
		}
	}()
	files := hostAgentFiles(*mgr, svc)
	reg := func() *manager.RegisterReq {
		r := &manager.RegisterReq{Kind: "hyperv-host", Name: host, Version: Version, IPs: localIPs(), AgentFiles: files, Service: svc != nil}
		if svc != nil {
			// The service updates itself when the manager asks (hostupdate.go).
			r.Knows = append(r.Knows, manager.KnowsSelfUpdate)
		}
		return r
	}
	upd := newHostUpdater(c, sup)
	// One removal at a time. A removal that was refused (a reader did not
	// stop in time) comes back, and Remove can then be asked again: a
	// sync.Once here made the first refusal the last word until the host
	// agent was started again (seen in review, 2026-12-07).
	var removing atomic.Bool
	remove := func() {
		if removing.CompareAndSwap(false, true) {
			go func() {
				hostUninstall(c, sup, files, *mgr, svc)
				removing.Store(false)
			}()
		}
	}
	if svc != nil {
		logf("Hyper-V host %s: runs as this host's service (task %s); the manager reads the VMs you add in the console", host, hostTask.name)
		go func() {
			for range time.Tick(hostRequestPoll) {
				switch svc.takeRequest() {
				case "remove":
					logf("asked on this host to remove hcimig (hyperv-host --uninstall)")
					remove()
				case "stop":
					go hostStop(c, sup)
				}
			}
		}()
	} else {
		logf("Hyper-V host %s: runs in this window; closing it stops this host's copies. The manager reads the VMs you add in the console", host)
	}
	c.loop(reg, func() interface{} {
		st := sup.Status()
		st.Host = lister.info()
		return st
	}, func(cmd manager.Command) {
		switch cmd.Cmd {
		case "attach":
			if cmd.Attach == nil {
				return
			}
			if atomic.LoadInt32(&hostEnding) == 1 {
				logf("VM %s is not read now: this host's service is stopping its readers to end; the service that starts next reads it", cmd.Attach.VM)
				return
			}
			if id := hypervVMID(hc, cmd.Attach.VM); id != "" {
				hc.CancelDrop(id) // read again: its reference points are wanted
			}
			if err := sup.Attach(*cmd.Attach); err != nil {
				tl().Failed("collector.attach", fmt.Sprintf("cannot read VM %s", cmd.Attach.VM), err, trace.F{"vm": cmd.Attach.VM})
			}
		case "detach":
			sup.Detach(cmd.Connection, cmd.VM)
			if cmd.Options["moved"] == "1" {
				// The VM is on another host now and its reader starts there.
				// What this host knows of its reference points stays: the VM
				// may come back, as after the update of a cluster.
				return
			}
			// The job was deleted or taken over: its reference points
			// are given back.
			if id := hypervVMID(hc, cmd.VM); id != "" {
				if err := hc.RequestDrop(id); err == nil {
					dropRefPoints(hc)
				}
			}
		case "release":
			// The migration of this VM is over (cut over): there is no
			// next copy, so this job's reference points are given back.
			// The reader stays: the manager decides about it. Once more
			// after two minutes, for a final copy that was still turning
			// its checkpoint into a reference point.
			if id := hypervVMID(hc, cmd.VM); id != "" && cmd.Job != "" {
				go func(id, job string) {
					// Longer while some are left: the merge of the final
					// copy's checkpoint goes on beside the cutover.
					for i, left := 0, 0; i < 2 || (left > 0 && i < 30); i++ {
						if left = hc.DropJob(context.Background(), id, job); left > 0 {
							logf("reference points of job %s on VM %s: %d could not be removed now; tried again, and at the latest they go when the VM is no longer read or hcimig is removed from this host", job, id, left)
						}
						time.Sleep(2 * time.Minute)
					}
				}(id, cmd.Job)
			}
		case "list-vms":
			lister.refresh()
		case "check":
			if cmd.Options["remove_left_over"] == "1" {
				// An operator's clean-up (ctl check --remove-left-over):
				// only checkpoints and reference points of hcimig's that
				// no copy needs; then the check, which lists what is left.
				copying, told := cmd.Options["copying"]
				go func() {
					lister.selfCheck(removeLeftOvers(hc, hyperv.DropLeft{Copying: strings.Split(copying, ","), Told: told})...)
				}()
				return
			}
			go lister.selfCheck()
		case "uninstall":
			remove()
		case "update":
			if svc == nil {
				logf("%v", errHostWindow)
				return
			}
			if removing.Load() {
				logf("an update to %s was asked for while hcimig is being removed from this host: not now", cmd.Options["version"])
				return
			}
			go upd.run(cmd.Options["version"])
		}
	})
}

// hostUninstall removes the host agent from this Hyper-V host: every reader
// stops first (each removes its checkpoint and waits for the merge), then
// the program and the log spools of its readers are deleted, the manager is
// told and the process exits. As the service (svc) its task, node file and
// own spool go too, after the readers have stopped.
func hostUninstall(c *mgrClient, sup *collector.Supervisor, files *inventory.AgentFiles, mgr string, svc *hostSvc) {
	logf("removing hcimig from this Hyper-V host: stopping the readers first")
	atomic.StoreInt32(&hostEnding, 1)
	sup.Detach("", "")
	deadline := time.Now().Add(hostStopWait)
	for sup.Running() > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Second)
	}
	u := &uninstaller{files: files, removeProgram: removeRunningProgram, lt: tl(), step: "cleanup.host-agent"}
	if svc != nil {
		u.service = svc.remove
		u.closeSpool = func() { tl().CloseSpool() }
	}
	if n := sup.Running(); n > 0 {
		res := &manager.UninstallResult{State: "refused", Detail: fmt.Sprintf("%d reader(s) did not stop within %s (a checkpoint merge may still run); try Remove again later", n, hostStopWait)}
		tl().Failed("cleanup.host-agent", "hcimig not removed", errors.New(res.Detail), nil)
		uninstallReport(c, "", res)
		atomic.StoreInt32(&hostEnding, 0) // it stays: the manager's VMs are read again
		return
	}
	for _, a := range sup.Seen() {
		probe := agentFlags{manager: mgr, name: a.Name, vm: a.VM, hyperv: true}
		u.extraSpools = append(u.extraSpools, probe.spoolDir())
	}
	// The reference points kept for short cutovers go with hcimig.
	if left := hypervClient().DropAll(context.Background()); left > 0 {
		tl().Event(trace.Warn, "cleanup.host-agent", fmt.Sprintf("%d reference point(s) could not be removed; they are listed in %s", left, hypervLedgerDir()), nil)
	} else {
		dropEmptyLedger(hypervLedgerDir())
	}
	leftCP := dropCheckpoints(hypervClient())
	res := u.run()
	if len(leftCP) > 0 {
		res.Left, res.State = append(res.Left, leftCP...), "partial"
	}
	if err := uninstallReport(c, "", res); err != nil {
		logf("could not tell the manager that hcimig was removed: %v", err)
	}
	printUninstall(res)
	if svc != nil {
		logf("hcimig was removed from this host; this service ends")
	} else {
		logf("hcimig was removed from this host; this window can be closed")
	}
	os.Exit(0)
}

// removeLeftOvers removes, on an operator's request, the checkpoints of
// hcimig's that no running copy holds and the reference points with hcimig's
// name that no record of this host holds, and says how many, here and in the
// check's report (leftOverCheck), which ctl check prints and the manager
// records for the connection.
func removeLeftOvers(hc *hyperv.Client, o hyperv.DropLeft) (out []compat.Check) {
	if cps, err := hc.DropLeftCheckpoints(context.Background(), o); err != nil || len(cps) > 0 {
		ck := leftCheckpointCheck(cps, err)
		logf("checkpoints left by an earlier copy: %s", ck.Detail)
		out = append(out, ck)
	}
	gone, err := hc.DropLeftOversNamed(context.Background(), tl(), "", "")
	ck := leftOverCheck(gone, err)
	logf("reference points left over from an earlier copy or job: %s", ck.Detail)
	return append(out, ck)
}

// dropCheckpoints removes the checkpoints that hcimig's readers left when
// hcimig is removed from this host, and returns a line for each that stays:
// what it is, why, and how it is removed.
func dropCheckpoints(hc *hyperv.Client) (left []string) {
	gone, err := hc.DropLeftCheckpoints(context.Background(), hyperv.DropLeft{Ended: true})
	if err != nil {
		tl().Event(trace.Info, "cleanup.host-agent", "Hyper-V could not be asked for checkpoints left by an earlier copy ("+err.Error()+")", nil)
		return nil
	}
	for _, g := range gone {
		if !g.Removed {
			left = append(left, "checkpoint "+g.Words()+": not removed, "+g.Why+". To remove it, in PowerShell on the host: "+g.Line())
			tl().Event(trace.Warn, "cleanup.host-agent", left[len(left)-1], nil)
		}
	}
	return left
}

// leftCheckpointCheck: the result of an operator's clean-up of checkpoints, as
// a line of the host check.
func leftCheckpointCheck(gone []hyperv.LeftCheckpointGone, err error) compat.Check {
	ck := compat.Check{ID: "left-checkpoints-removed", Title: "Checkpoints left by an earlier copy, removed on request", Status: compat.OK}
	if err != nil {
		ck.Status, ck.Detail = compat.Warn, "Hyper-V could not be asked ("+err.Error()+"); none was removed"
		ck.Fix = "check again with --remove-left-over once Hyper-V answers"
		return ck
	}
	var removed, left, lines []string
	for _, g := range gone {
		if g.Removed {
			removed = append(removed, g.Words())
		} else {
			left = append(left, g.Words()+" ("+g.Why+")")
			lines = append(lines, g.Line())
		}
	}
	var said []string
	if len(removed) > 0 {
		said = append(said, fmt.Sprintf("%d removed, Hyper-V merges the files now: %s", len(removed), strings.Join(removed, "; ")))
	}
	if len(left) > 0 {
		said = append(said, fmt.Sprintf("%d not removed: %s", len(left), strings.Join(left, "; ")))
		ck.Status, ck.Fix = compat.Warn, "when nothing reads from it any more, remove it in PowerShell on the host: "+strings.Join(lines, "; ")
	}
	ck.Detail = strings.Join(said, ". ")
	return ck
}

// leftOverCheckID: the check that says what an operator's clean-up of
// reference points left over removed (the manager records it).
const leftOverCheckID = "left-over-removed"

// leftOverCheck: the result of an operator's clean-up, as a line of the
// host check: how many were removed and could not be, each named (VM, job,
// name) as the removal lines on the host name them.
func leftOverCheck(gone []hyperv.LeftOverGone, err error) compat.Check {
	ck := compat.Check{ID: leftOverCheckID, Title: "Reference points left over from an earlier copy or job, removed on request", Status: compat.OK}
	if err != nil {
		ck.Status, ck.Detail = compat.Warn, "Hyper-V could not be asked ("+err.Error()+"); none was removed"
		ck.Fix = "check again with --remove-left-over once Hyper-V answers"
		return ck
	}
	var removed, left []string
	for _, g := range gone {
		job := g.Job
		if job == "" {
			job = "not named"
		}
		s := fmt.Sprintf("%s on VM %s (job %s)", g.Name, g.VMName, job)
		if g.Removed {
			removed = append(removed, s)
		} else {
			left = append(left, s)
		}
	}
	switch {
	case len(gone) == 0:
		ck.Detail = "none on this host"
	case len(left) > 0:
		ck.Status = compat.Warn
		ck.Detail = fmt.Sprintf("%d removed, %d could not be removed", len(removed), len(left))
		if len(removed) > 0 {
			ck.Detail += ". Removed: " + strings.Join(removed, "; ")
		}
		ck.Detail += ". Not removed: " + strings.Join(left, "; ")
		ck.Fix = "the reason is in the host's record of the removal; try again later, or they go when hcimig is removed from this host"
	default:
		ck.Detail = fmt.Sprintf("%d removed: %s", len(removed), strings.Join(removed, "; "))
	}
	return ck
}

// dropEmptyLedger removes the folder of the record of reference points once
// every point in it was given back: an empty folder is not something left
// behind (a removal used to end "partial" over it; the lab, 2026-12-07). A
// folder that still holds a record stays and is listed.
func dropEmptyLedger(dir string) {
	if err := os.Remove(dir); err == nil {
		tl().Event(trace.Debug, "cleanup.host-agent", "the empty record of reference points was removed: "+dir, nil)
	}
}

// hostStopWait bounds how long a host agent that removes itself waits for
// its readers (a checkpoint merge of a big disk can take long).
var hostStopWait = 45 * time.Minute

// hostLister keeps the last VM list of this host.
type hostLister struct {
	c     *hyperv.Client
	name  string
	mu    sync.Mutex
	last  collector.HostInfo
	check *compat.Report
}

func (l *hostLister) refresh() {
	h, vms, err := l.c.ListVMs(context.Background())
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last.Name, l.last.ListedAt = l.name, time.Now().UTC()
	l.last.Check = l.check
	if err != nil {
		l.last.ListError = err.Error()
		logf("listing the VMs of this host failed: %v", err)
		return
	}
	l.last.ListError, l.last.OS = "", h.OS
	l.last.VMs = []collector.HostVM{}
	for _, v := range vms {
		l.last.VMs = append(l.last.VMs, collector.HostVM{ID: v.ID, Name: v.Name, State: v.State, Generation: v.Generation, System: v.System, CPUs: v.CPUs,
			MemoryMB: v.MemoryMB, Dynamic: v.Dynamic, Disks: v.Disks, DiskBytes: v.DiskBytes, Checkpoints: v.Checkpoints, ReplicaMode: v.ReplicaMode, Notes: v.Notes,
			Networks: v.Networks, Carries: v.Carries})
	}
}

// selfCheck checks what the host agent needs on this host (read-only);
// the report goes to the manager with the next status.
func (l *hostLister) selfCheck(extra ...compat.Check) {
	r := l.c.SelfCheck(context.Background(), l.name)
	if len(extra) > 0 {
		r.Checks = append(r.Checks, extra...)
		r.Finish()
	}
	l.mu.Lock()
	l.check = r
	l.mu.Unlock()
	if r.Verdict != compat.Ready {
		for _, c := range r.Checks {
			if c.Status == compat.Fail {
				logf("check: %s: %s. %s", c.Title, c.Detail, c.Fix)
			}
		}
	}
}

func (l *hostLister) info() *collector.HostInfo {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.last
	h.Check = l.check
	h.VMs = append([]collector.HostVM(nil), l.last.VMs...)
	return &h
}
