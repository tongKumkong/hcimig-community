// Package manager is the orchestrator: sources and destination VMs enroll
// with it, it creates the VM on the destination platform, schedules repeated
// syncs, relays data when the two ends cannot reach each other, and runs the
// one-click cutover.
package manager

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"hcimig/internal/tlscompat"
	"io"
	"net"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/compat"
	"hcimig/internal/dest"
	"hcimig/internal/dest/scpdest"
	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/proto"
	"hcimig/internal/scp"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// Command is sent to a node in answer to its poll.
type Command struct {
	Cmd       string   `json:"cmd"` // serve | sync | abort (source) | drop | finished (destination VM) | poweroff | shutdown-source | uninstall | attach | detach (collector)
	Job       string   `json:"job,omitempty"`
	Token     string   `json:"token,omitempty"`
	Targets   []string `json:"targets,omitempty"` // receiver addresses to try directly
	Relay     string   `json:"relay,omitempty"`   // fallback through the manager
	Final     bool     `json:"final,omitempty"`
	Freeze    bool     `json:"freeze,omitempty"`
	Rehash    bool     `json:"rehash,omitempty"`
	Compress  bool     `json:"compress,omitempty"`
	LimitMbps int      `json:"limit_mbps,omitempty"`
	Disks     []string `json:"disks,omitempty"`
	// PlainDisks (sync): read the source with its software RAID turned
	// into plain disks (inventory/plain.go); Disks then names disks of
	// that plan. A reader that does not know the field copies the disks
	// as they are, and is never sent it: only a source that offered a
	// plan gets a job that uses one.
	PlainDisks bool `json:"plain_disks,omitempty"`
	// PlainIDs (sync, with PlainDisks): the set's own id for each plain
	// disk named in Disks, as it was when the migration was set up. The
	// reader follows a set by it when the system has numbered its sets
	// anew since (inventory.PlainPlan.FollowIDs). A reader that does not
	// know the field reads by name, as before.
	PlainIDs map[string]string `json:"plain_ids,omitempty"`
	Options  map[string]string `json:"options,omitempty"`
	// Machine (adapt): the machine the disks were copied from, for a new
	// VM's clone that adapts them without a copy (teststart.go).
	Machine *inventory.Machine `json:"machine,omitempty"`
	Pass    int                `json:"pass,omitempty"` // pass number, for the trail
	// Last (sync): what the last good pass of this job left (Job.Memo), so
	// that the source reads only what changed since, also when its own
	// process was restarted in between.
	Last *transfer.PassMemo `json:"last,omitempty"`
	// NoAlloc (sync): do not use the source platform's record of unused and
	// changed disk areas for this machine: it was caught being wrong.
	NoAlloc bool `json:"no_alloc,omitempty"`
	// Sample, Audit, NoRecord (sync): how the source's record of what
	// changed is used (trust.go, transfer.SendOptions).
	Sample   int  `json:"sample,omitempty"`
	Audit    bool `json:"audit,omitempty"`
	NoRecord bool `json:"no_record,omitempty"`
	// Resume: an automatic retry of a final pass whose connection broke
	// (the receiver must not adapt the guest a second time).
	Resume bool `json:"resume,omitempty"`
	// FinalID names one final pass (one cutover): made when it starts, the
	// same for its automatic retries (Resume). A receiver hands back an
	// earlier adaptation result only for the same id.
	FinalID string `json:"final_id,omitempty"`
	// ShutdownFirst (sync, final): shut the source VM down through its
	// platform before this final copy reads it (shutfirst.go).
	ShutdownFirst bool `json:"shutdown_first,omitempty"`
	// AcceptUnreadable: the operator chose to cut over although source
	// ranges could not be read (transfer.UnreadableError).
	AcceptUnreadable bool `json:"accept_unreadable,omitempty"`
	// Shutdown (uninstall): shut the source down after removing hcimig.
	Shutdown bool `json:"shutdown,omitempty"`
	// Owner, OwnerName (sync): the manager this order comes from
	// (identity.go): its id goes in the snapshot names, and the reader
	// removes only that manager's leftovers and those of Adopt.
	Owner     string   `json:"owner,omitempty"`
	OwnerName string   `json:"owner_name,omitempty"`
	Adopt     []string `json:"adopt,omitempty"`
	// ProtectionDomain (sync, a Nutanix VM): auto | existing | off, the
	// job's setting nutanix_pd (auto when it has none). A reader that does
	// not know the field reads as with off.
	ProtectionDomain string `json:"nutanix_pd,omitempty"`
	// Disconnect (uninstall): take the source off the network after
	// removing hcimig (its network cards are disabled, nothing is unplugged
	// or reassigned).
	Disconnect bool `json:"disconnect,omitempty"`
	// Collector commands: attach carries the vSphere login (sent over the
	// node's TLS channel, never stored); detach names a VM ("" = every VM).
	Attach     *collector.Attach `json:"attach,omitempty"`
	VM         string            `json:"vm,omitempty"`
	Connection string            `json:"connection,omitempty"`
	// check: a collector tries to reach CheckURL (a vSphere server); a
	// Hyper-V host runs its self-check.
	CheckURL        string `json:"check_url,omitempty"`
	CheckThumbprint string `json:"check_thumbprint,omitempty"`
}

// Node is an enrolled agent (source) or receiver (destination VM).
type Node struct {
	// Account: the account whose install code enrolled this agent; it is
	// in that account's source scope (credentials.go).
	Account string             `json:"account,omitempty"`
	ID      string             `json:"id"`
	Kind    string             `json:"kind"` // agent | receiver | collector | hyperv-host
	Name    string             `json:"name"`
	Via     string             `json:"via,omitempty"` // agent: started by the collector of this name
	Secret  string             `json:"secret,omitempty"`
	Remote  string             `json:"remote"`
	Version string             `json:"version"`
	Machine *inventory.Machine `json:"machine,omitempty"`
	MACs    []string           `json:"macs,omitempty"`
	IPs     []string           `json:"ips,omitempty"`
	// TestOf: receiver: this machine is the test copy of that job's new VM
	// (teststart.go). It adapts its own disks and never takes a copy.
	TestOf string `json:"test_of,omitempty"`
	// MigratedFrom: this source is the new VM of that finished migration,
	// added again as a source of its own with an install command made
	// after the cutover (credentials.go, onwardSource).
	MigratedFrom string  `json:"migrated_from,omitempty"`
	DiskMB       []int64 `json:"disk_mb,omitempty"` // receiver: destination disks
	// DiskData: per disk, whether something is written on it already (the
	// receiver looked at its start and end). Empty: an older image, not known.
	DiskData []bool `json:"disk_data,omitempty"`
	// Hardware: receiver: what this machine is (a physical server, a VM).
	// nil from an image older than the release that says it.
	Hardware *inventory.Hardware `json:"hardware,omitempty"`
	LastSeen time.Time           `json:"last_seen"`
	// ClockOffMS: how far the node's clock is behind the manager's (ms;
	// negative: ahead), from its last log batch. clockWarned: said once.
	ClockOffMS  int64      `json:"clock_off_ms,omitempty"`
	ClockAt     *time.Time `json:"clock_at,omitempty"` // when the node last measured it
	clockWarned bool
	JobID       string `json:"job_id,omitempty"`
	// Run (receiver): the run of the receiving program this destination VM
	// last reported (transfer.Status.Run).
	Run    string          `json:"run,omitempty"`
	Status json.RawMessage `json:"status,omitempty"`
	// WAN: the node talks through the public listener (another site).
	WAN bool `json:"wan,omitempty"`
	// JoinCode is the id (never the code) of the join code it enrolled with.
	JoinCode string `json:"join_code,omitempty"`
	// AgentFiles: what the hcimig program created on that machine (an
	// agent on its own machine, a Hyper-V host agent); nil when nothing was
	// installed there (agentless readers, the boot image).
	AgentFiles *inventory.AgentFiles `json:"agent_files,omitempty"`
	// Service: the agent runs as the service (it can update itself and
	// start again); Updating: its self-update (agentupdate.go).
	Service  bool         `json:"service,omitempty"`
	Updating *AgentUpdate `json:"updating,omitempty"`
	// Install: what its install command reported (agentinstall.go).
	Install *NodeInstall `json:"install,omitempty"`
	// Removal: removing hcimig from that machine was asked for (see cleanup.go).
	Removal *Removal `json:"removal,omitempty"`
	// Conn, VMRef: the connection and VM a reader reads (empty for an agent
	// inside its machine); Origin: where it comes from (origin.go).
	Conn   string  `json:"connection,omitempty"`
	VMRef  string  `json:"vm_ref,omitempty"`
	Origin *Origin `json:"origin,omitempty"`
	queue  []Command
	// statusSeq counts the statuses the node reported (poll): a status
	// newer than a command it was given says what it did about it;
	// takenSeq: statusSeq when it last took commands.
	statusSeq, takenSeq int64
	wake                chan struct{}
	// offAt: when the manager itself switched this machine off (see online).
	offAt time.Time
	wasOn bool // online at the last check (for online/offline events)
}

// Pass records one finished sync.
type Pass struct {
	Start    time.Time `json:"start"`
	Seconds  float64   `json:"seconds"`
	Final    bool      `json:"final"`
	Rehash   bool      `json:"rehash,omitempty"` // re-read the new VM's disks (a verify)
	OK       bool      `json:"ok"`
	Compared int64     `json:"compared"`
	// Unchanged: the source had not changed since the last pass and was
	// not read again, only checked (transfer.PassMemo).
	Unchanged bool `json:"unchanged,omitempty"`
	// Written: bytes the source platform reported as written since the last
	// pass; NotRead: bytes that were not read again because of that (or
	// because nothing had changed). Both in whole blocks.
	Written int64 `json:"written,omitempty"`
	NotRead int64 `json:"not_read,omitempty"`
	// Checked: bytes outside what was reported as written that such a pass
	// read all the same, to test the report (the check sample). Written,
	// Checked and NotRead together are the disks that were read that way.
	Checked int64 `json:"checked,omitempty"`
	// Whole: in a pass with NotRead, the bytes of the disks that were
	// compared in full all the same (no record of what was written on
	// them this time, such as a device set up again); WholeDisks their
	// number.
	Whole      int64 `json:"whole,omitempty"`
	WholeDisks int   `json:"whole_disks,omitempty"`
	// Unused: bytes the source platform calls unused (zeros on its word);
	// UnusedRead: of those, read and compared all the same (a sample).
	Unused     int64 `json:"unused,omitempty"`
	UnusedRead int64 `json:"unused_read,omitempty"`
	// FSFree: bytes in blocks the source's file system calls free (a
	// Windows agent's NTFS volumes): not read, zeros on the new VM. Not part
	// of Unused: nothing is taken on a platform's word there.
	FSFree int64 `json:"fs_free,omitempty"`
	// FSFiles: bytes in blocks not read for the same reason that hold a
	// page file or hibernation file of the source (their content does not
	// matter; zeros on the new VM). Not part of FSFree.
	FSFiles int64 `json:"fs_files,omitempty"`
	// Cutover (final pass): seconds from the start of the cutover to the
	// new VM being switched to its own disk.
	Cutover   float64 `json:"cutover_seconds,omitempty"`
	Changed   int64   `json:"changed"`
	Wire      int64   `json:"wire"`
	ReadErrs  int64   `json:"read_errors"`
	Error     string  `json:"error,omitempty"`
	Finalize  string  `json:"finalize_log,omitempty"`
	Finalized bool    `json:"finalized"`
	// Virtio: the guest adaptation proved the guest can start from a
	// VirtIO disk (Linux with the driver in every ramdisk).
	Virtio bool `json:"virtio,omitempty"`
	// VirtioNet: the guest adaptation found the VirtIO network driver in
	// the system (Linux: virtio_net for every kernel; Windows: netkvm
	// installed, or put in to be installed at the first start).
	VirtioNet bool `json:"virtio_net,omitempty"`
	// Tools: the guest adaptation scheduled the platform's guest tools to
	// install themselves at the first start.
	Tools bool `json:"tools,omitempty"`
	// Network: what the guest adaptation did about a Windows system's
	// fixed IP settings, as its RESULT line says ("scheduled (Ethernet0:
	// 192.0.2.10/24 gw 192.0.2.1)", "dhcp (...)", "not-restored (why)",
	// "off (...)"); empty for other systems.
	Network string `json:"network,omitempty"`
	// Audit: a compare-everything copy that also asked the source's record
	// (trust.go); RecordMissed: blocks the record did not report that
	// differed, found by this pass.
	Audit        bool  `json:"audit,omitempty"`
	RecordMissed int64 `json:"record_missed,omitempty"`
	// ReportWrong: a check in this copy caught the source's word on what
	// had changed being wrong; the copy then compared everything.
	ReportWrong bool `json:"report_wrong,omitempty"`
	// WrittenDuring: blocks of a running source that differed outside the
	// record but that the record, asked again after the read, names as
	// written while this copy ran (not a fault: transfer.DuringTracker).
	WrittenDuring int64 `json:"written_during,omitempty"`
	// Retry: this pass was automatic try n after a lost connection.
	Retry int `json:"retry,omitempty"`
	// Stopped: the operator stopped this pass (stop.go); not a failure.
	Stopped bool `json:"stopped,omitempty"`
	// Paused: stopped by the manager, not by a person: one more copy at
	// once from its host was tried and did not stay (pace.go).
	Paused bool `json:"paused,omitempty"`
}

// Job is one machine being migrated.
// MadeWith: what the new VM was made with (Job.Made): the machine's own
// datastore and networks where it had them, the destination's settings of
// that moment otherwise. A destination edited later does not change it.
type MadeWith struct {
	At time.Time `json:"at"`
	// Storage: the datastore; "" = the destination chose (automatic).
	Storage string `json:"storage,omitempty"`
	// Networks: one per card, in the cards' order.
	Networks []string `json:"networks,omitempty"`
}

// madeWith works it out for a job whose VM is being made. m.mu held.
func (m *Manager) madeWith(j *Job) *MadeWith {
	mw := &MadeWith{At: time.Now().UTC()}
	d := m.Dests[j.Destination]
	if d == nil || d.Driver == "manual" {
		return mw
	}
	named := func(k string) string {
		if v := d.Params[k+"_name"]; v != "" {
			return v
		}
		return d.Params[k]
	}
	mw.Storage = named("storage")
	t := j.Target
	if t != nil && t.Datastore != "" {
		mw.Storage = t.Datastore
	}
	n := 0
	if j.Spec != nil {
		n = len(j.Spec.NICs)
	}
	for i := 0; i < n; i++ {
		net := named("network")
		if t != nil && t.Pool == "" && i < len(t.Cards) && t.Cards[i].Network != "" {
			net = t.Cards[i].Network
		}
		mw.Networks = append(mw.Networks, net)
	}
	return mw
}

// PlanMiss: a planned cutover that did not start (Job.PlanMissed).
type PlanMiss struct {
	At   time.Time `json:"at"`   // when it was planned for
	Why  string    `json:"why"`  // what it waited for
	When time.Time `json:"when"` // when it was dropped
}

// SourceHold: why the new VM of a cutover was not started (Job.SourceHold).
type SourceHold struct {
	At time.Time `json:"at"`
	// Why: "failed" (the source's platform said the order failed), "silent"
	// (no word in time).
	Why string `json:"why"`
	// After: what was ordered: shutdown | disconnect.
	After string `json:"after"`
	// Again: the source can be told again (it is read through its platform;
	// an agent has removed itself by now).
	Again bool `json:"again,omitempty"`
}

// errSourceHeld: startDestination did not start the new VM (Job.SourceHold).
var errSourceHeld = errors.New("the source is not confirmed off: the new VM was not started")

type Job struct {
	ID string `json:"id"`
	// Account: the named account that created it ("" = admin); acct: that
	// account while the job is being created (scope checks).
	Account string `json:"account,omitempty"`
	acct    *Account
	// collWait: since when a copy waits for its collector's update;
	// cutoverNow: a cutover is being started (collectorgate.go).
	collWait   *time.Time
	cutoverNow bool
	// zone: the time zone of whoever asked for it (its name, timezone.go).
	zone *time.Location
	// progAt, progGap: the last progress report of the running pass and
	// the longest pause between two (passwatch.go).
	progAt      time.Time
	progGap     time.Duration
	Name        string            `json:"name"`
	SourceNode  string            `json:"source_node"`
	Disks       []string          `json:"disks,omitempty"` // empty = all fixed disks
	Destination string            `json:"destination"`     // name of a configured destination
	Params      map[string]string `json:"params,omitempty"`
	Token       string            `json:"token,omitempty"`
	Path        string            `json:"path"` // auto | direct | relay
	IntervalMin int               `json:"interval_min"`
	KeepMAC     bool              `json:"keep_mac"`
	// RaidAsIs: the person chose to copy the source's software RAID as it
	// is. Not set (the default): a set the reader can turn arrives as one
	// plain disk (inventory/plain.go). Plain: this migration does so, with
	// PlainChanges saying which sets; decided when the machine is set up
	// and kept, whatever the source reports later.
	RaidAsIs     bool                    `json:"raid_as_is,omitempty"`
	Plain        bool                    `json:"plain_disks,omitempty"`
	PlainChanges []inventory.PlainChange `json:"plain_changes,omitempty"`
	PlainDropped []string                `json:"plain_dropped,omitempty"`
	// PlainIDs: each plain disk's name in this migration and its set's
	// own id when it was set up (Command.PlainIDs).
	PlainIDs    map[string]string `json:"plain_ids,omitempty"`
	Freeze      bool              `json:"freeze"`          // quiesce the source for the final pass
	ShutdownSrc bool              `json:"shutdown_source"` // power the source off after cutover (kept in step with SourceAfter)
	// SrcOffFirst: the reader of this cutover's final copy shut the source
	// down before reading it (shutfirst.go).
	SrcOffFirst bool `json:"source_off_first,omitempty"`
	// SourceAfter is what a person chose for the source at cutover: "keep"
	// (nothing is done to it), "disconnect" (its network cards are disabled:
	// it keeps running, off the network, and nothing is unplugged), or
	// "shutdown". Empty: nobody chose; nothing is done to the source, and
	// the console asks before a cutover. Never chosen by hcimig itself: the
	// source is a production machine.
	SourceAfter string `json:"source_after,omitempty"`
	StartDest   bool   `json:"start_destination"` // boot the new VM after cutover
	LimitMbps   int    `json:"limit_mbps"`
	NoCompress  bool   `json:"no_compress"`
	// KeepAgent: leave the agent on the source after cutover. By default it
	// is removed there (before the source is shut down) and its copy is
	// removed from the new VM during the guest adaptation.
	KeepAgent bool `json:"keep_agent,omitempty"`
	// Guest: what the guest adaptation removed of the agent's copy.
	Guest *GuestCleanup `json:"guest_cleanup,omitempty"`
	// AutoStart: the person chose "Save and start": the new VM is created
	// without a further click, and the first copy starts when it reports in.
	AutoStart   bool `json:"auto_start,omitempty"`
	autoRunning bool // the automatic creation of the VM is under way
	// QueuedAt: a copy was asked for while another machine was being
	// copied from the same platform host: it waits its turn and starts by
	// itself (queue.go). QueuedBehind names the machine it waits for.
	QueuedAt     *time.Time `json:"queued_at,omitempty"`
	QueuedBehind string     `json:"queued_behind,omitempty"`
	skipTurn     bool       // an automatic retry goes on with a copy that had its turn
	// QueueFor: what the machine waits its turn for (a host, a datastore, a
	// site, all copies of this manager, or the creation of new VMs on a
	// destination); QueuePos of QueueLen: its place in that line, 1 first.
	// Adopt: managers this one took this machine over from (identity.go).
	Adopt []string `json:"adopt,omitempty"`
	// Origin: where the source comes from, refreshed by each listing of its
	// connection and kept when the source is gone; SourceRef: its VM on
	// that connection.
	Origin    *Origin `json:"origin,omitempty"`
	SourceRef string  `json:"source_ref,omitempty"`
	// Wave: the wave this machine is in ("" none).
	Wave string `json:"wave,omitempty"`
	// WaveGave: the settings this machine has from its wave and not from a
	// person's choice for the machine itself ("interval", "source_after"):
	// they follow the wave when it is changed, and end when the machine
	// leaves it (wavegave.go).
	WaveGave []string `json:"wave_gave,omitempty"`
	// Target: where the machine goes when more than a destination is
	// said (a datastore, networks per card, an SCP pool; mapping.go).
	Target *Target `json:"target,omitempty"`
	// SCP: the hand-over of the new VM to SCP at the cutover (scpjob.go).
	SCP *Handover `json:"scp,omitempty"`
	// Paused: a person paused it: no scheduled copy, automatic creation,
	// retry or planned cutover starts until it is resumed (or a person
	// starts something on it).
	Paused   bool   `json:"paused,omitempty"`
	QueueFor string `json:"queue_for,omitempty"`
	lastStep string // the latest step logged (machines rows)
	QueuePos int    `json:"queue_pos,omitempty"`
	QueueLen int    `json:"queue_len,omitempty"`
	queueKey string
	// capHeldUntil: the creation waits for room on the destination until
	// then. roomTaken: it passed that check and is being created.
	capHeldUntil time.Time
	roomTaken    bool
	// reimagedFor: the manager build for which the new VM was last
	// restarted from the boot image (reimage.go).
	reimagedFor string
	// ProvisionedAt: when the manager created and started the new VM;
	// ReportInSec: how long that VM then took to report in (0: not measured).
	ProvisionedAt *time.Time `json:"provisioned_at,omitempty"`
	// HalfMadeVM: the platform's id of a VM whose creation failed half way
	// (the platform may keep it); cleared when a creation works.
	HalfMadeVM string `json:"half_made_vm,omitempty"`
	// lateWarned: the warning that the new VM has not reported in was given.
	lateWarned  bool
	ReportInSec float64 `json:"report_in_seconds,omitempty"`
	// AdaptSec: how long the new VM took to adapt the copied system at the
	// cutover (its "finalize" step).
	AdaptSec float64 `json:"adapt_seconds,omitempty"`
	// srcOffAt: when the source's reader said its shutdown of the source
	// ended (srcOffOK: the source is off). Read by the cutover, which starts
	// the new VM then.
	srcOffAt time.Time
	srcOffOK bool
	// srcShutUntil: until when the reader may still be shutting the source
	// down before its final copy (shutfirst.go); not persisted.
	srcShutUntil time.Time
	srcOffLate   bool // the new VM was started before the reader's word came
	// srcOffIn: an agent said its computer shuts down this long after
	// srcOffAt (0: it did not say).
	srcOffIn time.Duration
	// srcOffWaiting: the cutover waits for the reader's word at this moment.
	srcOffWaiting bool
	// NotAdapted: the cutover finished, but the adaptation found no system
	// it could change on the copied disks: "bitlocker", "luks",
	// "bitlocker,luks" (the system is on an encrypted volume) or "unknown"
	// (nothing recognized). The data is complete; the machine is not
	// called plainly finished.
	NotAdapted string `json:"not_adapted,omitempty"`
	// IDEHidden: how many disks of the new VM its system cannot see,
	// because the VM ended on IDE disks and IDE shows only so many
	// (dest.IDELimiter). 0 when all are seen.
	IDEHidden int `json:"ide_hidden,omitempty"`
	// NICAfter: the model of the new VM's network cards after the cutover
	// ("virtio", "e1000"), as the platform took it; NICWhy why: "driver"
	// (the adaptation found the VirtIO network driver), "no-driver", "job"
	// (the job's nic_model setting), "platform" (the platform did not take
	// the model asked for; the record says what to set by hand). Empty
	// before the cutover and on a destination a person operates.
	NICAfter string `json:"nic_after,omitempty"`
	NICWhy   string `json:"nic_why,omitempty"`

	State  string       `json:"state"` // new | provisioned | ready | syncing | synced | cutover | done | failed
	Detail string       `json:"detail,omitempty"`
	Spec   *dest.VMSpec `json:"spec,omitempty"`
	VM     *dest.VM     `json:"vm,omitempty"`
	// Test: a test start of this machine (teststart.go).
	Test     *TestRun           `json:"test,omitempty"`
	Receiver string             `json:"receiver,omitempty"`
	Progress *transfer.Progress `json:"progress,omitempty"`
	// CPUBound: the running copy is held back by the sending machine's
	// CPU (cpuwatch.go).
	CPUBound *CPUBound `json:"cpu_bound,omitempty"`
	Passes   []Pass    `json:"passes,omitempty"`
	NextSync time.Time `json:"next_sync,omitempty"`
	// Log: the last logTail lines (the whole log is joblogs/<id>.jsonl,
	// joblog.go; state.json does not carry it).
	Log     []string  `json:"log,omitempty"`
	logNew  []string  // lines not written to the log file yet
	logN    int       // lines logged in all (the event stream's change mark)
	Created time.Time `json:"created"`
	// PassNo counts every pass ever started (Passes keeps the last 50).
	PassNo int `json:"pass_no"`
	// FailedStep is the step whose failure stopped the job (see the trail).
	FailedStep string `json:"failed_step,omitempty"`
	// Automatic retry after a network failure: the try that runs next
	// (1..RetryMax) and when; nil RetryAt = none pending.
	RetryNo    int        `json:"retry_no,omitempty"`
	RetryMax   int        `json:"retry_max,omitempty"`
	RetryAt    *time.Time `json:"retry_at,omitempty"`
	RetryFinal bool       `json:"retry_final,omitempty"`
	// FinalID: the final pass running or last run (Command.FinalID).
	FinalID string `json:"final_id,omitempty"`
	// Unreadable: source ranges a copy could not read (they would be zeros
	// on the new VM). A cutover is refused on them unless an operator chose
	// to go on (accept-unreadable).
	Unreadable *UnreadableNote `json:"unreadable,omitempty"`
	// SourceHold: the cutover told the source to shut down or to go off the
	// network, and that failed or was not confirmed: the new VM, switched
	// to its own disk, was NOT started, so that the two are never on the
	// network together. It starts by itself when the source's platform says
	// the source is off; a person can tell the source again or start the
	// new VM on their own word.
	SourceHold *SourceHold `json:"source_hold,omitempty"`
	// Stopping: the operator asked to stop the running pass (stop.go).
	Stopping *StopState `json:"stopping,omitempty"`
	// Tools: after a cutover that scheduled the platform's guest tools,
	// what the PLATFORM reports about them (tools.go): "waiting" (not
	// reported yet; no deadline), "running" (installed, seen at ToolsSeen:
	// the new VM started its system), "not-known" (the platform has no
	// such call, e.g. SCP) or "vm-gone" (the VM is no longer there).
	// ToolsSince: when the new VM was started.
	Tools      string     `json:"tools,omitempty"`
	ToolsSince *time.Time `json:"tools_since,omitempty"`
	ToolsSeen  *time.Time `json:"tools_seen,omitempty"`
	// ToolsReport: the last report from the install inside the new VM
	// (toolsreport.go); nil while none came. ToolsLog: where the install
	// writes its own log in the guest (read it there when no report came).
	// ToolsKey: the job's tools report code, hashed (not in the API).
	ToolsReport *ToolsReport `json:"tools_report,omitempty"`
	ToolsLog    string       `json:"tools_log,omitempty"`
	ToolsKey    *ToolsKey    `json:"tools_key,omitempty"`
	// Heard: a running pass that stands still says what was last heard
	// (passwatch.go); nil while it moves.
	Heard *PassHeard `json:"heard,omitempty"`
	// Memo is what the last good pass left (transfer.PassMemo): the next
	// pass reads only what changed since. Kept with the job, so a restart
	// of the source's process or of the manager does not cost a full
	// comparison (and with it a long cutover). Nil after a failed pass.
	Memo *transfer.PassMemo `json:"memo,omitempty"`
	// NoMemo: this source's report of what changed was caught being wrong
	// once; no pass of this job relies on such a report again.
	NoMemo bool `json:"no_memo,omitempty"`
	// RehashNext: the next copy re-reads the new VM's disks instead of
	// trusting its record of them, and compares everything (the copy that
	// compares everything: action "verify", and by itself after a copy
	// whose source report was caught wrong). Cleared by a copy that ends
	// well with it.
	RehashNext bool `json:"rehash_next,omitempty"`
	// RehashAsked: RehashNext was set by a person's "verify" and by
	// nothing else; a person who stops that copy ends the wish (stop.go).
	RehashAsked bool `json:"rehash_asked,omitempty"`
	// NoAlloc: the source platform's list of unused disk areas was caught
	// being wrong for this machine (an area called unused held data). The
	// copy that caught it read everything; every later copy of this job is
	// told not to ask the platform at all (Command.NoAlloc).
	NoAlloc bool `json:"no_alloc,omitempty"`
	// AuditNext: the next copy compares everything and counts what the
	// source's record missed (before a cutover, trust.go). RecordWrong:
	// what was found when the record was caught wrong (NoMemo is set too).
	AuditNext bool `json:"audit_next,omitempty"`
	// Claimed: another machine claimed to be this job's new VM (refused;
	// nodeidentity.go). A problem until the job is done.
	Claimed *ClaimNote `json:"claimed,omitempty"`
	// ImageGen: the generation of the new VMs' key in the boot image the
	// manager created this job's new VM with (credentials.go); 0: before
	// round 11 (the old shared secret).
	ImageGen int `json:"image_gen,omitempty"`
	// BootImage: the name of the boot image the new VM was created with;
	// an image no unfinished job's new VM boots from may be removed (H).
	BootImage   string      `json:"boot_image,omitempty"`
	RecordWrong *RecordMiss `json:"record_wrong,omitempty"`
	// LostPass: the number of the pass the manager gave up because the
	// source had stopped reporting (see resumeLost). 0: none.
	LostPass int `json:"lost_pass,omitempty"`
	// ThenCutover: the running copy is the catch-up before a cutover the
	// operator asked for (see catchUpFirst): when it ends well the final
	// pass starts by itself. CutoverAsked: when Cut over was chosen.
	ThenCutover  bool       `json:"then_cutover,omitempty"`
	CutoverAsked *time.Time `json:"cutover_asked,omitempty"`
	// CutoverPlan: the person chose a time for the cutover (a maintenance
	// window). The manager starts it by itself at that time when the machine
	// is copied and ready; see cutoverPlanTick.
	CutoverPlan *time.Time `json:"cutover_plan,omitempty"`
	// Made: what the new VM was made with (set when it is created).
	Made *MadeWith `json:"made,omitempty"`
	// PlanWait: why the planned cutover could not start yet (said once in
	// the record, shown with the plan while it waits).
	PlanWait string `json:"plan_wait,omitempty"`
	// PlanMissed: a planned cutover that was not started (its time and its
	// grace passed, or its wave's window ended). Kept until a cutover is
	// planned again or started, so that the page says it and not only the
	// record.
	PlanMissed *PlanMiss `json:"plan_missed,omitempty"`
	// busy: what the manager is asking of the destination platform for this
	// job right now ("" = nothing). Those calls take 10-20 seconds each and
	// run without the manager's lock (see Manager.platform); meanwhile no
	// other action on the job is accepted.
	heldFor     string // a machine that reported in and was not taken by itself (said once)
	busy        string
	toolsAsking bool
	toolsAsked  time.Time
	// noToolsAsking, noToolsAsked: the re-check whether the platform's
	// tools image is in a new VM that had none (notools.go).
	noToolsAsking bool
	noToolsAsked  time.Time
	toolsErr      string
	toolsHinted   bool // the "what to look at" line was written
	final         bool
	tl            *trace.Logger
	// What the copy read from its source and how long that took, added up
	// over disks and passes (pace.go).
	paceBytes, paceMS     int64
	paceLastB, paceLastMS int64
	paceDisk              int
	// What it compared, and how long the destination (waiting for its
	// answer, writing) and the site (reading, sending) took: datastores and
	// sites are paced by these.
	paceScan, paceDestMS, paceSiteMS         int64
	paceLastScan, paceLastWait, paceLastSend int64
	// pacePaused: why the manager is pausing this copy (a try with one more
	// copy at once that did not stay); paceQueued: its place in the line.
	pacePaused string
	paceQueued time.Time
}

// Destination is a configured platform to migrate to.
type Destination struct {
	Name   string            `json:"name"`
	Driver string            `json:"driver"` // manual | hci | scp
	Params map[string]string `json:"params,omitempty"`
	// Check is the last compatibility check of an HCI destination and
	// Image its boot image on the datastore (check.go).
	Check *compat.Report `json:"check,omitempty"`
	Image *ImageState    `json:"image,omitempty"`
	// Capacity: what the destination offered at the last creation, and
	// what is planned for it (create.go).
	Capacity *CapacityState `json:"capacity,omitempty"`
	checking bool
}

// Config is given at start-up.
type Config struct {
	// SelfRoot: where to read /sys for the manager's own network cards
	// (tests); "" = "/" on Linux.
	SelfRoot  string
	DataDir   string
	Advertise string // host or IP nodes use to reach the manager
	HTTPPort  int
	RelayPort int
	DistDir   string                       // agent binaries and the base boot ISO, served under /dl/
	Logf      func(string, ...interface{}) // unused; the manager logs through its trace.Logger
	Version   string                       // of this binary, for diagnostics bundles
	// LogOut receives the human-readable log (nil: stderr).
	LogOut io.Writer
	// LogCapMB caps <data>/logs (0: HCIMIG_LOG_CAP_MB or 500).
	LogCapMB int
	// Public listener for machines at other sites; when PublicAddress is
	// set at start-up, these replace the stored settings and switch it on.
	PublicListen  string
	PublicAddress string
	PublicAllow   []string
	// DataInMemory: DataDir does not survive a restart (a manager booted
	// from the ISO without a data disk). The sign-in page says so.
	DataInMemory bool
}

// Manager holds all state. Everything is guarded by mu.
type Manager struct {
	// slowNIC: the manager's own emulated network cards (selfnic.go).
	slowNIC []string
	cfg     Config
	mu      sync.Mutex
	// cmpStarts: when the compares before planned cutovers start
	// (trust.go), worked out at most every 5 s.
	cmpStarts   map[string]time.Time
	cmpStartsAt time.Time
	Nodes       map[string]*Node `json:"nodes"`
	Jobs        map[string]*Job  `json:"jobs"`
	// ID, Name: this manager among others on the same platforms
	// (identity.go). Images: boot images it uploaded.
	ID     string                  `json:"manager_id"`
	Name   string                  `json:"manager_name,omitempty"`
	Images []UploadedImage         `json:"uploaded_images,omitempty"`
	Dests  map[string]*Destination `json:"destinations"`
	Conns  map[string]*Connection  `json:"connections"`
	Enroll string                  `json:"enroll"`
	Admin  string                  `json:"admin"`
	// Credentials that create nodes (credentials.go): the new VMs' key
	// generations, the manager's own readers' key, and until when the old
	// shared secret (Enroll) still enrols agents after an upgrade.
	ReceiverKeys []*ReceiverKey           `json:"receiver_keys,omitempty"`
	installCodes map[string]installCode   // the install codes shown, by account and life (memory)
	toolsBack    map[string]*toolsBackoff // destinations that did not answer about guest tools
	AgentKey     string                   `json:"agent_key,omitempty"`
	LegacyUntil  time.Time                `json:"legacy_until,omitempty"`
	WAN          WANSettings              `json:"wan"`
	Codes        map[string]*JoinCode     `json:"join_codes"`
	// Options: the operator's switches in Settings (collectorupdate.go).
	Options Options `json:"options"`
	// HCISources: VMs of an HCI the manager started from its boot image to
	// read them, and what it changed on them (hcisource.go).
	HCISources map[string]*HCISource `json:"hci_sources,omitempty"`
	// Mappings: where machines go, by rule (mapping.go).
	Mappings *Mappings `json:"mappings,omitempty"`
	// Waves: machines that copy and cut over together (waves.go).
	Waves map[string]*Wave `json:"waves,omitempty"`
	// Accounts: named sign-ins (accounts.go); their sessions and wrong
	// passwords, in memory. Guarded by mu.
	Accounts  map[string]*Account `json:"accounts,omitempty"`
	acctSess  map[string]*acctSession
	netst     netState // the manager machine's own network (netcfg.go)
	acctFails map[string]*acctFail
	// The archive of finished machines (housekeeping.go). Guarded by mu.
	archive    []*ArchivedJob
	archivedAt time.Time
	archiveNow bool
	// Password is the console password (a salted hash, see auth.go).
	Password *PasswordHash `json:"console_password,omitempty"`
	// Sign-in (auth.go): sessions, the setup code of a manager without a
	// password, wrong setup codes since it was made. Guarded by authMu.
	authMu     sync.Mutex
	sessions   map[string]time.Time
	setupCode  string
	setupFails int
	// OnSetupCode is called with each new setup code (the command prints
	// it on its terminal). Never logged.
	OnSetupCode func(code string) `json:"-"`
	// The console certificate (consolecert.go) and the built-in one, for
	// the admin listener's GetCertificate. Guarded by ccMu.
	ccMu    sync.Mutex
	console *consoleCert
	builtin *tls.Certificate
	// Operator stops of running passes (stop.go); how long the source has
	// to confirm. Guarded by mu.
	stopWait time.Duration
	fp       string
	cert     *tls.Certificate
	spki     string
	// The public listener (guarded by pubMu, never held with mu while
	// starting/stopping) and its limits; tests shorten the timeouts.
	pubMu            sync.Mutex
	pub              *publicServer
	pubErr           string
	pubOn            int32 // atomic: the public listener runs (read under mu)
	pubLimits        listenLimits
	pubHeaderTimeout time.Duration
	authTimeout      time.Duration // TLS + token handshake on relay connections
	guard            *guard
	wanRefused       int64
	imgPublic        atomic.Value // string: see imagePublicURL (wan.go)
	now              func() time.Time
	// Scheduler tick, automatic retry pauses, how long a silent source may
	// keep a pass "running", how long a receiver may wait at the relay.
	tick         time.Duration
	pace         map[string]*hostPace // what each platform host takes at once (pace.go)
	retryBackoff []time.Duration
	silentAfter  time.Duration
	maxPark      time.Duration
	parked       map[string]*parked // job -> receiver connection waiting at the relay
	events       eventHub           // consoles listening on /api/events
	tr           *trace.Logger      // the manager's own events
	store        *logStore          // <data>/logs
	// Collector deployment: how long to wait for a new collector to report
	// in, and for its readers to stop before it is deleted (tests shorten).
	collectorWait, detachWait time.Duration
	// hvCode: the join code in the Hyper-V host command of Add a machine
	// (one host, kept in memory only; a new one once it is used).
	hvCode struct{ code, id string }
	// How long a VM list request waits for a Hyper-V host's fresh list.
	hostListWait time.Duration
	// SCP (scpconn.go): clients and figures per connection; the longest
	// SCP took to list a VM made on HCI; a test's client settings.
	scpc       scpCache
	scpFindMax time.Duration
	scpWarmAt  time.Time
	scpTune    func(*scp.Config)
	// Saving (persist.go): gen counts changes (m.mu); sv writes them.
	gen uint64
	sv  saver
	// aud: the audit record (audit.go).
	aud auditLog
	// lists: the last VM list of each connection (origin.go).
	lists listings
	// mc: the rows of /api/machines and /api/summary (machines.go).
	mc machineCache
	// bt: batch adds (batch.go), in memory only.
	bt  batches
	ops actOps // operations of POST /api/machines/act (actops.go)
	// The job log files (joblog.go): logMu is held while they are written
	// or read; logGone: logs of jobs that are gone, removed at the next save.
	logMu   sync.Mutex
	logGone []string
	// sf: the state's files on disk (statefiles.go); unreadable: what the
	// start could not read.
	sf         stateFiles
	unreadable []string
	// waveRun: copies running per wave, during a scheduler round (waves.go).
	waveRun map[string]int
	// attachFn replaces attachVM in batches (tests).
	attachFn func(c *Connection, ref, name string) error
	// idx: the running copies by gate, during a scheduler round (queue.go).
	idx runIdx
	// creates: the new VMs being created per destination (create.go).
	creates map[string]*createPace
	// notes: the manager's own warnings of jobs, for their logs (jobnotes.go).
	notes jobNotes
}

func (m *Manager) logf(f string, a ...interface{}) { m.tr.Logf(f, a...) }

// Trace returns the manager's logger (the command makes it the default).
func (m *Manager) Trace() *trace.Logger { return m.tr }

// jt is the logger for events of a job's current pass.
func (m *Manager) jt(j *Job) *trace.Logger { return m.tr.With(j.ID, j.PassNo) }

func (m *Manager) track(j *Job) {
	j.tl = m.tr
	trace.Secret(j.Token)
}

// toolsImageWanted: whether the adaptation of j's system has a use for the
// platform's tools image in the VM's CD drive. m.mu held.
func (m *Manager) toolsImageWanted(j *Job) bool {
	if j.VM == nil || j.Spec == nil {
		return false
	}
	// A Windows system needs the image for its VirtIO disk driver. Every
	// system gets the platform's tools installed from it at its first
	// start, unless that is switched off.
	windows := strings.Contains(strings.ToLower(j.Spec.OS), "windows")
	if !windows && (m.Options.NoGuestTools || j.Params["guest_tools"] == "off") {
		return false
	}
	// A system that is left as it is gets no driver and no tools: the image
	// has no use in its CD drive, and a line saying what the adaptation
	// takes from it would be untrue.
	if asIs, _ := leaveAsIs(j, m.Nodes[j.Receiver]); asIs {
		return false
	}
	return true
}

// loadTools puts the platform's guest tools image into the new VM's CD
// drive before a cutover of a Windows system, so that the adaptation can
// give the system its VirtIO disk driver. Never fatal: without the image
// the system starts on an IDE disk, as before. m.mu held.
func (m *Manager) loadTools(j *Job) {
	if !m.toolsImageWanted(j) {
		return
	}
	lt := m.jt(j)
	drv, err := m.driverFor(j)
	if err != nil {
		return
	}
	tl, ok := drv.(dest.ToolsLoader)
	if !ok {
		if drv.Manual() {
			lt.Skipped("tools.load", "hand-made VM: load the platform's tools image into the VM's CD drive before the cutover (on HCI: Install Now on the VM's console page). With it the tools are installed at the first start and a Windows system can start from a VirtIO disk; without it the tools are installed by hand and Windows starts on IDE", nil)
		}
		return
	}
	m.traceDriver(drv, j)
	sp := lt.Step("tools.load", trace.F{"vmid": j.VM.ID})
	if err := m.platform(j, "loading the platform's tools image", func() error { return tl.LoadTools(j.VM) }); err != nil {
		sp.End(err)
		j.logf("the platform's tools image could not be loaded into the new VM (%v): the tools are not installed by themselves, and a Windows system starts from an IDE disk", err)
		return
	}
	sp.EndMsg(nil, "the platform's tools image is in the new VM's CD drive: the adaptation takes the VirtIO disk driver for Windows from it and schedules the tools to install at the first start")
}

// restartResumeAfter: how long after its start the manager begins again a
// copy pass that its restart interrupted (sources and destination VMs need
// a moment to report back).
var restartResumeAfter = 90 * time.Second

// New loads or initializes the state in cfg.DataDir.
func New(cfg Config) (*Manager, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	if old, ok := liveManagers.Load(cfg.DataDir); ok {
		old.(*Manager).Close() // started again in this process: its last changes first
	}
	m := &Manager{sv: saver{kick: make(chan struct{}, 1)}, cfg: cfg, lists: listings{m: map[string]*listing{}, busy: map[string]chan struct{}{}},
		bt: batches{byID: map[string]*Batch{}, keys: map[string]string{}}, Nodes: map[string]*Node{}, Jobs: map[string]*Job{}, Dests: map[string]*Destination{}, parked: map[string]*parked{},
		Codes: map[string]*JoinCode{}, now: time.Now, pubLimits: defaultListenLimits, pubHeaderTimeout: 10 * time.Second, authTimeout: 10 * time.Second,
		tick: 15 * time.Second, retryBackoff: defaultRetryBackoff, silentAfter: 3 * time.Minute, maxPark: 15 * time.Minute}
	m.guard = newGuard(func() time.Time { return m.now() })
	if cfg.SelfRoot != "" {
		m.slowNIC = slowNICs(cfg.SelfRoot)
	} else if runtime.GOOS == "linux" {
		m.slowNIC = slowNICs("/")
	}
	capMB := int64(cfg.LogCapMB)
	if capMB <= 0 {
		fmt.Sscan(os.Getenv("HCIMIG_LOG_CAP_MB"), &capMB)
	}
	st, err := newLogStore(cfg.DataDir, capMB<<20)
	if err != nil {
		return nil, err
	}
	m.store = st
	st.isLive = m.jobLive
	st.warn = func(msg string, f trace.F) { m.tr.Event(trace.Warn, "logs.cap", msg, f) }
	host, _ := os.Hostname()
	m.tr = trace.New(trace.Options{Node: host, Role: "manager", Stderr: cfg.LogOut, Sink: func(e *trace.Event) {
		e.NodeID = "manager"
		st.append(e)
		m.notes.noteEvent(e)
	}})
	go st.run()
	if err := applyRestore(cfg.DataDir); err != nil {
		m.tr.Event(trace.Error, "restore", "the pending restore was not applied: "+err.Error(), nil)
	}
	converted, err := m.loadState()
	if err != nil {
		return nil, err
	}
	if m.Jobs == nil {
		m.Jobs = map[string]*Job{}
	}
	if m.Nodes == nil {
		m.Nodes = map[string]*Node{}
	}
	if !converted {
		m.markLoaded() // the first save writes only what changes below
	}
	m.loadLogs()
	m.setShownZone()
	m.initCredentials(m.Enroll != "")
	if m.ID == "" {
		m.ID = newManagerID()
	}
	m.loadArchive()
	if t := os.Getenv("HCIMIG_ADMIN_TOKEN"); len(t) >= 20 {
		m.Admin = t // preset for an unattended manager (boot image, automation)
	}
	if m.Admin == "" {
		m.Admin = proto.NewToken()
	}
	if m.Conns == nil {
		m.Conns = map[string]*Connection{}
	}
	if m.Codes == nil {
		m.Codes = map[string]*JoinCode{}
	}
	if cfg.PublicAddress != "" {
		addr, err := normPublicAddress(cfg.PublicAddress)
		if err != nil {
			return nil, fmt.Errorf("--public-address: %v", err)
		}
		listen, err := normListen(cfg.PublicListen)
		if err != nil {
			return nil, fmt.Errorf("--public-listen: %v", err)
		}
		if _, err := parseAllow(cfg.PublicAllow); err != nil {
			return nil, fmt.Errorf("--public-allow: %v", err)
		}
		m.WAN.Enabled, m.WAN.PublicAddress, m.WAN.Listen, m.WAN.Allow = true, addr, listen, cfg.PublicAllow
	} else if cfg.PublicListen != "" {
		return nil, errors.New("--public-listen needs --public-address (the host:port remote machines use)")
	}
	m.collectorWait, m.detachWait, m.hostListWait = 10*time.Minute, 2*time.Minute, 10*time.Second
	m.stopWait = 30 * time.Second
	m.initAuth()
	m.loadConsoleCert()
	kept := m.vaultLoad()
	// Connections of an older release are pinned before anything uses
	// them (certpin.go).
	pinned := m.pinMissing()
	m.restoreCollectors()
	if _, ok := m.Dests["manual"]; !ok {
		m.Dests["manual"] = &Destination{Name: "manual", Driver: "manual"}
	}
	for _, d := range m.Dests {
		if d.Image != nil && d.Image.State == "preparing" {
			d.Image.State, d.Image.Detail = "failed", "the manager restarted while the boot image was being put on the datastore; it is put there again when the destination is checked or the first VM is created"
			if ck := d.Check.Get("boot-image"); ck != nil && ck.Status == compat.Running {
				ck.Status, ck.Detail = compat.Skip, d.Image.Detail
			}
		}
	}
	trace.Secret(m.Enroll, m.Admin)
	for _, c := range m.Conns {
		if c.Kind == "scp" && c.Auth != "password" {
			trace.Secret(c.User) // an SCP access key
		}
	}
	for _, n := range m.Nodes {
		n.wake = make(chan struct{}, 1)
		n.wasOn = true
		trace.Secret(n.Secret)
	}
	for _, j := range m.Jobs {
		m.track(j)
		j.Stopping = nil
		if j.PassNo < len(j.Passes) {
			j.PassNo = len(j.Passes)
		}
		// A record from before "repaired" was kept: a copy that ended well
		// since has repaired it.
		if w := j.RecordWrong; w != nil && !w.Repaired && len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].OK {
			w.Repaired = true
		}
		if j.State == "cutover" && scpRestarted(j) {
			continue
		}
		if j.State == "syncing" || j.State == "cutover" {
			final := j.State == "cutover"
			j.State, j.Detail = "failed", "the manager restarted during this pass; run it again (already copied blocks are kept)"
			if j.FailedStep == "" {
				j.FailedStep = "pass.done"
			}
			if !final {
				// An ordinary copy pass can simply run again: do that without
				// anybody asking, once the machines have reported back. A
				// cutover is not repeated blindly: the new VM may already be
				// adapted or switched off; a person looks at it first.
				at := time.Now().Add(restartResumeAfter)
				j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 1, m.retryMax(), &at, false
				j.Detail = fmt.Sprintf("the manager restarted during this pass — it continues by itself at %s (already copied blocks are kept)", clockAt(at))
			}
			j.logf("%s", j.Detail)
		}
	}
	// A platform reached only with the older RSA cipher suites is said
	// once per address (internal/tlscompat).
	tlscompat.OnLegacy(func(addr string) {
		m.tr.Event(trace.Warn, "connection", fmt.Sprintf("%s offers only TLS cipher suites with RSA key exchange; hcimig connects to it with those (AES, TLS 1.2 or later, its certificate still checked). Updating the platform gives it the modern ones", addr), trace.F{"address": addr})
	})
	m.tr.Event(trace.Info, "manager.start", fmt.Sprintf("manager %s started with %d job(s) and %d node(s)", cfg.Version, len(m.Jobs), len(m.Nodes)),
		trace.F{"version": cfg.Version, "data": cfg.DataDir, "data_in_memory": cfg.DataInMemory, "connections": len(m.Conns), "signins_restored": kept})
	if kept > 0 {
		m.tr.Event(trace.Info, "signins", fmt.Sprintf("%d platform sign-in(s) restored from the data disk: nobody has to type them again", kept), trace.F{"restored": kept})
	}
	// Written now, before anything else may change it; later changes go
	// through the writer (persist.go).
	m.gen++
	if err := m.saveFiles(converted); err != nil {
		return nil, fmt.Errorf("the state: %v", err)
	}
	if err := m.finishSplit(converted); err != nil {
		return nil, fmt.Errorf("state.json: %v", err)
	}
	m.sv.saved = m.gen
	m.startSaver()
	liveManagers.Store(cfg.DataDir, m)
	if pinned {
		m.mu.Lock()
		m.save() // the pins of older connections, written by the saver
		m.mu.Unlock()
	}
	return m, nil
}

// logf adds a line to the job's short log (shown in the console) and
// records it as an info (or warn/error, by its wording) event of the job.
func (j *Job) logf(f string, a ...interface{}) {
	msg := fmt.Sprintf(f, a...)
	j.addLog(msg)
	if j.tl != nil {
		j.tl.With(j.ID, j.PassNo).Logf("%s", msg)
	}
}

// logStep is logf for an event that also names a step and carries fields.
func (j *Job) logStep(level, step, ph, msg string, f trace.F) {
	j.addLog(msg)
	if step != "" {
		j.lastStep = step
	}
	if j.tl != nil {
		j.tl.With(j.ID, j.PassNo).Log(trace.Event{Level: level, Step: step, Ph: ph, Msg: msg, F: f})
	}
}

// migratedBefore: the latest finished migration of the same machine as j
// (the same source node; the same VM of the same platform connection read
// again after its reader was forgotten; or a machine with the same name and
// a card with the same MAC address under another entry, which is what an
// agent installed again is: it enrolls anew and gets a new id. Seen on the
// lab, 2026-12-05: after eight migrations of one machine its agent was
// installed again and the ninth was created without a word). m.mu held.
func (m *Manager) migratedBefore(j *Job, n *Node) *Job {
	var out *Job
	for _, e := range m.Jobs {
		if e == j || e.State != "done" {
			continue
		}
		same := e.SourceNode == j.SourceNode ||
			(j.SourceRef != "" && e.SourceRef == j.SourceRef && e.Origin != nil && j.Origin != nil && e.Origin.Connection != "" && e.Origin.Connection == j.Origin.Connection)
		if !same && n != nil && n.Machine != nil && n.Kind == "agent" {
			if old := m.Nodes[e.SourceNode]; old != nil && old != n && old.Kind == "agent" && old.Machine != nil && old.Name == n.Name && sameMACs(old.Machine, n.Machine) {
				same = true
			}
		}
		if same && (out == nil || e.Created.After(out.Created)) {
			out = e
		}
	}
	return out
}

func vmLabel(e *Job) string {
	if e.VM != nil && e.VM.Name != "" {
		return fmt.Sprintf("%q", e.VM.Name)
	}
	return fmt.Sprintf("%q", e.Name)
}

// addLog appends to the short log only.
func (j *Job) addLog(msg string) { j.addLogAt(time.Now(), msg) }

// addLogAt is addLog for something that happened earlier than it became
// known here: a line a node wrote while it could not reach the manager
// arrives when the link is back, and carries the time it was written (on
// the manager's clock), not the moment of its arrival. Never a time ahead
// of the manager's clock.
func (j *Job) addLogAt(at time.Time, msg string) {
	if now := time.Now(); at.IsZero() || at.After(now) {
		at = now
	}
	line := stamp(at) + " " + trace.Redact(msg)
	j.Log = append(j.Log, line)
	if len(j.Log) > logTail {
		j.Log = append(j.Log[:0:0], j.Log[len(j.Log)-logTail:]...)
	}
	j.logNew = append(j.logNew, line)
	if len(j.logNew) > logKeep {
		j.logNew = append(j.logNew[:0:0], j.logNew[len(j.logNew)-logKeep:]...)
	}
	j.logN++
}

// failStep remembers the most specific step that stopped the job: a failed
// sub-step (finalize.initramfs) wins over its parent (finalize), and any
// real step wins over the generic pass.done.
func (j *Job) failStep(step string) {
	cur := j.FailedStep
	switch {
	case step == "" || step == "pass.done" && cur != "":
	case cur == "" || cur == "pass.done":
		j.FailedStep = step
	case strings.HasPrefix(cur, step+"."):
		// keep the more specific one
	case strings.HasPrefix(cur, "source.") && strings.HasPrefix(step, "disk."):
		// A cause on the source's side (a place that cannot be read, a
		// freeze that ran out) stays named: the copy steps that end with
		// the closed connection afterwards are its consequence (the lab,
		// 2026-12-05: "Failed at disk.write" for a freeze that ran out).
	default:
		j.FailedStep = step
	}
}

// jobLive reports whether a job's log must be kept (it exists and is not done).
func (m *Manager) jobLive(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	return j != nil && j.State != "done"
}

func (m *Manager) enqueue(n *Node, c Command) {
	n.queue = append(n.queue, c)
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// online: the machine reported within the last 90 seconds, and the manager
// has not switched it off since (offAt): a new VM that the cutover powered
// off is gone at that moment, not a minute and a half later.
func (n *Node) online() bool {
	if !n.offAt.IsZero() && !n.LastSeen.After(n.offAt) {
		return false
	}
	return time.Since(n.LastSeen) < 90*time.Second
}

// switchedOff notes that the manager itself switched this machine off now.
func (n *Node) switchedOff() { n.offAt = time.Now() }

// advertise is the address nodes are told to use. With "auto" it is looked
// up each time, so a manager that got its address after it started (DHCP
// late, or a static address set from the console menu) hands out the right one.
func (m *Manager) advertise() string {
	if m.cfg.Advertise != "" && m.cfg.Advertise != "auto" {
		return m.cfg.Advertise
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			return n.IP.String()
		}
	}
	return "127.0.0.1"
}

// ManagerURL is what nodes are told to connect to, with the pinned
// certificate fingerprint.
func (m *Manager) ManagerURL() string {
	return fmt.Sprintf("https://%s:%d#sha256=%s", m.advertise(), m.cfg.HTTPPort, m.fp)
}

func (m *Manager) relayAddr() string { return fmt.Sprintf("%s:%d", m.advertise(), m.cfg.RelayPort) }

// ---------------------------------------------------------------------------
// Node side of the API

// RegisterReq is what a node sends when it enrolls or re-enrolls.
type RegisterReq struct {
	ID       string             `json:"id,omitempty"`
	Secret   string             `json:"secret,omitempty"`
	Kind     string             `json:"kind"`
	Name     string             `json:"name"`
	Version  string             `json:"version"`
	Machine  *inventory.Machine `json:"machine,omitempty"`
	MACs     []string           `json:"macs,omitempty"`
	IPs      []string           `json:"ips,omitempty"`
	DiskMB   []int64            `json:"disk_mb,omitempty"`
	DiskData []bool             `json:"disk_data,omitempty"`
	// Hardware: a destination machine says whether it is a physical server
	// or a VM (a source says it in Machine).
	Hardware *inventory.Hardware `json:"hardware,omitempty"`
	Via      string              `json:"via,omitempty"` // agent started by a collector: its name
	// SourceURL, VMRef: a reader of a VM through its platform says which
	// (the platform's address as it was given; empty for Hyper-V, whose
	// host is Via).
	SourceURL string `json:"source_url,omitempty"`
	VMRef     string `json:"vm_ref,omitempty"`
	// AgentFiles: what this program created on its machine (nil: nothing).
	AgentFiles *inventory.AgentFiles `json:"agent_files,omitempty"`
	// Service: an agent that runs as the service (it starts again by
	// itself, so it may be asked to update itself).
	Service bool `json:"service,omitempty"`
	// ConsoleNet: a collector whose address was typed on its own console
	// (its network has no DHCP) says so: it runs from memory and would lose
	// the address at its next restart, so the manager builds it into the
	// collector's image.
	ConsoleNet *ConsoleNet `json:"console_net,omitempty"`
}

// ConsoleNet is a fixed address set on a machine's own console.
type ConsoleNet struct {
	IP  string `json:"ip"`
	GW  string `json:"gw,omitempty"`
	DNS string `json:"dns,omitempty"`
}

// findNode is the existing node a registration is for, among those match
// allows (nil: any). m.mu held.
func (m *Manager) findNode(r *RegisterReq, match func(*Node) bool) *Node {
	ok := func(e *Node) bool { return match == nil || match(e) }
	var n *Node
	if r.Kind == "agent" && r.Machine != nil {
		// The same source enrolling again (agent restarted) keeps its identity.
		for _, e := range m.Nodes {
			if ok(e) && e.Kind == "agent" && e.Name == r.Name && e.Machine != nil && sameMACs(e.Machine, r.Machine) {
				n = e
			}
		}
	}
	if n == nil && r.Kind == "agent" && r.Machine != nil && r.Machine.BootImage {
		// A powered-off machine started from the boot image is the same
		// machine whatever it was called the last time: the name now comes
		// from its disks, and an older image reported every such machine as
		// "hcimig". Without this it would be listed twice.
		for _, e := range m.Nodes {
			if ok(e) && e.Kind == "agent" && e.Machine != nil && (e.Machine.BootImage || e.Name == "hcimig") && sameMACs(e.Machine, r.Machine) {
				n = e
			}
		}
	}
	if n == nil && (r.Kind == "collector" || r.Kind == "hyperv-host") {
		// A collector or Hyper-V host that rebooted (or lost its id) is
		// known by its name: the connection it serves is bound to that name.
		for _, e := range m.Nodes {
			if ok(e) && e.Kind == r.Kind && e.Name == r.Name {
				n = e
			}
		}
	}
	if n == nil && r.Kind == "receiver" {
		// A destination VM that rebooted keeps its identity and its job.
		for _, e := range m.Nodes {
			if ok(e) && e.Kind == "receiver" && len(r.MACs) > 0 && strings.Join(e.MACs, ",") == strings.Join(r.MACs, ",") {
				n = e
			}
		}
	}
	return n
}

// registerWith enrolls or re-enrolls a node. cred is the enrollment secret
// or a join code; a node that proves its own id and secret needs neither.
// public: the request came through the public listener (no enrollment
// secret there).
func (m *Manager) registerWith(r *RegisterReq, remote, cred string, public bool) (*Node, error) {
	return m.registerScoped(r, remote, cred, public, nil)
}

// registerScoped: registerWith with the credential's scope already decided
// (pre, the Go tests only; nil: decided from cred).
func (m *Manager) registerScoped(r *RegisterReq, remote, cred string, public bool, pre *enrolScope) (*Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n *Node
	if r.ID != "" {
		if e := m.Nodes[r.ID]; e != nil && eq(r.Secret, e.Secret) {
			n = e
		}
	}
	var onward *Job
	if j := m.migratedCopy(r); j != nil {
		if !m.onwardSource(j, n, r, cred) {
			// The cut-over copy of a source started its own copy of the
			// agent (a service the adaptation could not remove, or the
			// source's own install started again by hand): it is not a
			// second source.
			why := fmt.Sprintf("this is the migrated copy of %s (the new VM of job %s): an agent on it is not taken as a second source with what it showed (the agent that came over with the disks, or an install command from before that cutover). "+
				"If the agent came over with the disks, remove it there with: hcimig agent --uninstall. "+
				"To migrate this VM onward as a source of its own, open Add a machine in the console now and run the install command it shows on this VM: a command made after that cutover is accepted", j.Name, j.ID)
			m.identityRefused(r, remote, "", why)
			return nil, errEnrol{"migrated-copy", why}
		}
		onward = j
	}
	var scope *enrolScope
	if n == nil && pre != nil {
		scope = pre
		if n = m.findNode(r, scope.match); n != nil {
			n.Secret = proto.NewToken()
		}
	} else if n == nil {
		var err error
		if scope, err = m.enrolCredential(cred, r, public); err != nil {
			m.identityRefused(r, remote, "", err.Error())
			var ce errClaimed
			if errors.As(err, &ce) {
				m.claimProblem(ce.job, r, remote) // the job's copies stop until a person chooses
			}
			return nil, err
		}
		n = m.findNode(r, scope.match)
		if err := m.admit(scope, n); err != nil {
			return nil, err
		}
		if n != nil {
			// Taking over a known node without its secret (nodeidentity.go).
			if err := m.mayReclaim(n, r, remote, scope); err != nil {
				return nil, err
			}
			n.Secret = proto.NewToken()
		}
	}
	if err := m.hciSourceTaken(r, n, remote); err != nil {
		return nil, err
	}
	if n == nil {
		if err := m.nameTaken(r, remote, scope); err != nil {
			return nil, err
		}
		n = &Node{ID: proto.NewToken()[:10], Secret: proto.NewToken(), wake: make(chan struct{}, 1), Kind: r.Kind, Name: r.Name}
		if scope != nil {
			n.Account = scope.account // an install code's account (credentials.go)
		}
		m.Nodes[n.ID] = n
	}
	// A node's kind and name are fixed at its first enrolment (nodeidentity.go).
	if err := m.sameIdentity(n, r, remote); err != nil {
		return nil, err
	}
	if onward != nil && n.MigratedFrom == "" {
		n.MigratedFrom = onward.ID
		m.tr.Event(trace.Info, "enroll", fmt.Sprintf("source %q is the new VM of the finished migration %s (job %s), added as a source of its own with an install command made after that cutover", r.Name, onward.Name, onward.ID),
			trace.F{"node": r.Name, "node_id": n.ID, "remote": remote, "earlier_job": onward.ID})
	}
	n.Version, n.Remote, n.LastSeen = r.Version, remote, time.Now()
	if n.Kind != "receiver" || n.JobID == "" || len(n.MACs) == 0 {
		// A bound new VM keeps the addresses it was bound by.
		n.MACs = r.MACs
	}
	n.IPs, n.DiskMB, n.Via = r.IPs, r.DiskMB, r.Via
	if r.VMRef != "" {
		if c := m.sourceConn(r.SourceURL, r.Via); c != nil {
			n.Conn, n.VMRef = c.Name, r.VMRef
		}
	}
	n.DiskData = r.DiskData
	if r.Hardware != nil {
		n.Hardware = r.Hardware
	}
	if r.Machine != nil {
		n.Machine = r.Machine
	}
	n.AgentFiles = r.AgentFiles
	n.Service = r.Service
	if r.Service {
		m.installServiceSeen(n, time.Now())
	}
	m.agentUpdated(n)
	if n.Removal != nil && n.Removal.State != "removing" {
		// It runs again (someone started it after it was removed).
		n.Removal = nil
	}
	n.queue = nil
	n.wasOn = true
	n.WAN = public
	if scope != nil {
		m.codeUsed(scope.code, n, remote)
	}
	trace.Secret(n.Secret)
	f := trace.F{"kind": n.Kind, "node": n.Name, "node_id": n.ID, "remote": remote, "version": n.Version, "ips": n.IPs, "macs": n.MACs, "disk_mb": n.DiskMB}
	if n.Machine != nil {
		f["os"], f["firmware"], f["disks"] = n.Machine.OS, n.Machine.Firmware, len(n.Machine.Disks)
	}
	lt := m.tr
	if j := m.Jobs[n.JobID]; j != nil {
		lt = m.jt(j)
	}
	lt.Log(trace.Event{Level: trace.Info, Step: "enroll", Ph: trace.PhOK, Msg: fmt.Sprintf("%s %q enrolled from %s (id %s)", n.Kind, n.Name, remote, n.ID), F: f})
	if n.Kind == "receiver" {
		if scope != nil && scope.job != nil {
			// The hand-made VM of a manual destination, admitted by the code
			// of its job: bound to that job (an empty one only; matchReceiver
			// holds one whose disks hold data).
			j := scope.job
			if n.JobID == "" && j.Receiver == "" && j.VM != nil && len(j.VM.MACs) == 0 && j.State == "provisioned" && n.emptyDisks() && fits(j.Spec, n) {
				m.bind(j, n)
			}
		}
		m.matchReceiver(n)
	}
	m.hciSourceEnrolled(n)
	m.nodeOrigin(n)
	if j := m.Jobs[n.JobID]; j != nil && j.SourceNode == n.ID && n.Origin != nil {
		j.Origin = n.Origin.clone()
	}
	if n.Kind == "collector" {
		var code *JoinCode
		if scope != nil {
			code = scope.code
		}
		m.collectorEnrolled(n, code)
		m.collectorConsoleNet(n, r.ConsoleNet)
	}
	if n.Kind == "hyperv-host" {
		m.hypervEnrolled(n)
	}
	m.readerEnrolled(n, remote)
	m.save()
	return n, nil
}

// SourceBusy is what a source answers to "start a pass" while its earlier
// pass still runs.
const SourceBusy = "the source is still busy with the previous pass"

// resumeLost takes back a pass the manager had given up. When a source
// does not report for a few minutes during a pass (the link between the
// sites is down, a router lost power) the manager marks the pass failed and
// plans automatic tries. But the source does not give up that fast: it
// keeps trying to reach the new VM, and when the link returns it goes on
// with the same pass where it was. Seen on the lab on 2026-12-02 after a
// power loss: both copies ran on while the manager showed them as failed,
// its automatic try was refused ("still busy with the previous pass") and
// it stopped trying; the copies would have finished unseen and a person
// would have had to start them again.
//
// So: a report from the source on the very pass that was given up puts the
// job back to "copying" (the planned tries are dropped); and when a new
// pass was already started and the source refuses it because the old one
// still runs, the new one is withdrawn and the old one counts again. A
// cutover that was asked for in that new pass follows when the old pass
// ends well. Reports whether it did so. m.mu held.
func (m *Manager) resumeLost(j *Job, r *Report) bool {
	if j.LostPass == 0 || r.Pass == 0 || len(j.Passes) == 0 || j.busy != "" {
		return false
	}
	thenCutover := false
	switch {
	case j.State == "failed" && r.Pass == j.LostPass && j.PassNo == j.LostPass && !(r.Done && r.Error != ""):
		// The source reports on the pass that was given up.
	case (j.State == "syncing" || j.State == "cutover") && r.Done && r.Error == SourceBusy && r.Pass == j.PassNo && j.PassNo == j.LostPass+1 && len(j.Passes) >= 2:
		// A new pass was started and refused: withdraw it.
		thenCutover = j.Passes[len(j.Passes)-1].Final && !j.Passes[len(j.Passes)-2].Final
		j.Passes = j.Passes[:len(j.Passes)-1]
		j.PassNo--
	default:
		return false
	}
	p := &j.Passes[len(j.Passes)-1]
	p.Error, p.OK, p.Seconds = "", false, 0
	j.State = "syncing"
	if p.Final {
		j.State = "cutover"
	}
	j.Detail, j.FailedStep, j.LostPass = "", "", 0
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
	if thenCutover {
		j.ThenCutover = true
	}
	msg := "the source reports again and is still running this copy: after the interruption it reached the new VM again by itself and goes on where it was (blocks already delivered are not sent again). The copy counts as running; nothing is started anew"
	if thenCutover {
		msg += ". The cutover that was asked for follows when this copy is finished"
	}
	j.logStep(trace.Info, "pass.resumed", trace.PhOK, msg, trace.F{"pass": j.PassNo})
	return true
}

// receiverRun follows which run of the receiving program a destination VM
// reports. A new run means the VM was restarted while it waited between
// copies (a host failure, a restart by hand): the program's record of what
// is already on its disks went with its memory. The next copy then reads
// both sides completely and compares everything, however little changed,
// so a cutover started in that state takes as long as a full comparison.
// The manager therefore forgets the job's memo (the cutover forecast then
// says so) and, when the job was waiting between copies, starts that copy
// at once, so the record exists again well before anybody cuts over.
// m.mu held.
func (m *Manager) receiverRun(n *Node) {
	var st struct {
		Run string `json:"run"`
	}
	if json.Unmarshal(n.Status, &st) != nil || st.Run == "" || st.Run == n.Run {
		return
	}
	first := n.Run == ""
	n.Run = st.Run
	j := m.Jobs[n.JobID]
	if first || j == nil || j.Receiver != n.ID {
		m.save()
		return
	}
	copied := false
	for _, p := range j.Passes {
		if p.OK && !p.Final {
			copied = true
		}
	}
	if !copied || j.State == "done" || j.State == "syncing" || j.State == "cutover" {
		// Nothing to lose yet, nothing left to do, or a pass is running:
		// that pass fails by itself and what it left is compared again.
		j.Memo = nil
		m.save()
		return
	}
	j.Memo = nil
	msg := "the new VM was restarted: its record of what is already on its disks is gone, so the next copy reads and compares everything once (nothing is copied twice). "
	if j.State == "synced" && j.busy == "" {
		if err := m.startPass(j, false); err != nil {
			msg += "That copy could not be started now (" + err.Error() + "): run a copy before the cutover, or the cutover takes as long as a full comparison"
		} else {
			msg += "That copy was started now, so a later cutover is short again"
		}
	} else {
		msg += "Run a copy before the cutover, or the cutover takes as long as a full comparison"
	}
	j.logStep(trace.Warn, "destination.restarted", trace.PhOK, msg, trace.F{"receiver": n.ID})
	m.save()
}

func sameMACs(a, b *inventory.Machine) bool {
	if len(a.NICs) == 0 || len(b.NICs) == 0 {
		return false
	}
	set := map[string]bool{}
	for _, n := range a.NICs {
		set[strings.ToLower(n.MAC)] = true
	}
	for _, n := range b.NICs {
		if set[strings.ToLower(n.MAC)] {
			return true
		}
	}
	return false
}

// matchReceiver binds a freshly booted destination VM to its job: by the MAC
// addresses of the VM the driver created, or, when exactly one job is
// waiting for a manually created VM, to that job.
func (m *Manager) matchReceiver(n *Node) {
	if m.hciSourceRefuses(n) {
		return // a source VM started from the image: never a destination
	}
	if m.testReported(n) {
		return // the test copy of a new VM: it adapts, it never takes a copy
	}
	if n.JobID != "" {
		if j := m.Jobs[n.JobID]; j != nil {
			m.serve(j, n)
			if j.State == "done" {
				// The migration is over and the VM came up from the boot image
				// again (a hand-made VM whose boot order was not changed): its
				// console should say so instead of "waiting for a copy".
				m.enqueue(n, Command{Cmd: "finished", Job: j.ID})
			}
			return
		}
		n.JobID = ""
	}
	if m.claimedBound(n) {
		return // the MACs of a new VM bound to another node (nodeidentity.go)
	}
	var waiting []*Job
	for _, j := range m.Jobs {
		if j.State != "provisioned" || j.Receiver != "" {
			continue
		}
		if j.VM != nil {
			for _, a := range j.VM.MACs {
				for _, b := range n.MACs {
					if strings.EqualFold(a, b) {
						m.bind(j, n)
						return
					}
				}
			}
		}
		if j.VM != nil && len(j.VM.MACs) == 0 {
			waiting = append(waiting, j)
		}
	}
	if len(waiting) == 1 && fits(waiting[0].Spec, n) {
		j := waiting[0]
		if !n.emptyDisks() {
			// Not taken by itself: this could be a machine that was started
			// from the image by mistake (a source, somebody's server), and
			// the first copy would overwrite it. A person chooses it on the
			// machine's page, where the warning is shown.
			if j.heldFor != n.ID {
				j.heldFor = n.ID
				why := "its disks already hold data"
				if len(n.DiskData) != len(n.DiskMB) {
					why = "its boot image is older and does not say whether its disks are empty"
				}
				j.logStep(trace.Warn, "bind", trace.PhSkip, fmt.Sprintf("a machine started from the boot image reported in (%s, %s), but %s: it is not used as the new VM by itself. If it is the new VM, choose it on this machine's page; everything on its disks is then overwritten",
					n.Name, strings.Join(n.IPs, ", "), why), trace.F{"receiver": n.ID, "receiver_name": n.Name, "disk_mb": n.DiskMB, "disk_data": n.DiskData})
			}
			return
		}
		m.bind(j, n)
	}
}

// emptyDisks: the machine said, for every disk, that nothing is written on
// it. Only then is it taken as a new VM without a person choosing it.
func (n *Node) emptyDisks() bool {
	if len(n.DiskData) == 0 || len(n.DiskData) != len(n.DiskMB) {
		return false
	}
	for _, d := range n.DiskData {
		if d {
			return false
		}
	}
	return true
}

func fits(s *dest.VMSpec, n *Node) bool {
	if s == nil || len(n.DiskMB) < len(s.DiskMB) {
		return false
	}
	for i, mb := range s.DiskMB {
		if n.DiskMB[i] < mb {
			return false
		}
	}
	return true
}

// receiverOwner: the job a new VM belongs to: the one it is bound to, or
// the one whose VM has its MAC addresses (made for that job, not bound
// yet). nil: a VM no job has. m.mu held.
func (m *Manager) receiverOwner(n *Node) *Job {
	if j := m.Jobs[n.JobID]; j != nil {
		return j
	}
	for _, j := range m.Jobs {
		if j.State != "done" && (j.Receiver == n.ID || j.VM != nil && overlap(j.VM.MACs, n.MACs)) {
			return j
		}
	}
	return nil
}

func (m *Manager) bind(j *Job, n *Node) {
	j.Receiver, n.JobID = n.ID, j.ID
	j.State, j.Detail = "ready", ""
	took := ""
	if j.ProvisionedAt != nil && j.ReportInSec == 0 {
		// How long a new VM takes from "created and started" to reporting
		// in, measured here: the console says it instead of a guess.
		if d := time.Since(*j.ProvisionedAt); d > 0 && d < 24*time.Hour {
			j.ReportInSec = d.Seconds()
			took = fmt.Sprintf(", %s after it was created", d.Round(time.Second))
		}
	}
	j.logStep(trace.Info, "bind", trace.PhOK, fmt.Sprintf("destination VM %q (%s) is up and bound to this job%s", n.Name, strings.Join(n.IPs, ", "), took),
		trace.F{"receiver": n.ID, "receiver_name": n.Name, "ips": n.IPs, "disk_mb": n.DiskMB, "macs": n.MACs, "report_in_seconds": int(j.ReportInSec)})
	m.serve(j, n)
	if j.AutoStart && len(j.Passes) == 0 {
		// "Save and start": the first copy needs no further click.
		if err := m.startPass(j, false); err != nil {
			j.Detail = "the first copy could not be started by itself: " + err.Error()
			j.logStep(trace.Warn, "job.auto-start", trace.PhFail, j.Detail+". Start it from the machine's page", nil)
		} else if j.QueuedAt != nil {
			j.logStep(trace.Info, "job.auto-start", trace.PhOK, "the new VM reported in: the first copy waits its turn and then starts by itself (Save and start)", nil)
		} else {
			j.logStep(trace.Info, "job.auto-start", trace.PhOK, "the new VM reported in: the first copy starts by itself (Save and start)", nil)
		}
	}
}

func (m *Manager) serve(j *Job, n *Node) {
	c := Command{Cmd: "serve", Job: j.ID, Token: j.Token, Pass: j.PassNo}
	if j.Path != "direct" {
		c.Relay = m.relayFor(n)
	}
	m.enqueue(n, c)
}

// poll blocks until there is a command for the node or the wait expires.
func (m *Manager) poll(id, secret string, status json.RawMessage, wait time.Duration) ([]Command, error) {
	m.mu.Lock()
	n := m.Nodes[id]
	if n == nil || !eq(secret, n.Secret) {
		m.mu.Unlock()
		return nil, errors.New("unknown node: enroll again")
	}
	n.LastSeen = time.Now()
	if len(status) > 0 {
		n.Status = status
		n.statusSeq++
		if n.Kind == "receiver" {
			m.receiverRun(n)
			m.testStatus(n)
		}
	}
	if n.Kind == "collector" || n.Kind == "hyperv-host" {
		m.reconcileCollector(n)
		m.autoUpdateCollector(n)
		m.nodeChecks(n)
	}
	if n.Kind == "agent" {
		m.autoUpdateAgent(n)
	}
	wake := n.wake
	if len(n.queue) == 0 {
		m.mu.Unlock()
		select {
		case <-wake:
		case <-time.After(wait):
		}
		m.mu.Lock()
		if m.Nodes[id] != n || !eq(secret, n.Secret) {
			// Enrolled again meanwhile: what is queued (attach carries a
			// platform password) goes only to a poll with the new secret.
			m.mu.Unlock()
			return nil, errors.New("unknown node: enroll again")
		}
	}
	q := n.queue
	n.queue = nil
	if len(q) > 0 {
		n.takenSeq = n.statusSeq
	}
	n.LastSeen = time.Now()
	need := false
	for _, c := range q {
		if c.Cmd == "poweroff" {
			n.switchedOff() // it takes the command now and is gone
		}
		need = need || lasting(c)
	}
	gen, written := m.gen, m.onDisk()
	m.mu.Unlock()
	if need && !written {
		// An order that changes the machine for good leaves only once the
		// state that gave it is on disk (persist.go).
		m.flushWait(gen)
	}
	return q, nil
}

// Report is posted by an agent while and after it runs a command.
type Report struct {
	Job      string               `json:"job"`
	Progress *transfer.Progress   `json:"progress,omitempty"`
	Result   *transfer.SendResult `json:"result,omitempty"`
	Error    string               `json:"error,omitempty"`
	Done     bool                 `json:"done"`
	Log      string               `json:"log,omitempty"`
	Pass     int                  `json:"pass,omitempty"` // the pass it reports on (0: not said)
	// Uninstall: the node removed hcimig from its machine and is exiting.
	Uninstall *UninstallResult `json:"uninstall,omitempty"`
	// Stopped: this end-of-pass report is the answer to "abort" (the pass
	// ended because the operator stopped it). StopRefused: the source could
	// not stop the pass, and why (the guest adaptation had begun).
	Stopped     bool   `json:"stopped,omitempty"`
	StopRefused string `json:"stop_refused,omitempty"`
	// SourceOff: the reader shut the source VM down before this final copy
	// (Command.ShutdownFirst) and it is off.
	SourceOff bool `json:"source_off,omitempty"`
}

func (m *Manager) report(id, secret string, r *Report) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !eq(secret, n.Secret) {
		return errors.New("unknown node")
	}
	n.LastSeen = time.Now()
	if r.Uninstall != nil {
		m.uninstalled(n, r.Uninstall)
		m.save()
		return nil
	}
	j := m.Jobs[r.Job]
	if j == nil || j.SourceNode != id {
		m.tr.Event(trace.Warn, "report", fmt.Sprintf("report from %s %q for a job it does not own (%s) refused", n.Kind, n.Name, r.Job), trace.F{"node_id": id})
		return errors.New("unknown job")
	}
	if r.Log != "" {
		j.logf("source: %s", r.Log)
	}
	if r.SourceOff && !j.SrcOffFirst && (r.Pass == 0 || r.Pass == j.PassNo) {
		j.SrcOffFirst = true
		j.srcShutUntil, j.progAt = time.Time{}, time.Now() // the copy's own silence counts from here
		if j.State == "cutover" {
			j.Detail = "final pass running (the source is off)"
		}
		m.save()
	}
	if r.Progress != nil {
		j.paceFeed(r.Progress)
		if r.Pass == 0 || r.Pass == j.PassNo {
			m.cpuWatch(j, n, r.Progress)
		}
		moved := progressAdvanced(j.Progress, r.Progress)
		j.Progress = r.Progress
		if moved && (r.Pass == 0 || r.Pass == j.PassNo) {
			j.progressSeen(time.Now())
		}
	}
	if m.resumeLost(j, r) {
		m.save()
		if r.Error == SourceBusy {
			return nil // that answer is dealt with: the earlier pass runs on
		}
	}
	if r.StopRefused != "" && j.Stopping != nil && (r.Pass == 0 || r.Pass == j.Stopping.Pass) {
		m.stopRefused(j, r.StopRefused)
		m.save()
	}
	if r.Done && j.Stopping != nil && (j.State == "syncing" || j.State == "cutover") && (r.Pass == 0 || r.Pass == j.PassNo) && (r.Error != "" || r.Stopped) {
		// The answer to "abort": the pass ended because the operator stopped it.
		m.passStopped(j, true, r.Error)
		m.save()
		return nil
	}
	if r.Done {
		// A report that arrives twice (its answer was lost on the way) or
		// for an older pass must not finish the job a second time.
		if (j.State != "syncing" && j.State != "cutover") || (r.Pass != 0 && r.Pass != j.PassNo) || j.busy != "" {
			m.jt(j).Event(trace.Debug, "report", fmt.Sprintf("late or repeated end-of-pass report ignored (pass %d, job is %s at pass %d)", r.Pass, j.State, j.PassNo),
				trace.F{"report_pass": r.Pass, "state": j.State})
			return nil
		}
		m.passDone(j, r.Result, r.Error)
		m.save()
	}
	return nil
}

// ---------------------------------------------------------------------------
// Pipeline

// platform runs one slow call to the destination platform for job j without
// holding the manager's lock. Creating a VM or switching it to its own disk
// takes 10 to 20 seconds on HCI; with the lock held, nothing else was
// answered in that time: no console request, no report of a running copy,
// no node's poll. A handful of jobs created or cut over together froze the
// manager for minutes, long enough for it to declare running copies dead
// ("the source has not reported"). The job is marked busy instead: actions
// on it are refused and its end-of-pass reports are not processed twice
// until the call returns. m.mu held on entry and on return.
func (m *Manager) platform(j *Job, what string, call func() error) error {
	j.busy = what
	m.mu.Unlock()
	var err error
	func() {
		defer func() {
			m.mu.Lock()
			j.busy = ""
			m.applyJobNotes()
		}()
		err = call()
	}()
	// The platform refused the sign-in the destination's connection holds:
	// noted there, so that the next steps do not try it again (signin.go).
	if signInRefused(err) {
		if d := m.Dests[j.Destination]; d != nil {
			if c := m.Conns[d.Params["connection"]]; c != nil && c.password != "" {
				m.signInNote(c, err)
			}
		}
	}
	return err
}

func (m *Manager) driverFor(j *Job) (dest.Driver, error) {
	d := m.Dests[j.Destination]
	if d == nil {
		return nil, fmt.Errorf("destination %q is not configured", j.Destination)
	}
	// A destination that names a connection gets its address and login
	// from there; the password exists only in this process's memory.
	extra := j.Params
	if j.Target != nil {
		extra = map[string]string{}
		targetParams(j.Target, extra)
		for k, v := range j.Params {
			extra[k] = v
		}
	}
	params, err := m.destParams(d, extra)
	if err != nil {
		return nil, err
	}
	dest.SetSiteImage(m.siteImage) // drivers that can upload use the manager's own boot image
	return m.newDriver(d, params)
}

// newDriver builds the driver of a destination with its parameters. An
// SCP destination (the SCP route: a pool whose HCI hcimig has no sign-in
// for) uses its SCP connection's shared client. m.mu held.
func (m *Manager) newDriver(d *Destination, params map[string]string) (dest.Driver, error) {
	if d.Driver != "scp" {
		return dest.New(d.Driver, params)
	}
	c := m.Conns[d.Params["connection"]]
	if c == nil || c.Kind != "scp" {
		return nil, fmt.Errorf("destination %s: there is no SCP connection called %q", d.Name, d.Params["connection"])
	}
	if c.password == "" {
		return nil, fmt.Errorf("sign in to SCP %s again: this manager does not have its secret key any more", c.Name)
	}
	cl, err := m.scpClient(c.Name, m.scpConfig(c))
	if err != nil {
		return nil, err
	}
	delete(params, "_pass") // the client has the key; the driver keeps none
	delete(params, "_user")
	params["_manager"] = m.ID // its boot images say whose they are
	return scpdest.New(cl, c.URL, params)
}

// CreateJob adds a job for an enrolled source.
// defaultDestination is the destination of a job created without one: the
// one real (not "manual") destination when there is exactly one; "manual"
// only when no real destination exists (or when asked for by name). With
// several, the caller must choose. m.mu held.
func (m *Manager) defaultDestination() (string, error) {
	var real []string
	for name, d := range m.Dests {
		if d.Driver != "manual" {
			real = append(real, name)
		}
	}
	switch len(real) {
	case 0:
		return "manual", nil
	case 1:
		return real[0], nil
	}
	sort.Strings(real)
	return "", fmt.Errorf("there are %d destinations (%s): say which one this machine goes to", len(real), strings.Join(real, ", "))
}

// CreateJob creates a job. SCP's figures a target needs are read first
// when they are not at hand (scpjob.go), outside the lock.
func (m *Manager) CreateJob(j *Job) (*Job, error) {
	for i := 0; ; i++ {
		out, err := m.createJob(j)
		var ns *needSCP
		if i < 3 && errors.As(err, &ns) {
			if ferr := m.scpFetch(ns); ferr != nil {
				return nil, fmt.Errorf("reading SCP %s: %v", ns.conn, ferr)
			}
			continue
		}
		return out, err
	}
}

func (m *Manager) createJob(j *Job) (*Job, error) {
	if err := checkJobParams(j.Params); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[j.SourceNode]
	if n == nil || n.Kind != "agent" || n.Machine == nil {
		return nil, errors.New("pick an enrolled source")
	}
	for _, e := range m.Jobs {
		if e.SourceNode == j.SourceNode && e.State != "done" {
			return nil, fmt.Errorf("source %q already has job %q", n.Name, e.Name)
		}
	}
	if err := m.hciSourceJobCheck(j, n); err != nil {
		return nil, err
	}
	// The choice for the source at cutover: a request from an older client
	// says it by shutdown_source alone.
	if j.SourceAfter == "" && j.ShutdownSrc {
		j.SourceAfter = "shutdown"
	}
	if j.SourceAfter == "disconnect" {
		if why := cannotDisconnect(n); why != "" {
			return nil, errors.New(why)
		}
	}
	if err := j.setAfter(j.SourceAfter); err != nil {
		return nil, err
	}
	if j.Name == "" {
		j.Name = DefaultVMName(n.Name, time.Now().In(m.nameZone(j.zone)))
	}
	if j.Path == "" {
		j.Path = "auto"
	}
	m.nodeOrigin(n)
	mach := *n.Machine
	j.Plain, j.PlainChanges, j.PlainDropped, j.PlainIDs = false, nil, nil, nil
	// A system that is left as it is cannot be told that its RAID sets
	// have become plain disks: such a migration copies them as they are.
	asIsRaid := j.Params["adapt"] == "off" && !j.RaidAsIs && mach.Plain.HasChanges()
	if j.Params["adapt"] == "off" && mach.Plain.HasChanges() {
		j.RaidAsIs = true
	}
	if !j.RaidAsIs && mach.Plain.HasChanges() {
		// Software RAID becomes plain disks: the machine is what the
		// reader's plan says, and the disks chosen are disks of that plan.
		pm, err := mach.AsPlain(j.Disks)
		if err != nil {
			return nil, fmt.Errorf("%v. With its software RAID turned into plain disks this machine's disks are %s: choose among those, or choose to copy the RAID sets as they are", err, planDiskNames(mach.Plain))
		}
		mach = *pm
		j.Plain = true
		for _, c := range mach.Plain.Changes {
			for _, d := range mach.Disks {
				if d.Name == c.Disk {
					c.AsIs = ""
					j.PlainChanges = append(j.PlainChanges, c)
				}
			}
		}
		j.PlainDropped = append([]string(nil), mach.Plain.Dropped...)
		for _, d := range mach.Disks {
			if d.Plain != nil && d.Plain.ID != "" {
				if j.PlainIDs == nil {
					j.PlainIDs = map[string]string{}
				}
				j.PlainIDs[d.Name] = d.Plain.ID
			}
		}
	} else if len(j.Disks) > 0 {
		var keep []inventory.Disk
		for _, d := range mach.Disks {
			for _, want := range j.Disks {
				if strings.EqualFold(want, d.Name) {
					keep = append(keep, d)
				}
			}
		}
		if len(keep) == 0 {
			return nil, errors.New("none of the selected disks exist on the source")
		}
		mach.Disks = inventory.OrderBootFirst(keep)
	}
	// The firmware of the new VM follows the source. Only a disk image
	// file cannot say how its machine started: there it is read off the
	// partition table (a disk with both a BIOS-boot and an EFI partition,
	// as cloud images have, is taken as BIOS), and the job may say it.
	if v := j.Params["firmware"]; v != "" {
		if mach.Platform != "image" {
			return nil, fmt.Errorf("this source says how it starts (%s) and its new VM is made the same way; the setting firmware=%s is for a source that is a disk image file only", firstOf(mach.Firmware, "bios"), v)
		}
		mach.Firmware = v
	}
	j.Spec = dest.SpecFor(&mach, j.Name, j.KeepMAC)
	if v := j.Params["disk_bus"]; v != "" {
		j.Spec.DiskBus = v
	}
	if v := j.Params["nic_model"]; v != "" {
		for i := range j.Spec.NICs {
			j.Spec.NICs[i].Model = v
		}
	}
	// Where it goes: what the request says, else the mapping rules, else
	// the one real destination (mapping.go). Nothing is changed before
	// this point, so a refusal leaves no trace.
	var waveT *Target
	if j.Wave != "" {
		w := m.Waves[j.Wave]
		if w == nil {
			return nil, fmt.Errorf("there is no wave called %q", j.Wave)
		}
		waveT = w.Target
	}
	t, d, err := m.resolveTarget(m.Mappings, j.Target, j.Destination, n.Origin, n.Name, j.Spec.NICs, waveT)
	if err != nil {
		return nil, err
	}
	j.Target, j.Destination = t, d
	if m.Dests[j.Destination] == nil {
		return nil, fmt.Errorf("destination %q is not configured", j.Destination)
	}
	if err := m.gateDestination(j.Destination); err != nil {
		return nil, err
	}
	if err := m.mayUse(j.acct, j, n); err != nil {
		return nil, err
	}
	if err := m.scpJobCheck(j); err != nil {
		return nil, err
	}
	if j.Wave != "" {
		if err := m.joinWave(j, j.Wave); err != nil {
			return nil, err
		}
	}
	j.ID, j.Token, j.State, j.Created = proto.NewToken()[:10], proto.NewToken(), "new", time.Now()
	n.JobID = j.ID
	j.Origin, j.SourceRef = n.Origin.clone(), n.VMRef
	m.track(j)
	j.logStep(trace.Info, "job.create", trace.PhOK, fmt.Sprintf("job created for source %q: %d disk(s), firmware %s", n.Name, len(j.Spec.DiskMB), j.Spec.Firmware),
		trace.F{"source": n.Name, "source_id": n.ID, "destination": j.Destination, "target": j.Target, "path": j.Path, "interval_min": j.IntervalMin, "keep_mac": j.KeepMAC,
			"freeze": j.Freeze, "disks": j.Disks, "spec": j.Spec, "os": mach.OS, "firmware": mach.Firmware})
	if j.Plain {
		var what []string
		for _, c := range j.PlainChanges {
			what = append(what, fmt.Sprintf("%s becomes the plain disk %s (%s)", c.Set, c.Disk, transfer.Human(c.Size)))
		}
		msg := "software RAID is turned into plain disks, as is the default: " + strings.Join(what, "; ")
		if len(j.PlainDropped) > 0 {
			msg += ". Not copied, because nothing else is on them: " + strings.Join(j.PlainDropped, ", ")
		}
		j.logStep(trace.Info, "job.create", "", msg+". The source is only read. To copy the sets as they are, remove this machine and set it up again with that choice", trace.F{"plain_disks": true, "changes": j.PlainChanges, "dropped": j.PlainDropped})
	} else if n.Machine.Plain.HasChanges() && !asIsRaid {
		j.logStep(trace.Info, "job.create", "", "as chosen, this machine's software RAID is copied as it is and stays software RAID on the new VM", trace.F{"raid_as_is": true})
	} else if p := n.Machine.Plain; p != nil && len(p.Kept) > 0 && !j.RaidAsIs {
		// Nothing to choose, and the reason was only in the machine's
		// details (seen on the lab, a system on RAID 1, 2026-12-06).
		var why []string
		for _, k := range p.Kept {
			why = append(why, k.Set+": "+k.Why)
		}
		j.logStep(trace.Info, "job.create", "", "this machine's software RAID is copied as it is and stays software RAID on the new VM; none of its sets can be turned into a plain disk. "+strings.Join(why, "; "), trace.F{"raid_kept": p.Kept})
	}
	if lim := m.ideDisks(j); lim > 0 && len(j.Spec.DiskMB) > lim {
		// Sure at set-up that the new VM ends on IDE disks: refused, with
		// the ways out, before anything is made. (When the adaptation finds
		// no driver at the cutover, that is said there.)
		switch {
		case j.Spec.DiskBus == "ide":
			// Before, only the destination refused it, when the new VM
			// was about to be made (the lab, 2026-12-06).
			return nil, fmt.Errorf("this machine has %d disks and its new VM is asked for with IDE disks (disk_bus=ide): there its system sees only %d of them (IDE has four places and the CD drive takes one). Leave disk_bus out, or leave disks out of the migration", len(j.Spec.DiskMB), lim)
		case j.Params["virtio"] == "off":
			return nil, fmt.Errorf("this machine has %d disks and its new VM is to stay on IDE disks (virtio=off): there its system sees only %d of them (IDE has four places and the CD drive takes one). Leave virtio=off out, or leave disks out of the migration", len(j.Spec.DiskMB), lim)
		case j.Params["adapt"] == "off" && !sourceOnVirtio(n):
			return nil, fmt.Errorf("this machine has %d disks and the copied system is to be left as it is: its new VM then runs on IDE disks (no VirtIO driver is added), where the system sees only %d of them (IDE has four places and the CD drive takes one). Set the migration up to adapt the system (the default: it gets the VirtIO driver and sees every disk), or leave disks out of the migration", len(j.Spec.DiskMB), lim)
		}
	}
	if j.Params["adapt"] == "off" {
		msg := "as chosen, the copied system is left as it is on the destination: " + asIsWhat
		if asIsRaid {
			msg += ". Its software RAID is therefore copied as it is too (a system that is not changed cannot be told that a set became a plain disk)"
		}
		j.logStep(trace.Info, "job.create", "", msg, trace.F{"adapt": "off", "raid_as_is": j.RaidAsIs})
	}
	if e := m.migratedBefore(j, n); e != nil {
		// Not refused (a second migration of one machine is a person's
		// choice: a test run before the real one, a repeat), but said:
		// seen on the lab, 2026-12-05, a machine already cut over was
		// added again without a word.
		j.logStep(trace.Warn, "job.create", "", fmt.Sprintf("this source was migrated before: %s was cut over%s and its new VM %s may still exist and run. This migration makes another new VM; two copies of one machine on the network disturb each other",
			e.Name, " on "+doneAt(e).UTC().Format("2006-01-02 15:04")+" UTC", vmLabel(e)), trace.F{"earlier_job": e.ID})
	}
	if _, text := leftAloneLine(j, n); j.KeepMAC && j.StartDest && !j.ShutdownSrc && (j.SourceAfter == "" || j.SourceAfter == "keep") && strings.HasSuffix(text, sameMAC) {
		// Said when the choice is made, not only at the cutover.
		j.logStep(trace.Warn, "job.create", "", "as chosen, the new VM gets the source's MAC addresses and is started at the cutover while the source stays on the network: two machines with one MAC address on one network disturb each other, and a DHCP server gives both the same address. Choose to shut the source down or to take it off the network at the cutover, or do it by hand at that moment", nil)
	}
	pf := Preflight(&mach)
	for _, w := range pf {
		j.addLog("preflight: " + w)
	}
	// A set of disks only partly in the migration is a warning in the
	// trail, not one of the notes (lab, release 76: it stood inside an
	// info line "preflight: 5 note(s)").
	for _, w := range leftOut(&mach) {
		m.jt(j).Event(trace.Warn, "preflight", "preflight: "+w, trace.F{"left_out": true})
	}
	m.jt(j).Done("preflight", fmt.Sprintf("preflight: %d note(s)", len(pf)), trace.F{"notes": pf})
	if platform.IsUntested(mach.Platform) {
		m.jt(j).Event(trace.Info, "platform", platform.UntestedNote, trace.F{"platform": mach.Platform, "support": platform.Untested})
	}
	m.Jobs[j.ID] = j
	m.save()
	m.autoStartTick() // "Save and start": the new VM is created now
	return j, nil
}

// Preflight lists what could make this migration fail, before anything is
// created. The checks come from problems met in real migrations.
// onSangfor says whether a source already runs on Sangfor's platform: a VM
// read through SCP, or a machine with an agent whose disks are Sangfor's.
// Such a machine has no other platform's tools to take out.
func onSangfor(mach *inventory.Machine) bool {
	if mach == nil {
		return false
	}
	if mach.Platform == "scp" {
		return true
	}
	for _, d := range mach.Disks {
		if strings.Contains(strings.ToUpper(d.Model), "SANGFOR") {
			return true
		}
	}
	return false
}

// planDiskNames: the disks of a reader's plan, for a message.
func planDiskNames(p *inventory.PlainPlan) string {
	if p == nil {
		return "none"
	}
	n := make([]string, len(p.Disks))
	for i, d := range p.Disks {
		n[i] = d.Name
	}
	return strings.Join(n, ", ")
}

// jobMachine: the source's machine as this migration reads it: with its
// software RAID turned into plain disks when the job does so (and the
// source still offers that), else as it is. Never nil for a non-nil mc.
func jobMachine(j *Job, mc *inventory.Machine) *inventory.Machine {
	if mc == nil || j == nil || !j.Plain {
		return mc
	}
	if pm, _, err := jobPlain(j, mc); err == nil {
		return pm
	}
	return mc
}

// jobPlain: the machine as a migration that turns its software RAID into
// plain disks reads it now: its sets followed by their own ids (the system
// may have numbered them anew since the migration was set up), then the
// plan's disks of this migration. moved: one line per set that the system
// calls otherwise now. mc is not changed.
func jobPlain(j *Job, mc *inventory.Machine) (*inventory.Machine, []string, error) {
	c := *mc
	c.Plain = mc.Plain.Clone()
	moved, err := c.Plain.FollowIDs(j.PlainIDs)
	if err != nil {
		return nil, nil, err
	}
	pm, err := c.AsPlain(j.Disks)
	return pm, moved, err
}

// leftOut: a set of disks (md RAID, a Windows volume on several disks) of
// which only some are copied: the new VM comes up without it. mach holds
// the disks of this migration only; the sets name all of theirs.
func leftOut(mach *inventory.Machine) []string {
	have := map[string]bool{}
	for _, d := range mach.Disks {
		have[d.Name] = true
	}
	return inventory.LeftOut(mach.Sets, have)
}

func Preflight(mach *inventory.Machine) []string {
	var w []string
	// Sets of disks only partly in the migration first.
	w = append(w, leftOut(mach)...)
	// Encrypted volumes first: they decide whether the new VM starts at all.
	for _, d := range mach.Disks {
		for _, e := range strings.Split(d.Encrypted, "; ") {
			if e == "" {
				continue
			}
			switch {
			case strings.HasPrefix(e, "BitLocker") && mach.Platform == "windows":
				w = append(w, fmt.Sprintf("disk %s holds a BitLocker volume (%s). What a copy made by the agent inside Windows looks like on HCI has not been established (Windows hands the agent the volume decrypted): turn BitLocker off first (manage-bde -off, wait until fully decrypted), migrate, and turn it on again on HCI. Keep the recovery key at hand", d.Name, e))
			case strings.HasPrefix(e, "BitLocker"):
				w = append(w, fmt.Sprintf("disk %s holds a BitLocker volume (%s): it is copied as it is, still encrypted. If it is the Windows system volume, nothing can be adapted at the cutover (no VirtIO driver, no HCI tools, the disk stays on IDE) and Windows asks for the recovery key on HCI. Turn BitLocker off on the source first (manage-bde -off, wait until fully decrypted) and turn it on again on HCI. Keep the recovery key at hand", d.Name, e))
			default:
				w = append(w, fmt.Sprintf("disk %s holds an encrypted volume (%s): it is copied as it is. If the system's root is inside it, nothing in it can be adapted at the cutover: make its ramdisk generic before the migration (dracut: hostonly=\"no\"; Debian/Ubuntu: MODULES=most) so that it finds its disk on HCI, and install the HCI tools by hand afterwards", d.Name, e))
			}
		}
	}
	boot := false
	for _, d := range mach.Disks {
		if d.Boot {
			boot = true
			if !d.Bootable && !platform.IsAgentless(mach.Platform) {
				w = append(w, fmt.Sprintf("disk %s was chosen as boot disk but no boot signature was found on it; check that the right disk is first", d.Name))
			}
		}
		if d.Size == 0 {
			w = append(w, fmt.Sprintf("disk %s reports size 0", d.Name))
		}
	}
	if !boot {
		w = append(w, "no boot disk identified")
	}
	if len(mach.NICs) == 0 && mach.Platform != "image" { // a disk image file has no cards: nothing to say
		w = append(w, "no network interfaces reported by the source")
	}
	if mach.Firmware == "uefi" {
		w = append(w, "source boots with UEFI: the destination VM is created with UEFI firmware (Secure Boot must be off on the VM)")
		if mach.CPUs == 1 {
			w = append(w, fmt.Sprintf("one CPU with UEFI: the new VM has %d cores while it copies (with one, the boot image does not start on Sangfor HCI) and gets its one core at the cutover", dest.MinCopyCoresUEFI))
		}
	}
	// A VM that already runs on Sangfor's platform (an SCP source, or a
	// machine with an agent whose disks are Sangfor's: seen on the lab, a
	// Windows 7 VM on HCI was told about VMware Tools) has no other
	// platform's tools to take out.
	if strings.Contains(strings.ToLower(mach.OS), "windows") && !onSangfor(mach) {
		w = append(w, "Windows: after the first start on HCI, uninstall the old platform's tools if it has any (for example VMware Tools). The Sangfor tools (vmTools) install themselves at the first start; the machine's page says whether HCI sees them")
	}
	w = append(w, mach.Notes...)
	if mach.BootImage || mach.Platform == "image" {
		// Not "no problems found" for disks whose system nobody has
		// looked at yet (the lab, 2026-12-05: said of a CentOS 3 that
		// gets no tools and stays on an IDE disk).
		// The boot image may already have read the system's name off the
		// disks (the lab, release 71: "CentOS release 5.4" was known while
		// this line said it was not).
		what := "the system on these disks is not running, so which system it is is not known yet"
		// (Kernel is empty exactly when the name is the disks' system's:
		// otherwise OS and Kernel are the boot image's own.)
		if mach.BootImage && strings.TrimSpace(mach.OS) != "" && mach.Kernel == "" && mach.Platform != "image" {
			what = "the system on these disks (" + strings.TrimSpace(mach.OS) + ") is not running, so it has not been looked at closely yet"
		}
		w = append(w, what+". What the adaptation changes at the cutover, and what it leaves to a person on an old system (the platform's tools, a VirtIO disk), is written in the record then; the guide's sections on old Linux and old Windows say what to expect")
	}
	if len(w) == 0 {
		w = append(w, "no problems found")
	}
	return w
}

// Action runs an operator command on a job.
func (m *Manager) Action(id, action string, arg string) error {
	m.mu.Lock()
	defer func() {
		m.applyJobNotes()
		m.mu.Unlock()
	}()
	j := m.Jobs[id]
	if j == nil {
		return errNoSuchJob
	}
	if j.busy != "" {
		return fmt.Errorf("the job is busy (%s); try again in a moment", j.busy)
	}
	retryWasPending := j.RetryAt != nil
	// An order about the copy itself ends a pending automatic retry;
	// choosing a time for the cutover, the disk type or what is done to the
	// source does not.
	if action != "cutover-at" && action != "virtio" && action != "settings" && action != "change-record" && action != "source-after" && action != "handover" && action != "start-anyway" && action != "set-wave" && action != "accept-unreadable" && action != "rename" && action != "test-start" && action != "test-end" {
		m.cancelRetry(j, action)
	}
	switch action {
	case "sync", "cutover", "provision", "resume", "start":
		if j.Paused {
			j.Paused = false
			j.logStep(trace.Info, "job.option", trace.PhOK, "resumed", nil)
		}
	}
	switch action {
	case "stop":
		if err := m.stopPass(j, retryWasPending); err != nil {
			return err
		}
	case "stop-retry":
	case "handover":
		// Hand over to SCP again (scpjob.go): safe to repeat.
		return m.handOverAgain(j)
	case "start-anyway":
		return m.startAnyway(j)
	case "set-wave":
		if err := m.joinWave(j, arg); err != nil {
			return err
		}
	case "pause":
		// Stops a copy waiting for its turn and keeps anything from
		// starting by itself; a copy under way is stopped too.
		if j.State == "syncing" {
			if err := m.stopPass(j, retryWasPending); err != nil {
				return err
			}
		}
		if j.State == "cutover" || j.State == "done" {
			return errors.New("the cutover has started or is over")
		}
		if j.QueuedAt != nil {
			j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = nil, "", "", 0, 0, ""
		}
		if !j.Paused {
			j.Paused = true
			j.logStep(trace.Info, "job.option", trace.PhOK, "paused: nothing starts by itself until it is resumed", nil)
		}
	case "resume":
	case "start":
		// Start copying: a machine whose VM hcimig creates gets it created
		// first, in its line (as Save and start does); otherwise a copy.
		if j.State == "new" || j.State == "failed" && j.VM == nil && j.Receiver == "" {
			// No new VM yet (or its creation failed): it is created first.
			if d := m.Dests[j.Destination]; d != nil && d.Driver != "manual" {
				if j.State == "failed" {
					j.State = "new" // created again, in its line
				}
				j.AutoStart = true
				m.autoStartTick()
				break
			}
			return errors.New("create the new VM first (this destination is made by hand)")
		}
		return m.startPass(j, false)
	case "takeover":
		return m.takeOver(j, arg)
	case "remove-half-made":
		return m.removeHalfMade(j, arg)
	case "provision":
		if j.autoRunning {
			return errors.New("the new VM is being created already (Save and start)")
		}
		// A second VM is not made next to one the last try may have left.
		if j.HalfMadeVM != "" && j.VM == nil {
			return fmt.Errorf("the last try may have left a half-made VM (id %s, named %q) on %s: delete it first (Delete the half-made VM on the machine's page; action remove-half-made), then create the VM again",
				j.HalfMadeVM, specName(j), platformWord(m.driverName(j)))
		}
		if err := m.provision(j); err != nil {
			var room errNoRoom
			if !errors.As(err, &room) {
				m.provisionFailed(j, err)
				m.save()
			}
			return err
		}
	case "reimage":
		return m.reimage(j, "asked for in the console")
	case "test-start":
		return m.testStart(j)
	case "test-end":
		return m.testEnd(j)
	case "claim-keep", "claim-recreate":
		// Two machines claimed to be the new VM (nodeidentity.go).
		return m.resolveClaim(j, action == "claim-recreate")
	case "bind":
		n := m.Nodes[arg]
		if n == nil || n.Kind != "receiver" {
			return errors.New("no such receiver")
		}
		if m.hciSourceRefuses(n) {
			return errors.New("that VM is a source VM started from hcimig's boot image: it is never used as a new VM")
		}
		if n.TestOf != "" || m.testOf(n) != nil {
			return errors.New("that VM is the test copy of a new VM: it is never used as a new VM. End the test to remove it")
		}
		// Binding it here would point another machine's copies at it.
		if o := m.receiverOwner(n); o != nil && o != j {
			return fmt.Errorf("that new VM belongs to %s: release it there first", o.Name)
		}
		if !fits(j.Spec, n) {
			return errors.New("that VM's disks are too small or too few for this source")
		}
		m.bind(j, n)
	case "sync":
		return m.startPass(j, false)
	case "verify":
		// The copy that compares everything: both sides read in full.
		if j.State == "cutover" || j.State == "done" {
			return errors.New("the cutover has started or is over")
		}
		j.RehashAsked = !j.RehashNext || j.RehashAsked
		j.RehashNext = true
		j.logStep(trace.Info, "copy.verify", trace.PhStart, "a person asked for a copy that re-reads the new VM's disks and compares every block with the source", nil)
		return m.startPass(j, false)
	case "cutover":
		if err := cutoverCanStart(j); err != nil {
			return err
		}
		if j.CutoverPlan != nil {
			j.CutoverPlan, j.PlanWait = nil, ""
			j.logStep(trace.Info, "cutover.plan", trace.PhSkip, "cut over now by a person: the planned time is dropped", nil)
		}
		return m.startCutover(j)
	case "cutover-at":
		// A time for the cutover, or "off" to drop it. The time is RFC 3339.
		if arg == "" || arg == "off" {
			if j.CutoverPlan != nil {
				j.CutoverPlan, j.PlanWait = nil, ""
				j.logStep(trace.Info, "cutover.plan", trace.PhSkip, "the planned cutover was cancelled", nil)
			}
			if j.PlanMissed != nil {
				// A person saw that it did not start and plans nothing
				// new: the note leaves Today and the lists.
				j.logStep(trace.Info, "cutover.plan", trace.PhSkip, fmt.Sprintf("the note that the cutover planned for %s did not start was cleared by a person", j.PlanMissed.At.Format("2006-01-02 15:04 MST")), nil)
				j.PlanMissed = nil
			}
			break
		}
		at, err := time.Parse(time.RFC3339, arg)
		if err != nil {
			return errors.New("give the time as 2006-01-02T15:04:05+07:00")
		}
		if j.State == "done" || j.State == "cutover" {
			return errors.New("the cutover has started or is over")
		}
		if !at.After(time.Now()) {
			return errors.New("that time is in the past")
		}
		if at.After(time.Now().Add(60 * 24 * time.Hour)) {
			return errors.New("that time is more than 60 days away")
		}
		j.CutoverPlan, j.PlanWait, j.PlanMissed = &at, "", nil
		j.logStep(trace.Info, "cutover.plan", trace.PhOK, fmt.Sprintf("cutover planned for %s: it starts by itself then, if the machine is copied and its source is online. If it cannot start within %s of that time, it is not started",
			at.Format("2006-01-02 15:04 MST"), cutoverPlanGrace), trace.F{"at": at})
	case "interval":
		var mins int
		fmt.Sscanf(arg, "%d", &mins)
		j.setGave("interval", false) // a person's choice for this machine
		j.IntervalMin = mins
		if mins > 0 {
			j.NextSync = time.Now().Add(time.Duration(mins) * time.Minute)
		}
	case "source-after":
		// What is done to the source at cutover; a person's choice, never
		// a default. "" takes the choice back.
		if j.State == "cutover" || j.State == "done" {
			return errors.New("the cutover has started or is over: what happens to the source can no longer be changed here")
		}
		if arg == "disconnect" {
			if why := cannotDisconnect(m.Nodes[j.SourceNode]); why != "" {
				return errors.New(why)
			}
		}
		if err := j.setAfter(arg); err != nil {
			return err
		}
		j.setGave("source_after", false) // a person's choice for this machine
		if w := m.Waves[j.Wave]; arg == "" && w != nil {
			// The choice taken back in a wave: the wave's holds again.
			m.waveGiveAfter(j, w)
			break
		}
		j.logStep(trace.Info, "job.option", trace.PhOK, "the source at cutover: "+map[string]string{"": "nothing chosen (nothing is done to it)", "keep": "left running, on the network (chosen)", "disconnect": "its network cards are disabled, it keeps running (chosen)", "shutdown": "shut down (chosen)"}[arg], trace.F{"source_after": arg})
	case "settings":
		// What hcimig does for this machine from the next copy on
		// (jobsettings.go).
		return m.setSettings(j, arg)
	case "rename":
		// The new VM's name, until the VM is made (field report
		// 2026-12-04: a name the platform refused could not be changed;
		// the machine had to be removed and set up again).
		name := strings.TrimSpace(arg)
		switch {
		case name == "":
			return errors.New("give the new VM's name")
		case len([]rune(name)) > 80:
			return errors.New("the name is longer than 80 characters")
		case strings.ContainsAny(name, "/\\\x00\n\r\t"):
			return errors.New("the name cannot contain / \\ or control characters")
		case j.VM != nil:
			return fmt.Errorf("the new VM exists already as %s: rename it on the platform", orText(j.VM.Name, j.Name))
		case j.State == "cutover" || j.State == "done":
			return errors.New("the cutover has started or is over")
		}
		if name == j.Name {
			return nil
		}
		old := j.Name
		j.Name = name
		if j.Spec != nil {
			j.Spec.Name = name
		}
		j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("the new VM will be called %s (was %s)", name, old), trace.F{"name": name, "was": old})
	case "virtio":
		// Per machine: "off" keeps the new VM on an IDE disk after the
		// cutover whatever the adaptation finds; "on" is the normal rule.
		if j.State == "cutover" || j.State == "done" {
			return errors.New("the cutover has started or is over: change the disk type of the VM in HCI")
		}
		switch arg {
		case "off":
			if err := m.ideKeepRefused(j); err != nil {
				return err
			}
			if j.Params == nil {
				j.Params = map[string]string{}
			}
			j.Params["virtio"] = "off"
			j.logStep(trace.Info, "job.option", trace.PhOK, "this machine's new VM stays on an IDE disk after the cutover (chosen)", trace.F{"virtio": "off"})
		case "on":
			delete(j.Params, "virtio")
			j.logStep(trace.Info, "job.option", trace.PhOK, "this machine's new VM starts from a VirtIO disk when its system has the driver", trace.F{"virtio": "on"})
		default:
			return errors.New("virtio: say on or off")
		}
	case "accept-unreadable":
		// The operator's choice to cut over with zeros where the source
		// could not be read ("yes"), or not ("no"). Audited by the route.
		if j.State == "cutover" || j.State == "done" {
			return errors.New("the cutover has started or is over")
		}
		switch arg {
		case "yes":
			if j.Unreadable == nil {
				return errors.New("no copy of this machine found unreadable source ranges")
			}
			now := time.Now().UTC()
			j.Unreadable.Accepted, j.Unreadable.AcceptedAt = true, &now
			j.logStep(trace.Warn, "source.unreadable", trace.PhOK, fmt.Sprintf("the operator chose to cut over although %s of the source could not be read: the new VM has zeros there", unreadableAmount(j.Unreadable.Bytes)), nil)
		case "no":
			if j.Unreadable != nil {
				j.Unreadable.Accepted, j.Unreadable.AcceptedAt = false, nil
			}
		default:
			return errors.New(`arg: "yes" (cut over with zeros where the source could not be read) or "no"`)
		}
		m.save()
		return nil
	case "change-record":
		// Per machine: how far the source's record of what changed is
		// trusted (trust.go); "default" goes back to Settings.
		if j.State == "cutover" || j.State == "done" {
			return errors.New("the cutover has started or is over")
		}
		if err := m.setJobRecordMode(j, arg); err != nil {
			return err
		}
	case "boot":
		if h := j.SourceHold; h != nil {
			// Held because the source was not confirmed off (SourceHold).
			_, state, _, _ := j.offWords()
			if arg == "source-confirmed" {
				j.logf("the new VM is started: the source is %s", state)
			} else {
				j.logStep(trace.Warn, "power.source-off", trace.PhOK, "a person started the new VM although hcimig could not confirm that the source is "+state+": theirs to have checked", nil)
			}
		}
		err := m.bootDestination(j)
		if err == nil && j.SourceHold != nil {
			j.SourceHold = nil
			m.save()
		}
		return err
	case "source-off":
		// Tell the source again, wait for its word, then start the new VM
		// (or hold it again).
		h := j.SourceHold
		if h == nil {
			return errors.New("this machine does not wait for its source to go off")
		}
		src := m.Nodes[j.SourceNode]
		if !h.Again || src == nil || !src.online() {
			return errors.New("the source cannot be told again from here (it is not reporting, or hcimig was removed from it): shut it down or disconnect it by hand, then start the new VM")
		}
		st := m.starterFor(j)
		if st == nil {
			return errors.New("hcimig does not operate this destination: start the VM on the platform")
		}
		j.SourceHold = nil
		j.State, j.Detail = "cutover", "telling the source again, then starting the new VM"
		if err := m.startDestination(j, st, m.sourceOff(j, src)); err != nil {
			j.State = "failed"
			if !errors.Is(err, errSourceHeld) {
				j.Detail = "the new VM could not be started: " + err.Error()
				j.failStep("power.dest-on")
				m.save()
				return errors.New(j.Detail)
			}
			_, state, _, _ := j.offWords()
			j.Detail = "the source is still not confirmed " + state + ": the new VM was not started. Check the source by hand, then start the new VM"
			j.failStep("power.source-off")
			m.save()
			return errors.New(j.Detail)
		}
	case "start-vm":
		// The new VM of a finished migration that is powered off (the job
		// left it off, or someone stopped it): started from the console.
		if j.State != "done" || j.VM == nil {
			return errors.New("the new VM can be started here once the migration is finished")
		}
		st := m.starterFor(j)
		if st == nil {
			return errors.New("hcimig does not operate this destination: start the VM on the platform")
		}
		if err := m.platform(j, "starting the new VM", func() error { return st.Start(j.VM) }); err != nil {
			j.logStep(trace.Warn, "power.dest-on", trace.PhFail, "the new VM could not be started from the console: "+err.Error(), nil)
			return fmt.Errorf("the new VM could not be started: %v", err)
		}
		j.logf("the new VM %q was started from the console", j.VM.Name)
		if j.SCP != nil && j.SCP.ServerID != "" && !j.SCP.Pending {
			m.verifyRunning(j) // SCP says it runs, recorded in job.scp
		}
	case "delete":
		if j.State == "syncing" || j.State == "cutover" {
			return errors.New("a pass is running; wait for it to finish")
		}
		if j.Test != nil {
			return fmt.Errorf("this machine has a test VM (%s): end the test first, so that it does not stay on the platform unnoticed", j.Test.VM.Name)
		}
		switch arg {
		case "":
			if j.VM != nil && j.State != "done" {
				// Said where a person will look for it: the VM stays, and
				// setting the machine up again makes another one.
				m.logf("machine %s was removed from hcimig; its new VM %q (id %s) on destination %s is left as it is: delete it on the platform if it is not wanted", j.Name, j.VM.Name, j.VM.ID, j.Destination)
			}
			if j.VM == nil && j.HalfMadeVM != "" {
				m.logf("machine %s was removed from hcimig; a half-made VM (id %s, named %q) may still be on destination %s: delete it on the platform", j.Name, j.HalfMadeVM, specName(j), j.Destination)
			}
		case "with-vm":
			// The new VM hcimig made for this machine is deleted with it
			// (a person's choice, never the default).
			if _, err := m.removeNewVM(j, false); err != nil {
				return err
			}
		default:
			return errors.New(`delete: no argument, or "with-vm" to delete the new VM hcimig made as well`)
		}
		if j.SrcOffFirst && j.State != "done" {
			// Shut down for a cutover that did not happen (a try of it was
			// still pending): put back as it was before the machine goes.
			if src := m.Nodes[j.SourceNode]; src != nil && src.online() {
				m.enqueue(src, Command{Cmd: "start-source", Job: j.ID, Pass: j.PassNo})
				m.logf("machine %s was removed from hcimig while its source was off for a cutover that did not happen: the source is started again", j.Name)
			} else {
				m.logf("machine %s was removed from hcimig while its source was off for a cutover that did not happen, and its reader is not reporting: THE SOURCE IS STILL OFF, start it on its own platform", j.Name)
			}
		}
		for _, n := range m.Nodes {
			if n.JobID == j.ID {
				n.JobID = ""
			}
		}
		delete(m.Jobs, id)
		m.forgetLog(id)
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	m.save()
	return nil
}

// removeNewVM deletes the new VM hcimig made for a job that is being
// removed, with its disks: the copy so far is lost with it. Never for a
// finished migration (its new VM is the machine in use), never on a
// destination hcimig does not operate, never anything but j.VM. A VM that
// cannot be deleted leaves the job as it is. kept says, for the record,
// where the platform keeps the deleted VM when it has a recycle bin (it
// starts with ". ", or is empty). m.mu held; released during the platform
// call.
func (m *Manager) removeNewVM(j *Job, remake bool) (kept string, err error) {
	if j.State == "done" {
		return "", errors.New("this migration is finished: its new VM is the machine in use now, and hcimig does not delete it. Remove the machine from the list without it")
	}
	if j.VM == nil {
		// Nothing was made, or only a half-made VM a failed creation may
		// have left: that goes with the machine too.
		if j.HalfMadeVM != "" && !remake {
			if err := m.removeHalfMade(j, ""); err != nil {
				return "", fmt.Errorf("%v, so the machine was not removed (remove it without its new VM to leave the half-made VM where it is)", err)
			}
		}
		return "", nil
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return "", fmt.Errorf("the new VM was not deleted (%v): remove the machine without it, and delete the VM on the platform", err)
	}
	rm, ok := drv.(dest.Remover)
	if !ok || drv.Manual() {
		return "", errors.New("hcimig does not operate this destination: remove the machine without its new VM, and delete the VM on the platform")
	}
	m.traceDriver(drv, j)
	vm := j.VM
	if err := m.platform(j, "deleting the new VM", func() error { return rm.Remove(vm) }); err != nil {
		so := "so the machine was not removed"
		if remake {
			so = "so nothing was changed"
		}
		j.logStep(trace.Warn, "job.remove", trace.PhFail, "the new VM could not be deleted, "+so+": "+err.Error(), trace.F{"vmid": vm.ID})
		m.save()
		return "", fmt.Errorf("the new VM %s could not be deleted, %s: %v", vm.Name, so, err)
	}
	if rn, ok := drv.(dest.RemovalNoter); ok {
		kept = ". " + rn.RemovedNote()
	}
	if remake {
		m.logf("the new VM %q (id %s) of machine %s on destination %s was deleted with its disks, as chosen: it is made again with another target%s", vm.Name, vm.ID, j.Name, j.Destination, kept)
	} else {
		m.logf("machine %s was removed from hcimig with its new VM %q (id %s) on destination %s, deleted with its disks as chosen%s", j.Name, vm.Name, vm.ID, j.Destination, kept)
	}
	// What reported in as that VM is gone with it.
	if rcv := m.Nodes[j.Receiver]; rcv != nil && rcv.Kind == "receiver" {
		delete(m.Nodes, rcv.ID)
	}
	// What the last copy left belongs to the deleted disks.
	j.VM, j.Receiver, j.Made, j.Memo = nil, "", nil, nil
	return kept, nil
}

// provisionError: creating the new VM failed at step. Its text (the API's
// answer) says what was being done once; the job's detail gets the reason.
type provisionError struct {
	step, what, half string
	err              error
}

func (e *provisionError) Error() string {
	s := e.err.Error()
	if e.what != "" {
		s = e.what + ": " + s
	}
	if e.half != "" {
		s += ". " + e.half
	}
	return s
}

func (e *provisionError) Unwrap() error { return e.err }

// provisionFailed leaves a job whose new VM could not be created failed,
// with the reason, the step and a line in its log: the machine list shows
// it as a problem with its cause, whoever asked (a person, Save and start).
// m.mu held.
func (m *Manager) provisionFailed(j *Job, err error) {
	if j.State != "new" && j.State != "failed" {
		return
	}
	step, why := "provision.create", err.Error()
	var pe *provisionError
	if errors.As(err, &pe) {
		step, why = pe.step, pe.err.Error()
		if pe.half != "" {
			why += ". " + pe.half
		}
	}
	j.State, j.Detail = "failed", "the new VM could not be created: "+why
	j.FailedStep = ""
	j.failStep(step)
	j.logStep(trace.Error, step, "", j.Detail, nil)
}

func (m *Manager) provision(j *Job) error {
	if j.State != "new" && j.State != "failed" {
		return fmt.Errorf("job is %s", j.State)
	}
	lt := m.jt(j)
	if err := m.gateDestination(j.Destination); err != nil {
		lt.Failed("provision.check", "the destination's check found a problem", err, trace.F{"destination": j.Destination})
		return &provisionError{step: "provision.check", err: err}
	}
	drv, err := m.driverFor(j)
	if err != nil {
		lt.Failed("provision.check", "cannot use the destination", err, trace.F{"destination": j.Destination})
		return &provisionError{step: "provision.check", err: err}
	}
	m.traceDriver(drv, j)
	sp := lt.Step("provision.check", trace.F{"destination": j.Destination, "driver": m.Dests[j.Destination].Driver})
	if err := sp.End(m.platform(j, "checking the destination", func() error { return drv.Check(j.Spec) })); err != nil {
		return &provisionError{step: "provision.check", what: "destination check failed", err: err}
	}
	if err := m.checkRoom(j, drv); err != nil {
		return err
	}
	defer func() { j.roomTaken = false }()
	sp = lt.Step("provision.create", trace.F{"name": j.Spec.Name, "cpus": j.Spec.CPUs, "memory_mb": j.Spec.MemoryMB, "firmware": j.Spec.Firmware,
		"disk_mb": j.Spec.DiskMB, "disk_bus": j.Spec.DiskBus, "nics": len(j.Spec.NICs)})
	var vm *dest.VM
	// The boot image the driver attaches carries the new VMs' key of this
	// generation: only it admits this VM's receiver (credentials.go).
	j.ImageGen = m.receiverKey().Gen
	if img, err := m.siteImageWith(m.receiverKey().Key); err == nil {
		j.BootImage = img.Name
	}
	err = m.platform(j, "creating the VM", func() (e error) { vm, e = drv.Create(j.Spec); return })
	if vm != nil {
		sp.Set("vmid", vm.ID)
		sp.Set("macs", vm.MACs)
	}
	if err := sp.End(err); err != nil {
		pe := &provisionError{step: "provision.create", what: "creating the VM failed", err: err}
		if vm != nil && vm.ID != "" {
			// The platform may keep what it began: say where to look.
			pe.half = fmt.Sprintf("%s%s (id %s, named %q): delete it before the VM is created again (Delete the half-made VM on the machine's page; action remove-half-made)", platformWord(m.Dests[j.Destination].Driver), halfMark, vm.ID, j.Spec.Name)
			j.HalfMadeVM = vm.ID
		}
		return pe
	}
	j.VM, j.HalfMadeVM = vm, ""
	j.Made = m.madeWith(j)
	// On disk before the next step: after a restart the job must know its
	// VM exists, or it would create a second one.
	m.durable(j)
	if drv.Manual() {
		j.logf("manual destination. %s", dest.Instructions(j.Spec))
		lt.Skipped("provision.power-on", "manual destination: a person creates the VM, attaches the ISO and starts it", nil)
		j.State, j.Detail = "provisioned", "waiting for you to create the VM and boot it from the hcimig ISO"
	} else {
		sp = lt.Step("provision.power-on", trace.F{"vmid": vm.ID})
		if err := sp.End(m.platform(j, "starting the new VM from the hcimig image", func() error { return drv.BootImage(vm, j.Spec) })); err != nil {
			j.State, j.Detail = "failed", "VM created but could not be booted from the hcimig ISO: "+err.Error()
			j.FailedStep = "provision.power-on"
			j.logf("%s", j.Detail)
			m.save()
			return errors.New(j.Detail)
		}
		j.logf("VM %q created on %s and booted from the hcimig ISO", vm.Name, j.Destination)
		if pr, ok := drv.(dest.PlacementReporter); ok {
			var node string
			if m.platform(j, "asking where the new VM runs", func() (e error) { node, e = pr.RunningNode(vm); return }) == nil && node != "" {
				j.logStep(trace.Info, "provision.create", trace.PhOK, fmt.Sprintf("the destination chose the node the new VM runs on (Run Location: Auto): %s", node), trace.F{"node": node, "vmid": vm.ID})
			}
		}
		j.State, j.Detail = "provisioned", "waiting for the new VM to boot and report in"
		now := time.Now()
		j.ProvisionedAt = &now
	}
	m.save()
	// A VM that booted before the job was provisioned may already be waiting.
	for _, n := range m.Nodes {
		if n.Kind == "receiver" && n.JobID == "" && n.online() && j.Receiver == "" {
			m.matchReceiver(n)
		}
	}
	return nil
}

func (m *Manager) startPass(j *Job, final bool) error {
	switch j.State {
	case "ready", "synced", "failed":
	default:
		return fmt.Errorf("job is %s: a pass can start when it is ready, synced or failed", j.State)
	}
	if j.Claimed != nil {
		// Two machines claim to be its new VM (nodeidentity.go): nothing is
		// copied to either until a person chooses.
		return errors.New(claimedText)
	}
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	if rcv == nil {
		return errors.New("no destination VM is bound to this job yet")
	}
	if !rcv.online() {
		return errors.New("the destination VM is not reporting in; is it still booted from the hcimig ISO?")
	}
	if src == nil || !src.online() {
		return errors.New("the source agent is not reporting in; start it again on the source")
	}
	// The collector the source reads through may be being updated
	// (collectorgate.go). A cutover goes first, or waits for it to be back.
	if why := m.collectorGate(j, src, final || j.cutoverNow); why != "" {
		if final || j.cutoverNow {
			return errCollectorGate(why)
		}
		if j.Detail != why {
			j.Detail = why
			m.save()
		}
		return nil
	}
	// An agent that is updating itself is waited for (at most 10 minutes);
	// a cutover does not wait.
	if why := m.agentUpdateGate(src); why != "" && !final && !j.cutoverNow {
		if j.Detail != why {
			j.Detail = why
			m.save()
		}
		return nil
	}
	if final {
		// The platform's tools image goes into the new VM for the final
		// pass's adaptation: only here, once nothing refuses the pass any
		// more, so that a refused cutover has not touched the VM.
		m.loadTools(j)
	}
	if m.agentOlder(src) {
		j.logStep(trace.Warn, "pass.agent-older", trace.PhOK, agentOlderText(src, m.cfg.Version), trace.F{"agent": src.Version, "manager": m.cfg.Version})
	}
	// Copies from one platform host take turns. A cutover never waits: not
	// its final copy, and not the copy before it that a person asked for.
	if !final && !j.ThenCutover && !j.skipTurn && m.queueIfBusy(j, src) {
		return nil
	}
	j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = nil, "", "", 0, 0, ""
	j.paceDisk, j.paceLastB, j.paceLastMS = -1, 0, 0 // the pass counts its reads from nothing
	j.paceLastScan, j.paceLastWait, j.paceLastSend = 0, 0, 0
	j.PassNo++
	j.FailedStep = ""
	m.serve(j, rcv) // idempotent: makes sure the receiver expects this job
	c := Command{Cmd: "sync", Job: j.ID, Token: j.Token, Final: final, Compress: !j.NoCompress, LimitMbps: m.limitFor(j),
		Disks: j.Disks, PlainDisks: j.Plain, PlainIDs: j.PlainIDs, Options: map[string]string{}, Pass: j.PassNo, Last: j.Memo, NoAlloc: j.NoAlloc,
	}
	if src.Machine != nil && src.Machine.Platform == "nutanix" {
		c.ProtectionDomain = nutanixPDMode(j)
	}
	m.ownCommand(&c, j)
	c.ShutdownFirst = final && shutdownFirst(j, src)
	if j.NoMemo {
		c.Last, c.NoRecord = nil, true
	}
	// How far the source's record is trusted (trust.go).
	audit := false
	switch rt := m.recordTrust(j); {
	case rt.Mode == RecordOff:
		c.Last, c.NoRecord = nil, true
	case j.AuditNext && !final && c.Last != nil:
		c.Audit, audit = true, true
	case rt.checkedNow() && c.Last != nil:
		c.Sample = recordSample(j, src)
	}
	if j.RehashNext {
		c.Rehash = true
		if c.Last != nil && !c.NoRecord && !final {
			// A verify of a source with a record: every block is compared
			// all the same, and the record is asked so that the result can
			// say which differences it had reported (writes since the last
			// copy) and which it had not, as the compare before a cutover.
			c.Audit, audit = true, true
		} else {
			c.Last, c.Audit, c.NoRecord = nil, false, true
		}
	}
	if j.Path != "relay" {
		for _, ip := range rcv.IPs {
			c.Targets = append(c.Targets, ip+":7443")
		}
	}
	if j.Path != "direct" {
		c.Relay = m.relayFor(src)
	}
	c.Resume = final && j.RetryNo > 0 && j.RetryFinal && j.FinalID != ""
	if final && !c.Resume {
		j.FinalID = proto.NewToken()[:12] // a new final pass: no earlier answer applies
	}
	if final {
		c.FinalID = j.FinalID
		c.AcceptUnreadable = j.Unreadable != nil && j.Unreadable.Accepted
	}
	if final {
		c.Freeze = j.Freeze
		m.adaptOptions(j, src, rcv, c.Options, false)
	}
	j.final, j.Progress, j.RetryAt = final, nil, nil
	j.progAt, j.progGap = time.Time{}, 0
	pf := trace.F{"final": final, "path": j.Path, "targets": c.Targets, "relay": c.Relay, "compress": c.Compress, "limit_mbps": c.LimitMbps,
		"disks": c.Disks, "source": src.Name, "receiver": rcv.Name, "receiver_ips": rcv.IPs}
	j.srcShutUntil = time.Time{}
	if final {
		j.State, j.Detail = "cutover", "final pass running"
		pf["freeze"] = j.Freeze
		if c.ShutdownFirst {
			// The guest takes its time to shut down: not a dead copy
			// (passwatch.go) while that may still be going on.
			j.srcShutUntil = time.Now().Add(srcShutAllow)
			j.Detail = "shutting the source down, then the final pass"
			pf["shutdown_first"] = true
			j.logStep(trace.Info, "pass.start", trace.PhOK, "CUTOVER started: the source is shut down first (as chosen), then the final pass reads its disks", pf)
		} else {
			j.logStep(trace.Info, "pass.start", trace.PhOK, fmt.Sprintf("CUTOVER started: final pass (quiesce source: %v)", j.Freeze), pf)
		}
	} else {
		j.State, j.Detail = "syncing", ""
		m.jt(j).Done("pass.start", fmt.Sprintf("pass %d started", j.PassNo), pf)
	}
	m.runIdxAdd(j, src)
	// A copy without a record (or a rehash) compares everything too: it
	// counts as the compare before a cutover (lastCompare also checks that
	// nothing was skipped). audit: it also counts what the record missed.
	_ = audit
	j.Passes = append(j.Passes, Pass{Start: time.Now(), Final: final, Rehash: c.Rehash, Audit: c.Audit})
	if len(j.Passes) > 50 {
		j.Passes = j.Passes[len(j.Passes)-50:]
	}
	m.enqueue(src, c)
	m.save()
	return nil
}

// syncWait is how long a job waits after a good pass before its next
// scheduled one: its interval, but never less than the pass itself took.
// A source that is read in full each pass (no changed-block record, e.g.
// Nutanix through the image service) keeps the platform's storage busy for
// the whole pass; this keeps it busy at most half of the time, whatever
// interval was set, and is said in the trail when it stretches the wait.
func (m *Manager) syncWait(j *Job, p *Pass) time.Duration {
	w := time.Duration(j.IntervalMin) * time.Minute
	took := time.Duration(p.Seconds * float64(time.Second)).Round(time.Minute)
	if took > w {
		m.jt(j).Event(trace.Info, "schedule", fmt.Sprintf("next scheduled copy in %s instead of %d min: the last one took that long, and the source's storage is given as much rest as the copy took", took, j.IntervalMin),
			trace.F{"interval_min": j.IntervalMin, "wait_s": int64(took.Seconds())})
		return took
	}
	return w
}

func (m *Manager) passDone(j *Job, res *transfer.SendResult, errText string) {
	j.Stopping = nil // a pass that ended by itself before a stop took effect
	if len(j.Passes) == 0 {
		j.Passes = append(j.Passes, Pass{Start: time.Now()})
	}
	p := &j.Passes[len(j.Passes)-1]
	p.Seconds = time.Since(p.Start).Seconds()
	j.Memo = nil
	if res != nil && errText == "" && !j.NoMemo {
		j.Memo = res.Memo
	}
	if !j.NoAlloc && ((res != nil && res.AllocWrong) || transfer.IsAllocWrong(errors.New(errText))) {
		// Caught by the sample the sender reads of "unused" areas. A copy
		// that went on (res) read everything and is complete; one that ended
		// with the error (an older source) is repeated in full by the retry.
		j.NoAlloc = true
		var n int64
		if res != nil {
			for _, d := range res.Disks {
				n += d.AllocWrong
			}
		}
		msg := "the source platform's list of unused disk areas was caught being wrong for this machine: an area it calls unused holds data. "
		if res != nil && errText == "" {
			msg += fmt.Sprintf("This copy then read the whole disk and is complete (%d block(s) the list called unused held data). ", n)
		}
		msg += "From now on every copy of this job reads the disk without asking the platform what is unused or changed (slower, nothing is skipped on its word)"
		j.logStep(trace.Warn, "source.unused-list-wrong", trace.PhOK, msg, trace.F{"blocks_wrong": n})
	}
	if p.Rehash && errText == "" && res != nil {
		j.RehashNext, j.RehashAsked = false, false
	}
	if res != nil {
		var missed, during int64
		for _, d := range res.Disks {
			missed += d.RecordMissed
			during += d.WrittenDuring
		}
		if during > 0 {
			p.WrittenDuring = during
			j.logStep(trace.Info, "source.written-during", trace.PhOK, fmt.Sprintf("%d block(s) were written on the running source while this copy read it (its record names them): they were sent; nothing was missed",
				during), trace.F{"written_during": during})
		}
		if missed > 0 {
			m.recordMissed(j, p, res, p.Audit)
		}
	}
	if p.Audit && errText == "" && res != nil {
		j.AuditNext = false
	}
	if res != nil && res.ReportWrong {
		j.RehashAsked = false // the tool itself needs the next compare
		p.ReportWrong = true
	}
	if res != nil && res.ReportWrong && !j.RehashNext {
		// Such a copy sent some blocks twice (a check block, then again in
		// the full comparison). A receiver before build 2026.12.03 could
		// write two frames of one block out of order and keep the wrong
		// one's hash: the next copy re-reads the new VM's disks.
		j.RehashNext = true
		j.logStep(trace.Info, "copy.verify", trace.PhStart, "the next copy also re-reads the new VM's disks and compares every block with the source", nil)
	}
	if res != nil && res.ReportWrong && !j.NoMemo {
		// Complete (everything was compared), but this source's word on
		// what changed is not taken again for this job.
		j.NoMemo, j.Memo = true, nil
		j.logStep(trace.Warn, "source.report-wrong", trace.PhOK, "the source reported what had changed since the last copy and a check proved the report wrong. This copy compared everything and is complete; "+
			"from now on every copy of this job compares everything (slower, and a cutover takes as long as a copy)", nil)
	}
	if res != nil {
		for _, d := range res.Disks {
			p.Compared += d.Size
			p.Changed += d.SentBytes
			p.Wire += d.WireBytes
			p.ReadErrs += d.ReadErrors
		}
		p.Unchanged = res.SourceUnchanged
		var whole int64
		wholeDisks := 0
		for _, d := range res.Disks {
			if d.Blocks > 0 {
				bs := (d.Size + d.Blocks - 1) / d.Blocks
				p.Written += d.Written * bs
				p.NotRead += d.NotRead * bs
				if d.NotRead > 0 {
					p.Checked += d.Sampled * bs
				} else {
					whole, wholeDisks = whole+d.Size, wholeDisks+1
				}
				p.Unused += d.Unallocated * bs
				p.UnusedRead += d.UnusedRead * bs
				p.FSFree += d.FSFree * bs
				p.FSFiles += d.FSFiles * bs
			}
		}
		if p.NotRead > 0 {
			p.Whole, p.WholeDisks = whole, wholeDisks
		}
		p.Finalize, p.Finalized = res.FinalizeLog, res.FinalizeOK
		p.Virtio = res.FinalizeOK && strings.Contains(res.FinalizeLog, "RESULT virtio=yes")
		p.VirtioNet = res.FinalizeOK && strings.Contains(res.FinalizeLog, "RESULT virtio_net=yes")
		p.Tools = res.FinalizeOK && toolsScheduled(res.FinalizeLog)
		if p.Final && !p.Tools {
			j.ToolsKey = nil // nothing in the new VM will report: the code goes
		}
		p.Network = networkResult(res.FinalizeLog)
	}
	j.Progress = nil
	if p.Rehash && errText == "" && res != nil {
		// The verify's result, once: by the copy that ended well with it
		// (a lost one is retried as a verify again, RehashNext).
		// Which of the repaired differences the source's record had named
		// stands right after their sum (lab, 2026-12-10: after the sentence
		// on unused space it read as if it were about the zeros).
		vf := trace.F{"compared": p.Compared, "repaired": p.Changed, "unused": p.Unused, "unused_read": p.UnusedRead, "unused_on_its_word": p.Unused - p.UnusedRead}
		split := verifySplit(res, vf)
		msg := fmt.Sprintf("compared every block: %s, differences repaired: %s%s", transfer.Human(p.Compared), transfer.Human(p.Changed), split)
		if p.Unused > 0 {
			// Said plainly: what was read, and what rests on the platform's
			// word that it was never written.
			msg = fmt.Sprintf("compared %s with the source, differences repaired: %s%s. Of %s the source platform calls unused, %s were read as a sample and held nothing; %s were taken on its word as zeros",
				transfer.Human(p.Compared-p.Unused+p.UnusedRead), transfer.Human(p.Changed), split, transfer.Human(p.Unused), transfer.Human(p.UnusedRead), transfer.Human(p.Unused-p.UnusedRead))
		}
		if p.FSFree > 0 {
			msg += fmt.Sprintf(". %s of it is free space of the source's file system: compared as zeros, not read", transfer.Human(p.FSFree))
			vf["fs_free"] = p.FSFree
		}
		if p.FSFiles > 0 {
			msg += fmt.Sprintf(". %s of it holds the source's page files, hibernation file and shadow copy storage: compared as zeros, not read", transfer.Human(p.FSFiles))
			vf["fs_files"] = p.FSFiles
		}
		j.logStep(trace.Info, "copy.verify", trace.PhOK, msg, vf)
	}
	pf := trace.F{"final": p.Final, "seconds": int64(p.Seconds), "compared": p.Compared, "changed": p.Changed, "wire": p.Wire, "read_errors": p.ReadErrs}
	if res != nil {
		pf["finalized"] = res.FinalizeOK
		if p.Unchanged {
			pf["source_unchanged"] = true
		}
		if p.NotRead > 0 {
			pf["not_read"], pf["written"] = p.NotRead, p.Written
		}
		if p.FSFree > 0 {
			pf["fs_free"] = p.FSFree
		}
		if p.FSFiles > 0 {
			pf["fs_files"] = p.FSFiles
		}
	}
	if res != nil || errText != "" {
		m.noteUnreadable(j, p, errText)
	}
	if errText != "" {
		p.Error = errText
		j.State, j.Detail = "failed", errText
		j.failStep("pass.done")
		if transfer.IsUnreadable(errors.New(errText)) {
			j.failStep("source.unreadable")
		}
		if strings.Contains(errText, "released by the freeze time limit") {
			j.FailedStep = "source.freeze"
		} else if strings.Contains(errText, "times in a row at the same place") {
			j.FailedStep = "source.read"
		}
		j.addLog(fmt.Sprintf("pass FAILED: %s (blocks already copied are kept; run it again)", errText))
		m.jt(j).Log(trace.Event{Level: trace.Error, Step: "pass.done", Ph: trace.PhFail, Msg: "pass FAILED (blocks already copied are kept; run it again)",
			Err: errText, DurMS: int64(p.Seconds * 1000), F: pf})
		if j.IntervalMin > 0 {
			j.NextSync = time.Now().Add(time.Duration(j.IntervalMin) * time.Minute)
		}
		m.scheduleRetry(j, p.Final, errText)
		if j.ThenCutover && j.RetryAt == nil {
			j.ThenCutover = false
			j.logStep(trace.Warn, "cutover.catch-up", trace.PhFail, "the copy before the cutover failed, so the cutover did not start: the source was not paused and nothing was switched. Choose Cut over again when the cause is removed", nil)
		}
		return
	}
	m.retryDone(j)
	p.OK = true
	if j.RecordWrong != nil {
		// The copy that found the blocks sent them; a later one compares
		// everything. Either way the new VM now holds them.
		j.RecordWrong.Repaired = true
	}
	j.LostPass = 0
	if p.Final && !p.Finalized {
		// The copy itself worked; the guest adaptation did not.
		j.addLog(passLine(p))
		m.jt(j).Log(trace.Event{Level: trace.Error, Step: "pass.done", Ph: trace.PhFail, Msg: "final pass copied everything but adapting the guest failed",
			Err: "finalize failed", DurMS: int64(p.Seconds * 1000), F: pf})
	} else {
		m.jt(j).Log(trace.Event{Level: trace.Info, Step: "pass.done", Ph: trace.PhOK, DurMS: int64(p.Seconds * 1000), F: pf,
			Msg: passLine(p)})
		j.addLog(passLine(p))
	}
	if p.ReadErrs > 0 {
		j.logf("WARNING: %d unreadable ranges on the source were replaced by zeros", p.ReadErrs)
	}
	if !p.Final {
		j.State, j.Detail = "synced", ""
		if j.IntervalMin > 0 {
			j.NextSync = time.Now().Add(m.syncWait(j, p))
		}
		if j.ThenCutover && p.RecordMissed > 0 {
			// The record was caught wrong on the way to the cutover: the
			// final copy would now compare everything, with the source
			// paused. A person decides.
			j.ThenCutover = false
			d := compareTime(j)
			j.logStep(trace.Error, "cutover.compare-first", trace.PhFail, fmt.Sprintf("the cutover was NOT started: the copy before it found blocks the source's record had missed (repaired). The final copy would now compare everything, about %s with the source paused. Choose Cut over again to go ahead that way",
				roundMin(d)), trace.F{"missed": p.RecordMissed})
		}
		if j.ThenCutover {
			// The catch-up of a cutover is over: now the final pass.
			j.ThenCutover = false
			if err := m.startPass(j, true); err != nil {
				j.logStep(trace.Warn, "cutover.catch-up", trace.PhFail, "the copy before the cutover finished, but the final copy could not be started ("+err.Error()+"): the source was not paused and nothing was switched. Choose Cut over again", nil)
			} else {
				j.logStep(trace.Info, "cutover.catch-up", trace.PhOK, "the copy before the cutover is finished; the final copy starts now", nil)
			}
		}
		return
	}
	for _, l := range strings.Split(strings.TrimSpace(p.Finalize), "\n") {
		if l != "" {
			j.addLog(l) // the receiver already sent these lines as events
		}
	}
	if !p.Finalized {
		j.State, j.Detail = "failed", "data is complete but adapting the guest failed; see the log, then run cutover again or boot manually"
		j.failStep("finalize")
		return
	}
	j.IntervalMin = 0
	src := m.Nodes[j.SourceNode]
	j.Guest = guestCleanup(j, src, p.Finalize)
	if j.NotAdapted = notAdapted(p.Finalize); j.NotAdapted == "asked" {
		j.logStep(trace.Info, "finalize.as-is", trace.PhOK, notAdaptedText(j.NotAdapted), trace.F{"why": j.NotAdapted})
		if rcv := m.Nodes[j.Receiver]; sourceOnVirtio(src) && !(rcv != nil && rcv.Hardware != nil && rcv.Hardware.Physical) {
			// Nothing was looked at in the system, but it runs on VirtIO
			// disks where it is: the new VM's disks are VirtIO as well.
			p.Virtio = true
			j.logStep(trace.Info, "finalize.as-is", "", "every disk of the source is a VirtIO disk there, so the system has that driver in what it starts from: the new VM's disks are VirtIO too (a system left as it is would otherwise get IDE disks)", trace.F{"disk_type": "virtio"})
		}
	} else if j.NotAdapted != "" {
		msg := notAdaptedText(j.NotAdapted)
		j.logStep(trace.Warn, "finalize.not-adapted", trace.PhSkip, msg, trace.F{"why": j.NotAdapted})
		j.addLog("NOT ADAPTED: " + msg)
	}
	// The order matters when something goes wrong: the new VM is switched
	// to its own disk first, the source is told to shut down only when
	// that worked, and the new VM is started last. (A destination a person
	// operates, or one that cannot start a VM by itself, keeps the older
	// order: source first.)
	t0 := time.Now()
	st := m.starterFor(j)
	// A job handed to SCP stays in the cutover until the hand-over ended:
	// "done" is said after it (or when it failed, with the handover cause),
	// so waits, waves, reports and lists never count a VM finished that is
	// not yet in its tenant.
	scpRoute := j.Target != nil && j.Target.Pool != "" && st != nil
	if st != nil {
		if err := m.switchDestination(j, false, !j.StartDest && !scpRoute); err != nil {
			j.State, j.Detail = "failed", "guest is ready but the VM could not be switched to disk boot: "+err.Error()+". "+srcUntouched(j, "Nothing was done to the source: it still runs, on the network, with hcimig on it")
			j.addLog(j.Detail)
			j.failStep("boot.switch-to-disk")
			return
		}
	}
	// SCP (scpjob.go): after the switch to its own disk, before the start.
	var scpTook time.Duration
	scpErr := error(nil)
	if scpRoute {
		t1 := time.Now()
		j.Detail = "the new VM is switched to its own disk; handing it over to SCP"
		j.logStep(trace.Info, "cutover.handover", trace.PhOK, j.Detail, nil)
		scpErr = m.routeFor(j).place(j)
		scpTook = time.Since(t1)
		if scpErr != nil && !handOverHarmless(j) {
			m.handOverFailed(j, scpErr)
			j.logStep(trace.Warn, "cutover.time", trace.PhOK, fmt.Sprintf("cutover took %s, of which SCP %s; it stopped at the hand-over to SCP", time.Since(p.Start).Round(time.Second), scpTook.Round(time.Second)),
				trace.F{"total_s": int64(time.Since(p.Start).Seconds()), "scp_s": int64(scpTook.Seconds())})
			p.Cutover = time.Since(p.Start).Seconds()
			return
		}
		if scpErr != nil {
			j.logStep(trace.Warn, "scp.place", trace.PhFail, "the new VM could not be put into its SCP group ("+scpText(scpErr)+"); it stays on its network and is started; choose Hand over again later", nil)
		}
	}
	told := m.sourceOff(j, src)
	if st == nil {
		if err := m.bootDestination(j); err != nil {
			j.State, j.Detail = "failed", "guest is ready but the VM could not be switched to disk boot: "+err.Error()
			j.addLog(j.Detail)
			j.failStep("boot.switch-to-disk")
			return
		}
	} else if j.StartDest {
		if err := m.startDestination(j, st, told); errors.Is(err, errSourceHeld) {
			_, state, _, byHand := j.offWords()
			j.State = "failed"
			j.Detail = "the new VM is ready on its own disk but was not started: the source is not confirmed " + state + ", and the two must not be on the network together. Check the source (" + byHand + " if it is still on), then start the new VM. It starts by itself when the source's platform says the source is " + state
			j.addLog(j.Detail)
			j.failStep("power.source-off")
			return
		} else if err != nil {
			j.State, j.Detail = "failed", "the new VM is switched to its own disk but could not be started: "+err.Error()+". Start it on the platform, or choose the action again"
			if told {
				j.Detail += ". The source was already told to shut down"
			}
			j.addLog(j.Detail)
			j.failStep("power.dest-on")
			return
		}
		if j.Target != nil && j.Target.Pool != "" && scpErr == nil {
			m.verifyRunning(j)
		}
	} else if scpRoute {
		// Not started: the cutover ends here, after the hand-over.
		if drv, err := m.driverFor(j); err == nil {
			m.cutoverDone(j, drv, false)
		} else {
			j.State, j.Detail = "done", "the new VM boots from its own disk"
		}
	}
	if scpErr != nil {
		j.SCP.Pending = false
		j.Detail += "; not yet in its SCP group: " + scpText(scpErr) + " (choose Hand over again)"
	}
	// How long the cutover took, and where: the number to watch. It must
	// not depend on the size of the disks.
	sw, total := time.Since(t0), time.Since(p.Start)
	p.Cutover = total.Seconds()
	swWords := "switching the new VM to its own disk and starting it"
	if !j.StartDest {
		swWords = "switching the new VM to its own disk (not started, as chosen)"
	}
	lvl, msg := trace.Info, fmt.Sprintf("cutover took %s: final pass with adapting the guest %s, %s %s",
		total.Round(time.Second), time.Duration(p.Seconds*float64(time.Second)).Round(time.Second), swWords, sw.Round(time.Second))
	if scpTook > 0 {
		msg += fmt.Sprintf(" (of which SCP %s)", scpTook.Round(time.Second))
	}
	if a := j.CutoverAsked; a != nil && a.Before(p.Start.Add(-5*time.Second)) {
		msg += fmt.Sprintf(" (%s after Cut over was chosen: a copy ran first, %s)", time.Since(*a).Round(time.Second), m.srcMeanwhile(j))
	}
	if total > CutoverTarget {
		lvl = trace.Warn
		msg += fmt.Sprintf(". That is longer than the %s a cutover should take", CutoverTarget)
		if !p.Unchanged && p.NotRead == 0 {
			msg += ": the source could not say what had changed since the last copy, so all of it was read and compared"
		}
	}
	j.logStep(lvl, "cutover.time", trace.PhOK, msg, trace.F{"total_s": int64(total.Seconds()), "pass_s": int64(p.Seconds), "switch_s": int64(sw.Seconds()),
		"source_unchanged": p.Unchanged, "written": p.Written, "not_read": p.NotRead, "scp_s": int64(scpTook.Seconds())})
}

// How long the cutover waits between telling the source to shut down and
// starting the new VM, so the two are not on the network with one address.
//
// A VM read through its platform is switched off by its reader, which says
// when the VM is off: the new VM is started then, or after SourceOffWait
// when no word comes. A machine with the agent asks its own computer to
// shut down in ten seconds and says so (shutdownSource in cmd/hcimig): the
// new VM is started when that time has passed. An agent that answers
// without saying a time is an older build, which took 30 s (Windows) or a
// minute (Linux): AgentHeadStart. The word comes with the agent's report
// that it removed itself, and the removal takes as long as that machine
// needs (33 s on the lab's Windows 7, where the 30 s that used to be the
// limit ran out three seconds before the word came): while the agent has
// not answered, the cutover waits for it, AgentWordWait at most. A machine
// that runs the boot image is not on the network as itself: no wait.
var (
	SourceOffWait  = 90 * time.Second
	AgentHeadStart = map[string]time.Duration{"windows": 30 * time.Second, "linux": 60 * time.Second}
	AgentWordWait  = 5 * time.Minute
	sourceOffPoll  = 500 * time.Millisecond
)

// after is what is done to the source at cutover: "shutdown", "disconnect"
// or "keep". A job from before SourceAfter existed says it by ShutdownSrc.
func (j *Job) after() string {
	switch {
	case j.SourceAfter == "shutdown" || j.SourceAfter == "disconnect" || j.SourceAfter == "keep":
		return j.SourceAfter
	case j.ShutdownSrc:
		return "shutdown"
	}
	return "keep"
}

// setAfter records the choice for the source ("" takes it back) and keeps
// ShutdownSrc in step.
func (j *Job) setAfter(v string) error {
	switch v {
	case "", "keep", "disconnect", "shutdown":
	default:
		return fmt.Errorf("the source at cutover: keep, disconnect or shutdown, not %q", v)
	}
	j.SourceAfter, j.ShutdownSrc = v, v == "shutdown"
	return nil
}

// cannotDisconnect says why hcimig cannot take this source off the network
// at the cutover ("" when it can): the readers of a Nutanix VM and of an
// SCP VM have no call for it. Asked wherever the choice is made (a job, a
// person's change, a bulk action, a batch, a wave's default), because a
// choice that fails at the cutover leaves both machines on the network.
func cannotDisconnect(n *Node) string {
	if n == nil || n.Machine == nil {
		return ""
	}
	switch n.Machine.Platform {
	case "nutanix":
		return "a Nutanix VM cannot be taken off the network by hcimig yet: choose to shut it down, or to leave it and disconnect its cards in Prism"
	case "scp":
		return "a VM read through SCP cannot be taken off the network by hcimig yet: choose to shut it down, or to leave it and disconnect its cards in SCP"
	}
	return ""
}

// offWords are the words for what the cutover does to the source: the
// order given, the state reached, and the capitals when it failed.
func (j *Job) offWords() (order, state, failed, byHand string) {
	if j.after() == "disconnect" {
		return "disconnect its network cards", "off the network", "THE SOURCE COULD NOT BE TAKEN OFF THE NETWORK", "disconnect it by hand"
	}
	return "shut down", "off", "THE SOURCE COULD NOT BE SHUT DOWN", "shut it down by hand"
}

// leftAlone is the record's line for a source nothing is done to.
const leftAlone = "nothing is done to the source (as chosen, or nothing was chosen): it stays as it is, and a source that runs stays on the network. The new VM is not started; do not start it with the same address while the source is still on the network"

// leftAloneBoth: the source keeps running AND the new VM is started. The
// two are then on the network together, with one name and, where the
// address is fixed, one address (a Windows guest gets its fixed address
// back at the first start). The console says so before the cutover; the
// record says it for a cutover asked for through the command line or the
// API, where nobody saw that (the lab, 2026-12-05).
const leftAloneBoth = "nothing is done to the source (as chosen, or nothing was chosen): it stays as it is, and the new VM is started. Unless the source is switched off, both are now on the network with the same name and, where the address is fixed, the same address: take the source off the network or shut it down before the new VM is used"

// leftAloneImage: the same for a machine started from the hcimig image,
// whose own system is not running at all.
const leftAloneImage = "nothing is done to the source (as chosen, or nothing was chosen): it stays as it is, started from the hcimig image, its own system off. Do not start it from its own disk while the new VM is in use with the same address"

// leftAloneFor picks the line for a source.
// leftAloneLine: the record's line and its level for a source nothing is
// done to, by whether the new VM is started beside it.
func leftAloneLine(j *Job, src *Node) (level, text string) {
	level, text = trace.Info, leftAloneFor(src)
	if text == leftAlone && j.StartDest {
		level, text = trace.Warn, leftAloneBoth
	}
	if j.KeepMAC && j.StartDest && text != leftAloneFiles {
		level, text = trace.Warn, text+sameMAC
	}
	return level, text
}

// sameMAC: the new VM was given the source's MAC addresses and is started
// while the source's cards are still on the network. That holds for a
// machine started from the hcimig image too: its own system is off, its
// card is not. Seen on the lab (2026-12-05): the new VM came up in order
// and could not be reached, because the DHCP server gave both the same
// address.
const sameMAC = ". The new VM has the source's MAC addresses (as chosen) and the source's cards are still on the network: two machines with one MAC address on one network disturb each other, and a DHCP server gives both the same address. Shut the source down or unplug it now"

func leftAloneFor(src *Node) string {
	if src != nil && src.Machine != nil && src.Machine.BootImage {
		return leftAloneImage
	}
	if src != nil && src.Machine != nil && src.Machine.Platform == "image" {
		return leftAloneFiles
	}
	return leftAlone
}

// leftAloneFiles: the source is a disk image file. No machine runs it.
const leftAloneFiles = "nothing is done to the source: it is a disk image file, there is no machine to take off the network or shut down"

// srcMeanwhile: what the source does while a whole compare runs, for the
// texts about it. m.mu held.
func (m *Manager) srcMeanwhile(j *Job) string {
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil && src.Machine.BootImage {
		return "the machine stays as it is (off, started from the hcimig image)"
	}
	return "the machine keeps running"
}

// sourceOff tells the source to shut down or to go off the network (after
// removing hcimig from it, when it has an agent), as a person chose for
// the job. It reports whether either was ordered. Nothing chosen, or
// "keep": nothing is done to the source. m.mu held.
func (m *Manager) sourceOff(j *Job, src *Node) (told bool) {
	j.srcOffAt, j.srcOffOK, j.srcOffLate, j.srcOffIn = time.Time{}, false, false, 0
	after := j.after()
	if after == "disconnect" && src != nil && src.Machine != nil && src.Machine.BootImage {
		// The machine runs the hcimig image, not its own system: its own
		// address is not on the network, and there is nothing to disable.
		lvl, text := trace.Info, "the source runs the hcimig image, not its own system: it is not on the network with its address, nothing is disabled. Do not start it from its own disk while the new VM is in use"
		if j.KeepMAC && j.StartDest {
			lvl, text = trace.Warn, text+sameMAC
		}
		j.logStep(lvl, "power.source-off", trace.PhSkip, text, trace.F{"source": src.Name, "how": "keep"})
		if !j.KeepAgent && src.AgentFiles != nil {
			m.startUninstall(src, j, "", false)
		}
		return false
	}
	off := after == "shutdown" || after == "disconnect"
	order, _, _, _ := j.offWords()
	if after == "shutdown" && j.SrcOffFirst && src != nil {
		// Its reader shut it down before the final copy (shutfirst.go):
		// nothing to tell, nothing to wait for.
		j.srcOffAt, j.srcOffOK = time.Now(), true
		j.SrcOffFirst = false // from here on it stays off, as after any cutover with "shut down"
		j.logStep(trace.Info, "power.source-off", trace.PhOK, "the source is off: it was shut down before the final copy, as chosen, so nothing was written on it after what the new VM holds", trace.F{"source": src.Name, "how": after, "before_final": true})
		return false
	}
	if src != nil && !j.KeepAgent && src.AgentFiles != nil {
		// Remove the agent first; it does the rest afterwards.
		then := ""
		if off {
			then = after
		}
		m.startUninstall(src, j, then, false)
		if off {
			j.logStep(trace.Info, "power.source-off", trace.PhStart, "source told to "+order+" once hcimig is removed from it", trace.F{"source": src.Name, "how": after})
			told = true
		} else {
			lvl, text := leftAloneLine(j, src)
			j.logStep(lvl, "power.source-off", trace.PhSkip, text, trace.F{"source": src.Name, "how": "keep"})
		}
	} else if off && src != nil {
		cmd := "shutdown-source"
		if after == "disconnect" {
			cmd = "disconnect-source"
		}
		m.enqueue(src, Command{Cmd: cmd, Job: j.ID, Pass: j.PassNo})
		j.logStep(trace.Info, "power.source-off", trace.PhStart, "source told to "+order, trace.F{"source": src.Name, "how": after})
		told = true
	} else if src != nil {
		lvl, text := leftAloneLine(j, src)
		j.logStep(lvl, "power.source-off", trace.PhSkip, text, trace.F{"source": src.Name, "how": "keep"})
	}
	return told
}

// sourceOffEvent takes the word of the source's reader that its shutdown of
// the source ended (step power.source-off, ok or failed) and reports whether
// e was that word. The cutover waits for it before it starts the new VM. A
// failed shutdown is not a failed job: the copy is complete and the new VM
// is started; the record says the source still runs. m.mu held.
func (m *Manager) sourceOffEvent(j *Job, e *trace.Event) bool {
	if e.Step != "power.source-off" || e.Role != "source" || e.Pass != j.PassNo || (e.Ph != trace.PhOK && e.Ph != trace.PhFail) {
		return false
	}
	in := time.Duration(0)
	switch v := e.F["off_in_s"].(type) { // a number from JSON, or as the reader set it
	case float64:
		in = time.Duration(v * float64(time.Second))
	case int:
		in = time.Duration(v) * time.Second
	}
	m.sourceSaid(j, e.Ph == trace.PhOK, in)
	return true
}

// sourceSaid records the word about the source's shutdown: from its
// reader's step (sourceOffEvent) or from an agent's report that it removed
// itself and asked its computer to shut down. offIn: the source is off in
// that long (an agent's own computer); 0: it is off now, or the agent did
// not say. m.mu held.
func (m *Manager) sourceSaid(j *Job, ok bool, offIn time.Duration) {
	late := j.srcOffLate && j.srcOffAt.IsZero()
	j.srcOffAt, j.srcOffOK, j.srcOffLate, j.srcOffIn = time.Now(), ok, false, 0
	if ok && offIn > 0 && offIn <= 5*time.Minute {
		j.srcOffIn = offIn
	}
	_, state, failed, byHand := j.offWords()
	switch {
	case j.srcOffWaiting:
		// The cutover waits for this word and records it itself.
	case j.SourceHold != nil && j.srcOffOK:
		// The new VM was held back for this word: it is started now.
		// An agent says in how long (ten seconds): the new VM is started
		// when that time has passed.
		if j.srcOffIn > 0 {
			j.logStep(trace.Info, "power.source-off", trace.PhOK, fmt.Sprintf("the source said that it is %s in %s; the new VM that waited for this is started then", state, j.srcOffIn.Round(time.Second)), nil)
		} else {
			j.logStep(trace.Info, "power.source-off", trace.PhOK, "the source is "+state+" now: "+m.offWho(j)+" said so; the new VM that waited for this is started", nil)
		}
		go m.startHeld(j.ID, j.srcOffIn)
	case !j.srcOffOK:
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, failed+" (see the line above): "+byHand+" now, or two machines are on the network with one address", nil)
	case late:
		j.logStep(trace.Info, "power.source-off", trace.PhOK, "the source is "+state+" now: "+m.offWho(j)+" said so after the new VM was started", nil)
	}
}

// offWho names who says that a job's source is off: the agent on it, or the
// platform it is a VM of. m.mu held.
func (m *Manager) offWho(j *Job) string {
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil {
		if p := src.Machine.Platform; p == "linux" || p == "windows" {
			return "the hcimig on it"
		}
	}
	return "its platform"
}

// startHeld starts a new VM that waited for its source to go off
// (Job.SourceHold), once the source's platform said so. Not under m.mu.
func (m *Manager) startHeld(id string, after time.Duration) {
	time.Sleep(after)
	for i := 0; i < 40; i++ {
		err := m.Action(id, "boot", "source-confirmed")
		if err == nil || !strings.Contains(err.Error(), "the job is busy") {
			if err != nil {
				m.logf("job %s: the new VM that waited for its source could not be started: %v", id, err)
			}
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// reportInView is how long new VMs took on this manager from being created
// to reporting in: the middle value of what was measured, and of how many.
// The console says it where it used to say "usually within two minutes".
// m.mu held.
func (m *Manager) reportInView() map[string]interface{} {
	return m.measured(func(j *Job) float64 { return j.ReportInSec })
}

// adaptInView is the same for the adaptation of the copied system at
// cutover (Job.AdaptSec), which cannot be stopped once it runs. m.mu held.
func (m *Manager) adaptInView() map[string]interface{} {
	return m.measured(func(j *Job) float64 { return j.AdaptSec })
}

// measured: how many jobs have the time, its median and its longest.
func (m *Manager) measured(of func(*Job) float64) map[string]interface{} {
	var v []float64
	for _, j := range m.Jobs {
		if s := of(j); s > 0 {
			v = append(v, s)
		}
	}
	if len(v) == 0 {
		return map[string]interface{}{"of": 0}
	}
	sort.Float64s(v)
	return map[string]interface{}{"of": len(v), "typical_seconds": int(v[len(v)/2] + 0.5), "longest_seconds": int(v[len(v)-1] + 0.5)}
}

// starterFor is the job's destination when it can start a VM by itself
// (dest.Starter) and no person operates it; nil otherwise. m.mu held.
func (m *Manager) starterFor(j *Job) dest.Starter {
	drv, err := m.driverFor(j)
	if err != nil || drv.Manual() {
		return nil
	}
	st, _ := drv.(dest.Starter)
	return st
}

// startDestination starts the new VM as the last step of a cutover. When
// the source was told to shut down, the new VM is started when the source
// is off, as far as that can be known (see SourceOffWait). m.mu held;
// released during the wait and the platform call.
func (m *Manager) startDestination(j *Job, st dest.Starter, told bool) error {
	mode, wait := "", time.Duration(0)
	if src := m.Nodes[j.SourceNode]; told && src != nil && src.Machine != nil && !src.Machine.BootImage {
		switch p := src.Machine.Platform; p {
		case "linux", "windows":
			mode, wait = "agent", AgentHeadStart[p]
			most := AgentWordWait
			if most < wait {
				most = wait
			}
			if j.after() == "disconnect" {
				j.logf("the new VM is started when the source has disabled its network cards (it says in how long, once hcimig is removed from it; %s at most): the two must not be on the network together", most.Round(time.Second))
			} else {
				j.logf("the new VM is started when the source has shut itself down (it says in how long, once hcimig is removed from it; %s at most): the two must not be on the network together", most.Round(time.Second))
			}
		case "image":
		default:
			mode, wait = "reader", SourceOffWait
			_, state, _, _ := j.offWords()
			j.logf("the new VM is started when the source's platform says the source is %s (%s at most)", state, wait.Round(time.Second))
		}
	}
	said, saidOK := false, false
	t0 := time.Now()
	j.srcOffWaiting = mode != ""
	err := m.platform(j, "starting the new VM", func() error {
		switch mode {
		case "agent":
			// The agent says in how long its computer shuts down (ten
			// seconds), with its report that it removed itself: waited for
			// while that removal runs. One that answers without a time is
			// an older build, whose delay was wait.
			for {
				m.mu.Lock()
				at, in := j.srcOffAt, j.srcOffIn
				n := m.Nodes[j.SourceNode]
				removing := n != nil && n.Removal != nil && n.Removal.State == "removing"
				m.mu.Unlock()
				until := t0.Add(wait)
				switch {
				case !at.IsZero() && in > 0:
					until = at.Add(in)
				case at.IsZero() && removing && AgentWordWait > wait:
					until = t0.Add(AgentWordWait)
				}
				if !time.Now().Before(until) {
					break
				}
				time.Sleep(sourceOffPoll)
			}
			// Told to disable its cards, and it never said it would: an
			// hcimig on the source from before this choice existed does
			// not know the order, and the source is still on the network.
			// One that said it could not (its cards are still enabled, its
			// shutdown was refused) is on the network as well.
			m.mu.Lock()
			silent := j.after() == "disconnect" && j.srcOffAt.IsZero()
			said, saidOK = !j.srcOffAt.IsZero(), j.srcOffOK
			m.mu.Unlock()
			if silent || said && !saidOK {
				return errSourceHeld
			}
		case "reader":
			for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(sourceOffPoll) {
				m.mu.Lock()
				said, saidOK = !j.srcOffAt.IsZero(), j.srcOffOK
				m.mu.Unlock()
				if said {
					break
				}
			}
			if !said || !saidOK {
				// Not confirmed off: the new VM is not started (below).
				return errSourceHeld
			}
		}
		return st.Start(j.VM)
	})
	j.srcOffWaiting = false
	if errors.Is(err, errSourceHeld) {
		// The word may have come since the wait ended.
		said, saidOK = !j.srcOffAt.IsZero(), j.srcOffOK
		if said && saidOK {
			err = m.platform(j, "starting the new VM", func() error { return st.Start(j.VM) })
		} else {
			_, state, failed, byHand := j.offWords()
			h := &SourceHold{At: time.Now().UTC(), Why: "silent", After: j.after(), Again: mode == "reader"}
			if said {
				h.Why = "failed"
				j.logStep(trace.Warn, "power.source-off", trace.PhFail, failed+" (see the line above). The new VM was NOT started, so that the two are not on the network with one address: "+byHand+", then start the new VM", nil)
			} else if mode == "agent" {
				j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the source did not say that it disabled its network cards (the hcimig on it may be older than this choice). The new VM was NOT started, so that the two are not on the network with one address: check that the source is off the network ("+byHand+" if not), then start the new VM", nil)
			} else {
				j.logStep(trace.Warn, "power.source-off", trace.PhFail, fmt.Sprintf("the source's platform did not say within %s that the source is %s. The new VM was NOT started, so that the two are not on the network with one address: it starts by itself when the word comes; or check the source and start the new VM", wait.Round(time.Second), state), nil)
			}
			j.SourceHold = h
			return errSourceHeld
		}
	}
	if err != nil {
		return err
	}
	if mode == "agent" && said && saidOK {
		_, state, _, _ := j.offWords()
		in := "at once"
		if j.srcOffIn > 0 {
			in = "in " + j.srcOffIn.Round(time.Second).String()
		}
		j.logStep(trace.Info, "power.source-off", trace.PhOK, fmt.Sprintf("the hcimig on the source said, %s after it was told, that the source is %s %s; the new VM was started when that time had passed", j.srcOffAt.Sub(t0).Round(time.Second), state, in), nil)
	}
	if mode == "reader" {
		// Only a source confirmed off gets here (else: SourceHold above).
		_, state, _, _ := j.offWords()
		j.logStep(trace.Info, "power.source-off", trace.PhOK, fmt.Sprintf("the source is %s (its platform said so after %s); the new VM was started then", state, j.srcOffAt.Sub(t0).Round(time.Second)), nil)
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	m.cutoverDone(j, drv, true)
	return nil
}

// recordNICModel keeps on the job what its new VM's network cards became
// at the switch to its own disk, and says it in the record. m.mu held.
func (m *Manager) recordNICModel(j *Job, asked, why string) {
	if asked == "" {
		return
	}
	j.NICAfter, j.NICWhy = asked, why
	if j.VM.NICModel != "" {
		j.NICAfter = j.VM.NICModel
	}
	if j.VM.NICNote != "" {
		j.NICWhy = "platform"
		j.logStep(trace.Warn, "boot.nic-model", "", j.VM.NICNote, trace.F{"nic_model": j.NICAfter, "asked": asked})
		j.addLog("WARNING: " + j.VM.NICNote)
		return
	}
	j.logStep(trace.Info, "boot.nic-model", "", nicModelText(j.NICAfter, why), trace.F{"nic_model": j.NICAfter, "why": why})
}

// nicModelText: the record's sentence for the network cards' model.
func nicModelText(model, why string) string {
	switch why {
	case "driver":
		return "network cards: " + model + " (the migrated system carries the VirtIO network driver)"
	case "job":
		return "network cards: " + model + " (this machine's setting nic_model)"
	}
	return "network cards: " + model + " (the migrated system was not found to carry the VirtIO network driver; e1000 is one every system knows)"
}

// cutoverDone records a finished cutover on a destination hcimig operates.
// m.mu held.
func (m *Manager) cutoverDone(j *Job, drv dest.Driver, started bool) {
	bus, a := "IDE disk", "an"
	if j.Params["virtio"] != "off" && len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].Virtio && !j.VM.IDEKept {
		bus, a = "VirtIO disk", "a"
	}
	j.State, j.Detail = "done", "the new VM boots from its own disk ("+bus+")"
	if j.VM.DiskNote != "" {
		j.Detail += "; " + j.VM.DiskNote
	}
	if j.IDEHidden > 0 {
		j.Detail += fmt.Sprintf("; %d of its %d disks are NOT visible to its system on IDE", j.IDEHidden, len(j.Spec.DiskMB))
	}
	j.logf("CUTOVER complete: VM %q now boots from disk 1 as %s %s (started: %v)", j.VM.Name, a, bus, started)
	m.networkNote(j) // before the tools note: that one is rewritten as answers come
	m.toolsExpect(j, drv)
	// A Hyper-V host agent keeps up to two reference points on the source
	// VM for the next copy; there is none. It is told to give this job's
	// back (the lab, 2026-12-06: two stayed on the VM after a cutover). A
	// host agent that does not know the word ignores it; they then go when
	// the VM is no longer read or hcimig is removed from the host.
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil && src.Machine.Platform == "hyperv" && src.VMRef != "" {
		if c := m.Conns[src.Conn]; c != nil {
			if _, n := m.collectorOf(c); n != nil && n.online() {
				m.enqueue(n, Command{Cmd: "release", Connection: c.Name, VM: src.VMRef, Job: j.ID})
				j.logStep(trace.Info, "source.refpoint-remove", trace.PhOK, "the Hyper-V host is told to remove the change tracking reference points this migration kept on the source VM (at most two): there is no next copy", trace.F{"vm": src.VMRef})
			}
		}
	}
	// A Nutanix reader keeps a snapshot for the next copy; there is none.
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil && src.Machine.Platform == "nutanix" && src.VMRef != "" {
		if c := m.Conns[src.Conn]; c != nil {
			cc := *c
			go m.nutanixRelease(&cc, src.VMRef)
		}
	}
}

// cutoverCanStart refuses a cutover that cannot start now, before anything
// is changed for it: a refused request leaves the job, its planned time and
// the new VM as they were. Seen on the lab (2026-12-07): a cutover asked
// while a copy ran put the tools image into the new VM's CD drive and was
// refused after that; asked during the copy before a cutover, it also took
// that cutover back.
func cutoverCanStart(j *Job) error {
	switch j.State {
	case "ready", "synced", "failed":
		return nil
	}
	if j.ThenCutover {
		return errors.New("the cutover is already on its way: the copy before it is running, and the final copy follows by itself")
	}
	return fmt.Errorf("job is %s: a pass can start when it is ready, synced or failed", j.State)
}

// startCutover starts the cutover of a job: a catch-up copy first when the
// last copy is old (the source keeps running during it), then the final
// pass. m.mu held.
func (m *Manager) startCutover(j *Job) error {
	if err := m.scpCheckBeforeCutover(j); err != nil {
		return fmt.Errorf("SCP would not take the new VM: %v", err)
	}
	now := time.Now()
	j.cutoverNow = true
	defer func() { j.cutoverNow = false }()
	err := m.startCutoverPass(j, now)
	var g errCollectorGate
	if errors.As(err, &g) && j.CutoverPlan == nil {
		// The collector is away for its update: the cutover starts by
		// itself as soon as it is back (cutoverPlanTick).
		j.CutoverPlan = &now
		j.logStep(trace.Warn, "cutover.wait-collector", trace.PhStart, "the cutover waits: "+string(g)+"; it starts by itself as soon as the collector is back", nil)
		m.save()
		return nil
	}
	return err
}

func (m *Manager) startCutoverPass(j *Job, now time.Time) error {
	j.ThenCutover, j.CutoverAsked = false, &now
	j.PlanMissed = nil
	if need, dur := m.compareFirst(j); need {
		// The record is not proven: compare everything first, while the
		// source keeps serving (trust.go).
		j.AuditNext = true
		if err := m.startPass(j, false); err != nil {
			j.AuditNext = false
			return err
		}
		j.ThenCutover = true
		j.logStep(trace.Info, "cutover.compare-first", trace.PhStart, fmt.Sprintf(m.notTrustedWhy(j)+": hcimig compares the whole disk first (about %s), %s. "+
			"The final copy follows by itself and relies on the record only for the minutes since", roundMin(dur), m.srcMeanwhile(j)), trace.F{"expected_s": int64(dur.Seconds())})
		return nil
	}
	if t := m.recordTrust(j); t.Mode == RecordTrusted && !j.NoMemo {
		// Said in the record too, not only in the forecast (the lab,
		// 2026-12-05): why no compare of the whole disks comes first.
		how := "it is proven on real systems"
		if t.From != "default" {
			how = "as chosen"
		}
		j.logStep(trace.Info, "cutover.compare-first", trace.PhSkip, "no compare of the whole disks before this cutover: this source's record of what changed is trusted ("+how+")", trace.F{"record": t.Mech, "proven": t.Proven})
	}
	if age, ok := m.catchUpFirst(j); ok {
		if err := m.startPass(j, false); err != nil {
			return err
		}
		j.ThenCutover = true
		if attemptSince(j) && age <= catchUpAfter {
			j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, "a cutover was tried before and did not happen: it changed the new VM's disks, so the next copy compares everything. "+
				"That copy is made first, while the source keeps running; the final copy follows by itself and has only the last moments to bring over", trace.F{"last_copy_age_s": int64(age.Seconds()), "after_attempt": true})
			return nil
		}
		j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, fmt.Sprintf("the last copy finished %s ago: what the source wrote since then is copied first, while the source keeps running. "+
			"The final copy, for which the source is paused, follows by itself and has only the last moments to bring over", age.Round(time.Second)), trace.F{"last_copy_age_s": int64(age.Seconds())})
		return nil
	}
	return m.startPass(j, true)
}

// cutoverPlanGrace: how long after its planned time a cutover may still
// start by itself. Later than that it is dropped: a cutover that was meant
// for the night must not start the next morning because a copy was late.
const cutoverPlanGrace = time.Hour

// cutoverPlanTick starts the cutovers whose planned time has come. A job
// that is still copying, or whose source is offline, is waited for until
// the grace time is over. m.mu held.
func (m *Manager) cutoverPlanTick() {
	now := time.Now()
	for _, j := range m.Jobs {
		at := j.CutoverPlan
		if at == nil || now.Before(*at) || j.busy != "" || j.Paused || j.Claimed != nil {
			continue
		}
		if j.State == "done" || j.State == "cutover" || j.ThenCutover {
			j.CutoverPlan, j.PlanWait = nil, ""
			continue
		}
		why := ""
		switch {
		case j.State == "syncing":
			why = "a copy is still running"
		case j.State != "synced":
			why = "the machine is not copied and ready (" + j.State + ")"
		default:
			if src := m.Nodes[j.SourceNode]; src == nil || !src.online() {
				why = "the source is offline"
			}
		}
		if why == "" {
			j.logStep(trace.Info, "cutover.plan", trace.PhStart, fmt.Sprintf("the cutover planned for %s starts now", at.Format("2006-01-02 15:04 MST")), trace.F{"at": *at})
			if err := m.startCutover(j); err != nil {
				why = err.Error()
			} else {
				j.CutoverPlan, j.PlanWait = nil, ""
				m.save()
				continue
			}
		}
		if now.After(at.Add(cutoverPlanGrace)) || m.waveWindowOver(j, now) {
			if m.waveWindowOver(j, now) {
				why += "; the cutover window of wave " + j.Wave + " is over"
			}
			j.CutoverPlan, j.PlanWait = nil, ""
			j.PlanMissed = &PlanMiss{At: *at, Why: why, When: now.UTC()}
			j.logStep(trace.Warn, "cutover.plan", trace.PhFail, fmt.Sprintf("the cutover planned for %s was NOT started: %s later %s. Nothing was changed. Plan it again, or cut over by hand",
				at.Format("2006-01-02 15:04 MST"), cutoverPlanGrace, why), trace.F{"at": *at, "why": why})
			m.save()
			continue
		}
		if why != j.PlanWait {
			j.PlanWait = why
			j.logStep(trace.Warn, "cutover.plan", trace.PhSkip, fmt.Sprintf("the planned cutover waits: %s. It starts by itself as soon as that has passed, until %s",
				why, at.Add(cutoverPlanGrace).Format("15:04 MST")), trace.F{"at": *at, "why": why})
		}
	}
}

// CutoverTarget is how long a cutover may take, whatever the size of the
// disks: from the click to the new VM being started.
const CutoverTarget = 5 * time.Minute

// bootDestination switches the new VM from the boot image to its own disk.
func (m *Manager) bootDestination(j *Job) error { return m.switchDestination(j, j.StartDest, true) }

// switchDestination switches the new VM to its own disk, starts it when
// start is set, and records the cutover as finished when finish is set
// (a cutover that starts the VM as a separate last step finishes there).
// m.mu held; released during the platform call.
func (m *Manager) switchDestination(j *Job, start, finish bool) error {
	lt := m.jt(j)
	drv, err := m.driverFor(j)
	if err != nil {
		lt.Failed("boot.switch-to-disk", "cannot use the destination", err, nil)
		return err
	}
	m.traceDriver(drv, j)
	if drv.Manual() {
		nm, _ := dest.CutoverNICModel(j.Params["nic_model"], len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].VirtioNet)
		j.State, j.Detail = "done", dest.AfterCutover(j.Spec, len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].Virtio, nm)
		m.networkNote(j)
		lt.Skipped("boot.switch-to-disk", "manual destination: "+j.Detail, nil)
		j.logf("CUTOVER complete. %s", j.Detail)
		if rcv := m.Nodes[j.Receiver]; rcv != nil {
			m.enqueue(rcv, Command{Cmd: "poweroff"})
		}
		return nil
	}
	// VirtIO after cutover when the guest was proven to carry the driver.
	// Params["virtio"]="off" keeps emulated IDE whatever the check said.
	virtio := j.Params["virtio"] != "off" && len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].Virtio
	j.IDEHidden = 0
	if lim := m.ideDisks(j); !virtio && lim > 0 && len(j.Spec.DiskMB) > lim {
		// Said before the system starts: it will miss disks (seen on the
		// lab: a fourth disk gone, RAID sets degraded, not a word).
		j.IDEHidden = len(j.Spec.DiskMB) - lim
		msg := ideHiddenText(len(j.Spec.DiskMB), lim)
		j.logStep(trace.Warn, "boot.ide-disks", "", msg, trace.F{"disks": len(j.Spec.DiskMB), "seen_on_ide": lim, "hidden": j.IDEHidden})
		j.addLog("WARNING: " + msg)
	}
	sp := lt.Step("boot.switch-to-disk", trace.F{"vmid": j.VM.ID, "start": start, "virtio": virtio})
	bo := dest.BootOptions{Start: start, Virtio: virtio, OS: j.Spec.OS}
	if lim := m.ideDisks(j); virtio && lim > 0 && len(j.Spec.DiskMB) > lim {
		bo.MustVirtio = true
	}
	// The network cards: VirtIO when the adaptation found the driver,
	// e1000 otherwise; the job's nic_model wins. Separate from the disk:
	// virtio=off keeps the disk on IDE and says nothing about the cards.
	nicWhy := ""
	bo.NICModel, nicWhy = dest.CutoverNICModel(j.Params["nic_model"], len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].VirtioNet)
	if dest.CopyCores(j.Spec) != j.Spec.CPUs {
		// The VM copied with more cores than its system gets
		// (dest.MinCopyCoresUEFI): the system's own number from here on.
		bo.CPUs = j.Spec.CPUs
	}
	// The guest type: what the adaptation found in the guest (Windows Server
	// 2022 Standard) over the platform's label (VMware called that VM
	// "Windows Server 2016", seen 2026-12-04); the label only when the
	// adaptation found none.
	if len(j.Passes) > 0 {
		if a := adaptOf(&j.Passes[len(j.Passes)-1]); a.OSName != "" && (a.System == "windows" || a.System == "linux") && a.OSName != j.Spec.OS {
			j.logf("the new VM's guest type is set from the system found in it, %q (the source platform called it %q)", a.OSName, j.Spec.OS)
			bo.OS = a.OSName
		}
	}
	if j.KeepMAC {
		// The new VM had addresses of its own while it copied; it gets the
		// source's here, powered off.
		for _, n := range j.Spec.NICs {
			bo.MACs = append(bo.MACs, n.MAC)
		}
	}
	if err := sp.End(m.platform(j, "switching the new VM to its own disk", func() error { return drv.BootDisk(j.VM, bo) })); err != nil {
		return err
	}
	if j.VM.DiskHint != "" {
		// Not a fault: a plain line of the record, with the machine.
		j.addLog("new VM: " + j.VM.DiskHint)
	}
	m.recordNICModel(j, bo.NICModel, nicWhy)
	if j.VM.DiskNote != "" {
		// What the platform really did with the disk type (read back by
		// the driver): the record and the machine's line go by that, not
		// by what was asked.
		j.addLog("WARNING: " + j.VM.DiskNote)
		if lim := m.ideDisks(j); j.VM.IDEKept && lim > 0 && len(j.Spec.DiskMB) > lim {
			j.IDEHidden = len(j.Spec.DiskMB) - lim
			msg := ideHiddenText(len(j.Spec.DiskMB), lim)
			j.logStep(trace.Warn, "boot.ide-disks", "", msg, trace.F{"disks": len(j.Spec.DiskMB), "seen_on_ide": lim, "hidden": j.IDEHidden})
			j.addLog("WARNING: " + msg)
		}
	}
	if rcv := m.Nodes[j.Receiver]; rcv != nil {
		// The VM was powered off to leave the boot image: what reported
		// in as the receiver no longer runs.
		rcv.switchedOff()
	}
	if !start && !j.StartDest {
		lt.Skipped("power.dest-on", "the job is set not to start the new VM after cutover", trace.F{"vmid": j.VM.ID})
	}
	if !finish {
		j.logf("VM %q is switched to its own disk; it is started as the last step", j.VM.Name)
		return nil
	}
	m.cutoverDone(j, drv, start)
	return nil
}

// adaptOptions fills o with what the guest adaptation is told for j: at
// the end of a final copy, or (test) on the test copy of its new VM. A
// test copy has MAC addresses of its own and never gets the source's fixed
// addresses, and no code to report its tools with (that is the new VM's).
// m.mu held.
func (m *Manager) adaptOptions(j *Job, src, rcv *Node, o map[string]string, test bool) {
	if j.KeepMAC && !test {
		o["keep_mac"] = "1"
	}
	for k, v := range j.Params {
		if jobFixKeys[k] {
			o[k] = v
		}
	}
	if j.Params["drop_dead_shadow_storage"] == "off" {
		o["drop_dead_shadow_storage"] = "0"
	}
	agentCleanupOptions(j, src, o)
	if v := j.Params["firmware"]; v != "" {
		// The adaptation's own lines said "bios" beside a job that said
		// uefi (the lab, release 94): it reads the source's record.
		o["firmware"] = v
	}
	if m.Options.NoGuestTools || j.Params["guest_tools"] == "off" {
		o["guest_tools"] = "0"
	}
	if asIs, line := leaveAsIs(j, rcv); asIs {
		o["adapt"], o["guest_tools"], o["restore_ip"] = "0", "0", "0"
		if !test {
			j.logStep(trace.Info, "finalize.as-is", "", line, trace.F{"adapt": "off", "destination_hardware": rcv.Hardware})
		}
	} else if line != "" {
		// A physical machine that is adapted all the same: never a
		// platform's tools on it.
		o["guest_tools"] = "0"
		if !test {
			j.logStep(trace.Info, "finalize.as-is", "", line, trace.F{"adapt": "on", "destination_hardware": rcv.Hardware})
		}
	}
	// The network card model the system meets at its first start, for the
	// adaptation's own records of the card (finalize.sh nic_final_model):
	// a physical machine keeps its real cards; else the job's setting, or
	// (nothing said) VirtIO when the adaptation finds the driver, e1000
	// otherwise, which is what the cutover then sets.
	switch {
	case rcv != nil && rcv.Hardware != nil && rcv.Hardware.Physical:
		o["nic_model"] = "asis"
	case j.Params["nic_model"] != "":
		o["nic_model"] = j.Params["nic_model"]
	}
	if test {
		// Why, for the adaptation's own line: not "switched off in
		// Settings" (said so for a test VM on the lab, 2026-12-06).
		o["restore_ip"], o["restore_ip_why"] = "0", "test"
		return
	}
	m.toolsReportOptions(j, o)
	if m.Options.NoRestoreIP || j.Params["restore_ip"] == "off" {
		o["restore_ip"] = "0"
		if !m.Options.NoRestoreIP {
			o["restore_ip_why"] = "job"
		}
	}
}

// Scheduler starts due passes. Call it in a goroutine.
func (m *Manager) Scheduler() {
	// The listener is up by now: VMs the manager read itself before a
	// restart are read again (their sign-ins came back from the data disk).
	go func() {
		time.Sleep(3 * time.Second)
		m.ResumeLocal("")
	}()
	for {
		time.Sleep(m.tick)
		m.schedulerTick()
	}
}

// schedulerTick is one round of the scheduler.
func (m *Manager) schedulerTick() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyJobNotes()
	m.warnLateVMs()
	// Which copies run through which host, datastore and site, built once
	// for the round (queue.go) instead of walking all jobs for each one.
	m.idx = m.buildRunIdx()
	defer func() { m.idx, m.waveRun = nil, nil }()
	m.nodeTransitions()
	m.reapParked()
	m.checkRemovals()
	m.toolsTick()
	m.noToolsTick()
	m.scpWarmTick()
	m.archiveTick(time.Now())
	m.hciSourceTick()
	m.recheckTick()
	m.cutoverPlanTick()
	m.compareTick()
	m.autoStartTick()
	m.paceTick()
	m.queueTick()
	m.collectorPendingTick()
	m.collectorWaitTick()
	m.passWatchTick()
	m.srcBackOnTick()
	m.reimageTick()
	m.testTick()
	m.credentialTick() // the new VMs' key renews by itself (credentials.go)
	for _, j := range m.Jobs {
		// A pass whose source stopped reporting (agent killed, machine
		// powered off, network gone) must not stay "running" forever.
		if j.busy != "" {
			continue // a platform call for this job is running (Manager.platform)
		}
		if j.State == "syncing" || j.State == "cutover" {
			if j.Stopping != nil {
				continue // stop.go closes it, confirmed or not
			}
			if src := m.Nodes[j.SourceNode]; src == nil || time.Since(src.LastSeen) > m.silentAfter {
				m.jt(j).Event(trace.Warn, "schedule", fmt.Sprintf("the source has not reported for %s during a pass; marking the pass failed", m.silentAfter), nil)
				lost := j.PassNo
				m.passDone(j, nil, "the source stopped reporting during the pass; start its agent again and retry (already copied blocks are kept)")
				j.LostPass = lost
				m.save()
			}
			continue
		}
		if j.RetryAt != nil {
			if !j.Paused {
				m.runRetry(j)
			}
			continue
		}
		if j.QueuedAt != nil {
			continue // waits its turn (queueTick starts it)
		}
		if j.IntervalMin <= 0 || j.NextSync.IsZero() || time.Now().Before(j.NextSync) || j.Paused {
			continue
		}
		if !m.waveRoom(j) {
			continue // its wave runs as many copies as it allows; next round
		}
		if j.State == "synced" || j.State == "ready" || j.State == "failed" {
			if err := m.startPass(j, false); err != nil {
				j.NextSync = time.Now().Add(2 * time.Minute)
				m.jt(j).Event(trace.Warn, "schedule", "scheduled pass postponed by 2 minutes", trace.F{"reason": err.Error()})
			} else {
				m.jt(j).Event(trace.Info, "schedule", fmt.Sprintf("scheduled pass started (every %d min)", j.IntervalMin), nil)
			}
		}
	}
}

// View is the state shown to the operator, encoded: no secrets.
func (m *Manager) View() json.RawMessage { return m.view(stateOpts{}) }

// view: slim leaves out of each job what grows without bound (its log,
// its passes, the memo of the last pass): GET /api/state?slim=1.
// stateOpts: what GET /api/state leaves out (docs/api.md, "/api/state").
type stateOpts struct {
	slim   bool            // no log, passes, memo per job
	noJobs bool            // jobs=0: no jobs, and no nodes that belong to one
	ids    map[string]bool // ids=a,b: only these jobs (and every node)
}

func splitIDs(s string) map[string]bool {
	if s == "" {
		return nil
	}
	out := map[string]bool{}
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out[x] = true
		}
	}
	return out
}

func (m *Manager) view(o stateOpts) json.RawMessage {
	slim := o.slim
	m.mu.Lock()
	defer m.mu.Unlock()
	type nodeView struct {
		*Node
		Secret string `json:"secret,omitempty"`
		Online bool   `json:"online"`
		// UninstallCommand removes hcimig from that machine by hand.
		UninstallCommand string `json:"uninstall_command,omitempty"`
	}
	type jobView struct {
		*Job
		Token      string    `json:"token,omitempty"`
		ToolsKey   *struct{} `json:"tools_key,omitempty"`   // never shown
		FailedStep string    `json:"failed_step,omitempty"` // only while failed
		// Adapting: the cutover's guest adaptation runs; it cannot be stopped.
		Adapting bool `json:"adapting,omitempty"`
		// Forecast: what a cutover started now would read, and for how long.
		Forecast *CutoverForecast `json:"cutover_forecast,omitempty"`
		// Slim: the number of passes and the last one, instead of all.
		PassCount *int  `json:"pass_count,omitempty"`
		LastPass  *Pass `json:"last_pass,omitempty"`
		*passSummary
	}
	nodes := []nodeView{}
	// ids=: only those jobs' own nodes (their source and new VM).
	var own map[string]bool
	if o.ids != nil && !o.noJobs {
		own = map[string]bool{}
		for id := range o.ids {
			if j := m.Jobs[id]; j != nil {
				own[j.SourceNode], own[j.Receiver] = true, true
			}
		}
	}
	for _, n := range m.Nodes {
		if own != nil && !own[n.ID] && !o.ids[n.JobID] {
			continue
		}
		if o.noJobs && n.JobID != "" && m.Jobs[n.JobID] != nil {
			continue
		}
		if o.noJobs {
			// The shell: the collectors and Hyper-V hosts, without their
			// status (the VMs they read); machines without a job are in
			// GET /api/nodes?free=1 and /api/machines.
			if n.Kind != "collector" && n.Kind != "hyperv-host" {
				continue
			}
			c := *n
			c.Status = nil
			nodes = append(nodes, nodeView{Node: &c, Online: n.online()})
			continue
		}
		nodes = append(nodes, nodeView{Node: n, Online: n.online(), UninstallCommand: ManualCommand(n.AgentFiles)})
	}
	sort.Slice(nodes, func(a, b int) bool { return nodes[a].Name < nodes[b].Name })
	jobs := []jobView{}
	for _, j := range m.Jobs {
		if o.noJobs || o.ids != nil && !o.ids[j.ID] {
			continue
		}
		jv := jobView{Job: j, Adapting: m.adapting(j), Forecast: m.forecastFor(j)}
		if slim {
			c := *j
			n := len(j.Passes)
			jv.PassCount = &n
			if n > 0 {
				p := j.Passes[n-1]
				p.Finalize = ""
				jv.LastPass = &p
			}
			ps := summarizePasses(j)
			jv.passSummary = &ps
			c.Log, c.Passes, c.Memo = nil, nil, nil
			jv.Job = &c
		}
		if j.State == "failed" {
			jv.FailedStep = j.FailedStep
		}
		jobs = append(jobs, jv)
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].Created.Before(jobs[b].Created) })
	type destView struct {
		*Destination
		Checking bool       `json:"checking,omitempty"`
		Lean     *leanCheck `json:"check,omitempty"` // the shell: hides the whole check
	}
	dests := []destView{}
	for _, d := range sortedDests(m.Dests) {
		if o.noJobs {
			// The shell: the verdict of the last check, not its lines
			// (GET /api/destinations has them).
			dests = append(dests, destView{Destination: d, Checking: d.checking, Lean: leanReport(d.Check)})
			continue
		}
		dests = append(dests, destView{Destination: d, Checking: d.checking})
	}
	conns := m.connView()
	if o.noJobs {
		// The shell: no check lines and no list of the VMs being read
		// (GET /api/connections has both).
		for _, c := range conns {
			if r, ok := c["check"].(*compat.Report); ok && r != nil {
				c["check"] = leanReport(r)
			}
			if b, _ := c["checking"].(bool); !b {
				delete(c, "checking")
			}
			if s, _ := c["about"].(string); s == "" {
				delete(c, "about")
			}
			if s, ok := c["sources"].([]map[string]interface{}); ok {
				c["source_count"] = len(s)
				delete(c, "sources")
			}
		}
	}
	// Encoded here, under the lock: the views point into the live jobs and
	// nodes, which reports and the scheduler change (encoding them after the
	// lock was let go was a data race). Jobs and nodes in parallel.
	b, _ := json.Marshal(map[string]interface{}{"nodes": marshalEach(nodes), "jobs": marshalEach(jobs), "destinations": dests, "connections": conns, "platforms": platformsView(), "hci_sources": m.hciSourcesView(),
		"manager_url": m.ManagerURL(), "relay": m.relayAddr(), "now": time.Now(), "options": m.optionsView(), "report_in": m.reportInView(), "adapt_in": m.adaptInView(), "host_pace": m.paceView(),
		"wan": map[string]interface{}{"enabled": m.WAN.Enabled, "running": atomic.LoadInt32(&m.pubOn) == 1, "public_url": m.publicURL()}})
	return json.RawMessage(b)
}

// leanCheck: a check's verdict and what it found the platform to be,
// without its lines.
type leanCheck struct {
	Product  string    `json:"product,omitempty"`
	Version  string    `json:"version,omitempty"`
	Tested   bool      `json:"tested,omitempty"`
	When     time.Time `json:"when"`
	Deep     bool      `json:"deep,omitempty"`
	Verdict  string    `json:"verdict"`
	Leftover string    `json:"leftover,omitempty"`
}

func leanReport(r *compat.Report) *leanCheck {
	if r == nil {
		return nil
	}
	return &leanCheck{Product: r.Product, Version: r.Version, Tested: r.Tested, When: r.When, Deep: r.Deep, Verdict: r.Verdict, Leftover: r.Leftover}
}

// passSummary: what a page needs from a job's passes and log without them
// (docs/api.md "/api/state?slim=1").
type passSummary struct {
	// OKCopies: finished copies before the cutover (passes ok and not
	// final). 0 = the first copy is still to come or under way.
	OKCopies int `json:"ok_copies"`
	// LastOKPass: the latest pass that ended well (the final one
	// included), without its finalize text.
	LastOKPass *Pass `json:"last_ok_pass,omitempty"`
	// LogLines: lines logged in all (changes when a line is added).
	LogLines int `json:"log_lines"`
}

// summarizePasses: m.mu held.
func summarizePasses(j *Job) passSummary {
	s := passSummary{LogLines: j.logN}
	for i := range j.Passes {
		p := &j.Passes[i]
		if p.OK && !p.Final {
			s.OKCopies++
		}
		if p.OK {
			s.LastOKPass = p
		}
	}
	if s.LastOKPass != nil {
		c := *s.LastOKPass
		c.Finalize = ""
		s.LastOKPass = &c
	}
	return s
}

// nodeTransitions records nodes going offline and coming back. m.mu held.
func (m *Manager) nodeTransitions() {
	for _, n := range m.Nodes {
		on := n.online()
		if on == n.wasOn {
			continue
		}
		n.wasOn = on
		lt := m.tr
		if j := m.Jobs[n.JobID]; j != nil {
			lt = m.jt(j)
		}
		lvl, msg := trace.Info, fmt.Sprintf("%s %q is back online", n.Kind, n.Name)
		if !on {
			lvl, msg = trace.Warn, fmt.Sprintf("%s %q went offline (last seen %s ago)", n.Kind, n.Name, time.Since(n.LastSeen).Round(time.Second))
			if !n.offAt.IsZero() && !n.LastSeen.After(n.offAt) {
				lvl, msg = trace.Info, fmt.Sprintf("%s %q was switched off by the manager", n.Kind, n.Name)
			}
		}
		lt.Event(lvl, "node.state", msg, trace.F{"node_id": n.ID, "online": on, "last_seen": n.LastSeen.UTC()})
	}
}

// traceDriver hands the job's logger to a destination driver that can use it.
func (m *Manager) traceDriver(d dest.Driver, j *Job) {
	if t, ok := d.(interface{ SetTrace(*trace.Logger) }); ok {
		t.SetTrace(m.jt(j))
	}
}

// sortedDests returns the destinations by name.
func sortedDests(ds map[string]*Destination) []*Destination {
	out := []*Destination{}
	for _, d := range ds {
		out = append(out, d)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// sortedConns returns the connections by name.
func sortedConns(cs map[string]*Connection) []*Connection {
	out := []*Connection{}
	for _, c := range cs {
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// passLine is the one-line result of a pass that ended well.
func passLine(p *Pass) string {
	if p.Unchanged {
		return fmt.Sprintf("pass done in %.0fs: the source has not changed since the last pass, so it was checked, not read again (%s, nothing to send)", p.Seconds, transfer.Human(p.Compared))
	}
	if p.NotRead > 0 {
		read := "only that was read"
		if p.Checked > 0 {
			read = "only that and a check sample of " + transfer.Human(p.Checked) + " were read"
		}
		if p.WholeDisks > 0 {
			// Some disks had no record this time and were compared whole.
			read = fmt.Sprintf("%d disk(s) of %s had no record of it and were compared in full; on the others %s", p.WholeDisks, transfer.Human(p.Whole), read)
		}
		return fmt.Sprintf("pass done in %.0fs: %s were written on the source since the last pass; %s, %s changed (%s on the wire). The other %s were not read again",
			p.Seconds, transfer.Human(p.Written), read, transfer.Human(p.Changed), transfer.Human(p.Wire), transfer.Human(p.NotRead))
	}
	return fmt.Sprintf("pass done in %.0fs: %s compared, %s changed (%s on the wire)", p.Seconds, transfer.Human(p.Compared), transfer.Human(p.Changed), transfer.Human(p.Wire))
}
