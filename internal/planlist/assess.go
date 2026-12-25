package planlist

// What can be said about migrating a machine from the list alone: which
// system the list says it runs and how far hcimig has been run on that
// system, and how it can be read (from outside, by the agent inside it, or
// switched off). It is a first look for planning: everything is checked
// again when the machine is added, against the machine itself.

import (
	"sort"
	"strconv"
	"strings"
)

// Verdicts: how far hcimig has been run on the system the list names.
const (
	Tested   = "tested"    // machines with this system have been migrated with hcimig for real
	Untested = "untested"  // built for it, not yet run on a real one
	AsIs     = "as-is"     // not Linux or Windows: copied, not adapted to the new hardware
	NotKnown = "not-known" // the list does not say what runs in it
)

// Routes: how the machine's disks can be read.
const (
	RouteAgentless = "agentless" // from outside, through its platform
	RouteAgent     = "agent"     // by the hcimig agent inside it
	RouteOff       = "off"       // switched off, started from the hcimig boot image
	RouteSkip      = "skip"      // not a machine to migrate (a template, a placeholder, no disks)
)

// System is what hcimig knows about one guest system.
type System struct {
	Name   string // "Windows Server 2019"
	Family string // windows | linux | other | ""
	Level  string // a verdict
	Agent  bool   // the hcimig agent runs on it
	Note   string
}

// The record of what has run for real is the table "What has been run" in
// README.md ("Proven on real systems"). Keep SystemOf in step
// with it: a system moves to Tested here when a migration of it has run.
const (
	noteNoAgentWin  = "the agent does not run on it (it needs Windows 7 / Server 2008 R2 or newer): read it from outside, or switched off from the boot image"
	noteLinuxNotRun = "hcimig is made to work with it, but has not been run on a real one"
	// No list of versions: the adaptation goes by what it finds in the
	// system (its ramdisk tool, boot loader, network files), not by name.
	noteRedHatWay = "built like Red Hat, which has been run (Red Hat, Rocky, AlmaLinux, Oracle, Anolis, openEuler); this name itself has not"
	noteDebianWay = "built like Debian, which has been run (Debian, Ubuntu); this name itself has not"
	noteOldLinux  = "the agent does not run on it (it needs kernel 2.6.32 or newer): read it from outside, or switched off from the boot image"
	noteAsIs      = "hcimig adapts Linux and Windows only: the disks are copied and the system is left as it is, so it must already have drivers for the new VM (an IDE disk and an e1000 card)"
)

// SystemOf reads a system's name as a platform or a person writes it
// ("Microsoft Windows Server 2019 (64-bit)", "Red Hat Enterprise Linux 8").
func SystemOf(os string) System {
	s := strings.ToLower(os)
	has := func(parts ...string) bool {
		for _, p := range parts {
			if !strings.Contains(s, p) {
				return false
			}
		}
		return true
	}
	any := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(s, p) {
				return true
			}
		}
		return false
	}
	win := func(name, level string, agent bool, note string) System {
		if !agent {
			if note != "" {
				note += "; "
			}
			note += noteNoAgentWin
		}
		return System{Name: name, Family: "windows", Level: level, Agent: agent, Note: note}
	}
	lin := func(name, level string, agent bool, note string) System {
		if !agent {
			if note != "" {
				note += "; "
			}
			note += noteOldLinux
		}
		return System{Name: name, Family: "linux", Level: level, Agent: agent, Note: note}
	}
	switch {
	case strings.TrimSpace(s) == "":
		return System{Level: NotKnown, Note: "the list does not say which system runs in it"}
	case any("windows", "win32", "win64"):
		switch {
		case has("2016 or later"):
			// vSphere's type for Windows Server 2016 is the type of every
			// later one on a vSphere without a type of their own (the lab,
			// 2026-12-11: a Windows Server 2022 VM): not called 2016.
			return win("Windows Server 2016 or later", Tested, true, "the platform says only \"2016 or later\": 2016, 2019, 2022 and 2025 have all been run. Which one it is shows after the first copy")
		case has("windows 10 or later"):
			return win("Windows 10 or later", Tested, true, "the platform says only \"Windows 10 or later\": Windows 10 and Windows 11 have both been run")
		case has("2022"):
			return win("Windows Server 2022", Tested, true, "")
		case has("2019"):
			return win("Windows Server 2019", Tested, true, "")
		case has("2025"):
			return win("Windows Server 2025", Tested, true, "")
		case has("2016"):
			return win("Windows Server 2016", Tested, true, "")
		case has("2012"):
			return win("Windows Server 2012 / 2012 R2", Tested, true, "run with Windows Server 2012 R2 from a disk image file; the agent inside it, and Server 2012 without R2, have not been run")
		case has("2008 r2"), has("2008r2"):
			return win("Windows Server 2008 R2", Tested, true, "")
		case has("2008"):
			return win("Windows Server 2008", Tested, false, "run with Windows Server 2008 SP2 (64-bit), switched off")
		case has("2003"):
			return win("Windows Server 2003", Tested, false, "run with Windows Server 2003 R2 (32-bit), switched off")
		case has("2000"), has("windows nt"), has(" nt "):
			return win("Windows 2000 / NT", Untested, false, "never run")
		case has("windows 11"):
			return win("Windows 11", Tested, true, "")
		case has("windows 10"):
			return win("Windows 10", Tested, true, "")
		case has("windows 8"):
			return win("Windows 8 / 8.1", Tested, true, "")
		case has("windows 7"):
			return win("Windows 7", Tested, true, "")
		case has("vista"):
			return win("Windows Vista", Tested, false, "run with Vista SP2 (64-bit), on VirtIO disk and network; HCI's guest tools do not install there")
		case has("xp"):
			return win("Windows XP", Tested, false, "run with XP SP3 (32-bit), on a VirtIO disk and an RTL8139 network card")
		}
		return win("Windows (the list does not say which)", Untested, true, "look which Windows it is: that decides how far hcimig has been run with it")
	case any("openeuler"):
		return lin("openEuler", Tested, true, "")
	case any("anolis"):
		return lin("Anolis OS", Tested, true, "")
	case any("tencentos", "ctyunos", "kylin linux advanced", "euleros", "asianux", "alibaba cloud linux", "bigcloud enterprise", "bclinux"), strings.HasPrefix(s, "alinux"):
		// Before "centos": TencentOS has that word in its name.
		return lin(Clean(os, 60), Untested, true, noteRedHatWay)
	case any("deepin", "kali"):
		return lin(Clean(os, 60), Untested, true, noteDebianWay)
	case any("kylin", "uniontech"), strings.HasPrefix(s, "uos"):
		return lin(Clean(os, 60), Untested, true, "its server edition is built like Red Hat and its desktop edition like Debian: both have been run, this name itself has not")
	case any("ubuntu"):
		return lin("Ubuntu", Tested, true, "")
	case any("debian"):
		return lin("Debian", Tested, true, "")
	case any("rocky"):
		return lin("Rocky Linux", Tested, true, "")
	case any("alma"):
		return lin("AlmaLinux", Tested, true, "")
	case any("centos"):
		switch v := firstNumber(after(s, "centos")); {
		case v >= 8:
			return lin("CentOS "+strconv.Itoa(v), Tested, true, "run with CentOS 3 to 7 and with Red Hat Enterprise Linux 9 and its rebuilds, which are adapted the same way")
		case v == 7:
			return lin("CentOS 7", Tested, true, "")
		case v == 6:
			return lin("CentOS 6", Tested, true, "")
		case v >= 3:
			return lin("CentOS 3 to 5", Tested, false, "run switched off, from the boot image")
		}
		return lin("CentOS (the list does not say which)", Untested, true, "run with CentOS 3 to 7")
	case any("fedora"):
		return lin("Fedora", Tested, true, "")
	case any("opensuse"):
		return lin("openSUSE", Tested, true, "")
	case any("red hat", "redhat", "rhel"):
		v := firstNumber(after(after(s, "red hat"), "linux"))
		if v == 0 {
			v = firstNumber(after(s, "rhel"))
		}
		if v > 0 && v <= 5 {
			return lin("Red Hat Enterprise Linux 5 or older", Untested, false, "not run with Red Hat Enterprise Linux 5 and older; the same releases of CentOS (3 and later) have been run")
		}
		return lin("Red Hat Enterprise Linux", Tested, true, "run with Red Hat Enterprise Linux 9.4, and with its rebuilds CentOS 6 and 7, Rocky Linux 9 and AlmaLinux 9")
	case any("oracle linux", "oracle enterprise linux"):
		return lin("Oracle Linux", Tested, true, "run with Oracle Linux 9.4 (UEFI, UEK)")
	case any("suse", "sles"):
		v := firstNumber(after(s, "enterprise"))
		if v == 0 {
			v = firstNumber(after(s, "sles"))
		}
		if v > 0 && v <= 11 {
			return lin("SUSE Linux Enterprise 11 or older", Tested, true, "run with SUSE Linux Enterprise 11 SP3")
		}
		return lin("SUSE Linux Enterprise", Tested, true, "run with SUSE Linux Enterprise 12, 15 and 16.1")
	case any("amazon linux"):
		return lin("Amazon Linux", Untested, true, noteLinuxNotRun)
	case any("photon"):
		return lin("VMware Photon OS", Untested, true, noteLinuxNotRun)
	case any("linux"):
		return lin("Linux (the list does not say which)", Untested, !any("2.4"), "look which distribution it is: that decides how far hcimig has been run with it")
	case NotAdaptable(os):
		return System{Name: Clean(os, 60), Family: "other", Level: AsIs, Note: noteAsIs}
	case any("other"):
		return System{Name: "Other (the list does not say which)", Family: "", Level: NotKnown, Note: "the list does not say which system runs in it"}
	}
	return System{Name: Clean(os, 60), Family: "other", Level: AsIs, Note: noteAsIs}
}

// NotAdaptable: the name is one of a system that is neither Linux nor
// Windows. hcimig copies it and changes nothing in it.
func NotAdaptable(os string) bool {
	s := strings.ToLower(os)
	for _, n := range []string{"freebsd", "pfsense", "opnsense", "solaris", "netware", "ms-dos", "os/2", "mac os", "darwin", "esx", "openbsd", "netbsd", "sco "} {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func after(s, mark string) string {
	if i := strings.Index(s, mark); i >= 0 {
		return s[i+len(mark):]
	}
	return ""
}

// firstNumber: the first whole number in s (0 when none), as in "centos
// 4/5 or later" (4) or " gnu/linux 12 (64-bit)" (12). The "64" of
// "(64-bit)" is not a version.
func firstNumber(s string) int {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "64-bit", ""), "32-bit", "")
	n, seen := 0, false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n, seen = n*10+int(r-'0'), true
			if n > 999 {
				return 0
			}
		} else if seen {
			break
		}
	}
	return n
}

// What a flag means for the migration, in a sentence.
var flagText = map[string]string{
	FlagRDM:         "has a raw device mapping (RDM): its data is on a LUN, not in a disk file, and cannot be read from outside",
	FlagIndependent: "has an independent disk: a snapshot does not cover it, so it is read from outside only while the VM is powered off",
	FlagShared:      "has a shared disk (multi-writer, or a controller with bus sharing): another VM may write to it during a copy. A cluster's shared disk needs a plan of its own",
	FlagVSAN:        "has a disk on a vSAN datastore: it is read from outside over TCP port 902 of the ESXi hosts only, also while the VM is off",
	FlagVVol:        "has a disk on a vVol datastore: it is read from outside over TCP port 902 of the ESXi hosts only, also while the VM is off",
	FlagNoDisks:     "has no disk: nothing to copy",
	FlagSecureBoot:  "EFI Secure Boot is on: the new VM has no Secure Boot, so the system must start without it",
	FlagTemplate:    "is a template: convert it to a virtual machine to migrate it",
	FlagPlaceholder: "is a Site Recovery Manager placeholder, not a machine",
	FlagFT:          "VMware Fault Tolerance is on",
}

// FlagText is the sentence of a flag ("" for an unknown one).
func FlagText(f string) string { return flagText[f] }

func (r *Row) has(f string) bool {
	for _, x := range r.Flags {
		if x == f {
			return true
		}
	}
	return false
}

// Assess sets a row's System, Verdict, Route and Why from what the list
// says about it.
func Assess(r *Row) {
	sys := SystemOf(r.OS)
	r.System, r.Verdict, r.Why = sys.Name, sys.Level, nil
	if sys.Note != "" {
		r.Why = append(r.Why, sys.Note)
	}
	inGuest := func() string {
		if sys.Agent {
			return RouteAgent
		}
		return RouteOff
	}
	inGuestSay := func() string {
		if sys.Agent {
			return "use the hcimig agent inside it"
		}
		return "migrate it switched off, started from the boot image"
	}
	r.Route = RouteAgentless
	if r.Platform == "physical" {
		r.Route = inGuest()
		r.Why = append(r.Why, "a physical machine: "+inGuestSay())
	}
	for _, f := range r.Flags {
		t := flagText[f]
		switch f {
		case FlagTemplate, FlagPlaceholder, FlagNoDisks:
			r.Route = RouteSkip
		case FlagRDM, FlagShared:
			if r.Route != RouteSkip {
				r.Route = inGuest()
			}
			t += "; " + inGuestSay()
		case FlagIndependent:
			if r.Power != "off" && r.Route == RouteAgentless {
				r.Route = inGuest()
			}
			t += "; while it runs, " + inGuestSay()
		}
		if t != "" {
			r.Why = append(r.Why, t)
		}
	}
	if r.Route == RouteSkip {
		r.Verdict = ""
	}
}

// SystemCount is one line of the assessment's table by system.
type SystemCount struct {
	System        string `json:"system"`
	Family        string `json:"family,omitempty"`
	Verdict       string `json:"verdict"`
	Machines      int    `json:"machines"`
	ProvisionedMB int64  `json:"provisioned_mb"`
	Note          string `json:"note,omitempty"`
}

// FlagCount is one line of what the list shows that decides the route.
type FlagCount struct {
	Flag     string `json:"flag"`
	Machines int    `json:"machines"`
	Text     string `json:"text"`
}

// Assessment is what a list says in all.
type Assessment struct {
	// Machines: the rows that are machines to migrate (templates,
	// placeholders and rows without a disk are counted on their own).
	Machines     int `json:"machines"`
	Templates    int `json:"templates"`
	Placeholders int `json:"placeholders"`
	NoDisks      int `json:"no_disks"`
	PoweredOn    int `json:"powered_on"`
	PoweredOff   int `json:"powered_off"`
	Suspended    int `json:"suspended"`
	PowerUnknown int `json:"power_unknown"`
	CPUs         int `json:"cpus"`
	// The sums are over the machines; *Known: how many of them the list
	// gives the figure for.
	MemoryMB         int64          `json:"memory_mb"`
	ProvisionedMB    int64          `json:"provisioned_mb"`
	ProvisionedKnown int            `json:"provisioned_known"`
	UsedMB           int64          `json:"used_mb"`
	UsedKnown        int            `json:"used_known"`
	GuestUsedMB      int64          `json:"guest_used_mb"`
	GuestUsedKnown   int            `json:"guest_used_known"`
	Verdicts         map[string]int `json:"verdicts"`
	Routes           map[string]int `json:"routes"`
	Systems          []SystemCount  `json:"systems"`
	Flags            []FlagCount    `json:"flags"`
	// Planned: machines with a wave, a destination or another plan column
	// filled in; Problems: rows with a plan column that could not be read.
	Planned  int `json:"planned"`
	Problems int `json:"problems"`
	// Basis: where every line above comes from. Unknown: what a list
	// cannot say.
	Basis   string   `json:"basis"`
	Unknown []string `json:"unknown"`
}

// Basis is the sentence shown with every assessment.
const Basis = "From the list only: nothing was asked of any platform or machine. Every machine is checked again, against the machine itself, when it is added."

// CannotKnow is what a list cannot say about a machine.
var CannotKnow = []string{
	"whether the machine still exists and looks as the list says (the list is as old as its export)",
	"whether its disks are encrypted inside the system (BitLocker, LUKS) or by the platform",
	"what runs in it: a database, a domain controller or a cluster member needs its own cutover plan",
	"how much it writes per hour, so how long each copy after the first takes",
	"whether the destination has the room, the networks and the limits for it: checked when the machine is added and before the new VM is created",
	"snapshots it has now, and whether a backup holds it at the time of a copy",
	"fixed addresses and other settings inside the system: read from the machine at the first copy",
}

// Summarize counts a list.
func Summarize(rows []Row) *Assessment {
	// Every verdict and route is there, also with no machine: a reader
	// need not ask whether a key exists.
	a := &Assessment{Verdicts: map[string]int{Tested: 0, Untested: 0, AsIs: 0, NotKnown: 0}, Routes: map[string]int{RouteAgentless: 0, RouteAgent: 0, RouteOff: 0},
		Basis: Basis, Unknown: CannotKnow, Systems: []SystemCount{}, Flags: []FlagCount{}}
	sys := map[string]*SystemCount{}
	flags := map[string]int{}
	for i := range rows {
		r := &rows[i]
		for _, f := range r.Flags {
			flags[f]++
		}
		if len(r.Problems) > 0 {
			a.Problems++
		}
		switch {
		case r.Template:
			a.Templates++
			continue
		case r.Placeholder:
			a.Placeholders++
			continue
		case r.Route == RouteSkip:
			a.NoDisks++
			continue
		}
		a.Machines++
		if r.HasPlan() {
			a.Planned++
		}
		switch r.Power {
		case "on":
			a.PoweredOn++
		case "off":
			a.PoweredOff++
		case "suspended":
			a.Suspended++
		default:
			a.PowerUnknown++
		}
		a.CPUs += r.CPUs
		a.MemoryMB += r.MemoryMB
		if r.ProvisionedMB >= 0 {
			a.ProvisionedMB += r.ProvisionedMB
			a.ProvisionedKnown++
		}
		if r.UsedMB >= 0 {
			a.UsedMB += r.UsedMB
			a.UsedKnown++
		}
		if r.GuestUsedMB >= 0 {
			a.GuestUsedMB += r.GuestUsedMB
			a.GuestUsedKnown++
		}
		a.Verdicts[r.Verdict]++
		a.Routes[r.Route]++
		name := r.System
		if name == "" {
			name = "Not said in the list"
		}
		sc := sys[name]
		if sc == nil {
			s := SystemOf(r.OS)
			sc = &SystemCount{System: name, Family: s.Family, Verdict: r.Verdict, Note: s.Note}
			sys[name] = sc
		}
		sc.Machines++
		if r.ProvisionedMB >= 0 {
			sc.ProvisionedMB += r.ProvisionedMB
		}
	}
	for _, sc := range sys {
		a.Systems = append(a.Systems, *sc)
	}
	sort.Slice(a.Systems, func(i, j int) bool {
		if a.Systems[i].Machines != a.Systems[j].Machines {
			return a.Systems[i].Machines > a.Systems[j].Machines
		}
		return a.Systems[i].System < a.Systems[j].System
	})
	for f, n := range flags {
		a.Flags = append(a.Flags, FlagCount{Flag: f, Machines: n, Text: flagText[f]})
	}
	sort.Slice(a.Flags, func(i, j int) bool {
		if a.Flags[i].Machines != a.Flags[j].Machines {
			return a.Flags[i].Machines > a.Flags[j].Machines
		}
		return a.Flags[i].Flag < a.Flags[j].Flag
	})
	return a
}
