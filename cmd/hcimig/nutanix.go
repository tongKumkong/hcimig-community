package main

// ===========================================================================
// NUTANIX PLUG-IN POINT (command line).
//
// Glue between the agent and internal/nutanix. The manager side is in
// internal/manager/kinds.go (nutanixKind). Built from Nutanix's
// published API specification; run against a real cluster on the versions
// in platform.TestedVersions.
// ===========================================================================

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/nutanix"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// nutanixLogin reads the Prism login the same way as the vSphere one: from
// the environment, or two lines on standard input (never the command line).
func nutanixLogin(a *agentFlags) (user, pass string) {
	user, pass = env2("HCIMIG_NUTANIX_USER", "NUTANIX_USER"), env2("HCIMIG_NUTANIX_PASS", "NUTANIX_PASS")
	if a.nxCredStdin {
		rd := bufio.NewReader(os.Stdin)
		u, _ := rd.ReadString('\n')
		p, _ := rd.ReadString('\n')
		user, pass = strings.TrimRight(u, "\r\n"), strings.TrimRight(p, "\r\n")
	}
	if user == "" || pass == "" {
		fatal("Prism login: set NUTANIX_USER and NUTANIX_PASS in the environment, or use --nutanix-cred-stdin (never the command line)")
	}
	trace.Secret(pass)
	return user, pass
}

// nutanixClient signs in to Prism Element. Without --nutanix-thumbprint the
// certificate is accepted as it is (like --vsphere); with one it is pinned.
func nutanixClient(a *agentFlags) *nutanix.Client {
	user, pass := nutanixLogin(a)
	c, err := nutanix.Connect(nutanix.Config{URL: a.nutanix, User: user, Password: pass, Thumbprint: a.nxThumb,
		Insecure: a.nxThumb == "", Logf: logf, Trace: tl()})
	if err != nil {
		fatal("%s%v", refusedMark(err), err)
	}
	return c
}

func nutanixListVMs(a *agentFlags) {
	c := nutanixClient(a)
	defer c.Close()
	vms, err := c.ListVMs()
	if err != nil {
		fatal("%v", err)
	}
	ab := c.About()
	fmt.Printf("Nutanix cluster %s (AOS %s)\n", ab.Name, ab.Version)
	fmt.Printf("%-36s %-32s %-6s %4s %7s %5s %9s\n", "UUID", "NAME", "POWER", "CPU", "MEM MB", "DISKS", "SIZE")
	for _, v := range vms {
		fmt.Printf("%-36s %-32.32s %-6s %4d %7d %5d %9s\n", v.UUID, v.Name, v.PowerState, v.CPUs, v.MemoryMB, v.Disks, transfer.Human(v.DiskBytes))
	}
}

// nutanixSource reads a VM of a Nutanix AHV cluster: each pass takes a
// snapshot, turns each snapshot disk into an image, reads the images and
// deletes all of it again. internal/nutanix records the steps itself
// (source.snapshot, source.image, source.snapshot-remove).
func nutanixSource(a *agentFlags) *passSource {
	c := nutanixClient(a)
	vm, err := c.FindVM(context.Background(), a.vm)
	if err != nil {
		fatal("%s%v", endMark(err), err)
	}
	logf("Nutanix: VM %q (%s) is %s", vm.Name, vm.UUID, vm.PowerState)
	var ps *passSource
	ps = &passSource{
		checkFirst: true,
		name:       vm.Name,
		platform:   "nutanix",
		spaceCfg:   a.spaceDefault(),
		inventory:  func() (*inventory.Machine, error) { return c.Inventory(vm.UUID) },
		lightLook:  func() (*inventory.Machine, error) { return c.Look(context.Background(), vm.UUID) },
		tidy: func(sp *trace.Span, left []inventory.Left) ([]inventory.Left, error) {
			return c.RemoveLeft(left, sp.Logf)
		},
		spaceCheck: func() error { return c.CheckSpace(context.Background(), vm.UUID, ps.spaceCfg, true) },
		open: func(lt *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			supportEvent(lt, "nutanix")
			ps.space, ps.spaceBefore, ps.spaceWord = nil, nil, "snapshot"
			if quiesce {
				lt.Infof("Nutanix snapshots through this API are crash-consistent: the guest of a VM that runs is not quiesced. For an application-consistent final copy choose that the source is shut down at the cutover: that is done before the final copy.")
			}
			owner, _, adopt := getReaderOwner()
			// Prism Element answers changed regions only between
			// protection-domain snapshots (seen on AOS 7.3). With the job's
			// setting (auto unless switched off; or
			// --nutanix-protection-domain by hand) each pass reads such a
			// snapshot, kept until the next pass asks which regions changed
			// since; the final pass keeps only the one it compared with, and
			// the manager removes the rest at job end (RemoveKept). Off, each
			// pass reads a plain snapshot, the whole disk, and sends only
			// what differs (internal/nutanix pd.go).
			mode := ps.pd
			if mode == "" {
				mode = a.nxPD
			}
			cfg := ps.spaceCfg
			s, err := c.Open(vm.UUID, nutanix.Options{Trace: lt, Logf: logf, Owner: owner, Adopt: adopt, NoISCSI: ps.encryptedOnly,
				LastPass: ps.final, ProtectionDomain: nutanix.PDMode(mode), Space: &cfg,
				IgnoreAllocated: atomic.LoadInt32(&allocDistrust) == 1})
			if low := asSpaceLow(err); low != nil {
				return nil, nil, nil, lt.Step("source.space", spaceFields(low)).End(err)
			}
			if err != nil {
				return nil, nil, nil, err
			}
			ps.way, ps.wasOff = s.Way, s.WasOff
			if before := s.SpaceBefore(); len(before) > 0 {
				ps.space, ps.spaceBefore = s.Space, before
			}
			looked := ps.looked
			cleanup := func() error {
				looked.tell(nil, s.Takes())
				return s.Close()
			}
			m, sd, perr := pickForJob(s.Machine, s.Disks, disks, cleanup)
			if perr != nil {
				return nil, nil, nil, perr
			}
			return m, sd, cleanup, nil
		},
		// The source is switched off through Prism: the guest is asked to
		// shut down, and powered off when it had its time and does nothing.
		shutdown: func(still stillFunc) (string, error) {
			logf("shutting down source VM %q through Prism", vm.Name)
			return c.Shutdown(context.Background(), vm.UUID, offUsual, still)
		},
		load: func() (platform.Load, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			return c.Load(ctx, vm.UUID)
		},
		cut: func() (bool, error) { return c.CutPower(context.Background(), vm.UUID) },
		isOff: func() (bool, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			return c.IsOff(ctx, vm.UUID)
		},
		// Prism gives no start time: the power state and the connected cards.
		look: func() (*manager.SourceLook, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			st, on, err := c.PowerLook(ctx, vm.UUID)
			if err != nil {
				return nil, err
			}
			l := &manager.SourceLook{On: st != "off", State: st, Cards: true}
			for _, k := range on {
				if l.On {
					l.CardsOn = append(l.CardsOn, k.String())
				}
			}
			return l, nil
		},
		start: func() error {
			logf("starting source VM %q again through Prism", vm.Name)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			return c.PowerOn(ctx, vm.UUID)
		},
		// "Connected" is switched off on every card that has it; each card
		// stays on its network.
		disconnect: func() (string, []manager.NetCard, error) {
			logf("disconnecting the network cards of source VM %q through Prism (each stays on its network)", vm.Name)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			was, err := c.Disconnect(ctx, vm.UUID)
			var cards []manager.NetCard
			for _, k := range was {
				cards = append(cards, manager.NetCard{ID: k.MAC, Name: k.MAC, Net: k.Network})
			}
			if err != nil {
				return "", cards, err
			}
			if len(was) == 0 {
				return "no network card was connected", nil, nil
			}
			return "disconnected, each still on its network: " + cardsText(was) + ". To go back: edit the VM in Prism and connect each card again", cards, nil
		},
		reconnect: func(cards []manager.NetCard) (string, error) {
			logf("connecting the network cards of source VM %q again through Prism", vm.Name)
			var macs []string
			for _, k := range cards {
				macs = append(macs, k.ID)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			done, err := c.Reconnect(ctx, vm.UUID, macs)
			switch {
			case len(done) > 0:
				return "connected again: " + cardsText(done), err
			case err != nil:
				return "", err
			}
			return "every card hcimig had disconnected is connected already", nil
		},
	}
	return ps
}

func cardsText(l []nutanix.Card) string {
	var s []string
	for _, k := range l {
		s = append(s, k.String())
	}
	return strings.Join(s, "; ")
}
