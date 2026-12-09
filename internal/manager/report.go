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

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"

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
	Result   string // ok | failed | stopped
	Compared int64
	// NotRead, Written: a copy that read only what was written since the
	// copy before (Written) and did not read the rest again (NotRead).
	NotRead, Written, Checked int64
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
	Created                 time.Time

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
	Bus                             string // virtio | ide | "" (not cut over)
	// NIC: the model of the network cards after the cutover (virtio,
	// e1000, ...) and why (Job.NICWhy); "" = not cut over, or a VM a
	// person operates.
	NIC, NICWhy string

	// Options
	Freeze, Shutdown, Start, KeepMAC, KeepAgent, HasAgent, VirtioOff bool
	SourceAfter                                                      string // keep | disconnect | shutdown
	Schedule                                                         int

	// Numbers
	Copies      []reportCopy
	CopySeconds float64
	Wire        int64
	Changed     int64
	FirstCopy   time.Time
	CutoverAt   time.Time // when the new VM was switched to its own disk
	CutoverSecs float64
	Done        bool
	// The latest copy that compared every block (a verify): when, how much
	// it compared and how much differed and was written again.
	Verified       time.Time
	VerifyCompared int64
	VerifyRepaired int64
	// Unreadable: source ranges a copy could not read, and whether the
	// operator chose to cut over with zeros there (unreadable.go).
	Unreadable *UnreadableNote `json:"unreadable,omitempty"`

	Tools      string // running | installed (the guest's own report) | waiting | not-known | vm-gone | missing | unknown (older jobs) | scheduled | ""
	Adaptation []string
	Warnings   []string
	AgentCopy  string
	ListWrong  bool
	NotAdapted string // see Job.NotAdapted
	IDEHidden  int    // see Job.IDEHidden
	DiskCount  int    // disks of the new VM
	Record     []string
	FinalNo    int          // number of the final copy that ended the migration
	Steps      []reportStep // the cutover's steps (reportSteps)
}

// reportData builds the report's content. m.mu held by the caller.
// reportOf is one job's part of the report. m.mu held.
func (m *Manager) reportOf(j *Job) *reportMachine {
	r := &reportMachine{ID: j.ID, Name: j.Name, State: j.State, Detail: j.Detail, Created: j.Created, Wave: j.Wave,
		Destination: j.Destination, Freeze: j.Freeze, Shutdown: j.after() == "shutdown", SourceAfter: j.after(), Start: j.StartDest, KeepMAC: j.KeepMAC,
		KeepAgent: j.KeepAgent, Schedule: j.IntervalMin, VirtioOff: j.Params["virtio"] == "off", Done: j.State == "done",
		Tools: j.Tools, ListWrong: j.NoAlloc, NotAdapted: j.NotAdapted, IDEHidden: j.IDEHidden}
	if j.Spec != nil {
		r.DiskCount = len(j.Spec.DiskMB)
	}
	if tr := j.ToolsReport; tr != nil && tr.Event == "ok" && r.Tools != "running" {
		// The platform has not said (or cannot say) that the tools run,
		// but the install inside the new VM reported its own success:
		// not something left to do (the lab, 2026-12-05).
		r.Tools = "installed"
	}
	if n := m.Nodes[j.SourceNode]; n != nil {
		r.Source, r.Via, r.HasAgent = n.Name, n.Via, n.AgentFiles != nil
		if mc := jobMachine(j, n.Machine); mc != nil {
			r.SourceKnown, r.OnSangfor = true, onSangfor(mc)
			r.Platform, r.OS, r.Kernel, r.Firmware, r.CPUs, r.MemoryMB = mc.Platform, mc.OS, mc.Kernel, mc.Firmware, mc.CPUs, mc.MemoryMB
			for _, d := range mc.Disks {
				if len(j.Disks) > 0 && !contains(j.Disks, d.Name) {
					continue
				}
				r.Disks = append(r.Disks, d.Name+" "+transfer.Human(d.Size))
				r.DiskBytes += d.Size
			}
			for _, c := range mc.NICs {
				r.NICs = append(r.NICs, strings.TrimSpace(c.Name+" "+c.MAC+" "+strings.Join(c.Addrs, ", ")))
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
			Changed: p.Changed, Wire: p.Wire, ReadErrs: p.ReadErrs, Retry: p.Retry, Result: "ok"}
		switch {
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
			c.NotRead, c.Written, c.Checked = p.NotRead, p.Written, p.Checked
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
		if p.Final && p.OK && r.Done {
			r.FinalNo = c.No
			r.CutoverSecs = p.Cutover
			r.CutoverAt = p.Start.Add(time.Duration(p.Cutover * float64(time.Second)))
			if j.CutoverAsked != nil && p.Cutover == 0 {
				r.CutoverAt = p.Start.Add(time.Duration(p.Seconds * float64(time.Second)))
			}
			r.Bus = "ide"
			if p.Virtio && !r.VirtioOff {
				r.Bus = "virtio"
			}
			if r.Tools == "" && p.Tools {
				r.Tools = "scheduled"
			}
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
	r.Record = append(r.Record, m.fullLog(j)...)
	return r
}

func (m *Manager) reportData(only string) []*reportMachine {
	var out []*reportMachine
	if only != "" {
		if j := m.Jobs[only]; j != nil {
			out = append(out, m.reportOf(j))
		}
	} else {
		for _, j := range m.Jobs {
			out = append(out, m.reportOf(j))
		}
	}
	for _, a := range m.archive {
		if a.Report != nil && (only == "" || only == a.ID) {
			out = append(out, a.Report)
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
		"a.tools": "HCI tools: set to install by themselves at the first start of the new VM.", "a.net.scheduled": "Fixed IP settings: given back by themselves at the first start (%s).",
		"a.net.dhcp": "IP settings: the system uses DHCP; nothing to give back.", "a.net.not": "Fixed IP settings: NOT given back (%s). Type them on the new VM's console.",
		"a.net.off": "Fixed IP settings: not given back; this is switched off in Settings.", "a.none": "Nothing was adapted.", "a.enc": "Encrypted system volume: %s.",
		"a.agent":      "hcimig's own files in the copied system: %s removed, %s not found, %s refused, %s skipped.",
		"s.pass.start": "Final copy started", "s.source.freeze": "Writes on the source held", "s.source.vss": "Shadow copy taken on the source (VSS)", "s.source.snapshot": "Snapshot of the source taken",
		"s.disk.send": "Disk compared and sent", "s.source.snapshot-remove": "Snapshot of the source removed", "s.source.thaw": "Writes on the source released", "s.finalize": "Copied system adapted for HCI",
		"s.pass.done": "Final copy finished", "s.cleanup.agent": "hcimig removed from the source", "s.boot.switch-to-disk": "New VM switched to its own disk", "s.power.source-off": "Source shut down", "s.power.source-keep": "Source not shut down",
		"s.power.dest-on": "New VM started", "s.tools.load": "HCI's tools image put into the new VM",
		"title": "Migration report", "made": "Made", "by": "by hcimig build", "machines": "Machines", "none": "No machine has been set up for migration yet.",
		"summary": "Summary", "machine": "Machine", "from": "From", "to": "New VM", "state": "State", "size": "Disks", "sent": "Sent over the network",
		"copies": "Copies", "copytime": "Time spent copying", "cutover": "Cutover", "cutoverat": "Cut over at", "cutovertook": "Cutover took", "tools": "HCI tools",
		"verified": "Compared every block", "verifycompared": "compared", "verifyrepaired": "differences repaired:",
		"source": "Source", "newvm": "New VM on the destination", "options": "Options chosen", "numbers": "Numbers", "os": "System", "platform": "Read through",
		"firmware": "Firmware", "cpu": "CPU and memory", "disks": "Disks", "nics": "Network cards", "dest": "Destination", "network": "Network", "storage": "Storage",
		"pool": "SCP resource pool", "tenant": "Tenant", "vmgroup": "VM group", "handover": "Hand-over to SCP", "ho_waiting": "at the cutover", "ho_running": "running now", "ho_done": "done: the VM is in its tenant", "ho_failed": "failed: not yet in its tenant",
		"vmid": "VM id", "macs": "MAC addresses", "bus": "Disk after the cutover", "nic": "Network cards after the cutover",
		"nic.driver": "%s: the system carries the VirtIO network driver", "nic.no-driver": "%s: the system was not found to carry the VirtIO network driver",
		"nic.job": "%s: this machine's setting", "nic.platform": "%s: the platform did not take the model asked for; see the warnings",
		"a.virtionet.yes": "Network driver: the system has the VirtIO network driver; the new VM's network cards are VirtIO.", "a.virtionet.no": "Network driver: the system has no VirtIO network driver; the new VM's network cards are e1000.",
		"freeze": "Pause the source for the final copy", "shutdown": "The source at cutover", "after.keep": "left running, on the network", "after.disconnect": "network cards disabled, left running", "after.shutdown": "shut down",
		"start": "Start the new VM after cutover", "keepmac": "Same MAC addresses as the source", "agent": "Remove the agent from the source", "schedule": "Copy on a schedule",
		"yes": "Yes", "no": "No", "every": "every %d minutes", "off": "off", "num": "No.", "started": "Started", "took": "Took", "kind": "Kind", "compared": "Compared",
		"changed": "Changed", "wire": "Sent", "result": "Result", "copy": "copy", "final": "final copy", "ok": "done", "failed": "FAILED", "stopped": "stopped by a person",
		"unchanged": "the source had not changed; it was checked, not read again", "onlywritten": "read only what was written since the copy before (%s); the other %s were not read again",
		"onlywritten.checked": "read only what was written since the copy before (%s) and a check sample (%s); the other %s were not read again",
		"onlywritten.whole":   "%d disk(s) (%s) had no record of what was written and were compared in full",
		"why.record-wrong":    "a check in this copy caught the source's record of what was written being wrong; the copy then compared every block",
		"why.verify":          "compared every block, and read the new VM's disks again for it",
		"why.audit":           "compared every block, to check the source's record of what was written",
		"why.no-record":       "compared every block: the source's record of what was written is no longer used for this machine",
		"why.all":             "compared every block: no record of what was written since the copy before was used", "retry": "automatic try %d", "readerrs": "%d unreadable areas replaced by zeros",
		"adaptation": "What the adaptation did in the copied system", "warnings": "Warnings from the adaptation", "todo": "Left to do", "record": "Record",
		"firstcopy": "First copy started", "virtio": "VirtIO", "ide": "IDE", "notyet": "not cut over yet", "manual": "a VM made by hand", "sourcegone": "the source is no longer listed; taken from the job",
		"st.new": "set up, no VM yet", "st.provisioned": "new VM created, waiting for it to report in", "st.ready": "ready for the first copy", "st.syncing": "copying",
		"st.synced": "copied; waiting for the next copy or the cutover", "st.cutover": "cutting over", "st.done": "migrated", "st.failed": "FAILED",
		"t.running": "installed: the new VM started its system", "t.waiting": "not reported yet: open the VM's console", "t.not-known": "not known from this platform: open the VM's console", "t.vm-gone": "the VM is no longer on the platform", "t.missing": "NOT running: install them from HCI's console", "t.unknown": "not known (HCI could not be asked)",
		"t.scheduled": "set to install at the first start", "t.none": "not installed by hcimig", "t.installed": "installed: the install inside the new VM reported success",
		"do.finish": "The migration is not finished.", "do.tools": "Install the HCI tools (vmTools) in the new VM from HCI's console.",
		"do.oldtools": "Windows: uninstall the old platform's tools (for example VMware Tools) in the new VM.", "do.ip": "Check the new VM's IP settings; a Windows machine with a fixed address may need it set again.",
		"do.source":    "The source was left running: shut it down or disconnect it before the new VM is used, then delete it when you are satisfied.",
		"do.sourceoff": "The source was told to shut down: check that it is off, and delete it when you are satisfied with the new VM.",
		"do.sourcenet": "The source was taken off the network (its network cards were disabled; it still runs): check that, and enable the cards again only to go back. Delete it when you are satisfied with the new VM.",
		"do.agent":     "The hcimig agent was kept on the source: remove it from the machine's page when it is no longer needed.", "do.warn": "Read the warnings from the adaptation above.",
		"do.asis":       "Left as it is, as chosen: the copied system has the drivers and settings it had on the source; nothing was added or changed for the destination. Check that it starts there: it needs the driver of the destination's disk controller and network card in itself. Its network settings are the source's too: a system that ties them to the old card's hardware address (udev rules or HWADDR on older Linux, a fixed address on a Windows adapter) comes up without network on the new card until that is set in the system.",
		"do.idehidden":  "DISKS MISSING IN THE SYSTEM: %d of the new VM's %d disks are not visible to its system. The VM runs on IDE disks, and IDE shows a system only the first three (four places, one is the CD drive). The disks were copied and are on the platform. Get the VirtIO disk driver into the system (the HCI tools bring it), then switch on \"Support VirtIO\" for the VM; until then file systems on those disks are missing and a software RAID set with a member there runs degraded.",
		"do.asis.ide":   "The new VM runs on an IDE disk and stays on it: \"Support VirtIO\" in HCI needs the VirtIO driver inside the system, and none was added.",
		"do.notadapted": "NOT ADAPTED: no Linux or Windows system was recognized on the copied disks, so nothing was changed for HCI. Start the new VM and check that it runs; drivers, network settings and the HCI tools are work by hand.",
		"do.encrypted":  "NOT ADAPTED: the system is on an encrypted volume (BitLocker or LUKS). It was copied as it is and nothing inside it was changed for HCI. Have the recovery key or passphrase at hand for the first start; the HCI tools, the VirtIO driver and the network settings are work by hand.",
		"do.ide":        "The new VM runs on an IDE disk: once the HCI tools run, \"Support VirtIO\" can be switched on in HCI.", "do.licence": "Check licences and activation that are tied to hardware or a MAC address.",
		"do.list": "VMware's list of unused disk areas was caught being wrong for this machine; every copy after that read the whole disk.", "do.none": "Nothing.",
		"foot": "Numbers are what the manager recorded. \"Compared\" is how much of the disks a copy covered: a copy that goes by the source's record of what was written reads only that and some check places, counts the rest as covered without reading it again, and says so in its note; \"Changed\" is what differed and was written to the new VM; \"Sent\" is what crossed the network after compression.",
	},
	"th": {
		"for": "จัดทำสำหรับ", "steps": "ขั้นตอนของ Cutover ตามลำดับ", "step": "ขั้นตอน", "time": "เสร็จเมื่อ", "skipped": "ข้าม", "zone": "เวลาที่แสดงเป็นเขตเวลา", "recordclock": "เวลาตามนาฬิกาของ manager",
		"a.virtio.yes": "ไดรเวอร์ดิสก์: ระบบมีไดรเวอร์ VirtIO และบูตจากดิสก์ VirtIO ได้", "a.virtio.no": "ไดรเวอร์ดิสก์: ระบบไม่มีไดรเวอร์ VirtIO ดิสก์ของ VM ใหม่จึงใช้ IDE ต่อไป",
		"a.tools": "เครื่องมือของ HCI: ตั้งให้ติดตั้งเองเมื่อเปิด VM ใหม่ครั้งแรก", "a.net.scheduled": "ค่า IP แบบกำหนดเอง: จะถูกคืนเองเมื่อเปิดเครื่องครั้งแรก (%s)",
		"a.net.dhcp": "การตั้งค่า IP: ระบบใช้ DHCP ไม่มีอะไรต้องคืน", "a.net.not": "ค่า IP แบบกำหนดเอง: ไม่ได้คืนให้ (%s) ต้องพิมพ์เองที่ console ของ VM ใหม่",
		"a.net.off": "ค่า IP แบบกำหนดเอง: ไม่ได้คืนให้ เพราะปิดไว้ใน การตั้งค่า", "a.none": "ไม่มีการปรับระบบ", "a.enc": "System volume ถูกเข้ารหัส: %s",
		"a.agent":      "ไฟล์ของ hcimig ในระบบที่คัดลอกมา: ลบแล้ว %s ไม่พบ %s ถูกปฏิเสธ %s ข้าม %s",
		"s.pass.start": "เริ่มคัดลอกรอบสุดท้าย", "s.source.freeze": "พักการเขียนบนเครื่องต้นทาง", "s.source.vss": "สร้าง shadow copy บนเครื่องต้นทาง (VSS)", "s.source.snapshot": "สร้าง snapshot ของเครื่องต้นทาง",
		"s.disk.send": "เทียบและส่งดิสก์", "s.source.snapshot-remove": "ลบ snapshot ของเครื่องต้นทาง", "s.source.thaw": "ปล่อยการเขียนบนเครื่องต้นทาง", "s.finalize": "ปรับระบบที่คัดลอกมาให้เข้ากับ HCI",
		"s.pass.done": "จบการคัดลอกรอบสุดท้าย", "s.cleanup.agent": "ลบ hcimig ออกจากเครื่องต้นทาง", "s.boot.switch-to-disk": "สลับ VM ใหม่ไปบูตจากดิสก์ของตัวเอง", "s.power.source-off": "ปิดเครื่องต้นทาง", "s.power.source-keep": "ไม่ได้ปิดเครื่องต้นทาง",
		"s.power.dest-on": "เปิด VM ใหม่", "s.tools.load": "ใส่ image เครื่องมือของ HCI ใน VM ใหม่",
		"title": "รายงานการย้ายเครื่อง", "made": "จัดทำเมื่อ", "by": "โดย hcimig build", "machines": "จำนวนเครื่อง", "none": "ยังไม่มีเครื่องที่ตั้งค่าการย้าย",
		"summary": "สรุป", "machine": "เครื่อง", "from": "ต้นทาง", "to": "VM ใหม่", "state": "สถานะ", "size": "ดิสก์", "sent": "ส่งผ่านเครือข่าย",
		"copies": "รอบคัดลอก", "copytime": "เวลาที่ใช้คัดลอก", "cutover": "Cutover", "cutoverat": "Cutover เมื่อ", "cutovertook": "Cutover ใช้เวลา", "tools": "เครื่องมือของ HCI",
		"verified": "เทียบข้อมูลทุก block", "verifycompared": "ที่เทียบแล้ว", "verifyrepaired": "ส่วนที่ไม่ตรงและเขียนใหม่:",
		"source": "เครื่องต้นทาง", "newvm": "VM ใหม่บนปลายทาง", "options": "ตัวเลือกที่ใช้", "numbers": "ตัวเลข", "os": "ระบบ", "platform": "อ่านผ่าน",
		"firmware": "Firmware", "cpu": "CPU และหน่วยความจำ", "disks": "ดิสก์", "nics": "การ์ดเครือข่าย", "dest": "ปลายทาง", "network": "เครือข่าย", "storage": "Storage",
		"pool": "Resource pool ของ SCP", "tenant": "Tenant", "vmgroup": "VM group", "handover": "การส่งมอบให้ SCP", "ho_waiting": "ตอน cutover", "ho_running": "กำลังทำ", "ho_done": "เสร็จแล้ว: VM อยู่ใน tenant", "ho_failed": "ล้มเหลว: ยังไม่อยู่ใน tenant",
		"vmid": "VM id", "macs": "MAC address", "bus": "ดิสก์หลัง Cutover", "nic": "การ์ดเครือข่ายหลัง Cutover",
		"nic.driver": "%s: ระบบมีไดรเวอร์เครือข่าย VirtIO", "nic.no-driver": "%s: ไม่พบไดรเวอร์เครือข่าย VirtIO ในระบบ",
		"nic.job": "%s: ตามค่าที่ตั้งไว้ของเครื่องนี้", "nic.platform": "%s: แพลตฟอร์มไม่รับรุ่นที่ขอ ดูคำเตือน",
		"a.virtionet.yes": "ไดรเวอร์เครือข่าย: ระบบมีไดรเวอร์เครือข่าย VirtIO การ์ดเครือข่ายของ VM ใหม่เป็น VirtIO", "a.virtionet.no": "ไดรเวอร์เครือข่าย: ระบบไม่มีไดรเวอร์เครือข่าย VirtIO การ์ดเครือข่ายของ VM ใหม่เป็น e1000",
		"freeze": "หยุดเครื่องต้นทางชั่วคราวในรอบสุดท้าย", "shutdown": "เครื่องต้นทางตอน Cutover", "after.keep": "เปิดทำงานต่อ อยู่บนเครือข่าย", "after.disconnect": "ปิดการ์ดเครือข่าย เครื่องยังทำงานต่อ", "after.shutdown": "ปิดเครื่อง",
		"start": "เปิด VM ใหม่หลัง Cutover", "keepmac": "ใช้ MAC address เดียวกับต้นทาง", "agent": "ลบ agent ออกจากเครื่องต้นทาง", "schedule": "คัดลอกตามรอบเวลา",
		"yes": "ใช่", "no": "ไม่", "every": "ทุก %d นาที", "off": "ปิด", "num": "รอบที่", "started": "เริ่ม", "took": "ใช้เวลา", "kind": "ชนิด", "compared": "เทียบแล้ว",
		"changed": "ที่เปลี่ยน", "wire": "ส่ง", "result": "ผล", "copy": "คัดลอก", "final": "รอบสุดท้าย", "ok": "สำเร็จ", "failed": "ล้มเหลว", "stopped": "ผู้ใช้สั่งหยุด",
		"unchanged": "ต้นทางไม่เปลี่ยน จึงตรวจเท่านั้น ไม่ได้อ่านซ้ำ", "onlywritten": "อ่านเฉพาะส่วนที่ถูกเขียนหลังรอบก่อน (%s) ส่วนที่เหลือ %s ไม่ได้อ่านซ้ำ",
		"onlywritten.checked": "อ่านเฉพาะส่วนที่ถูกเขียนหลังรอบก่อน (%s) และสุ่มตรวจอีก %s ส่วนที่เหลือ %s ไม่ได้อ่านซ้ำ",
		"onlywritten.whole":   "ดิสก์ %d ลูก (%s) ไม่มีบันทึกว่าถูกเขียนตรงไหน จึงเทียบทั้งลูก",
		"why.record-wrong":    "การตรวจในรอบนี้พบว่าบันทึกการเขียนของต้นทางผิด รอบนี้จึงเทียบทุก block",
		"why.verify":          "เทียบทุก block และอ่านดิสก์ของ VM ใหม่ซ้ำเพื่อการนี้",
		"why.audit":           "เทียบทุก block เพื่อตรวจบันทึกการเขียนของต้นทาง",
		"why.no-record":       "เทียบทุก block: ไม่ใช้บันทึกการเขียนของต้นทางกับเครื่องนี้อีก",
		"why.all":             "เทียบทุก block: ไม่ได้ใช้บันทึกว่ามีอะไรถูกเขียนหลังรอบก่อน", "retry": "ลองใหม่อัตโนมัติครั้งที่ %d", "readerrs": "อ่านไม่ได้ %d ช่วง แทนด้วยศูนย์",
		"adaptation": "สิ่งที่การปรับระบบทำในระบบที่คัดลอกมา", "warnings": "คำเตือนจากการปรับระบบ", "todo": "สิ่งที่ต้องทำต่อ", "record": "บันทึก",
		"firstcopy": "เริ่มคัดลอกครั้งแรก", "virtio": "VirtIO", "ide": "IDE", "notyet": "ยังไม่ได้ Cutover", "manual": "VM ที่สร้างเอง", "sourcegone": "เครื่องต้นทางไม่อยู่ในรายการแล้ว ข้อมูลนี้มาจากงาน",
		"st.new": "ตั้งค่าแล้ว ยังไม่มี VM", "st.provisioned": "สร้าง VM ใหม่แล้ว รอ VM รายงานเข้ามา", "st.ready": "พร้อมคัดลอกครั้งแรก", "st.syncing": "กำลังคัดลอก",
		"st.synced": "คัดลอกแล้ว รอรอบถัดไปหรือ Cutover", "st.cutover": "กำลัง Cutover", "st.done": "ย้ายเสร็จแล้ว", "st.failed": "ล้มเหลว",
		"t.running": "ติดตั้งแล้ว: VM ใหม่เริ่มระบบแล้ว", "t.waiting": "ยังไม่มีรายงาน: เปิด console ของ VM เพื่อดู", "t.not-known": "แพลตฟอร์มนี้ไม่บอก: เปิด console ของ VM เพื่อดู", "t.vm-gone": "VM ไม่อยู่บนแพลตฟอร์มแล้ว", "t.missing": "ไม่ทำงาน: ติดตั้งจาก console ของ HCI", "t.unknown": "ไม่ทราบ (สอบถาม HCI ไม่ได้)",
		"t.scheduled": "ตั้งให้ติดตั้งเมื่อเปิดเครื่องครั้งแรก", "t.none": "hcimig ไม่ได้ติดตั้งให้", "t.installed": "ติดตั้งแล้ว: การติดตั้งภายใน VM ใหม่รายงานว่าสำเร็จ",
		"do.finish": "การย้ายยังไม่เสร็จ", "do.tools": "ติดตั้งเครื่องมือของ HCI (vmTools) ใน VM ใหม่จาก console ของ HCI",
		"do.oldtools": "Windows: ถอนการติดตั้งเครื่องมือของแพลตฟอร์มเดิม (เช่น VMware Tools) ใน VM ใหม่", "do.ip": "ตรวจการตั้งค่า IP ของ VM ใหม่ เครื่อง Windows ที่ใช้ IP แบบกำหนดเองอาจต้องตั้งใหม่",
		"do.source":    "เครื่องต้นทางยังเปิดอยู่ ปิดหรือถอดออกจากเครือข่ายก่อนใช้ VM ใหม่ แล้วลบเมื่อมั่นใจแล้ว",
		"do.sourceoff": "สั่งปิดเครื่องต้นทางแล้ว ตรวจว่าปิดจริง และลบเมื่อมั่นใจใน VM ใหม่แล้ว",
		"do.sourcenet": "เครื่องต้นทางถูกนำออกจากเครือข่ายแล้ว (ปิดการ์ดเครือข่าย เครื่องยังทำงานอยู่) ตรวจสอบให้แน่ใจ และเปิดการ์ดกลับเฉพาะเมื่อต้องการย้อนกลับ ลบเครื่องเมื่อมั่นใจใน VM ใหม่แล้ว",
		"do.agent":     "agent ของ hcimig ยังอยู่บนเครื่องต้นทาง ลบจากหน้าของเครื่องเมื่อไม่ใช้แล้ว", "do.warn": "อ่านคำเตือนจากการปรับระบบด้านบน",
		"do.asis":       "คงไว้ตามเดิมตามที่เลือก: ระบบที่คัดลอกมามีไดรเวอร์และการตั้งค่าเหมือนบนเครื่องต้นทาง ไม่มีการเพิ่มหรือเปลี่ยนอะไรสำหรับปลายทาง ตรวจว่าเปิดเครื่องที่ปลายทางได้ ระบบต้องมีไดรเวอร์ของตัวควบคุมดิสก์และการ์ดเครือข่ายของปลายทางอยู่ในตัวเอง การตั้งค่าเครือข่ายก็เป็นของเครื่องต้นทางเช่นกัน ระบบที่ผูกการตั้งค่ากับ MAC address ของการ์ดเดิม (udev rules หรือ HWADDR บน Linux รุ่นเก่า, IP แบบกำหนดเองบน adapter ของ Windows) จะเปิดขึ้นมาโดยไม่มีเครือข่ายบนการ์ดใหม่ จนกว่าจะตั้งค่าในระบบนั้น",
		"do.idehidden":  "ดิสก์หายไปจากระบบ: ดิสก์ %d ลูกจาก %d ลูกของ VM ใหม่ ระบบมองไม่เห็น VM ใช้ดิสก์ IDE ซึ่งแสดงให้ระบบเห็นได้เพียงสามลูกแรก (มีสี่ช่อง ช่องหนึ่งเป็นไดรฟ์ CD) ดิสก์เหล่านั้นคัดลอกครบและอยู่บนแพลตฟอร์ม ให้ติดตั้งไดรเวอร์ดิสก์ VirtIO ในระบบ (เครื่องมือของ HCI มีให้) แล้วเปิด \"Support VirtIO\" ของ VM จนกว่าจะทำ file system บนดิสก์เหล่านั้นจะหายไป และ software RAID ที่มีสมาชิกอยู่บนดิสก์นั้นจะทำงานแบบ degraded",
		"do.asis.ide":   "VM ใหม่ใช้ดิสก์ IDE และจะใช้ต่อไป: \"Support VirtIO\" ใน HCI ต้องมีไดรเวอร์ VirtIO อยู่ในระบบ ซึ่งไม่ได้เพิ่มให้",
		"do.notadapted": "ไม่ได้ปรับระบบ: ไม่พบระบบ Linux หรือ Windows บนดิสก์ที่คัดลอกมา จึงไม่มีการปรับอะไรสำหรับ HCI เปิด VM ใหม่แล้วตรวจว่าทำงานได้ ส่วนไดรเวอร์ การตั้งค่าเครือข่าย และเครื่องมือของ HCI ต้องทำเอง",
		"do.encrypted":  "ไม่ได้ปรับระบบ: ระบบอยู่บนโวลุ่มที่เข้ารหัส (BitLocker หรือ LUKS) ถูกคัดลอกมาตามเดิมและไม่มีการปรับอะไรข้างในสำหรับ HCI เตรียม recovery key หรือ passphrase ไว้สำหรับการเปิดเครื่องครั้งแรก ส่วนเครื่องมือของ HCI ไดรเวอร์ VirtIO และการตั้งค่าเครือข่ายต้องทำเอง",
		"do.ide":        "VM ใหม่ใช้ดิสก์ IDE เมื่อเครื่องมือของ HCI ทำงานแล้ว เปิด \"Support VirtIO\" ใน HCI ได้", "do.licence": "ตรวจไลเซนส์และ activation ที่ผูกกับฮาร์ดแวร์หรือ MAC address",
		"do.list": "พบว่ารายการพื้นที่ว่างของ VMware ไม่ถูกต้องสำหรับเครื่องนี้ ทุกรอบหลังจากนั้นอ่านทั้งดิสก์", "do.none": "ไม่มี",
		"foot": "ตัวเลขเป็นค่าที่ manager บันทึกไว้ \"เทียบแล้ว\" คือปริมาณดิสก์ที่รอบนั้นครอบคลุม: รอบที่เชื่อบันทึกการเขียนของต้นทางจะอ่านเฉพาะส่วนนั้นกับจุดตรวจบางจุด นับส่วนที่เหลือว่าครอบคลุมแล้วโดยไม่อ่านซ้ำ และระบุไว้ในหมายเหตุ \"ที่เปลี่ยน\" คือส่วนที่ต่างและถูกเขียนลง VM ใหม่ \"ส่ง\" คือปริมาณที่ผ่านเครือข่ายหลังบีบอัด",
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
	if !asIs && r.Tools != "running" && r.Tools != "installed" {
		t = append(t, w["do.tools"])
	}
	windows := strings.Contains(strings.ToLower(r.OS), "windows") || r.Platform == "windows"
	if windows && !r.OnSangfor && !asIs {
		t = append(t, w["do.oldtools"])
	}
	if !asIs { // the as-is line says it for such a system
		t = append(t, w["do.ip"])
	}
	if r.Shutdown {
		t = append(t, w["do.sourceoff"])
	} else if r.SourceAfter == "disconnect" {
		t = append(t, w["do.sourcenet"])
	} else {
		t = append(t, w["do.source"])
	}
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
	t = append(t, w["do.licence"])
	if r.ListWrong {
		t = append(t, w["do.list"])
	}
	return t
}

func reportDur(s float64) string {
	d := time.Duration(s * float64(time.Second)).Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
}

func reportTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Format("2006-01-02 15:04:05 MST")
}

var reportTmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"size":  func(n int64) string { return transfer.Human(n) },
	"dur":   reportDur,
	"when":  reportTime,
	"clock": func(t time.Time) string { return t.Format("15:04:05") },
	"rec":   func(line string) string { return line },
	"join":  func(l []string) string { return strings.Join(l, ", ") },
}).Parse(`<!DOCTYPE html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.W.title}} {{.Stamp}}</title>
<style>
body{font:14px/1.5 -apple-system,"Segoe UI",Roboto,"Noto Sans Thai","Leelawadee UI",sans-serif;color:#1b1f24;margin:0;background:#f4f5f7}
main{max-width:1000px;margin:0 auto;padding:24px;background:#fff}
h1{font-size:24px;margin:0 0 4px}h2{font-size:18px;margin:32px 0 8px;padding-top:16px;border-top:2px solid #1b1f24}
h3{font-size:14px;margin:18px 0 6px;text-transform:uppercase;letter-spacing:.04em;color:#57606a}
p.meta{color:#57606a;margin:0 0 16px}
table{border-collapse:collapse;width:100%;margin:6px 0 12px}th,td{text-align:left;vertical-align:top;padding:5px 8px;border-bottom:1px solid #d8dee4}
th{font-weight:600;background:#f6f8fa;white-space:nowrap}td.n,th.n{text-align:right;white-space:nowrap}
table.kv th{width:240px;background:none;font-weight:500;color:#57606a;white-space:normal}
.ok{color:#116329;font-weight:600}.bad{color:#b42318;font-weight:700}.muted{color:#57606a}
ul{margin:4px 0 12px;padding-left:20px}pre{font:12px/1.45 ui-monospace,Menlo,Consolas,monospace;white-space:pre-wrap;word-break:break-word;background:#f6f8fa;padding:10px;border-radius:6px;margin:6px 0}
.wrap{overflow-x:auto}section{break-inside:auto}h2{break-after:avoid}img.logo{max-height:64px;max-width:260px;display:block;margin:0 0 12px}p.for{font-size:16px;margin:0 0 4px}
@media print{body{background:#fff}main{max-width:none;padding:0}h2{page-break-before:always}h2.first{page-break-before:auto}}
</style></head><body><main>
{{if .Logo}}<img class="logo" src="{{.Logo}}" alt="">{{end}}
<h1>{{.W.title}}</h1>
{{if .Customer}}<p class="for">{{.W.for}} <b>{{.Customer}}</b></p>{{end}}
<p class="meta">{{.W.made}} {{when .Now}} {{.W.by}} {{.Version}} · {{.W.machines}}: {{len .Machines}} · {{.W.zone}} {{.ZoneName}}</p>
{{if not .Machines}}<p>{{.W.none}}</p>{{else}}
<h3>{{.W.summary}}</h3>
<div class="wrap"><table>
<tr><th>{{.W.machine}}</th><th>{{.W.from}}</th><th>{{.W.state}}</th><th class="n">{{.W.size}}</th><th class="n">{{.W.sent}}</th><th class="n">{{.W.copytime}}</th><th>{{.W.cutoverat}}</th><th class="n">{{.W.cutovertook}}</th><th>{{.W.tools}}</th></tr>
{{range .Machines}}<tr><td><a href="#m-{{.M.ID}}">{{.M.Name}}</a></td><td>{{.M.Source}}{{if .M.Platform}} <span class="muted">({{.M.Platform}})</span>{{end}}</td>
<td class="{{.StateClass}}">{{.StateText}}</td><td class="n">{{size .M.DiskBytes}}</td><td class="n">{{size .M.Wire}}</td><td class="n">{{dur .M.CopySeconds}}</td>
<td>{{if .M.Done}}{{when .M.CutoverAt}}{{else}}—{{end}}</td><td class="n">{{if and .M.Done .M.CutoverSecs}}{{dur .M.CutoverSecs}}{{else}}—{{end}}</td><td>{{.ToolsText}}</td></tr>
{{end}}</table></div>
{{range $i, $x := .Machines}}{{with $x}}
<section id="m-{{.M.ID}}">
<h2{{if eq $i 0}} class="first"{{end}}>{{.M.Name}} <span class="{{.StateClass}}">· {{.StateText}}</span></h2>
{{if and .M.Detail (not .M.Done)}}<p>{{.M.Detail}}</p>{{end}}
<h3>{{$.W.source}}</h3>
<table class="kv">
<tr><th>{{$.W.machine}}</th><td>{{.M.Source}}{{if not .M.SourceKnown}} <span class="muted">({{$.W.sourcegone}})</span>{{end}}</td></tr>
<tr><th>{{$.W.os}}</th><td>{{.M.OS}}{{if .M.Kernel}} · {{.M.Kernel}}{{end}}</td></tr>
{{if .M.Platform}}<tr><th>{{$.W.platform}}</th><td>{{.M.Platform}}{{if .M.Via}} · {{.M.Via}}{{end}}</td></tr>{{end}}
<tr><th>{{$.W.firmware}}</th><td>{{.M.Firmware}}</td></tr>
<tr><th>{{$.W.cpu}}</th><td>{{.M.CPUs}} CPU · {{.M.MemoryMB}} MB</td></tr>
<tr><th>{{$.W.disks}}</th><td>{{range .M.Disks}}{{.}}<br>{{end}}</td></tr>
{{if .M.NICs}}<tr><th>{{$.W.nics}}</th><td>{{range .M.NICs}}{{.}}<br>{{end}}</td></tr>{{end}}
</table>
<h3>{{$.W.newvm}}</h3>
<table class="kv">
<tr><th>{{$.W.to}}</th><td>{{if .M.VMName}}{{.M.VMName}}{{else}}—{{end}}</td></tr>
<tr><th>{{$.W.dest}}</th><td>{{if eq .M.Driver "manual"}}{{$.W.manual}}{{else}}{{.M.Destination}}{{end}}</td></tr>
{{if .M.VMID}}<tr><th>{{$.W.vmid}}</th><td>{{.M.VMID}}</td></tr>{{end}}
{{if .M.Pool}}<tr><th>{{$.W.pool}}</th><td>{{.M.Pool}}</td></tr>
<tr><th>{{$.W.tenant}}</th><td>{{if .M.Tenant}}{{.M.Tenant}}{{else}}—{{end}}</td></tr>
{{if .M.VMGroup}}<tr><th>{{$.W.vmgroup}}</th><td>{{.M.VMGroup}}</td></tr>{{end}}
<tr><th>{{$.W.handover}}</th><td>{{index $.W (printf "ho_%s" .M.Handover)}}</td></tr>{{end}}
{{if .M.Network}}<tr><th>{{$.W.network}}</th><td>{{.M.Network}}</td></tr>{{end}}
{{if .M.Storage}}<tr><th>{{$.W.storage}}</th><td>{{.M.Storage}}</td></tr>{{end}}
{{if .M.VMMACs}}<tr><th>{{$.W.macs}}</th><td>{{join .M.VMMACs}}</td></tr>{{end}}
<tr><th>{{$.W.bus}}</th><td>{{.BusText}}</td></tr>
{{if .NICText}}<tr><th>{{$.W.nic}}</th><td>{{.NICText}}</td></tr>{{end}}
<tr><th>{{$.W.tools}}</th><td>{{.ToolsText}}</td></tr>
</table>
<h3>{{$.W.options}}</h3>
<table class="kv">
<tr><th>{{$.W.schedule}}</th><td>{{.ScheduleText}}</td></tr>
<tr><th>{{$.W.freeze}}</th><td>{{.YN .M.Freeze}}</td></tr>
<tr><th>{{$.W.start}}</th><td>{{.YN .M.Start}}</td></tr>
<tr><th>{{$.W.shutdown}}</th><td>{{index $.W (print "after." .M.SourceAfter)}}</td></tr>
<tr><th>{{$.W.keepmac}}</th><td>{{.YN .M.KeepMAC}}</td></tr>
{{if .M.HasAgent}}<tr><th>{{$.W.agent}}</th><td>{{.YN (not .M.KeepAgent)}}</td></tr>{{end}}
</table>
<h3>{{$.W.numbers}}</h3>
<table class="kv">
<tr><th>{{$.W.firstcopy}}</th><td>{{when .M.FirstCopy}}</td></tr>
<tr><th>{{$.W.copies}}</th><td>{{len .M.Copies}}</td></tr>
<tr><th>{{$.W.copytime}}</th><td>{{dur .M.CopySeconds}}</td></tr>
<tr><th>{{$.W.size}}</th><td>{{size .M.DiskBytes}}</td></tr>
<tr><th>{{$.W.changed}}</th><td>{{size .M.Changed}}</td></tr>
<tr><th>{{$.W.sent}}</th><td>{{size .M.Wire}}</td></tr>
{{if .M.Done}}<tr><th>{{$.W.cutoverat}}</th><td>{{when .M.CutoverAt}}</td></tr>
{{if .M.CutoverSecs}}<tr><th>{{$.W.cutovertook}}</th><td>{{dur .M.CutoverSecs}}</td></tr>{{end}}{{end}}
{{if not .M.Verified.IsZero}}<tr><th>{{$.W.verified}}</th><td>{{when .M.Verified}}: {{size .M.VerifyCompared}} {{$.W.verifycompared}}, {{$.W.verifyrepaired}} {{size .M.VerifyRepaired}}</td></tr>{{end}}
</table>
{{if .M.Copies}}<h3>{{$.W.copies}}</h3>
<div class="wrap"><table>
<tr><th class="n">{{$.W.num}}</th><th>{{$.W.started}}</th><th>{{$.W.kind}}</th><th class="n">{{$.W.took}}</th><th class="n">{{$.W.compared}}</th><th class="n">{{$.W.changed}}</th><th class="n">{{$.W.wire}}</th><th>{{$.W.result}}</th></tr>
{{range .Copies}}<tr><td class="n">{{.C.No}}</td><td>{{when .C.Start}}</td><td>{{.Kind}}</td><td class="n">{{dur .C.Seconds}}</td><td class="n">{{size .C.Compared}}</td><td class="n">{{size .C.Changed}}</td><td class="n">{{size .C.Wire}}</td>
<td><span class="{{.Class}}">{{.Result}}</span>{{range .Notes}}<br><span class="muted">{{.}}</span>{{end}}</td></tr>
{{end}}</table></div>{{end}}
{{if .Steps}}<h3>{{$.W.steps}}</h3>
<div class="wrap"><table>
<tr><th>{{$.W.time}}</th><th>{{$.W.step}}</th><th class="n">{{$.W.took}}</th><th>{{$.W.result}}</th></tr>
{{range .Steps}}<tr><td>{{clock .S.At}}</td><td>{{.Name}}</td><td class="n">{{if .S.Seconds}}{{dur .S.Seconds}}{{else}}—{{end}}</td><td><span class="{{.Class}}">{{.Result}}</span>{{if .S.Note}}<br><span class="muted">{{.S.Note}}</span>{{end}}</td></tr>
{{end}}</table></div>{{end}}
{{if .Adapt}}<h3>{{$.W.adaptation}}</h3><ul>{{range .Adapt}}<li>{{.}}</li>{{end}}</ul>{{end}}
{{if .M.Warnings}}<h3>{{$.W.warnings}}</h3><ul>{{range .M.Warnings}}<li class="bad">{{.}}</li>{{end}}</ul>{{end}}
<h3>{{$.W.todo}}</h3><ul>{{range .Todo}}<li>{{.}}</li>{{end}}</ul>
{{if .M.Record}}<h3>{{$.W.record}} <span class="muted">({{$.W.recordclock}})</span></h3><pre>{{range .M.Record}}{{rec .}}
{{end}}</pre>{{end}}
</section>
{{end}}{{end}}
<p class="muted">{{.W.foot}}</p>
{{end}}</main></body></html>
`))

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
	BusText    string
	NICText    string // the network cards after the cutover, and why
	Copies     []reportCopyView
	Todo       []string
	Adapt      []string // the adaptation's results as sentences
	Steps      []reportStepView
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

func (v reportView) ScheduleText() string {
	if v.M.Schedule > 0 {
		return fmt.Sprintf(v.w["every"], v.M.Schedule)
	}
	return v.w["off"]
}

func reportViews(ms []*reportMachine, w map[string]string) []reportView {
	var out []reportView
	for _, r := range ms {
		v := reportView{M: r, w: w, StateText: w["st."+r.State], Todo: r.todo(w)}
		if v.StateText == "" {
			v.StateText = r.State
		}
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
		v.BusText = w["notyet"]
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
			if c.NotRead > 0 && c.Checked > 0 {
				cv.Notes = append(cv.Notes, fmt.Sprintf(w["onlywritten.checked"], transfer.Human(c.Written), transfer.Human(c.Checked), transfer.Human(c.NotRead)))
			} else if c.NotRead > 0 {
				cv.Notes = append(cv.Notes, fmt.Sprintf(w["onlywritten"], transfer.Human(c.Written), transfer.Human(c.NotRead)))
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
		for _, l := range r.Adaptation {
			v.Adapt = append(v.Adapt, adaptText(l, w))
		}
		for _, s := range r.Steps {
			sv := reportStepView{S: s, Name: w["s."+s.Step], Result: w[s.Result]}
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
		out = append(out, v)
	}
	return out
}

// renderReport makes the HTML page.
func renderReport(ms []*reportMachine, lang, version string, now time.Time, opt reportOptions) ([]byte, error) {
	lang = reportLang(lang)
	w := reportWords[lang]
	z := opt.zone()
	// Every time on the page is written in the reader's zone.
	tmpl, err := reportTmpl.Clone()
	if err != nil {
		return nil, err
	}
	tmpl.Funcs(template.FuncMap{
		"when":  func(t time.Time) string { return reportTime(t.In(z)) },
		"clock": func(t time.Time) string { return t.In(z).Format("15:04:05") },
		"rec":   func(line string) string { return recordLineIn(line, z) },
	})
	now = now.In(z)
	var b bytes.Buffer
	err = tmpl.Execute(&b, map[string]interface{}{
		"Lang": lang, "W": w, "Now": now, "Stamp": now.Format("2006-01-02"), "Version": version, "Machines": reportViews(ms, w),
		"Customer": opt.Customer, "Logo": logoURL(opt.Logo), "ZoneName": zoneName(now),
	})
	return b.Bytes(), err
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
	cw.Write([]string{"machine", "source", "platform", "system", "state", "new_vm", "vm_id", "destination", "disk_bytes", "copies", "copy_seconds",
		"changed_bytes", "sent_bytes", "first_copy", "cutover_at", "cutover_seconds", "disk_after_cutover", "hci_tools", "warnings",
		"verified_at", "verify_compared_bytes", "verify_repaired_bytes", "unreadable_bytes", "unreadable_accepted",
		// Added at the end, so that a sheet built on the columns before keeps working.
		"scp_pool", "scp_tenant", "scp_group", "scp_handover", "scp_handover_at", "network", "datastore", "nic_after_cutover"})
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
		cw.Write(proto.CSVRow([]string{r.Name, r.Source, r.Platform, r.OS, r.State, r.VMName, r.VMID, r.Destination, fmt.Sprint(r.DiskBytes), fmt.Sprint(len(r.Copies)),
			fmt.Sprint(int64(r.CopySeconds)), fmt.Sprint(r.Changed), fmt.Sprint(r.Wire), ts(r.FirstCopy), ts(r.CutoverAt), fmt.Sprint(int64(r.CutoverSecs)),
			r.Bus, r.Tools, fmt.Sprint(len(r.Warnings)), ts(r.Verified), verifyNum(r, r.VerifyCompared), verifyNum(r, r.VerifyRepaired), unread, accepted,
			r.Pool, r.Tenant, r.VMGroup, r.Handover, ts(r.HandoverAt), r.Network, r.Storage, r.NIC}))
	}
	cw.Flush()
	return b.Bytes(), cw.Error()
}

func (m *Manager) hMigrationReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, fmt.Errorf("GET"))
		return
	}
	q := r.URL.Query()
	only := q.Get("job")
	m.mu.Lock()
	if only != "" && m.Jobs[only] == nil {
		m.mu.Unlock()
		fail(w, 404, fmt.Errorf("no such job"))
		return
	}
	ms := m.reportData(only)
	if wv := q.Get("wave"); wv != "" {
		var keep []*reportMachine
		for _, r := range ms {
			if r.Wave == wv {
				keep = append(keep, r)
			}
		}
		ms = keep
	}
	version := m.cfg.Version
	opt := reportOptions{Zone: reportZone(q.Get("tz")), Customer: m.Options.ReportCustomer, Logo: m.Options.ReportLogo}
	m.mu.Unlock()
	if c := strings.TrimSpace(q.Get("customer")); c != "" {
		opt.Customer = clip(c, 120)
	}
	if q.Get("format") != "csv" {
		for _, r := range ms {
			if r.Done {
				r.Steps = m.reportSteps(r.ID, r.FinalNo)
			}
		}
	}
	now := time.Now()
	name := "hcimig-report-" + now.Format("2006-01-02-1504")
	if only != "" && len(ms) == 1 {
		name = "hcimig-report-" + safeFileName(ms[0].Name) + "-" + now.Format("2006-01-02-1504")
	}
	var body []byte
	var err error
	if q.Get("format") == "csv" {
		body, err = renderReportCSV(ms)
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		name += ".csv"
	} else {
		body, err = renderReport(ms, q.Get("lang"), version, now, opt)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		name += ".html"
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
