// Package hyperv reads Hyper-V VMs from outside, on the Hyper-V host: it asks
// Hyper-V through PowerShell what a VM looks like, takes a checkpoint of a
// running VM and reads each disk's file as it was at that checkpoint (the
// parent of the new .avhdx) with the pure-Go reader in internal/vhdx. Nothing
// is installed in the guest.
//
// Every PowerShell call goes through one Runner (tests use a fake). The
// PowerShell cmdlets and properties used are the documented ones of the
// Hyper-V module of Windows Server 2012 R2 and later. Run for real on
// Windows Server 2022 only (platform.TestedVersions); every other host
// version gets "not tested with this version" in the host check.
package hyperv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vhdx"
)

// VirtualDisk is an opened virtual disk file (internal/vhdx in production).
type VirtualDisk interface {
	io.ReaderAt
	Size() int64
	Close() error
}

// Config sets up a Client. Only Runner is required.
type Config struct {
	Runner Runner
	Trace  *trace.Logger // nil: trace.Default()
	// OpenDisk opens a .vhdx/.avhdx/.vhd file for reading (nil: vhdx.Open,
	// which shares the file with a running VM and follows parent chains).
	OpenDisk func(path string) (VirtualDisk, error)
	// PollEvery is the pause between status checks while waiting for a
	// merge (default 5 s); MergeTimeout how long to wait (default 30 min).
	PollEvery, MergeTimeout time.Duration
	// CallTimeout bounds one PowerShell call (default 10 min).
	CallTimeout time.Duration
	// LedgerDir holds this host's record of the reference points hcimig
	// keeps (resilient change tracking, rct.go); "": kept in memory only.
	LedgerDir string
	// VolumeSpace says how large the volume of a folder is and how much of
	// it is free (nil: Windows is asked, space_windows.go).
	VolumeSpace func(dir string) (Volume, error)
	// VolumeInFile: the volume mounted there lies in a virtual disk file that is
	// mounted on this host (nil: Windows is asked, space_windows.go).
	VolumeInFile func(root string) bool
	// FileSize says how large a disk file is now (nil: the file system of
	// this host is asked).
	FileSize func(path string) (int64, error)
}

// Client talks to the Hyper-V of this host.
type Client struct {
	cfg Config
	led ledgers
	// space: the floor for the notes of Inventory (space.go).
	space atomic.Value
	// laterOf: what still goes on for a VM after its session was closed
	// (goOnLater), by its id in lower case.
	laterMu sync.Mutex
	laterOf map[string]*later
	// most: the most memory each VM with dynamic memory was seen with, in
	// MB, by its id in lower case (memory.go).
	mostMu sync.Mutex
	most   map[string]int64
	// merges: what each disk's file and its checkpoint's held when that
	// checkpoint was last given up, by the disk's file in lower case (space.go).
	mergeMu sync.Mutex
	merges  map[string]lastMerge
	// sys: the system in each VM as its guest said it, by its id in lower
	// case (guest.go).
	sysMu sync.Mutex
	sys   map[string]guestOS
	// noHelp: the VMs whose guest could not help when it was last asked to,
	// for a checkpoint, by their ids in lower case (askGuest).
	helpMu sync.Mutex
	noHelp map[string]bool
	// wrote: the count of writes Load read last (a vmWrote).
	wrote atomic.Value
}

// New makes a Client.
func New(c Config) *Client {
	if c.Runner == nil {
		c.Runner = PowerShell{}
	}
	if c.OpenDisk == nil {
		c.OpenDisk = func(p string) (VirtualDisk, error) { return vhdx.Open(p) }
	}
	if c.PollEvery <= 0 {
		c.PollEvery = 5 * time.Second
	}
	if c.MergeTimeout <= 0 {
		c.MergeTimeout = 30 * time.Minute
	}
	if c.CallTimeout <= 0 {
		c.CallTimeout = 10 * time.Minute
	}
	return &Client{cfg: c}
}

func (c *Client) tl() *trace.Logger {
	if c.cfg.Trace != nil {
		return c.cfg.Trace
	}
	return trace.Default()
}

// errNoAnswer: a call was given up at its time limit. What it asked Hyper-V
// for may still be done.
var errNoAnswer = errors.New("PowerShell did not answer")

// run calls PowerShell once and records a debug event: the operation, the
// cmdlets the script uses and how long it took. Never the script itself.
func (c *Client) run(ctx context.Context, tl *trace.Logger, op, script string, v interface{}) error {
	_, err := c.runFor(ctx, tl, op, script, v, c.cfg.CallTimeout)
	return err
}

// runFor is run with a time limit of its own. It returns what the script
// wrote, also when it was ended at the limit.
func (c *Client) runFor(ctx context.Context, tl *trace.Logger, op, script string, v interface{}, limit time.Duration) ([]byte, error) {
	if tl == nil {
		tl = c.tl()
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	start := time.Now()
	out, err := c.cfg.Runner.Run(ctx, op, script)
	f := trace.F{"op": op, "cmdlets": strings.Join(cmdletsOf(script), ", "), "dur_ms": time.Since(start).Milliseconds(), "ok": err == nil}
	if err == nil && v != nil {
		err = decode(op, out, v)
	}
	lvl := trace.Debug
	msg := fmt.Sprintf("PowerShell %s (%s) %dms", op, f["cmdlets"], f["dur_ms"])
	if err != nil {
		f["ok"] = false
		f["error"] = err.Error()
		msg += ": " + err.Error()
	}
	tl.Event(lvl, "api.hyperv", msg, f)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return out, fmt.Errorf("hyperv: %s: %w within %s", op, errNoAnswer, limit)
		}
		if !strings.HasPrefix(err.Error(), "hyperv:") {
			err = fmt.Errorf("hyperv: %s: %w", op, err)
		}
		return out, err
	}
	return out, nil
}

// Host is the Hyper-V host itself.
type Host struct {
	Name string `json:"name"`
	OS   string `json:"os"`
}

// VMSummary is one VM in the list.
type VMSummary struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	State       string   `json:"state"` // Running | Off | Saved | Paused | ...
	Generation  int      `json:"generation"`
	System      string   `json:"system,omitempty"` // as its guest names it
	CPUs        int      `json:"cpus"`
	MemoryMB    int64    `json:"memory_mb"`
	Disks       int      `json:"disks"`
	DiskBytes   int64    `json:"disk_bytes"`
	Checkpoints int      `json:"checkpoints"`
	Clustered   bool     `json:"clustered"`
	Replication string   `json:"replication,omitempty"`
	ReplicaMode string   `json:"replica_mode,omitempty"` // with Replication: "Primary", or a word that says it is the copy
	Notes       []string `json:"notes,omitempty"`
	// Dynamic: MemoryMB is what the VM needs, not a fixed size of it.
	Dynamic *inventory.DynamicMemory `json:"dynamic_memory,omitempty"`
	// Networks of its cards, in card order and called as in its inventory, and what each
	// hands to its card; none where the host did not say.
	Networks []string             `json:"networks,omitempty"`
	Carries  []*inventory.Carries `json:"carries,omitempty"`
}

// ListVMs lists every VM of this host.
func (c *Client) ListVMs(ctx context.Context) (Host, []VMSummary, error) {
	return c.list(ctx, scriptList())
}

func (c *Client) list(ctx context.Context, script string) (Host, []VMSummary, error) {
	var r psList
	if err := c.run(ctx, nil, "list", script, &r); err != nil {
		return Host{}, nil, err
	}
	system := c.systems(r.Guests)
	var out []VMSummary
	for _, v := range r.VMs {
		if v.ID == "" {
			continue
		}
		s := VMSummary{ID: v.ID, Name: v.Name, State: v.State, Generation: int(v.Generation), System: system(v.ID).Name, CPUs: int(v.CPUs), MemoryMB: int64(v.Memory) >> 20,
			Disks: int(v.Disks), DiskBytes: int64(v.DiskBytes), Checkpoints: int(v.Checkpoints), Clustered: bool(v.Clustered), Replication: replication(v.Replication)}
		if bool(v.DynamicMemory) {
			s.Dynamic = dynamicMemory(v.Memory, v.Maximum, c.mostSeen(v.ID, v.Assigned, v.Demand))
			s.MemoryMB = s.Dynamic.Need()
		}
		for _, n := range v.NICs {
			if n.VLANMode == "" { // the network of one card is not known by its name then: said of none
				s.Networks, s.Carries = nil, nil
				break
			}
			s.Networks, s.Carries = append(s.Networks, n.network()), append(s.Carries, n.carries())
		}
		seen := map[string]bool{}
		for _, n := range v.Notes {
			if seen[n] {
				continue
			}
			seen[n] = true
			switch n {
			case "passthrough":
				s.Notes = append(s.Notes, "has a pass-through (physical) disk, which is not copied")
			case "shared":
				s.Notes = append(s.Notes, "has a shared virtual disk (shared VHDX / VHD Set), which is not copied")
			case "fc":
				s.Notes = append(s.Notes, "has a virtual Fibre Channel adapter: the disks behind it cannot be copied from the host (use the agent inside the VM)")
			}
		}
		if s.Checkpoints > 0 {
			s.Notes = append(s.Notes, fmt.Sprintf("has %d checkpoint(s)", s.Checkpoints))
		}
		if s.Clustered {
			s.Notes = append(s.Notes, "VM of a failover cluster")
		}
		if s.Replication != "" {
			s.ReplicaMode = v.ReplicaMode
			if isCopy(v.ReplicaMode) {
				s.Notes = append(s.Notes, replicaCopy)
			} else {
				s.Notes = append(s.Notes, "Hyper-V Replica is set up ("+s.Replication+")")
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return Host{Name: r.Host, OS: r.OS}, out, nil
}

func replication(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "disabled", "0":
		return ""
	}
	return s
}

// replicaCopy is said of a VM that is itself the copy: it is off, and what it holds is
// behind the VM that people use.
const replicaCopy = "this is the copy that Hyper-V Replica keeps of a VM on another host: migrate that VM, not this copy"

// isCopy: a VM with this word for its place in a replication is the copy. A host that
// does not say it is asked about nothing.
func isCopy(mode string) bool { return mode != "" && !strings.EqualFold(mode, "Primary") }

// Find returns the one VM whose id or name (any case) is ref. By its id it is
// asked for alone: every reader of this host does that when it starts.
func (c *Client) Find(ctx context.Context, ref string) (VMSummary, error) {
	script := scriptList()
	if IsGUID(ref) {
		script = scriptFind(ref)
	}
	_, vms, err := c.list(ctx, script)
	if err != nil {
		return VMSummary{}, err
	}
	var hit []VMSummary
	for _, v := range vms {
		if strings.EqualFold(v.ID, ref) || strings.EqualFold(v.Name, ref) {
			hit = append(hit, v)
		}
	}
	switch len(hit) {
	case 1:
		return hit[0], nil
	case 0:
		var o psOwner
		if IsGUID(ref) && c.run(ctx, nil, "owner", scriptOwner(ref), &o) == nil && o.Owner != "" {
			return VMSummary{}, platform.NoVM(fmt.Sprintf("hyperv: the VM %s %s: its cluster runs it on %s now", ref, transfer.MovedText, o.Owner))
		}
		return VMSummary{}, platform.NoVM(fmt.Sprintf("hyperv: no VM named %q on this host (hcimig agent --hyperv --list-vms shows names and ids)", ref))
	}
	return VMSummary{}, fmt.Errorf("hyperv: %d VMs are named %q on this host; give its id instead (--list-vms shows the ids)", len(hit), ref)
}

// info reads everything about one VM.
func (c *Client) info(ctx context.Context, tl *trace.Logger, id string) (*psVMInfo, error) {
	if !IsGUID(id) {
		return nil, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var v psVMInfo
	if err := c.run(ctx, tl, "inventory", scriptInventory(id), &v); err != nil {
		return nil, err
	}
	if v.ID == "" {
		return nil, fmt.Errorf("hyperv: VM %s: PowerShell returned no VM", id)
	}
	if bool(v.DynamicMemory) {
		v.most = c.mostSeen(v.ID, v.Assigned, v.Demand)
	}
	v.sys = c.systems(v.Guests)(v.ID)
	for _, g := range v.Guests {
		v.silent = v.silent || strings.EqualFold(g.VM, v.ID) && g.silentLinux()
	}
	return &v, nil
}

func (c *Client) status(ctx context.Context, tl *trace.Logger, id string) (*psStatus, error) {
	var s psStatus
	if err := c.run(ctx, tl, "status", scriptStatus(id), &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Inventory describes a VM without opening it.
func (c *Client) Inventory(ctx context.Context, id string) (*inventory.Machine, error) {
	v, err := c.info(ctx, nil, id)
	if err != nil {
		return nil, err
	}
	m, plans := machine(v)
	m.Notes = append(append(m.Notes, c.spaceNotes(v, plans)...), c.inFileNotes(v, plans)...)
	return m, nil
}

// isRunning: a VM whose disk files Hyper-V has open for writing.
func isRunning(state string) bool {
	switch strings.ToLower(state) {
	case "off", "saved", "offcritical", "savedcritical":
		return false
	}
	return true
}

// diskPlan is one hard disk drive of a VM and whether it is read.
type diskPlan struct {
	d    psDrive
	skip string // why it is not copied ("" = read)
}

// busID: the id of a network card on the bus of the machine inside (VMBus).
var busID = regexp.MustCompile(`(?i)^\{[0-9a-f-]{36}\}$`)

// machine builds the inventory. Pass-through and shared disks are listed in
// the notes and left out of the disks. The boot disk is first: generation 2,
// the first hard disk in the firmware boot order; generation 1, IDE 0:0
// (BIOS boots from the first IDE disk).
func machine(v *psVMInfo) (*inventory.Machine, []diskPlan) {
	gen := int(v.Generation)
	system := v.sys.Name
	if system == "" {
		system = inventory.UnnamedGuest(gen)
	}
	m := &inventory.Machine{Platform: "hyperv", Hostname: v.Name, CPUs: int(v.CPUs), MemoryMB: int64(v.Memory) >> 20,
		Firmware: "bios", AgentInfo: "agentless Hyper-V", OS: system, Kernel: v.sys.Kernel, Tracking: rctTracking(v)}
	if !m.Tracking.Short {
		m.Notes = append(m.Notes, m.Tracking.Why)
	}
	if gen == 2 {
		m.Firmware = "uefi"
		if v.Firmware != nil && strings.EqualFold(v.Firmware.SecureBoot, "On") {
			m.Notes = append(m.Notes, "Secure Boot is on for this VM. It must be off on the new VM: if you create that one yourself, leave Secure Boot off")
		}
	}
	// A virtual TPM is for generation 2 only (and is always version 2.0).
	switch {
	case gen == 1:
		m.TPM = "none"
	case gen == 2 && strings.EqualFold(v.TPM, "on"):
		m.TPM = "2.0"
	case gen == 2 && strings.EqualFold(v.TPM, "off"):
		m.TPM = "none"
	}
	// The firmware of generation 1 has a table of SMBIOS 2.3.
	m.HardwareID = inventory.NewHardwareID(v.BIOSGUID, gen == 1)
	m.Attached = attached(v.HostDevices)
	if gen != 1 && gen != 2 {
		m.Notes = append(m.Notes, fmt.Sprintf("Hyper-V reported generation %d; BIOS firmware assumed", gen))
	}
	if v.sys.Name == "" {
		m.Notes = append(m.Notes, inventory.NotNamed+": Hyper-V has its name only from a guest that runs with the integration service \"Data Exchange\" (Linux: hv_kvp_daemon). The copied disks name it after the first copy")
	}
	if m.MemoryMB == 0 {
		m.Notes = append(m.Notes, "Hyper-V did not say this VM's startup memory: check the memory of the new VM in the settings of this machine")
	}
	if bool(v.DynamicMemory) {
		m.Dynamic = dynamicMemory(v.Memory, v.Maximum, v.most)
		m.MemoryMB = m.Dynamic.Need()
		m.Notes = append(m.Notes, m.Dynamic.Note())
	}
	if bool(v.Clustered) {
		m.Notes = append(m.Notes, "this VM is in a cluster, which can move it to another node. hcimig goes on there by itself when its Hyper-V host agent runs on that node too: install it on every node. The first copy after a move compares whole disks")
	}
	if strings.EqualFold(v.AutoStart, "Start") {
		m.StartsWithHost = true
		m.Notes = append(m.Notes, `this VM starts with its host also when it was off (automatic start action "always start"). A cutover that shuts it down sets this to "nothing" and writes it into the VM's notes; if you shut it down yourself, set it too, or it comes back beside the new VM when the host restarts`)
	}
	switch strings.ToLower(v.ShutdownService) {
	case "off", "nocontact", "lostcommunication":
		m.ShutdownNeeds = `integration service "Operating system shutdown"`
	}
	if bool(v.ClusterRestarts) {
		m.Notes = append(m.Notes, "the cluster takes a shutdown of this VM for a failure and starts it again (its ShutdownAction is 1): for the cutover choose to take the source off the network instead of shutting it down, or set ShutdownAction to 0 before")
	}
	if r := replication(v.Replication); r != "" && isCopy(v.ReplicaMode) {
		m.Notes = append(m.Notes, replicaCopy)
	} else if r != "" {
		m.SecondCopy = "Hyper-V Replica"
		m.Notes = append(m.Notes, "Hyper-V Replica is set up for this VM ("+r+"); the copy reads this VM only, its replica is not touched")
	}
	var foreign []string
	for _, cp := range v.Checkpoints {
		if !strings.HasPrefix(cp.Name, CheckpointPrefix) {
			foreign = append(foreign, fmt.Sprintf("%q", cp.Name))
		}
	}
	if len(foreign) > 0 {
		m.Notes = append(m.Notes, fmt.Sprintf("the VM has %d checkpoint(s) (%s): the current state is copied through the checkpoint chain; the checkpoints themselves are not", len(foreign), strings.Join(foreign, ", ")))
	}

	var plans []diskPlan
	bootSlot := ""
	if gen == 2 && v.Firmware != nil {
		for _, b := range v.Firmware.Boot {
			if b.CT != "" && (strings.EqualFold(b.Type, "Drive") || strings.EqualFold(b.Type, "File")) && !strings.HasSuffix(strings.ToLower(b.Path), ".iso") {
				bootSlot = psDrive{CT: b.CT, CN: b.CN, CL: b.CL}.slot()
				break
			}
		}
	}
	if gen != 2 {
		bootSlot = "IDE 0:0"
	}
	for _, d := range v.Disks {
		p := diskPlan{d: d}
		switch {
		case d.passthrough():
			p.skip = fmt.Sprintf("pass-through physical disk %d", d.DiskNum.V)
		case d.shared():
			p.skip = "shared virtual disk (shared VHDX or VHD Set)"
		case d.Path == "":
			p.skip = "no virtual disk file"
		case d.away():
			p.skip = "its file cannot be opened from this host"
		case d.VHDError != "":
			p.skip = "Get-VHD failed: " + d.VHDError
		}
		if p.skip != "" {
			m.Notes = append(m.Notes, fmt.Sprintf("disk %s (%s) is not copied: %s", d.slot(), d.Path, p.skip))
		}
		plans = append(plans, p)
	}
	if bool(v.FC) {
		m.Notes = append(m.Notes, "the VM has a virtual Fibre Channel adapter: disks that it reaches through it are not copied, because its host cannot read them. Look inside the VM whether it has such disks; if so, migrate it with the agent inside it, which reads them")
	}
	sort.SliceStable(plans, func(i, j int) bool { return slotLess(plans[i].d, plans[j].d) })
	var disks, cards []inventory.Limit
	for _, p := range plans {
		if p.skip != "" {
			continue
		}
		d := p.d
		ss := int(d.LSS)
		if ss != 512 && ss != 4096 {
			ss = 512
		}
		m.Disks = append(m.Disks, inventory.Disk{Name: "Hard disk " + d.slot(), Path: d.Path, Ident: d.ident(), Size: int64(d.Size), SectorSize: ss,
			Bus: strings.ToLower(d.CT), Model: strings.TrimSpace(d.Format + " " + d.Type), Boot: d.slot() == bootSlot})
		disks = inventory.AddLimit(disks, inventory.Limit{Of: "disk", Name: "Hard disk " + d.slot(), Max: int64(d.MaxIOPS), Min: int64(d.MinIOPS), Unit: "IOPS"})
	}
	if gen != 2 && len(m.Disks) > 0 {
		hasBoot := false
		for _, d := range m.Disks {
			hasBoot = hasBoot || d.Boot
		}
		if !hasBoot && strings.HasPrefix(m.Disks[0].Name, "Hard disk IDE") {
			m.Disks[0].Boot = true // the first IDE disk, as the BIOS would
		}
	}
	m.Disks = inventory.OrderBootFirst(m.Disks)
	if len(m.Disks) == 0 {
		m.Notes = append(m.Notes, "no virtual disk of this VM can be copied")
	}
	for _, n := range v.NICs {
		seat := ""
		if busID.MatchString(n.Bus) {
			seat = "vmbus:" + strings.ToLower(n.Bus)
		}
		m.NICs = append(m.NICs, inventory.NIC{Name: n.Name, MAC: formatMAC(n.MAC), Network: n.network(), Carries: n.carries(), Seat: seat, Seen: inventory.SeenAddrs(n.IPs...)})
		cards = inventory.AddLimit(cards, inventory.Limit{Of: "card", Name: n.Name, Max: mbits(n.MaxBits), Min: mbits(n.MinBits), Unit: "Mbit/s"})
	}
	cpu := inventory.Limit{Of: "cpu", Min: int64(v.CPUMin), Unit: "%"}
	if v.CPUMax < 100 {
		cpu.Max = int64(v.CPUMax)
	}
	if v.CPUWeight > 0 && v.CPUWeight != 100 {
		cpu.Shares = fmt.Sprint(int64(v.CPUWeight))
	}
	m.Limits = append(append(inventory.AddLimit(nil, cpu), disks...), cards...)
	return m, plans
}

// mbits: bits in a second as megabits, a started one counted whole.
func mbits(b num) int64 { return (int64(b) + 999999) / 1000000 }

func slotLess(a, b psDrive) bool {
	ra, rb := ctRank(a.CT), ctRank(b.CT)
	if ra != rb {
		return ra < rb
	}
	if a.CN != b.CN {
		return a.CN < b.CN
	}
	return a.CL < b.CL
}

func ctRank(ct string) int {
	if strings.EqualFold(ct, "IDE") {
		return 0
	}
	return 1
}

// formatMAC turns Hyper-V's "00155D010203" into "00:15:5d:01:02:03".
func formatMAC(s string) string {
	s = strings.ToLower(strings.NewReplacer("-", "", ":", "").Replace(strings.TrimSpace(s)))
	if len(s) != 12 {
		return s
	}
	var b strings.Builder
	for i := 0; i < 12; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(s[i : i+2])
	}
	return b.String()
}

// ErrStartedDuringRead is returned by Session.Close when a VM that was off
// was started while its disks were read: the copy is not consistent.
var ErrStartedDuringRead = errors.New("hyperv: the VM was started while its disks were being read; this copy is not consistent, run the pass again")

// AutoStart is what a shutdown or a start did with a VM's setting to start
// with its host also when it was off.
type AutoStart struct {
	Changed bool   // a shutdown: "always start" became "nothing"; a start: the way back
	Err     string // why it could not be changed
}

type psPower struct {
	State   string `json:"state"`
	Auto    string `json:"auto"`
	AutoErr string `json:"auto_error"`
	Late    string `json:"late"`
}

func (p psPower) auto() AutoStart { return AutoStart{Changed: p.Auto != "", Err: p.AutoErr} }

// Shutdown shuts the guest down (integration services) and waits until the
// VM is off. A VM that would start again with its host does not any more. An
// error is platform.NotAsked where the guest knows nothing of it.
func (c *Client) Shutdown(ctx context.Context, id string) (AutoStart, error) {
	if !IsGUID(id) {
		return AutoStart{}, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var st psPower
	if err := c.run(ctx, nil, "shutdown", scriptShutdown(id), &st); errors.Is(err, errNoAnswer) {
		return AutoStart{}, err
	} else if err != nil {
		return AutoStart{}, platform.NotAsked{Err: err}
	}
	if isRunning(st.State) {
		said := ""
		if st.Late != "" {
			said = " (" + st.Late + ")"
		}
		return AutoStart{}, fmt.Errorf("hyperv: the VM is still %s after the shutdown request%s", st.State, said)
	}
	return st.auto(), nil
}

// StaysOff is the part of Shutdown for a VM that is off already: it does not start
// with its host any more. One that runs is left as it is.
func (c *Client) StaysOff(ctx context.Context, id string) (AutoStart, error) {
	return c.autoStart(ctx, "stays-off", id, scriptStaysOff)
}

// WorksAgain is the part of Start for a VM that runs already: its automatic start is
// as before the shutdown again.
func (c *Client) WorksAgain(ctx context.Context, id string) (AutoStart, error) {
	return c.autoStart(ctx, "works-again", id, scriptWorksAgain)
}

func (c *Client) autoStart(ctx context.Context, what, id string, script func(string) string) (AutoStart, error) {
	if !IsGUID(id) {
		return AutoStart{}, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var st psPower
	if err := c.run(ctx, nil, what, script(id), &st); err != nil {
		return AutoStart{}, err
	}
	return st.auto(), nil
}

// IsOff says whether the VM is off right now (not saved, not paused).
func (c *Client) IsOff(ctx context.Context, id string) (bool, error) {
	if !IsGUID(id) {
		return false, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	st, err := c.status(ctx, nil, id)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(st.State, "Off"), nil
}

// Look is what Hyper-V says of a VM right now: its state, since when it
// runs (now less its Uptime; nil when it is off) and its network adapters
// that are on a virtual switch.
type Look struct {
	State   string
	Since   *time.Time
	CardsOn []string
}

// LookAt reads a VM's state, uptime and connected adapters in one script.
func (c *Client) LookAt(ctx context.Context, id string) (*Look, error) {
	if !IsGUID(id) {
		return nil, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var out struct {
		State   string       `json:"state"`
		Uptime  int64        `json:"uptime_s"`
		CardsOn list[string] `json:"cards_on"`
	}
	if err := c.run(ctx, nil, "look", scriptLook(id), &out); err != nil {
		return nil, err
	}
	l := &Look{State: out.State, CardsOn: out.CardsOn}
	if !strings.EqualFold(out.State, "Off") && out.Uptime > 0 {
		t := time.Now().Add(-time.Duration(out.Uptime) * time.Second).UTC()
		l.Since = &t
	}
	return l, nil
}

// CutPower cuts the power of a VM. cut: that is why it is off; false: it had
// gone off by itself.
func (c *Client) CutPower(ctx context.Context, id string) (cut bool, err error) {
	if !IsGUID(id) {
		return false, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var st struct {
		State string `json:"state"`
		Cut   bool   `json:"cut"`
	}
	if err := c.run(ctx, nil, "turn-off", scriptTurnOff(id), &st); err != nil {
		return false, err
	}
	if isRunning(st.State) {
		return false, fmt.Errorf("hyperv: the VM is still %s after its power was cut", st.State)
	}
	return st.Cut, nil
}

// vmWrote is the count of a VM's writes as it was read last.
type vmWrote struct {
	id string
	n  float64
	at time.Time
}

// Load is what Hyper-V shows of a VM's work. Its count of writes only goes up:
// there is a figure from the second look on.
func (c *Client) Load(ctx context.Context, id string) (platform.Load, error) {
	l := platform.NoLoad
	if !IsGUID(id) {
		return l, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var v struct {
		CPUs  int      `json:"cpus"`
		Usage *float64 `json:"usage"`
		Wrote *float64 `json:"wrote"`
	}
	if err := c.run(ctx, nil, "load", scriptLoad(id), &v); err != nil {
		return l, err
	}
	if l.Of = v.CPUs; v.Usage != nil {
		l.CPUs = *v.Usage / 100 * float64(v.CPUs)
	}
	if v.Wrote != nil {
		now := vmWrote{id, *v.Wrote, time.Now()}
		was, _ := c.wrote.Swap(now).(vmWrote)
		if s := now.at.Sub(was.at).Seconds(); was.id == id && now.n >= was.n && s > 0 {
			l.Writes = (now.n - was.n) / s
		}
	}
	return l, nil
}

// Start starts a VM that is off and waits until Hyper-V calls it running:
// for a source that was shut down before a final copy whose cutover then
// did not happen. Its automatic start is as before the shutdown again.
func (c *Client) Start(ctx context.Context, id string) (AutoStart, error) {
	if !IsGUID(id) {
		return AutoStart{}, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var st psPower
	if err := c.run(ctx, nil, "start", scriptStart(id), &st); err != nil {
		return AutoStart{}, err
	}
	if !isRunning(st.State) {
		return st.auto(), fmt.Errorf("hyperv: the VM is still %s after the start request", st.State)
	}
	return st.auto(), nil
}

// WasConnected is where one network adapter of a VM was connected before
// DisconnectNICs.
type WasConnected struct {
	ID     string `json:"id,omitempty"` // the adapter's own id in Hyper-V: what ReconnectNICs finds it by
	Name   string `json:"name"`
	Switch string `json:"switch"`
	MAC    string `json:"mac"`
	VLAN   string `json:"vlan"`
}

func (w WasConnected) String() string {
	s := fmt.Sprintf("%s was on virtual switch %q", w.Name, w.Switch)
	if w.VLAN != "" {
		s += " VLAN " + w.VLAN
	}
	return s
}

// DisconnectNICs takes a VM off the network without stopping it: every
// network adapter is disconnected from its virtual switch. Where each was
// connected is returned, and written into the VM's notes first (noted says
// whether that worked), so that nobody has to remember it to go back. With an
// error what was done is taken back, and it returns none, or, when Hyper-V
// refused that too, the adapters that may still be off.
func (c *Client) DisconnectNICs(ctx context.Context, id string) (was []WasConnected, noted bool, err error) {
	if !IsGUID(id) {
		return nil, false, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var out struct {
		Was    []WasConnected `json:"was"`
		Noted  bool           `json:"noted"`
		Failed string         `json:"failed"`
	}
	if err := c.run(ctx, nil, "disconnect", scriptDisconnect(id), &out); err != nil {
		return nil, false, err
	}
	if out.Failed == "" {
		return out.Was, out.Noted, nil
	}
	now := "Every adapter is as it was before"
	switch {
	case len(out.Was) > 0:
		now = "Look at the VM's adapters in Hyper-V Manager"
	case out.Noted:
		now += "; only hcimig's line in the VM's notes, which calls them disconnected, could not be taken out"
	}
	return out.Was, out.Noted, fmt.Errorf("hyperv: a network adapter could not be disconnected: %s. %s", strings.TrimRight(out.Failed, ". \r\n"), now)
}

// ReconnectNICs connects the adapters DisconnectNICs took off their
// virtual switches to those switches again, and no other: the way back
// when the cutover a VM was taken off the network for did not happen. It
// returns what it connected. An adapter that could not be connected is an
// error that names it; the others are connected all the same.
func (c *Client) ReconnectNICs(ctx context.Context, id string, was []WasConnected) (done []string, err error) {
	if !IsGUID(id) {
		return nil, fmt.Errorf("hyperv: %q is not a VM id", id)
	}
	var w []WasConnected
	for _, x := range was {
		if x.ID != "" && x.Switch != "" {
			w = append(w, x)
		}
	}
	if len(w) == 0 {
		return nil, nil
	}
	var out struct {
		Done   []string `json:"done"`
		Failed []string `json:"failed"`
	}
	if err := c.run(ctx, nil, "reconnect", scriptReconnect(id, w), &out); err != nil {
		return nil, err
	}
	if len(out.Failed) > 0 {
		return out.Done, fmt.Errorf("hyperv: not connected again: %s", strings.Join(out.Failed, "; "))
	}
	return out.Done, nil
}
