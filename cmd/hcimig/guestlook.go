package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hcimig/internal/hive"
	"hcimig/internal/inventory"
	"hcimig/internal/source"
)

// guestLookMain: the part of the boot image's look at a system's disk (probe-guest)
// that goes by the same rules as the agent in a running system: what hangs on the
// machine, which programs are set to one of its network cards, the services that keep
// licences, what a FlexNet licence is bound to, who takes over while the machine is off,
// what it starts by itself at certain times.
//
//	hcimig guest-look [--here] [--host NAME] ROOT
//	hcimig guest-look --unknown ROOT
//
// ROOT: where the disk is mounted. --here: the disk is in the machine that this
// program runs on, and not a copy in a new VM. --unknown: no system was recognised on
// it: only the MAC addresses that its settings name. Prints a part of
// inventory.GuestFacts as JSON. Nothing is written.
func guestLookMain(args []string) {
	fs := flag.NewFlagSet("guest-look", flag.ExitOnError)
	here := fs.Bool("here", false, "the disk is in this machine, not a copy of it")
	host := fs.String("host", "", "the name of the system")
	unknown := fs.Bool("unknown", false, "no system was recognised on the disk")
	fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: hcimig guest-look [--here | --unknown] [--host NAME] ROOT")
		os.Exit(2)
	}
	if *unknown {
		json.NewEncoder(os.Stdout).Encode(inventory.GuestFacts{NamedMACs: source.NamedMACs(fs.Arg(0), 3*time.Second)})
		return
	}
	json.NewEncoder(os.Stdout).Encode(guestLook(fs.Arg(0), *host, *here))
}

// registryOn: the registry of the Windows whose disk is mounted at root; nil: there is
// none.
func registryOn(root string) *diskRegistry {
	for _, d := range []string{"/Windows/System32/config", "/WINNT/System32/config"} {
		if config := source.InRoot(root, d, true); config != "" {
			return &diskRegistry{dir: config, hives: map[string]*hive.Tree{}}
		}
	}
	return nil
}

func guestLook(root, host string, here bool) inventory.GuestFacts {
	r := registryOn(root)
	if r == nil {
		f := source.DiskFacts(root, host)
		f.Needs = source.DiskNeeds(root)
		return f
	}
	there := inventory.LastRun(r)
	if there != nil && here {
		there = inventory.StillHere(there, source.MakersHere())
	}
	f := inventory.GuestFacts{Attached: inventory.WindowsAttached(r, there), StandIns: inventory.WindowsStandIns(r, host), Needs: windowsNeeds(r, root)}
	if f.Shares = inventory.WindowsShares(r); f.Shares > 0 {
		f.Services = []string{"LanmanServer"} // the others are in probe-guest's own list
	}
	if targets, starts := inventory.ISCSIFavourites(r); starts {
		f.ISCSI = targets
	}
	if here {
		f.Desktop = inventory.DesktopOf(r)
	}
	var files []string
	f.KeyKind = inventory.KeyKind(r)
	f.Licences, files = inventory.WindowsLicences(r)
	f.LicenceHosts = source.LicenceHosts(files, host, func(p string) string { return fileOn(root, p) })
	if tasks := fileOn(root, `C:\Windows\System32\Tasks`); tasks != "" {
		f.Scheduled = source.WindowsScheduled(tasks, r, nil, time.Now())
	}
	// Which programs are set to one network card: that takes the largest part of the
	// registry, and the caller waits for no more than a quarter of a minute. So it comes
	// last, and where the disk is slow the rest is told without it.
	endFirst()
	choices := make(chan []inventory.Attached, 1)
	go func() { choices <- inventory.WindowsCardChoices(r, there) }()
	select {
	case l := <-choices:
		f.Attached = inventory.CleanAttached(append(f.Attached, l...))
	case <-time.After(6 * time.Second):
	}
	return f
}

// fileOn: where a file of the Windows whose disk is mounted at root is for this program.
func fileOn(root, p string) string {
	if !strings.EqualFold(p[:2], "C:") {
		return "" // on another volume, which is not mounted
	}
	return source.InRoot(root, strings.ReplaceAll(p[2:], `\`, "/"), true)
}

func windowsNeeds(r *diskRegistry, root string) []inventory.Need {
	return inventory.WindowsNeeds(r, func(p string) string { return source.SettingsText(fileOn(root, p)) })
}

// diskRegistry is the registry of a Windows that does not run (inventory.Dated). A
// hive is read when it is asked for: SOFTWARE is large and not always needed.
type diskRegistry struct {
	dir   string
	hives map[string]*hive.Tree // nil: it cannot be read
	set   string                // the control set that Windows starts with
}

func (d *diskRegistry) at(key string) (*hive.Tree, string) {
	name, path, _ := strings.Cut(key, `\`)
	t, known := d.hives[name]
	if !known {
		t = d.load(name)
		d.hives[name] = t
	}
	if t == nil {
		return nil, ""
	}
	if name == "SYSTEM" {
		if d.set == "" {
			d.set = "ControlSet001"
			if n := t.Value("Select", "Current"); len(n) == 4 {
				d.set = fmt.Sprintf("ControlSet%03d", n[0])
			}
		}
		path = d.set + strings.TrimPrefix(path, "CurrentControlSet")
	}
	return t, path
}

// load reads a hive as Windows would have it at its next start: a copy of a
// running Windows, and one that was not shut down, have the newest in its logs.
func (d *diskRegistry) load(name string) *hive.Tree {
	path := source.InRoot(d.dir, name, true)
	if name == "Cluster" { // a failover cluster keeps its own elsewhere
		path = source.InRoot(filepath.Dir(filepath.Dir(d.dir)), "Cluster/CLUSDB", true)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if logs, err := hiveLogs(filepath.Clean(path)); err == nil {
		if whole, _, err := hive.Recover(b, logs); err == nil {
			b = whole
		}
	}
	t, err := hive.NewTree(b)
	if err != nil {
		return nil
	}
	return t
}

func (d *diskRegistry) Keys(key string) []string {
	if t, p := d.at(key); t != nil {
		return t.Keys(p)
	}
	return nil
}

func (d *diskRegistry) Names(key string) []string {
	if t, p := d.at(key); t != nil {
		return t.Names(p)
	}
	return nil
}

func (d *diskRegistry) Value(key, name string) []byte {
	if t, p := d.at(key); t != nil {
		return t.Value(p, name)
	}
	return nil
}

func (d *diskRegistry) Written(key string) uint64 {
	if t, p := d.at(key); t != nil {
		return t.Written(p)
	}
	return 0
}
