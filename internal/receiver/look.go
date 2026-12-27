package receiver

// A look at the copied disks between two copies: what the system on them
// is used for (a domain controller, a database server: inventory/roles.go).
// A source that is read through its platform has nothing running in it
// that could say, and the manager must know long before the cutover.
//
// The look is the boot image's probe-guest, run on this machine's
// destination disks. It writes nothing: the disks are switched to
// read-only for its time, file systems are mounted read-only without
// journal replay, and everything is released again. The release is run a
// second time from here whatever happened to the look (cut short, killed):
// the next copy must find disks nobody holds and that can be written.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// How long a look and its release may take. Together they stay well under
// the time a sender waits for a new pass to be accepted (one minute): the
// session is held during a look.
var (
	LookLimit    = 30 * time.Second
	lookGrace    = 5 * time.Second // for one that took too long, to let go of the disks by itself
	releaseLimit = 15 * time.Second
)

// LookCommand returns a transfer.Receiver.Look that runs command (the boot
// image's /usr/lib/hcimig/probe-guest) on the destination disks.
func LookCommand(command string, logf func(string, ...interface{})) func(tl *trace.Logger, targets []transfer.TargetInfo) (*inventory.GuestLook, error) {
	return func(tl *trace.Logger, targets []transfer.TargetInfo) (*inventory.GuestLook, error) {
		var devs []string
		for _, t := range targets {
			// Only real disks: an image file has no partitions to look at.
			if strings.HasPrefix(t.Device, "/dev/") && !strings.ContainsAny(t.Device, " \t\n'\"") {
				devs = append(devs, t.Device)
			}
		}
		if len(devs) == 0 {
			return nil, errors.New("no destination disk is a device")
		}
		env := append(os.Environ(), "HCIMIG_PROBE_DISKS="+strings.Join(devs, " "))
		// Whatever happens to the look: release, from here too.
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), releaseLimit)
			defer cancel()
			rel := exec.CommandContext(ctx, command, "--release")
			rel.Env = env
			if out, err := rel.CombinedOutput(); err != nil {
				tl.Event(trace.Warn, "guest.look", fmt.Sprintf("releasing the disks after the look: %v %s", err, strings.TrimSpace(string(out))), nil)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), LookLimit)
		defer cancel()
		cmd := exec.CommandContext(ctx, command)
		cmd.Env = env
		// With all that it started: a mount or a read that goes on alone keeps the disks open
		// after the release, and what it opened to be read only stays so (the lab, 2026-12-27).
		ownGroup(cmd)
		cmd.Cancel = func() error { return endGroup(cmd, false) }
		cmd.WaitDelay = lookGrace
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		if ctx.Err() != nil {
			endGroup(cmd, true)
			return nil, fmt.Errorf("it took longer than %s and was ended", LookLimit)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %v %s", command, err, firstLine(errb.String()))
		}
		g, err := ParseLook(out.Bytes())
		if err == nil && g.Platform == "" {
			g.Encrypted = encryptedOn(devs)
		}
		return g, err
	}
}

// encryptedOn: the encrypted volumes on the disks (read only, a few
// sectors each), "/dev/sda: BitLocker, partition 3; ...", "" for none. A
// look that recognised no system says so: what the machine runs was not
// readable, not absent.
func encryptedOn(devs []string) string {
	var out []string
	for _, d := range devs {
		f, err := os.Open(d)
		if err != nil {
			continue
		}
		if e := inventory.ProbeEncrypted(f, 512); e != "" {
			out = append(out, d+": "+e)
		}
		f.Close()
	}
	return strings.Join(out, "; ")
}

// ParseLook reads what probe-guest printed: one line of JSON. What it
// carries is text read off a disk: bounded and cleaned here.
func ParseLook(b []byte) (*inventory.GuestLook, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || len(b) > 64<<10 {
		return nil, errors.New("the look printed nothing that can be read")
	}
	var g inventory.GuestLook
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, fmt.Errorf("the look's answer cannot be read: %v", err)
	}
	g.Hostname, g.OS, g.Platform = cleanText(g.Hostname, 63), cleanText(g.OS, 80), cleanText(g.Platform, 16)
	g.Encrypted = "" // said by this side only (encryptedOn)
	g.Needed = nil
	if f := g.Facts; f != nil {
		g.Needs, f.Needs = inventory.CleanNeeds(f.Needs), nil
		f.ProductType, f.SoldAs, f.WriteFilter = cleanText(f.ProductType, 16), cleanText(f.SoldAs, 3), cleanText(f.WriteFilter, 4)
		f.LastDisk, f.KeyKind = cleanText(f.LastDisk, 6), cleanText(f.KeyKind, 32)
		f.CPUShort = cleanText(f.CPUShort, 80)
		f.VMHost, f.VMs = "", 0 // of a running system only
		f.Desktop = ""          // of a source only
		f.Licences, f.LicenceHosts, f.Attached = inventory.CleanLicences(f.Licences), inventory.CleanHosts(f.LicenceHosts), inventory.CleanAttached(f.Attached)
		f.NamedMACs, f.Scheduled = inventory.CleanNamedMACs(f.NamedMACs), inventory.CleanScheduled(f.Scheduled)
		f.StandIns, f.Mirrored, f.MirrorStop = inventory.CleanStandIns(f.StandIns), cleanNames(f.Mirrored, func(string) bool { return true }), ""
		f.Services, f.Units, f.Procs = cleanNames(f.Services, inventory.InterestingService), cleanNames(f.Units, inventory.InterestingUnit), nil
		var engines []inventory.Engine
		for _, e := range f.Engines {
			if e = (inventory.Engine{Program: cleanText(e.Program, 32), Service: cleanText(e.Service, 80)}); e.Service != "" && inventory.EngineOf(e.Program) != "" && len(engines) < 16 {
				engines = append(engines, e)
			}
		}
		if f.Engines = engines; f.OldTables < 0 || f.OldTablesSize < 0 {
			f.OldTables, f.OldTablesSize = 0, 0
		}
		f.Partners, f.Links, f.With = nil, nil, nil // of a running system only
		var dead []string
		for _, d := range f.DeadFilters {
			class, name, _ := strings.Cut(d, ": ")
			if n := cleanNames([]string{name}, func(string) bool { return true }); len(n) == 1 && len(dead) < 16 {
				dead = append(dead, cleanText(class, 24)+": "+n[0])
			}
		}
		f.DeadFilters = dead
		if f.FreeMB != nil && *f.FreeMB < 0 {
			f.FreeMB = nil
		}
		if f.ProductType == "" && len(f.Services) == 0 && len(f.Units) == 0 && len(f.Engines) == 0 && len(f.Licences) == 0 && len(f.Attached) == 0 && len(f.StandIns) == 0 && f.Scheduled == nil && len(f.Mirrored) == 0 && len(f.NamedMACs) == 0 && !f.Oratab && len(f.Notes()) == 0 {
			g.Facts = nil
		}
	}
	return &g, nil
}

// cleanNames keeps at most 64 names that are of the kind asked for and
// made of plain characters.
func cleanNames(in []string, want func(string) bool) []string {
	var out []string
	for _, s := range in {
		s = cleanText(s, 64)
		if s == "" || !want(s) || strings.ContainsAny(s, " \\/\"'<>|&;`") {
			continue
		}
		if out = append(out, s); len(out) == 64 {
			break
		}
	}
	return out
}

func cleanText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if len(s) > n {
		s = s[:n]
	}
	return s
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
