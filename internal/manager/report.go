package manager

// The migration report: one page a person can keep, print or send to the
// owner of the machines. It says, per machine, what was migrated from where
// to where, every copy with its numbers, how long the cutover took, what
// was changed in the copied system, and what is left to do. It is made from
// what the manager recorded (jobs, passes, the adaptation's own output);
// nothing in it is estimated.
//
//	GET /api/migration-report                 every machine, HTML (prints well)
//	GET /api/migration-report?job=<id>        one machine
//	GET /api/migration-report?format=csv      one line per machine, for a spreadsheet
//	GET /api/migration-report?lang=th         Thai (default: English)
//	GET /api/migration-report?tz=420          times in the reader's zone (minutes east of UTC; default: the manager's)
//	GET /api/migration-report?customer=NAME   whose machines these are (default: the name set in Settings)
//	GET /api/migration-report?wave=W          the machines of one wave; app_group=G: of one application group
//	GET /api/migration-report?full=1          every machine with its own page (default for several machines: the
//	                                          first page, the list, and a page for each machine that is not closed)
//
// The page itself is reportpage.go (what it states) and reporthtml.go (how
// it looks).

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// reportCopy is one pass in the report.
type reportCopy struct {
	No       int
	Start    time.Time
	Seconds  float64
	Final    bool
	Result   string // ok | failed | stopped (by a person) | paused (by the manager, to wait its turn)
	Compared int64
	Free     int64 // of these, not read: free space, page files and the like
	// NotRead, Written: a copy that read only what was written since the
	// copy before (Written) and did not read the rest again (NotRead).
	NotRead, Written, Checked int64
	Named                     int64 // what the source's record named (Pass.Named); Written: what was read for it
	Whole                     int64
	WholeDisks                int
	// Why: for a copy after the first that compared every block, why it
	// did (record-wrong | verify | audit | no-record | all). A report read
	// "copy, 106 GiB, 9 min" next to "copy, 2 min" with nothing said
	// (the lab, 2026-12-05).
	Why      string
	Changed  int64
	Wire     int64
	ReadErrs int64
	Retry    int
	Note     string // the error, or "not read again"
}

// reportMachine is one job in the report.
type reportMachine struct {
	ID, Name, State, Detail string
	Wave                    string
	// AppGroup, AppTier: its application group and its place in the
	// group's start order (appgroup.go).
	AppGroup string
	AppTier  int
	Created  time.Time

	// Source
	Source, Platform, OS, Kernel, Firmware, Via string
	SourceKnown                                 bool
	OnSangfor                                   bool // the source already runs on Sangfor's platform
	CPUs                                        int
	MemoryMB                                    int64
	Disks                                       []string // "sda 60.0 GiB"
	NICs                                        []string // "ens160 00:50:... 192.0.2.10/24"
	DiskBytes                                   int64

	// New VM
	Destination, Driver, Network, Storage string
	// Through SCP: the resource pool, tenant and VM group it goes into, and
	// how the hand-over stands (waiting | running | done | failed).
	Pool, Tenant, VMGroup, Handover string
	HandoverAt                      time.Time
	VMName, VMID                    string
	VMMACs                          []string
	NewVMAddr                       *NewVMAddr // its address changed while it was copied to
	Bus                             string     // virtio | ide | "" (not cut over)
	// NIC: the model of the network cards after the cutover (virtio,
	// e1000, ...) and why (Job.NICWhy); "" = not cut over, or a VM a
	// person operates.
	NIC, NICWhy string

	// Options
	Freeze, Shutdown, Start, KeepMAC, KeepAgent, HasAgent, VirtioOff bool
	// FreezeNA: hcimig cannot pause this kind of source (winsource.go).
	FreezeNA bool
	// A Windows machine read by its agent: the shadow copies its last copy
	// was read from, the services chosen to be stopped before the final
	// copy, and those that are left stopped on the source after the cutover.
	Shadow *ShadowNote
	// FinalLive: volumes the final copy read without a shadow copy
	// (shadowlive.go); Live: the last regular copy did, and whether a
	// person confirmed going on as it is.
	FinalLive []string
	Live      *ShadowLive
	// Moment: the one moment the final copy of a running Linux machine shows
	// (onemoment.go; nil: none was looked for); MomentWord: a person's word to
	// cut over without one.
	Moment      *transfer.Moment
	MomentWord  *MomentNote
	StopSvc     []string
	SvcLeftStop []string
	SourceAfter string // keep | disconnect | shutdown
	Schedule    int

	// Numbers
	Copies      []reportCopy
	CopySeconds float64
	Wire        int64
	Changed     int64
	FirstCopy   time.Time
	CutoverAt   time.Time // when the new VM was switched to its own disk
	// CutoverEnd: when its cutover ended (the new VM started): later than
	// CutoverAt by the wait for its application group.
	CutoverEnd time.Time
	// RanOn: how long the source ran on after its final copy (moments.go).
	RanOn *RanOn
	// PausedSecs: how long its writes were paused for the final copy, the
	// figure the group report shows (pausedSecs; 0: not known).
	PausedSecs float64
	// SrcIdle: the source's own system did not run: the machine was started
	// from the boot image ("boot"), or the source is a disk image file
	// ("file"). "" = a machine at work, or one that was off.
	SrcIdle string
	// ToolsFailed: their install inside the new VM reported that it failed.
	ToolsFailed bool
	// ToolsInstalling: the platform's tools are being installed in the new
	// VM by itself (scheduled at the cutover, no last word yet).
	ToolsInstalling bool
	CutoverSecs     float64
	HeldSecs        float64 // how long the cutover waited for a person (Pass.Held): not in CutoverSecs
	AwaySecs        float64 // how long its users were without the machine (Pass.Away)
	// Problem: what holds up a machine that is not cut over, in words, when
	// the list of machines counts it among the problems (a source or a new
	// VM that does not report): a person's turn, also in a wave's report.
	Problem string
	// SrcPower: the source VM's power as its platform last listed it
	// ("poweredOff", "stopped", ...; "" = not known).
	SrcPower string
	// LeftOut: the source's disks this migration does not copy (Disks to
	// copy), by name and size. RolesLooked: whether anything looked for
	// the machine's roles (none found is then said, not left empty).
	// LeftLater: those of LeftOut that were added to the source after the
	// migration was set up (not left out by a choice).
	LeftOut   []string
	LeftLater map[string]bool
	// Unused: the new VM's disks no copy writes (Job.UnusedDisks), by size.
	Unused      []string
	RolesLooked bool
	// A cutover that a person took back: when it was, how long it took.
	// CutoverAt stays empty for it (the machine is not cut over now).
	BackCutAt   time.Time
	BackCutSecs float64
	BackBus     string // the new VM's disk type at that cutover
	Done        bool
	// The latest copy that compared every block (a verify): when, how much
	// it compared and how much differed and was written again.
	Verified       time.Time
	VerifyCompared int64
	VerifyRepaired int64
	// Unreadable: source ranges a copy could not read, and whether the
	// operator chose to cut over with zeros there (unreadable.go).
	Unreadable *UnreadableNote `json:"unreadable,omitempty"`
	// Roles: what the machine was found to be where that decides how it
	// may be migrated (roles.go), each as "label: evidence". RoleAccepted:
	// a person chose to cut over a domain controller as it was.
	Roles        []string
	RoleNames    string // the labels alone, for the CSV
	RoleAccepted bool
	// RolesBlind: the look could not read the system, it is encrypted
	// (Job.RolesBlind); RolesBlindNeed: a rule for such machines would have
	// changed the cutover as it is set up (said under what needs you).
	RolesBlind     string
	RolesBlindNeed bool

	Tools string // running | installed (the guest's own report) | waiting | not-known | vm-gone | missing | unknown (older jobs) | scheduled | ""
	// OldTools: the OLD platform's guest tools found in the new system and
	// what became of each (oldtools.go). OldToolsSaid: the adaptation of
	// the final copy said what it found (an image older than this, and a
	// system that was not adapted, say nothing).
	OldTools     []OldTool
	OldToolsSaid bool
	Adaptation   []string
	Warnings     []string
	AgentCopy    string
	ListWrong    bool
	NotAdapted   string // see Job.NotAdapted
	// BitLocker: volumes the agent inside Windows copied decrypted
	// (Job.BitLockerAgent): BitLocker is to be turned on again.
	BitLocker []string
	// Encrypted: the source's encrypted volumes as its inventory names
	// them ("Hard disk 0:0 (BitLocker, partition 3)"); a reader through the
	// platform knows them from its first copy on.
	Encrypted []string
	IDEHidden int // see Job.IDEHidden
	DiskCount int // disks of the new VM
	Record    []string
	FinalNo   int          // number of the final copy that ended the migration
	Steps     []reportStep // the cutover's steps (reportSteps)
	// Handoff: the hand-off record (handoff.go): the source's ids, every
	// card of both machines, what people wrote about the VM. nil for a
	// machine archived before the record existed.
	Handoff *Handoff

	// What the page since 2026-12-10 (reportpage.go) states, each with what
	// it rests on. All of it is the job's own record; nothing is guessed.
	Check *AfterCheck // the check after the cutover (aftercheck.go); nil = none was made
	Back  *WentBack   // a person went back after the cutover (goback.go) and nothing was started since
	// RanOutside: the source, off for the final copy, was seen running (or
	// on the network) after it, started outside hcimig (Job.SrcStarted).
	// RanOffAfter: it went off only after that copy.
	RanOutside  *SrcStarted
	RanOffAfter bool
	FinalOK     bool // its final copy ended well (also when the cutover then waits for a person)
	FinalStart  time.Time
	AdaptWarn   []string // the adaptation's own warnings (they are in Warnings too)
	// The look for the source's address on the new VM's network before the
	// start (addrcheck.go): how it is set (hold | warn | off), what the look
	// of the final copy found (addrlook's verdict; "" = no look) and its
	// result as the boot image wrote it.
	AddrMode, AddrLook, AddrFound string
	// Hold: the cutover waits for a person (address | hook | group | source).
	Hold, HoldText string
	// HoldLate: it waits for its source, which is off by now but worked on
	// for too long after the final copy (SourceHold.TooLate).
	HoldLate bool
	// Unsure: the new VM was started without knowing that the source is off
	// (Job.SrcUnsure).
	Unsure     *SrcUnsure
	FailedStep string
	RoleOff    []string // roles whose source has to be off before the final copy (a domain controller), by label
	RoleAsk    []string // roles whose application team has to say that they work, by label
	Licence    string   // the licence service found on it, by label
	SvcHeard   bool     // the source said which services it stopped
	SvcStopped []string
	StartedBy  string // who ordered the cutover (Job.CutoverBy)
	// The row of the imported list this machine was planned from (plan.go).
	PlanList, PlanKey, PlanOwner string
	// RecordLines: the lines of the record in all; Record holds the first
	// and the last reportRecordEnds of them.
	RecordLines int
	// Trail: what the stored steps say after the final copy began
	// (reportTrail), read when a report is made and not under the manager's
	// lock; TrailRead: they were read (a machine whose steps are no longer
	// kept says "not known" where a line rests on them).
	Trail     []reportFact
	TrailRead bool
	mark      string // changes when the job's record does (the trail cache)
}

// reportRecordEnds: the lines of the record a report prints from each end.
const reportRecordEnds = 15

// reportData builds the report's content. m.mu held by the caller.
// reportOf is one job's part of the report. m.mu held.
func (m *Manager) reportOf(j *Job) *reportMachine {
	r := &reportMachine{ID: j.ID, Name: j.Name, State: j.State, Detail: j.Detail, Created: j.Created, Wave: j.Wave, AppGroup: j.AppGroup, AppTier: j.AppTier,
		Destination: j.Destination, Freeze: j.Freeze, Shutdown: cutAfter(j) == "shutdown", SourceAfter: cutAfter(j), Start: j.StartDest, KeepMAC: j.KeepMAC,
		KeepAgent: j.KeepAgent, Schedule: j.IntervalMin, VirtioOff: j.Params["virtio"] == "off", Done: j.State == "done",
		Tools: j.Tools, ListWrong: j.NoAlloc, NotAdapted: j.NotAdapted, IDEHidden: j.IDEHidden, BitLocker: j.BitLockerAgent}
	r.Handoff = m.handoffOf(j)
	if a := j.NewVMAddr; a != nil {
		c := *a
		r.NewVMAddr = &c
	}
	r.FailedStep, r.StartedBy, r.AddrMode, r.mark = j.FailedStep, j.CutoverBy, m.addrMode(j), fmt.Sprint(j.PassNo, "/", j.logN, "/", j.State)
	r.SvcHeard, r.SvcStopped = j.SrcSvcHeard, j.SrcSvcStopped
	if j.RanOn != nil {
		ro := *j.RanOn
		r.RanOn = &ro
	}
	if j.Freeze {
		r.PausedSecs = pausedSecs(j)
	}
	if !r.SvcHeard && (j.SvcFinalHeard || len(j.SvcLeftStopped) > 0) {
		// The cutover is done: what the source said it stopped is kept as
		// the services left stopped (srcServicesTick). A record from before
		// SvcFinalHeard has only that list, which the source's word made.
		r.SvcHeard, r.SvcStopped = true, j.SvcLeftStopped
	}
	if s := j.SrcStarted; s != nil {
		// It ran after the final copy, started outside hcimig (srclook.go).
		ss := *s
		r.RanOutside, r.RanOffAfter = &ss, j.SrcOffFinal == ""
	}
	if u := j.SrcUnsure; u != nil {
		uu := *u
		r.Unsure = &uu
	}
	if b := j.Back; b != nil && j.State == "failed" && j.FailedStep == stepGoBack {
		bb := *b
		r.Back = &bb
	}
	if c := j.Check; c != nil {
		// Without the row that carries the report's own verdict
		// (verdict.go): the report works it out from its statements.
		r.Check = checkWithoutReport(c)
		r.Check.Rows = append([]CheckRow(nil), r.Check.Rows...)
	}
	if p := j.Plan; p != nil {
		r.PlanList, r.PlanKey, r.PlanOwner = p.List, p.Key, p.Owner
	}
	switch {
	case j.SourceHold != nil && j.SourceHold.Why == "address":
		r.Hold = "address"
	case j.SourceHold != nil && j.SourceHold.Why == "adapt":
		r.Hold = "adapt"
	case j.SourceHold != nil && j.SourceHold.Why == holdServices:
		r.Hold = "services"
	case j.SourceHold != nil:
		r.Hold, r.HoldLate = "source", j.SourceHold.TooLate != nil
	case j.HookHold != nil:
		r.Hold, r.HoldText = "hook", strings.TrimSpace(j.HookHold.Point+": "+j.HookHold.Why+" "+j.HookHold.Answer)
	case j.GroupWait != nil:
		r.Hold = "group"
	}
	if j.Spec != nil {
		r.DiskCount = len(j.Spec.DiskMB)
	}
	if n := len(j.Passes); n > 0 && j.Passes[n-1].Tools && j.Tools == "waiting" && toolsInstalling(j) {
		// Not something to do by hand yet: the install runs, or is about
		// to (the lab, 2026-12-11: the report asked for it while it ran).
		r.ToolsInstalling = true
	}
	if tr := j.ToolsReport; tr != nil {
		r.ToolsFailed = tr.Event == "failed" || tr.Event == "gave-up"
	}
	if tr := j.ToolsReport; tr != nil && tr.Event == "ok" && r.Tools != "running" {
		// The platform has not said (or cannot say) that the tools run,
		// but the install inside the new VM reported its own success:
		// not something left to do (the lab, 2026-12-05).
		r.Tools = "installed"
	}
	r.Shadow, r.StopSvc, r.SvcLeftStop = j.Shadow, stopServices(j), svcLeftOnSource(j)
	r.FinalLive = append([]string(nil), finalLive(j)...)
	if l := j.ShadowLive; l != nil {
		lc := *l
		r.Live = &lc
	}
	if mm := finalMoment(j); mm != nil {
		c := *mm
		r.Moment = &c
	}
	if n := j.OneMoment; n != nil && n.AcceptedAt != nil {
		c := *n
		r.MomentWord = &c
	}
	for _, b := range j.UnusedDisks {
		r.Unused = append(r.Unused, transfer.Human(b))
	}
	if n := m.Nodes[j.SourceNode]; n != nil {
		r.Source, r.Via, r.HasAgent = n.Name, n.Via, n.AgentFiles != nil
		r.FreezeNA = !j.Freeze && freezeIdle(n)
		if mc := jobMachine(j, n.Machine); mc != nil {
			r.SourceKnown, r.OnSangfor = true, onSangfor(mc)
			r.Platform, r.OS, r.Kernel, r.Firmware, r.CPUs, r.MemoryMB = mc.Platform, mc.OS, mc.Kernel, mc.Firmware, mc.CPUs, mc.MemoryMB
			if mc.BootImage {
				r.SrcIdle = "boot"
			} else if mc.Platform == "image" {
				r.SrcIdle = "file"
			}
			if os := adaptedOS(j); os != "" && platform.IsAgentless(mc.Platform) {
				// What the cutover's adaptation found in the guest names it,
				// as a look at the copied disks does (guestos.go).
				r.OS = os
			}
			copied, left := diskSplit(j, mc) // as at the cutover, once it started
			for _, d := range left {
				t := d.Name + " " + transfer.Human(d.Bytes)
				r.LeftOut = append(r.LeftOut, t)
				if d.Later {
					if r.LeftLater == nil {
						r.LeftLater = map[string]bool{}
					}
					r.LeftLater[t] = true
				}
			}
			for _, d := range copied {
				r.Disks = append(r.Disks, d.Name+" "+transfer.Human(d.Bytes))
				r.DiskBytes += d.Bytes
			}
			for _, d := range mc.Disks {
				if d.Encrypted != "" && (len(j.Disks) == 0 || containsFold(j.Disks, d.Name)) {
					r.Encrypted = append(r.Encrypted, d.Name+" ("+d.Encrypted+")")
				}
			}
			addrs, rest := m.srcCardAddrs(j, mc)
			for i, c := range mc.NICs {
				r.NICs = append(r.NICs, strings.TrimSpace(c.Name+" "+c.MAC+" "+strings.Join(addrs[i], ", ")))
			}
			if len(rest) > 0 {
				r.NICs = append(r.NICs, strings.Join(rest, ", "))
			}
		}
	}
	if s := j.Spec; s != nil {
		if r.Source == "" {
			r.Source = s.Name
		}
		if !r.SourceKnown {
			r.OS, r.Firmware, r.CPUs, r.MemoryMB = s.OS, s.Firmware, s.CPUs, s.MemoryMB
			for i, mb := range s.DiskMB {
				r.Disks = append(r.Disks, fmt.Sprintf("disk %d %s", i+1, transfer.Human(mb<<20)))
				r.DiskBytes += mb << 20
			}
		}
		r.Storage = s.Storage
	}
	if d := m.Dests[j.Destination]; d != nil {
		r.Driver = d.Driver
		r.Network = d.Params["network"]
		if r.Storage == "" {
			r.Storage = d.Params["storage"]
		}
	}
	if mw := j.Made; mw != nil && j.VM != nil {
		// What the VM was made with, not the destination's setting of today.
		if mw.Storage != "" {
			r.Storage = mw.Storage
		}
		var nets []string
		for _, n := range mw.Networks {
			if n != "" && !contains(nets, n) {
				nets = append(nets, n)
			}
		}
		if len(nets) > 0 {
			r.Network = strings.Join(nets, ", ")
		}
	}
	if t := j.Target; t != nil && t.Pool != "" {
		r.Pool, r.Tenant, r.VMGroup = orText(t.PoolName, t.Pool), orText(t.TenantName, t.Tenant), orText(t.GroupName, t.Group)
		r.Handover = "waiting"
		if h := j.SCP; h != nil {
			r.Handover = orText(h.State, "waiting")
			if h.At != nil {
				r.HandoverAt = *h.At
			}
		}
	}
	if j.VM != nil {
		r.VMName, r.VMID, r.VMMACs = j.VM.Name, j.VM.ID, j.VM.MACs
	}
	r.NIC, r.NICWhy = j.NICAfter, j.NICWhy
	wrongSeen := false
	for i, p := range j.Passes {
		c := reportCopy{No: j.PassNo - len(j.Passes) + i + 1, Start: p.Start, Seconds: p.Seconds, Final: p.Final, Compared: p.Compared,
			Free: p.FSFree + p.FSFiles, Changed: p.Changed, Wire: p.Wire, ReadErrs: p.ReadErrs, Retry: p.Retry, Result: "ok"}
		switch {
		case p.Stopped && p.Paused:
			// Ended by the manager to wait its turn (pace.go, a cutover
			// that goes first), not by a person (the lab, release 143:
			// the report said "stopped by a person").
			c.Result = "paused"
		case p.Stopped:
			c.Result = "stopped"
		case !p.OK:
			c.Result, c.Note = "failed", trace.Redact(p.Error)
		case p.Unchanged:
			c.Note = "unchanged"
		case p.NotRead > 0:
			// Read only what the source's record said was written: said,
			// so that "Compared" (the whole disks) is not taken for what
			// was read (the lab, 2026-12-05).
			c.NotRead, c.Written, c.Checked, c.Named = p.NotRead, p.readForWritten(), p.Checked, p.Named
			c.Whole, c.WholeDisks = p.Whole, p.WholeDisks
		case p.ReportWrong:
			c.Why = "record-wrong"
		case p.Rehash:
			c.Why = "verify"
		case p.Audit:
			c.Why = "audit"
		case wrongSeen:
			c.Why = "no-record"
		case c.No > 1:
			c.Why = "all"
		}
		wrongSeen = wrongSeen || p.ReportWrong
		r.Copies = append(r.Copies, c)
		r.CopySeconds += p.Seconds
		r.Wire += p.Wire
		r.Changed += p.Changed
		if r.FirstCopy.IsZero() {
			r.FirstCopy = p.Start
		}
		if p.Rehash && p.OK && !p.Stopped {
			r.Verified, r.VerifyCompared, r.VerifyRepaired = p.Start, p.Compared, p.Changed
		}
		if p.Final && p.OK && p.GivenUp && r.Back != nil {
			r.BackCutSecs, r.HeldSecs = p.Cutover, p.Held
			r.BackBus = "ide"
			if p.Virtio && !r.VirtioOff {
				r.BackBus = "virtio"
			}
			r.BackCutAt = p.Start.Add(time.Duration(p.Cutover * float64(time.Second)))
			if p.Cutover == 0 {
				r.BackCutAt = p.Start.Add(time.Duration(p.Seconds * float64(time.Second)))
			}
		}
		if p.Final && p.OK && r.Done {
			r.FinalNo = c.No
			r.CutoverSecs, r.HeldSecs, r.AwaySecs = p.Cutover, p.Held, p.Away
			r.CutoverAt = p.Start.Add(time.Duration(p.Cutover * float64(time.Second)))
			if j.CutoverAsked != nil && p.Cutover == 0 {
				r.CutoverAt = p.Start.Add(time.Duration(p.Seconds * float64(time.Second)))
			}
			r.CutoverEnd = r.CutoverAt
			if p.Ended != nil && p.Ended.After(r.CutoverEnd) {
				r.CutoverEnd = *p.Ended
			}
			r.Bus = "ide"
			if p.Virtio && !r.VirtioOff {
				r.Bus = "virtio"
			}
			if r.Tools == "" && p.Tools {
				r.Tools = "scheduled"
			}
			r.OldToolsSaid, r.OldTools = p.OldTools != "", append([]OldTool(nil), j.OldTools...)
			// What the adaptation said is this final copy's alone: an
			// earlier cutover that was gone back from or given up adapted
			// a system that is not the one that runs. The lab, release
			// 144: four warnings of such cutovers made a clean one end in
			// "look at the new VM".
			r.Warnings, r.Adaptation = nil, nil
			for _, l := range strings.Split(p.Finalize, "\n") {
				l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "[finalize]"))
				switch {
				case strings.HasPrefix(l, "WARN:"):
					r.Warnings = append(r.Warnings, strings.TrimSpace(strings.TrimPrefix(l, "WARN:")))
				case strings.HasPrefix(l, "RESULT "):
					r.Adaptation = append(r.Adaptation, strings.TrimPrefix(l, "RESULT "))
				}
			}
		}
	}
	if n := len(j.Passes); n > 0 && j.Passes[n-1].Final && j.Passes[n-1].OK && !j.Passes[n-1].Stopped {
		p := &j.Passes[n-1]
		r.FinalOK, r.FinalStart = true, p.Start
		if r.FinalNo == 0 {
			r.FinalNo = j.PassNo // also for a cutover that waits for a person: its steps are read
		}
		if res, ok := addrlook.LastResult(p.Finalize); ok {
			r.AddrLook, r.AddrFound = res.Verdict, res.String()
		}
		if !r.Done {
			// A cutover that waits for a person after its final copy: what
			// the adaptation said is known already.
			for _, l := range strings.Split(p.Finalize, "\n") {
				l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "[finalize]"))
				switch {
				case strings.HasPrefix(l, "WARN:"):
					r.Warnings = append(r.Warnings, strings.TrimSpace(strings.TrimPrefix(l, "WARN:")))
				case strings.HasPrefix(l, "RESULT "):
					r.Adaptation = append(r.Adaptation, strings.TrimPrefix(l, "RESULT "))
				}
			}
		}
	}
	r.AdaptWarn = append([]string(nil), r.Warnings...)
	if g := j.Guest; g != nil {
		r.AgentCopy = g.State
	}
	if u := j.Unreadable; u != nil {
		uc := *u
		r.Unreadable = &uc
		w := unreadableAmount(u.Bytes) + " of the source could not be read"
		if u.Accepted {
			w += "; the operator chose to cut over with zeros there"
		}
		r.Warnings = append(r.Warnings, w)
	}
	for _, ro := range rolesOf(j) {
		r.Roles = append(r.Roles, inventory.RoleLabel(ro)+": "+ro.Evidence)
		if ro.Kind == inventory.RoleDC {
			r.RoleOff = append(r.RoleOff, inventory.RoleLabel(ro))
		} else if ro.Kind == inventory.RoleLicence {
			r.Licence = inventory.RoleLabel(ro)
		} else if !contains(r.RoleAsk, inventory.RoleLabel(ro)) {
			r.RoleAsk = append(r.RoleAsk, inventory.RoleLabel(ro))
		}
	}
	r.RoleNames = roleNames(rolesOf(j))
	if r.RolesLooked = j.GuestRoles != nil; r.RolesLooked && r.RoleNames == "" && j.RolesBlind != "" {
		// Looked, and nothing could be read: the system is encrypted.
		r.RolesBlind, r.RoleNames = j.RolesBlind, "not known (encrypted)"
		r.RolesBlindNeed = m.rolesBlindMatters(j)
	} else if r.RolesLooked && r.RoleNames == "" {
		r.RoleNames = "none found" // looked, and nothing that decides how it is migrated
	}
	if n := m.Nodes[j.SourceNode]; n != nil && n.Conn != "" && n.VMRef != "" {
		r.SrcPower = m.listedPower(n.Conn, n.VMRef)
	}
	if a := j.RoleAck; a != nil {
		r.RoleAccepted = true
		r.Warnings = append(r.Warnings, "this machine is a "+strings.ReplaceAll(a.Kind, "-", " ")+" and its source was not shut down or taken off the network before the final copy; a person chose to cut over that way")
	}
	full := m.fullLog(j)
	r.RecordLines = len(full)
	if len(full) > 2*reportRecordEnds {
		// The ends only: a report of thousands of machines holds 30 lines
		// of each, not 200.
		r.Record = append(append(r.Record, full[:reportRecordEnds]...), full[len(full)-reportRecordEnds:]...)
	} else {
		r.Record = append(r.Record, full...)
	}
	return r
}

// reportPick: the machines a report is asked for: one, a wave, an
// application group, or all of them; and for a named account (acct) only
// those in its scope. What is left out is not built: a machine's record is
// read from its file for it.
type reportPick struct {
	only, wave, group string
	acct              *Account
}

// takes: j is in the report, as the machine it is now or was when archived
// (group: its application group as the report names it). m.mu held.
func (p reportPick) takes(m *Manager, j *Job, group string) bool {
	return (p.only == "" || p.only == j.ID) && (p.wave == "" || p.wave == j.Wave) && (p.group == "" || p.group == group) &&
		(p.acct == nil || p.acct.Role == RoleAdmin || m.seesJob(p.acct, j))
}

func (m *Manager) reportData(only string) []*reportMachine {
	return m.reportOfMany(reportPick{only: only})
}

func (m *Manager) reportOfMany(p reportPick) []*reportMachine {
	var out []*reportMachine
	cx := m.rowContext()
	add := func(j *Job) {
		r := m.reportOf(j)
		// What the list of machines counts as a problem is one in the
		// report too (lab, 2026-12-10: five such machines were "Not
		// finished: copied" and not in "What needs a person").
		if row := m.jobRow(j, cx); row.Group == "problem" && row.Cause != "" && !r.Done && r.Back == nil {
			r.Problem = causeText(row.Cause)
		}
		out = append(out, r)
	}
	if p.only != "" {
		if j := m.Jobs[p.only]; j != nil && p.takes(m, j, j.AppGroup) {
			add(j)
		}
	} else {
		for _, j := range m.Jobs {
			if p.takes(m, j, j.AppGroup) {
				add(j)
			}
		}
	}
	for _, a := range m.archive {
		if a.Report != nil && p.takes(m, a.asJob(), a.Report.AppGroup) {
			// A copy: the report adds what it reads from the stored steps,
			// and the archive's own record is not written to outside the lock.
			cp := *a.Report
			cp.mark = "archived"
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if !out[a].Created.Equal(out[b].Created) {
			return out[a].Created.Before(out[b].Created)
		}
		return out[a].Name < out[b].Name
	})
	return out
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// reportWords are the report's own texts. The record lines and the
// adaptation's results are shown as the manager wrote them (English).
var reportWords = map[string]map[string]string{
	"en": {
		"for": "Prepared for", "steps": "The cutover, step by step", "step": "Step", "time": "Finished at", "skipped": "skipped", "zone": "Times are in", "recordclock": "times as on the manager's clock",
		"a.virtio.yes": "Disk driver: the system has the VirtIO driver and can start from a VirtIO disk.", "a.virtio.no": "Disk driver: the system has no VirtIO driver; the new VM's disk stays on IDE.",
		"a.tools": "Guest tools: they install by themselves at the first start of the new VM.", "a.net.scheduled": "Fixed IP settings: the new system sets them at its first start (%s).",
		"a.net.dhcp": "IP settings: DHCP, as on the source.", "a.net.platform": "IP settings: the new VM's network gives it its IP address. The source's fixed IP address does not fit there and was not set.", "a.net.not": "Fixed IP settings: not set (%s). Set them on the new VM's console.",
		"a.net.off": "Fixed IP settings: not set, as chosen (%s).", "a.none": "Nothing was adapted.", "a.asis": "Left as it is, as chosen: nothing was changed in the copied system.",
		"a.initrd": "Start files (initramfs): made anew for the new hardware, with %s.", "a.initrd.not": "Start files (initramfs): could not be made anew with %s.", "a.enc": "Encrypted system volume: %s.",
		"a.agent":           "hcimig's own files in the copied system: %s removed, %s not found, %s refused, %s skipped.",
		"s.source.services": "Chosen services stopped on the source",
		"s.pass.start":      "Final copy started", "s.source.freeze": "Writes on the source paused", "s.source.moment": "Final copy brought to one point in time", "s.source.vss": "Shadow copy taken on the source (VSS)", "s.source.snapshot": "Snapshot of the source taken",
		"s.disk.send": "Disk compared and sent", "s.source.snapshot-remove": "Snapshot of the source removed", "s.source.thaw": "Writes on the source went on", "s.finalize": "Copied system adapted for HCI",
		"s.pass.done": "Final copy finished", "s.cleanup.agent": "hcimig removed from the source", "s.boot.switch-to-disk": "New VM switched to its own disk", "s.power.source-off": "Source shut down", "s.power.source-off.net": "Source taken off its network", "s.power.source-keep": "Source not shut down", "s.power.source-on": "Source started again", "s.power.source-wasoff": "Source was off already: hcimig did not shut it down", "s.power.source-leftoff": "Source left off: it was off before the cutover", "s.power.source-wasback": "Source was running already: nothing was done to it",
		"s.power.dest-on": "New VM started", "s.power.dest-net": "Network cards of the new VM connected or disconnected", "s.tools.load": "Image of the guest tools put into the new VM",
		"title": "Migration report", "made": "Made", "by": "by hcimig build", "machines": "Machines", "none": "No machine has been set up for migration yet.",
		"groups": "Application groups", "g.group": "Group", "g.tier": "Tier", "g.part": "In the group's cutover", "g.started": "New VM started", "g.up": "Counted as up",
		"g.none": "No cutover of this group has been started.", "g.asked": "Cutover of the group ordered", "g.by": "by", "g.ended": "ended", "g.running": "still running", "g.result": "Result", "g.decisions": "What people decided while it waited",
		"g.order": "Machines of one group are cut over together: final copies in reverse start order, no new VM started until every machine is ready, then the new VMs tier by tier from tier 1.",
		"gp.done": "finished: every tier started and up", "gp.given-up": "given up before any new VM was started", "gp.not-started": "not started; nothing was changed", "gp.held": "waits for a person", "gp.run": "running",
		"gs.left-out": "left out", "gs.waiting": "waiting", "gs.copy-before": "copy before the cutover", "gs.final-copy": "final copy", "gs.ready": "ready, not started", "gs.source-told": "ready, its source was told to go off",
		"gs.starting": "starting", "gs.started": "started", "gs.up": "started and up", "gs.failed": "failed", "gs.given-up": "given up", "gs.": "no part", "gs.went-back": "went back after the cutover",
		"g.holds": "Waited for a person", "g.away": "Downtime", "g.away.d": "From the first source of the group that went off (or whose writes stayed paused until then) to the last new VM counted as up; per tier the same for its machines.",
		"g.moment": "Time of the final copy's data", "g.paused": "writes paused for %s", "g.netshut": "network shut for %s", "g.ranon": "ran on for %s after it",
		"gm.writes paused": "writes paused", "gm.shadow copy made": "shadow copy made", "gm.snapshot made": "snapshot made", "gm.source opened": "source opened", "gm.read to one moment": "read to one point in time", "gm.": "—",
		"summary": "Summary", "machine": "Machine", "from": "From", "to": "New VM", "state": "State", "size": "Disks", "sent": "Sent over the network",
		"copies": "Copies", "cutover": "Cutover", "cutoverat": "Cut over at", "cutovertook": "Cutover took", "tools": "Guest tools",
		"verified": "Compared every block", "verifycompared": "compared", "verifyrepaired": "differences repaired:",
		"source": "Source", "options": "Options chosen", "os": "System", "platform": "Read through",
		"roles":    "Found to be",
		"firmware": "Firmware", "cpu": "CPU and memory", "disks": "Disks", "nics": "Network cards", "dest": "Destination", "network": "Network", "storage": "Storage",
		"pool": "SCP resource pool", "tenant": "Tenant", "handover": "Hand-over to SCP", "ho_waiting": "at the cutover", "ho_running": "running now", "ho_done": "done: the VM is in its tenant", "ho_failed": "failed: not yet in its tenant",
		"vmid": "VM id", "macs": "MAC addresses", "bus": "Disk after the cutover", "nic": "Network cards after the cutover",
		"nic.driver": "%s: the system carries the VirtIO network driver", "nic.no-driver": "%s: the system was not found to carry the VirtIO network driver", "nic.own-driver": "%s: the card this old system has a driver of its own for",
		"nic.job": "%s: this machine's setting", "nic.platform": "%s: the platform did not take the model asked for; see the warnings",
		"a.virtionet.yes": "Network driver: the system has the VirtIO network driver.", "a.virtionet.no": "Network driver: the system has no VirtIO network driver, so the new VM has network cards of a model it has a driver for.",
		"freeze.na": "No: hcimig cannot pause the writes of this kind of source",
		"shadow":    "Shadow copies of the last copy (Windows)", "shadow.writers": "One set of %d volume(s), of one point in time, with the applications' writers.",
		"shadow.set":     "One set of %d volume(s), of one point in time, without the applications' writers (as after a power cut).",
		"shadow.volumes": "A shadow copy per volume, %d volumes one after the other, seconds apart, without the applications' writers.",
		"shadow.one":     "A plain shadow copy of %d volume, without the applications' writers (as after a power cut).",
		"shadow.took":    "%d writer(s) took part.", "shadow.failed": "Did not do their part: %s.", "shadow.apart": "Not in the set, with a shadow copy of another time: %s.",
		"stopsvc": "Services to stop for the final copy",
		"freeze":  "Pause writes during the final copy", "shutdown": "The source at cutover", "after.keep": "left running, on the network", "after.disconnect": "network cards disabled, left running", "after.shutdown": "shut down",
		"start": "Start the new VM after cutover", "keepmac": "Keep the same MAC addresses", "agent": "Remove the agent from the source", "schedule": "Copy changes automatically",
		"yes": "Yes", "no": "No", "every": "every %d minutes", "off": "off", "num": "No.", "started": "Started", "took": "Took", "kind": "Kind", "compared": "Compared",
		"changed": "Changed", "wire": "Sent", "result": "Result", "copy": "copy", "final": "final copy", "ok": "done", "failed": "failed", "stopped": "stopped by a person", "paused": "paused by hcimig to wait its turn",
		"unchanged": "the source had not changed; it was checked, not read again", "onlywritten": "read only what was written since the copy before (%s); the other %s were not read again",
		"onlywritten.checked": "read only what was written since the copy before (%s) and a check sample (%s); the other %s were not read again",
		"onlywritten.whole":   "%d disk(s) (%s) had no record of what was written and were compared in full",
		"written.named":       "%s named by the source's record, %s read for it",
		"why.record-wrong":    "a check in this copy found the source's record of what was written wrong, so the copy compared every block",
		"why.verify":          "compared every block, and read the new VM's disks again for it",
		"why.audit":           "compared every block, to check the source's record of what was written",
		"why.no-record":       "compared every block: the source's record of what was written is no longer used for this machine",
		"why.all":             "compared every block: no record of what was written since the copy before was used", "retry": "automatic try %d", "readerrs": "%d unreadable areas replaced by zeros",
		"adaptation": "What the adaptation did in the copied system", "warnings": "Warnings from the adaptation", "todo": "Left to do", "record": "Record",
		"virtio": "VirtIO", "ide": "IDE", "notyet": "not cut over yet", "manual": "a VM made by a person", "sourcegone": "the source is no longer listed; this comes from its migration",
		"st.new": "set up, no VM yet", "st.provisioned": "new VM created, waiting for it to report in", "st.ready": "ready for the first copy", "st.syncing": "copying",
		"st.synced": "copied; waiting for the next copy or the cutover", "st.cutover": "cutting over", "st.done": "migrated", "st.failed": "failed",
		"t.running": "running: the platform sees them in the new VM", "t.waiting": "nothing reported yet: look on the new VM's console", "t.not-known": "this platform does not say: look on the new VM's console", "t.vm-gone": "the VM is no longer on the platform", "t.missing": "not running: install them from HCI's console", "t.unknown": "not known (HCI could not be asked)",
		"t.scheduled": "install by themselves at the first start", "t.none": "not installed by hcimig", "t.installed": "installed: the install inside the new VM reported success",
		"do.finish": "The migration is not finished.", "do.tools": "Install the guest tools of HCI (vmTools) in the new VM, from HCI's console.",
		"do.tools.running": "hcimig is installing the guest tools of HCI (vmTools) in the new VM. The machine's page will say how it ended: install them from HCI's console only if it did not succeed.",
		"do.oldtools":      "Windows: uninstall the old platform's guest tools (for example VMware Tools) in the new VM.", "do.ip": "Check the new VM's IP settings. A Windows machine with a fixed IP address may need it set again.",
		"do.oldtools.failed":  "%s is still installed in the new VM: its uninstall failed. Uninstall it on the VM's console (Programs and Features).",
		"do.oldtools.manual":  "%s is installed in the new VM, and hcimig does not uninstall it. Uninstall it there if it is not needed.",
		"do.oldtools.nutanix": "%s is installed in the new VM, and hcimig does not uninstall it. Uninstall it there if it is not needed, but keep \"Nutanix VirtIO\" and \"Nutanix VM Mobility\": Windows no longer starts without their drivers.",
		"do.oldtools.unknown": "%s was to uninstall itself at the new VM's first start, and no report came back. Look in the new VM whether it is still installed.",
		"do.oldtools.pending": "hcimig uninstalls %s at the new VM's first start. The machine's page will say how it ended.",
		"do.oldtools.off":     "%s stays in the new VM, because its removal was switched off. Uninstall it there when it is no longer wanted.",
		"do.oldtools.net":     "After %s was uninstalled, an IP address was no longer on its network card. Check the new VM's network settings.",
		"oldtools":            "Old platform's guest tools", "ot.none": "none found", "ot.scheduled": "uninstall by themselves at the first start", "ot.removing": "being uninstalled in the new VM",
		"ot.removed": "removed", "ot.removed.restart": "removed (complete at the next restart of Windows)", "ot.kept": "left installed on purpose", "ot.manual": "still installed: hcimig does not uninstall it",
		"ot.failed": "still installed: the uninstall failed", "ot.off": "left installed (removal switched off)", "ot.not-reported": "no report from the new VM: look there",
		"do.source":        "The source was left running, as chosen. Shut it down or take it off the network before the new VM is used, and delete it when you are satisfied with the new VM.",
		"do.sourceoff":     "The source was told to shut down. Check that it is off, and delete it when you are satisfied with the new VM.",
		"do.sourcenet":     "The source was taken off the network: its network cards are disabled, and it still runs. Connect them again only to go back. Delete it when you are satisfied with the new VM.",
		"do.source.wasoff": "The source was off already before the final copy; hcimig did not shut it down. Delete it when you are satisfied with the new VM.",
		"do.source.boot":   "The source still runs hcimig's boot image; its own system is off. Shut it down. To go back to it, take the image out and start it from its own disk, but not while the new VM is on the network. Delete it when you are satisfied with the new VM.",
		"do.source.file":   "The source is a disk image file. Keep it until you are satisfied with the new VM.",
		"do.tools.first":   "The guest tools of HCI (vmTools) install by themselves at the first start of the new VM.",
		"do.tools.look":    "Look on the new VM's console whether the guest tools of HCI (vmTools) run: they were set to install at its first start, and nothing has reported how that went. If they do not run, install them from HCI's console.",
		"do.agent":         "The hcimig agent is still on the source, as chosen. Remove it from the machine's page when it is no longer needed.", "do.warn": "Read the warnings from the adaptation above.",
		"do.asis":       "Left as it is, as chosen: the copied system has the drivers and settings of the source, and nothing was added or changed for the destination. Check that it starts there: it needs the driver of the destination's disk controller and network card in itself. Its network settings are the source's too. A system that ties them to the MAC address of the old card (udev rules or HWADDR on older Linux, a fixed IP address on a Windows adapter) starts without a network until they are set for the new card.",
		"do.idehidden":  "Disks missing in the new VM's system: it does not see %d of its %d disks. The VM runs on IDE disks, and IDE shows a system only the first three (one of the four places is the CD drive). The disks were copied and are on the platform. Put the VirtIO disk driver into the system (the guest tools of HCI bring it), then switch on \"Support VirtIO\" for the VM. Until then the file systems on those disks are missing, and a software RAID set with a member there runs degraded.",
		"do.asis.ide":   "The new VM runs on an IDE disk and stays on it: \"Support VirtIO\" in HCI needs the VirtIO driver inside the system, and none was added.",
		"do.notadapted": "Not adapted: no Linux or Windows system was found on the copied disks, so nothing was changed for HCI. Start the new VM and check that it runs. Drivers, network settings and guest tools are yours to set up.",
		"do.encrypted":  "Not adapted: the system is on an encrypted volume (BitLocker or LUKS). It was copied as it is, and nothing inside it was changed for HCI. Have the recovery key or passphrase at hand for the first start. Guest tools, the VirtIO driver and network settings are yours to set up.",
		"do.bitlocker":  "BitLocker: the volumes %s are not encrypted on the new VM, because Windows gave them to the agent decrypted. Turn BitLocker on again there. A TPM protector needs a TPM on the new VM (this machine's setting \"TPM 2.0 on the new VM\").",
		"do.ide":        "The new VM runs on an IDE disk. Once its guest tools run, \"Support VirtIO\" can be switched on in HCI.", "do.licence": "Check licences and activation that are tied to hardware or a MAC address.",
		"p.copy.list": "VMware's list of unused disk areas was wrong for this machine. hcimig noticed it, and every copy after that read the whole disk.",
		"foot":        "Numbers are what the manager recorded. \"Compared\" is how much of the disks a copy covered: a copy that goes by the source's record of what was written reads only that and some check places, counts the rest as covered without reading it again, and says so in its note. \"Changed\" is what differed and was written to the new VM. \"Sent\" is what crossed the network after compression.",
	},
	"th": {
		"for": "จัดทำสำหรับ", "steps": "ขั้นตอนของ Cutover ตามลำดับ", "step": "ขั้นตอน", "time": "เสร็จเมื่อ", "skipped": "ข้าม", "zone": "เวลาที่แสดงเป็นเขตเวลา", "recordclock": "เวลาตามนาฬิกาของ manager",
		"a.virtio.yes": "ไดรเวอร์ดิสก์: ระบบมีไดรเวอร์ VirtIO และบูตจากดิสก์ VirtIO ได้", "a.virtio.no": "ไดรเวอร์ดิสก์: ระบบไม่มีไดรเวอร์ VirtIO ดิสก์ของ VM ใหม่จึงใช้ IDE ต่อไป",
		"a.tools": "guest tools: จะติดตั้งเองเมื่อเปิด VM ใหม่ครั้งแรก", "a.net.scheduled": "ค่า IP แบบคงที่: ระบบใหม่จะตั้งเองเมื่อเปิดเครื่องครั้งแรก (%s)",
		"a.net.dhcp": "ค่า IP: ใช้ DHCP เหมือนต้นทาง", "a.net.platform": "ค่า IP: เครือข่ายของ VM ใหม่เป็นผู้ให้ IP ส่วน IP แบบคงที่ของต้นทางใช้ในเครือข่ายนั้นไม่ได้ จึงไม่ได้ตั้งให้", "a.net.not": "ค่า IP แบบคงที่: ไม่ได้ตั้งให้ (%s) ให้ตั้งเองที่ console ของ VM ใหม่",
		"a.net.off": "ค่า IP แบบคงที่: ไม่ได้ตั้งให้ ตามที่เลือกไว้ (%s)", "a.none": "ไม่มีการปรับระบบ", "a.asis": "คงไว้ตามเดิม ตามที่เลือกไว้: ไม่มีการเปลี่ยนอะไรในระบบที่คัดลอกมา",
		"a.initrd": "ไฟล์บูต (initramfs): สร้างใหม่ให้เข้ากับฮาร์ดแวร์ใหม่แล้ว ด้วย %s", "a.initrd.not": "ไฟล์บูต (initramfs): สร้างใหม่ด้วย %s ไม่สำเร็จ", "a.enc": "volume ของระบบถูกเข้ารหัส: %s",
		"a.agent":           "ไฟล์ของ hcimig ในระบบที่คัดลอกมา: ลบแล้ว %s ไม่พบ %s ถูกปฏิเสธ %s ข้าม %s",
		"s.source.services": "หยุด service ที่เลือกไว้บนต้นทาง",
		"s.pass.start":      "เริ่มคัดลอกรอบสุดท้าย", "s.source.freeze": "พักการเขียนบนต้นทาง", "s.source.moment": "ทำให้ข้อมูลของรอบสุดท้ายเป็นของเวลาเดียวกัน", "s.source.vss": "สร้าง shadow copy บนต้นทาง (VSS)", "s.source.snapshot": "สร้าง snapshot ของต้นทาง",
		"s.disk.send": "เทียบและส่งดิสก์", "s.source.snapshot-remove": "ลบ snapshot ของต้นทาง", "s.source.thaw": "ต้นทางเขียนได้อีกครั้ง", "s.finalize": "ปรับระบบที่คัดลอกมาให้เข้ากับ HCI",
		"s.pass.done": "จบการคัดลอกรอบสุดท้าย", "s.cleanup.agent": "ถอน hcimig ออกจากต้นทาง", "s.boot.switch-to-disk": "สลับ VM ใหม่ไปบูตจากดิสก์ของตัวเอง", "s.power.source-off": "ปิดต้นทาง", "s.power.source-off.net": "ตัดต้นทางออกจากเครือข่าย", "s.power.source-keep": "ไม่ได้ปิดต้นทาง", "s.power.source-on": "เปิดต้นทางอีกครั้ง", "s.power.source-wasoff": "ต้นทางปิดอยู่แล้ว: hcimig ไม่ได้สั่งปิด", "s.power.source-leftoff": "ปล่อยต้นทางปิดไว้: ปิดอยู่ก่อน Cutover แล้ว", "s.power.source-wasback": "ต้นทางทำงานอยู่แล้ว: hcimig ไม่ได้ทำอะไรกับต้นทาง",
		"s.power.dest-on": "เปิด VM ใหม่", "s.power.dest-net": "ต่อการ์ดเครือข่ายของ VM ใหม่ หรือตัดออก", "s.tools.load": "ใส่ image ของ guest tools ใน VM ใหม่",
		"title": "รายงานการย้ายเครื่อง", "made": "จัดทำเมื่อ", "by": "โดย hcimig build", "machines": "จำนวนเครื่อง", "none": "ยังไม่มีเครื่องที่ตั้งค่าการย้าย",
		"groups": "กลุ่มแอปพลิเคชัน", "g.group": "กลุ่ม", "g.tier": "ลำดับ", "g.part": "ใน Cutover ของกลุ่ม", "g.started": "เปิด VM ใหม่เมื่อ", "g.up": "นับว่าพร้อมใช้งานเมื่อ",
		"g.none": "ยังไม่เคยสั่ง Cutover ของกลุ่มนี้", "g.asked": "สั่ง Cutover ทั้งกลุ่มเมื่อ", "g.by": "โดย", "g.who.admin": "ผู้ดูแลระบบ", "g.who.account": "บัญชี ", "g.ended": "จบเมื่อ", "g.running": "ยังทำงานอยู่", "g.result": "ผล", "g.decisions": "สิ่งที่คนตัดสินใจระหว่างที่กลุ่มหยุดรอ",
		"g.order": "เครื่องในกลุ่มเดียวกันทำ Cutover พร้อมกัน: คัดลอกรอบสุดท้ายย้อนลำดับการเปิดเครื่อง ไม่เปิด VM ใหม่จนกว่าทุกเครื่องจะพร้อม แล้วเปิด VM ใหม่ทีละลำดับ เริ่มจากลำดับ 1",
		"gp.done": "เสร็จ: เปิดครบทุกลำดับและพร้อมใช้งาน", "gp.given-up": "ยกเลิกก่อนเปิด VM ใหม่เครื่องใด", "gp.not-started": "ไม่ได้เริ่ม ไม่มีอะไรถูกเปลี่ยน", "gp.held": "รอคนตัดสินใจ", "gp.run": "กำลังทำงาน",
		"gs.left-out": "ไม่ได้ร่วม", "gs.waiting": "รอ", "gs.copy-before": "คัดลอกก่อน Cutover", "gs.final-copy": "คัดลอกรอบสุดท้าย", "gs.ready": "พร้อม ยังไม่เปิด", "gs.source-told": "พร้อม สั่งต้นทางแล้ว",
		"gs.starting": "กำลังเปิด", "gs.started": "เปิดแล้ว", "gs.up": "เปิดแล้วและพร้อมใช้งาน", "gs.failed": "ล้มเหลว", "gs.given-up": "ยกเลิก", "gs.": "ไม่ได้ร่วม", "gs.went-back": "ย้อนกลับหลัง Cutover",
		"g.holds": "รอคนตัดสินใจ", "g.away": "ช่วงที่ระบบหยุด", "g.away.d": "ตั้งแต่ต้นทางเครื่องแรกของกลุ่มปิดหรือออกจากเครือข่าย (หรือพักการเขียนต่อจนถึงตอนนั้น) จนนับว่า VM ใหม่เครื่องสุดท้ายพร้อมใช้งาน แต่ละลำดับนับแบบเดียวกันสำหรับเครื่องในลำดับนั้น",
		"g.moment": "เวลาของข้อมูลในรอบสุดท้าย", "g.paused": "พักการเขียน %s", "g.netshut": "ปิดเครือข่าย %s", "g.ranon": "ทำงานต่ออีก %s หลังจากนั้น",
		"gm.writes paused": "พักการเขียน", "gm.shadow copy made": "สร้าง shadow copy", "gm.snapshot made": "สร้าง snapshot", "gm.source opened": "เปิดอ่านต้นทาง", "gm.read to one moment": "อ่านจนได้ข้อมูลของเวลาเดียวกัน", "gm.": "—",
		"gup.left off, as chosen": "ไม่เปิด ตามที่เลือกไว้", "gup.its system is up, as the check after its cutover found": "ระบบบูตขึ้นแล้ว ตามที่การตรวจหลัง Cutover พบ",
		"gup.its system started (the platform's guest tools answer)": "ระบบบูตขึ้นแล้ว (guest tools ของแพลตฟอร์มตอบ)", "gup.the set wait passed (a person operates this destination)": "ครบเวลารอที่ตั้งไว้ (ปลายทางนี้คนเป็นผู้ดูแล)",
		"gup.the set wait passed": "ครบเวลารอที่ตั้งไว้", "gup.the set wait passed and the platform says the VM runs": "ครบเวลารอที่ตั้งไว้ และแพลตฟอร์มแจ้งว่า VM ทำงานอยู่",
		"gd.give up": "ยกเลิก", "gd.try again: ": "ลองใหม่: ", "gd.wait longer": "รอต่อ", "gd.start the ones that are good, without ": "เปิดเครื่องที่พร้อม โดยไม่รอ ",
		"gd.go on without waiting for ": "ทำต่อโดยไม่รอ ", "gd.go on without ": "ทำต่อโดยไม่มี ", "gd.try again (": "ลองใหม่ (",
		"gw.its new VM was not started: its source has not confirmed that the services stopped on it stay stopped (see the machine's page). It starts by itself when the source has": "ยังไม่ได้เปิด VM ใหม่: ต้นทางยังไม่ยืนยันว่า service ที่หยุดไว้จะหยุดต่อไป (ดูหน้าของเครื่อง) VM ใหม่จะเปิดเองเมื่อต้นทางยืนยัน",
		"gw.its new VM runs without its network: its source is not confirmed off (see the machine's page). It is connected by itself when the source is off":                         "VM ใหม่ทำงานโดยไม่ต่อเครือข่าย: ยังไม่ยืนยันว่าต้นทางปิดแล้ว (ดูหน้าของเครื่อง) hcimig จะต่อเครือข่ายให้เองเมื่อต้นทางปิด",
		"gw.its new VM was not started: its source is not confirmed off (see the machine's page). It starts by itself when the source is off":                                        "ยังไม่ได้เปิด VM ใหม่: ยังไม่ยืนยันว่าต้นทางปิดแล้ว (ดูหน้าของเครื่อง) VM ใหม่จะเปิดเองเมื่อต้นทางปิด",
		"gw.its source worked on for too long after the final copy, so its new VM does not go on by itself: decide on the machine's page":                                            "ต้นทางทำงานต่อหลังคัดลอกรอบสุดท้ายนานเกินไป VM ใหม่จึงไม่ไปต่อเอง: ตัดสินใจที่หน้าของเครื่อง",
		"gw.), and what they write is not on the new VM. Go on without it, and cut it over again when the group is through":                                                          ") และสิ่งที่ service เขียนไม่อยู่บน VM ใหม่ ให้ทำต่อโดยไม่มีเครื่องนี้ แล้วสั่ง Cutover อีกครั้งเมื่อกลุ่มเสร็จ",
		"gw.its new VM was not started: the services stopped for its final copy run again on its source (":                                                                           "ยังไม่ได้เปิด VM ใหม่: service ที่หยุดไว้สำหรับคัดลอกรอบสุดท้ายกลับมาทำงานบนต้นทางแล้ว (",
		"gw.its new VM was not started: its source was started after the final copy, not by hcimig (":                                                                                "ยังไม่ได้เปิด VM ใหม่: ต้นทางถูกเปิดหลังคัดลอกรอบสุดท้าย โดยไม่ใช่ hcimig (",
		"gw.somebody went back from its cutover: its new VM is off and its source works again":                                                                                       "มีคนย้อนกลับ Cutover ของเครื่องนี้: VM ใหม่ปิดอยู่ และต้นทางกลับมาทำงานแล้ว",
		"gw.. It is a domain controller: its new VM cannot be started from that copy":                                                                                                " เครื่องนี้เป็น domain controller จึงเปิด VM ใหม่จากสำเนานั้นไม่ได้",
		"gw.; or start it from that copy anyway, on the machine's page":                                                                                                              " หรือเปิด VM ใหม่จากสำเนานั้นเลย ที่หน้าของเครื่อง",
		"gw.its cutover did not go on: the machine's log says why":                                                                                                                   "Cutover ของเครื่องนี้ไม่ได้ไปต่อ: ดูสาเหตุในบันทึกการทำงานของเครื่อง",
		"gw.. The machines after it were not started":                                                                                                                                " เครื่องลำดับถัดไปยังไม่ได้เปิด", "gw.. The machines after it wait": " เครื่องลำดับถัดไปรออยู่", "gw.; see the machine's page)": " ดูหน้าของเครื่อง)",
		"gw. after the first machine was: ": " หลังจากเครื่องแรกพร้อม: ", "gw.^not ready ": "ยังไม่พร้อม ", "gw.its new VM was started ": "เปิด VM ใหม่เมื่อ ", "gw. ago and is not up yet: ": " ที่แล้ว และยังไม่พร้อมใช้งาน: ",
		"gw.its new VM was NOT started: its source is not confirmed off (see the machine's page). It starts by itself when the source's word comes; the tiers after it wait": "ยังไม่ได้เปิด VM ใหม่: ยังไม่ยืนยันว่าต้นทางปิดแล้ว (ดูหน้าของเครื่อง) VM ใหม่จะเปิดเองเมื่อต้นทางแจ้งมา ลำดับถัดไปรออยู่",
		"gw.its cutover did not go on: see the machine's record":                  "Cutover ของเครื่องนี้ไม่ได้ไปต่อ: ดูบันทึกการทำงานของเครื่อง",
		"gw.its copy before the cutover cannot reach the new VM, retrying since ": "การคัดลอกก่อน Cutover ติดต่อ VM ใหม่ไม่ได้ กำลังลองใหม่ตั้งแต่ ",
		"gw.its copy before the cutover could not reach the new VM":               "การคัดลอกก่อน Cutover ติดต่อ VM ใหม่ไม่ได้",
		"gw.(its copy still tries by itself: waited for another ":                 "(การคัดลอกยังลองติดต่อเองอยู่: รอต่ออีก ",
		"gw.its copy before the cutover failed: ":                                 "การคัดลอกก่อน Cutover ล้มเหลว: ", "gw.its copy before the cutover failed": "การคัดลอกก่อน Cutover ล้มเหลว",
		"gw.the machine was removed from hcimig": "เครื่องนี้ถูกลบออกจาก hcimig", "gw.. The tiers after it were not started": " ลำดับถัดไปยังไม่ได้เปิด",
		"gw. ago and not counted as up: ": " ที่แล้ว และยังไม่นับว่าพร้อมใช้งาน: ", "gw. after the first one was: ": " หลังจากเครื่องแรกพร้อมแล้ว: ",
		"gw. machine(s) are not ready ": " เครื่องยังไม่พร้อม ", "gw.its new VM could not be started: ": "เปิด VM ใหม่ไม่ได้: ",
		"gw. (the group's hold time is ": " (เวลาที่กลุ่มรอได้คือ ", "gw.; hcimig tries again at ": "; hcimig จะลองใหม่เองเวลา ", "gw.it was not ready (": "ยังไม่พร้อม (",
		"gw.; no progress for ": "; ไม่มีความคืบหน้ามา ", "gw. (failing for ": " (ล้มเหลวมา ", "gw. by itself)": ")",
		"gw.^left out by ": "ไม่ได้ร่วม ตัดสินโดย ", "gw.^started ": "เปิดเมื่อ ", "gw.attempt": "ครั้งที่ %1 จาก %2",
		"summary": "สรุป", "machine": "เครื่อง", "from": "ต้นทาง", "to": "VM ใหม่", "state": "สถานะ", "size": "ดิสก์", "sent": "ส่งผ่านเครือข่าย",
		"copies": "รอบคัดลอก", "cutover": "Cutover", "cutoverat": "Cutover เมื่อ", "cutovertook": "Cutover ใช้เวลา", "tools": "guest tools",
		"verified": "เทียบข้อมูลทุก block", "verifycompared": "ที่เทียบแล้ว", "verifyrepaired": "ส่วนที่ไม่ตรงและเขียนใหม่:",
		"source": "ต้นทาง", "options": "ตัวเลือกที่ใช้", "os": "ระบบ", "platform": "อ่านผ่าน",
		"roles":    "พบว่าเป็น",
		"firmware": "Firmware", "cpu": "CPU และหน่วยความจำ", "disks": "ดิสก์", "nics": "การ์ดเครือข่าย", "dest": "ปลายทาง", "network": "เครือข่าย", "storage": "Storage",
		"pool": "Resource pool ของ SCP", "tenant": "Tenant", "handover": "การโอนให้ SCP", "ho_waiting": "ตอน Cutover", "ho_running": "กำลังทำ", "ho_done": "เสร็จแล้ว: VM อยู่ใน tenant", "ho_failed": "ล้มเหลว: ยังไม่อยู่ใน tenant",
		"vmid": "VM id", "macs": "MAC", "bus": "ดิสก์หลัง Cutover", "nic": "การ์ดเครือข่ายหลัง Cutover",
		"nic.driver": "%s: ระบบมีไดรเวอร์เครือข่าย VirtIO", "nic.no-driver": "%s: ไม่พบไดรเวอร์เครือข่าย VirtIO ในระบบ", "nic.own-driver": "%s: การ์ดที่ระบบเก่านี้มีไดรเวอร์ของตัวเอง",
		"nic.job": "%s: ตามค่าที่ตั้งไว้ของเครื่องนี้", "nic.platform": "%s: แพลตฟอร์มไม่รับรุ่นที่ขอ ดูคำเตือน",
		"a.virtionet.yes": "ไดรเวอร์เครือข่าย: ระบบมีไดรเวอร์เครือข่าย VirtIO", "a.virtionet.no": "ไดรเวอร์เครือข่าย: ระบบไม่มีไดรเวอร์เครือข่าย VirtIO การ์ดเครือข่ายของ VM ใหม่จึงเป็นรุ่นที่ระบบมีไดรเวอร์",
		"freeze.na": "ไม่: hcimig พักการเขียนของต้นทางชนิดนี้ไม่ได้",
		"shadow":    "shadow copy ของรอบล่าสุด (Windows)", "shadow.writers": "ชุดเดียวครอบคลุม %d volume ของเวลาเดียวกัน พร้อม writer ของแอปพลิเคชัน",
		"shadow.set":     "ชุดเดียวครอบคลุม %d volume ของเวลาเดียวกัน ไม่มี writer ของแอปพลิเคชัน (เหมือนหลังไฟดับ)",
		"shadow.volumes": "shadow copy แยกทีละ volume รวม %d volume ห่างกันเป็นวินาที ไม่มี writer ของแอปพลิเคชัน",
		"shadow.one":     "shadow copy ธรรมดาของ %d volume ไม่มี writer ของแอปพลิเคชัน (เหมือนหลังไฟดับ)",
		"shadow.took":    "มี writer เข้าร่วม %d ตัว", "shadow.failed": "writer ที่ไม่ได้ทำส่วนของตน: %s", "shadow.apart": "ไม่อยู่ในชุด มี shadow copy ของเวลาอื่น: %s",
		"stopsvc": "service ที่ให้หยุดสำหรับรอบสุดท้าย",
		"freeze":  "พักการเขียนระหว่างรอบสุดท้าย", "shutdown": "ต้นทางตอน Cutover", "after.keep": "ทำงานต่อบนเครือข่าย", "after.disconnect": "ตัดออกจากเครือข่าย เครื่องยังทำงานต่อ", "after.shutdown": "ปิดเครื่อง",
		"start": "เปิด VM ใหม่หลัง Cutover", "keepmac": "ใช้ MAC เดิม", "agent": "ถอน agent ออกจากต้นทาง", "schedule": "คัดลอกส่วนที่เปลี่ยนอัตโนมัติ",
		"yes": "ใช่", "no": "ไม่", "every": "ทุก %d นาที", "off": "ปิด", "num": "รอบที่", "started": "เริ่ม", "took": "ใช้เวลา", "kind": "ชนิด", "compared": "เทียบแล้ว",
		"changed": "ที่เปลี่ยน", "wire": "ส่ง", "result": "ผล", "copy": "คัดลอก", "final": "รอบสุดท้าย", "ok": "สำเร็จ", "failed": "ล้มเหลว", "stopped": "ผู้ใช้สั่งหยุด", "paused": "hcimig พักไว้ให้รอคิว",
		"unchanged": "ต้นทางไม่เปลี่ยน จึงตรวจเท่านั้น ไม่ได้อ่านซ้ำ", "onlywritten": "อ่านเฉพาะส่วนที่ถูกเขียนหลังรอบก่อน (%s) ส่วนที่เหลือ %s ไม่ได้อ่านซ้ำ",
		"onlywritten.checked": "อ่านเฉพาะส่วนที่ถูกเขียนหลังรอบก่อน (%s) และสุ่มตรวจอีก %s ส่วนที่เหลือ %s ไม่ได้อ่านซ้ำ",
		"onlywritten.whole":   "ดิสก์ %d ลูก (%s) ไม่มีบันทึกว่าถูกเขียนตรงไหน จึงเทียบทั้งลูก",
		"written.named":       "%s ตามบันทึกของต้นทาง อ่านจริง %s",
		"why.record-wrong":    "การตรวจในรอบนี้พบว่าบันทึกการเขียนของต้นทางผิด รอบนี้จึงเทียบทุก block",
		"why.verify":          "เทียบทุก block และอ่านดิสก์ของ VM ใหม่ซ้ำเพื่อการนี้",
		"why.audit":           "เทียบทุก block เพื่อตรวจบันทึกการเขียนของต้นทาง",
		"why.no-record":       "เทียบทุก block: เครื่องนี้ไม่ใช้บันทึกการเขียนของต้นทางแล้ว",
		"why.all":             "เทียบทุก block: ไม่ได้ใช้บันทึกว่ามีอะไรถูกเขียนหลังรอบก่อน", "retry": "ลองใหม่อัตโนมัติครั้งที่ %d", "readerrs": "อ่านไม่ได้ %d ช่วง แทนด้วยศูนย์",
		"adaptation": "สิ่งที่การปรับระบบทำในระบบที่คัดลอกมา", "warnings": "คำเตือนจากการปรับระบบ", "todo": "สิ่งที่ต้องทำต่อ", "record": "บันทึก",
		"virtio": "VirtIO", "ide": "IDE", "notyet": "ยังไม่ได้ Cutover", "manual": "VM ที่มีคนสร้างเอง", "sourcegone": "ต้นทางไม่อยู่ในรายการแล้ว ข้อมูลนี้มาจากการย้ายของเครื่อง",
		"st.new": "ตั้งค่าแล้ว ยังไม่มี VM", "st.provisioned": "สร้าง VM ใหม่แล้ว รอ VM ติดต่อเข้ามา", "st.ready": "พร้อมคัดลอกครั้งแรก", "st.syncing": "กำลังคัดลอก",
		"st.synced": "คัดลอกแล้ว รอรอบถัดไปหรือ Cutover", "st.cutover": "กำลัง Cutover", "st.done": "ย้ายเสร็จแล้ว", "st.failed": "ล้มเหลว",
		"t.running": "ทำงานอยู่: แพลตฟอร์มเห็นใน VM ใหม่", "t.waiting": "ยังไม่มีรายงาน: ดูที่ console ของ VM ใหม่", "t.not-known": "แพลตฟอร์มนี้ไม่บอก: ดูที่ console ของ VM ใหม่", "t.vm-gone": "VM ไม่อยู่บนแพลตฟอร์มแล้ว", "t.missing": "ไม่ทำงาน: ติดตั้งจาก console ของ HCI", "t.unknown": "ไม่ทราบ (สอบถาม HCI ไม่ได้)",
		"t.scheduled": "จะติดตั้งเองเมื่อเปิดเครื่องครั้งแรก", "t.none": "hcimig ไม่ได้ติดตั้งให้", "t.installed": "ติดตั้งแล้ว: การติดตั้งใน VM ใหม่รายงานว่าสำเร็จ",
		"do.finish": "การย้ายยังไม่เสร็จ", "do.tools": "ติดตั้ง guest tools ของ HCI (vmTools) ใน VM ใหม่ จาก console ของ HCI",
		"do.tools.running": "hcimig กำลังติดตั้ง guest tools ของ HCI (vmTools) ใน VM ใหม่ หน้าของเครื่องจะบอกผล ให้ติดตั้งเองจาก console ของ HCI เฉพาะเมื่อไม่สำเร็จ",
		"do.oldtools":      "Windows: ถอนการติดตั้ง guest tools ของแพลตฟอร์มเดิม (เช่น VMware Tools) ใน VM ใหม่", "do.ip": "ตรวจค่า IP ของ VM ใหม่ เครื่อง Windows ที่ใช้ IP แบบคงที่อาจต้องตั้งใหม่",
		"do.oldtools.failed":  "%s ยังติดตั้งอยู่ใน VM ใหม่: ถอนการติดตั้งไม่สำเร็จ ให้ถอนเองที่ console ของ VM (Programs and Features)",
		"do.oldtools.manual":  "%s ติดตั้งอยู่ใน VM ใหม่ และ hcimig ไม่ถอนให้ ถ้าไม่ใช้แล้ว ให้ถอนการติดตั้งใน VM นั้นเอง",
		"do.oldtools.nutanix": "%s ติดตั้งอยู่ใน VM ใหม่ และ hcimig ไม่ถอนให้ ถ้าไม่ใช้แล้ว ให้ถอนการติดตั้งใน VM นั้นเอง แต่ให้เก็บ \"Nutanix VirtIO\" กับ \"Nutanix VM Mobility\" ไว้: ถ้าไม่มีไดรเวอร์ของสองตัวนี้ Windows จะบูตไม่ขึ้น",
		"do.oldtools.unknown": "ตั้งไว้ให้ %s ถอนตัวเองเมื่อเปิด VM ใหม่ครั้งแรก แต่ไม่มีรายงานกลับมา ให้ดูใน VM ใหม่ว่ายังติดตั้งอยู่หรือไม่",
		"do.oldtools.pending": "hcimig จะถอน %s เมื่อเปิด VM ใหม่ครั้งแรก หน้าของเครื่องจะบอกผล",
		"do.oldtools.off":     "%s ยังอยู่ใน VM ใหม่ เพราะปิดการถอนไว้ ถ้าไม่ต้องการแล้ว ให้ถอนการติดตั้งใน VM นั้นเอง",
		"do.oldtools.net":     "หลังถอน %s มี IP ที่ไม่อยู่บนการ์ดเครือข่ายเดิมแล้ว ให้ตรวจการตั้งค่าเครือข่ายของ VM ใหม่",
		"oldtools":            "guest tools ของแพลตฟอร์มเดิม", "ot.none": "ไม่พบ", "ot.scheduled": "จะถอนตัวเองเมื่อเปิดเครื่องครั้งแรก", "ot.removing": "กำลังถอนใน VM ใหม่",
		"ot.removed": "ถอนแล้ว", "ot.removed.restart": "ถอนแล้ว (สมบูรณ์เมื่อ Windows รีสตาร์ตครั้งถัดไป)", "ot.kept": "ตั้งใจคงไว้", "ot.manual": "ยังติดตั้งอยู่: hcimig ไม่ถอนให้",
		"ot.failed": "ยังติดตั้งอยู่: การถอนไม่สำเร็จ", "ot.off": "คงไว้ (ปิดการถอน)", "ot.not-reported": "ไม่มีรายงานจาก VM ใหม่: ดูใน VM นั้น",
		"do.source":        "ต้นทางยังทำงานอยู่ ตามที่เลือกไว้ ให้ปิดหรือตัดออกจากเครือข่ายก่อนใช้ VM ใหม่ และลบเมื่อมั่นใจใน VM ใหม่แล้ว",
		"do.sourceoff":     "สั่งปิดต้นทางแล้ว ให้ตรวจว่าปิดจริง และลบเมื่อมั่นใจใน VM ใหม่แล้ว",
		"do.sourcenet":     "ต้นทางถูกตัดออกจากเครือข่ายแล้ว: การ์ดเครือข่ายถูกปิด แต่เครื่องยังทำงานอยู่ ให้เปิดการ์ดกลับเฉพาะเมื่อจะย้อนกลับ และลบต้นทางเมื่อมั่นใจใน VM ใหม่แล้ว",
		"do.source.wasoff": "ต้นทางปิดอยู่แล้วก่อนรอบสุดท้าย hcimig ไม่ได้สั่งปิด ให้ลบเมื่อมั่นใจใน VM ใหม่แล้ว",
		"do.source.boot":   "ต้นทางยังรัน boot image ของ hcimig อยู่ ส่วนระบบของตัวเองปิดอยู่ ให้ปิดเครื่อง ถ้าจะกลับไปใช้ ให้ถอด image ออกแล้วบูตจากดิสก์ของต้นทาง แต่อย่าบูตขณะที่ VM ใหม่อยู่ในเครือข่าย และลบต้นทางเมื่อมั่นใจใน VM ใหม่แล้ว",
		"do.source.file":   "ต้นทางเป็นไฟล์ image ของดิสก์ ให้เก็บไว้จนกว่าจะมั่นใจใน VM ใหม่",
		"do.tools.first":   "guest tools ของ HCI (vmTools) จะติดตั้งเองเมื่อเปิด VM ใหม่ครั้งแรก",
		"do.tools.look":    "ดูที่ console ของ VM ใหม่ว่า guest tools ของ HCI (vmTools) ทำงานหรือไม่: ตั้งไว้ให้ติดตั้งเมื่อเปิดครั้งแรก แต่ยังไม่มีอะไรรายงานผล ถ้าไม่ทำงาน ให้ติดตั้งจาก console ของ HCI",
		"do.agent":         "agent ของ hcimig ยังอยู่บนต้นทาง ตามที่เลือกไว้ ให้ถอนจากหน้าของเครื่องเมื่อไม่ใช้แล้ว", "do.warn": "อ่านคำเตือนจากการปรับระบบด้านบน",
		"do.asis":       "คงไว้ตามเดิม ตามที่เลือกไว้: ระบบที่คัดลอกมามีไดรเวอร์และการตั้งค่าของต้นทาง ไม่มีการเพิ่มหรือเปลี่ยนอะไรสำหรับปลายทาง ให้ตรวจว่าบูตที่ปลายทางได้: ในระบบต้องมีไดรเวอร์ของตัวควบคุมดิสก์และการ์ดเครือข่ายของปลายทาง การตั้งค่าเครือข่ายก็เป็นของต้นทางเช่นกัน ระบบที่ผูกการตั้งค่ากับ MAC ของการ์ดเดิม (udev rules หรือ HWADDR บน Linux รุ่นเก่า, IP แบบคงที่บน adapter ของ Windows) จะบูตขึ้นมาโดยไม่มีเครือข่าย จนกว่าจะตั้งค่าให้การ์ดใหม่",
		"do.idehidden":  "ดิสก์หายไปจากระบบของ VM ใหม่: ระบบมองไม่เห็นดิสก์ %d ลูกจาก %d ลูก VM ใช้ดิสก์ IDE ซึ่งระบบเห็นได้เพียงสามลูกแรก (มีสี่ช่อง ช่องหนึ่งเป็นไดรฟ์ CD) ดิสก์เหล่านั้นคัดลอกแล้วและอยู่บนแพลตฟอร์ม ให้ติดตั้งไดรเวอร์ดิสก์ VirtIO ในระบบ (มากับ guest tools ของ HCI) แล้วเปิด \"Support VirtIO\" ของ VM ระหว่างนี้ file system บนดิสก์เหล่านั้นจะไม่มีให้ใช้ และ software RAID ที่มีสมาชิกบนดิสก์นั้นจะทำงานแบบ degraded",
		"do.asis.ide":   "VM ใหม่ใช้ดิสก์ IDE และจะใช้ต่อไป: \"Support VirtIO\" ใน HCI ต้องมีไดรเวอร์ VirtIO ในระบบ ซึ่งไม่ได้ใส่ให้",
		"do.notadapted": "ไม่ได้ปรับระบบ: ไม่พบระบบ Linux หรือ Windows บนดิสก์ที่คัดลอกมา จึงไม่มีการปรับอะไรสำหรับ HCI ให้เปิด VM ใหม่แล้วตรวจว่าทำงานได้ ไดรเวอร์ การตั้งค่าเครือข่าย และ guest tools ต้องตั้งเอง",
		"do.encrypted":  "ไม่ได้ปรับระบบ: ระบบอยู่บน volume ที่เข้ารหัส (BitLocker หรือ LUKS) จึงคัดลอกมาตามเดิม และไม่มีการปรับอะไรข้างในสำหรับ HCI ให้เตรียม recovery key หรือ passphrase ไว้สำหรับการเปิดเครื่องครั้งแรก ส่วน guest tools ไดรเวอร์ VirtIO และการตั้งค่าเครือข่ายต้องตั้งเอง",
		"do.bitlocker":  "BitLocker: volume %s ไม่ได้เข้ารหัสบน VM ใหม่ เพราะ Windows ส่งให้ agent แบบถอดรหัสแล้ว ให้เปิด BitLocker อีกครั้งใน VM ใหม่ ถ้าจะใช้ TPM protector VM ใหม่ต้องมี TPM (การตั้งค่าของเครื่องนี้ \"TPM 2.0 บน VM ใหม่\")",
		"do.ide":        "VM ใหม่ใช้ดิสก์ IDE เมื่อ guest tools ทำงานแล้ว จะเปิด \"Support VirtIO\" ใน HCI ได้", "do.licence": "ตรวจไลเซนส์และ activation ที่ผูกกับฮาร์ดแวร์หรือ MAC",
		"p.copy.list": "รายการพื้นที่ว่างของ VMware ไม่ถูกต้องสำหรับเครื่องนี้ hcimig ตรวจพบ และทุกรอบหลังจากนั้นอ่านทั้งดิสก์",
		"foot":        "ตัวเลขเป็นค่าที่ manager บันทึกไว้ \"เทียบแล้ว\" คือปริมาณดิสก์ที่รอบนั้นครอบคลุม: รอบที่ใช้บันทึกการเขียนของต้นทางจะอ่านเฉพาะส่วนที่ถูกเขียนกับจุดตรวจบางจุด นับส่วนที่เหลือว่าครอบคลุมแล้วโดยไม่อ่านซ้ำ และบอกไว้ในหมายเหตุ \"ที่เปลี่ยน\" คือส่วนที่ต่างและเขียนลง VM ใหม่ \"ส่ง\" คือปริมาณที่ผ่านเครือข่ายหลังบีบอัด",
	},
}

func reportLang(l string) string {
	if l == "th" {
		return "th"
	}
	return "en"
}

// todo lists what is left for the person, from what the manager knows.
func (r *reportMachine) todo(w map[string]string) []string {
	if !r.Done {
		return []string{w["do.finish"]}
	}
	var t []string
	// Left as it is because it was asked for (a physical machine, a system
	// that may go back): not a fault, and the platform's tools and the old
	// platform's tools are no work to do here.
	asIs := r.NotAdapted == "asked"
	if asIs {
		t = append(t, w["do.asis"])
	} else if r.NotAdapted == "unknown" {
		t = append(t, w["do.notadapted"])
	} else if r.NotAdapted != "" {
		t = append(t, w["do.encrypted"])
	}
	if len(r.BitLocker) > 0 {
		t = append(t, fmt.Sprintf(w["do.bitlocker"], strings.Join(r.BitLocker, ", ")))
	}
	switch {
	case asIs || r.Tools == "running" || r.Tools == "installed" || r.Tools == "vm-gone":
	case r.ToolsInstalling:
		t = append(t, w["do.tools.running"])
	case r.Tools == "scheduled":
		// hcimig did not start the new VM: whoever does gets them then.
		t = append(t, w["do.tools.first"])
	case (r.Tools == "waiting" || r.Tools == "not-known") && !r.ToolsFailed:
		// Set to install by themselves, and nobody said how it went: they
		// may well run (SCP never says). "Install them" was wrong there.
		t = append(t, w["do.tools.look"])
	default:
		t = append(t, w["do.tools"])
	}
	windows := strings.Contains(strings.ToLower(r.OS), "windows") || r.Platform == "windows"
	switch {
	case asIs:
	case r.OldToolsSaid:
		// What the adaptation found, and what became of it: a line only
		// for what is left to do or to look at.
		for i := range r.OldTools {
			o := &r.OldTools[i]
			k := ""
			switch o.State {
			case "failed":
				k = "do.oldtools.failed"
			case "manual":
				k = "do.oldtools.manual"
				if o.Name == "Nutanix Guest Tools" {
					k = "do.oldtools.nutanix"
				}
			case "not-reported":
				k = "do.oldtools.unknown"
			case "scheduled", "removing":
				k = "do.oldtools.pending"
			case "off":
				k = "do.oldtools.off"
			}
			if k != "" {
				t = append(t, fmt.Sprintf(w[k], o.label()))
			}
			if o.NetChanged {
				t = append(t, fmt.Sprintf(w["do.oldtools.net"], o.label()))
			}
		}
	case windows && !r.OnSangfor:
		t = append(t, w["do.oldtools"])
	}
	if !asIs { // the as-is line says it for such a system
		t = append(t, w["do.ip"])
	}
	t = append(t, w[r.sourceTodo()])
	if r.KeepAgent && r.HasAgent {
		t = append(t, w["do.agent"])
	}
	if len(r.Warnings) > 0 {
		t = append(t, w["do.warn"])
	}
	if r.IDEHidden > 0 {
		t = append(t, fmt.Sprintf(w["do.idehidden"], r.IDEHidden, r.DiskCount))
	}
	if r.Bus == "ide" && asIs {
		t = append(t, w["do.asis.ide"])
	} else if r.Bus == "ide" {
		t = append(t, w["do.ide"])
	}
	if r.Licence != "" {
		t = append(t, fmt.Sprintf(w["do.licence.service"], r.Licence))
	} else {
		t = append(t, w["do.licence"])
	}
	t = append(t, w["do.backup"])
	return t
}

// sourceTodo: the word for what is left to do with the source, by what
// became of it and not by the choice alone: "it was told to shut down" was
// said of one that was off before hcimig came, and "it was left running" of
// a disk image file.
func (r *reportMachine) sourceTodo() string {
	switch {
	case r.SrcIdle == "file":
		return "do.source.file"
	case r.step("power.source-wasoff") != nil:
		return "do.source.wasoff"
	case r.Shutdown:
		return "do.sourceoff"
	case r.SrcIdle == "boot":
		return "do.source.boot"
	case r.SourceAfter == "disconnect":
		return "do.sourcenet"
	}
	return "do.source"
}

func reportDur(s float64) string { return durWords(s, nil) }

// durWords: a duration in the units of the report's language (w nil:
// English). The Thai report said "17 min 59 s" (lab, 2026-12-10).
func durWords(s float64, w map[string]string) string {
	u := func(k, en string) string {
		if v := w[k]; v != "" {
			return v
		}
		return en
	}
	d := time.Duration(s * float64(time.Second)).Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d %s", int(d.Seconds()), u("p.u.s", "s"))
	}
	if d < time.Hour {
		if d%time.Minute == 0 {
			return fmt.Sprintf("%d %s", int(d.Minutes()), u("p.u.min", "min"))
		}
		return fmt.Sprintf("%d %s %d %s", int(d.Minutes()), u("p.u.min", "min"), int(d.Seconds())%60, u("p.u.s", "s"))
	}
	if int(d.Minutes())%60 == 0 {
		return fmt.Sprintf("%d %s", int(d.Hours()), u("p.u.h", "h"))
	}
	return fmt.Sprintf("%d %s %d %s", int(d.Hours()), u("p.u.h", "h"), int(d.Minutes())%60, u("p.u.min", "min"))
}

func reportTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Format("2006-01-02 15:04:05 MST")
}

type reportCopyView struct {
	C      reportCopy
	Kind   string
	Result string
	Class  string
	Notes  []string
}

type reportView struct {
	M          *reportMachine
	w          map[string]string
	StateText  string
	StateClass string
	ToolsText  string
	// OldToolsText: the old platform's tools in the new system, in words;
	// empty when the adaptation did not say.
	OldToolsText string
	BusText      string
	NICText      string // the network cards after the cutover, and why
	Copies       []reportCopyView
	Todo         []string
	Adapt        []string // the adaptation's results as sentences
	Steps        []reportStepView
}

type reportStepView struct {
	S      reportStep
	Name   string
	Result string
	Class  string
}

func (v reportView) YN(b bool) string {
	if b {
		return v.w["yes"]
	}
	return v.w["no"]
}

// FreezeText: "no" alone would read as a choice where there is none.
func (v reportView) FreezeText() string {
	if v.M.FreezeNA {
		return v.w["freeze.na"]
	}
	return v.YN(v.M.Freeze)
}

// ShadowText: how a Windows machine's volumes were held for its last copy.
func (v reportView) ShadowText() string {
	n := v.M.Shadow
	if n == nil {
		return ""
	}
	s := v.w["shadow."+n.Mode]
	if s == "" {
		return ""
	}
	if len(n.Live) > 0 && len(n.Volumes)+len(n.Apart) == 0 {
		return "" // not one volume had a shadow copy: said by its own row
	}
	if n.Mode == "volumes" && len(n.Volumes) < 2 {
		s = v.w["shadow.one"]
	}
	s = fmt.Sprintf(s, len(n.Volumes))
	if n.Mode == "writers" {
		s += " " + fmt.Sprintf(v.w["shadow.took"], len(n.Writers))
		if len(n.Failed) > 0 {
			s += " " + fmt.Sprintf(v.w["shadow.failed"], strings.Join(n.Failed, "; "))
		}
	}
	if len(n.Apart) > 0 {
		s += " " + fmt.Sprintf(v.w["shadow.apart"], strings.Join(n.Apart, ", "))
	}
	return s
}

func (v reportView) ScheduleText() string {
	if v.M.Schedule > 0 {
		return fmt.Sprintf(v.w["every"], v.M.Schedule)
	}
	return v.w["off"]
}

// stateText: the machine's state in the report's language.
func stateText(r *reportMachine, w map[string]string) string {
	if r.Back != nil && w["p.res.back"] != "" {
		// "FAILED" would be wrong for it: nothing failed, a person decided.
		return w["p.res.back"]
	}
	if s := w["st."+r.State]; s != "" {
		return s
	}
	return r.State
}

// reportViewOf: one machine's texts. One at a time: a report of thousands
// of machines does not hold every machine's copies as text at once.
func reportViewOf(r *reportMachine, w map[string]string) reportView {
	{
		v := reportView{M: r, w: w, StateText: stateText(r, w), Todo: r.todo(w)}
		switch r.State {
		case "done":
			v.StateClass = "ok"
		case "failed":
			v.StateClass = "bad"
		}
		v.ToolsText = "—"
		if r.Done {
			v.ToolsText = w["t."+r.Tools]
			if r.Tools == "" {
				v.ToolsText = w["t.none"]
			}
		}
		if r.Done && r.OldToolsSaid {
			v.OldToolsText = oldToolsText(r.OldTools, w)
		}
		v.BusText = w["notyet"]
		if r.Bus == "" && r.BackBus != "" {
			v.BusText = w[r.BackBus] // cut over and taken back: the VM is there, with this
		}
		if r.Bus != "" {
			v.BusText = w[r.Bus]
		}
		if r.NIC != "" {
			v.NICText = nicReportText(r.NIC, r.NICWhy, w)
		}
		for _, c := range r.Copies {
			cv := reportCopyView{C: c, Kind: w["copy"], Result: w[c.Result]}
			if c.Final {
				cv.Kind = w["final"]
			}
			switch c.Result {
			case "ok":
				cv.Class = "ok"
			case "failed":
				cv.Class = "bad"
			}
			switch {
			case c.Note == "unchanged":
				cv.Notes = append(cv.Notes, w["unchanged"])
			case c.Note != "":
				cv.Notes = append(cv.Notes, c.Note)
			}
			wr := transfer.Human(c.Written)
			if c.Named > 0 && c.Named != c.Written {
				wr = fmt.Sprintf(w["written.named"], transfer.Human(c.Named), transfer.Human(c.Written))
			}
			if c.NotRead > 0 && c.Checked > 0 {
				cv.Notes = append(cv.Notes, fmt.Sprintf(w["onlywritten.checked"], wr, transfer.Human(c.Checked), transfer.Human(c.NotRead)))
			} else if c.NotRead > 0 {
				cv.Notes = append(cv.Notes, fmt.Sprintf(w["onlywritten"], wr, transfer.Human(c.NotRead)))
			}
			if c.NotRead > 0 && c.WholeDisks > 0 {
				cv.Notes = append(cv.Notes, fmt.Sprintf(w["onlywritten.whole"], c.WholeDisks, transfer.Human(c.Whole)))
			}
			if c.Why != "" {
				cv.Notes = append(cv.Notes, w["why."+c.Why])
			}
			if c.Retry > 0 {
				cv.Notes = append(cv.Notes, fmt.Sprintf(w["retry"], c.Retry))
			}
			if c.ReadErrs > 0 {
				cv.Notes = append(cv.Notes, fmt.Sprintf(w["readerrs"], c.ReadErrs))
			}
			v.Copies = append(v.Copies, cv)
		}
		for _, l := range adaptLines(r) {
			v.Adapt = append(v.Adapt, adaptText(l, w))
		}
		for _, s := range r.Steps {
			sv := reportStepView{S: s, Name: r.stepName(w, s.Step), Result: w[s.Result]}
			if sv.Name == "" {
				sv.Name = s.Step
			}
			switch s.Result {
			case "ok":
				sv.Class = "ok"
			case "failed":
				sv.Class = "bad"
			}
			v.Steps = append(v.Steps, sv)
		}
		return v
	}
}

func tierText(r *reportMachine) string {
	if r.AppGroup == "" {
		return ""
	}
	if r.AppTier < 1 {
		return "1"
	}
	return fmt.Sprint(r.AppTier)
}

func verifyNum(r *reportMachine, n int64) string {
	if r.Verified.IsZero() {
		return ""
	}
	return fmt.Sprint(n)
}

// renderReportCSV makes one line per machine. The column names are English
// in both languages: the file is for a spreadsheet or another program.
func renderReportCSV(ms []*reportMachine) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("\xef\xbb\xbf") // so that a spreadsheet reads the file as UTF-8
	cw := csv.NewWriter(&b)
	cw.Write(append([]string{"machine", "source", "platform", "system", "state", "new_vm", "vm_id", "destination", "disk_bytes", "copies", "copy_seconds",
		"changed_bytes", "sent_bytes", "first_copy", "cutover_at", "cutover_seconds", "disk_after_cutover", "hci_tools", "warnings",
		"verified_at", "verify_compared_bytes", "verify_repaired_bytes", "unreadable_bytes", "unreadable_accepted",
		// Added at the end, so that a sheet built on the columns before keeps working.
		"scp_pool", "scp_tenant", "scp_group", "scp_handover", "scp_handover_at", "network", "datastore", "nic_after_cutover",
		"roles", "role_accepted", "app_group", "app_tier"},
		// The hand-off record (handoff.go), again at the end; and after it
		// "result": what stands behind the state (reportResult).
		// "old_tools": the old platform's guest tools in the new system
		// and what became of each (oldtools.go), after every column before.
		append(append([]string(nil), handoffCols...), "result", "old_tools")...))
	ts := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Format(time.RFC3339)
	}
	for _, r := range ms {
		unread, accepted := "", ""
		if r.Unreadable != nil {
			unread, accepted = fmt.Sprint(r.Unreadable.Bytes), fmt.Sprint(r.Unreadable.Accepted)
		}
		// Every cell made safe: names come from the platforms.
		cw.Write(proto.CSVRow(append([]string{r.Name, r.Source, r.Platform, r.OS, r.State, r.VMName, r.VMID, r.Destination, fmt.Sprint(r.DiskBytes), fmt.Sprint(len(r.Copies)),
			fmt.Sprint(int64(r.CopySeconds)), fmt.Sprint(r.Changed), fmt.Sprint(r.Wire), ts(r.FirstCopy), ts(r.CutoverAt), fmt.Sprint(int64(r.CutoverSecs)),
			r.Bus, r.Tools, fmt.Sprint(len(r.Warnings)), ts(r.Verified), verifyNum(r, r.VerifyCompared), verifyNum(r, r.VerifyRepaired), unread, accepted,
			r.Pool, r.Tenant, r.VMGroup, r.Handover, ts(r.HandoverAt), r.Network, r.Storage, r.NIC,
			r.RoleNames, map[bool]string{true: "true"}[r.RoleAccepted], r.AppGroup, tierText(r)}, append(handoffCells(r.Handoff), reportResult(r), oldToolsCell(r))...)))
	}
	cw.Flush()
	return b.Bytes(), cw.Error()
}

func (m *Manager) hMigrationReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	q := r.URL.Query()
	only := q.Get("job")
	acct := acctOf(r)
	m.mu.Lock()
	ms := m.reportOfMany(reportPick{only: only, wave: q.Get("wave"), group: q.Get("app_group"), acct: acct})
	if only != "" && len(ms) == 0 {
		m.mu.Unlock()
		fail(w, 404, fmt.Errorf("no such job"))
		return
	}
	version := m.cfg.Version
	opt := reportOptions{Zone: reportZone(q.Get("tz")), Customer: m.Options.ReportCustomer, Logo: m.Options.ReportLogo,
		Solo: only != "", Brief: q.Get("full") != "1", Kind: "all"}
	switch {
	case q.Get("app_group") != "":
		opt.Kind, opt.Name = "group", q.Get("app_group")
	case q.Get("wave") != "":
		opt.Kind, opt.Name = "wave", q.Get("wave")
	}
	if !opt.Solo {
		opt.Groups = m.reportGroups(ms)
		if acct != nil && acct.Role != RoleAdmin {
			// A group with a machine outside the account's scope: its
			// holds and decisions name machines the account does not see.
			var mine []reportGroup
			for _, g := range opt.Groups {
				if ag := m.AppGroups[g.Name]; ag != nil && m.groupSees(acct, ag, m.groupJobs(g.Name)) {
					mine = append(mine, g)
				}
			}
			opt.Groups = mine
		}
	}
	m.mu.Unlock()
	if c := strings.TrimSpace(q.Get("customer")); c != "" {
		opt.Customer = clip(c, 120)
	}
	if q.Get("rows") != "cards" {
		// The steps of each cutover: the page's lines and the CSV's
		// "result" rest on them. Read once per machine and kept until its
		// record changes (reportTrails).
		m.reportTrails(ms)
	}
	now := time.Now()
	name := "hcimig-report-" + now.Format("2006-01-02-1504")
	if only != "" && len(ms) == 1 {
		name = "hcimig-report-" + safeFileName(ms[0].Name) + "-" + now.Format("2006-01-02-1504")
	}
	var body []byte
	var err error
	html := false
	if q.Get("format") == "csv" && q.Get("rows") == "cards" {
		// One line per network card (handoff.go).
		body, err = renderCardsCSV(ms)
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		name = strings.Replace(name, "hcimig-report-", "hcimig-cards-", 1) + ".csv"
	} else if q.Get("format") == "csv" {
		body, err = renderReportCSV(ms)
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		name += ".csv"
	} else {
		html = true
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		name += ".html"
		if opt.Brief || opt.Solo || len(ms) <= reportFullMax {
			body, err = renderReport(ms, q.Get("lang"), version, now, opt)
			html = false
		}
	}
	if err != nil {
		fail(w, 500, err)
		return
	}
	disp := "attachment"
	if q.Get("view") == "1" {
		disp = "inline"
	}
	w.Header().Set("Content-Disposition", disp+`; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	m.tr.Event(trace.Info, "api", "migration report downloaded by "+r.RemoteAddr, trace.F{"remote": r.RemoteAddr, "machines": len(ms), "job": only, "format": q.Get("format")})
	if html {
		// Many machines, every one in full: written page by page as it is
		// made, not held whole in memory.
		bw := bufio.NewWriterSize(w, 64<<10)
		if err := renderReportTo(bw, ms, q.Get("lang"), version, now, opt); err != nil {
			m.tr.Event(trace.Warn, "api", "the migration report could not be written to its end: "+err.Error(), nil)
			return
		}
		bw.Flush()
		return
	}
	w.Write(body)
}

// safeFileName keeps letters, digits, dot, dash and underscore.
func safeFileName(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			b.WriteRune(c)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "machine"
	}
	return b.String()
}

// toolsInstalling: the tools install set up at the cutover may still be at
// work in the new VM: it said it started and has not said its last word, or
// it has said nothing yet and the new VM started less than toolsWait ago.
func toolsInstalling(j *Job) bool {
	if rp := j.ToolsReport; rp != nil {
		return rp.Event == "start" || rp.Event == "try"
	}
	return j.ToolsSince != nil && time.Since(*j.ToolsSince) < toolsWait
}
