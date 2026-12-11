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
	"hcimig/internal/nutanix"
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
	vms, err := c.ListVMs()
	if err != nil {
		fatal("%v", err)
	}
	var vm *nutanix.VMSummary
	n := 0
	for i := range vms {
		if strings.EqualFold(vms[i].UUID, a.vm) {
			vm, n = &vms[i], 1
			break
		}
		if vms[i].Name == a.vm {
			vm = &vms[i]
			n++
		}
	}
	switch {
	case n == 0:
		fatal("Nutanix: no VM named %q (use its UUID or exact name; --list-vms shows them)", a.vm)
	case n > 1:
		fatal("Nutanix: %d VMs are named %q; use the UUID", n, a.vm)
	}
	logf("Nutanix: VM %q (%s) is %s", vm.Name, vm.UUID, vm.PowerState)
	var ps *passSource
	ps = &passSource{
		checkFirst: true,
		name:       vm.Name,
		platform:   "nutanix",
		inventory:  func() (*inventory.Machine, error) { return c.Inventory(vm.UUID) },
		open: func(lt *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			supportEvent(lt, "nutanix")
			if quiesce {
				lt.Infof("Nutanix snapshots through this API are crash-consistent: the guest is not quiesced. For an application-consistent final copy, shut the VM down before cutover.")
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
			s, err := c.Open(vm.UUID, nutanix.Options{Trace: lt, Logf: logf, Owner: owner, Adopt: adopt,
				LastPass: ps.final, ProtectionDomain: nutanix.PDMode(mode),
				IgnoreAllocated: atomic.LoadInt32(&allocDistrust) == 1})
			if err != nil {
				return nil, nil, nil, err
			}
			m, sd, perr := pickForJob(s.Machine, s.Disks, disks, s.Close)
			if perr != nil {
				return nil, nil, nil, perr
			}
			return m, sd, s.Close, nil
		},
		// The source is switched off through Prism: the guest is asked to
		// shut down, and powered off when it does not within ten minutes.
		shutdown: func() error {
			logf("shutting down source VM %q through Prism", vm.Name)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			return c.Shutdown(ctx, vm.UUID, 10*time.Minute)
		},
	}
	return ps
}
