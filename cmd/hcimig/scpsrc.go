package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/platform"
	"hcimig/internal/scp"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const scpMinVersion = scp.MinSourceVersion

// scpSettle: for so long "Backing up" may still be the end of hcimig's own copy.
// Shorter than the manager waits for a reader's answer.
var scpSettle = 10 * time.Second

// scpBack: a source that is off, or off its network, and is to be back is asked
// for again for so long while SCP does not say that it did it, every scpAgain.
// Shorter than the manager waits before it gives such an order again.
var scpBack, scpAgain = 4 * time.Minute, 10 * time.Second

func untilSaid(do func() error) error {
	for end := time.Now().Add(scpBack); ; time.Sleep(scpAgain) {
		if err := do(); !scp.Unsure(err) || !time.Now().Before(end) {
			return err
		}
	}
}

// scpConfigFromFlags reads SCP's sign-in from the environment, or three
// lines on standard input (never the command line): "keys" or "password",
// then the access key or user name, then the secret key or password.
func scpConfigFromFlags(a *agentFlags) scp.Config {
	cfg := scp.Config{URL: a.scp, Fingerprint: a.scpFingerprint, Insecure: a.scpFingerprint == "", ServerName: a.scpServerName, Trace: tl()}
	kind, id, secret := "keys", env2("HCIMIG_SCP_ACCESS_KEY", "SCP_ACCESS_KEY"), env2("HCIMIG_SCP_SECRET_KEY", "SCP_SECRET_KEY")
	if id == "" {
		if u := env2("HCIMIG_SCP_USER", "SCP_USER"); u != "" {
			kind, id, secret = "password", u, env2("HCIMIG_SCP_PASS", "SCP_PASS")
		}
	}
	if a.scpCredStdin {
		rd := bufio.NewReader(os.Stdin)
		line := func() string {
			s, _ := rd.ReadString('\n')
			return strings.TrimRight(s, "\r\n")
		}
		kind, id, secret = line(), line(), line()
	}
	if id == "" || secret == "" {
		fatal("SCP sign-in: set SCP_ACCESS_KEY and SCP_SECRET_KEY (or SCP_USER and SCP_PASS) in the environment, or use --scp-cred-stdin (never the command line)")
	}
	trace.Secret(secret)
	if kind == "password" {
		cfg.User, cfg.Password = id, secret
	} else {
		trace.Secret(id)
		cfg.AccessKey, cfg.SecretKey = id, secret
	}
	return cfg
}

func scpClientFromFlags(a *agentFlags) *scp.Client {
	c, err := scp.New(scpConfigFromFlags(a))
	if err != nil {
		fatal("%sSCP %s: %v", refusedMark(err), a.scp, err)
	}
	return c
}

func scpListVMs(a *agentFlags) {
	c := scpClientFromFlags(a)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	vms, err := c.Servers(ctx, "", "")
	if err != nil {
		fatal("%v", err)
	}
	sort.Slice(vms, func(i, j int) bool { return strings.ToLower(vms[i].Name) < strings.ToLower(vms[j].Name) })
	fmt.Printf("%-36s %-36s %-10s %4s %7s %5s %-10s %s\n", "ID", "NAME", "STATE", "CPU", "MEM MB", "DISKS", "PROTECTED", "RESOURCE POOL")
	for _, v := range vms {
		if v.Kind != "" && v.Kind != "vm" {
			continue
		}
		prot := "-"
		if v.Protected || v.Schedules > 0 {
			prot = "yes"
		}
		fmt.Printf("%-36s %-36.36s %-10s %4d %7d %5d %-10s %s\n", v.ID, v.Name, v.Status, v.Cores, v.MemoryMB, len(v.Disks), prot, v.PoolName)
	}
}

// scpSource reads a VM of Sangfor SCP (or of an HCI cluster SCP manages)
// from outside while it runs: each pass takes a snapshot, opens one
// read-only port per disk on a cluster node, reads, and removes all of it
// again (internal/scp/source.go). Nothing is installed in the guest.
func scpSource(a *agentFlags) *passSource {
	c := scpClientFromFlags(a)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	vm, err := c.FindVM(ctx, a.vm)
	if err != nil {
		fatal("%sSCP %s: %v", endMark(err), a.scp, err)
	}
	logf("SCP %s: VM %q (%s) is %s", a.scp, vm.Name, vm.ID, vm.Status)
	if n := vm.ProtectionNote(); n != "" {
		logf("%s", n)
	}
	isOff := func() (bool, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		s, err := c.Server(ctx, vm.ID)
		return err == nil && s.Off(), err
	}
	var ps *passSource
	var looked atomic.Bool
	ps = &passSource{
		checkFirst: true,
		name:       vm.Name,
		platform:   "scp",
		spaceCfg:   a.spaceDefault(),
		inventory: func() (*inventory.Machine, error) {
			cfg := ps.spaceCfg
			c.SetSpace(&cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if !looked.Swap(true) {
				return c.FirstLook(ctx, vm.ID)
			}
			return c.SourceInventory(ctx, vm.ID)
		},
		lightLook: func() (*inventory.Machine, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			return c.SourceLook(ctx, vm.ID)
		},
		// The free space of the datastores of the VM's disks, before anything is
		// done to the source for a final copy (space.go).
		spaceCheck: func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			return c.CheckSpace(ctx, vm.ID, ps.spaceCfg, true)
		},
		open: func(lt *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			supportEvent(lt, "scp")
			ps.space, ps.spaceBefore, ps.spaceWord = nil, nil, "snapshot"
			sp := lt.Step("source.snapshot", trace.F{"vm": vm.Name, "vm_ref": vm.ID, "server": a.scp, "enable_cbt": a.vsEnableCBT})
			owner, _, _ := getReaderOwner()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
			defer cancel()
			cfg := ps.spaceCfg
			var busy time.Duration // as long as the package has it
			if ps.final {
				// A cutover waits by itself, with its source serving
				// (manager/held.go); here the source may be off.
				busy = time.Minute
			}
			s, err := c.OpenSource(ctx, vm.ID, scp.SourceOptions{EnableTracking: a.vsEnableCBT, NoTracking: a.vsNoCBT,
				IgnoreAllocated: atomic.LoadInt32(&allocDistrust) == 1, Plain: a.scpPlain, EncryptedOnly: ps.encryptedOnly, Owner: owner, Logf: sp.Logf,
				Disks: disks, Short: ps.short, Space: &cfg, Final: ps.final, BusyWait: busy, Stopped: ps.stopped,
				Waits: func(what string) { ps.opening.Store(what) },
				Found: func(d inventory.Disk) { ps.sawDisks(&inventory.Machine{Disks: []inventory.Disk{d}}) }})
			if low := asSpaceLow(err); low != nil {
				sp.Skip("no snapshot was taken: a datastore of the VM is short of free space")
				return nil, nil, nil, lt.Step("source.space", spaceFields(low)).End(err)
			}
			if err != nil {
				return nil, nil, nil, sp.End(err)
			}
			ps.way, ps.wasOff = s.Way, s.Server.Off()
			// A VM that is off (shut down before the final copy, or by its owner) has
			// nothing to quiesce: the advice would be wrong for it (seen on the lab, 2026-12-10).
			if quiesce && s.Server.Off() {
				sp.Infof("the VM is off: its disks are read as its shutdown left them")
			} else if quiesce {
				sp.Infof("the platform's snapshot of a running VM holds what is on its disks at that moment (crash-consistent): the guest is not quiesced through this route. For an application-consistent final copy, shut the VM down before the cutover.")
			}
			if before := s.SpaceBefore(); len(before) > 0 {
				ps.space, ps.spaceBefore = s.Space, before
				var free []string
				for _, st := range before {
					free = append(free, fmt.Sprintf("%s: %s free of %s (floor %s)", st.Name, transfer.Human(st.Free), transfer.Human(st.Capacity), transfer.Human(cfg.Floor(st.Capacity))))
				}
				sp.Set("datastores", free)
			}
			// Most disks are opened when the copy comes to them: until then an
			// earlier copy's word on what lies encrypted there stands.
			ps.withSeen(s.Machine)
			for _, n := range s.Machine.Notes {
				sp.Infof("note: %s", n)
			}
			sp.Set("snapshot", s.SnapshotName())
			sp.Set("notes", s.Machine.Notes)
			sp.Set("encrypted", s.Encrypted)
			sp.Set("tracking_enabled_now", s.Enabled)
			sp.Set("ms", s.Timings())
			sp.End(nil)
			looked := ps.looked
			cleanup := func() error {
				rs := lt.Step("source.snapshot-remove", trace.F{"snapshot": s.SnapshotName()})
				looked.tell(nil, s.Takes())
				err := s.Close()
				ps.again = s.LookAgain()
				rs.Set("ms", s.Timings())
				return rs.End(err)
			}
			m, sd, perr := pickForJob(s.Machine, s.Disks, disks, cleanup)
			if perr != nil {
				return nil, nil, nil, perr
			}
			return m, sd, cleanup, nil
		},
		refuses: func(finalAsk) error {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			return c.WouldRefuse(ctx, vm.ID)
		},
		// Only when the operator chose it: the guest is asked to shut down
		// through the platform.
		shutdown: func(still stillFunc) (string, error) {
			logf("shutting down source VM %q through SCP", vm.Name)
			ctx, cancel := context.WithTimeout(context.Background(), 2*offUsual)
			defer cancel()
			_, err := askedLate(c.ShutDown(ctx, vm.ID, offUsual), still)
			return "", err
		},
		isOff: isOff,
		load: func() (platform.Load, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			return c.Load(ctx, vm.ID)
		},
		cut: func() (bool, error) {
			if off, err := isOff(); err != nil || off {
				return false, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			err := c.Stop(ctx, vm.ID, true)
			return err == nil, err
		},
		// SCP gives no start time: the power state and the cards' Connect.
		look: func() (*manager.SourceLook, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			s, err := c.Server(ctx, vm.ID)
			if err != nil {
				return nil, err
			}
			l := &manager.SourceLook{On: !s.Off(), State: s.Status, Cards: true}
			for _, cd := range s.Cards {
				if cd.Connected && !s.Off() {
					l.CardsOn = append(l.CardsOn, fmt.Sprintf("%s (%s, %s)", cd.VIFID, cd.MAC, cd.Where()))
				}
			}
			return l, nil
		},
		tidy: func(sp *trace.Span, left []inventory.Left) ([]inventory.Left, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			return c.RemoveLeft(ctx, vm.ID, left)
		},
		start: func() error {
			logf("starting source VM %q again through SCP", vm.Name)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			return untilSaid(func() error {
				err := c.Start(ctx, vm.ID)
				if err != nil {
					if s, e := c.Server(ctx, vm.ID); e == nil && !s.Off() {
						return nil // it runs: this order, or one before it, was carried out
					}
				}
				return err
			})
		},
		// "Connect" is switched off on every network card; each card stays
		// on its network with its MAC address and its address there.
		disconnect: func() (string, []manager.NetCard, error) {
			logf("disconnecting the network cards of source VM %q through SCP (each stays on its network)", vm.Name)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			was, said, err := c.SetCardsConnected(ctx, vm.ID, false, nil)
			var parts []string
			var cards []manager.NetCard
			for _, w := range was {
				parts = append(parts, fmt.Sprintf("%s (%s, %s)", w.VIFID, w.MAC, w.Where()))
				cards = append(cards, manager.NetCard{ID: w.VIFID, Name: w.MAC, Net: w.Where()})
			}
			if err != nil {
				return "", cards, err
			}
			if len(was) == 0 {
				return "no network card was connected", nil, nil
			}
			return "disconnected, each still on its network: " + strings.Join(parts, "; ") + ". To go back: edit the VM in SCP and tick Connect on each card again" + scpSaid(said), cards, nil
		},
		reconnect: func(cards []manager.NetCard) (string, error) {
			logf("connecting the network cards of source VM %q again through SCP", vm.Name)
			var only []string
			for _, k := range cards {
				only = append(only, k.ID)
			}
			if len(only) == 0 {
				return "no card to connect", nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			var done []scp.Card
			var said string
			err := untilSaid(func() (err error) {
				done, said, err = c.SetCardsConnected(ctx, vm.ID, true, only)
				return err
			})
			if err != nil {
				return "", err
			}
			if len(done) == 0 {
				return "every card hcimig had disconnected is connected already", nil
			}
			var parts []string
			for _, d := range done {
				parts = append(parts, d.VIFID)
			}
			return "connected again: " + strings.Join(parts, ", ") + scpSaid(said), nil
		},
	}
	ps.refuses = standing(ps.refuses, scpSettle)
	return ps
}

// standing asks again for as long as settle: only a refusal that still stands
// then counts.
func standing(ask func(finalAsk) error, settle time.Duration) func(finalAsk) error {
	return func(q finalAsk) error {
		for end := time.Now().Add(settle); ; time.Sleep(settle / 5) {
			if err := ask(q); err == nil || !time.Now().Before(end) {
				return err
			}
		}
	}
}

// scpSaid adds SCP's own description of an edit to a record line: SCP lists
// there every change it made to the VM, and with an edit of a VM that was
// made on the HCI side that is more than the cards (the disks' async IO
// mode, seen on SCP 6.12). Whoever answers for the source reads it there.
func scpSaid(said string) string {
	said = strings.Join(strings.Fields(said), " ")
	if said == "" {
		return ""
	}
	if len(said) > 600 {
		said = said[:600] + "..."
	}
	return ". SCP's own list of what this edit changed on the VM: " + said
}
