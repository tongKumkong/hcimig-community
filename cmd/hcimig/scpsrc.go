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
	"hcimig/internal/scp"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const scpMinVersion = scp.MinSourceVersion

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
		fatal("SCP %s: %v", a.scp, err)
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
	vm, err := c.Server(ctx, a.vm)
	if err != nil {
		if !scp.IsNotFound(err) {
			fatal("SCP %s: %v", a.scp, err)
		}
		// not an id: an exact name, which must be unique
		vms, lerr := c.Servers(ctx, "", "")
		if lerr != nil {
			fatal("SCP %s: %v", a.scp, lerr)
		}
		n := 0
		for _, v := range vms {
			if v.Name == a.vm {
				vm = v
				n++
			}
		}
		switch {
		case n == 0:
			fatal("SCP: no VM with the id or exact name %q (--list-vms shows them)", a.vm)
		case n > 1:
			fatal("SCP: %d VMs are named %q; use the id", n, a.vm)
		}
	}
	logf("SCP %s: VM %q (%s) is %s", a.scp, vm.Name, vm.ID, vm.Status)
	if n := vm.ProtectionNote(); n != "" {
		logf("%s", n)
	}
	return &passSource{
		name:     vm.Name,
		platform: "scp",
		inventory: func() (*inventory.Machine, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			return c.SourceInventory(ctx, vm.ID)
		},
		open: func(lt *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			supportEvent(lt, "scp")
			sp := lt.Step("source.snapshot", trace.F{"vm": vm.Name, "vm_ref": vm.ID, "server": a.scp, "enable_cbt": a.vsEnableCBT})
			if quiesce {
				sp.Infof("the platform's snapshot of a running VM holds what is on its disks at that moment (crash-consistent): the guest is not quiesced through this route. For an application-consistent final copy, shut the VM down before the cutover.")
			}
			owner, _, _ := getReaderOwner()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
			defer cancel()
			s, err := c.OpenSource(ctx, vm.ID, scp.SourceOptions{EnableTracking: a.vsEnableCBT, NoTracking: a.vsNoCBT,
				IgnoreAllocated: atomic.LoadInt32(&allocDistrust) == 1, Plain: a.scpPlain, Owner: owner, Logf: sp.Logf})
			if err != nil {
				return nil, nil, nil, sp.End(err)
			}
			for _, n := range s.Machine.Notes {
				sp.Infof("note: %s", n)
			}
			sp.Set("snapshot", s.SnapshotName())
			sp.Set("notes", s.Machine.Notes)
			sp.Set("encrypted", s.Encrypted)
			sp.Set("tracking_enabled_now", s.Enabled)
			sp.Set("ms", copyTimings(s.Timings))
			sp.End(nil)
			cleanup := func() error {
				rs := lt.Step("source.snapshot-remove", trace.F{"snapshot": s.SnapshotName()})
				err := s.Close()
				rs.Set("ms", copyTimings(s.Timings))
				return rs.End(err)
			}
			m, sd := s.Machine, s.Disks
			if len(disks) > 0 {
				m, sd = pickDisks(m, sd, disks)
			}
			return m, sd, cleanup, nil
		},
		// Only when the operator chose it: the guest is asked to shut down
		// through the platform.
		shutdown: func() error {
			logf("shutting down source VM %q through SCP", vm.Name)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			return c.Stop(ctx, vm.ID, false)
		},
	}
}

func copyTimings(t map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(t))
	for k, v := range t {
		out[k] = v
	}
	return out
}
