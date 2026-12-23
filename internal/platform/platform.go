// Package platform is the one table of source platforms and how far each
// route has been proven. The manager shows it in /api/state, the console
// puts an "Untested" badge on every route marked untested, and the agent
// prints UntestedNote once when such a source is used. Change a level here
// and nowhere else.
package platform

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
	{ID: "image", Name: "Boot ISO (cold) or image files", Support: Tested},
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
	Route   string `json:"route"` // a Routes id
	ID      string `json:"id"`
	Name    string `json:"name"`
	Support string `json:"support"`
	Note    string `json:"note,omitempty"` // how far it got, in words
}

// Features is the table of such parts. Change a level here when a part has
// been run for real.
var Features = []Feature{
	{Route: "windows", ID: "write-tracking", Name: "Windows agent: reading only the areas written since the pass before (kernel disk trace, ETW)",
		Support: Tested, Note: "run on a real Windows Server 2022 (private trace session) through two whole migrations under load (large files made and deleted, shadow copies made and deleted, a growing page file, a defragmentation, a steady writer): every later copy read only what was written, and the compare of the whole disk before each cutover found nothing missed. Run once on a real Windows 7 SP1 (the one NT Kernel Logger session) without a missed write. A Windows Server 2022 domain controller with SQL Server and two disks under load: 1 to 32 blocks missed on releases 140 to 142, none on 143 after the fix. Not yet compared whole on Windows Server 2012 / 2016 / 2019. Trusted by default since 2026-12-23 (owner: a compare of a 16 TiB file server before its cutover cannot be done); checked can still be chosen"},
	{Route: "hyperv", ID: "write-tracking", Name: "Hyper-V: reading only the areas written since the pass before (resilient change tracking, reference points)",
		Support: Tested, Note: "proven on one real host on the lab (Windows Server 2022, VM version 10.0): Linux guests of generation 1 and 2 (2026-12-06 and 07, also across a merge Hyper-V failed) and two running Windows Server 2022 guests under steady writes (2026-12-10: generation 2 with two disks, generation 1): every copy after the first read only what Hyper-V reported, on each disk and across a restart of the guest, and the compare of the whole disk before each cutover found nothing missed. Not yet run: a failover cluster, another host version, disks of several VMs on shared storage; a disk whose id Hyper-V does not accept (seen on a .vhd file) is compared whole"},
	{Route: "nutanix", ID: "write-tracking", Name: "Nutanix AHV: reading only the areas written since the pass before (changed regions between protection-domain snapshots)",
		Support: Tested, Note: "proven at a site (2026-12-09, AOS 7.3.0.6, Prism Element): a whole migration of a running Windows Server 2022 VM with a 200 GiB disk, read by a collector on the cluster; three copies read only what Prism named (74 s, 50 s and 52 s instead of the whole disk), each with 512 check blocks elsewhere, and the compare of the whole disk before the cutover found nothing missed; the new VM started. Not yet run: a VM that is already in a protection domain (setting \"existing\"), disks in several storage containers, a Linux guest"},
	{Route: "scp", ID: "write-tracking", Name: "Sangfor SCP: reading only the areas written since the pass before (the platform's changed-block tracking, checkpoints)",
		Support: Tested, Note: "run through two whole migrations on a real SCP 6.12.0 (Rocky Linux 9 and Windows Server 2019, both running, one disk each): every later copy read only the areas SCP named, and the compare of the whole disk before each cutover found nothing missed; not yet on more than one disk, a busy VM or another SCP version"},
	{Route: "vmware", ID: "write-tracking", Name: "VMware, running VM: reading only the areas written since the pass before (changed-block tracking)",
		Support: Tested, Note: "proven on the lab (ESXi 6.5 through vCenter 6.7): two running VMs, Ubuntu and Windows Server 2022 with 3.3 GiB written between copies, each compared whole before its cutover and nothing was missed"},
	{Route: "vmware", ID: "unchanged-check", Name: "VMware, powered-off VM: not reading again a disk that did not change (256 check blocks)",
		Support: Tested, Note: "proven on the lab: a 67 s cutover"},
	{Route: "linux", ID: "write-tracking", Name: "Linux agent: reading only the areas written since the pass before (the kernel's block trace)",
		Support: Tested, Note: "real-kernel tests on 3.10, 4.18 and 6.8; a whole migration at a site (2026-12-21, Ubuntu 24.04.4, kernel 6.8, LVM, 150 GB, running): the compare of the whole disk before the cutover found nothing missed, the 15 blocks written while it ran were named by the record, and the final copy read 176 MiB instead of the whole disk. An earlier lab run on Rocky Linux 9.6 counted 1 block of 20,480 as missed, probably written while the compare ran. Trusted by default since 2026-12-21 (owner); checked can still be chosen"},
	{Route: "image", ID: "unchanged-check", Name: "Machine started from the hcimig image: not reading again a disk whose write counters did not move",
		Support: Tested, Note: "proven on the lab (2026-12-05): machines with CentOS 3.9, 4.8 and 5.4 started from the image; after each \"unchanged\" pass a compare of the whole disks ran before the cutover, more than five in all, and none found a difference"},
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
