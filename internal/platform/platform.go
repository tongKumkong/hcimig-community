// Package platform is the one table of source platforms and how far each
// route has been proven. The manager shows it in /api/state, the console
// puts an "Untested" badge on every route marked untested, and the agent
// prints UntestedNote once when such a source is used. Change a level here
// and nowhere else.
package platform

import (
	"fmt"
	"strings"
	"time"
)

// Support levels.
const (
	Tested   = "tested"
	Untested = "untested"
)

// Route is one way of reading a source. ID is the value of
// inventory.Machine.Platform for machines read that way.
type Route struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Support   string `json:"support"`
	Agentless bool   `json:"agentless"` // read from outside the guest: nothing runs inside it
}

// Routes is the table. Keep it in step with "What you can migrate" in README.md
// and "Supported platforms" in docs/reference.md.
var Routes = []Route{
	{ID: "linux", Name: "Linux agent", Support: Tested},
	{ID: "windows", Name: "Windows agent", Support: Tested},
	{ID: "image", Name: "Boot image (cold) or image files", Support: Tested},
	{ID: "vmware", Name: "VMware agentless (also through a collector)", Support: Tested, Agentless: true},
	{ID: "hyperv", Name: "Hyper-V agentless", Support: Tested, Agentless: true},
	{ID: "nutanix", Name: "Nutanix AHV agentless", Support: Tested, Agentless: true},
	{ID: "scp", Name: "Sangfor SCP agentless (a running VM on SCP or its HCI clusters, 6.11.3 or newer)", Support: Tested, Agentless: true},
}

// UntestedNote is the one sentence shown wherever an untested route is used
// (the console has the same sentence in both languages).
const UntestedNote = "Untested: this way of reading the VM was built from the vendor's documentation and has not yet been run against a real system - " +
	"for an important machine, use the agent inside the guest instead (it works on any platform), and if something fails, please send the diagnostics file."

// Feature is one part of a route whose proof level is not the route's own:
// the route is tested, this part of it is not (or the other way round).
type Feature struct {
	Route   string `json:"route"` // a Routes id, or LinuxOld
	ID      string `json:"id"`
	Name    string `json:"name"`
	Support string `json:"support"`
	Note    string `json:"note,omitempty"` // one sentence for a person: what it was tested with
}

// Features is the table of such parts. Change a level here when a part has
// been run for real. The console has each Note in both languages (i18n.js,
// rec.tested.*; a page test compares them): what was run, with which result and
// what was not, is told in docs/reference.md, "What each record was tested with".
var Features = []Feature{
	{Route: "windows", ID: "write-tracking", Name: "Windows agent: reading only the areas written since the pass before (kernel disk trace, ETW)",
		Support: Tested, Note: "Tested with Windows 7 and 11, Windows Server 2008 R2, 2022 and 2025."},
	{Route: "hyperv", ID: "write-tracking", Name: "Hyper-V: reading only the areas written since the pass before (resilient change tracking, reference points)",
		Support: Tested, Note: "Tested with a Windows Server 2022 host, Windows and Linux VMs. Not yet with a failover cluster."},
	{Route: "nutanix", ID: "write-tracking", Name: "Nutanix AHV: reading only the areas written since the pass before (changed regions between protection-domain snapshots)",
		Support: Tested, Note: "Tested with AOS 7.3 and a Windows VM. Not yet with a Linux VM."},
	{Route: "scp", ID: "write-tracking", Name: "Sangfor SCP: reading only the areas written since the pass before (the platform's changed-block tracking, checkpoints)",
		Support: Tested, Note: "Tested with SCP 6.12, Windows and Linux VMs."},
	{Route: "vmware", ID: "write-tracking", Name: "VMware, running VM: reading only the areas written since the pass before (changed-block tracking)",
		Support: Tested, Note: "Tested with ESXi 6.5 and vCenter 6.7, Windows and Linux VMs."},
	{Route: "vmware", ID: "unchanged-check", Name: "VMware, powered-off VM: not reading again a disk that did not change (256 check blocks)",
		Support: Tested, Note: "Tested with ESXi 6.5 and vCenter 6.7, Windows and Linux VMs."},
	{Route: "linux", ID: "write-tracking", Name: "Linux agent: reading only the areas written since the pass before (the kernel's block trace)",
		Support: Tested, Note: "Tested with RHEL, Rocky and Oracle Linux 9, SLES 15 and 16, Ubuntu 22.04 and 24.04."},
	{Route: LinuxOld, ID: "write-tracking", Name: "Linux agent, kernel before 3.10: reading only the areas written since the pass before (perf events of the kernel)",
		Support: Untested, Note: "So far only run in an emulator, with the kernels of RHEL 6.7 to 6.10, SLES 11 SP4 and Debian 6, and with 3.0, 3.2 and 3.8."},
	{Route: "image", ID: "unchanged-check", Name: "Machine started from the hcimig image: not reading again a disk whose write counters did not move",
		Support: Tested, Note: "Tested with CentOS 3 to 5, Windows XP and Windows 10."},
}

// LinuxOld is the kind of a Linux with a kernel before 3.10 (Red Hat 6, SLES 11) where
// it is about its record of what was written: that is made in another way there
// (internal/track, perf_linux.go), has a setting of its own, and as long as it is
// Untested nothing of it is begun unless a person switched it on.
const LinuxOld = "linux-old"

// LinuxOldOff: why nothing is recorded there, in the agent's log and the manager's.
const LinuxOldOff = "that is switched off for a Linux with a kernel before 3.10 (the manager's settings, What later copies read)"

// OldLinux: a kernel of this release ("2.6.32-754.el6.x86_64") is such a one.
func OldLinux(release string) bool {
	var major, minor int
	n, _ := fmt.Sscanf(release, "%d.%d", &major, &minor)
	return n == 2 && (major < 3 || major == 3 && minor < 10)
}

// Record mechanisms of a source (Feature.ID): what lets a pass skip reading
// on the source's word.
const (
	RecordWrites    = "write-tracking"  // the areas written since the last pass
	RecordUnchanged = "unchanged-check" // nothing written since the last pass
)

// RecordProven reports whether a source kind's record mechanism has been
// run on real systems. Unknown ones are not. Proving one is a change of its
// Support above (and a row in the status table of docs/reference.md).
func RecordProven(route, mech string) bool {
	f, ok := GetFeature(route, mech)
	return ok && f.Support == Tested
}

// RecordFeatures lists the record mechanisms (for the console and the docs).
func RecordFeatures() []Feature {
	var out []Feature
	for _, f := range Features {
		if f.ID == RecordWrites || f.ID == RecordUnchanged {
			out = append(out, f)
		}
	}
	return out
}

// GetFeature returns a part of a route (ok=false if unknown).
func GetFeature(route, id string) (Feature, bool) {
	for _, f := range Features {
		if f.Route == route && f.ID == id {
			return f, true
		}
	}
	return Feature{}, false
}

// TestedVersion is one product version hcimig has really been run against
// (a migration or its steps on a real system, not only the test fakes).
type TestedVersion struct {
	Platform string `json:"platform"` // hci | vmware | nutanix | hyperv | scp
	Product  string `json:"product"`  // as the platform names itself; "" = any product of the platform
	Version  string `json:"version"`  // a release prefix: "6.5" matches 6.5.0, 6.5.0.1, not 6.50
}

// TestedVersions is the one list of versions that were run for real.
// Every other version is shown as "not tested with this version" (a
// warning, never a failure). Add a line here when a version has been run.
var TestedVersions = []TestedVersion{
	{Platform: "hci", Product: "Sangfor HCI", Version: "6.12"},
	{Platform: "hci", Product: "Sangfor HCI", Version: "6.11"},
	{Platform: "nutanix", Product: "Nutanix AOS", Version: "7.3"},
	{Platform: "hyperv", Product: "Windows Hyper-V", Version: "20348"}, // the Windows build number: Windows Server 2022
	{Platform: "vmware", Product: "VMware ESXi", Version: "6.5"},
	{Platform: "vmware", Product: "VMware vCenter Server", Version: "6.7"}, // with ESXi 6.5 hosts behind it
	{Platform: "scp", Product: "Sangfor SCP", Version: "6.12"},
}

// IsTestedVersion reports whether this product version is in TestedVersions.
func IsTestedVersion(platformID, product, version string) bool {
	for _, t := range TestedVersions {
		if t.Platform != platformID || (t.Product != "" && t.Product != product) {
			continue
		}
		if version == t.Version || len(version) > len(t.Version) && version[:len(t.Version)] == t.Version && version[len(t.Version)] == '.' {
			return true
		}
	}
	return false
}

// TestedWith lists the tested versions of a platform for a person
// ("VMware ESXi 6.5"), "" when none.
func TestedWith(platformID string) string {
	s := ""
	for _, t := range TestedVersions {
		if t.Platform != platformID {
			continue
		}
		if s != "" {
			s += ", "
		}
		s += t.Product + " " + t.Version
	}
	return s
}

// Get returns the route of a platform id (ok=false if unknown).
func Get(id string) (Route, bool) {
	for _, r := range Routes {
		if r.ID == id {
			return r, true
		}
	}
	return Route{}, false
}

// IsUntested reports whether machines of this platform are read by an
// untested route.
func IsUntested(id string) bool {
	r, ok := Get(id)
	return ok && r.Support == Untested
}

// IsAgentless reports whether the platform is read from outside the guest.
func IsAgentless(id string) bool {
	r, ok := Get(id)
	return ok && r.Agentless
}

// Why the power of a source VM was cut that was told to shut down: its reader
// says it, and the record of the cutover has it. A VM without one ended by
// itself.
const (
	CutLate    = "late"    // its system had its time, and still ran
	CutUnasked = "unasked" // its system could not be asked
	CutOrdered = "ordered" // a person ordered it
)

// NotAsked is the error of a platform that did not ask a VM's system to shut
// down: the system knows nothing of it, and runs on. After any other error of a
// shutdown it may be at it.
type NotAsked struct{ Err error }

func (e NotAsked) Error() string { return e.Err.Error() }
func (e NotAsked) Unwrap() error { return e.Err }

// SaysNoWithin: a platform that does not ask a system says so in seconds. An order
// to shut down that ends with an error after this long had been given to it.
const SaysNoWithin = time.Minute

// Load is what a platform shows of a VM's work. A figure is -1 where it does not
// say.
type Load struct {
	CPUs   float64 // how many of its virtual processors are busy
	Of     int     // how many it has
	Writes float64 // how many writes its disks take in a second
}

// NoLoad: the platform shows nothing.
var NoLoad = Load{CPUs: -1, Writes: -1}

// Works: the system of the VM is at work. One that hangs has its clock and a
// line in a log now and then: less than a quarter of one processor (of a large
// VM: than one in a hundred of them) and less than five writes a second. A
// Windows that installs updates while it shuts down, or a database that writes
// out what it holds, is above one of the two on the slowest disk.
func (l Load) Works() bool {
	idle := 0.25
	if n := float64(l.Of) / 100; n > idle {
		idle = n
	}
	return l.CPUs >= idle || l.Writes >= 5
}

// Known: the platform shows at least one of them.
func (l Load) Known() bool { return l.CPUs >= 0 || l.Writes >= 0 }

// String is for the record: "processors 22% busy, 85 writes a second".
func (l Load) String() string {
	var say []string
	if l.CPUs >= 0 && l.Of > 0 {
		say = append(say, fmt.Sprintf("processors %.0f%% busy", 100*l.CPUs/float64(l.Of)))
	}
	if l.Writes >= 0 {
		say = append(say, fmt.Sprintf("%.0f writes a second", l.Writes))
	}
	return strings.Join(say, ", ")
}
