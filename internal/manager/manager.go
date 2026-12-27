// Package manager is the orchestrator: sources and destination VMs enroll
// with it, it creates the VM on the destination platform, schedules repeated
// syncs, relays data when the two ends cannot reach each other, and runs the
// one-click cutover.
package manager

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"hcimig/internal/tlscompat"
	"io"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/collector"
	"hcimig/internal/compat"
	"hcimig/internal/dest"
	"hcimig/internal/dest/scpdest"
	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/proto"
	"hcimig/internal/scp"
	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

// Command is sent to a node in answer to its poll.
type Command struct {
	// Order: this order's mark; the node says with its next poll which one
	// it took last (orders.go).
	Order string `json:"order,omitempty"`
	no    int64  // the number in Order
	Cmd   string `json:"cmd"` // serve | sync | abort (source) | drop | finished (destination VM) | poweroff | shutdown-source | uninstall | rekey | attach | detach (collector)
	// Secret (rekey): the node's new secret (rekeySource).
	Secret    string   `json:"secret,omitempty"`
	Job       string   `json:"job,omitempty"`
	Token     string   `json:"token,omitempty"`
	Targets   []string `json:"targets,omitempty"` // receiver addresses to try directly
	Relay     string   `json:"relay,omitempty"`   // fallback through the manager
	Tools     string   `json:"tools,omitempty"`   // serve, adapt: the platform's tools that it is to fetch (keptools.go)
	Final     bool     `json:"final,omitempty"`
	Freeze    bool     `json:"freeze,omitempty"`
	Rehash    bool     `json:"rehash,omitempty"`
	Compress  bool     `json:"compress,omitempty"`
	LimitMbps int      `json:"limit_mbps,omitempty"`
	// Speed (sync, not with a final copy): how fast this copy goes, in place of
	// LimitMbps and NormalPriority. The answers to its reports say it anew
	// (ReportAnswer.Speed). Only to a reader that knows KnowsSpeed.
	Speed *CopySpeed `json:"speed,omitempty"`
	Disks []string   `json:"disks,omitempty"`
	// EmptyDisks (sync): disks that are not in Disks, and that the new VM gets new
	// and empty: the reader describes them (inventory.Machine.EmptyDisks). Only for
	// a reader and a new VM that know it (KnowsEmptyDisks).
	EmptyDisks []string `json:"empty_disks,omitempty"`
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
	// DiskPlaces (sync): what stays with each disk of the migration when a
	// restart of the source gives its name to another one, by the name it had
	// when the migration was set up (inventory.Disk.Place). A reader that does
	// not know the field reads by name, as before. "" for a disk of which that
	// is not known. LeftPlaces: the same of the disks that it leaves out.
	DiskPlaces map[string]string `json:"disk_places,omitempty"`
	LeftPlaces map[string]string `json:"left_places,omitempty"`
	Options    map[string]string `json:"options,omitempty"`
	// Machine (adapt): the machine the disks were copied from, for a new
	// VM's clone that adapts them without a copy (teststart.go).
	Machine *inventory.Machine `json:"machine,omitempty"`
	Pass    int                `json:"pass,omitempty"` // pass number, for the trail
	// Last (sync): what the last good pass of this job left (Job.Memo), so
	// that the source reads only what changed since, also when its own
	// process was restarted in between.
	Last *transfer.PassMemo `json:"last,omitempty"`
	// Records (sync): Node.Records of the source.
	Records map[string]string `json:"records,omitempty"`
	// Earlier: the job's last pass ended unfinished (paused by the manager,
	// stopped by a person, broken off) after it had compared something: when
	// and how, so that the reader's first lines say how this pass goes on
	// from it, and say it when the reader no longer has it (started again
	// since). nil: none.
	Earlier *transfer.EarlierPass `json:"earlier,omitempty"`
	// Expect (sync): the source disks the earlier good copies of this job
	// read; a source that has another set now is not copied
	// (transfer.CheckDiskSet). ExpectNames: the names must match too.
	Expect      []transfer.DiskRef `json:"expect,omitempty"`
	ExpectNames bool               `json:"expect_names,omitempty"`
	// NoAlloc (sync): do not use the source platform's record of unused and
	// changed disk areas for this machine: it was caught being wrong.
	NoAlloc bool `json:"no_alloc,omitempty"`
	// Sample, Audit, NoRecord (sync): how the source's record of what
	// changed is used (trust.go, transfer.SendOptions).
	Sample   int  `json:"sample,omitempty"`
	Audit    bool `json:"audit,omitempty"`
	NoRecord bool `json:"no_record,omitempty"`
	// PerfEvents (sync, an agent inside a Linux with a kernel before 3.10): it may
	// record what is written there (platform.LinuxOld). Without it, it does not.
	PerfEvents bool `json:"perf_events,omitempty"`
	// ResetTracking (sync, a VMware VM): have the platform start its record
	// of writes anew before this copy's snapshot (trackreset.go).
	ResetTracking bool `json:"reset_tracking,omitempty"`
	// AskClock (sync, a VMware VM's first copy): when the clock of the VM's
	// host is wrong, do nothing to the VM and say so in the report
	// (Report.HostClock, hostclock.go). A reader that does not know the field
	// copies as before.
	AskClock bool `json:"ask_clock,omitempty"`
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
	// OffWait (sync with ShutdownFirst, shutdown-source, start-source of a VM that
	// may go off yet): for how many seconds from this order on its reader waits for
	// the VM to be off while its system works; offWaitAny: as long as that. 0: a
	// manager from before 2026-12-26, whose reader waits for ten minutes.
	OffWait int `json:"off_wait_s,omitempty"`
	// OffTold (with ShutdownFirst): it was told to shut down so many seconds ago
	// already, for an earlier try, and nobody heard that it is off.
	OffTold int `json:"off_told_s,omitempty"`
	// DisconnectFirst (sync, final): take the source VM off the network
	// through its platform before this final copy reads it (shutfirst.go).
	DisconnectFirst bool `json:"disconnect_first,omitempty"`
	// FreeLater (sync, final): nothing is ordered of the source after this copy, so
	// a reader does not wait for the end of the removal of what the copy made there
	// (its snapshot) before it says that the copy is over. It says when the removal
	// is (LeftWord.Going, Over). A reader that does not know this waits.
	FreeLater bool `json:"free_later,omitempty"`
	// HoldPause (sync, final, an agent on its own Linux system): keep the
	// writes paused after the copy until the order that takes this machine
	// off the network or shuts it down, or until "release-source"
	// (pausehold.go).
	HoldPause bool `json:"hold_pause,omitempty"`
	// Paused (uninstall, shutdown-source, disconnect-source): the manager
	// takes the source's writes to be still paused (HoldPause). A source
	// that has let them go on meanwhile says so. (abort, drop): the manager
	// pauses this copy to go on later (pace, a cutover's turn), no person
	// stopped it: the steps it ends say paused, not failed or stopped.
	Paused bool `json:"paused,omitempty"`
	// ShutNet (sync, final, an agent inside a Windows): shut the machine's
	// network for everything but hcimig before this copy's shadow copies are
	// made, and keep it shut until the order that takes the machine off, or
	// until "release-source" (netshut.go). LetIn: the addresses this manager
	// looks from, which are answered all the same (at netshut.LookPorts).
	ShutNet bool     `json:"shut_net,omitempty"`
	LetIn   []string `json:"let_in,omitempty"`
	// NetShut (uninstall, shutdown-source, disconnect-source): the manager
	// takes the source's network to be still shut (ShutNet). A source that
	// has opened it meanwhile says so.
	NetShut bool `json:"net_shut,omitempty"`
	// PersonPause (abort, drop): a person paused this copy (it goes on
	// when it is resumed): the source and the new VM say paused by the
	// operator. An older node ignores it and says stopped, as before.
	PersonPause bool `json:"person_pause,omitempty"`
	// Cards (reconnect-source): the network cards the reader disconnected
	// before a final copy, as it reported them (Report.SourceNetOff).
	Cards []NetCard `json:"cards,omitempty"`
	// AcceptUnreadable: the operator chose to cut over although source
	// ranges could not be read (transfer.UnreadableError).
	AcceptUnreadable bool `json:"accept_unreadable,omitempty"`
	// Moment (sync, final): what this manager asks of the moment that a
	// final copy of a running machine shows, read by its own agent
	// (transfer/settle.go, onemoment.go): MomentOne, or MomentAny when a
	// person chose to go on without. "" from a manager that knows neither: the
	// agent then pauses the writes, where asked to, for the whole copy.
	Moment string `json:"moment,omitempty"`
	// MomentWait (sync, final): this copy runs ahead of its turn in an
	// application group: it takes its moment after CmdMomentGo
	// (groupahead.go).
	MomentWait bool `json:"moment_wait,omitempty"`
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
	// EncryptedOnly (sync, a VM of a Nutanix cluster or an SCP): read its disks over
	// encrypted connections or not at all (readway.go).
	EncryptedOnly bool `json:"encrypted_only,omitempty"`
	// Space (sync, a VM read from a snapshot or checkpoint): the free
	// space the reader keeps on the storage that snapshot grows on, and
	// what this VM is expected to write while it is copied
	// (spacefloor.go). A reader that does not know the field keeps none.
	Space *spaceguard.Config `json:"space,omitempty"`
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
	// CheckHosts: ESXi hosts whose NFC port the collector looks at too.
	CheckHosts []vmware.NFCHost `json:"check_hosts,omitempty"`
	// StopServices (sync, final, an agent on the source's own system): the
	// services a person chose to have stopped on the source before this
	// final copy reads anything (winsource.go). A reader that does not
	// know the field stops nothing; the job's record then has no word of
	// the source that it did. ServicesAlone (with it): this manager says
	// when the new VM took over (CmdKeepServices); an agent that has not
	// heard that, nor this manager, for so many seconds after the final copy
	// starts them again by itself (svcback.go).
	StopServices  []string `json:"stop_services,omitempty"`
	ServicesAlone int      `json:"services_alone,omitempty"`
	// OwnServices (final, an agent on the source's own system): the agent tells
	// the new system which services run now (ownservices.go). "look": which of them
	// do not run there is said; "start": those that are set to start by hand are
	// started, too. An agent that does not know the field tells it nothing.
	OwnServices string `json:"own_services,omitempty"`
	// Services (start-services: the services the final copy was told to
	// stop, for the record; the source starts what its own record says it
	// stopped. check-services: the names a person chose, to be looked up).
	Services []string `json:"services,omitempty"`
	// Left (CmdTidySource): what an earlier copy left on the source VM.
	Left []inventory.Left `json:"left,omitempty"`
	// NoShadowSet (sync, a Windows agent): a shadow copy per volume, one
	// after the other, instead of one set of all volumes (the job's
	// setting shadow_set=off).
	NoShadowSet bool `json:"no_shadow_set,omitempty"`
	// ReadOnlySet (the same): the set is asked for with shadow copies that
	// nobody writes into (shadow_set=read-only). An agent that does not know
	// it makes the set as always.
	ReadOnlySet bool `json:"read_only_set,omitempty"`
	// ReadLive (the same, never with a final copy): this copy reads the volumes
	// while Windows runs, without shadow copies, where the writes to their disks
	// are recorded (readlive.go). An agent that does not know it makes the set
	// as always.
	ReadLive bool `json:"read_live,omitempty"`
	// HostCopies (sync, a source read through its host): how many copies
	// read from that host now, this one with it. A VMware reader leaves the
	// others their part of the host's memory for such readers
	// (vmware.Options). Not sent with a final copy, which takes what one
	// copy alone may; 0: not known.
	HostCopies int `json:"host_copies,omitempty"`
	// NeedShadow (sync, final, a Windows agent): the volumes ("D:") that the
	// copy before this one read from a shadow copy. When one of them gets
	// none now, the agent reads nothing and says why. A reader that does not
	// know the field reads it while Windows runs, as it did before. Also with
	// the question whether a final copy could begin (groupready.go).
	NeedShadow []string `json:"need_shadow,omitempty"`
	// LiveRounds (sync): this manager knows that the end of a final copy can
	// bring the volumes of a Windows machine that are read without a shadow copy
	// to one moment (source/livesettle.go): its agent says for which it can
	// (ShadowNote.Settles), and does so at the end of a final copy. An agent that
	// does not hear this reads them as before. NeedMoment (with a final copy): it
	// has to for these ("D:"), or it reads nothing and says why.
	LiveRounds bool     `json:"live_rounds,omitempty"`
	NeedMoment []string `json:"need_moment,omitempty"`
	// NormalPriority (sync): this copy gives way neither to the programs of the
	// machine that an agent runs on, itself or a Hyper-V host, nor to what else
	// goes over the link to the new VM (the job's setting copy_priority=normal).
	// The programs have to wait for a final copy in any case. A reader that does
	// not know the field gives way as ever.
	NormalPriority bool `json:"normal_priority,omitempty"`
	// NewDisks (serve): hcimig made this VM for the job and no copy was
	// started onto it, so the first one need not wait until its empty disks
	// are read (newdisks.go). A boot image that does not know the field
	// reads them first.
	NewDisks bool `json:"new_disks,omitempty"`
}

// Node is an enrolled agent (source) or receiver (destination VM).
type Node struct {
	// askedAt: when the node last began to ask for work. claimAt: when a
	// machine at its address first enrolled anew while it still counted as
	// reporting (maybeRestarted). pokedAt: when it was last asked whether it
	// still runs (answers).
	askedAt, claimAt, pokedAt time.Time
	// looksHeld: this reader was told not to use its connection's sign-in
	// for a look, or found it refused itself (signin.go).
	looksHeld bool
	// Account: the account whose install code enrolled this agent; it is
	// in that account's source scope (credentials.go).
	Account string `json:"account,omitempty"`
	ID      string `json:"id"`
	Kind    string `json:"kind"` // agent | receiver | collector | hyperv-host
	Name    string `json:"name"`
	Via     string `json:"via,omitempty"` // agent: started by the collector of this name
	Secret  string `json:"secret,omitempty"`
	// NextSecret: the secret the manager handed this node last (a source
	// agent inside its machine, after each copy: rekeySource). The present
	// one stays good until the node uses this one; from then on only this
	// one is accepted (secretOK).
	NextSecret string    `json:"next_secret,omitempty"`
	SetBack    *SetBack  `json:"set_back,omitempty"` // see oldsecret.go; gone when the source reports
	backSaid   time.Time // the replaced secret that was said last: when it was given
	Remote     string    `json:"remote"`
	// elsewhere: the address in another network from which a machine last asked to be this
	// source and was refused (fromElsewhere).
	elsewhere string
	// Board: the hardware UUID of a machine that runs from memory (started from the
	// boot image, a new VM, a collector): what it still has after a restart.
	Board   string             `json:"hardware_uuid,omitempty"`
	Version string             `json:"version"`
	Machine *inventory.Machine `json:"machine,omitempty"`
	MACs    []string           `json:"macs,omitempty"`
	IPs     []string           `json:"ips,omitempty"`
	// Nets: receiver: the network each of its cards is on. netsSeen: it was looked
	// at since the node reported in (newaddr.go).
	Nets     []CardNet `json:"nets,omitempty"`
	netsSeen bool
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
	// USBDisks: the receiver's disks on USB, which are not among its DiskMB:
	// nothing is written to one before a person chooses it on that machine's
	// screen (receiver.ListAllDisks).
	USBDisks []transfer.DiskRef `json:"usb_disks,omitempty"`
	// Hardware: receiver: what this machine is (a physical server, a VM).
	// nil from an image older than the release that says it.
	Hardware *inventory.Hardware `json:"hardware,omitempty"`
	LastSeen time.Time           `json:"last_seen"`
	// ClockOffMS: how far the node's clock is behind the manager's (ms;
	// negative: ahead), from its last log batch. clockWarned: said once.
	ClockOffMS  int64      `json:"clock_off_ms,omitempty"`
	ClockAt     *time.Time `json:"clock_at,omitempty"` // when the node last measured it
	clockWarned bool
	// hwClock: how far the hardware clock of a new VM on the boot image is behind the
	// manager's (clocksTick); nil: not known.
	hwClock *time.Duration
	JobID   string `json:"job_id,omitempty"`
	// Run (receiver): the run of the receiving program this destination VM
	// last reported (transfer.Status.Run).
	Run    string          `json:"run,omitempty"`
	Status json.RawMessage `json:"status,omitempty"`
	// WAN: the node talks through the public listener (another site).
	WAN bool `json:"wan,omitempty"`
	// RoundMS: how long a round trip between the node's program and the manager takes,
	// the shortest of a day (farsource.go); 0: not known. roundOn: the connection that
	// was looked at last. roundNo, roundBest: the looks so far when one is not enough.
	RoundMS   float64 `json:"round_ms,omitempty"`
	roundAt   time.Time
	roundOn   string
	roundNo   int
	roundBest float64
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
	// SeenOS: the system's name as the copied disks of this source say it
	// (a reader through its platform; guestos.go): it replaces the
	// platform's guest type in Machine.OS.
	SeenOS string `json:"seen_os,omitempty"`
	// SeenName: the computer name, as they say it (samename.go).
	SeenName string `json:"seen_name,omitempty"`
	// SeenWait: the same for Machine.RestartWaitSince (restartwait.go).
	SeenWait *time.Time `json:"seen_wait,omitempty"`
	// SeenWithin: the VLANs that its settings name (Machine.NICs[].Within).
	SeenWithin *inventory.Within `json:"seen_within,omitempty"`
	// SeenAttached: what hung on this source when it last ran, as its copied disks
	// say it; Machine.Attached is what its reader says (attached.go). Of a source with
	// an agent only which programs are set to one network card.
	SeenAttached []inventory.Attached `json:"seen_attached,omitempty"`
	// SeenStandIns: the same for who takes over from it (standin.go).
	SeenStandIns []inventory.StandIn `json:"seen_stand_ins,omitempty"`
	// SeenScheduled: Machine.Scheduled, as the copied disks of a source say it that nothing of
	// hcimig runs in.
	SeenScheduled *inventory.Scheduled `json:"seen_scheduled,omitempty"`
	// Knows: RegisterReq.Knows of its last enrolment. InvAt: when its
	// inventory last arrived (an enrolment, or a poll that carried it).
	Knows []string  `json:"knows,omitempty"`
	InvAt time.Time `json:"inventory_at,omitempty"`
	// Addrs: the manager's addresses as the node knows them; nil: an older program, which
	// goes on calling the one of its install command. Calls: the public address that it
	// calls (host:port; "": the manager's own one). See addresses.go.
	Addrs *Addresses `json:"manager_addresses,omitempty"`
	Calls string     `json:"manager_called_at,omitempty"`
	// calls, cameTo: at which address it called this manager's own door last (host:port),
	// and that one's IP where it is this machine's (calledAt). In memory only.
	calls, cameTo string
	// tools, toolsSize: the platform's tools it has in its memory (keptools.go), as it
	// says; the size only while the manager wants them.
	tools     string
	toolsSize int64
	// Power, PowerAt: the source VM's power ("on" | "off") as its own
	// reader last saw it (at the start of a copy: Report.SourcePower, or a
	// look at the source), and when. Kept over a manager restart: the
	// platform's listing is in memory only (srcKnownOff).
	Power   string    `json:"power,omitempty"`
	PowerAt time.Time `json:"power_at,omitempty"`
	// Records: what this source's reader keeps of the platform's own records
	// of writes (transfer.SendResult.Records), as of the last good copy. A
	// doubt about such a record is about the source: it outlives the memo of
	// the copy that found it, the new VM and the migration.
	Records map[string]string `json:"records,omitempty"`
	// SignedIn: how many people are signed in to this Windows, and when the
	// last of them did something there (signedin.go).
	SignedIn *NodePeople `json:"signed_in,omitempty"`
	// OpenFiles: what others have open in this Windows' shared folders (signedin.go).
	OpenFiles *OpenFiles `json:"open_files,omitempty"`
	// UsedBy: how many machines had a connection to this one in the last week, as
	// its agent saw it (talks.go). CallsOut: how many this one calls by habit (calls.go).
	UsedBy   int `json:"used_by,omitempty"`
	CallsOut int `json:"calls,omitempty"`
	// svcOrder: what it was last told about the services stopped on it
	// (svcback.go).
	svcOrder svcOrder
	// removalTold: how often this manager told it again to remove itself
	// (removalAgain). secretHanded: this manager handed it NextSecret.
	removalTold  int
	secretHanded bool
	queue        []Command
	// given: orders that went out with an answer and are not known to have
	// arrived; marks: the node says which order it took last. pollNo counts
	// its polls: only the newest takes orders. runs, runsSaid: the copy its
	// last poll said it runs, and in how many polls in a row (orders.go).
	given  []Command
	marks  bool
	pollNo int64
	cutAt  time.Time // when its last call for work was cut from its end (left)
	// stopped: when its program said, with the end of a copy, that it was told to stop
	// (endedThere); zero once one signs in again. shut: so it was with the program before this one.
	stopped  time.Time
	shut     bool
	runs     *NodeRuns
	runsSaid int
	// record, recordHeard: the session of the record of writes the agent's
	// last poll named, and in how many polls in a row (agentrecord.go).
	record      *string
	recordHeard int
	// statusSeq counts the statuses the node reported (poll): a status
	// newer than a command it was given says what it did about it;
	// takenSeq: statusSeq when it last took commands.
	statusSeq, takenSeq int64
	tookAt              time.Time // when it last took commands
	// written, movedAt: a new VM's last count of the bytes it wrote, and
	// when the manager saw that count move (dataMoved).
	written int64
	movedAt time.Time
	// Rest: when the reader of this source was ended because its migration was
	// finished; nil again when it reports anew (readerrest.go). Of a VM of an HCI
	// that was started to be read: when it was put back (hcisource.go). startedAt: when
	// it last enrolled; woken, wokenErr: when it was last started again for a
	// need, and what was said of a start that failed.
	Rest             *time.Time `json:"reader_ended,omitempty"`
	startedAt, woken time.Time
	wokenErr         string
	// restSoon: that reader was started to shut its VM down only (oldoff.go): it ends
	// again when that is done, not an hour later.
	restSoon bool
	// Booted: when an agent's own machine was started, by its word as it last enrolled
	// (nil: not known). An agent enrols once, at its own start: a manager that was
	// restarted since then has it from its disk. fell: nobody had shut it down before
	// that, as far as is known: its call for work was not cut from its end (cutAt).
	Booted *time.Time `json:"booted,omitempty"`
	fell   bool
	// ending: a source that still ends an earlier copy (sourcewait.go).
	ending    *srcEnding
	wake      chan struct{}
	readers   map[string]string // readersSaid, of the report that begins at readersOf
	readersOf *byte
	// offAt: when the manager itself switched this machine off, or its hcimig
	// said that it was removed (see online).
	offAt  time.Time
	wasOn  bool      // online at the last check (for online/offline events)
	backAt time.Time // when it was, after a silence
}

// Pass records one finished sync.
type Pass struct {
	No      int       `json:"no,omitempty"` // PassNo when it began; 0: before 2026-12-27
	Start   time.Time `json:"start"`
	Seconds float64   `json:"seconds"`
	Final   bool      `json:"final"`
	// FromCopy: no copy was made. The copied system was adapted as it was, to
	// start the new VM from the last good copy (fromcopy.go).
	FromCopy bool `json:"from_copy,omitempty"`
	// GivenUp: a final pass that ended well, and whose cutover a person
	// then gave up with its application group (appgroupcut.go): the new VM
	// was not started and is not started from this copy.
	GivenUp bool `json:"given_up,omitempty"`
	Rehash  bool `json:"rehash,omitempty"` // re-read the new VM's disks (a verify)
	// AtOnce: a person had this copy start at once, or the one that it tries again: the
	// time without copies in which it began does not hold it (copyhours.go).
	AtOnce bool `json:"at_once,omitempty"`
	// LimitMbps: the most that this copy was to send when it began (Mbit/s; 0: no
	// limit). One whose program knows KnowsSpeed may have been told another since.
	LimitMbps int `json:"limit_mbps,omitempty"`
	// Slowed: so many of the seconds went by in waiting for a limit, or in hours in which
	// it all but stood still. A final copy waits for neither (limitFor).
	Slowed float64 `json:"slowed_s,omitempty"`
	// SlowedSent: what it sent in that time, bytes on the wire. The line needs its time for it
	// all the same.
	SlowedSent int64 `json:"slowed_sent,omitempty"`
	// NoRecord: why this pass had no record of the last good copy to go
	// by and compared everything ("" when it had one).
	NoRecord string `json:"no_record,omitempty"`
	// Shadow (a Windows agent's copy): writers | set | volumes, how the
	// volumes were held (ShadowNote.Mode); live: they were not, as ordered
	// (passLive).
	Shadow string `json:"shadow,omitempty"`
	// SourceOff: the source was switched off when this copy read it, and
	// not by hcimig (foundoff.go).
	SourceOff bool `json:"source_off,omitempty"`
	// Way: how the disks came from the source's platform to the reader, where that is not
	// always encrypted. nil: a kind of source where it always is, or not known (readway.go).
	Way *platform.Way `json:"way,omitempty"`
	// Stood: how long the source VM stood still for this copy, by its own log
	// (a running VMware VM; stood.go). nil: not known.
	Stood *platform.Stood `json:"stood,omitempty"`
	// Moment (the final copy of a running machine): which moment of
	// it the copy shows (onemoment.go).
	Moment   *transfer.Moment `json:"moment,omitempty"`
	OK       bool             `json:"ok"`
	Compared int64            `json:"compared"`
	// CompareAll: this pass read and compared every block (no record of
	// what is on the new VM to go by, a verify, or the compare before a
	// cutover). One that is paused or stopped keeps nothing of what it
	// compared: the next pass compares everything again (stop.go).
	CompareAll bool `json:"compare_all,omitempty"`
	// Unchanged: the source had not changed since the last pass and was
	// not read again, only checked (transfer.PassMemo).
	Unchanged bool `json:"unchanged,omitempty"`
	// Written: the whole blocks holding what the source platform reported as
	// written since the last pass, in bytes; WrittenRead: what of them was
	// read, when of some only the written places were (transfer/parts.go; 0:
	// all of it). NotRead: bytes that were not read again because of the
	// report (or because nothing had changed).
	Written     int64 `json:"written,omitempty"`
	WrittenRead int64 `json:"written_read,omitempty"`
	NotRead     int64 `json:"not_read,omitempty"`
	// Named: what the source's record named as written, in bytes (the sum
	// of its areas; Written is the whole blocks holding it). 0: not known
	// (a reader older than release 145).
	Named int64 `json:"named,omitempty"`
	// Checked: bytes that such a pass read to test the report (the check
	// sample). What was read of Written, Checked and NotRead together are the
	// disks that were read that way.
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
	Cutover float64 `json:"cutover_seconds,omitempty"`
	// Held (final pass): seconds the cutover waited for a person before the
	// new VM was started (an address that answered, a hook that did not
	// agree, a source not confirmed off). Not in Cutover; said apart.
	Held float64 `json:"held_seconds,omitempty"`
	// Away (final pass): seconds the machine's users were without it: from
	// when it stopped serving for the cutover (awaySince) to the first word
	// that the new VM's system is up. Waits are in it. 0: not known.
	Away float64 `json:"away_seconds,omitempty"`
	// Ended (final pass): when its cutover ended, the new VM started (or
	// left off as chosen): after the wait for its application group, which
	// Cutover does not count.
	Ended     *time.Time `json:"ended,omitempty"`
	Changed   int64      `json:"changed"`
	Wire      int64      `json:"wire"`
	ReadErrs  int64      `json:"read_errors"`
	Error     string     `json:"error,omitempty"`
	Finalize  string     `json:"finalize_log,omitempty"`
	Finalized bool       `json:"finalized"`
	// Virtio: the guest adaptation proved the guest can start from a
	// VirtIO disk (Linux with the driver in every ramdisk).
	Virtio bool `json:"virtio,omitempty"`
	// VirtioNet: the guest adaptation found the VirtIO network driver in
	// the system (Linux: virtio_net for every kernel; Windows: netkvm
	// installed, or put in to be installed at the first start).
	VirtioNet bool `json:"virtio_net,omitempty"`
	// Displays: the display adapters the kernel that starts has a driver
	// for, as the guest adaptation found them ("qxl,std"; dest.CutoverDisplay).
	Displays string `json:"displays,omitempty"`
	// OwnNIC: without it, the card model the system has a driver of its own
	// for when that is not the e1000 (ownNIC).
	OwnNIC string `json:"own_nic,omitempty"`
	// Tools: the guest adaptation scheduled the platform's guest tools to
	// install themselves at the first start.
	Tools bool `json:"tools,omitempty"`
	// Network: what the guest adaptation did about a Windows system's
	// fixed IP settings, as its RESULT line says ("scheduled (Ethernet0:
	// 192.0.2.10/24 gw 192.0.2.1)", "dhcp (...)", "not-restored (why)",
	// "off (...)"); empty for other systems.
	Network string `json:"network,omitempty"`
	// OldTools: what the guest adaptation said of the OLD platform's guest
	// tools in the copied system (oldtools.go): "none", or one line per
	// product "state|product|version|why"; empty when it said nothing.
	OldTools string `json:"old_tools,omitempty"`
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
	// UnnamedZeros: blocks that differed outside the record and all read as
	// zeros on the source (not called a fault: transfer.ZerosHinter).
	UnnamedZeros int64 `json:"unnamed_zeros,omitempty"`
	// Retry: this pass was automatic try n after a lost connection.
	Retry int `json:"retry,omitempty"`
	// Stopped: the operator stopped this pass (stop.go); not a failure.
	// PersonPaused: that stop was a person's pause (the next copy's first
	// lines say "paused", not "stopped").
	Stopped      bool `json:"stopped,omitempty"`
	PersonPaused bool `json:"person_paused,omitempty"`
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

// PlanMiss: a cutover that was planned, or ordered and had to wait, and did not start
// (Job.PlanMissed).
type PlanMiss struct {
	At   time.Time `json:"at"`   // when it was planned for, or ordered
	Why  string    `json:"why"`  // what it waited for
	When time.Time `json:"when"` // when it was dropped
	// Asked: not planned: a person started it at At, and the copy before
	// its final copy took too long (latecutover.go).
	Asked bool `json:"asked,omitempty"`
	// Group: planned with this application group, not for the machine alone (groupMissed).
	Group string `json:"group,omitempty"`
}

// SourceHold: why the new VM of a cutover was not started (Job.SourceHold).
type SourceHold struct {
	At time.Time `json:"at"`
	// Why: "failed" (the source, or its platform, said the order failed),
	// "silent" (no word in time), "answers" (it said that it goes off, and
	// is still there: srcgone.go), "ran" (it ran after the final copy it
	// had been switched off for: srclook.go), "address" (an address of the
	// source answered on the new VM's own network before its start:
	// addrcheck.go), "adapt" (the copied system will not start on the new
	// VM, or that is not known: adaptcheck.go; Starts "no" or "unknown",
	// Reason says why), "services" (the source has not confirmed that what
	// was stopped on it stays stopped: svcback.go; Reason is what it said).
	Why    string `json:"why"`
	Starts string `json:"starts,omitempty"`
	Reason string `json:"reason,omitempty"`
	// After: what was ordered: shutdown | disconnect (with "address" and
	// "adapt" also keep: what the job does to its source).
	After string `json:"after"`
	// Again: the source can be told again (it is read through its platform,
	// or the hcimig on it still reports).
	Again bool `json:"again,omitempty"`
	// What is known of a source that is waited for (srcgone.go). SameNet:
	// its own card was seen on the new VM's network. Watched: the manager
	// asks its address; Answers: the last answer; QuietSince: it has not
	// answered since; StartsAt: the cutover goes on by itself then, when it
	// stays so. SeenOn: when its platform last said that it runs. Taken:
	// it had fetched the order. Untaken: it had not, and the order was
	// taken back. Lost: the order went out, and nothing says that it got
	// there. TooLate: it is off now, but worked on for too long after
	// the final copy for the cutover to go on by itself.
	SameNet    bool        `json:"same_network,omitempty"`
	Watched    bool        `json:"watched,omitempty"`
	Answers    *AnswerLook `json:"answers,omitempty"`
	QuietSince *time.Time  `json:"quiet_since,omitempty"`
	StartsAt   *time.Time  `json:"starts_at,omitempty"`
	SeenOn     *time.Time  `json:"seen_on,omitempty"`
	Taken      bool        `json:"taken,omitempty"`
	Untaken    bool        `json:"untaken,omitempty"`
	Lost       bool        `json:"lost,omitempty"`
	TooLate    *SrcTooLate `json:"too_late,omitempty"`
	going      bool        // the start of the new VM is under way
	retold     bool        // its source is told again by itself (tellLost)
	// Services: stopped on the source for the final copy, without its word that
	// they stay so. ServicesBack: its agent starts them again then, unless it
	// hears this manager before.
	Services     []string   `json:"services,omitempty"`
	ServicesBack *time.Time `json:"services_back,omitempty"`
	// CardsOff: the new VM can be started with its network cards
	// disconnected. Final: the new VM holds the source as it was then.
	// The rest is for "address" only. A cutover held for it has NOT
	// switched the new VM to its own disk: the boot image still runs in
	// it, so that it can look again.
	// Addrs: who answered. Look: every address that was looked for, as the
	// boot image is told again (addrlook.FormatItems). Looking, LookAt: a
	// look that was ordered again and has not answered yet.
	Addrs    []AddrAnswer `json:"addrs,omitempty"`
	Look     string       `json:"look,omitempty"`
	Looking  string       `json:"looking,omitempty"`
	LookAt   *time.Time   `json:"look_at,omitempty"`
	CardsOff bool         `json:"cards_off,omitempty"`
	Final    *time.Time   `json:"final,omitempty"`
	// SrcSeen: a look of this hold saw a card of the source itself answer,
	// so the source's own network is one the look sees (addrcheck.go
	// lookUnseen).
	SrcSeen bool `json:"source_seen,omitempty"`
	// Chosen: the IP settings that were chosen for the new VM when a cutover was held before
	// the switch: its system has them. Later: others were chosen since, which only another
	// try of the cutover sets (newaddr.go).
	Chosen *string `json:"chosen,omitempty"`
	Later  bool    `json:"later,omitempty"`
}

// AddrAnswer is one address of the source that answered on the new VM's
// network when the boot image asked for it (SourceHold.Addrs).
type AddrAnswer struct {
	IP  string `json:"ip"`
	MAC string `json:"mac"`
	// Card: the new VM's card it answered on, by the boot image's name.
	Card string `json:"card,omitempty"`
	// Source: the MAC address is one of the source's own cards (the
	// source itself is still on that network); else another machine.
	Source bool `json:"source,omitempty"`
	// Outside: it is no card of the source, whose system no hcimig runs in: only its
	// cards are known, and not the address of a bridge that its system has on one.
	Outside bool `json:"outside,omitempty"`
	// Lease: the source has the address from DHCP, and what that means for
	// the new VM (addrlook.LeaseSame: it would be given the same one).
	Lease string `json:"lease,omitempty"`
	// Taken: the address goes from one server to another, and that one (By, as
	// far as it is known) has taken over the work of the source with a copy of
	// its data (standin.go).
	Taken bool   `json:"taken,omitempty"`
	By    string `json:"by,omitempty"`
}

// errSourceHeld: startDestination did not start the new VM (Job.SourceHold).
var errSourceHeld = errors.New("the source is not confirmed off: the new VM was not started")

type Job struct {
	ID string `json:"id"`
	// Account: the named account that created it ("" = admin); acct: that
	// account while the job is being created (scope checks).
	Account string `json:"account,omitempty"`
	acct    *Account
	// cutoverNow: a cutover is being started (collectorgate.go).
	cutoverNow bool
	// movedTold: the connection that has this job's VM now and that its
	// account may not use, once the log says so (vmmoved.go).
	movedTold string
	// What a copy that was ordered waits for, since when. Kept over a
	// restart: a person's order. SourceWait: its source to be free, which
	// still ends an earlier one, or updates itself (sourcewait.go);
	// CollectorWait: its collector's update (collectorgate.go); ReaderWait:
	// its reader, which its host or collector was asked to start again
	// (readerback.go).
	SourceWait    *time.Time `json:"source_wait,omitempty"`
	CollectorWait *time.Time `json:"collector_wait,omitempty"`
	ReaderWait    *time.Time `json:"reader_wait,omitempty"`
	// zone: the time zone of whoever asked for it (its name, timezone.go).
	zone *time.Location
	// progAt, progGap: the last progress report of the running pass and
	// the longest pause between two (passwatch.go).
	progAt  time.Time
	progGap time.Duration
	// progPass: the pass the report in Progress was for.
	progPass int
	// leftAt: the samples the time left is reckoned from, of pass leftPass
	// (timeleft.go).
	leftAt     []leftSample
	leftPass   int
	Name       string   `json:"name"`
	SourceNode string   `json:"source_node"`
	Disks      []string `json:"disks,omitempty"` // empty = all fixed disks
	// EmptyDisks: those of the new VM's disks that it gets new and empty: no copy reads
	// them (emptydisks.go). Disks names them too. EmptyAs: how the reader described them
	// at the last good copy. EmptyNeeded: those of them that the system needs, and why.
	// DisksToCome: disks that were among them until after the last good copy: the next
	// one is their first.
	EmptyDisks  []string             `json:"empty_disks,omitempty"`
	EmptyAs     []inventory.Disk     `json:"empty_as,omitempty"`
	EmptyNeeded []inventory.DiskNeed `json:"empty_needed,omitempty"`
	DisksToCome []string             `json:"disks_to_come,omitempty"`
	WrittenOver []WrittenOver        `json:"written_over,omitempty"`
	Destination string               `json:"destination"` // name of a configured destination
	Params      map[string]string    `json:"params,omitempty"`
	Token       string               `json:"token,omitempty"`
	Path        string               `json:"path"` // auto | direct | relay
	IntervalMin int                  `json:"interval_min"`
	KeepMAC     bool                 `json:"keep_mac"`
	// KeepUUID: the new VM gets the hardware id (BIOS UUID) of its source (hwid.go).
	// UUIDLeft: why it has another one all the same ("": it has it, or nothing was
	// done about it yet).
	KeepUUID bool   `json:"keep_uuid,omitempty"`
	UUIDLeft string `json:"uuid_left,omitempty"`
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
	PlainIDs map[string]string `json:"plain_ids,omitempty"`
	// DiskPlaces: each disk's name in this migration and what stays with it;
	// LeftPlaces: the same of the disks it leaves out (Command.DiskPlaces).
	DiskPlaces  map[string]string `json:"disk_places,omitempty"`
	LeftPlaces  map[string]string `json:"left_places,omitempty"`
	Freeze      bool              `json:"freeze"`          // quiesce the source for the final pass
	ShutdownSrc bool              `json:"shutdown_source"` // power the source off after cutover (kept in step with SourceAfter)
	// SrcOffFirst: the reader of this cutover's final copy shut the source
	// down before reading it (shutfirst.go).
	SrcOffFirst bool `json:"source_off_first,omitempty"`
	// StartOrdered: when the start of the new VM was given to the platform,
	// kept until its answer is in the record: found again after a restart
	// of the manager, it is not known whether the new VM runs (startlook.go).
	StartOrdered *time.Time `json:"start_ordered,omitempty"`
	// StartRefused: why the platform did not start the new VM at the end of
	// a cutover, which waits for a person since (startlook.go).
	StartRefused string `json:"start_refused,omitempty"`
	// StartBack: its source was started outside hcimig since, and the new VM
	// was ordered off, so that this start does not come late, or runs already
	// and was left as it is (startback.go).
	StartBack    bool `json:"start_back,omitempty"`
	startAsking  bool // the platform is being asked
	startAskedAt time.Time
	startWhy     string    // why it is not known yet, as last said
	giveUpAsked  time.Time // a person gave up, and the platform did not say whether the new VM runs (refusedRuns)
	// SrcNetOffFirst: the reader of this cutover's final copy took the
	// source off the network before reading it; SrcNetCards are the cards
	// it disconnected and how they were, kept to connect exactly those
	// again when the cutover does not happen (shutfirst.go).
	SrcNetOffFirst bool      `json:"source_net_off_first,omitempty"`
	SrcNetCards    []NetCard `json:"source_net_cards,omitempty"`
	// SrcPaused: the final copy ended and the source's writes are still
	// paused, until it is taken off the network (pausehold.go).
	SrcPaused  bool `json:"source_paused,omitempty"`
	pauseAsked bool // the final copy running now was ordered with HoldPause
	takenUp    bool // the pass running now was given up before (resumeLost), or its source is not known to be off still (releaseAfterRun)
	// refusedPass: the copy, plus one, that the relay refused last (refusedCopy).
	refusedPass int
	vmAfter     *vmAfter // see strayCopy
	// endSince: since when the reader of a final copy that was given up is
	// heard again (endComes).
	endSince time.Time
	// cutAtStart: its cutover was under way when this manager was started:
	// what the start made of it nobody has been told (notify.go).
	cutAtStart bool
	// wrongs: how often something went wrong with it since this manager was
	// started. More of them is news, whatever its state is (notifyWatch).
	wrongs int
	// SrcNetShut: since when the network of this Windows source is shut for
	// everything but hcimig, for the cutover that runs (netshut.go).
	SrcNetShut *time.Time `json:"source_net_shut_since,omitempty"`
	// SrcNetKeep: it was ordered off with it shut, which it stays until then.
	SrcNetKeep bool `json:"source_net_shut_until_off,omitempty"`
	// SrcNetStays: told to shut down, its agent said that the network stays shut
	// also while Windows ends its programs and services (netEnds).
	SrcNetStays bool `json:"source_net_stays_shut,omitempty"`
	// PauseHoldBy, PauseHoldAt: who set the job's pause_hold, and when (a
	// person's choice; hcimig's preselection has none: pausehold.go).
	PauseHoldBy string     `json:"pause_hold_by,omitempty"`
	PauseHoldAt *time.Time `json:"pause_hold_at,omitempty"`
	// WritesPaused: since when the source's writes are paused for the
	// final copy, while they are (the source's word: its step
	// source.freeze); nil when they go on.
	WritesPaused *time.Time `json:"writes_paused_since,omitempty"`
	// FinalMoment: when the last final copy's view of the source was taken
	// (its writes paused, its shadow copy or snapshot made), on the
	// source's word. FinalLetGo: when its writes went on again after that
	// copy. RanOn: how long the source ran on after its final copy before
	// it went off (moments.go).
	FinalMoment *time.Time `json:"final_moment,omitempty"`
	FinalLetGo  *time.Time `json:"final_let_go,omitempty"`
	RanOn       *RanOn     `json:"source_ran_on,omitempty"`
	// SrcServices: the services the source was told to stop before this
	// cutover's final copy, until they are dealt with (started again when
	// the cutover did not happen, left stopped when it did); SrcSvcStopped:
	// what the source said it stopped, dependents included (winsource.go).
	SrcServices   []string `json:"source_services,omitempty"`
	SrcSvcStopped []string `json:"source_services_stopped,omitempty"`
	// SvcDownAt: when the source began to stop them, on its word: its users
	// are without the machine from then on (awaySince).
	SvcDownAt    *time.Time `json:"services_down_at,omitempty"`
	srcSvcWarned bool       // said once that they cannot be started again now
	srcSvcAsked  svcOrder   // the order to start them, until it is answered
	srcSvcSilent bool       // said once that the source never said what it stopped
	// SrcSvcAgain: why they run again since the final copy, before the new VM
	// was started: it is not started from that copy (servicesRanAgain).
	SrcSvcAgain string `json:"source_services_again,omitempty"`
	srcSvcTold  bool   // a person who wanted to start it was told so, or that the source worked on (sourceWentOn)
	// SrcSvcStay: whether the source leaves them stopped also when it does not
	// hear this manager any more: "" (not told so since the final copy), "asked",
	// "said" (it has confirmed). svcAskWhy: why it could not. SvcUnsure: the new VM
	// was started without that word.
	SrcSvcStay string     `json:"source_services_stay,omitempty"`
	SvcUnsure  *SvcUnsure `json:"services_unsure,omitempty"`
	svcAskWhy  string
	// The question whether they are stopped still (servicesFresh), until it
	// is answered.
	svcLookID string
	svcLookAt time.Time
	// SrcSvcHeard: the source said what it stopped. A final copy that ends
	// without that word (an agent older than the setting) is a warning.
	SrcSvcHeard bool `json:"source_services_heard,omitempty"`
	// SvcLeftStopped: after the cutover, the services that stay stopped on
	// the source (for the machine's page and the report).
	SvcLeftStopped []string `json:"services_left_stopped,omitempty"`
	// SvcFinalHeard: after the cutover, the source had said what it stopped
	// before the final copy (SrcSvcHeard is cleared when the job is done;
	// the report still says what was stopped: the lab, 2026-12-11).
	SvcFinalHeard bool `json:"services_final_heard,omitempty"`
	// Shadow: how a Windows agent held the volumes for the last copy
	// (winsource.go). nil for every other source.
	Shadow *ShadowNote `json:"shadow,omitempty"`
	// Versions: the earlier states of its files that this Windows keeps for its
	// users, as its agent found them at the last copy that is not a final one. They
	// stay on the source. nil: there are none, or it is not known.
	Versions *inventory.Versions `json:"versions,omitempty"`
	// ShadowLive: the last regular copy of a Windows agent read volumes
	// while Windows ran, without a shadow copy (shadowlive.go): a cutover
	// is refused on it unless a person accepted it (accept-live).
	ShadowLive *ShadowLive `json:"shadow_live,omitempty"`
	// OneMoment: a final copy of this running machine would not show it as it
	// was at one moment, or the last one did not (onemoment.go).
	OneMoment *MomentNote `json:"one_moment,omitempty"`
	// StayBehind: a person's word that disks no copy of this machine has
	// stay behind on purpose; without it a cutover is refused (staybehind.go).
	StayBehind *StayNote `json:"stay_behind,omitempty"`
	// SourceAfter is what a person chose for the source at cutover: "keep"
	// (nothing is done to it), "disconnect" (its network cards are disabled:
	// it keeps running, off the network, and nothing is unplugged), or
	// "shutdown". Empty: nobody chose; nothing is done to the source, and
	// the console asks before a cutover. Never chosen by hcimig itself: the
	// source is a production machine.
	SourceAfter string `json:"source_after,omitempty"`
	StartDest   bool   `json:"start_destination"` // boot the new VM after cutover
	// OffStaysOff: asked when the machine is added, with StartDest: the new VM of one that
	// is switched off then is left off too (foundoff.go). FoundOff: it is, for that reason.
	OffStaysOff bool      `json:"off_stays_off,omitempty"`
	FoundOff    *FoundOff `json:"source_found_off,omitempty"`
	LimitMbps   int       `json:"limit_mbps"`
	// Times: how fast its copies go, and when, where LimitMbps or the setting
	// copy_priority does not say it all (timesfor.go). Read through times().
	Times      *Times `json:"times,omitempty"`
	NoCompress bool   `json:"no_compress"`
	// KeepAgent: leave the agent on the source after cutover. By default it
	// is removed there (before the source is shut down) and its copy is
	// removed from the new VM during the guest adaptation.
	KeepAgent bool `json:"keep_agent,omitempty"`
	// Guest: what the guest adaptation removed of the agent's copy.
	Guest *GuestCleanup `json:"guest_cleanup,omitempty"`
	// AutoStart: the person chose "Save and start": the new VM is created
	// without a further click, and the first copy starts when it reports in.
	AutoStart bool `json:"auto_start,omitempty"`
	// FirstCopyAt: the first copy begins then, not before (copyhours.go): it is
	// ordered as soon as the new VM is there. Gone once that copy began.
	FirstCopyAt *time.Time `json:"first_copy_at,omitempty"`
	// FastestMbps: the most that one of its copies sent in a minute; 0: none ran for so long.
	// It is kept here because only the last copies are (unslowed).
	FastestMbps float64 `json:"fastest_mbps,omitempty"`
	// Hourly: what changed on the source in each hour of the last two weeks (cutovertime.go).
	Hourly *Hourly `json:"hourly,omitempty"`
	// Creating: since when the new VM of a machine without AutoStart is being
	// created on a person's order (provision). Set until the VM is there or its
	// creation has failed: what cuts it or lets it wait does not end the order
	// (create.go).
	Creating    *time.Time `json:"creating,omitempty"`
	autoRunning bool       // the creation of the VM is under way
	// QueuedAt: a copy was asked for while another machine was being
	// copied from the same platform host: it waits its turn and starts by
	// itself (queue.go). QueuedBehind names the machine it waits for.
	QueuedAt     *time.Time `json:"queued_at,omitempty"`
	QueuedBehind string     `json:"queued_behind,omitempty"`
	// WaitFrom: when this wait began, where that is not QueuedAt: a copy
	// the manager paused keeps its old place in the line (QueuedAt: when
	// it started running), but it has waited only since the pause (the
	// lab, release 144: "its turn came after 37m28s" counted 20 minutes of
	// its own running). nil: QueuedAt.
	WaitFrom *time.Time `json:"wait_from,omitempty"`
	skipTurn bool       // an automatic retry goes on with a copy that had its turn
	awayAt   time.Time  // when it was last asked what keeps its machine away (whyAway),
	awayWhy  string     // what that was,
	awayAsks bool       // and that it needs a person
	anewAt   time.Time  // when a copy that nobody had begun was last ordered anew (orderAnew)
	// AheadOfLine: a person wants this one copy now, before those of other
	// machines that wait: it does not stand in the line. Until it starts.
	AheadOfLine bool      `json:"ahead_of_line,omitempty"`
	soonerAt    time.Time // the last try made sooner for a planned cutover (trySooner)
	// QueueFor: what the machine waits its turn for (a host, a datastore, a
	// site, all copies of this manager, a time for its copies, or
	// the creation of new VMs on a destination); QueuePos of QueueLen: its place
	// in that line, 1 first.
	// Adopt: managers this one took this machine over from (identity.go).
	Adopt []string `json:"adopt,omitempty"`
	// Origin: where the source comes from, refreshed by each listing of its
	// connection and kept when the source is gone; SourceRef: its VM on
	// that connection.
	Origin    *Origin `json:"origin,omitempty"`
	SourceRef string  `json:"source_ref,omitempty"`
	// Wave: the wave this machine is in ("" none).
	Wave string `json:"wave,omitempty"`
	// Check: the check after the cutover (aftercheck.go): whether the new
	// system came up with its addresses, per statement. Nil until the
	// cutover started the new VM.
	Check *AfterCheck `json:"check,omitempty"`
	// Marks: follow-ups of the migration report that a person ticked off
	// (reportmarks.go). A new cutover begins without them.
	Marks []PointMark `json:"marks,omitempty"`
	// AnswerBefore: the look at the source's address when the cutover
	// started, which the check after it compares with. Back: a person went
	// back after this machine's cutover (goback.go).
	AnswerBefore *AnswerLook `json:"answer_before,omitempty"`
	Back         *WentBack   `json:"back,omitempty"`
	// AnswerBetween: who answered at that address right before the new VM
	// could: not the new VM (stranger.go). between: such a look is being made.
	AnswerBetween *AnswerLook `json:"answer_between,omitempty"`
	between       *AnswerLook
	// ServesUDP: what the source had open by UDP when its cutover started, and
	// what is known of it on the new VM (servesudp.go). Users: of the machines that
	// used the source, how many have come back (users.go). Calls: of those that it
	// called itself, how many the new VM has reached (calls.go). NewLook: the program
	// in the new system that says all this (newlook.go). NewClock: what its clock
	// showed (newclock.go). Desk: programs that ran at the desktop of somebody who was
	// signed in to the source, and which of them run on the new VM (deskprograms.go).
	// NewServices: which services of the source do not run there (ownservices.go).
	// Activation: what the Windows of the new VM says of its licence (activation.go).
	// NewDrives: the drives of the source, and which of them it has (newdrives.go).
	ServesUDP   *ServesUDP         `json:"serves_udp,omitempty"`
	Users       *UsersBack         `json:"users,omitempty"`
	Calls       *UsersBack         `json:"calls,omitempty"`
	NewLook     *NewLook           `json:"new_look,omitempty"`
	NewClock    *NewClock          `json:"new_clock,omitempty"`
	Desk        *DeskPrograms      `json:"desk,omitempty"`
	NewServices *NewServices       `json:"new_services,omitempty"`
	NewDrives   *NewDrives         `json:"new_drives,omitempty"`
	Activation  *WindowsActivation `json:"activation,omitempty"`
	KernelsLeft *KernelsLeft       `json:"kernels_left,omitempty"`
	// OldFetches: the source fetches from others by habit (oldworks.go).
	OldFetches bool `json:"old_fetches,omitempty"`
	// WebLook: the web sites of the source, asked for by name before the cutover and
	// after it (websites.go).
	WebLook *WebLook `json:"web_look,omitempty"`
	// portsBack: the ports that accepted since the start of the new VM; they
	// are not asked again before the last look. looksFrom: from when the times
	// of the looks count, when not from the start of the new VM.
	portsBack []AnswerPort
	looksFrom time.Time
	answersAt string // the address of the new VM that answered the last look
	// What the cutover did and found, kept after its end (round 140, lab
	// 2026-12-10). OffBeforeFinal: the source was shut down ("off") or taken
	// off the network ("net-off") before the final copy; SrcOffFirst and
	// SrcNetOffFirst are cleared when the cutover ends, this stays until the
	// next cutover starts (the hand-off record and the report read it).
	// SrcAddrsCut: the source's addresses, card by card, when the cutover
	// started: the check after it and the report compare with these, not
	// with what the source has now (it may have been given another address
	// while the cutover waited). SrcMachineID: the source's machine identity
	// then (inventory.Machine.MachineID).
	OffBeforeFinal string `json:"source_before_final,omitempty"`
	// SrcOffFinal: the final copy of this cutover was taken with the source
	// shut down ("off") or off the network ("net-off") by its reader
	// (shutfirst.go srcRanAgain).
	SrcOffFinal string `json:"source_off_for_final,omitempty"`
	// SrcOnForFinal: the last try of the final copy read a source at work,
	// although an earlier try had taken it off (sourceOffSaid).
	SrcOnForFinal bool `json:"source_on_for_final,omitempty"`
	// SrcWasOff: SrcOffFinal is "off" because the source was off already
	// when the final copy was to shut it down: hcimig did not shut it down
	// and never starts it, but it is looked at as one hcimig shut down
	// (srclook.go). Until the next cutover starts.
	SrcWasOff bool `json:"source_was_off,omitempty"`
	// CutAfter: what was chosen for the source when this cutover's order to
	// the source was given (sourceOff), kept as it was then: the setting may
	// be changed afterwards for the next cutover. CutSrc: what that order
	// did to the source: "off" (shut down, before the final copy or at that
	// order), "net-off" (taken off the network), "was-off" (off already, not
	// by hcimig), "" (nothing, or not given yet). A held cutover that is
	// given up puts the source back from these (heldSourceBack). Until the
	// next cutover starts.
	CutAfter string `json:"source_after_at_cutover,omitempty"`
	CutSrc   string `json:"source_by_cutover,omitempty"`
	// GivenUpSwitched: a cutover was given up after its new VM had been
	// switched to its own disk, and the new VM has not been restarted from
	// the hcimig image since: no copy can reach it until it is.
	GivenUpSwitched bool `json:"given_up_switched,omitempty"`
	// ImageAgain: when that restart is tried again, and how often it was
	// (startback.go).
	ImageAgain *time.Time `json:"image_again,omitempty"`
	ImageTries int        `json:"image_tries,omitempty"`
	// SrcOffSaid: when the reader said it shut the source down (or took it
	// off the network) before this cutover's final copy. SrcStarted: the
	// source was seen running (or on the network) again since, started
	// outside hcimig (srclook.go). srcLookID, srcLookCh: the question asked
	// last and where its answer goes; srcWatchAt: when the watch of a
	// waiting cutover asked last; srcLooked: the platform's last answer
	// that the source is still off, taken for this cutover; srcLookUnsure:
	// it could not be confirmed (why) and a person let the cutover go on.
	SrcOffSaid *time.Time  `json:"source_off_said,omitempty"`
	SrcStarted *SrcStarted `json:"source_started_outside,omitempty"`
	// SrcBackAsk: the reader was told to put the source back for a
	// cutover that did not happen and has not answered yet (goback.go).
	SrcBackAsk *SrcBackAsk `json:"source_back_asked,omitempty"`
	// SrcDown: the source is still off after a cutover that did not happen,
	// and a person should know. SrcOffOrder: the source was told to go off
	// before the final copy and its reader has not said whether it did
	// (srcback.go).
	SrcDown     *SrcDown     `json:"source_down,omitempty"`
	SrcOffOrder *SrcOffOrder `json:"source_off_order,omitempty"`
	// SrcShutting: the source was told to shut down and is still on. SrcCut: it did
	// not shut down for this cutover, its power was cut; until the next cutover
	// starts (offwait.go).
	SrcShutting *SrcShutting `json:"source_shutting,omitempty"`
	SrcCut      *PowerCut    `json:"source_power_cut,omitempty"`
	// OtherStart: the new VM starts with BIOS and the system copied to it with UEFI,
	// or the other way round (otherstart.go).
	OtherStart *OtherStart `json:"other_start,omitempty"`
	// BitLockerAgent: the BitLocker volumes the agent inside Windows reads
	// decrypted ("<disk> (BitLocker, partition 2)"), from the inventory
	// the pre-check reads, kept when the job is made and at its final
	// copy: the new VM's copies of them are not encrypted (bitlockerLine).
	BitLockerAgent []string `json:"bitlocker_agent,omitempty"`
	srcLookID      string
	srcLookCh      chan *SourceLook
	srcWatchAt     time.Time
	srcLooked      *SourceLook
	srcLookUnsure  string
	SrcAddrsCut    [][]string `json:"source_addrs_at_cutover,omitempty"`
	// NewAddrs: the addresses a person chose for the new VM, card by card; nil:
	// nobody chose anything. OtherNet: its cards that are on another network than the
	// source's. netLook: that is being looked at (newaddr.go).
	NewAddrs []CardAddress `json:"new_addrs,omitempty"`
	OtherNet []OtherNet    `json:"other_net,omitempty"`
	netLook  *netLook
	// AddrsTold: for each card the addresses that starts from the last copy were told to set,
	// the newest first. The copied system can have one of them until the source is read again.
	AddrsTold [][]string `json:"new_addrs_told,omitempty"`
	// AddrAhead: who has an address that the new VM is to get, as it saw that long before
	// the cutover (addrahead.go). aheadLook: it was asked; aheadNext: not again before;
	// aheadSoon: all the same, at once.
	AddrAhead    *AddrAhead `json:"addr_ahead,omitempty"`
	aheadLook    *aheadLook
	aheadNext    time.Time
	aheadSoon    bool
	SrcMachineID string `json:"source_machine_id,omitempty"`
	// AgentLater: hcimig is removed from a source that is kept only when
	// the cutover is over (cutoverDone): a cutover that waits for a person
	// keeps it there, to look again, copy again or be gone back from.
	AgentLater bool `json:"agent_removal_later,omitempty"`
	// AddrSrcSeen: the look before the start found the source's own card
	// answering, and the cutover takes the source off itself: whether its
	// addresses were free when the new VM started rests on the source's
	// word that it went off (nothing looked again).
	AddrSrcSeen bool `json:"addr_source_seen,omitempty"`
	// StartedAnyway: a person started the new VM although the source's
	// address answered on its network ("start" or "cards-off"), or although
	// its copied system may not start ("adapt"): the check after the
	// cutover keeps it as a row that needs a look.
	StartedAnyway string `json:"started_anyway,omitempty"`
	// Whether the source is off, when no platform says so (srcgone.go).
	// NetApart: the source and the new VM are on networks that do not
	// meet ("look", "tenant"; "address": the new VM has another one; "" not known). SrcWaitSince: the cutover
	// waits for the source to go off since then, the new VM not started.
	// SrcUnsure: the new VM was started without knowing that the source is
	// off. VMCardsOff: hcimig disconnected the new VM's network cards.
	NetApart     string     `json:"net_apart,omitempty"`
	SrcWaitSince *time.Time `json:"source_wait_since,omitempty"`
	SrcUnsure    *SrcUnsure `json:"source_unsure,omitempty"`
	// Old: what became of the source after the cutover: off, on again, or shut down
	// by a person's order (oldback.go, oldoff.go).
	Old *OldMachine `json:"old_vm,omitempty"`
	// FromCopy: the new VM was started from the last copy that ended well,
	// without a final one: the source is gone, or cannot be read any more
	// (fromcopy.go).
	FromCopy   *FromCopy   `json:"from_copy,omitempty"`
	VMCardsOff *VMCardsOff `json:"vm_cards_off,omitempty"`
	offWatch   *offWatch
	srcToldAt  time.Time // when the source was told to go off
	// Plan: what a list of machines a person imported says about this
	// machine beyond its wave and target (plan.go).
	Plan *JobPlan `json:"plan,omitempty"`
	// AppGroup: the application group this machine is in ("" none), and
	// AppTier its place in the group's start order, 1 first (appgroup.go).
	// GroupWait: the machine's part of its group's cutover is ready (final
	// copy, adaptation, switch to its own disk) and its new VM waits, not
	// started, for the rest of the group (appgroupcut.go).
	AppGroup  string     `json:"app_group,omitempty"`
	AppTier   int        `json:"app_tier,omitempty"`
	GroupWait *GroupWait `json:"group_wait,omitempty"`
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
	// RoomWait: the figures behind "waits for room" in Detail, for a page
	// to say it in its own language (create.go). Of use only while Detail
	// says so.
	RoomWait *RoomWait `json:"room_wait,omitempty"`
	// ImageUp: its new VM waits for the upload of the boot image (imageup.go).
	ImageUp *ImageUp `json:"image_up,omitempty"`
	// Store: the datastore the platform named when the room for the new VM
	// was looked at, just before it was created (create.go, storeOf).
	Store string `json:"store,omitempty"`
	// reimagedFor: the manager build for which the new VM was last
	// restarted from the boot image (reimage.go).
	reimagedFor string
	// movedFor: the change of this manager's address for which its new VM was restarted
	// (lostVMTick).
	movedFor time.Time
	// ProvisionedAt: when the manager created and started the new VM;
	// ReportInSec: how long that VM then took to report in (0: not measured).
	ProvisionedAt *time.Time `json:"provisioned_at,omitempty"`
	// HalfMadeVM: the platform's id of a VM whose creation failed half way
	// (the platform may keep it); cleared when a creation works.
	HalfMadeVM string `json:"half_made_vm,omitempty"`
	// SourceLeft: what a copy could not remove from the source VM
	// (srcleft.go); nil: nothing.
	SourceLeft *SourceLeft `json:"source_left,omitempty"`
	// LeftAgain: what the source is looked at for once more (srcleft.go).
	LeftAgain *LeftAgain `json:"left_again,omitempty"`
	// HostClock: the clock of the source VM's host as the last first copy
	// found it wrong, and a person's word on it (hostclock.go).
	HostClock *HostClock `json:"host_clock,omitempty"`
	// AskedVM: the new VM asked for of the platform, from before the order
	// until its end is known (askedvm.go).
	AskedVM *AskedVM `json:"asked_vm,omitempty"`
	// lateWarned: the warning that the new VM has not reported in was given.
	lateWarned  bool
	ReportInSec float64 `json:"report_in_seconds,omitempty"`
	// AdaptSec: how long the new VM took to adapt the copied system at the
	// cutover (its "finalize" step).
	AdaptSec float64 `json:"adapt_seconds,omitempty"`
	// copySaid: when the agent on its new VM was last said to be refused.
	copySaid time.Time
	// srcOffAt: when the source's reader said its shutdown of the source
	// ended (srcOffOK: the source is off). Read by the cutover, which starts
	// the new VM then.
	srcOffAt time.Time
	srcOffOK bool
	// oldShut: when the source went off, or was told to, by an order after the
	// cutover that a person then went back on (oldoff.go).
	oldShut time.Time
	// srcShutUntil: until when the reader may still be shutting the source
	// down before its final copy (shutfirst.go); not persisted.
	srcShutUntil time.Time
	lookFirst    *lookFirst // the look at the source that what ends its service waits for
	srcOffLate   bool       // the new VM was started before the reader's word came
	// offTold: when the wait at the source's shutdown began that somebody was told
	// of (offHour).
	offTold time.Time
	// srcOffIn: an agent said its computer shuts down this long after
	// srcOffAt (0: it did not say).
	srcOffIn time.Duration
	// The check after the cutover: when the next look at the address is
	// due, a look under way, the platform being asked whether the VM runs.
	checkNext                 time.Time
	checkLooking, checkAsking bool
	offNext                   time.Time // the same of a new VM that was found off (offTick)
	udpNext                   time.Time // the same of the UDP ports (servesTick)
	udpAsking                 bool
	webNext                   time.Time // the same of the web sites (webTick)
	webPause                  time.Duration
	webAsking                 bool
	// srcOffHeld: the source went off with its pause of writes kept: what
	// its agent names is the moment its cards go down, also for a shutdown.
	srcOffHeld bool
	// cardsOff: a person chose, for a cutover that waited because an
	// address of the source answered, to start the new VM with its network
	// cards disconnected (addrcheck.go): read at the switch to its disk.
	cardsOff bool
	// addrClear: the look the manager ordered again found nobody: the
	// cutover that waited may go on without a person's word.
	addrClear bool
	// startAfter: what a person has to do before they start the new VM: the look
	// before the start found another machine at the source's address.
	startAfter string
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
	Test *TestRun `json:"test,omitempty"`
	// LeftCopies: deleted VMs with a copy of this machine that may still lie in the
	// platform's recycle bin (copiesleft.go).
	LeftCopies []LeftCopy `json:"left_copies,omitempty"`

	Receiver string             `json:"receiver,omitempty"`
	Progress *transfer.Progress `json:"progress,omitempty"`
	// CPUBound: the running copy is held back by the sending machine's
	// CPU (cpuwatch.go).
	CPUBound *CPUBound `json:"cpu_bound,omitempty"`
	Passes   []Pass    `json:"passes,omitempty"`
	NextSync time.Time `json:"next_sync,omitempty"`
	// Daily: why this machine is copied once a day and not as often as was set
	// (stood.go).
	Daily *Daily `json:"daily,omitempty"`
	// NetSaid: what the check before starting says of the networks that are chosen now
	// (netcarry.go); nil: nothing was ever said of them. The log has what was said before.
	NetSaid *[]string `json:"net_said,omitempty"`
	// Log: the last logTail lines (the whole log is joblogs/<id>.jsonl,
	// joblog.go; state.json does not carry it).
	Log []string `json:"log,omitempty"`
	// EncSaid: per disk, the source's word on its encryption that the
	// record said last (encryptedSeen): a word that comes back after
	// another is said again, the same word again is not.
	EncSaid map[string]string `json:"enc_said,omitempty"`
	logNew  []string          // lines not written to the log file yet
	logN    int               // lines logged in all (the event stream's change mark)
	Created time.Time         `json:"created"`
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
	// RetryWhy: "" a network failure; "silent": the source's SCP did not
	// answer (held.go); "space": the source datastore was
	// short of free space; "held": another program was at work on the source
	// (held.go: other waits, other words); "away": a PC that does not report
	// in (away.go).
	RetryWhy string `json:"retry_why,omitempty"`
	// PCFell: how often in a row this machine went down in the middle of its copy
	// (wentDown).
	PCFell *PCFell `json:"pc_fell,omitempty"`
	// FinalTries: the tries this cutover's final copy had had when a copy
	// came before it once more (retryFromTheCopy), and what they waited for
	// (RetryWhy). They count on from there.
	FinalTries int    `json:"final_tries,omitempty"`
	FinalWhy   string `json:"final_why,omitempty"`
	// FinalID: the final pass running or last run (Command.FinalID).
	FinalID string `json:"final_id,omitempty"`
	// Unreadable: source ranges a copy could not read (they would be zeros
	// on the new VM). A cutover is refused on them unless an operator chose
	// to go on (accept-unreadable).
	Unreadable *UnreadableNote `json:"unreadable,omitempty"`
	// GuestRoles: what the machine is used for where that decides how it
	// may be migrated (a domain controller, a database server: roles.go).
	// nil: not looked at yet. RolesSaid: the roles whose line is already in
	// the check before starting. RoleAck: a person's word to cut over a
	// domain controller as it is (accept-role).
	GuestRoles *GuestRoles `json:"guest_roles,omitempty"`
	RolesSaid  []string    `json:"roles_said,omitempty"`
	RoleAck    *RoleAck    `json:"role_ack,omitempty"`
	// Attached: what hangs on the source and does not come along with the copy, as
	// its source said last before the cutover (attached.go). AttachedSaid: those whose
	// line is in the check before starting.
	Attached     []inventory.Attached `json:"attached,omitempty"`
	AttachedSaid []string             `json:"attached_said,omitempty"`
	// StandIns: who takes over from the source while it is off, as it said last before
	// the cutover (standin.go).
	StandIns []inventory.StandIn `json:"stand_ins,omitempty"`
	// PairJobs: the jobs of the machines that its source took turns with when the
	// cutover began. PairWait: the one that its cutover waits for now (pairs.go).
	PairJobs []string  `json:"pair_jobs,omitempty"`
	PairWait *PairWait `json:"-"`
	// SameNode: its new VM runs on one node with that of one of these machines. nodeAsk:
	// when the platform is asked about it next (pairnode.go).
	SameNode *SameNode `json:"same_node,omitempty"`
	nodeAsk  time.Time
	// ApartSaid: the check before starting says how far the new VM is from the source
	// (farnewvm.go).
	ApartSaid bool `json:"apart_said,omitempty"`
	// CallsSaid: for which address of the new VM the same check says whom the machine
	// calls (callsahead.go).
	CallsSaid string `json:"calls_said,omitempty"`
	// RolesBlind: the look at the copied disks could not read the system,
	// because its volume is encrypted (what is encrypted, as the look or
	// the source said it): what the machine runs is not known, and no rule
	// for such machines was applied (roles.go, rolesBlindLine).
	RolesBlind string `json:"roles_blind,omitempty"`
	// NamedMAC: the MAC address of one of the source's cards, as the settings of a
	// system that hcimig does not know name it (notadapted.go).
	NamedMAC *inventory.NamedMAC `json:"named_mac,omitempty"`
	// NoSystem: a look at the copied disks recognised no Linux or Windows on
	// them, and no encryption either: nothing will be adapted at the cutover
	// (notadapted.go).
	NoSystem bool   `json:"no_system,omitempty"`
	lookSeen string // the time of the new VM's look that was last taken (roles.go)
	// LookedAt: when the new VM last looked at the copied disks. LookSaid:
	// what of it is in the check before starting (inventory.Note's keys).
	LookedAt *time.Time `json:"looked_at,omitempty"`
	LookSaid []string   `json:"look_said,omitempty"`
	// SourceHold: the cutover told the source to shut down or to go off the
	// network, and that failed or was not confirmed: the new VM, switched
	// to its own disk, was NOT started, so that the two are never on the
	// network together. It starts by itself when the source's platform says
	// the source is off; a person can tell the source again or start the
	// new VM on their own word.
	SourceHold *SourceHold `json:"source_hold,omitempty"`
	// HookHold: the cutover's before-start hook did not agree, so the new
	// VM was not started (hooks.go). hookAsking: the before-cutover hook of
	// a planned cutover is being asked; hookOKFor: the planned time it
	// agreed to.
	HookHold   *HookHold `json:"hook_hold,omitempty"`
	hookAsking bool
	hookOKFor  time.Time
	planSaid   time.Time // the planned time whose start was said
	schedSaid  string    // why its scheduled copy could not start, as the record has it already
	readAgain  time.Time // the planned time at which unread parts were tried once more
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
	// ToolsRestart: this Windows (Vista, Server 2008) needs one restart
	// after the install before the tools' own devices work.
	ToolsRestart bool `json:"tools_restart,omitempty"`
	// ToolsReport: the last report from the install inside the new VM
	// (toolsreport.go); nil while none came. ToolsLog: where the install
	// writes its own log in the guest (read it there when no report came).
	// ToolsKey: the job's tools report code, hashed (not in the API).
	ToolsReport *ToolsReport `json:"tools_report,omitempty"`
	ToolsLog    string       `json:"tools_log,omitempty"`
	ToolsKey    *ToolsKey    `json:"tools_key,omitempty"`
	// NoStart: the look into a new VM that does not start (nostart.go). NoStartKey:
	// the code for the boot image's report of it, hashed (not in the API).
	NoStart    *NoStart  `json:"no_start,omitempty"`
	NoStartKey *ToolsKey `json:"no_start_key,omitempty"`
	// OldTools: the old platform's guest tools found in the copied system
	// at the cutover, and what became of each (oldtools.go).
	// OldToolsSince: when the new VM was started with an uninstall
	// scheduled for its first start; nil once every product has its word.
	OldTools      []OldTool  `json:"old_tools,omitempty"`
	OldToolsSince *time.Time `json:"old_tools_since,omitempty"`
	// Heard: a running pass that stands still says what was last heard
	// (passwatch.go); nil while it moves.
	Heard *PassHeard `json:"heard,omitempty"`
	// LinkTrouble: the running copy cannot reach the new VM and its reader
	// tries again (its own warnings, linktrouble.go); nil while it can.
	LinkTrouble *LinkTrouble `json:"link_trouble,omitempty"`
	// MovedAt: when the copy last moved data (bytes read, compared or sent
	// went up within one pass); a new pass starting is not that. The
	// group's hold clock for a copy that cannot reach its new VM counts
	// from it (linktrouble.go).
	MovedAt *time.Time `json:"moved_at,omitempty"`
	// Memo is what the last good pass left (transfer.PassMemo): the next
	// pass reads only what changed since. Kept with the job, so a restart
	// of the source's process or of the manager does not cost a full
	// comparison (and with it a long cutover). A failed pass keeps it (the
	// new VM's seal decides whether it still holds).
	Memo *transfer.PassMemo `json:"memo,omitempty"`
	// RecordLost: the record the next copy would have gone by is gone: the
	// new VM was restarted after a good copy (from the boot image, or
	// otherwise) and its record of what is on its disks went with it, or
	// the agent on the source lost its record of what was written; until
	// the next good copy a cutover compares everything first, with the
	// source still on (compareFirst).
	RecordLost *RecordLost `json:"record_lost,omitempty"`
	// FinalLeftNoRecord: a final copy ended well while the new VM had a
	// record of the last good copy (Memo); a final copy leaves none, so
	// until the next good copy the next one compares everything, and a
	// cutover runs that compare first (attemptLeftNoRecord).
	FinalLeftNoRecord bool `json:"final_left_no_record,omitempty"`
	// NoRecord: so many good copies in a row left no record for the next
	// one, although the source keeps one. CutoverSaid: what the person who
	// ordered or planned the cutover was told its final copy reads
	// (norecord.go).
	NoRecord    int    `json:"no_record,omitempty"`
	CutoverSaid string `json:"cutover_said,omitempty"`
	// ShadowAt: when the last good copy of a Windows machine that was read from
	// shadow copies began, where the others are read while Windows runs; nil:
	// one is due. ShadowAsked: when a person last ordered a copy (readlive.go).
	ShadowAt    *time.Time `json:"shadow_at,omitempty"`
	ShadowAsked *time.Time `json:"shadow_asked,omitempty"`
	// OpenMS: how long the source took to be opened for its last such copy
	// (openSaid).
	OpenMS int64 `json:"open_ms,omitempty"`
	// TrackingFail: the platform's record of writes gave the last copy no
	// answer; nil when it did. ResetTracking: a person ordered that record
	// to be started anew by the next copy (trackreset.go).
	TrackingFail  *TrackingFail `json:"tracking_fail,omitempty"`
	ResetTracking bool          `json:"reset_tracking,omitempty"`
	// DisksLeft: the source's disks this migration does not copy, because
	// "Disks to copy" names others: those left out when it was set up, and
	// those a copy found added since (disksleft.go).
	DisksLeft []transfer.DiskRef `json:"disks_left,omitempty"`
	// Cards: the source's network cards that get a card on the new VM, as a
	// person chose them (names or NIC.Key); empty: those the source works
	// with (NIC.Left). CardsLeft: the others, by NIC.Key (cards.go).
	Cards     []string `json:"cards,omitempty"`
	CardsLeft []string `json:"cards_left,omitempty"`
	// DisksLater: the names of those a copy found added since (not left
	// out by a choice); DisksCut: the disks when the last final copy
	// started (disksleft.go).
	DisksLater []string    `json:"disks_later,omitempty"`
	DisksCut   *DisksAtCut `json:"disks_at_cutover,omitempty"`
	// DisksGone: names in DisksLeft the source no longer has (a copy found
	// so): a disk that comes back under that name was added since.
	DisksGone []string `json:"disks_gone,omitempty"`
	// UnusedDisks: sizes of the new VM's disks that no copy writes (made
	// at set-up for a source disk the copies no longer read), as the last
	// good copy found them (disksleft.go noteUnusedDisks).
	UnusedDisks []int64 `json:"unused_disks,omitempty"`
	// SrcDisks: the source disks the first good copy onto this new VM read,
	// by name and size (diskset.go). Every later copy must read the same
	// set. Gone with the new VM.
	SrcDisks []transfer.DiskRef `json:"src_disks,omitempty"`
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
	// PausedCopy: a person's pause ended a copy of this machine, or kept one
	// from beginning that had been asked for: it goes on when the machine is
	// resumed (copyGoesOn).
	PausedCopy bool `json:"paused_copy,omitempty"`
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
	// NewVMBack: the new VM was restarted and is expected back. NewVMAddr:
	// its address changed over a restart (newvmback.go).
	NewVMBack *NewVMBack `json:"new_vm_back,omitempty"`
	// KeptTools: the platform's tools that its new VM had (keptools.go).
	KeptTools *KeptTools `json:"kept_tools,omitempty"`
	// SrcElsewhere: a machine asks from another network to go on as the source
	// (elsewhere.go).
	SrcElsewhere *SrcElsewhere `json:"source_elsewhere,omitempty"`
	NewVMAddr    *NewVMAddr    `json:"new_vm_addr,omitempty"`
	// NewVMRefused: a machine started from this job's own boot image that is
	// not taken as its new VM (ownimage.go).
	NewVMRefused *RefusedVM `json:"new_vm_refused,omitempty"`
	// ImageGen: the generation of the new VMs' key in the boot image the
	// manager created this job's new VM with (credentials.go); 0: before
	// round 11 (the old shared secret).
	ImageGen int `json:"image_gen,omitempty"`
	// BootImage: the name of the boot image the new VM was created with;
	// an image no unfinished job's new VM boots from may be removed (H).
	BootImage string `json:"boot_image,omitempty"`
	// CopyNet: the destination's network for the copies when the new VM was started from
	// the boot image, with what the image was told of it (copynet.go); "" for none.
	CopyNet     string      `json:"copy_net,omitempty"`
	RecordWrong *RecordMiss `json:"record_wrong,omitempty"`
	// LostPass: the number of the pass the manager gave up because the
	// source had stopped reporting (see resumeLost). 0: none.
	LostPass int `json:"lost_pass,omitempty"`
	// passOrder: the mark of the order of the last pass. readerNew: when
	// the source's program was started anew while the new VM finished this
	// pass, or that VM was last seen at it since: nobody is left there to
	// report its end (passOrphaned). finalBefore: the moments of the try
	// before a final copy that is asked for again.
	passOrder   string
	readerNew   time.Time
	finalBefore *finalMoments
	// ThenCutover: the running copy comes before the final copy of a
	// cutover the operator asked for: when it ends well another one or the
	// final pass starts by itself (rounds.go). CutoverAsked: when Cut over
	// was chosen.
	ThenCutover  bool       `json:"then_cutover,omitempty"`
	CutoverAsked *time.Time `json:"cutover_asked,omitempty"`
	// CutoverFor: the planned time the cutover was started for;
	// CutoverUntil: for one a person started, until when its final copy
	// follows the copy before it by itself (latecutover.go).
	CutoverFor   *time.Time `json:"cutover_for,omitempty"`
	CutoverUntil *time.Time `json:"cutover_until,omitempty"`
	// CutoverPlan: the person chose a time for the cutover (a maintenance
	// window). The manager starts it by itself at that time when the machine
	// is copied and ready; see cutoverPlanTick.
	CutoverPlan *time.Time `json:"cutover_plan,omitempty"`
	// Made: what the new VM was made with (set when it is created).
	Made *MadeWith `json:"made,omitempty"`
	// For the hand-off record (handoff.go). CutoverBy: who ordered the
	// cutover; CutoverPlanBy: who set the time of a planned one. VMAddrs:
	// the addresses of the new VM's cards, as its own system or its
	// platform reported them. Carried: what of the source's tags was
	// written to the new VM, in words.
	CutoverBy     string   `json:"cutover_by,omitempty"`
	CutoverPlanBy string   `json:"cutover_plan_by,omitempty"`
	VMAddrs       []VMAddr `json:"vm_addrs,omitempty"`
	Carried       []string `json:"carried,omitempty"`
	// PlanWait: why the planned cutover could not start yet (said once in
	// the record, shown with the plan while it waits).
	PlanWait string `json:"plan_wait,omitempty"`
	// CutoverOrdered: the same time as CutoverPlan when that is a cutover a
	// person ordered for now, which waits before its first step
	// (waitsToCutOver). took: what the last Stop or pause took back, for the
	// answer to it. NotAhead: the planned time for which a person stopped the
	// copy ahead of it.
	CutoverOrdered *time.Time `json:"cutover_ordered,omitempty"`
	NotAhead       *time.Time `json:"not_ahead,omitempty"`
	took           *tookBack
	// PlanHeld: why the planned cutover, its own or its application group's,
	// would not start as the machine is now, known before its time: a person
	// settles it (planheld.go).
	PlanHeld string `json:"plan_held,omitempty"`
	// PlanHeldCard: the connection on whose card that is settled ("": on the machine's page).
	PlanHeldCard string `json:"plan_held_card,omitempty"`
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
	toolsWant   time.Time // somebody looked at its report (lateAsk)
	toolsNow    bool      // ... and it is one of the first there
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
	// sites are paced by these. paceWorkMS: all its work (paceflow.go);
	// paceVia: it is read at another site.
	paceScan, paceDestMS, paceSiteMS         int64
	paceLastScan, paceLastWait, paceLastSend int64
	paceWorkMS, paceLastWork                 int64
	paceVia                                  bool
	// disksAtOnce: so many disks its copy may read at once (diskpace.go); 0: not
	// known yet.
	disksAtOnce int
	// pacePaused: why the manager is pausing this copy (a try with one more
	// copy at once that did not stay); paceQueued: its place in the line.
	pacePaused string
	// personPause: the running copy is stopped because a person paused the
	// machine (action pause): its lines say paused, not stopped.
	personPause bool
	paceQueued  time.Time
	// yieldTo: the machine whose cutover this copy gives way to, and the
	// gate they share (cutoverfirst.go).
	yieldTo, yieldKey string
	// hoursTo: it is paused for a time without copies. hoursOn: the copy that
	// stays in one, once that was said (copyhours.go).
	hoursTo bool
	hoursOn int
	// aheadOn: the copy (its number) that the cutover planned for aheadFor needs. It stays that
	// to its end, whatever the others still need by then (goesAhead).
	aheadOn  int
	aheadFor time.Time
	// limitTo: it is paused because a limit is too small for all that run (speedTick).
	limitTo bool
	// speed: how fast its running copy goes (timeshare.go).
	speed *copySpeed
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
	// Times: how fast the copies to it go, and when (timesfor.go).
	Times    *Times `json:"times,omitempty"`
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
	// talkMu: the files of talks.go, and who was at work lately (usersAt, tidied in
	// usersHour). Never taken with mu held.
	talkMu    sync.Mutex
	usersAt   map[siteAddr]workHours
	usersHour int64
	// links: with whom each machine is connected (together.go), by its node; nil until
	// somebody asks for it. With talkMu too.
	links     map[string][]link
	linksOnce sync.Once
	// runID, orderNo: the marks of the orders to nodes: this run of the
	// manager, and a count (orders.go).
	runID   string
	orderNo int64
	// speeds: how the running copies share the limits (timeshare.go).
	speeds *speedParts
	// roomAt, roomAsking, roomLow: the look at the data disk's free room
	// (statefault.go); roomLow is that room and one, 0: enough. roomSize is the
	// size of that disk; ownVM: the manager runs in a VM made from the image.
	roomAt     time.Time
	roomAsking atomic.Bool
	roomLow    int64
	roomSize   int64
	ownVM      bool
	// cmpStarts: when the compares before planned cutovers start
	// (trust.go), worked out at most every 5 s.
	cmpStarts   map[string]time.Time
	cmpStartsAt time.Time
	cmpFor      map[string]time.Time // the planned times that they are for
	gives       map[string]float64   // what each place gives a copy now (comparenow.go)
	givesAt     time.Time
	apartAt     time.Time        // when the machines were gone through last (farnewvm.go)
	clocks      clockNews        // clock.go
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
	lateBusy     map[string]bool          // destinations with a round of late questions under way (latelook.go)
	// The check after a cutover (aftercheckrun.go): how long the last new
	// VMs of each destination took to come up, and the machines whose
	// check the tick still visits.
	upTook map[string][]time.Duration
	// invWait: who waits for a node's inventory (freshinv.go, freshLook).
	invWait map[string][]chan struct{}
	// Removals that run on a Nutanix cluster, by VM (keptthere.go).
	keptRuns map[string]context.CancelFunc
	// verdictDirty: machines whose verdict is to be worked out again;
	// verdictBusy: that work runs; verdictAll: every machine was queued
	// once after the start (verdict.go).
	verdictDirty            map[string]bool
	verdictBusy, verdictAll bool
	checkOpen               map[string]bool
	// The old machines after their cutover: when they were gone through last, what
	// the connections were asked and the Hyper-V hosts said, and the machines with an
	// order (nil: not looked for since the start; oldback.go, oldoff.go).
	oldAt       time.Time
	oldAsks     map[string]*oldAsk
	oldHosts    map[string]*oldHost
	oldOrders   map[string]bool
	lookers     map[string]int       // the readers of each connection that report (restpace.go)
	rest        map[string]*restRow  // the manager's questions that wait at each platform (restpace.go)
	AgentKey    string               `json:"agent_key,omitempty"`
	LegacyUntil time.Time            `json:"legacy_until,omitempty"`
	WAN         WANSettings          `json:"wan"`
	Codes       map[string]*JoinCode `json:"join_codes"`
	// Options: the operator's switches in Settings (collectorupdate.go).
	Options Options `json:"options"`
	// HCISources: VMs of an HCI the manager started from its boot image to
	// read them, and what it changed on them (hcisource.go).
	HCISources map[string]*HCISource `json:"hci_sources,omitempty"`
	// Mappings: where machines go, by rule (mapping.go).
	Mappings *Mappings `json:"mappings,omitempty"`
	// Waves: machines that copy and cut over together (waves.go).
	Waves map[string]*Wave `json:"waves,omitempty"`
	// Notify: who is told when hcimig needs a person (notify.go); ntf: the
	// notifier's own state. Hooks: calls to the customer's automation
	// around a cutover (hooks.go); hookWG: after-cutover calls under way.
	// secrets: the addresses and shared secrets of both, kept with the
	// sign-ins (vault.go, outcall.go), never in the state. Guarded by mu.
	Notify  *NotifySettings `json:"notify,omitempty"`
	Hooks   *HookSettings   `json:"hooks,omitempty"`
	ntf     notifier
	starts  map[string]*startUnit // planned cutovers that are near, at the last look (notifystart.go)
	hookWG  sync.WaitGroup
	offWG   sync.WaitGroup // the looks at sources that go off (srcgone.go)
	secrets map[string]string
	// LongPlans: the cutovers that were planned more than two weeks ahead: the
	// machine's id and the time (notifytold.go).
	LongPlans map[string]time.Time `json:"long_plans,omitempty"`
	// AppGroups: machines of one service that cut over together, in an
	// order (appgroup.go).
	AppGroups map[string]*AppGroup `json:"app_groups,omitempty"`
	// Accounts: named sign-ins (accounts.go); their sessions and wrong
	// passwords, in memory. Guarded by mu.
	Accounts  map[string]*Account `json:"accounts,omitempty"`
	acctSess  map[string]*acctSession
	netst     netState // the manager machine's own network (netcfg.go)
	ownNext   string   // the address this machine is about to get, and until when that is said (addresses.go)
	ownNextTo time.Time
	ownSaid   atomic.Value // ownSet: Options.Own
	live      ownLive      // this machine's addresses (ownAddrs)
	sites     *sitesOut    // all other sites are silent together
	// OwnIP: the IP this machine had when it was last looked at, OwnMoved: it was
	// another one before.
	OwnIP     string      `json:"own_ip,omitempty"`
	OwnMoved  *AddrChange `json:"own_moved,omitempty"`
	acctFails map[string]*acctFail
	// The archive of finished machines (housekeeping.go). Guarded by mu.
	archive    []*ArchivedJob
	archivedAt time.Time
	// toolsMu: the files of keptools.go; keptToolsAt: when they were last looked through.
	toolsMu     sync.Mutex
	keptToolsAt time.Time
	trails      reportTrailCache // what reports read from the stored steps (reportmore.go)
	archiveNow  bool
	// Password is the console password (a salted hash, see auth.go).
	Password *PasswordHash `json:"console_password,omitempty"`
	// PasswordFactor is its second factor, factorSetups the keys that were shown and
	// not confirmed yet, by who signs in (secondfactor.go).
	PasswordFactor *SecondFactor `json:"console_second_factor,omitempty"`
	factorSetups   map[string]factorSetup
	// Sign-in (auth.go): sessions, the setup code of a manager without a
	// password, wrong setup codes since it was made. Guarded by authMu.
	authMu   sync.Mutex
	sessions map[string]time.Time
	// tokenSess: the sessions opened with the admin token (not with the
	// password): they end when the token is renewed.
	tokenSess map[string]bool
	// setupSess: signed in without the second factor that is asked for (secondfactor.go).
	setupSess  map[string]bool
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
	fetches          fetchLog        // who fetched the program (dlauto.go)
	_                [0]atomic.Int64 // the 64-bit counter below on an 8-byte boundary, also in a 32-bit program (align32)
	wanRefused       int64
	imgPublic        atomic.Value // string: see imagePublicURL (wan.go)
	adminTok         atomic.Value // string: the admin token once rotated (identity.go)
	now              func() time.Time
	upSince          time.Time // when this manager started
	ownLooked        bool      // it has looked at its own IP since (ownSeen)
	// Scheduler tick, automatic retry pauses, how long a silent source may
	// keep a pass "running", how long a receiver may wait at the relay.
	tick         time.Duration
	pace         map[string]*hostPace // what each platform host takes at once (pace.go)
	passed       map[string]time.Time // gate -> since when no first copy of its line began, but others (inOrder)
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
	// hvCodes: the join code in the Hyper-V host command of Add a machine,
	// per account ("" admins) and number of hosts it is good for (one, unless
	// the caller asked for more); kept in memory only, a new one once it is
	// used up. An account's code binds only a Hyper-V connection in its
	// scope (hypervScopeAdmits).
	hvCodes map[string]installCode
	// How long a VM list request waits for a Hyper-V host's fresh list.
	hostListWait   time.Duration
	hostListsAsked time.Time // askHostLists
	// SCP (scpconn.go): clients and figures per connection; the longest
	// SCP took to list a VM made on HCI; a test's client settings.
	scpc       scpCache
	hciNets    map[string]map[string]*inventory.Carries // by HCI connection: hciNetsRead
	scpFindMax time.Duration
	scpWarmAt  map[string]time.Time // when each place was read last by scpWarmTick, or tried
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
	// summaries: what Today shows, for all who see everything (hSummary).
	summaries askonce.Answers[map[string]interface{}]
	// bt: batch adds (batch.go), in memory only.
	bt batches
	// plans: imported lists of machines (plan.go), on the data disk.
	plans planStore
	ops   actOps // operations of POST /api/machines/act (actops.go)
	// The job log files (joblog.go): logMu is held while they are written
	// or read; logGone: logs of jobs that are gone, removed at the next save.
	logMu   sync.Mutex
	logGone []string
	// sf: the state's files on disk (statefiles.go); unreadable: what the
	// start could not read.
	sf         stateFiles
	unreadable []string
	// many: orders on many machines that are under way (manyorder.go).
	many *manyOrders
	// attachFn replaces attachVM in batches (tests).
	attachFn func(c *Connection, ref, name string) error
	// idx: the running copies by gate, during a scheduler round (queue.go).
	idx runIdx
	// pairs: who stands in for whom, for as long as keepPairs says (pairs.go).
	// pairsMade: how often that was worked out (tests).
	// nodesAsked: the platforms are being asked for the nodes of new VMs (pairnode.go).
	// pairsOld, pairsAt: one that may be some minutes old (pairsLately).
	pairs      *pairIdx
	pairsOld   *pairIdx
	pairsAt    time.Time
	pairsTook  time.Duration // to make it
	pairsMade  int
	nodesAsked bool
	// OrdersStuck: the platforms that take orders and do not begin them (notbegun.go).
	OrdersStuck map[string]*ordersHeld `json:"orders_stuck,omitempty"`
	platAnswers map[string]*platAnswer // what is known of their answers (platanswer.go)
	// whoAt: by site, who is at which address, some minutes old (partnersLately).
	whoAt map[string]*whoIsAt
	// given: who has which new address, while a list is gone through (newaddr.go).
	given map[string][]*Job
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
	windows := specWindows(j)
	if !windows && !m.toolsWanted(j) {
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

func specWindows(j *Job) bool {
	return j.Spec != nil && strings.Contains(strings.ToLower(j.Spec.OS), "windows")
}

// toolsWanted: the platform's tools are to install themselves in j's new
// VM at its first start (not switched off). m.mu held.
func (m *Manager) toolsWanted(j *Job) bool {
	return !m.Options.NoGuestTools && j.Params["guest_tools"] != "off"
}

// toolsImageUse: what the adaptation takes from the tools image for j's
// system, said where the image is loaded. Only Windows takes a disk
// driver from it (a Linux system has its VirtIO drivers in itself); the
// tools only when they are to be installed (the lab, release 146: a Linux
// guest's record said "the VirtIO disk driver for Windows"). m.mu held.
func (m *Manager) toolsImageUse(j *Job) string {
	switch windows, tools := specWindows(j), m.toolsWanted(j); {
	case windows && tools:
		return "the adaptation takes the VirtIO disk driver for Windows from it and schedules the tools to install at the first start"
	case windows:
		return "the adaptation takes the VirtIO disk driver for Windows from it (the tools are not installed: switched off)"
	}
	return "the adaptation schedules the platform's tools to install from it at the first start (a Linux system has its VirtIO drivers in itself and takes no driver from it)"
}

// toolsImageMissing: what a failed load of the image means for j's system.
func toolsImageMissing(j *Job) string {
	if specWindows(j) {
		return "the tools are not installed by themselves, and the Windows system starts from an IDE disk"
	}
	return "the tools are not installed by themselves (the Linux system starts from its VirtIO disk all the same)"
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
	if m.keepsTools(j) {
		if id := j.ID; j.KeptTools != nil && j.KeptTools.Back != nil {
			m.platform(j, "waiting for the platform's tools, which the manager gives back to the new VM", func() error { return m.toolsWait(id) })
		}
		if n := m.Nodes[j.Receiver]; n != nil && n.tools != "" {
			sp.EndMsg(nil, "the platform's tools are in the new VM's memory: "+m.toolsImageUse(j))
			return
		}
	}
	if err := m.platform(j, "loading the platform's tools image", func() error { return tl.LoadTools(j.VM) }); err != nil {
		sp.End(err)
		j.logf("the platform's tools image could not be loaded into the new VM (%v): %s", err, toolsImageMissing(j))
		return
	}
	sp.EndMsg(nil, "the platform's tools image is in the new VM's CD drive: "+m.toolsImageUse(j))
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
	m := &Manager{sv: saver{kick: make(chan struct{}, 1)}, runID: proto.NewToken()[:8], cfg: cfg, lists: listings{m: map[string]*listing{}, busy: map[string]chan struct{}{}},
		bt: batches{byID: map[string]*Batch{}, keys: map[string]string{}}, Nodes: map[string]*Node{}, Jobs: map[string]*Job{}, Dests: map[string]*Destination{}, parked: map[string]*parked{},
		Codes: map[string]*JoinCode{}, now: time.Now, upSince: time.Now(), pubLimits: defaultListenLimits, pubHeaderTimeout: 10 * time.Second, authTimeout: 10 * time.Second,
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
	m.talksTidy()
	m.setShownZone()
	m.setOwn()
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
		addr, err := normPublicAddress(cfg.PublicAddress, "443")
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
	m.notifyEnsure() // someone is to be told: the notifier runs (notify.go)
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
		waitsAnew(j)
		j.imageThere() // whoever waited for that upload is gone
		stopped := j.Stopping
		j.Stopping, j.cutAtStart = nil, j.State == "cutover"
		if j.PassNo < len(j.Passes) {
			j.PassNo = len(j.Passes)
		}
		// Its reader may still have that copy, and say how it ended
		// (sourceOffSaid, resumeLost).
		j.final = len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].Final
		// A record from before "repaired" was kept: a copy that ended well
		// since has repaired it.
		if w := j.RecordWrong; w != nil && !w.Repaired && len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].OK {
			w.Repaired = true
		}
		if h := j.SourceHold; h != nil && h.Looking != "" {
			// A look that was ordered again before the restart: its answer
			// is no longer waited for (addrcheck.go); the wait itself stays.
			h.Looking, h.LookAt = "", nil
		}
		if (j.State == "cutover" || j.State == "done") && scpRestarted(j) {
			continue
		}
		if j.fromCopyRuns() {
			continue // the new VM prepares the copied system, and says so when it is done (fromcopy.go)
		}
		if j.State == "cutover" && m.groupRestarted(j) {
			continue // waits for its application group, as before the restart
		}
		if j.State == "syncing" && stopped != nil && !stopped.Paced {
			m.stillStopped(j)
			continue
		}
		if n := len(j.Passes); j.Paused && (n > 0 && j.Passes[n-1].PersonPaused || j.RecordLost != nil && j.RecordLost.Copy) {
			j.PausedCopy = true // also one that a release paused which did not write this down
		}
		if j.State == "syncing" || j.State == "cutover" {
			final := j.State == "cutover"
			j.State, j.Detail = "failed", "the manager restarted during this copy. Start it again: what was copied is kept"
			if final {
				j.Detail = "the manager restarted during the final copy. Cut over again: what was copied is kept"
				if j.FromCopy != nil {
					j.Detail = "the manager restarted before the new VM was started. Start it from the last copy again: what was copied is kept"
				}
			}
			if startUnknown(j) {
				j.Detail, j.FailedStep = startUnknownText, "power.dest-on"
			}
			if final && m.heldAfterRestart(j) {
				continue
			}
			if j.FailedStep == "" {
				j.FailedStep = "pass.done"
			}
			if !final {
				// An ordinary copy pass can simply run again: do that without
				// anybody asking, once the machines have reported back. A
				// cutover is not repeated blindly: the new VM may already be
				// adapted or switched off; a person looks at it first.
				at := time.Now().Add(restartResumeAfter)
				if !j.notThrough() {
					j.RetryNo, j.RetryMax = 1, m.retryMax()
				}
				j.RetryAt, j.RetryFinal, j.RetryWhy = &at, false, ""
				j.Detail = fmt.Sprintf(restartedOn+"%s (what was copied is kept)", clockAt(at))
				if j.PassNo > 0 {
					// The source does not need the manager to copy: it may
					// still be at this very pass. Its next report on it
					// takes the pass up again, and a try it refuses ("still
					// busy with the previous pass") is withdrawn (resumeLost).
					// The lab, release 145's start: two first copies ran on
					// through the restart, the try was refused, the tries
					// stopped, and the jobs showed "failed" while they
					// copied; the end of such a copy was not taken.
					j.LostPass = j.PassNo
				}
			}
			j.logf("%s", j.Detail)
		}
	}
	m.freezeFixAll() // records that say "paused" for a source hcimig cannot pause (winsource.go)
	// A platform reached only with older TLS is said once per address and
	// step (internal/tlscompat).
	tlscompat.OnLegacy(func(addr string, l tlscompat.Level) {
		m.tr.Event(trace.Warn, "connection", fmt.Sprintf("%s accepts %s. Updating the platform gives it modern TLS", addr, l), trace.F{"address": addr, "tls_step": int(l)})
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
		j.tl.With(j.ID, j.PassNo).Log(trace.Event{Level: trace.GuessLevel(msg), Msg: msg, InJobLog: true})
	}
}

// logStep is logf for an event that also names a step and carries fields.
func (j *Job) logStep(level, step, ph, msg string, f trace.F) {
	j.addLog(msg)
	if step != "" {
		j.lastStep = step
	}
	if j.tl != nil {
		j.tl.With(j.ID, j.PassNo).Log(trace.Event{Level: level, Step: step, Ph: ph, Msg: msg, F: f, InJobLog: true})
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
	j.wrongs++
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

// online: the machine reported within the last 90 seconds, and the manager
// has not switched it off since (offAt): a new VM that the cutover powered
// off is gone at that moment, not a minute and a half later; so is an agent
// that said that it was removed (uninstalled) or told to stop (stopped), and a
// reader that was ended with its migration (Rest).
func (n *Node) online() bool {
	if n.Rest != nil {
		return false
	}
	if !n.stopped.IsZero() && n.LastSeen.Before(n.stopped.Add(stopGrace)) {
		return false
	}
	if !n.offAt.IsZero() && !n.LastSeen.After(n.offAt) {
		return false
	}
	return time.Since(n.LastSeen) < 90*time.Second
}

// secretOK: secret proves node n: it is n's present secret, or the one the
// manager handed it last (NextSecret), which it now uses for the first
// time; that one is then the only one accepted. m.mu held.
func (m *Manager) secretOK(n *Node, secret string) bool {
	if !n.holds(secret) {
		return false
	}
	if eq(secret, n.Secret) {
		return true
	}
	n.Secret, n.NextSecret = n.NextSecret, ""
	m.auditNode("", "node.rekeyed", n.ID, "", trace.F{"kind": n.Kind, "name": n.Name})
	m.tr.Event(trace.Info, "enroll.rekeyed", fmt.Sprintf("%s %q uses its new node secret: the one before it (also in the copies of its disks) is no longer accepted", n.Kind, n.Name), trace.F{"node_id": n.ID})
	m.save()
	return true
}

// holds: secretOK, without taking the new secret for used.
func (n *Node) holds(secret string) bool {
	return eq(secret, n.Secret) || n.NextSecret != "" && eq(secret, n.NextSecret)
}

// CmdRekey (Command.Secret) hands a source agent a new node secret;
// KnowsRekey is how an agent says it keeps it (RegisterReq.Knows).
const (
	CmdRekey   = "rekey"
	KnowsRekey = "rekey"
)

// rekeySource gives a source agent that runs inside its machine a new node
// secret after a copy of that machine ended. Its node file (id and secret)
// is on the disks that were copied, so the new VM, a test VM made from
// them, or anyone who reads them holds the secret of the copy. Once the
// agent uses the new one (secretOK), what is on the copies proves nothing:
// it can neither poll, report nor enrol as the source. Readers through a
// platform and machines started from the boot image keep no secret on
// those disks. An agent too old to keep a new secret is left as it is.
// m.mu held.
func (m *Manager) rekeySource(n *Node) {
	if n == nil || n.Kind != "agent" || n.AgentFiles == nil || !n.AgentFiles.InGuest || !contains(n.Knows, KnowsRekey) {
		return
	}
	if n.Removal != nil && n.Removal.State == "removing" {
		return // it has one of this copy; a report said twice brings no file back that is being removed
	}
	n.NextSecret = m.newSecret(n.ID, time.Now())
	m.handSecret(n)
	m.save()
}

// handSecret hands n its new secret. m.mu held.
func (m *Manager) handSecret(n *Node) {
	trace.Secret(n.NextSecret)
	n.secretHanded = true
	m.enqueue(n, Command{Cmd: CmdRekey, Secret: n.NextSecret})
}

// copiedSecretEnds ends the node secret of a source whose agent is gone and
// had not yet taken its new one (it cannot write that while its writes are
// paused): the old one is on the copied disks. m.mu held.
func (m *Manager) copiedSecretEnds(n *Node) {
	if n == nil || n.NextSecret == "" || n.Removal == nil || (n.Removal.State != "removed" && n.Removal.State != "after-off") {
		return
	}
	n.Secret, n.NextSecret = n.NextSecret, ""
	m.auditNode("", "node.rekeyed", n.ID, "", trace.F{"kind": n.Kind, "name": n.Name})
	m.save()
}

// switchedOff notes that the manager itself switched this machine off now.
func (n *Node) switchedOff() { n.offAt = time.Now() }

// advertise is the address nodes are told to use. With "auto" it is looked
// up each time, so a manager that got its address after it started (DHCP
// late, or a static address set from the console menu) hands out the right one.
func (m *Manager) advertise() string {
	if s := m.named(); s != "" {
		return s
	}
	if ip := m.liveIP(); ip != "" {
		return ip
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
	Nets     []CardNet          `json:"nets,omitempty"` // Node.Nets
	DiskMB   []int64            `json:"disk_mb,omitempty"`
	DiskData []bool             `json:"disk_data,omitempty"`
	USBDisks []transfer.DiskRef `json:"usb_disks,omitempty"`     // Node.USBDisks
	Board    string             `json:"hardware_uuid,omitempty"` // Node.Board
	// Cards: the addresses of an agent's own machine's network cards when it asked
	// (Machine may be older: migratedCopy).
	Cards []string `json:"cards,omitempty"`
	// Hardware: a destination machine says whether it is a physical server
	// or a VM (a source says it in Machine).
	Hardware *inventory.Hardware `json:"hardware,omitempty"`
	Via      string              `json:"via,omitempty"` // agent started by a collector: its name
	// SourceURL, VMRef: a reader of a VM through its platform says which
	// (the platform's address as it was given; empty for Hyper-V, whose
	// host is Via).
	SourceURL string `json:"source_url,omitempty"`
	VMRef     string `json:"vm_ref,omitempty"`
	// Knows: what this program does that an older one does not, where the
	// manager asks for it (KnowsInventoryNow).
	Knows []string `json:"knows,omitempty"`
	// AgentFiles: what this program created on its machine (nil: nothing).
	AgentFiles *inventory.AgentFiles `json:"agent_files,omitempty"`
	// Service: an agent that runs as the service (it starts again by
	// itself, so it may be asked to update itself).
	Service bool `json:"service,omitempty"`
	// Record: nodeWord.Record at this enrolment.
	Record *string `json:"record,omitempty"`
	// Up: for how many seconds an agent's own machine has been running
	// (0: not known, or a reader of another machine). See placesKept.
	Up int64 `json:"up_s,omitempty"`
	// ConsoleNet: a collector whose address was typed on its own console
	// (its network has no DHCP) says so: it runs from memory and would lose
	// the address at its next restart, so the manager builds it into the
	// collector's image.
	ConsoleNet *ConsoleNet `json:"console_net,omitempty"`
	// asked: the known sources with this machine's identity that were asked,
	// while it enrolled, whether they still run, and whether they answered
	// (registerWith).
	asked map[string]bool
}

// ConsoleNet is a fixed address set on a machine's own console.
type ConsoleNet struct {
	IP  string `json:"ip"`
	GW  string `json:"gw,omitempty"`
	DNS string `json:"dns,omitempty"`
}

// findNode is the existing node a registration is for, among those match
// allows (nil: any). Several can fit (a source installed again and again
// leaves an entry each time it came as a new node): betterNode says which.
// m.mu held.
func (m *Manager) findNode(r *RegisterReq, match func(*Node) bool) *Node {
	ok := func(e *Node) bool { return match == nil || match(e) }
	var n *Node
	if r.Kind == "agent" && r.Machine != nil {
		// The same source enrolling again (agent restarted) keeps its identity.
		for _, e := range m.Nodes {
			if ok(e) && e.Kind == "agent" && e.Name == r.Name && e.Machine != nil && sameMACs(e.Machine, r.Machine) {
				n = m.betterNode(n, e)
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
				n = m.betterNode(n, e)
			}
		}
	}
	if n == nil && (r.Kind == "collector" || r.Kind == "hyperv-host") {
		// A collector or Hyper-V host that rebooted (or lost its id) is
		// known by its name: the connection it serves is bound to that name.
		for _, e := range m.Nodes {
			if ok(e) && e.Kind == r.Kind && e.Name == r.Name {
				n = m.betterNode(n, e)
			}
		}
	}
	if n == nil && r.Kind == "receiver" {
		// A destination VM that rebooted keeps its identity and its job.
		for _, e := range m.Nodes {
			if ok(e) && e.Kind == "receiver" && overlap(e.MACs, r.MACs) {
				n = m.betterNode(n, e)
			}
		}
	}
	return n
}

// betterNode: of two known nodes that a registration fits, the one it is
// taken for: first the source a migration that is not finished waits for,
// then one that has a job at all, then the one heard from last. Before, the
// last one the node map happened to give won: the lab, release 143, had four
// entries for one source, and its agent installed again became the source
// of another, finished migration; the job that waited for it said "the
// source agent is not reporting in". a may be nil. m.mu held.
func (m *Manager) betterNode(a, b *Node) *Node {
	if a == nil {
		return b
	}
	rank := func(e *Node) int {
		switch {
		case m.jobOfSource(e.ID) != nil:
			return 2
		case m.Jobs[e.JobID] != nil:
			return 1
		}
		return 0
	}
	ra, rb := rank(a), rank(b)
	switch {
	case ra != rb:
		if rb > ra {
			return b
		}
		return a
	case !a.LastSeen.Equal(b.LastSeen):
		if b.LastSeen.After(a.LastSeen) {
			return b
		}
		return a
	}
	if b.ID < a.ID {
		return b
	}
	return a
}

// registerWith enrolls or re-enrolls a node. cred is the enrollment secret
// or a join code; a node that proves its own id and secret needs neither.
// public: the request came through the public listener (no enrollment
// secret there). A source the machine seems to be, and that may still run
// (errEarlier), is asked: one that answers is another machine.
func (m *Manager) registerWith(r *RegisterReq, remote, cred string, public bool) (*Node, error) {
	for {
		n, err := m.registerScoped(r, remote, cred, public, nil)
		var e errEarlier
		if !errors.As(err, &e) {
			return n, err
		}
		if r.asked == nil {
			r.asked = map[string]bool{}
		}
		if r.asked[e.node] = m.answers(e.node); !r.asked[e.node] && !e.bye {
			return n, err
		}
	}
}

// registerScoped: registerWith with the credential's scope already decided
// (pre, the Go tests only; nil: decided from cred).
func (m *Manager) registerScoped(r *RegisterReq, remote, cred string, public bool, pre *enrolScope) (got *Node, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n *Node
	if r.ID != "" {
		if e := m.Nodes[r.ID]; e != nil && e.holds(r.Secret) {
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
			why, reason := copyWhy(j, r.AgentFiles, hasCardOf(j, r)), "migrated-copy"
			if _, ours := m.secretFrom(r.ID, r.Secret); ours || n != nil {
				reason = "copied-agent" // the source's own: no guess (enrolRefused)
			}
			if now := m.now(); now.Sub(j.copySaid) > 24*time.Hour { // it asks every two minutes
				j.copySaid = now
				m.identityRefused(r, remote, "", why)
			}
			return nil, errEnrol{reason, why}
		}
		onward = j
	}
	if n != nil {
		m.secretOK(n, r.Secret) // it is that node: the new secret is in use
	}
	defer func() { err = m.setBack(r.ID, r.Secret, remote, r, err) }()
	var scope *enrolScope
	if n == nil && pre != nil {
		scope = pre
		if n = m.findNode(r, scope.match); n != nil {
			n.Secret, n.NextSecret = proto.NewToken(), ""
		}
	} else if n == nil {
		var err error
		if scope, err = m.enrolCredential(cred, r, remote, public); err != nil {
			var own errOwnImage
			if errors.As(err, &own) {
				m.ownImageRefused(own, r, remote)
				return nil, err
			}
			var ce errClaimed
			claimed := errors.As(err, &ce)
			if !claimed || ce.job.Claimed == nil || !sameHost(ce.job.Claimed.From, remote) {
				m.identityRefused(r, remote, "", err.Error())
			}
			if claimed {
				m.claimProblem(ce.job, r, remote) // the job's copies stop until a person chooses
			}
			return nil, err
		}
		if n = scope.node; n == nil {
			n = m.findNode(r, scope.match)
		}
		again := n != nil // installed again with the command that enrolled it
		// An agent installed again on a source hcimig knows, with a new
		// install command (nodeidentity.go). Also when the command knows a
		// record of the machine, and an unfinished migration waits for
		// another record of it: for that one alone, or for the later of two.
		if e := m.sameMachineAgain(r, scope); e != nil && (n == nil || m.jobOfSource(e.ID) != nil && m.betterNode(n, e) == e) {
			again = n == e
			n = e
		}
		if err := m.admit(scope, n); err != nil {
			return nil, err
		}
		if n != nil {
			if _, asked := r.asked[n.ID]; !again && (n.online() || n.saidBye() && !asked) {
				return nil, earlierRuns(n)
			}
			// Taking over a known node without its secret (nodeidentity.go).
			if err := m.mayReclaim(n, r, remote, scope); err != nil {
				return nil, err
			}
			n.Secret, n.NextSecret = proto.NewToken(), ""
			n.removalOver()
			if again {
				m.sourceAgain(n, r)
			} else {
				m.machineAgain(n, r)
			}
		}
	}
	if err := m.hciSourceTaken(r, n, remote); err != nil {
		return nil, err
	}
	if n == nil {
		if err := m.nameTaken(r, remote, scope); err != nil {
			return nil, err
		}
		m.twinSaid(r)
		n = &Node{ID: proto.NewToken()[:10], Secret: proto.NewToken(), wake: make(chan struct{}, 1), Kind: r.Kind, Name: r.Name}
		if scope != nil {
			n.Account = scope.account // an install code's account (credentials.go)
		}
		m.Nodes[n.ID] = n
	}
	if scope != nil && m.jobOfSource(n.ID) == nil {
		defer m.adoptWentBack(n) // after its machine is recorded (nodeidentity.go)
	}
	if scope != nil && scope.node == n {
		m.newVMBack(scope, r, remote)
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
	if scope != nil && scope.how == "receiver-key" && scope.job != nil && scope.job.Receiver == n.ID {
		m.newVMReturned(scope.job, n, remote)
	}
	if scope != nil {
		// One that is known again when it is replaced (oldsecret.go).
		n.Secret, n.backSaid = m.newSecret(n.ID, time.Now()), time.Time{}
	}
	heard := n.LastSeen
	n.Version, n.Remote, n.LastSeen = r.Version, remote, time.Now()
	n.tools, n.toolsSize = "", 0
	n.claimAt = time.Time{}
	n.Rest, n.startedAt = nil, m.now()
	n.shut, n.stopped = !n.stopped.IsZero(), time.Time{}
	if n.Kind != "receiver" || n.JobID == "" || len(n.MACs) == 0 {
		// A bound new VM keeps the addresses it was bound by.
		n.MACs = r.MACs
	}
	n.IPs, n.DiskMB, n.Via = r.IPs, r.DiskMB, r.Via
	n.Nets, n.netsSeen = r.Nets, false
	if b := strings.ToLower(r.Board); inventory.UsableUUID(b) {
		n.Board = b
	}
	if j := m.jobOfSource(n.ID); j != nil {
		j.SrcElsewhere = nil
	}
	if r.VMRef != "" {
		if c := m.readerConn(r.SourceURL, r.Via, r.VMRef, n.Conn); c != nil && m.mayBindPlatform(n, c, scope) {
			n.Conn, n.VMRef = c.Name, r.VMRef
		}
	}
	n.DiskData, n.USBDisks = r.DiskData, r.USBDisks
	if r.Hardware != nil {
		n.Hardware = r.Hardware
	}
	if r.Machine != nil {
		mc := m.memorySeen(n, r.Machine)
		if mc.Dynamic != nil {
			m.memoryFollows(m.jobOfSource(n.ID), n.Machine, mc)
		}
		was := n.Machine
		n.Machine, n.InvAt = programsKept(n.Machine, seenOS(n, mc)), time.Now()
		if was != nil {
			// An agent that comes back after its machine was restarted, or after it
			// was updated.
			m.restartWaitSaid(m.jobOfSource(n.ID), was.RestartWaitSince, n.Machine.RestartWaitSince)
			m.takeAttached(m.jobOfSource(n.ID), n, false)
			m.takeStandIns(m.jobOfSource(n.ID), n)
			m.usbStays(m.jobOfSource(n.ID), was, n.Machine)
			m.lookStart(m.jobOfSource(n.ID))
		}
	}
	n.Knows = r.Knows
	n.AgentFiles = r.AgentFiles
	n.Service = r.Service
	if r.Service {
		m.installServiceSeen(n, time.Now())
	}
	m.agentUpdated(n)
	notBegun := m.notBegun(n)
	n.queue, n.given, n.runs, n.runsSaid = n.ordersOverEnrol(), nil, nil, 0
	if r := n.Removal; r != nil && (scope != nil || r.State != "removing" && r.State != "unreachable") {
		// It runs again: someone started it after it was removed, or
		// installed it again (scope). With the secret it had and no word that
		// it was removed, it never was (removalAgain).
		n.removalOver()
	}
	if n.NextSecret != "" {
		// Enrolled again with its present secret before it took its new
		// one (an agent that updated itself): it is handed again.
		m.handSecret(n)
	}
	n.wasOn = true
	n.WAN = public
	m.fetches.signedIn(hostOf(remote))
	if scope != nil {
		m.codeUsed(scope.code, n, remote)
	}
	trace.Secret(n.Secret)
	f := trace.F{"kind": n.Kind, "node": n.Name, "node_id": n.ID, "remote": remote, "version": n.Version, "ips": n.IPs, "macs": n.MACs, "disk_mb": n.DiskMB}
	if n.Machine != nil {
		f["os"], f["firmware"], f["disks"] = n.Machine.OS, n.Machine.Firmware, len(n.Machine.Disks)
		if l := n.Machine.USBDisks; len(l) > 0 {
			f["usb_disks"] = transfer.DiskRefs(l)
		}
	}
	if len(n.USBDisks) > 0 {
		f["usb_disks"] = n.USBDisks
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
	notBegun = m.readerEnrolled(n, remote, notBegun)
	if n.Kind == "agent" {
		// A new run of its program (or the same one, which then names its
		// record): nothing of an earlier copy runs there.
		sess := ""
		if r.Record != nil {
			sess = *r.Record
		}
		m.recordNow(n, sess)
		n.ending = nil
		n.Booted = nil
		if up := time.Duration(r.Up) * time.Second; up > 0 {
			at := m.now().Add(-up).UTC()
			if n.Booted = &at; at.After(heard) {
				n.fell = !n.shut && heard.After(n.cutAt)
			}
		}
		m.placesKept(n, time.Duration(r.Up)*time.Second)
		m.sourceWaitOf(n)
		if notBegun {
			m.orderAnew(m.Jobs[n.JobID])
		}
	}
	m.save()
	return n, nil
}

// mayBindPlatform: whether a reader that says it reads VM ref of connection
// c (RegisterReq.SourceURL, Via, VMRef: its own word) is taken as that VM.
// The node then counts as that VM of that connection (its scope, its
// listing, a batch's source), so the credential it enrolled with decides:
//   - the manager's own readers (its agent key), the old enrollment secret,
//     and an install code an admin made: any connection;
//   - a reader code a collector or Hyper-V host asked for (child): only the
//     connection that collector or host serves;
//   - an install code made for an account: only a connection in that
//     account's scope;
//   - its own id and secret (scope nil): only the connection it is bound
//     to already.
//
// Otherwise it stays an agent of its own, in its account's scope. m.mu
// held.
func (m *Manager) mayBindPlatform(n *Node, c *Connection, scope *enrolScope) bool {
	if scope == nil {
		return n.Conn == c.Name
	}
	switch scope.how {
	case "agent-key", "legacy", "test":
		return true
	case "child":
		p := ""
		if scope.code != nil {
			p = scope.code.ParentName
		}
		return p != "" && (c.Collector != nil && c.Collector.Name == p || c.Kind == "hyperv" && c.Name == m.hypervConnName(p))
	case "code":
		if scope.account == "" {
			return true
		}
		a := m.Accounts[scope.account]
		return a != nil && !a.Disabled && (a.Role == RoleAdmin || m.connIn(a, c.Name))
	}
	return false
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
//
// Not a copy that is given up for good (cutagain.go): LostPass is 0 then.
func (m *Manager) resumeLost(j *Job, r *Report) bool {
	if j.LostPass == 0 || r.Pass == 0 || len(j.Passes) == 0 || j.busy != "" {
		return false
	}
	if r.SourceLook != nil || r.ServicesHeld != nil || r.Services != nil && r.Services.Back || m.lostWentOn(j, r) {
		return false // the answer to another order; or not what the source is any more
	}
	thenCutover := false
	switch {
	case j.State == "failed" && r.Pass == j.LostPass && j.PassNo == j.LostPass && !(r.Done && r.Error != ""):
		// The source reports on the pass that was given up.
	case (j.State == "syncing" || j.State == "cutover") && r.Done && strings.HasPrefix(r.Error, SourceBusy) && r.Pass == j.PassNo && j.PassNo == j.LostPass+1 && len(j.Passes) >= 2:
		// A new pass was started and refused: withdraw it.
		thenCutover = j.Passes[len(j.Passes)-1].Final && !j.Passes[len(j.Passes)-2].Final
		j.Passes = j.Passes[:len(j.Passes)-1]
		j.PassNo--
	default:
		return false
	}
	p := &j.Passes[len(j.Passes)-1]
	p.Error, p.OK, p.Seconds, j.final = "", false, 0, p.Final
	p.Compared, p.Changed, p.Wire = 0, 0, 0 // its result adds up from nothing (passDone)
	j.State = "syncing"
	// Nor does one wait for it any more (backInLine).
	j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey, j.SourceWait, j.AheadOfLine = nil, "", "", 0, 0, "", nil, false
	if p.Final {
		j.State = "cutover"
		j.ThenCutover, j.CutoverUntil = false, nil // no copy comes before it now (retryFromTheCopy)
		// Its source is off for this cutover still: a reader that was told to put it
		// back does not while it has this copy, and would have said it (lostGone).
		var cards []NetCard
		if a := j.SrcBackAsk; a != nil {
			cards = a.Cards
		} else if r.SourceNetOff != nil {
			cards = r.SourceNetOff.Cards
		}
		if j.SrcOffFinal != "" && !j.SrcWasOff {
			j.stillOurs(j.SrcOffFinal == "net-off", cards)
		}
		j.SrcBackAsk, j.SrcDown = nil, nil
	}
	j.Detail, j.FailedStep, j.LostPass, j.takenUp = "", "", 0, true
	// The tries already spent still count (the lab, release 142: a pass
	// lost and taken up again and again said "automatic try 1 of 5" each
	// round): the count starts anew when the copy moves data again
	// (dataSeen) or ends well.
	if j.RetryWhy != "" {
		j.RetryNo, j.RetryMax = 0, 0
	}
	j.RetryAt, j.RetryFinal, j.RetryWhy = nil, false, ""
	if thenCutover {
		j.copyComesFirst(m.now(), 0)
	}
	msg := "the source reports again and is still running this copy: after the interruption it reached the new VM again by itself and goes on where it was (blocks already delivered are not sent again). The copy counts as running; nothing is started anew"
	if thenCutover {
		msg += ". The cutover that was asked for follows when this copy is finished"
	}
	j.logStep(trace.Info, "pass.resumed", trace.PhOK, msg, trace.F{"pass": j.PassNo})
	return true
}

// dataMoved notes when the count of bytes a new VM wrote changes.
func (n *Node) dataMoved(now time.Time) {
	var st struct {
		Written int64 `json:"written"`
	}
	if json.Unmarshal(n.Status, &st) != nil || st.Written == n.written {
		return
	}
	n.written, n.movedAt = st.Written, now
}

// stillArriving: the new VM of j reports, and wrote data of the copy not
// long ago. A source whose disk is taken by another program can fail to
// answer the manager for minutes while its copy goes on (the lab,
// 2026-12-22: a virus scan on Windows, the copy shown as failed and taken
// back a minute later): what arrives says that it is there. m.mu held.
func (m *Manager) stillArriving(j *Job) bool {
	rcv := m.Nodes[j.Receiver]
	return rcv != nil && rcv.online() && !rcv.movedAt.IsZero() && m.now().Sub(rcv.movedAt) <= m.silentAfter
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
	if copied && j.State != "done" {
		m.recordLost(j)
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
			if j.RecordLost != nil {
				j.RecordLost.Copy = true // a person's pause and resume keep it (copyGoesOn)
			}
			if j.QueuedAt != nil {
				msg += "That copy waits its turn now and then starts by itself, so a later cutover is short again"
			} else {
				msg += "That copy was started now, so a later cutover is short again"
			}
		}
	} else if j.Back != nil && j.State == "failed" && j.FailedStep == stepGoBack {
		// After going back nothing is started by itself (goback.go): a
		// person went back for a reason, and decides when this machine is
		// copied to again (the lab, release 143, asked why this differs
		// from a reimage of a machine that waits between copies).
		msg += "No copy is started by itself, because a person went back after the cutover: hcimig does not copy or cut this machine over again until somebody asks. That compare runs with the next copy; a cutover asked for before it runs it first, with the source on, and takes that much longer"
	} else {
		msg += "Run a copy before the cutover: a cutover asked for before it runs that compare first, with the source on, and takes that much longer"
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
		// Served only while it is the job's new VM: one another machine
		// replaced gets no token (jobtoken.go).
		if j := m.Jobs[n.JobID]; j != nil && j.Receiver == n.ID {
			m.lookStart(j)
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
	if j.Receiver != "" && j.Receiver != n.ID {
		if old := m.Nodes[j.Receiver]; old != nil && old.JobID == j.ID {
			old.JobID = ""
		}
		m.newJobToken(j, "another machine is bound as its new VM")
	}
	j.Receiver, n.JobID, j.NewVMBack = n.ID, j.ID, nil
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
	if l := cpuShort(j, n); l != "" && !logHolds(j, "preflight: "+l) {
		m.logEvent(j, "preflight: "+l, trace.Event{Level: trace.Warn, Step: "preflight", Msg: "preflight: " + l, F: trace.F{"cpu_level": n.Hardware.CPULevel, "needs": j.Spec.CPULevel}})
	}
	m.lookStart(j)
	m.serve(j, n)
	if m.startsThen(j) {
		// Whether its source is there matters at that time, not now.
	} else if j.AutoStart && len(j.Passes) == 0 {
		// "Save and start": the first copy needs no further click.
		if m.srcPutBack(j) {
			j.PausedCopy = true // it starts when the VM is added again (copyGoesOn)
		} else if err := m.startPass(j, false); err != nil && m.waitsOn(j) {
			// Set up while its source was away: it was told to start by itself, and does.
		} else if err != nil {
			j.Detail = "the first copy could not be started by itself: " + err.Error()
			j.logStep(trace.Warn, "job.auto-start", trace.PhFail, j.Detail+". Start it from the machine's page", nil)
		} else if j.QueuedAt != nil {
			j.logStep(trace.Info, "job.auto-start", trace.PhOK, "the new VM reported in: the first copy waits its turn and then starts by itself (Save and start)", nil)
		} else {
			j.logStep(trace.Info, "job.auto-start", trace.PhOK, "the new VM reported in: the first copy starts by itself (Save and start)", nil)
		}
	}
}

// cpuShort: the new VM's processor, as its boot image sees it, lacks what
// the machine's system is known to need. "" when it does not, or when one of
// the two is not known.
func cpuShort(j *Job, n *Node) string {
	if j.Spec == nil || n.Hardware == nil || n.Hardware.CPULevel == 0 || n.Hardware.CPULevel >= j.Spec.CPULevel {
		return ""
	}
	return fmt.Sprintf("the new VM's processor has no %s: this system needs it and will not start. Before the cutover, power the new VM off, give it a newer CPU model on the platform (the VM's settings, CPU type; Haswell or later, one that every node of the cluster runs) and press \"Start it from the boot image again\"", dest.CPULevelText(j.Spec.CPULevel))
}

func (m *Manager) serve(j *Job, n *Node) {
	c := Command{Cmd: "serve", Job: j.ID, Token: j.Token, Pass: j.PassNo, NewDisks: m.newDisks(j, n)}
	c.Tools = m.toolsFor(j, n)
	if j.Path != "direct" {
		c.Relay = m.relayFor(n)
	}
	m.enqueue(n, c)
}

// poll blocks until there is a command for the node or the wait expires.
func (m *Manager) poll(id, secret string, status json.RawMessage, wait time.Duration) ([]Command, error) {
	return m.pollCtx(context.Background(), id, secret, nodeWord{Status: status}, wait)
}

// pollCtx is poll for a caller that can go away (ctx: its request). A
// long poll whose program has ended is still waiting here: an agent that
// updates itself ends while its poll waits, and its new program enrols
// again with the same id and secret. A command queued meanwhile (a verify
// 2 s after the update, the lab) woke the old, dead poll, which took it
// and wrote it to a closed connection: the copy never began. Such a poll
// now takes nothing and leaves the queue to the living one; so does a poll
// after which the node has sent another one (its connection broke, and
// nothing said so here).
func (m *Manager) pollCtx(ctx context.Context, id, secret string, said nodeWord, wait time.Duration) ([]Command, error) {
	m.mu.Lock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) {
		m.mu.Unlock()
		return nil, errors.New("unknown node: enroll again")
	}
	back := n.left() != ""
	n.LastSeen, n.SetBack = time.Now(), nil
	n.askedAt = n.LastSeen
	m.backSourceSeen(n) // a source that went back is on again (goback.go)
	m.goneSourceSeen(n) // one that was given up as gone (fromcopy.go)
	m.newVMSeen(n)
	n.pollNo++
	mine := n.pollNo
	n.nodeSaid(&said)
	m.addrSaid(n, said.Managers)
	m.recordSaid(n, said.Record)
	status := said.Status
	if len(status) > 0 {
		news := !bytes.Equal(n.Status, status)
		n.Status = status
		n.statusSeq++
		if news && n.Kind == "hyperv-host" {
			m.hostMemory(n)
		}
		if n.Kind == "receiver" {
			n.dataMoved(m.now())
			m.receiverRun(n)
			m.strayCopy(n)
			m.testStatus(n)
			m.fromCopyStatus(n)
			m.addrLookStatus(n)
			m.netsLooked(n)
			m.netsLook(n)
			m.aheadTick(n)
			m.lookStatus(n)
		}
	}
	if n.Kind == "collector" || n.Kind == "hyperv-host" {
		if len(status) > 0 {
			m.collectorSignIn(n)
		}
		m.reconcileCollector(n)
		m.autoUpdateCollector(n)
		m.autoUpdateHost(n)
		m.nodeChecks(n)
	}
	if n.Kind == "agent" {
		m.notRemoved(n)
		m.removalAgain(n)
		m.autoUpdateAgent(n)
		if n.NextSecret != "" && !n.secretHanded {
			m.handSecret(n) // it waited in the memory of the manager before this one
		}
		if back {
			m.sourceWaitOf(n)
		}
	}
	wake, end := n.wake, time.Now().Add(wait)
	var q []Command
	for nothing := len(n.queue) == 0 && len(n.given) == 0; ; nothing = true {
		if nothing {
			m.mu.Unlock()
			select {
			case <-wake:
			case <-time.After(time.Until(end)):
			case <-ctx.Done():
			}
			m.mu.Lock()
		}
		upTo := m.ordersOnDisk(n)
		if m.Nodes[id] != n || !m.secretOK(n, secret) {
			// Enrolled again meanwhile: what is queued (attach carries a
			// platform password) goes only to a poll with the new secret.
			m.mu.Unlock()
			return nil, errors.New("unknown node: enroll again")
		}
		if err := ctx.Err(); err != nil || n.pollNo != mine {
			// Its caller is gone: nothing is taken. Woken for a command, the
			// wake goes on to a poll that is alive.
			if n.pollNo == mine {
				n.cutAt = time.Now() // (left)
			}
			if len(n.queue) > 0 {
				select {
				case n.wake <- struct{}{}:
				default:
				}
			}
			m.mu.Unlock()
			return nil, err
		}
		q = m.takeOrders(n, upTo)
		if len(q) > 0 || len(n.queue) == 0 || !time.Now().Before(end) {
			break
		}
		// What waits cannot be written down now (statefault.go): it goes
		// out when that works again, with this poll or a later one.
	}
	if len(q) > 0 {
		n.takenSeq, n.tookAt = n.statusSeq, time.Now()
	}
	if !n.offAt.After(n.askedAt) && !n.pokedAt.After(n.askedAt) && !m.movedAfter(n.askedAt, n.WAN) {
		// Not when its machine went off, when it was asked whether it still runs
		// (answers), or when the address it called at is gone, while this poll
		// waited: the poll's end is no word of it.
		n.LastSeen = time.Now()
	}
	for i, c := range q {
		if c.Cmd == "poweroff" {
			n.switchedOff() // it takes the command now and is gone
		}
		if c.Relay != "" {
			q[i].Relay = m.relayFor(n) // as it is reached now, not when the order was given
		}
	}
	m.mu.Unlock()
	return q, nil
}

// Report is posted by an agent while and after it runs a command.
type Report struct {
	Job      string               `json:"job"`
	Progress *transfer.Progress   `json:"progress,omitempty"`
	Result   *transfer.SendResult `json:"result,omitempty"`
	Error    string               `json:"error,omitempty"`
	// Speed (with Progress): what the copy keeps to now (timeshare.go).
	Speed *SpeedWay `json:"speed,omitempty"`
	Done  bool      `json:"done"`
	Log   string    `json:"log,omitempty"`
	Pass  int       `json:"pass,omitempty"` // the pass it reports on (0: not said)
	// Order (a copy the reader did not take: SourceBusy and the like): the
	// mark of the order it answers. The report is repeated until it is
	// heard, and pass numbers are used again after a refusal.
	Order string `json:"order,omitempty"`
	// Uninstall: the node removed hcimig from its machine and is exiting.
	Uninstall *UninstallResult `json:"uninstall,omitempty"`
	// Stopped: this end-of-pass report is the answer to "abort" (the pass
	// ended because the operator stopped it). StopRefused: the source could
	// not stop the pass, and why (the guest adaptation had begun).
	Stopped     bool   `json:"stopped,omitempty"`
	StopRefused string `json:"stop_refused,omitempty"`
	// Paused (the end of a final copy): the source's writes are still
	// paused, as Command.HoldPause asked (pausehold.go).
	Paused bool `json:"paused,omitempty"`
	// NetShutMS (during a final copy and at its end): for how long the
	// source's network has been shut, as Command.ShutNet asked; 0: it is not
	// (netshut.go).
	NetShutMS int64 `json:"net_shut_ms,omitempty"`
	// SourceOff: the reader shut the source VM down before this final copy
	// (Command.ShutdownFirst) and it is off.
	SourceOff bool `json:"source_off,omitempty"`
	// SourceWasOff: the source VM was off already when this final copy
	// was to shut it down; the reader did nothing to it.
	SourceWasOff bool `json:"source_was_off,omitempty"`
	// SourceCut (with SourceOff): it did not shut down, its power was cut.
	SourceCut *PowerCut `json:"source_cut,omitempty"`
	// OffWait: the reader told the source VM to shut down, and it is still on
	// (offwait.go).
	OffWait *OffWait `json:"off_wait,omitempty"`
	// NotEmpty (with Error): a disk that was to be new and empty (Command.EmptyDisks)
	// and cannot be.
	NotEmpty *inventory.DiskNeed `json:"not_empty,omitempty"`
	// SourceEncrypted (a reader through a platform, with the first
	// progress of a copy): what opening the disks found encrypted, by disk
	// name (inventory.Disk.Encrypted). The reader's look at the VM, which
	// carries it too, is taken only between copies: a first copy of hours
	// told the pre-check only at its end (the lab, release 148).
	SourceEncrypted map[string]string `json:"source_encrypted,omitempty"`
	// SourcePower, SourcePowerAt (a reader through a platform): the
	// source VM's power when this copy opened it, "on" | "off" (a VM that
	// is off is read without a snapshot), and when. "": not said.
	SourcePower   string    `json:"source_power,omitempty"`
	SourcePowerAt time.Time `json:"source_power_at,omitempty"`
	// SourceWay (the end of a copy, the reader of a Nutanix or SCP VM): how the disks
	// came from the platform (readway.go).
	SourceWay *platform.Way `json:"source_way,omitempty"`
	// SourceNetOff: the reader took the source VM off the network before
	// this final copy (Command.DisconnectFirst); the cards it disconnected.
	SourceNetOff *NetOff `json:"source_net_off,omitempty"`
	// SourceDone (the end of a final copy, a reader through a platform):
	// what it did to its VM before that copy: "off", "was-off", "net-off"
	// (with the fields above, once more), "nothing", "unknown" (it told the VM
	// to shut down, and the platform does not say whether it did: what was
	// ordered stands) or "unsure" (its shutdown failed and it ran on, and it may
	// go off later all the same: the order stands too, Job.SrcOffOrder). The word
	// said at once can go lost; this one is repeated until it is answered. "": a
	// reader from before 2026-12-24.
	SourceDone string `json:"source_done,omitempty"`
	// Shadow (the end of a copy, a Windows agent): how the volumes were
	// held for it (winsource.go).
	Shadow *ShadowNote `json:"shadow,omitempty"`
	// Versions (the end of a copy, a Windows agent): Job.Versions; nil: it did not
	// look at this copy.
	Versions *inventory.Versions `json:"versions,omitempty"`
	// Moment (the end of a copy, the agent of a running Linux machine): how
	// a final copy of it comes to one moment (onemoment.go).
	Moment *SourceMoment `json:"moment,omitempty"`
	// Services (before a final copy reads anything, an agent on the source's
	// own system): the services it stopped as Command.StopServices asked;
	// and later, that it started them again (Back).
	Services *ServicesReport `json:"services,omitempty"`
	// SourceLook: a reader's answer to CmdSourceLook (srclook.go).
	SourceLook *SourceLook `json:"source_look,omitempty"`
	// ServicesHeld: an agent's answer to CmdServicesLook (svcback.go).
	ServicesHeld *ServicesHeld `json:"services_held,omitempty"`
	// SourceLeft (the end of a copy, and the answer to CmdTidySource): what
	// of hcimig's stays on the source VM (srcleft.go).
	SourceLeft *LeftWord `json:"source_left,omitempty"`
	// HostClock (the end of a copy that did not begin for it): what
	// Command.AskClock found.
	HostClock *HostClock `json:"host_clock,omitempty"`
	// TrackingReset (the end of a copy that failed or was stopped): what
	// became of Command.ResetTracking before that, as SendResult says it of
	// a copy that ended well.
	TrackingReset string `json:"tracking_reset,omitempty"`
	// Stood (the end of a copy of a running VMware VM that was not its final
	// one): how long the VM stood still for it (stood.go).
	Stood *platform.Stood `json:"stood,omitempty"`
}

// ServicesReport is a source's word on the services it stopped before a
// final copy: every one it stopped, those that depend on the chosen ones
// included, in the order it stopped them.
type ServicesReport struct {
	Stopped []string `json:"stopped,omitempty"`
	// Back: this is its word on starting them again instead: what runs
	// again, what could not be started ("name: why"), and why it did it.
	// Neither: nothing it had stopped was still stopped.
	Back    bool     `json:"back,omitempty"`
	Started []string `json:"started,omitempty"`
	Failed  []string `json:"failed,omitempty"`
	Why     string   `json:"why,omitempty"`
}

// NetCard is one network card of a source VM that its reader disconnected
// through the platform, with what the reader needs to connect it again as
// it was. The manager keeps it and hands it back; it reads none of it.
type NetCard struct {
	ID   string `json:"id"`             // the platform's own id of the card
	Name string `json:"name,omitempty"` // its label there
	Net  string `json:"net,omitempty"`  // where it was connected (Hyper-V: the virtual switch)
	Was  string `json:"was,omitempty"`  // its connect settings before (VMware)
}

// NetOff is a reader's word that it took a source off the network.
type NetOff struct {
	Cards []NetCard `json:"cards,omitempty"`
}

func (m *Manager) report(id, secret string, r *Report) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) {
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
	if r.Done && r.Error == "" && j.State == "cutover" {
		// Before the order to go off, which the end of the final copy brings: a
		// machine that is off takes no new secret, and the agent on the new VM
		// signed in as the source (the lab, 2026-12-25).
		m.rekeySource(n)
	} else if r.Done {
		// A copy of this machine ended: its node file on the copied disks
		// stops proving anything (rekeySource).
		defer m.rekeySource(n)
	}
	if r.Order != "" && r.Order != j.passOrder {
		return nil // it did not take an order that is withdrawn already: heard before
	}
	defer m.sourceWord(n, j, r) // an earlier copy it still ended is over
	if n.AgentFiles != nil && n.AgentFiles.InGuest && (r.SourceOff || r.SourceWasOff || r.SourceNetOff != nil || r.OffWait != nil) {
		// Only a reader through the platform shuts its VM down or takes it
		// off the network before a final copy (shutdownFirst,
		// disconnectFirst): an agent inside the machine cannot outlive
		// that, so such a word from it is not taken.
		m.tr.Event(trace.Warn, "report", fmt.Sprintf("%s %q, an agent inside its machine, said its machine is off or off the network: not taken (only a reader through the platform says that)", n.Kind, n.Name), trace.F{"node_id": id, "job": j.ID})
		r.SourceOff, r.SourceWasOff, r.SourceNetOff, r.SourceDone, r.OffWait = false, false, nil, "", nil
	}
	if r.Log != "" {
		j.logf("source: %s", r.Log)
	}
	if r.Done && r.Paused && r.Error == "" && (r.Pass == 0 || r.Pass == j.PassNo) {
		m.sourcePaused(j)
	}
	m.netShutSaid(j, r)
	if r.Services != nil && (r.Pass == 0 || r.Pass == j.PassNo) {
		if r.Services.Back {
			m.servicesBackSaid(j, r.Services)
			m.save()
		} else if j.State == "cutover" || len(j.SrcServices) > 0 {
			m.servicesSaid(j, r.Services)
			m.save()
		}
	}
	if r.Done && r.Error == "" && (r.Pass == 0 || r.Pass == j.PassNo) && j.State == "cutover" && j.busy == "" {
		m.servicesNotHeard(j)
	}
	if r.Done && r.Shadow != nil && (r.Pass == 0 || r.Pass == j.PassNo) && (j.State == "syncing" || j.State == "cutover") && j.busy == "" {
		m.shadowSaid(j, r)
	}
	if v := r.Versions; r.Done && v != nil && (r.Pass == 0 || r.Pass == j.PassNo) && j.State == "syncing" && j.busy == "" {
		if j.Versions = v; v.States <= 0 || v.Since.IsZero() {
			j.Versions = nil
		} else {
			j.Versions.Since = v.Since.UTC().Truncate(time.Second) // Windows says it in its own zone
		}
	}
	if r.Done && r.TrackingReset != "" && (r.Pass == 0 || r.Pass == j.PassNo) && j.State == "syncing" && j.busy == "" {
		m.resetSaid(j, r.TrackingReset)
	}
	if r.Done && r.Error == "" && r.Moment != nil && (r.Pass == 0 || r.Pass == j.PassNo) && j.State == "syncing" && j.busy == "" {
		m.momentSaid(j, r.Moment)
	}
	if r.Done && r.Stood != nil && (r.Pass == 0 || r.Pass == j.PassNo) && j.State == "syncing" && j.busy == "" {
		m.stoodStill(j, r.Stood)
	}
	if r.SourceLook != nil {
		m.sourceLookSaid(j, r.SourceLook)
	}
	if h := r.ServicesHeld; h != nil {
		h.Job = j.ID
		m.servicesHeldSaid(n, h)
		m.servicesLooked(j, h)
		m.groupPoke(j)
	}
	if r.SourceLeft != nil {
		m.sourceLeftSaid(j, r.SourceLeft)
	}
	if len(r.SourceEncrypted) > 0 && (r.Pass == 0 || r.Pass == j.PassNo) {
		m.encryptedFromCopy(j, n, r.SourceEncrypted)
	}
	if p := r.SourcePower; (p == "on" || p == "off") && (r.Pass == 0 || r.Pass == j.PassNo) {
		at := r.SourcePowerAt
		if at.IsZero() || at.After(time.Now()) {
			at = time.Now()
		}
		m.notePower(m.Nodes[j.SourceNode], p == "off", at)
		if d := j.SrcDown; p == "on" && d != nil && !d.Net && at.After(d.At) {
			m.srcUp(j, "The source runs (its reader found it running at "+clockAt(at)+")")
		}
	}
	m.sourceOffSaid(j, r)
	m.offWaitSaid(j, r)
	noteWay(j, r)
	if r.Progress != nil && r.Progress.Phase == "opening" {
		// Its source is still being opened: nothing was read yet. Reports can
		// overtake each other, so one that comes late says nothing.
		if r.Pass == j.PassNo && (j.Progress == nil || j.Progress.Phase == "opening" || j.progPass != r.Pass) {
			j.Progress, j.progPass = r.Progress, r.Pass
		}
	} else if r.Progress != nil {
		j.paceVia = siteKey(m.Nodes[j.SourceNode]) != ""
		j.paceFeed(r.Progress)
		if r.Pass == 0 || r.Pass == j.PassNo {
			m.cpuWatch(j, n, r.Progress)
		}
		moved := progressAdvanced(j.Progress, r.Progress)
		data := j.progPass == r.Pass && dataMoved(j.Progress, r.Progress)
		j.Progress, j.progPass = r.Progress, r.Pass
		if moved && (r.Pass == 0 || r.Pass == j.PassNo) {
			j.progressSeen(m.now())
		}
		if r.Speed == nil || !r.Speed.Stands {
			j.leftSeen(r.Progress, r.Pass, m.now())
		}
		if data && (r.Pass == 0 || r.Pass == j.PassNo) {
			m.dataSeen(j, m.now())
		}
		m.speedSeen(j, r)
	}
	if m.resumeLost(j, r) {
		m.save()
		if strings.HasPrefix(r.Error, SourceBusy) {
			return nil // that answer is dealt with: the earlier pass runs on
		}
	}
	if m.sourceRefused(j, n, r) {
		m.save()
		return nil // the copy waits until the source is free (sourcewait.go)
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
		if (j.State != "syncing" && j.State != "cutover") || (r.Pass != 0 && r.Pass != j.PassNo) || j.busy != "" || j.GroupWait != nil {
			m.jt(j).Event(trace.Debug, "report", fmt.Sprintf("a late or repeated report of the end of a copy is ignored (copy %d; this machine is %s at copy %d)", r.Pass, j.State, j.PassNo),
				trace.F{"report_pass": r.Pass, "state": j.State})
			return nil
		}
		m.hostClockSaid(j, r)
		m.passDone(j, r.Result, r.Error)
		if r.NotEmpty != nil {
			m.emptyFound(j, []inventory.DiskNeed{*r.NotEmpty})
		}
		m.save()
		m.groupPoke(j)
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
	kept := m.pairs != nil
	m.pairs = nil // nobody else goes by it, and it is made anew after this
	m.mu.Unlock()
	var err error
	func() {
		defer func() {
			m.mu.Lock()
			if j.busy = ""; kept && m.pairs == nil {
				m.pairs = &pairIdx{}
			}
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
// several, the caller must choose. A destination the manager set up by
// itself (an SCP pool with one network to copy on, scpauto.go: "auto")
// counts only while no person has set one up: it must not turn "the one
// destination" of a working set-up into "say which". m.mu held.
func (m *Manager) defaultDestination() (string, error) {
	var real, byItself []string
	for name, d := range m.Dests {
		switch {
		case d.Driver == "manual":
		case d.Params["auto"] == "1":
			byItself = append(byItself, name)
		default:
			real = append(real, name)
		}
	}
	if len(real) == 0 {
		real, byItself = byItself, nil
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

// otherProcessor: why this machine cannot become a new VM because of its
// processor ("" when it can). The new VM is made with an x86 processor and
// the boot image that adapts the copy is x86: an ARM system copied there
// never starts. A copy that is left as it is (adapt off) may have another
// purpose and is let through.
func otherProcessor(mc *inventory.Machine, asIs bool) string {
	if asIs || mc.Platform != "linux" && mc.Platform != "windows" || mc.Arch != "arm64" {
		return ""
	}
	return "this machine has an ARM processor (ARM64, aarch64) and the new VM would have an x86 one: its system cannot start there. hcimig moves x86 machines only; install the application new on an x86 system, or keep the machine on ARM hardware"
}

func (m *Manager) createJob(j *Job) (*Job, error) {
	if err := checkJobParams(j.Params); err != nil {
		return nil, err
	}
	if err := checkCopyLimits(j.Path, j.LimitMbps, j.IntervalMin); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	times, err := m.newTimes(j.Times, j.LimitMbps, j.Params, j.zone)
	if err != nil {
		return nil, err
	}
	n := m.Nodes[j.SourceNode]
	if n == nil || n.Kind != "agent" || n.Machine == nil {
		return nil, errors.New("pick an enrolled source")
	}
	for _, e := range m.Jobs {
		if e.SourceNode == j.SourceNode && e.State != "done" {
			return nil, existsErr{fmt.Errorf("source %q already has job %q", n.Name, e.Name)}
		}
	}
	if why := otherProcessor(n.Machine, j.Params["adapt"] == "off"); why != "" {
		return nil, errors.New(why)
	}
	// "Pause writes for the final copy" is kept only where hcimig can do it
	// (winsource.go): the command line and a batch send it for every
	// source, and a record that says "paused" for one that was not is false.
	freezeAsked := j.Freeze && freezeIdle(n)
	if freezeAsked {
		j.Freeze = false
	}
	if names := namesApart(n, stopServices(j)); len(names) > 0 {
		if err := stopServicesFit(n, names); err != nil {
			return nil, err
		}
		j.Params["stop_services"] = strings.Join(names, ",")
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
	if len(j.Disks) > 0 {
		for _, d := range j.EmptyDisks { // a request may name them apart
			if !containsFold(j.Disks, d) {
				j.Disks = append(j.Disks, d)
			}
		}
	}
	mach := *n.Machine.WithUSB(j.Disks)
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
		if err := chosenDisksExist(j.Disks, everyDisk(n.Machine, false)); err != nil {
			return nil, err
		}
		j.DisksLeft = disksNotChosen(mach.Disks, keep)
		mach.Disks = inventory.OrderBootFirst(keep)
	}
	if len(j.EmptyDisks) > 0 {
		if err := checkEmpty(n, mach.Disks, j.EmptyDisks); err != nil {
			return nil, err
		}
		if len(j.Disks) == 0 {
			for _, d := range mach.Disks {
				j.Disks = append(j.Disks, d.Name)
			}
		}
		asked := j.EmptyDisks
		j.EmptyDisks = nil
		for _, d := range mach.Disks { // by their own names, in their order
			if containsFold(asked, d.Name) {
				j.EmptyDisks = append(j.EmptyDisks, d.Name)
			}
		}
	}
	j.DiskPlaces, j.LeftPlaces = diskPlaces(mach.Disks, everyDisk(n.Machine, j.Plain))
	// The firmware of the new VM follows the source (one started from the boot
	// image: what its disks can be started with, StartsAs). Only a disk image
	// file cannot say how its machine started: there it is read off the
	// partition table (a disk with both a BIOS-boot and an EFI partition,
	// as cloud images have, is taken as BIOS), and the job may say it.
	starts := mach.Disks
	if j.Plain {
		starts = n.Machine.Disks // (the plan of plain disks does not say it)
	}
	if mach.BootImage {
		mach.Firmware = inventory.StartsAs(mach.Firmware, starts) // (an older image says how it was started)
	}
	if v := j.Params["firmware"]; v != "" {
		if mach.Platform != "image" {
			return nil, fmt.Errorf("this source says how it starts (%s) and its new VM is made the same way; the setting firmware=%s is for a source that is a disk image file only", firstOf(mach.Firmware, "bios"), v)
		}
		mach.Firmware = v
	}
	cardsLine, err := chooseCards(j, &mach)
	if err != nil {
		return nil, err
	}
	j.Spec = dest.SpecFor(&mach, j.Name, j.KeepMAC)
	j.Spec.TPM = tpmFor(j, &mach)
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
	t, d, err := m.resolveTarget(m.Mappings, j.Target, j.Destination, cardNets(j, n, n.Origin), n.Name, j.Spec.NICs, waveT, j.acct)
	if err != nil {
		return nil, err
	}
	j.Target, j.Destination = t, d
	if m.Dests[j.Destination] == nil {
		return nil, fmt.Errorf("destination %q is not configured", j.Destination)
	}
	coresLine := m.evenCores(j)
	m.offToo(j, n)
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
	// Its application group (appgroup.go): checked before anything is
	// kept, joined once the job has its id.
	appGroup, appTier := strings.TrimSpace(j.AppGroup), j.AppTier
	j.AppGroup, j.AppTier, j.GroupWait = "", 0, nil
	byRule, ruleSkip := "", ""
	fromList := j.Plan != nil && strings.TrimSpace(j.Plan.Group) != "" // an imported list names one: joined below (planGroup)
	if appGroup == "" && fromList {
		// The list comes before a mapping rule, after a group named for
		// this machine itself.
	} else if appGroup == "" {
		// None named: the first mapping rule that matches the machine may
		// name one. A group that cannot take it now (it is cutting over)
		// does not refuse the machine: it is added without a group.
		// For an account, only a group it may use: one more machine from
		// another scope would hide the group from its own operator.
		if g, t, rule := m.Mappings.groupOf(n.Origin, n.Name); g != "" && m.appGroupCheck(g, t) == nil {
			if err := m.groupMayJoin(j.acct, g); err != nil {
				ruleSkip = fmt.Sprintf("not put into application group %s, which mapping rule %s names: %v", g, rule, err)
			} else {
				appGroup, appTier, byRule = g, t, rule
			}
		}
	} else if err := m.appGroupCheck(appGroup, appTier); err != nil {
		return nil, err
	}
	j.ID, j.Token, j.State, j.Created = proto.NewToken()[:10], proto.NewToken(), "new", time.Now()
	n.JobID = j.ID
	j.Origin, j.SourceRef = n.Origin.clone(), n.VMRef
	m.track(j)
	if appGroup != "" {
		if err := m.assignAppGroup(j, appGroup, appTier, true); err != nil {
			j.logStep(trace.Warn, "job.option", trace.PhFail, "not put into application group "+appGroup+": "+err.Error(), nil)
		} else if byRule != "" {
			j.logStep(trace.Info, "job.option", trace.PhOK, "its application group was given by mapping rule "+byRule, trace.F{"app_group": appGroup, "rule": byRule})
		}
	} else if fromList {
		m.planGroup(j, j.acct)
	}
	if ruleSkip != "" {
		j.logStep(trace.Warn, "job.option", trace.PhFail, ruleSkip, nil)
	}
	j.logStep(trace.Info, "job.create", trace.PhOK, fmt.Sprintf("job created for source %q: %d disk(s), firmware %s", n.Name, len(j.Spec.DiskMB), j.Spec.Firmware),
		trace.F{"source": n.Name, "source_id": n.ID, "destination": j.Destination, "target": j.Target, "path": j.Path, "interval_min": j.IntervalMin, "keep_mac": j.KeepMAC, "keep_uuid": j.KeepUUID,
			"freeze": j.Freeze, "disks": j.Disks, "spec": j.Spec, "os": mach.OS, "firmware": mach.Firmware})
	if j.FoundOff != nil {
		j.logStep(trace.Info, "job.option", trace.PhOK, "the source is switched off, so the new VM is left off too at the end of the cutover. It is started after all when the source is seen running before that, or when you choose the start in this machine's settings", trace.F{"start_destination": false, "source_off": true})
	}
	if coresLine != "" {
		j.logStep(trace.Info, "job.create", "", coresLine, trace.F{"cores": j.Spec.CPUs, "source_cores": mach.CPUs})
	}
	if cardsLine != "" {
		j.logStep(trace.Info, "job.create", "", cardsLine, trace.F{"cards": len(mach.NICs), "cards_left": j.CardsLeft, "chosen": j.Cards})
	}
	if l := usbQuiet(&mach); len(l) > 0 {
		j.logStep(trace.Info, "job.create", "", "on USB and not chosen, so not copied: "+strings.Join(l, ", "), trace.F{"usb_left": l})
	}
	if freezeAsked {
		m.freezeSay(j, n, "set-up")
	}
	if names := stopServices(j); len(names) > 0 {
		j.logStep(trace.Info, "job.option", trace.PhOK, "services to stop on the source for the final copy, as chosen at set-up: "+strings.Join(names, ", "), trace.F{"stop_services": names})
		m.stopServicesCheck(j)
	}
	if p := j.Plan; p != nil && p.List != "" {
		j.logStep(trace.Info, "plan.apply", trace.PhOK, "added from an imported list of machines: "+planWords(p, j.Wave), trace.F{"list": p.List, "key": p.Key, "plan": p, "wave": j.Wave})
	}
	if j.Plain {
		var what []string
		for _, c := range j.PlainChanges {
			what = append(what, fmt.Sprintf("%s becomes the plain disk %s (%s)", c.Set, c.Disk, transfer.Human(c.Size)))
		}
		msg := "software RAID is turned into plain disks, as is the default: " + strings.Join(what, "; ")
		if len(j.PlainDropped) > 0 {
			msg += ". Not copied, because nothing else is on them: " + strings.Join(j.PlainDropped, ", ")
		}
		if len(what) > 0 { // none: the sets lie on disks that are left out
			j.logStep(trace.Info, "job.create", "", msg+". The source is only read. To copy the sets as they are, remove this machine and set it up again with that choice", trace.F{"plain_disks": true, "changes": j.PlainChanges, "dropped": j.PlainDropped})
		}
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
	if times != nil { // from here on nothing is refused any more (CreateJob may ask twice)
		j.setTimes(times)
		j.logStep(trace.Info, "job.create", "", "times and speed of its copies: "+times.Words(), trace.F{"times": times})
	}
	if at := j.FirstCopyAt; at != nil && !at.After(m.now()) {
		j.FirstCopyAt = nil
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
	if _, text := leftAloneLine(j, n, false, false); j.KeepMAC && j.StartDest && !j.ShutdownSrc && (j.SourceAfter == "" || j.SourceAfter == "keep") && strings.HasSuffix(text, sameMAC) {
		// Said when the choice is made, not only at the cutover.
		j.logStep(trace.Warn, "job.create", "", "as chosen, the new VM gets the source's MAC addresses and is started at the cutover while the source stays on the network: two machines with one MAC address on one network disturb each other, and a DHCP server gives both the same address. Choose to shut the source down or to take it off the network at the cutover, or do it by hand at that moment", nil)
	}
	if len(j.EmptyDisks) > 0 {
		j.logStep(trace.Info, "job.create", "", emptyLine(mach.Disks, j.EmptyDisks), trace.F{"empty_disks": j.EmptyDisks})
	}
	if f := m.firstCopyOf(j, n, mach.Disks, m.nameZone(j.zone)); f != nil {
		if l := f.Words(m.farOf(n) != nil, m.now()); l != "" {
			j.logStep(trace.Info, "job.create", "", l, trace.F{"round_ms": n.RoundMS, "first_copy": f})
		}
	}
	pf := Preflight(withLeft(j, n.Machine, mach))
	if lim := m.ideDisks(j); lim > 0 && len(j.Spec.DiskMB) > lim && notAdaptableOS(&mach) != "" {
		pf = append(pf, unadaptedDisksText(len(j.Spec.DiskMB), lim))
	}
	j.BitLockerAgent = bitlockerAgent(&mach, nil)
	// The new VM's TPM: what the source has and the job chose (tpm.go).
	if l := tpmLine(j, &mach); l != "" {
		pf = append(pf, l)
	}
	if l := m.uuidLine(j); l != "" {
		pf = append(pf, l)
	}
	if l := startOpenLine(&mach, starts); l != "" {
		pf = append(pf, l)
	}
	if l := m.cardsRule(j); l != "" {
		pf = append(pf, l+". If the new VM's screen stays black after the cutover, this may be why. Two ways out: more memory (until the new VM is made, in this machine's settings), or no card for those it does not need (Advanced options, when a machine is set up)")
	}
	if l := m.netLines(j, &mach); len(l) > 0 {
		j.NetSaid, pf = &l, append(pf, l...)
	}
	for _, w := range pf {
		j.addLog("preflight: " + w)
	}
	// A set of disks only partly in the migration is a warning in the
	// trail, not one of the notes (lab, release 76: it stood inside an
	// info line "preflight: 5 note(s)").
	for _, w := range leftOut(&mach) {
		m.jt(j).Log(trace.Event{Level: trace.Warn, Step: "preflight", Msg: "preflight: " + w, F: trace.F{"left_out": true}, InJobLog: contains(pf, w)})
	}
	m.jt(j).Done("preflight", fmt.Sprintf("preflight: %d note(s)", len(pf)), trace.F{"notes": pf})
	// The roles the source reported of itself are kept on the job (their
	// lines are in the notes above); a source read through its platform
	// has none yet (roles.go).
	m.rolesFromSource(j, n, true)
	n.SeenAttached, n.SeenStandIns = nil, nil // of the copies of an earlier migration
	m.takeAttached(j, n, true)
	m.takeStandIns(j, n)
	if platform.IsUntested(mach.Platform) {
		m.jt(j).Event(trace.Info, "platform", platform.UntestedNote, trace.F{"platform": mach.Platform, "support": platform.Untested})
	}
	if lvl, msg := m.readerOffNote(n); msg != "" {
		// Said before its new VM is made (the lab, 2026-12-11: set up with
		// no word, a new VM made, and never copied to).
		j.logStep(lvl, "source.reader", "", msg, trace.F{"reader": n.ID, "via": n.Via})
	}
	if n.SeenWait != nil || n.SeenScheduled != nil {
		// Of the copies of an earlier migration: these disks were not looked at yet.
		n.SeenWait, n.SeenScheduled = nil, nil
		n.Machine = seenOS(n, n.Machine)
	}
	m.restartWaitSaid(j, nil, n.Machine.RestartWaitSince)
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
func olderThanVista(os string) bool {
	os = strings.ToLower(os)
	return strings.Contains(os, "server 2003") || strings.Contains(os, "windows xp") || strings.Contains(os, "windows 2000")
}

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
	var n []string
	for _, d := range append(append([]inventory.Disk(nil), p.Disks...), p.USBDisks...) {
		n = append(n, d.Name)
	}
	return strings.Join(n, ", ")
}

// jobMachine: the source's machine as this migration reads it: with its
// software RAID turned into plain disks when the job does so (and the
// source still offers that), else as it is, its disks by the names they had
// when the migration was set up, those on USB that it copies among the others.
// Never nil for a non-nil mc.
func jobMachine(j *Job, mc *inventory.Machine) *inventory.Machine {
	if mc == nil || j == nil {
		return mc
	}
	mc = disksAsNamed(mc.WithoutCards(cardsLeft(j, mc)), j.DiskPlaces)
	if j.Plain {
		if pm, _, err := jobPlain(j, mc); err == nil {
			return pm
		}
	}
	return mc.WithUSB(j.Disks)
}

// jobPlain: the machine as a migration that turns its software RAID into
// plain disks reads it now: its sets followed by their own ids (the system
// may have numbered them anew since the migration was set up), then the
// plan's disks of this migration. moved: one line per set that the system
// calls otherwise now. mc is not changed.
func jobPlain(j *Job, mc *inventory.Machine) (*inventory.Machine, []string, error) {
	c := *disksAsNamed(mc, j.DiskPlaces)
	c.Plain = c.Plain.Clone()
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

// byWindowsAgent: the machine is read by the agent inside its running
// Windows, which reads NTFS volumes through shadow copies: Windows hands
// it a BitLocker volume decrypted. Not the boot image (it reads the disks
// as they are) and not a reader through a platform.
func byWindowsAgent(mach *inventory.Machine) bool {
	return mach != nil && mach.Platform == "windows" && !mach.BootImage
}

// bitlockerPlatformLine: the pre-check's line for a BitLocker volume read
// from outside Windows (through the platform, or by the boot image), e as
// ProbeEncrypted wrote it. Seen on a lab run (2026-12-11, Windows Server,
// HCI 6.12): locked, the new VM stopped at the recovery screen, with HCI's
// TPM 2.0 too; suspended on the source before the final copy, it started
// without a key and Resume-BitLocker was accepted there.
func bitlockerPlatformLine(disk, e string) string {
	head := fmt.Sprintf("disk %s holds a BitLocker volume (%s): it is copied as it is, still encrypted. If it is the Windows system volume, nothing can be adapted at the cutover (no VirtIO driver, no guest tools, the disk stays on IDE)", disk, e)
	if strings.HasPrefix(e, inventory.BitLockerSuspended) {
		return head + ". BitLocker is suspended on it: Windows starts without asking for the key; run Resume-BitLocker on the new VM afterwards (a volume whose key is kept by a TPM needs the new VM's TPM 2.0). For an adapted system, migrate it through the agent inside Windows"
	}
	// Windows refuses -RebootCount for a data volume (0x80310028, the
	// lab, release 148): a data volume stays suspended until it is resumed.
	return head + ", and Windows asks for the recovery key at its first start on HCI: that is expected. Have the recovery key at hand. To start without the prompt, suspend BitLocker on the source before the final copy (Suspend-BitLocker -MountPoint C: -RebootCount 0 for the system volume, plain Suspend-BitLocker -MountPoint D: for a data volume) and resume it on the new VM. For an adapted system, migrate it through the agent inside Windows"
}

// encryptedLines: the pre-check's lines for the encrypted volumes of disk
// d of mach, by the route the machine is read on.
func encryptedLines(mach *inventory.Machine, d inventory.Disk) []string {
	var w []string
	for _, e := range strings.Split(d.Encrypted, "; ") {
		if e == "" {
			continue
		}
		switch {
		case strings.HasPrefix(e, inventory.BitLockerLocked) && byWindowsAgent(mach):
			// Windows does not have it open, so the agent cannot get it
			// decrypted either: it reads the disk (source/sealed.go).
			w = append(w, fmt.Sprintf("disk %s holds a BitLocker volume that is locked in the running Windows (%s): it is copied as it is, still encrypted, and is unlocked on the new VM as on the source (password or recovery key). If you unlock it before a copy, it arrives decrypted", d.Name, e))
		case strings.HasPrefix(e, "BitLocker") && byWindowsAgent(mach):
			// The lab, 2026-12-11: volumes under BitLocker copied by the
			// agent are not encrypted on HCI.
			w = append(w, fmt.Sprintf("disk %s holds a BitLocker volume (%s). The agent reads it decrypted, so it is not encrypted on the new VM: turn BitLocker on again there after the cutover. If that needs a TPM, use the setting \"TPM 2.0 on the new VM\"", d.Name, e))
		case strings.HasPrefix(e, "BitLocker"):
			// The same machine read through the platform: copied
			// encrypted, not adapted, the recovery screen at the first
			// start. The owner's decision (2026-12-11): that is expected,
			// hcimig does not ask for BitLocker to be turned off.
			w = append(w, bitlockerPlatformLine(d.Name, e))
		case strings.HasPrefix(e, inventory.LUKSTPM):
			w = append(w, fmt.Sprintf("disk %s holds a Linux volume whose key is kept in the TPM of the old machine (%s). It is copied as it is, and the new VM asks on its console for the recovery key or a passphrase: have one ready before the cutover (systemd-cryptenroll --recovery-key <device> makes one on the source). ", d.Name, e)+luksRoot)
		default:
			w = append(w, fmt.Sprintf("disk %s holds an encrypted volume (%s). It is copied as it is. ", d.Name, e)+luksRoot)
		}
	}
	return w
}

// luksRoot: what an encrypted volume means when the system itself is in it.
const luksRoot = "If the system's root is inside it, hcimig cannot adapt the system at the cutover. Make its ramdisk generic on the source before that, so that it finds its disk on HCI (dracut: hostonly=\"no\"; Debian/Ubuntu: MODULES=most), and install the guest tools yourself afterwards"

func Preflight(mach *inventory.Machine) []string {
	var w []string
	// Disks no copy has, and sets of disks only partly in the migration first.
	if l := mach.StayBehind; len(l) > 0 {
		w = append(w, "not copied: "+stayWhy(l)+". The cutover waits for one of the two")
	}
	w = append(w, leftOut(mach)...)
	w = append(w, usbLines(mach)...)
	w = append(w, iscsiLines(mach)...)
	if l := byHandLine(byHandLeft(mach, byHandStarts(mach.StandIns)), len(mach.ByHand)); l != "" {
		w = append(w, l)
	}
	if l := notMountedLine(mach); l != "" {
		w = append(w, l)
	}
	// Encrypted volumes first: they decide whether the new VM starts at all.
	for _, d := range mach.Disks {
		w = append(w, encryptedLines(mach, d)...)
	}
	// Without a name: also what a Hyper-V VM has whose guest does not say it,
	// and the boot image's own name (its kernel is with it then).
	named := inventory.SystemNamed(mach.OS) && !(mach.BootImage && mach.Kernel != "")
	boot := false
	for _, d := range mach.Disks {
		if d.Boot {
			boot = true
			if !d.Bootable && !platform.IsAgentless(mach.Platform) {
				w = append(w, fmt.Sprintf("disk %s is the boot disk of this migration, but nothing on it looks bootable: check that the right disk is first", d.Name))
			}
		}
		if d.Size == 0 {
			w = append(w, fmt.Sprintf("the source reports disk %s with a size of 0: look at that disk on the source", d.Name))
		}
		if d.SectorSize > 512 && d.Table != "none" {
			// A Linux: the cutover writes the table anew, nothing to say.
			// Windows: refused by the new VM at the first copy, by what its
			// disks really have (transfer.OtherSectors). Table "": its reader
			// opens the disk only for a copy; it may be a new, empty one.
			refused := "Windows cannot use its partitions there, so the first copy is refused"
			if d.Table == "" {
				refused = "Windows cannot use its partitions there, so the first copy is refused when the disk has any"
			}
			const way = "On the source, move its files to a disk with 512-byte sectors (512e is enough) and copy that one, or leave this disk out and copy its files another way"
			if mach.Platform == "windows" || strings.Contains(strings.ToLower(mach.OS), "windows") {
				w = append(w, fmt.Sprintf("disk %s has sectors of %d bytes, and the disks of a new VM have 512. %s. %s", d.Name, d.SectorSize, refused, way))
			} else if !named {
				w = append(w, fmt.Sprintf("disk %s has sectors of %d bytes, and the disks of a new VM have 512. Linux' partitions are made usable at the cutover, Windows' cannot be: the first copy is refused when the disk has any. If this is a Windows: %s", d.Name, d.SectorSize, strings.ToLower(way[:1])+way[1:]))
			}
		}
	}
	if !boot {
		w = append(w, "no boot disk was found among the disks of this machine: check that the right disk is first")
	}
	if len(mach.NICs) == 0 && mach.Platform != "image" { // a disk image file has no cards: nothing to say
		w = append(w, "the source reports no network card: look at the network cards of the new VM before the cutover")
	}
	if mach.Firmware == "uefi" {
		w = append(w, "this machine boots with UEFI, and the new VM does too. If you create the new VM yourself, leave Secure Boot off")
		if mach.CPUs == 1 {
			w = append(w, fmt.Sprintf("this machine has one CPU: the new VM has %d while it copies, because the boot image needs them with UEFI on Sangfor HCI, and gets its one CPU at the cutover", dest.MinCopyCoresUEFI))
		}
	}
	if os := notAdaptableOS(mach); os != "" {
		w = append(w, unadaptedAheadText(os, mach))
	}
	// A VM that already runs on Sangfor's platform (an SCP source, or a
	// machine with an agent whose disks are Sangfor's: seen on the lab, a
	// Windows 7 VM on HCI was told about VMware Tools) has no other
	// platform's tools to take out.
	if strings.Contains(strings.ToLower(mach.OS), "windows") && !onSangfor(mach) {
		if olderThanVista(mach.OS) { // finalize.sh: the installer cannot be watched there
			w = append(w, "this Windows is older than Vista and Server 2008: hcimig installs no guest tools in it and uninstalls none. Do that yourself on the new VM's console after its first start")
		} else {
			w = append(w, "Windows: at its first start on HCI, the new VM installs the guest tools of HCI (vmTools) and uninstalls VMware Tools if it has them, unless Settings say otherwise. Guest tools of another platform stay: this page names them for you to uninstall. Nothing is uninstalled on the source")
		}
	}
	if k := mach.Kernel; !mach.BootImage && len(k) > 4 && strings.HasSuffix(k, "xen") && strings.Contains("-0123456789", k[len(k)-4:len(k)-3]) {
		w = append(w, "this system runs a kernel ("+k+") that starts only on a Xen host. The cutover sets the new VM to the system's ordinary kernel: install one on the source before that (SUSE: kernel-default; Red Hat: kernel), or the new VM does not start")
	}
	// What the machine is used for, where that decides how it may be
	// migrated (roles.go): before the source's own notes.
	w = append(w, attachedLines(inventory.CleanAttached(mach.Attached))...)
	if l := desktopLine(mach.Desktop, mach.Attached); l != "" {
		w = append(w, l)
	}
	w = append(w, roleLines(mach.Roles, mach)...)
	if l := programsLine(mach); l != "" {
		w = append(w, l)
	}
	w = append(w, notesHere(mach)...)
	if mach.BootImage || mach.Platform == "image" {
		// Not "no problems found" for disks whose system nobody has
		// looked at yet (the lab, 2026-12-05: said of a CentOS 3 that
		// gets no tools and stays on an IDE disk).
		// The boot image may already have read the system's name off the
		// disks (the lab, release 71: "CentOS release 5.4" was known while
		// this line said it was not).
		what := "the system on these disks is not running, so hcimig does not know yet which one it is"
		// (Kernel is empty exactly when the name is the disks' system's:
		// otherwise OS and Kernel are the boot image's own.)
		if mach.BootImage && strings.TrimSpace(mach.OS) != "" && mach.Kernel == "" && mach.Platform != "image" {
			what = "the system on these disks (" + strings.TrimSpace(mach.OS) + ") is not running, so it has not been looked at closely yet"
		}
		w = append(w, what+". At the cutover the log says what hcimig adapted in it and what is left for you. The guide has a section on old Linux and one on old Windows")
	}
	if len(w) == 0 {
		w = append(w, "no problems found")
	}
	return w
}

// Action runs an operator command on a job.
func (m *Manager) Action(id, action string, arg string) (err error) {
	m.mu.Lock()
	defer func() {
		m.applyJobNotes()
		if j := m.Jobs[id]; j != nil {
			m.planHeldLook(j) // the word just given, or taken back
		}
		m.mu.Unlock()
	}()
	j := m.Jobs[id]
	if j == nil {
		return errNoSuchJob
	}
	// Its new VM is being created: that order given again is no error.
	if j.busy != "" && !(j.autoRunning && (action == "provision" || action == "start")) {
		return errBusy(j.busy)
	}
	// A machine whose application group is cutting over takes its orders
	// from the group (appgroupcut.go): one that is stopped, copied or
	// started on its own would break the order the group keeps.
	if err := m.groupRefuses(j, action, arg); err != nil {
		return err
	}
	if err := m.nsRefuses(j, action); err != nil {
		return err
	}
	if startUnknown(j) {
		// The new VM may run: no copy into it and no other start before the
		// platform has said so (startlook.go).
		switch action {
		case "sync", "cutover", "provision", "start", "verify", "boot", "source-off", "test-start", "start-from-copy", "reimage", "delete":
			return errors.New(startUnknownText)
		}
	}
	retryWasPending, triesOn := j.RetryAt != nil, j.triesOn()
	copyTriesAgain := retryWasPending && !j.RetryFinal
	cutAgain := retryWasPending && (j.RetryFinal || j.ThenCutover)
	if action == "stop" || action == "pause" {
		j.took = nil
	}
	back := m.beforeOrder(j)
	defer func() {
		if err != nil {
			back(action, err)
		}
	}()
	if endsRetry[action] {
		m.cancelRetry(j, action)
	}
	lost := false
	switch action {
	case "stop", "stop-retry", "pause":
		lost = m.lostOver(j, action) // a copy that starts sees to that itself (startPass), once nothing refuses it
	case "sync", "cutover", "provision", "resume", "start", "verify", "reset-tracking":
		if j.Paused {
			j.Paused = false
			j.logStep(trace.Info, "job.option", trace.PhOK, "resumed", nil)
			if j.Detail == pausedDetail {
				j.Detail = ""
			}
		}
	}
	switch action {
	case "stop":
		if handOverOpen(j) {
			if err := m.refusedRuns(j); err != nil {
				return err
			}
			m.handOverGiveUp(j, "the cutover was given up by a person", "cutover.held", nil)
			j.took = &tookBack{what: []string{"cutover"}, said: j.Detail}
			m.save()
			return nil
		}
		if startUnknown(j) {
			// The person looked: the new VM is off. Its start may still be to
			// come, so it is ordered off, where the platform takes that.
			if drv, err := m.driverFor(j); err == nil {
				if err := m.newVMOff(j, drv); err != nil {
					j.logStep(trace.Warn, "power.dest-off", trace.PhFail, err.Error()+". The cutover is given up on the word of a person who found it off", nil)
				}
			}
			m.giveUpStart(j, trace.Info, "cutover.held", trace.PhSkip, "the cutover was given up by a person, who found the new VM off: it was not started")
			j.took = &tookBack{what: []string{"cutover"}, said: j.Detail}
			return nil
		}
		if cutoverHeld(j) && !retryWasPending {
			if err := m.refusedRuns(j); err != nil {
				return err
			}
			// A cutover that waits for a person is given up: nothing is
			// started, the source is put back as it was before the cutover
			// (heldSourceBack), and a new VM that was switched to its own
			// disk is restarted from the hcimig image (givenUpReimage).
			switched, vm, usual := m.switchedBeforeHold(j), givenUpVMOf(j), m.srcNotTaken(j)
			heldGivenUp(j)
			j.Detail = "the cutover was given up: " + vm + ". " + m.heldSourceBack(j, usual)
			if switched {
				j.Detail += ". " + givenUpVM
			}
			j.logStep(trace.Info, "cutover.held", trace.PhSkip, j.Detail, nil)
			if switched {
				m.givenUpReimage(j, "its cutover was given up after the new VM was switched to its own disk", "cutover.held", nil)
			}
			j.took = &tookBack{what: []string{"cutover"}, said: j.Detail}
			m.save()
			return nil
		}
		if j.State != "syncing" && j.State != "cutover" {
			return m.takeBack(j, retryWasPending || lost, cutAgain)
		}
		follows := j.ThenCutover
		if err := m.stopPass(j); err != nil {
			return err
		}
		m.goesOnNoMore(j)
		m.takeWithCopy(j, follows, true)
	case "stop-retry":
		// The try that was due may wait for its source, its collector, its reader or its
		// turn, and would start when that is over.
		if triesOn && j.noCopyStands() {
			j.Detail = retryEnded
		}
	case "handover":
		// Hand over to SCP again (scpjob.go): safe to repeat.
		return m.handOverAgain(j)
	case "start-anyway":
		return m.startAnyway(j)
	case "set-wave":
		if err := m.joinWave(j, arg); err != nil {
			return err
		}
	case "set-app-group":
		// "<group>" or "<group>:<tier>"; "" takes the machine out of its
		// application group (appgroup.go).
		name, tier, err := splitGroupArg(arg)
		if err != nil {
			return err
		}
		if err := m.assignAppGroup(j, name, tier, false); err != nil {
			return err
		}
	case "pause":
		// Stops a copy waiting for its turn and keeps anything from
		// starting by itself; a copy under way is stopped too. What was
		// asked for and is not over goes on with the resume; a copy that a
		// person has just stopped is over, and so is a cutover that had not
		// begun: a person orders it again.
		if j.State == "cutover" || j.State == "done" {
			return errors.New("the cutover has started or is over")
		}
		goesOn := copyTriesAgain || copyStands(j) || j.State == "syncing" && (j.Stopping == nil || j.Stopping.Paced)
		if j.State == "syncing" {
			follows := j.ThenCutover
			j.personPause = j.personPause || goesOn
			if err := m.stopPass(j); err != nil {
				j.personPause = false
				return err
			}
			m.takeWithCopy(j, follows, false)
		} else {
			m.pauseTakesBack(j, cutAgain)
		}
		j.PausedCopy = j.PausedCopy || goesOn
		if j.noCopyStands() {
			// Its place in a line is given up with the pause (the lab,
			// 2026-12-11: a paused machine still said "waits its turn ...
			// place 1 of 1").
			j.Detail = pausedDetail
		}
		if !j.Paused {
			j.Paused = true
			msg := pausedDetail
			if r := j.RecordLost; r != nil && r.Copy {
				msg += "; " + r.copyWords() + " is started again when it is resumed"
			} else if j.PausedCopy {
				msg += "; its copy goes on then"
			}
			j.logStep(trace.Info, "job.option", trace.PhOK, msg, nil)
		}
	case "resume":
		m.copyGoesOn(j)
	case "start":
		// Start copying: a machine whose VM hcimig creates gets it created
		// first, in its line (as Save and start does); otherwise a copy.
		if j.State == "new" || j.State == "failed" && j.VM == nil && j.Receiver == "" {
			// No new VM yet (or its creation failed): it is created first.
			if d := m.Dests[j.Destination]; d != nil && d.Driver != "manual" {
				if err := m.mayProvision(j); err != nil {
					return err
				}
				if j.State == "failed" {
					j.State = "new" // created again, in its line
				}
				j.AutoStart = true
				m.autoStartTick()
				break
			}
			return errors.New("create the new VM on the platform first: hcimig makes no VMs on this destination")
		}
		return m.orderCopy(j)
	case "takeover":
		return m.takeOver(j, arg)
	case "remove-half-made":
		return m.removeHalfMade(j, arg)
	case "tidy-source":
		if arg == "gone" && j.SourceLeft != nil {
			m.sourceLeftGone(j, "on a person's word")
			return nil
		}
		return m.tidySource(j)
	case "provision":
		if j.autoRunning {
			break // it goes on
		}
		if err := m.mayProvision(j); err != nil {
			return err
		}
		m.lostOver(j, action)
		if err := m.provisionNow(j); err != nil {
			return err
		}
	case "reimage":
		if err := m.refusedRuns(j); err != nil {
			return err
		}
		if err := m.reimage(j, "asked for in the console"); err != nil {
			return err
		}
		m.lostOver(j, action)
		return nil
	case "test-start":
		// A domain controller's copy is started only on a person's word
		// that the test network is isolated (roles.go).
		if arg != "" && arg != "isolated" {
			return errors.New(`arg: empty, or "isolated" (the test VM's network cannot reach production: asked for a domain controller)`)
		}
		if why := m.dcTestHold(j, arg == "isolated"); why != "" {
			return errors.New(why)
		}
		if err := m.testStart(j); err != nil {
			return err
		}
		if arg == "isolated" && inventory.HasRole(rolesOf(j), inventory.RoleDC) {
			j.logStep(trace.Warn, "test.clone", "", "this machine is a domain controller: the test copy is made because a person confirmed that the test VM's network is isolated from production", trace.F{"role": inventory.RoleDC, "isolated": true})
		}
		return nil
	case "start-from-copy":
		return m.startFromCopy(j, arg)
	case "accept-role":
		return m.acceptRole(j, arg)
	case "accept-live":
		return m.acceptLive(j, arg)
	case "accept-stay-behind":
		return m.acceptStay(j, arg)
	case "accept-address":
		return m.acceptAddress(j, arg)
	case "accept-clock":
		return m.acceptClock(j)
	case "test-end":
		return m.testEnd(j)
	case "source-take":
		// A machine asks from another network to go on as the source (elsewhere.go).
		return m.takeElsewhere(j)
	case "claim-take", "claim-keep", "claim-recreate":
		// Another machine claimed to be the new VM (nodeidentity.go).
		return m.resolveClaim(j, action)
	case "bind":
		n := m.Nodes[arg]
		if n == nil || n.Kind != "receiver" {
			return errors.New("no such new VM")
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
		if arg != "" && arg != "now" {
			return errors.New(`arg: "now" (this copy does not wait its turn behind other machines), or nothing`)
		}
		was, asked := j.AheadOfLine, j.ShadowAsked
		j.AheadOfLine = was || arg == "now"
		m.shadowWanted(j)
		waited := j.QueueFor
		if err := m.orderCopy(j); err != nil {
			j.AheadOfLine, j.ShadowAsked = was, asked
			return err
		}
		if arg == "now" && !was && waited == timesWait {
			j.logStep(trace.Info, "copy.hours", trace.PhOK, "a person has this copy start now, before the time that is set for it", nil)
		} else if arg == "now" && !was && waited != "" {
			j.logStep(trace.Info, "copy.wait-turn", trace.PhOK, "a person has this copy start before those of other machines that wait for "+waited, nil)
		}
		return nil
	case "verify":
		// The copy that compares everything: both sides read in full.
		if j.State == "cutover" || j.State == "done" {
			return errors.New("the cutover has started or is over")
		}
		// A refused verify changes nothing: the next copy does not become
		// one that compares everything.
		next, asked := j.RehashNext, j.RehashAsked
		j.RehashAsked = !j.RehashNext || j.RehashAsked
		j.RehashNext = true
		if err := m.orderCopy(j); err != nil {
			j.RehashNext, j.RehashAsked = next, asked
			return err
		}
		j.logStep(trace.Info, "copy.verify", trace.PhStart, "a person asked for a copy that re-reads the new VM's disks and compares every block with the source", nil)
		return nil
	case "reset-tracking":
		return m.orderTrackingReset(j)
	case "update-agent":
		if err := m.updateAgentNow(j); err != nil {
			return err
		}
	case "cutover":
		if err := cutoverCanStart(j); err != nil {
			return err
		}
		defer m.keepPairs()()
		planDropped := func() {
			if j.CutoverPlan != nil && !j.orderedNow() { // one that waited is only asked for once more
				j.logStep(trace.Info, "cutover.plan", trace.PhSkip, "cut over now by a person: the planned time is dropped", nil)
			}
			j.CutoverPlan, j.PlanWait = nil, ""
			m.cutoverSaid(j)
		}
		if m.pairWaits(j, false) == nil {
			// The customer's gate before anything is changed (hooks.go); the
			// lock is let go while it is asked.
			if err := m.hookGate(j, hookBefore); err != nil {
				m.save()
				return errors.New(err.Error() + ". The cutover was not started; nothing was changed")
			}
			if err := cutoverCanStart(j); err != nil {
				return err
			}
		} // else the hook is asked when its turn has come (cutoverPlanTick)
		if waits, err := m.cutoverAfterPair(j, planDropped); waits {
			return err
		}
		planDropped()
		return m.startCutover(j)
	case "cutover-at":
		// A time for the cutover, or "off" to drop it. The time is RFC 3339.
		waited := func() {
			j.CutoverOrdered = nil
			if !j.ThenCutover {
				j.CutoverUntil = nil // of a cutover that waited for its new VM's disks (newdisks.go)
			}
		}
		if arg == "" || arg == "off" {
			// Its time may just have come. The copy before the final one goes on then,
			// and no cutover follows it.
			if j.CutoverPlan == nil && j.PlanMissed == nil && !j.ThenCutover && (j.State == "cutover" || j.RetryAt != nil && j.RetryFinal || cutoverHeld(j)) {
				return errors.New("the cutover has begun: its page shows how to stop it (hcimig ctl stop " + j.Name + ")")
			}
			waited()
			if j.CutoverPlan != nil || j.ThenCutover {
				j.noCutoverAfter()
				j.CutoverPlan, j.PlanWait = nil, ""
				j.logStep(trace.Info, "cutover.plan", trace.PhSkip, "the planned cutover was cancelled", nil)
			}
			if j.PlanMissed != nil {
				// A person saw that it did not start and plans nothing
				// new: the note leaves Today and the lists.
				j.logStep(trace.Info, "cutover.plan", trace.PhSkip, fmt.Sprintf("the note that the cutover of %s did not start was cleared by a person", j.PlanMissed.At.Format("2006-01-02 15:04 MST")), nil)
				j.PlanMissed = nil
			}
			break
		}
		at, err := time.Parse(time.RFC3339, arg)
		if err != nil {
			return errors.New("give the time as 2006-01-02T15:04:05+07:00")
		}
		if j.State == "done" || j.State == "cutover" || j.ThenCutover {
			return errors.New("the cutover has started or is over")
		}
		if !at.After(time.Now()) {
			return errors.New("that time is in the past")
		}
		if at.After(time.Now().Add(60 * 24 * time.Hour)) {
			return errors.New("that time is more than 60 days away")
		}
		// A cutover that would be refused when its time comes is refused
		// now, while a person is there to choose (roles.go).
		if why := m.cutoverHold(j); why != "" {
			return errors.New(why)
		}
		waited()
		if j.RetryFinal {
			m.cancelRetry(j, "another time for the cutover") // the one that is tried again by itself is put off
		}
		m.lostOver(j, "put off")
		j.CutoverPlan, j.PlanWait, j.PlanMissed = &at, "", nil
		m.cutoverSaid(j)
		j.logStep(trace.Info, "cutover.plan", trace.PhOK, fmt.Sprintf("cutover planned for %s: it starts by itself then, if the machine is copied and its source is online. If it cannot start within %s of that time, it is not started",
			at.Format("2006-01-02 15:04 MST"), cutoverPlanGrace), trace.F{"at": at})
	case "interval":
		mins, err := strconv.Atoi(strings.TrimSpace(arg))
		if err != nil {
			mins = -1 // said below
		}
		if err := checkCopyLimits("", 0, mins); err != nil {
			return err
		}
		j.setGave("interval", false) // a person's choice for this machine
		if j.Daily != nil && mins != onceADay {
			j.Daily.Off = true
		}
		j.IntervalMin = mins
		if mins > 0 {
			m.nextCopy(j, time.Now(), time.Duration(mins)*time.Minute)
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
		return m.startByHand(j, arg)
	case "source-off":
		// Tell the source again, wait for its word, then start the new VM
		// (or hold it again).
		h := j.SourceHold
		if h == nil {
			return errors.New("this machine does not wait for its source to go off")
		}
		if h.Why == "address" {
			return errors.New("this cutover waits because an IP address of the source is in use on the new VM's network, not for the source to go off. Take the machine that answers off the network, then choose Look again and start")
		}
		if h.Why == "adapt" {
			return errors.New("this cutover waits because the copied system may not start on the new VM, not for the source to go off. Start the new VM anyway, or cut over again")
		}
		if h.Why == holdServices {
			return errors.New("this cutover waits until the source confirms that the services stopped on it stay stopped, and goes on by itself then. The source is left running, as chosen: there is nothing to tell it")
		}
		src := m.Nodes[j.SourceNode]
		if !h.Again || src == nil || !src.online() {
			return errors.New("the source cannot be told from here: it is not reporting in, or hcimig was removed from it. Shut it down or take it off the network yourself, then start the new VM")
		}
		if j.VMCardsOff != nil {
			return m.offAgain(j, src)
		}
		st := m.starterFor(j)
		if st == nil {
			return errors.New("hcimig does not operate this destination: start the VM on the platform")
		}
		if directoryRan(j) {
			return errors.New(m.servicesRanAgain(j))
		}
		j.srcSvcTold = j.srcSvcTold || j.SrcSvcAgain != "" // the machine's line says so: this is a person's word
		j.SourceHold = nil
		j.State, j.Detail = "cutover", "telling the source again, then starting the new VM"
		err := m.startDestination(j, st, m.sourceOff(j, src))
		if err == nil {
			m.heldStartTime(j, time.Since(h.At), "")
		}
		if err != nil {
			j.State = "failed"
			if errors.Is(err, errHookHeld) {
				m.hookHeldState(j)
				m.save()
				return errors.New(j.Detail)
			}
			if !errors.Is(err, errSourceHeld) {
				m.startRefused(j, err)
				m.save()
				return errors.New(j.Detail)
			}
			j.Detail = m.heldDetail(j)
			j.failStep("power.source-off")
			m.save()
			return errors.New(j.Detail)
		}
	case "cut-power":
		return m.cutPower(j)
	case "old-off":
		// The source of a finished migration is not needed any more.
		return m.orderOldOff(j)
	case "connect-cards":
		// The new VM was started with its network cards disconnected
		// (srcgone.go): they are connected on a person's word.
		if j.VMCardsOff == nil {
			return errors.New("hcimig did not disconnect the network cards of this new VM")
		}
		if cutoverHeld(j) {
			return m.startByHand(j, "")
		}
		if j.State != "done" {
			return errors.New("the network cards of the new VM can be connected here while its cutover waits, or when it is finished; this machine is " + stateWords(j.State))
		}
		if err := m.connectNew(j); err != nil {
			return err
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
		r := j.Check.row(rowStarted)
		first := r != nil && r.State == rowUnknown
		again := r != nil && r.State == rowLook // it was found off
		if err := m.platform(j, "starting the new VM", func() error {
			if first {
				m.strangerLook(j, false)
			}
			return st.Start(j.VM)
		}); err != nil {
			j.logStep(trace.Warn, "power.dest-on", trace.PhFail, "the new VM could not be started from the console: "+err.Error(), nil)
			return fmt.Errorf("the new VM could not be started: %v", err)
		}
		j.logf("the new VM %q was started from the console", j.VM.Name)
		if first || again { // what its first start does and reports is waited for from here
			if drv, err := m.driverFor(j); err == nil {
				m.toolsFromNow(j, drv)
			}
			j.oldToolsFromNow()
		}
		m.checkStarted(j, "the platform took the order to start the new VM at")
		if j.SCP != nil && j.SCP.ServerID != "" && j.SCP.State != "waiting" && !j.SCP.Pending {
			m.verifyRunning(j) // SCP says it runs, recorded in job.scp
		}
	case "see-why":
		// The new VM does not start: hcimig looks at its disks (nostart.go).
		return m.seeWhy(j)
	case "see-why-end":
		return m.seeWhyEnd(j)
	case "mark-checked":
		// A person looked at the new VM, and it is in order (checkword.go).
		return m.checkedByPerson(j, arg)
	case "go-back":
		// A person undoes a finished cutover (goback.go).
		return m.goBack(j, arg)
	case "delete":
		if j.State == "syncing" || j.State == "cutover" {
			return errors.New("a copy of this machine is running: stop it first, or wait until it ends")
		}
		if j.Test != nil {
			return j.testHolds()
		}
		// Its source is not started beside a new VM that runs after all, and
		// such a VM is not deleted.
		if err := m.refusedRuns(j); err != nil {
			return err
		}
		switch arg {
		case "":
			if err := m.nsRemove(j); err != nil {
				return err
			}
			if j.VM != nil && j.State != "done" {
				// Said where a person will look for it: the VM stays, and
				// setting the machine up again makes another one.
				m.logf("machine %s was removed from hcimig; its new VM %q (id %s) on destination %s is left as it is: delete it on the platform if it is not wanted", j.Name, j.VM.Name, j.VM.ID, j.Destination)
			}
			if l := j.SourceLeft; l != nil {
				m.logf("machine %s was removed from hcimig; %s is still on its source VM: remove it on the platform", j.Name, l.Names)
			}
			if j.VM == nil && j.HalfMadeVM != "" {
				m.logf("machine %s was removed from hcimig; a half-made VM (id %s, named %q) may still be on destination %s: delete it on the platform", j.Name, j.HalfMadeVM, specName(j), j.Destination)
			} else if a := j.AskedVM; j.VM == nil && a != nil {
				m.logf("machine %s was removed from hcimig; a VM named %q was asked for on destination %s and nobody saw whether it was made: look for it there and delete it", j.Name, a.Name, a.Destination)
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
		if cutoverHeld(j) && j.CutSrc != "" {
			// Its cutover waits for a person, its source off for it: that is
			// given up with the machine.
			if said := m.heldSourceBack(j, m.srcNotTaken(j)); !j.SrcOffFirst && !j.SrcNetOffFirst {
				m.logf("machine %s was removed from hcimig while its cutover waited for a person. %s", j.Name, said)
			}
		}
		over := j.State == "done" && !handOverOpen(j)
		if (j.SrcOffFirst || j.SrcOffOrder != nil && j.SrcOffOrder.Ran && !j.SrcOffOrder.Net) && !over {
			// Shut down for a cutover that did not happen (a try of it was
			// still pending): put back as it was before the machine goes.
			if src := m.Nodes[j.SourceNode]; src != nil && src.online() {
				m.enqueue(src, startSource(j, j.PassNo, j.SrcOffOrder))
				m.logf("machine %s was removed from hcimig while its source was off for a cutover that did not happen: its reader is asked to start it again", j.Name)
			} else {
				m.logf("machine %s was removed from hcimig while its source was off for a cutover that did not happen, and its reader is not reporting in: the source is still off, start it on its own platform", j.Name)
			}
		}
		if j.SrcNetOffFirst && !over {
			// Taken off the network for a cutover that did not happen.
			if src := m.Nodes[j.SourceNode]; src != nil && src.online() {
				m.enqueue(src, Command{Cmd: "reconnect-source", Job: j.ID, Pass: j.PassNo, Cards: j.SrcNetCards})
				m.logf("machine %s was removed from hcimig while its source was off the network for a cutover that did not happen: its reader is asked to connect its network cards again", j.Name)
			} else {
				m.logf("machine %s was removed from hcimig while its source was off the network for a cutover that did not happen, and its reader is not reporting in: the source is still off the network, connect its network cards on its own platform", j.Name)
			}
		}
		m.servicesBackAtRemoval(j)
		m.nodesFree(j)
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
		var asked *AskedVM
		if a := j.AskedVM; a != nil && !remake {
			drv, err := m.driverFor(j)
			if err != nil {
				return "", fmt.Errorf("whether a VM named %q was made for it is not known (%v), so the machine was not removed (remove it without its new VM to leave that open)", a.Name, err)
			}
			vm, err := m.findAsked(j, drv, false)
			if vm != nil {
				j.HalfMadeVM = vm.ID
			} else if err != nil && j.HalfMadeVM == "" {
				return "", fmt.Errorf("%v, so the machine was not removed (remove it without its new VM to leave that open)", err)
			} else if err == nil && time.Since(a.At) < showsIn(drv, a) {
				m.logf("machine %s was removed from hcimig; %s was asked for its new VM %q at %s and does not show it yet: when it comes, delete it there (destination %s)", j.Name, platformWord(m.driverName(j)), a.Name, clockAt(a.At), a.Destination)
			}
			asked = a
		}
		if j.HalfMadeVM != "" && !remake {
			if err := m.removeHalfMade(j, ""); err != nil {
				if asked != nil && m.Jobs[j.ID] == j {
					j.AskedVM, j.HalfMadeVM = asked, "" // nothing was changed: it is still what was asked for
				}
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
	err = m.platform(j, "deleting the new VM", func() error { return rm.Remove(vm) })
	gone := errors.Is(err, dest.ErrVMGone)
	if err != nil && !gone {
		so := "so the machine was not removed"
		if remake {
			so = "so nothing was changed"
		}
		j.logStep(trace.Warn, "job.remove", trace.PhFail, "the new VM could not be deleted, "+so+": "+err.Error(), trace.F{"vmid": vm.ID})
		m.save()
		return "", fmt.Errorf("the new VM %s could not be deleted, %s: %v", vm.Name, so, err)
	}
	kept = m.copyDeleted(j, drv, vm, copyEarlier, gone)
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
	j.VM, j.Receiver, j.Made, j.Memo, j.SrcDisks, j.VMCardsOff = nil, "", nil, nil, nil, nil
	j.GivenUpSwitched, j.ImageAgain, j.ImageTries = false, nil, 0
	m.newJobToken(j, "its new VM was deleted")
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
	if j.VM != nil {
		j.Detail = why // it is there, and could not be started
	}
	j.FailedStep = ""
	j.failStep(step)
	j.logStep(trace.Error, step, "", j.Detail, nil)
}

// provision makes j's new VM and starts it from the boot image. What a creation
// before it began is taken up: a VM that was asked for (findAsked), or one that was
// made and not started. m.mu held; released during the platform calls.
func (m *Manager) provision(j *Job) error {
	if err := m.mayProvision(j); err != nil {
		return err
	}
	lt := m.jt(j)
	// A check that only got no answer says nothing against the destination:
	// the platform is asked now.
	if err := m.gateDestination(j.Destination); err != nil && !noAnswer(m.Dests[j.Destination].Check) {
		lt.Failed("provision.check", "the destination's check found a problem", err, trace.F{"destination": j.Destination})
		return &provisionError{step: "provision.check", err: err}
	}
	drv, err := m.driverFor(j)
	if err != nil {
		lt.Failed("provision.check", "cannot use the destination", err, trace.F{"destination": j.Destination})
		return &provisionError{step: "provision.check", err: err}
	}
	j.CopyNet = copyNetOf(m.Dests[j.Destination])
	m.traceDriver(drv, j)
	defer func() { j.roomTaken = false }()
	if j.VM != nil && !drv.Manual() && !m.newVMGone(j, drv) {
		// Made, and not started when the manager ended, or the platform did not
		// answer that order.
		if !strings.HasPrefix(j.Detail, silentWaits) { // else said before
			j.logStep(trace.Info, "provision.power-on", "", fmt.Sprintf("the new VM %q (id %s) was made and not started: it is started from the boot image now", j.VM.Name, j.VM.ID), trace.F{"vmid": j.VM.ID})
		}
		return m.created(j, drv)
	}
	vm, err := m.findAsked(j, drv, true)
	if err != nil {
		return err
	}
	if vm == nil {
		if vm, err = m.createVM(j, drv); err != nil {
			return err
		}
	}
	j.VM, j.HalfMadeVM, j.AskedVM = vm, "", nil
	if h := j.SCP; h != nil {
		h.ServerID, h.Allocated, h.Placed, h.Started = "", false, false, false // that was the VM before this one
	}
	return m.created(j, drv)
}

// createVM has the platform make j's new VM. m.mu held; released during the
// platform calls.
func (m *Manager) createVM(j *Job, drv dest.Driver) (*dest.VM, error) {
	lt := m.jt(j)
	if line := m.evenCores(j); line != "" { // it goes elsewhere now, or was described before this was known
		lt.Event(trace.Info, "provision.create", line, trace.F{"cores": j.Spec.CPUs})
	}
	sp := lt.Step("provision.check", trace.F{"destination": j.Destination, "driver": m.Dests[j.Destination].Driver})
	if err := sp.End(m.platform(j, "checking the destination", func() error { return drv.Check(j.Spec) })); err != nil {
		return nil, &provisionError{step: "provision.check", what: "destination check failed", err: err}
	}
	if err := m.checkRoom(j, drv); err != nil {
		return nil, err
	}
	sp = lt.Step("provision.create", trace.F{"name": j.Spec.Name, "cpus": j.Spec.CPUs, "memory_mb": j.Spec.MemoryMB, "firmware": j.Spec.Firmware,
		"disk_mb": j.Spec.DiskMB, "disk_bus": j.Spec.DiskBus, "nics": len(j.Spec.NICs)})
	var vm *dest.VM
	// The boot image the driver attaches carries the new VMs' key of this
	// generation: only it admits this VM's receiver (credentials.go).
	j.ImageGen = m.receiverKey().Gen
	if img, err := m.siteImageWith(m.receiverKey().Key); err == nil {
		j.BootImage = img.For(m.Dests[j.Destination].Params).Name
	}
	spec := *j.Spec
	spec.Asked, spec.OnIDE, spec.UUID = m.noteAsked(j), m.endsOnIDE(j), m.uuidToMake(j)
	spec.ImageUp = func(percent int) { m.imageUp(j, percent) }
	err := m.platform(j, "creating the VM", func() (e error) { vm, e = drv.Create(&spec); return })
	if vm != nil {
		sp.Set("vmid", vm.ID)
		sp.Set("macs", vm.MACs)
	}
	if err := sp.End(err); err != nil {
		pe := &provisionError{step: "provision.create", what: "creating the VM failed", err: err}
		if errors.Is(err, dest.ErrNoAnswer) || errors.Is(err, dest.ErrStillMaking) {
			return nil, pe // looked for before it is asked for again (AskedVM)
		}
		if j.AskedVM != nil && errors.Is(err, dest.ErrNotShown) {
			j.AskedVM.Denied = true
			return nil, pe
		}
		j.AskedVM = nil
		if vm != nil && vm.ID != "" {
			// The platform may keep what it began: say where to look.
			pe.half = m.halfMadeText(j, vm.ID)
			j.HalfMadeVM = vm.ID
		}
		return nil, pe
	}
	return vm, nil
}

// created is what follows once j's new VM exists: written down, and started
// from the boot image. m.mu held; released during the platform calls.
func (m *Manager) created(j *Job, drv dest.Driver) error {
	lt, vm := m.jt(j), j.VM
	if noAnswer(m.Dests[j.Destination].Check) {
		m.checkDestinationLater(j.Destination) // it answers again
	}
	j.Made = m.madeWith(j)
	// The new VM's TPM, when the source or the job has to do with one.
	var srcMach *inventory.Machine
	if n := m.Nodes[j.SourceNode]; n != nil {
		srcMach = n.Machine
	}
	if l := tpmMade(j, srcMach); l != "" {
		j.logStep(trace.Info, "provision.create", trace.PhOK, l, trace.F{"tpm": j.Spec.TPM, "source_tpm": tpmOf(srcMach), "setting": tpmMode(j)})
	}
	m.uuidSaid(j, "provision.create")
	if srcMach != nil && len(srcMach.Limits) > 0 {
		j.logStep(trace.Info, "provision.create", trace.PhOK, "set for the source on its platform, and not carried over to the new VM: "+limitWords(srcMach.Limits, reportWords["en"]), nil)
	}
	// On disk before the next step: after a restart the job must know its
	// VM exists, or it would create a second one.
	m.durable(j)
	if drv.Manual() {
		j.logf("manual destination. %s", dest.Instructions(j.Spec))
		lt.Skipped("provision.power-on", "manual destination: a person creates the VM, attaches the ISO and starts it", nil)
		j.State, j.Detail = "provisioned", "waiting for you to create the VM and start it from the hcimig boot image"
	} else {
		sp := lt.Step("provision.power-on", trace.F{"vmid": vm.ID})
		if err := sp.End(m.platform(j, "starting the new VM from the boot image", func() error { return drv.BootImage(vm, j.Spec) })); err != nil {
			return &provisionError{step: "provision.power-on", err: fmt.Errorf("the new VM was created but could not be started from the boot image: %w", err)}
		}
		j.logf("VM %q created on %s and started from the hcimig boot image", vm.Name, j.Destination)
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
	j.Creating = nil // the order is carried out
	m.save()
	// A VM that booted before the job was provisioned may already be waiting.
	for _, n := range m.Nodes {
		if n.Kind == "receiver" && n.JobID == "" && n.online() && j.Receiver == "" {
			m.matchReceiver(n)
		}
	}
	return nil
}

// finalRunning is a machine's line while its final copy runs. What the source
// says meanwhile is put after it.
const finalRunning = "the final copy is running"

// toOwnDisk is its line from then until the new VM may start: on SCP that takes longer than
// the final copy of a small machine.
const toOwnDisk = "switching the new VM to its own disk"

// finalAlone takes off a machine's line what stands behind it of the source: since when its
// writes are paused or its network is shut.
func (j *Job) finalAlone() {
	for _, line := range []string{finalRunning, toOwnDisk} {
		if strings.HasPrefix(j.Detail, line+"; ") {
			j.Detail = line
		}
	}
}

func (m *Manager) startPass(j *Job, final bool) error {
	switch j.State {
	case "ready", "synced", "failed":
	default:
		return fmt.Errorf("no copy can start now: this machine is %s", stateWords(j.State))
	}
	if j.Claimed != nil {
		// Another machine claims to be its new VM (nodeidentity.go): nothing
		// is copied to either until a person chooses.
		return errors.New(m.claimText(j))
	}
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	if rcv == nil && j.VM == nil {
		return errors.New("this machine has no new VM yet")
	}
	if rcv == nil || !rcv.online() { // nil: hcimig made it, and it has never reported in
		if j.GivenUpSwitched {
			// Its cutover was given up after the new VM was switched to its
			// own disk, and hcimig could not restart it from the image.
			return errors.New("the new VM is not reporting in: it still starts from its own disk, since the cutover that was given up. " + restartFirst)
		}
		if m.switchedBeforeHold(j) {
			return errors.New("the new VM is not reporting in: the cutover that waits has switched it to its own disk. Give that cutover up first: hcimig then starts the new VM from the boot image again, for another copy and cutover")
		}
		return errors.New("the new VM is not reporting in: check that it is on and was started from the hcimig boot image")
	}
	m.followVM(src)
	if why := tooOldForEmpty(j.EmptyDisks, src, rcv); why != "" {
		return errors.New(why)
	}
	if m.encryptedOnly(src) && !contains(src.Knows, KnowsEncryptedOnly) {
		return errors.New(tooOldForEncrypted)
	}
	if src == nil || !src.online() {
		// A VM read through a Hyper-V host or a collector: nothing is to be
		// started on the source; its reader is started again where it runs,
		// or that place is named (readerback.go).
		return m.readerOff(j, src, final)
	}
	j.ReaderWait = nil
	if !final && !j.cutoverNow && !j.ThenCutover {
		m.lostOver(j, "sync") // a scheduled copy too: no cutover is wanted any more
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
	if !final && !j.cutoverNow && j.RehashNext {
		m.updateBeforeFullCopy(src)
	}
	// A source that still ends an earlier copy, or is updating itself, would
	// refuse the order: the copy waits and starts by itself, and so does a
	// cutover (sourcewait.go).
	if why, then := m.sourceGate(src); why != "" {
		if final || j.cutoverNow {
			return errSourceGate(why)
		}
		m.waitForSource(j, why, then)
		return nil
	}
	if !final && !j.cutoverNow && !j.ThenCutover {
		if why := m.sourceComesBack(j); why != "" {
			m.waitForSource(j, why, startsAfter)
			return nil
		}
		if why := src.left(); why != "" && !m.groupKeepsCopies(j) {
			m.waitForSource(j, why, startsThere)
			return nil
		}
	}
	// What the source says of itself today (an agent, the boot image).
	m.takeAttached(j, src, false)
	m.takeStandIns(j, src)
	m.rolesFromSource(j, src, false)
	if final {
		// A domain controller whose source would run on past the final
		// copy: refused here too, whatever was chosen since the cutover
		// was asked for (roles.go). Nothing has been touched yet.
		if why := m.cutoverHold(j); why != "" {
			return errors.New(why)
		}
		// The platform's tools image goes into the new VM for the final
		// pass's adaptation: only here, once nothing refuses the pass any
		// more, so that a refused cutover has not touched the VM.
		m.loadTools(j)
	}
	// Copies take turns. A cutover never waits for another machine's: not its
	// final copy, and not the copies before it (queue.go).
	if !final {
		if m.forCutover(j) {
			if j.yieldTo != "" { // before its cutover was asked for
				j.yieldTo, j.Detail = "", ""
			}
		} else if m.hoursTurn(j) || m.yieldTurn(j, src) {
			return nil
		}
		waits := !j.skipTurn && m.queueIfBusy(j, src)
		m.yieldOver(j, waits) // the cutover it gave way to is over: said with what it does now
		if waits {
			return nil
		}
	}
	// Said when the copy begins, not at every try of the line.
	if m.agentOlder(src) {
		j.logStep(trace.Warn, "pass.agent-older", trace.PhOK, agentOlderText(src, m.cfg.Version), trace.F{"agent": src.Version, "manager": m.cfg.Version})
	}
	if v := m.receiverOlder(j); final && v != "" {
		j.logStep(trace.Warn, "cutover.vm-older", trace.PhOK, vmOlderText(j, v, m.cfg.Version, m.manualDest(j)), trace.F{"vm": v, "manager": m.cfg.Version})
	}
	j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = nil, "", "", 0, 0, ""
	atOnce := j.AheadOfLine || j.skipTurn && m.againAtOnce(j)
	if !final {
		m.goesAhead(j, j.PassNo+1)
	}
	j.AheadOfLine = false
	j.SourceWait, j.PausedCopy = nil, false
	j.paceDisk, j.paceLastB, j.paceLastMS = -1, 0, 0 // the pass counts its reads from nothing
	j.paceLastScan, j.paceLastWait, j.paceLastSend = 0, 0, 0
	j.disksAtOnce = 0
	j.PassNo++
	j.FailedStep = ""
	m.serve(j, rcv) // idempotent: makes sure the receiver expects this job
	// A record made before the setting was kept true for every kind of
	// source is put right here at the latest (winsource.go).
	m.freezeFix(j, src, "")
	c := Command{Cmd: "sync", Job: j.ID, Token: j.Token, Final: final, Compress: !j.NoCompress,
		Disks: inventory.Without(j.Disks, j.EmptyDisks), EmptyDisks: j.EmptyDisks, PlainDisks: j.Plain, PlainIDs: j.PlainIDs, DiskPlaces: j.DiskPlaces, LeftPlaces: j.LeftPlaces, Options: map[string]string{}, Pass: j.PassNo, Last: j.Memo, NoAlloc: j.NoAlloc,
		Expect: j.SrcDisks, ExpectNames: diskNamesHold(src) && transfer.DisksNamed(j.SrcDisks),
		NoShadowSet: j.Params["shadow_set"] == "off", ReadOnlySet: j.Params["shadow_set"] == "read-only",
	}
	m.speedBegins(j, &c)
	if src.Machine != nil && src.Machine.Platform == "nutanix" {
		c.ProtectionDomain = nutanixPDMode(j)
	}
	if c.EncryptedOnly = m.encryptedOnly(src); c.EncryptedOnly && c.ProtectionDomain != "" {
		c.ProtectionDomain = "off" // it reads over iSCSI
	}
	c.Space = m.spaceFor(j, src)
	if !final && turnKey(src) != "" {
		c.HostCopies = len(m.hostBusy(j, src)) + 1
	}
	c.Earlier = earlierPass(j)
	c.Records = src.Records
	m.ownCommand(&c, j)
	c.ReadLive = m.readsLive(j, src, final)
	if !c.ReadLive && m.lookWanted(j, src, final) {
		// The new VM looks at the copied disks once this copy is answered
		// (read only) and says what the system is used for, and what may
		// keep a Windows from its next start (roles.go).
		c.Options[transfer.LookOption] = "1"
		if lookOutdated(j) {
			j.logStep(trace.Info, "guest.roles", "", "the copied disks are looked at again after this copy: what this machine is used for was judged by the rules of an older release", trace.F{"rules": j.GuestRoles.Rules, "now": roleRules})
		}
	}
	c.LiveRounds = true
	if final {
		c.NeedShadow, c.NeedMoment = needShadow(j), needMoment(j)
	}
	c.ShutdownFirst = final && shutdownFirst(j, src)
	c.DisconnectFirst = final && disconnectFirst(j, src)
	if c.ShutdownFirst {
		c.OffWait, c.OffTold = m.offTime(j), m.offTold(j)
	}
	if c.ShutdownFirst || c.DisconnectFirst {
		m.srcOffOrdered(j, src, c.DisconnectFirst)
	}
	c.FreeLater = final && (c.ShutdownFirst || c.DisconnectFirst || j.after() == "keep")
	j.SrcShutting = nil // of an earlier copy
	if j.NoMemo || j.strayWrote() != nil {
		c.Last, c.NoRecord = nil, true
	}
	if c.AskClock = !final && asksClock(j, src); c.AskClock {
		j.HostClock = nil // it is looked at anew
	}
	if j.ResetTracking && !final {
		// The record starts anew: nothing can be asked from the old point.
		c.ResetTracking, c.Last = true, nil
	}
	// How far the source's record is trusted (trust.go).
	audit := false
	rt := m.recordTrust(j)
	c.PerfEvents = rt.Kind == platform.LinuxOld && rt.Mode != RecordOff
	switch {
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
		extra, own := j.partIPs(rcv)
		for _, ip := range append(extra, own...) { // the source takes the first that answers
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
		c.Moment = momentAsked(j)
		c.MomentWait = m.groupAhead(j)
	}
	j.pauseAsked = false
	if final {
		c.Freeze = j.Freeze
		c.HoldPause = holdPause(j, src)
		j.pauseAsked = c.HoldPause
		if line, _ := pauseHoldLine(j, src); line != "" {
			lvl := trace.Info
			if !c.HoldPause && dbRoleOf(j, src) != "" {
				lvl = trace.Warn
			}
			j.logStep(lvl, "cutover.pause-hold", "", line, trace.F{"pause_hold": c.HoldPause, "chosen": j.Params["pause_hold"], "by": j.PauseHoldBy})
		}
		if c.ShutNet = netShutAsked(j, src) && (j.after() == "shutdown" || j.after() == "disconnect"); c.ShutNet {
			c.LetIn = m.lookAddrs()
		} else if why := netShutMissed(j, src); why != "" {
			j.logStep(trace.Warn, "source.net-shut", trace.PhSkip, why, nil)
		}
		m.adaptOptions(j, src, rcv, c.Options, false)
	}
	m.heldOver(j) // a cutover that waited is over with this copy (cutagain.go)
	j.cardsOff, j.readerNew, j.finalBefore, j.takenUp = false, time.Time{}, nil, false
	if c.Resume {
		j.finalBefore = &finalMoments{at: j.FinalMoment, letGo: j.FinalLetGo}
	}
	j.final, j.Progress, j.RetryAt = final, nil, nil
	finalMomentsReset(j, final)
	j.progAt, j.progGap = time.Time{}, 0
	pf := trace.F{"final": final, "path": j.Path, "targets": c.Targets, "relay": c.Relay, "compress": c.Compress, "limit_mbps": c.LimitMbps,
		"disks": c.Disks, "source": src.Name, "receiver": rcv.Name, "receiver_ips": rcv.IPs}
	j.srcShutUntil = time.Time{}
	j.FromCopy, j.AddrsTold = nil, nil // the source can be read again
	if final {
		if src.Machine != nil && !j.Plain {
			// What the source says of itself now (BitLocker may have been
			// turned on since the job was made).
			j.BitLockerAgent = bitlockerAgent(src.Machine.WithUSB(j.Disks), j.Disks)
		}
		m.freezeDisks(j, src)
		j.State, j.Detail = "cutover", finalRunning
		pf["freeze"] = j.Freeze
		writes := ", while the source writes on"
		if j.Freeze {
			writes = ", with the source's writes paused for it"
		}
		if c.ShutdownFirst {
			// The guest takes its time to shut down: not a dead copy
			// (passwatch.go) while that may still be going on.
			j.srcShutUntil = time.Now().Add(srcShutAllow)
			j.Detail = shutsFirst
			pf["shutdown_first"] = true
			j.logStep(trace.Info, "pass.start", trace.PhOK, "CUTOVER started: the source is shut down first (as chosen), then the final copy reads its disks", pf)
		} else if c.DisconnectFirst {
			j.Detail = "taking the source off the network, then the final copy"
			pf["disconnect_first"] = true
			pf["freeze"] = j.Freeze
			j.logStep(trace.Info, "pass.start", trace.PhOK, "CUTOVER started: the source is taken off the network first (as chosen), then the final copy"+writes, pf)
		} else {
			j.logStep(trace.Info, "pass.start", trace.PhOK, "CUTOVER started: the final copy"+writes, pf)
		}
		// Services a person chose to have stopped on the source before its
		// final copy (winsource.go).
		m.stopServicesOrder(j, src, &c)
		m.ownServicesOrder(j, src, &c)
	} else {
		j.State, j.Detail = "syncing", ""
		m.jt(j).Done("pass.start", fmt.Sprintf("pass %d started", j.PassNo), pf)
	}
	m.runIdxAdd(j, src)
	m.flowStarted(j, src)
	// A copy without a record (or a rehash) compares everything too: it
	// counts as the compare before a cutover (lastCompare also checks that
	// nothing was skipped). audit: it also counts what the record missed.
	_ = audit
	p := Pass{No: j.PassNo, Start: time.Now(), Final: final, Rehash: c.Rehash, AtOnce: atOnce, Audit: c.Audit, NoRecord: m.noRecordWhy(j, &c), LimitMbps: c.LimitMbps,
		CompareAll: c.Last == nil || c.NoRecord || c.Rehash || c.Audit, SourceOff: m.offAlready(j)}
	if final == j.RetryFinal {
		p.Retry = j.RetryNo // an automatic try, also one that waited: for its line, for its machine
	}
	if c.ReadLive {
		p.Shadow = passLive
	}
	j.Passes, j.FirstCopyAt = append(j.Passes, p), nil
	j.dropOldest()
	j.passOrder = m.enqueue(src, c)
	m.save()
	return nil
}

// syncWait is how long a job waits after a good pass before its next
// scheduled one: its interval, but never less than the pass itself took.
// A source that is read in full each pass (no changed-block record, e.g.
// Nutanix through the image service) keeps the platform's storage busy for
// the whole pass; this keeps it busy at most half of the time, whatever
// interval was set, and is said in the trail when it stretches the wait.
//
// Not where the next pass reads only what was written: there a pass that was
// longer than the interval leaves the writes of all that time, and the next
// one brings them over at once. Until 2026-12-24 a machine of 16 TiB rested
// for two and a half days after its first copy. (One whose passes do not get
// shorter that way keeps its storage busy like one that is read in full.)
func (m *Manager) syncWait(j *Job, p *Pass) time.Duration {
	w := time.Duration(j.IntervalMin) * time.Minute
	took := time.Duration(p.Seconds * float64(time.Second)).Round(time.Minute)
	if f := forecast(j); took > w && f != nil && f.Reads == "written" && pays(j, p) {
		if j.daily() {
			return 0 // in its quiet hour (nextCopy)
		}
		m.jt(j).Event(trace.Info, "schedule", fmt.Sprintf("the next scheduled copy starts now and not in %d min: this one took %s, and what the source wrote in that time is still to be copied", j.IntervalMin, took),
			trace.F{"interval_min": j.IntervalMin, "took_s": int64(took.Seconds())})
		return 0
	}
	if took > w {
		m.jt(j).Event(trace.Info, "schedule", fmt.Sprintf("next scheduled copy in %s instead of %d min: the last one took that long, and the source's storage is given as much rest as the copy took", took, j.IntervalMin),
			trace.F{"interval_min": j.IntervalMin, "wait_s": int64(took.Seconds())})
		return took
	}
	return w
}

func (m *Manager) passDone(j *Job, res *transfer.SendResult, errText string) {
	// A pass that ended by itself before a stop, or a pause, took effect.
	j.Stopping, j.personPause, j.pacePaused, j.yieldTo, j.yieldKey, j.hoursTo, j.limitTo = nil, false, "", "", "", false, false
	if len(j.Passes) == 0 {
		j.Passes = append(j.Passes, Pass{Start: time.Now()})
	}
	p := &j.Passes[len(j.Passes)-1]
	p.Seconds = time.Since(p.Start).Seconds()
	wasOff := p.SourceOff
	p.SourceOff = m.offAlready(j) // its reader has said so since
	m.overNow(j)
	if b := j.finalBefore; b != nil && res != nil && res.AlreadyFinal && b.at != nil {
		j.FinalMoment, j.FinalLetGo = b.at, b.letGo // what the new VM holds is of that try
	}
	if res != nil && errText == "" {
		// The first good copy fixes the set of source disks; a later one
		// that read another set is not a good copy (diskset.go).
		if why := m.diskSetAfterPass(j, res); why != "" {
			errText = why
			j.logStep(trace.Error, "source.disk-set", trace.PhFail, why, trace.F{"earlier": len(j.SrcDisks), "now": len(diskSetOf(res))})
		}
	}
	// A failed copy keeps the memo of the last good one: the new VM's seal
	// decides whether it still holds (the new VM drops it at the first
	// block it writes), so a copy refused before it sent anything does not
	// make the next one compare every disk in full (the lab, 2026-12-10:
	// 60 GiB compared in 14 minutes after a refused disk set, for 481 MiB
	// that had changed).
	if errText == "" {
		if p.Final {
			j.FinalLeftNoRecord = j.FinalLeftNoRecord || j.Memo != nil
		} else {
			j.FinalLeftNoRecord = false
		}
		j.Memo = nil
		if res != nil && !j.NoMemo {
			j.Memo = res.Memo
		}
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
		var zeros []string
		for _, d := range res.Disks {
			missed += d.RecordMissed
			during += d.WrittenDuring
			if d.UnnamedZeros > 0 {
				p.UnnamedZeros += d.UnnamedZeros
				zeros = append(zeros, fmt.Sprintf("%d on disk %d", d.UnnamedZeros, d.Disk))
			}
		}
		if p.UnnamedZeros > 0 {
			whole := "The disk was"
			if len(zeros) > 1 {
				whole = "These disks were"
			}
			j.logStep(trace.Info, "source.unnamed-zeros", trace.PhOK, fmt.Sprintf("the source's change record left out %d block(s) that read as zeros on the source (%s). %s compared whole, the blocks were sent, and nothing else was left out: the record stays in use",
				p.UnnamedZeros, strings.Join(zeros, ", "), whole), trace.F{"unnamed_zeros": p.UnnamedZeros})
		}
		if during > 0 {
			p.WrittenDuring = during
			j.logStep(trace.Info, "source.written-during", trace.PhOK, fmt.Sprintf("%d block(s) were written on the running source while this copy read it (its record names them): they were sent; nothing was missed",
				during), trace.F{"written_during": during})
		}
		if missed > 0 {
			m.recordMissed(j, p, res, p.Audit, errText == "")
		}
	}
	if (p.Audit || p.CompareAll || j.RecordLost != nil) && errText == "" && res != nil {
		// A copy after the new VM lost its record compared everything (it
		// had no record to go by): that is the compare a cutover waits for.
		// Also after a cutover that did not happen (attemptLeftNoRecord).
		j.AuditNext = false
	}
	if src := m.Nodes[j.SourceNode]; src != nil {
		src.recordHeard = 0 // what it says from now on is compared with what this copy left
	}
	if errText == "" && res != nil {
		j.RecordLost = nil // there is a record again
		m.noteTracking(j, res)
		if src := m.Nodes[j.SourceNode]; src != nil && len(res.Records) > 0 {
			src.Records = res.Records
		}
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
				p.Named += d.Named
				p.NotRead += d.NotRead * bs
				if read := d.WrittenRead; read > 0 {
					p.WrittenRead += read
					p.NotRead += d.Written*bs - read
				} else {
					p.WrittenRead += d.Written * bs
				}
				if readByRecord(d) {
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
		j.adapted(p, res.FinalizeOK, res.FinalizeLog)
	}
	var plan int64 // what a copy that broke off had set out to compare (0: not known)
	if prog := j.Progress; (res == nil || errText != "") && prog != nil && prog.TotalDone > 0 && j.progPass == j.PassNo {
		// It broke off, and its last word on the way says how far it had come.
		// The result that some readers hand over then holds only the disks that
		// were through (a real host, 2026-12-26).
		p.Compared, p.Changed, p.Wire, plan = prog.TotalDone, prog.SentBytes, prog.WireBytes, prog.TotalSize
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
			pf["not_read"], pf["written"], pf["written_read"] = p.NotRead, p.Written, p.WrittenRead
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
	m.noteDisksLeft(j, res)
	if errText == "" {
		m.noteUnusedDisks(j, res)
		m.noteWrittenOver(j, p, res)
		j.DisksToCome = nil
		if j.EmptyAs = nil; res != nil {
			j.EmptyAs = res.Empty
		}
	}
	if errText != "" {
		if toldToStop(errText) {
			errText = endedThere
			if src := m.Nodes[j.SourceNode]; agentInside(src) {
				src.stopped = time.Now()
			}
		}
		p.Error = errText
		j.State, j.Detail = "failed", errText
		j.failStep("pass.done")
		if transfer.IsUnreadable(errors.New(errText)) {
			j.failStep("source.unreadable")
		}
		if strings.Contains(errText, "released by the freeze time limit") {
			j.FailedStep = "source.freeze"
			if n := j.OneMoment; n != nil {
				n.PauseAt, n.PauseBy = nil, "" // the word was for this copy
			}
		} else if strings.Contains(errText, "times in a row at the same place") {
			j.FailedStep = "source.read"
		}
		kept := " (what was copied is kept)"
		if strings.Contains(errText, "is kept)") || strings.Contains(errText, "are kept)") || strings.Contains(errText, "what was copied is kept") {
			kept = "" // the source said so
		}
		m.logEvent(j, "the copy failed: "+errText+kept, trace.Event{Level: trace.Error, Step: "pass.done", Ph: trace.PhFail, Msg: "the copy failed (what was copied is kept)",
			Err: errText, DurMS: int64(p.Seconds * 1000), F: pf})
		if j.IntervalMin > 0 {
			m.nextCopy(j, time.Now(), time.Duration(j.IntervalMin)*time.Minute)
		}
		if spaceShort(errText) && !p.Final {
			j.countSpaceTries(plan)
		}
		m.scheduleRetry(j, p.Final, errText)
		if p.Final && j.RetryAt == nil {
			m.noteMixed(j, errText)
		}
		m.cutoverNeedsTry(j)

		return
	}
	m.retryDone(j)
	p.OK = true
	j.noteHours(res)
	m.momentPassed(j, p, res)
	j.LinkTrouble = nil
	if j.RecordWrong != nil {
		// The copy that found the blocks sent them; a later one compares
		// everything. Either way the new VM now holds them.
		j.RecordWrong.Repaired = true
	}
	j.LostPass = 0
	if p.Final && !p.Finalized {
		// The copy itself worked; the guest adaptation did not.
		j.addLog(passLine(p))
		m.jt(j).Log(trace.Event{Level: trace.Error, Step: "pass.done", Ph: trace.PhFail, Msg: "the final copy is complete, but adapting the copied system failed",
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
		if res != nil {
			m.noteRecordLeft(j)
		}
		m.oldRecord(m.Nodes[j.SourceNode])
		m.shadowNoted(j, p)
		if shadowDue(j) {
			j.NextSync = time.Now()
		} else if j.IntervalMin > 0 {
			m.nextCopy(j, time.Now(), m.syncWait(j, p))
		}
		if j.ThenCutover && p.RecordMissed > 0 {
			// The record was caught wrong on the way to the cutover: the
			// final copy would now compare everything, with the source
			// paused. A person decides.
			j.noCutoverAfter()
			d := compareTime(j)
			j.logStep(trace.Error, "cutover.compare-first", trace.PhFail, fmt.Sprintf("the cutover was not started: the copy before it found changes that the source's record had missed, and repaired them. The final copy would now compare everything, about %s %s. To go ahead that way, choose Cut over again",
				roundMin(d), m.finalHeld(j)), trace.F{"missed": p.RecordMissed})
		}
		if now := time.Now(); j.ThenCutover && !m.lateCutover(j, now) && !m.copyOnceMore(j) && !m.heldLong(j, now) {
			m.cutoverGoesOn(j, p) // another round, or the final copy (rounds.go)
		}
		return
	}
	if why := m.startedSince(j, p, wasOff); why != "" {
		j.State, j.Detail = "failed", why
		j.logStep(trace.Error, "guest.roles", trace.PhFail, why, nil)
		j.failStep("guest.roles")
		if j.IntervalMin > 0 {
			m.nextCopy(j, time.Now(), m.syncWait(j, p))
		}
		return
	}
	m.finalAdapted(j, p)
}

// adapted takes what the new VM's adaptation of the copied system said (ok, log)
// into p. m.mu held.
func (j *Job) adapted(p *Pass, ok bool, log string) {
	p.Finalize, p.Finalized = log, ok
	p.Virtio = ok && strings.Contains(log, "RESULT virtio=yes")
	p.VirtioNet = ok && strings.Contains(log, "RESULT virtio_net=yes")
	p.Displays, p.OwnNIC = "", ""
	if ok {
		p.Displays, p.OwnNIC = displaysFound(log), ownNIC(log)
	}
	p.Tools = ok && toolsScheduled(log)
	if p.Final && !p.Tools && !reporterPlaced(log) {
		// Nothing in the new VM will report: the code goes. Where the
		// adaptation placed a reporter without a tools install (the
		// first-start script's "up", the old tools' uninstall), the
		// code stays good for it: before, that "up" was refused.
		j.ToolsKey = nil
	}
	if p.Final && j.NewLook != nil {
		j.NewLook.Placed = strings.Contains(log, "RESULT look=placed")
		j.newSvcPlaced(log)
	}
	p.Network = networkResult(log)
	p.OldTools = oldToolsResult(log)
	if p.Final {
		j.OldTools, j.OldToolsSince = oldToolsOf(p.OldTools, time.Now()), nil
	}
}

// finalAdapted goes on with a cutover whose data is all on the new VM, once
// the new VM has said how the adaptation of the copied system ended: after a
// final copy, and after the order to start from the last copy (fromcopy.go).
// m.mu held; released during the platform calls.
func (m *Manager) finalAdapted(j *Job, p *Pass) {
	for _, l := range strings.Split(strings.TrimSpace(p.Finalize), "\n") {
		if l != "" {
			j.addLog(l) // the receiver already sent these lines as events
		}
	}
	if !p.Finalized {
		next := "Fix that and cut over again"
		if p.FromCopy {
			next = "Fix that and start from the last copy again"
		}
		if !j.srcAway() { // else its source is started again now, and works on (srcBack)
			next += ", or start the new VM from its own disk as it is"
		}
		j.State, j.Detail = "failed", "everything is copied, but the copied system could not be prepared for the new VM: the log says why. "+next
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
		m.logEvent(j, "not adapted: "+msg, trace.Event{Level: trace.Warn, Step: "finalize.not-adapted", Ph: trace.PhSkip, Msg: msg, F: trace.F{"why": j.NotAdapted}})
	}
	// The boot image looked whether the source's addresses answer on the
	// new VM's own network (addrcheck.go): a cutover that would start the
	// new VM onto an address somebody holds stops here, before anything is
	// switched, and waits for a person.
	// Before that: a copied system that will not start, or of which that
	// is not known (adaptcheck.go).
	m.newAddrsSaid(j)
	if m.adaptCheck(j, p) || m.addrCheck(j, p, src) || m.goneAnswers(j) {
		return
	}
	m.cutoverRest(j, p, src, 0)
}

// cutoverRest is a cutover from the end of the final copy and the
// adaptation on: the switch of the new VM to its own disk, the hand-over
// to SCP, the order to the source and the start. It follows the final copy
// at once, or a person's word after the cutover waited because an address
// of the source answered on the new VM's network (waited: how long;
// addrcheck.go). m.mu held; released during the platform calls.
func (m *Manager) cutoverRest(j *Job, p *Pass, src *Node, waited time.Duration) {
	// The order matters when something goes wrong: the new VM is switched
	// to its own disk first, the source is told to shut down only when
	// that worked, and the new VM is started last. (A destination a person
	// operates, or one that cannot start a VM by itself, keeps the older
	// order: source first.)
	if j.SrcSvcAgain != "" && m.servicesStop(j) {
		return // the new VM stays in the boot image, for the next final copy
	}
	t0 := time.Now()
	st, err := m.starterOf(j)
	if err != nil {
		m.notSwitched(j, err)
		return
	}
	// A job handed to SCP stays in the cutover until the hand-over ended:
	// "done" is said after it (or when it failed, with the handover cause),
	// so waits, waves, reports and lists never count a VM finished that is
	// not yet in its tenant.
	scpRoute := j.Target != nil && j.Target.Pool != "" && st != nil
	// Its application group cuts over together (appgroupcut.go): the new
	// VM is switched and then waits; its cutover is not finished here.
	holding := m.groupHolding(j)
	if st != nil {
		if strings.HasPrefix(j.Detail, finalRunning) {
			j.Detail = toOwnDisk + strings.TrimPrefix(j.Detail, finalRunning)
		}
		if err := m.switchDestination(j, false, !j.StartDest && !scpRoute && holding == nil); err != nil {
			m.notSwitched(j, err)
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
			bitlockerLine(j)
			p.Cutover = time.Since(p.Start).Seconds()
			return
		}
		if scpErr != nil {
			j.logStep(trace.Warn, "scp.place", trace.PhFail, "the new VM could not be put into its SCP group ("+scpText(scpErr)+"); it stays on its network and is started; choose Hand over again later", nil)
		}
	}
	if holding != nil && m.groupHolding(j) == holding {
		// The new VM, switched to its own disk, is not started and nothing
		// is done to the source until every machine of the group is this
		// far.
		m.groupWait(holding, j, scpErr, scpTook)
		return
	}
	if holding != nil && st != nil && !j.StartDest && !scpRoute {
		// The group let go of it during the switch (a person chose to go
		// on without it): its own cutover ends here, as it would have.
		if drv, err := m.driverFor(j); err == nil {
			m.cutoverDone(j, drv, false)
		}
	}
	m.cutoverFinish(j, p, st, scpRoute, scpErr, scpTook, t0, 0, nil, waited)
}

// notSwitched: a cutover stops before the switch of its new VM, and before its source is
// told anything. It goes on from there on a person's word (stoppedAtSwitch). m.mu held.
func (m *Manager) notSwitched(j *Job, err error) {
	j.State, j.Detail = "failed", "the new VM is ready but could not be switched to its own disk: "+err.Error()+". "+m.srcUntouchedNow(j, "Nothing was done to the source: it still runs, on the network, with hcimig on it")
	j.addLog(j.Detail)
	j.failStep("boot.switch-to-disk")
}

// cutoverFinish is the end of a cutover whose final copy and adaptation
// are good and whose new VM is switched to its own disk (where hcimig
// operates the destination): the source is told what was chosen for it,
// and the new VM is started. waited: how long the new VM waited for its
// application group before this (0: it did not). toldBefore: the source
// was told before (a group tells its sources in order, appgroupcut.go)
// and this was the answer; nil: it is told here. addrWaited: how long
// the cutover waited for a person because an address of the source
// answered on the new VM's network (addrcheck.go). m.mu held; released
// during the wait and the platform calls.
func (m *Manager) cutoverFinish(j *Job, p *Pass, st dest.Starter, scpRoute bool, scpErr error, scpTook time.Duration, t0 time.Time, waited time.Duration, toldBefore *bool, addrWaited time.Duration) {
	if m.cutoverEnds(j, p, st, scpRoute, scpErr, waited, toldBefore) {
		m.cutoverTook(j, p, scpTook, t0, waited, addrWaited)
	}
}

// cutoverEnds is all of that but the time it took. ended: the cutover is
// done; otherwise the job says what it failed at or waits for. m.mu held;
// released during the wait and the platform calls.
func (m *Manager) cutoverEnds(j *Job, p *Pass, st dest.Starter, scpRoute bool, scpErr error, waited time.Duration, toldBefore *bool) (ended bool) {
	src := m.Nodes[j.SourceNode]
	if m.goneCameBack(j, true) {
		return false
	}
	gone := j.sourceGone()
	if !gone && (toldBefore == nil || !*toldBefore) {
		if m.servicesFresh(j); m.servicesStop(j) || m.servicesWait(j) {
			return false
		}
	}
	// A source that went off before the final copy is looked at again when
	// that copy is not just over: an application group's start, a long
	// hand-over (srclook.go). It may have been started meanwhile.
	if !gone && m.hcimigStarts(j) && m.srcLookBeforeStart(j, p, toldBefore != nil) {
		return false
	}
	var told bool
	if toldBefore != nil {
		told = *toldBefore
	} else {
		told = m.sourceOff(j, src)
	}
	if st == nil {
		if m.hcimigStarts(j) {
			// The customer's gate before the new VM is started (hooks.go).
			if err := m.hookGate(j, hookStart); err != nil {
				m.hookHold(j, err)
				m.hookHeldState(j)
				return false
			}
		}
		var ran servicesRanError
		if err := m.bootDestination(j); errors.As(err, &ran) {
			m.servicesFailed(j, ran.Error())
			return false
		} else if err != nil {
			j.State, j.Detail = "failed", "the new VM is ready but could not be switched to its own disk: "+err.Error()
			j.addLog(j.Detail)
			j.failStep("boot.switch-to-disk")
			return false
		}
	} else if j.StartDest {
		if err := m.startDestination(j, st, told); errors.Is(err, errSourceHeld) {
			j.State, j.Detail = "failed", m.heldDetail(j)
			j.addLog(j.Detail)
			j.failStep("power.source-off")
			return false
		} else if errors.Is(err, errHookHeld) {
			m.hookHeldState(j)
			return false
		} else if err != nil {
			m.startRefused(j, err)
			return false
		}
		if j.Target != nil && j.Target.Pool != "" && scpErr == nil {
			m.verifyRunning(j)
		}
	} else if scpRoute || waited > 0 || j.State == "cutover" {
		// Not started: the cutover ends here, after the hand-over (or
		// after the wait for its application group, or for a person when
		// the new VM was switched before that: goOnFromCopy).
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
	return true
}

// cutoverTook says how long the cutover took, and where: the number to watch.
// It must not depend on the size of the disks. m.mu held.
func (m *Manager) cutoverTook(j *Job, p *Pass, scpTook time.Duration, t0 time.Time, waited, addrWaited time.Duration) {
	sw, total := time.Since(t0), time.Since(p.Start)-waited-addrWaited
	p.Cutover = total.Seconds()
	ended := time.Now().UTC()
	p.Ended = &ended
	swWords := "switching the new VM to its own disk and starting it"
	if j.FoundOff != nil {
		swWords = "switching the new VM to its own disk (left off, as its source is)"
	} else if !j.StartDest {
		swWords = "switching the new VM to its own disk (not started, as chosen)"
	}
	what := "the final copy with the adaptation"
	if p.FromCopy {
		what = "the adaptation (no final copy was made)"
	}
	lvl, msg := trace.Info, fmt.Sprintf("the cutover took %s: %s %s, %s %s",
		total.Round(time.Second), what, time.Duration(p.Seconds*float64(time.Second)).Round(time.Second), swWords, sw.Round(time.Second))
	if scpTook > 0 {
		msg += fmt.Sprintf(" (of which SCP %s)", scpTook.Round(time.Second))
	}
	if waited > 0 {
		msg += fmt.Sprintf("; before that the new VM waited %s for the other machines of its application group, which is not counted", waited.Round(time.Second))
	}
	if addrWaited > 0 {
		msg += fmt.Sprintf(" (not counted: %s in which the cutover waited for a person)", addrWaited.Round(time.Second))
	}
	if a := j.CutoverAsked; a != nil && addrWaited == 0 && a.Before(p.Start.Add(-5*time.Second)) {
		msg += fmt.Sprintf(" (%s after Cut over was chosen: a copy ran first, %s)", time.Since(*a).Round(time.Second), m.srcMeanwhile(j))
	}
	if total > CutoverTarget {
		lvl = trace.Warn
		msg += fmt.Sprintf(". That is longer than the %s a cutover should take", CutoverTarget)
		if !p.Unchanged && p.NotRead == 0 && !p.FromCopy {
			if p.NoRecord != "" {
				msg += ": all of it was read and compared, because " + p.NoRecord
			} else {
				msg += ": the source could not say what had changed since the last copy, so all of it was read and compared"
			}
		}
	}
	j.logStep(lvl, "cutover.time", trace.PhOK, msg, trace.F{"total_s": int64(total.Seconds()), "pass_s": int64(p.Seconds), "switch_s": int64(sw.Seconds()),
		"source_unchanged": p.Unchanged, "written": p.Written, "not_read": p.NotRead, "scp_s": int64(scpTook.Seconds())})
	bitlockerLine(j)
}

// bitlockerAgent: the BitLocker volumes of mach that the agent inside
// Windows reads decrypted ("<disk> (BitLocker, partition 2)"); only the
// disks named in only when it names any. Not one that is locked there. nil
// on any other route: there they are copied encrypted (Preflight).
func bitlockerAgent(mach *inventory.Machine, only []string) []string {
	if !byWindowsAgent(mach) {
		return nil
	}
	var out []string
	for _, d := range mach.Disks {
		if len(only) > 0 && !containsFold(only, d.Name) {
			continue
		}
		for _, e := range strings.Split(d.Encrypted, "; ") {
			if strings.HasPrefix(e, "BitLocker") && !strings.HasPrefix(e, inventory.BitLockerLocked) {
				out = append(out, d.Name+" ("+e+")")
			}
		}
	}
	return out
}

func containsFold(l []string, s string) bool {
	for _, v := range l {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// bitlockerLine: at the end of a cutover through the Windows agent of a
// machine with BitLocker volumes, the record says that the new VM's
// volumes are not encrypted (Windows handed the agent the volumes
// decrypted; the lab, 2026-12-11). The report's "left to do" and the
// machine's Clean up say it too (Job.BitLockerAgent). m.mu held.
func bitlockerLine(j *Job) {
	if len(j.BitLockerAgent) == 0 {
		return
	}
	j.logStep(trace.Warn, "cutover.bitlocker", trace.PhOK, "BitLocker: the new VM's volumes "+strings.Join(j.BitLockerAgent, ", ")+
		" are not encrypted on HCI (Windows handed the agent the volumes decrypted). Turn BitLocker on again in the new VM; a TPM protector needs a TPM on the new VM (this machine's setting \"TPM 2.0 on the new VM\")",
		trace.F{"volumes": j.BitLockerAgent, "tpm": j.Spec != nil && j.Spec.TPM})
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
	case j.sourceGone():
		return "keep" // nothing can be ordered from it (fromcopy.go)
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
// at the cutover ("" when it can): the reader of a Nutanix VM had no call
// for it in earlier releases. Asked wherever the choice is made (a job, a
// person's change, a bulk action, a batch, a wave's default), because a
// choice that fails at the cutover leaves both machines on the network.
func cannotDisconnect(n *Node) string {
	if n == nil || n.Machine == nil {
		return ""
	}
	if n.Machine.Platform == "nutanix" && !n.Machine.OffFirst {
		return "the collector that reads this Nutanix VM is older and cannot take it off the network: update the collector, or choose to shut the source down, or leave it as it is and disconnect its cards in Prism yourself"
	}
	return ""
}

// offWords are the words for what the cutover does to the source: the
// order given, the state reached, that it failed, and what a person does then.
func (j *Job) offWords() (order, state, failed, byHand string) {
	if j.after() == "disconnect" {
		return "disconnect its network cards", "off the network", "the source could not be taken off the network", "take it off the network yourself"
	}
	return "shut down", "off", "the source could not be shut down", "shut it down yourself"
}

// leftAlone is the record's line for a source nothing is done to.
const leftAlone = "nothing is done to the source (as chosen, or nothing was chosen): it stays as it is, and a source that runs stays on the network. The new VM is not started; do not start it with the same address while the source is still on the network"

// leftAloneBoth: the source keeps running AND the new VM is started. The
// two are then on the network together, with one name and, where the
// address is fixed, one address (a Windows guest gets its fixed address
// back at the first start). The console says so before the cutover; the
// record says it for a cutover asked for through the command line or the
// API, where nobody saw that (the lab, 2026-12-05).
const leftAloneBoth = "nothing is done to the source (as chosen, or nothing was chosen): it stays as it is, and the new VM is started as the last step of the cutover. Unless the source is switched off by then, both will be on the network with the same name and, where the new VM keeps it, the same address: take the source off the network or shut it down before the new VM is used"

// leftAloneOff: a source nothing is done to that hcimig knows is off.
const leftAloneOff = "nothing is done to the source (as chosen, or nothing was chosen): it was off before the cutover and stays off, as it is"

// leftAloneImage: the same for a machine started from the hcimig image,
// whose own system is not running at all.
const leftAloneImage = "nothing is done to the source (as chosen, or nothing was chosen): it stays as it is, started from the hcimig image, its own system off. Do not start it from its own disk while the new VM is in use with the same address"

// leftAloneFor picks the line for a source.
// leftAloneLine: the record's line and its level for a source nothing is
// done to, by whether the new VM is started beside it.
// It is written before the new VM is started (a hook or a hold may still
// stand between): it says the start as the cutover's last step, not as
// done. off: hcimig knows the source is off (srcKnownOff); then it says
// so, and no warning of two machines on the network (the lab, release
// 146: "both are now on the network" of a source that was off, before a
// new VM that its hook then held).
func leftAloneLine(j *Job, src *Node, off, byHand bool) (level, text string) {
	level, text = trace.Info, leftAloneFor(src)
	if byHand { // a person starts the new VM: hcimig does not, whatever was chosen
		if text == leftAlone && off {
			text = leftAloneOff + ". Do not start the source while the new VM is in use with the same address"
		}
		return level, text
	}
	if text == leftAlone && off {
		text = leftAloneOff + ". The new VM is not started (as chosen)"
		switch {
		case j.StartDest:
			text = leftAloneOff + ". The new VM is started as the last step of the cutover: do not start the source while the new VM is in use with the same address"
		case j.FoundOff != nil:
			text = leftAloneOff + ". The new VM is left off too, because the source was switched off when this machine was added"
		}
		return level, text
	}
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
	if m.srcKnownOff(j) {
		// The lab, release 145: "the machine keeps running" of a VM that
		// was off.
		return "the source is off (its platform says so), so nothing changes on it meanwhile"
	}
	return "the machine keeps running"
}

// srcServes: j's source is a machine at work, as far as is known: neither off, nor
// started from the hcimig image, nor a disk image file. m.mu held.
func (m *Manager) srcServes(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	return src != nil && src.Machine != nil && !src.Machine.BootImage && src.Machine.Platform != "image" && !m.srcKnownOff(j)
}

// srcKnownOff: the source is off, as far as hcimig knows it now: the last
// look at it said so, or it was off already for this cutover's final copy
// and nothing has seen it run since, or its platform's last listing says
// so. m.mu held.
func (m *Manager) srcKnownOff(j *Job) bool {
	off, _ := m.srcPower(j)
	return off
}

// srcPower is srcKnownOff with whether anything is known of it at all. m.mu held.
func (m *Manager) srcPower(j *Job) (off, known bool) {
	// What an earlier cutover saw of its source (started outside hcimig
	// during its hold, its last look, off before its final copy) is that
	// cutover's: once it was given up or gone back from, and before the
	// next one begins (cutoverBegins clears them), it says nothing of the
	// source now. The lab, release 146: the compare before a planned
	// cutover said "the machine keeps running" of a source its operator
	// had just stopped, from the earlier cutover's go-back.
	over := lastCutoverOver(j)
	if !over && j.SrcStarted != nil {
		return false, true
	}
	// The newest word on its power: this cutover's look at it, its own
	// reader's (the start of its last copy, or a look; kept over a manager
	// restart), the platform's listing (in memory, filled only when the
	// connection's VMs are listed). The lab, release 146: after a restart
	// of the manager a VM that was off was said to keep running, although
	// its reader had just read it without a snapshot because it was off.
	var at time.Time
	say := func(o bool, t time.Time) {
		if !known || t.After(at) {
			off, at, known = o, t, true
		}
	}
	if l := j.srcLooked; !over && l != nil && l.Err == "" {
		say(!l.On, l.At)
	}
	if !over && j.SrcWasOff {
		t := time.Time{}
		if j.SrcOffSaid != nil {
			t = *j.SrcOffSaid
		}
		say(true, t)
	}
	src := m.Nodes[j.SourceNode]
	if src != nil && src.Power != "" {
		say(src.Power == "off", src.PowerAt)
	}
	if src != nil && src.VMRef != "" {
		if p, t := m.listedPowerAt(src.Conn, src.VMRef); p != "" {
			say(srcOff(p), t)
		}
	}
	return off, known
}

// notePower keeps what a source's reader saw of its power (Node.Power).
// m.mu held.
func (m *Manager) notePower(src *Node, off bool, at time.Time) {
	if src == nil || at.Before(src.PowerAt) {
		return
	}
	p := map[bool]string{true: "off", false: "on"}[off]
	changed := src.Power != p
	src.Power, src.PowerAt = p, at
	if j := m.Jobs[src.JobID]; j != nil && !off && j.SourceNode == src.ID {
		m.offNoMore(j, at)
	}
	if changed {
		m.save()
	}
}

// lastCutoverOver: j's last cutover ended without its new VM taking over
// (its final copy was given up, or the machine went back to its source)
// and no cutover was asked for since. A cutover belongs to the final copy
// that started after it was asked for (Job.CutoverAsked). m.mu held.
func lastCutoverOver(j *Job) bool {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		p := j.Passes[i]
		if !p.Final {
			continue
		}
		return p.GivenUp && (j.CutoverAsked == nil || !j.CutoverAsked.After(p.Start))
	}
	return false
}

// sourceOff tells the source to shut down or to go off the network (after
// removing hcimig from it, when it has an agent), as a person chose for
// the job. It reports whether either was ordered. Nothing chosen, or
// "keep": nothing is done to the source. m.mu held.
func (m *Manager) sourceOff(j *Job, src *Node) (told bool) {
	j.srcOffAt, j.srcOffOK, j.srcOffLate, j.srcOffIn = time.Time{}, false, false, 0
	j.srcOffHeld = false
	j.srcToldAt, j.offWatch = time.Time{}, nil
	after := j.after()
	j.CutAfter, j.CutSrc = after, ""
	if j.sourceGone() {
		m.goneNotTold(j, src)
		return false
	}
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
	held := m.takePaused(j, src, off)
	j.srcOffHeld = held
	if j.SrcOnForFinal {
		j.SrcOffFirst, j.SrcWasOff, j.SrcNetOffFirst, j.SrcOnForFinal = false, false, false, false // it is told now
	}
	shut := m.takeNetShut(j, src, off)
	if after == "shutdown" && j.SrcOffFirst && src != nil {
		// Its reader shut it down before the final copy (shutfirst.go):
		// nothing to tell, nothing to wait for.
		j.srcOffAt, j.srcOffOK = time.Now(), true
		j.SrcOffFirst = false // from here on it stays off, as after any cutover with "shut down"
		j.CutSrc = "off"
		if j.SrcStarted != nil {
			j.logStep(trace.Warn, "power.source-off", trace.PhOK, m.srcOffAgainWord(j), trace.F{"source": src.Name, "how": after, "ran_since": j.SrcStarted.Since})
			return false
		}
		j.OffBeforeFinal = "off"
		// Only what is known (srclook.go): the lab, release 143, wrote
		// "the source is off" of a source somebody had started by hand.
		j.logStep(trace.Info, "power.source-off", trace.PhOK, m.srcOffWord(j, false), trace.F{"source": src.Name, "how": after, "before_final": true, "looked": j.srcLooked != nil})
		return false
	}
	if after == "shutdown" && j.SrcWasOff && src != nil {
		// Off already before the final copy, not by hcimig: nothing to
		// tell (the lab, release 144, told it to shut down "(cutover
		// complete)").
		j.srcOffAt, j.srcOffOK = time.Now(), true
		j.CutSrc = "was-off"
		if j.SrcStarted != nil {
			j.logStep(trace.Warn, "power.source-off", trace.PhOK, m.srcOffAgainWord(j), trace.F{"source": src.Name, "how": after, "ran_since": j.SrcStarted.Since})
			return false
		}
		j.logStep(trace.Info, "power.source-off", trace.PhOK, m.srcWasOffWord(j), trace.F{"source": src.Name, "how": after, "before_final": true, "was_off": true, "looked": j.srcLooked != nil})
		return false
	}
	if after == "disconnect" && j.SrcNetOffFirst && src != nil {
		// Its reader took it off the network before the final copy.
		j.srcOffAt, j.srcOffOK = time.Now(), true
		j.SrcNetOffFirst = false // from here on it stays off the network, as after any cutover with "disconnect"
		j.CutSrc = "net-off"
		if j.SrcStarted != nil {
			j.logStep(trace.Warn, "power.source-off", trace.PhOK, m.srcOffAgainWord(j), trace.F{"source": src.Name, "how": after, "ran_since": j.SrcStarted.Since})
			return false
		}
		j.OffBeforeFinal = "net-off"
		j.logStep(trace.Info, "power.source-off", trace.PhOK, m.srcOffWord(j, true), trace.F{"source": src.Name, "how": after, "before_final": true, "looked": j.srcLooked != nil})
		return false
	}
	if src != nil && !j.KeepAgent && src.AgentFiles != nil && !off {
		// Nothing is done to the source: hcimig stays on it until the
		// cutover is over (cutoverDone). A cutover that waits for a person
		// (an address that answered, a hook, a failed start) keeps it, so
		// that the source can still be looked at, copied again and gone back
		// from (lab, 2026-12-10: it was removed before the hook was asked).
		j.AgentLater = true
		lvl, text := leftAloneLine(j, src, m.srcKnownOff(j), m.manualDest(j))
		j.logStep(lvl, "power.source-off", trace.PhSkip, text, trace.F{"source": src.Name, "how": "keep"})
		stays := "hcimig stays on the source until the new VM is started; it removes itself from the source then"
		if m.manualDest(j) { // nobody tells the manager of that start: agentGoesNow is before it
			stays = "hcimig stays on the source until this cutover is over and removes itself from the source then; a person starts the new VM after that"
		}
		j.logStep(trace.Info, "cleanup.agent", "", stays, trace.F{"source": src.Name})
	} else if src != nil && !j.KeepAgent && src.AgentFiles != nil {
		// Shut down or disconnected: hcimig removes itself first and does
		// the rest afterwards (once the source is off the network it could
		// not be removed any more).
		m.startUninstall(src, j, after, false)
		if len(src.queue) > 0 && src.queue[len(src.queue)-1].Cmd == "uninstall" {
			last := &src.queue[len(src.queue)-1]
			last.Paused, last.NetShut = held, !shut.IsZero()
		}
		if !shut.IsZero() {
			j.logStep(trace.Info, "power.source-off", trace.PhStart, "source told to "+order+" once hcimig is removed from it"+netShutHow(shut), trace.F{"source": src.Name, "how": after, "net_shut_since": shut})
		} else if held {
			j.logStep(trace.Info, "power.source-off", trace.PhStart, "source told to "+order+pausedHow+"; hcimig removes itself from it after that", trace.F{"source": src.Name, "how": after, "paused": true})
		} else {
			j.logStep(trace.Info, "power.source-off", trace.PhStart, "source told to "+order+" once hcimig is removed from it", trace.F{"source": src.Name, "how": after})
		}
		told = true
	} else if off && src != nil {
		cmd := "shutdown-source"
		if after == "disconnect" {
			cmd = "disconnect-source"
		}
		// (OffWait: its copy is made. It goes off when it can, and the new VM waits for
		// that, or for a person: holdForSource.)
		m.enqueue(src, Command{Cmd: cmd, Job: j.ID, Pass: j.PassNo, Paused: held, NetShut: !shut.IsZero(), OffWait: offWaitAny})
		if held {
			order += pausedHow
		} else if !shut.IsZero() {
			order += netShutHow(shut)
		}
		j.logStep(trace.Info, "power.source-off", trace.PhStart, "source told to "+order, trace.F{"source": src.Name, "how": after, "paused": held})
		told = true
	} else if src != nil {
		off := m.srcKnownOff(j)
		lvl, text := leftAloneLine(j, src, off, m.manualDest(j))
		j.logStep(lvl, "power.source-off", trace.PhSkip, text, trace.F{"source": src.Name, "how": "keep"})
		if off && canBeFoundOff(src) {
			j.CutSrc = "was-off" // so it does not run on beside the new VM
		}
	}
	if told {
		j.CutSrc = "off"
		if after == "disconnect" {
			j.CutSrc = "net-off"
		}
		j.srcToldAt = time.Now()
		m.watchSourceOff(j, j.srcToldAt)
		m.save() // the order waits until this is on disk (lasting)
	}
	if !off {
		m.recordRanOn(j, time.Time{}, false)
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
	// The cards its platform took off, all of them or, when it failed, some.
	var cards []NetCard
	b, _ := json.Marshal(e.F["net_cards"])
	json.Unmarshal(b, &cards)
	j.tookCards(cards)
	if stays, _ := e.F["net_stays"].(bool); stays {
		j.SrcNetStays = true
	}
	if fieldTrue(e.F, "before_final") {
		return false // before the final copy: the reader's reports say it (sourceOffSaid)
	}
	if j.State == "done" && (j.Old.ordered() != nil || j.SrcUnsure.later()) {
		m.oldOffSaid(j, e, in)
		return true
	}
	if e.Ph == trace.PhOK {
		var cut *PowerCut
		if b, err := json.Marshal(e.F["cut"]); err == nil {
			json.Unmarshal(b, &cut)
		}
		m.srcWentOff(j, cut)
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
	m.srcShuttingOver(j)
	j.srcOffAt, j.srcOffOK, j.srcOffLate, j.srcOffIn = time.Now(), ok, false, 0
	if w := j.GroupWait; w != nil && ok {
		w.Off = true
	}
	if ok && offIn > 0 && offIn <= 5*time.Minute {
		j.srcOffIn = offIn
	}
	if !j.srcOffWaiting {
		m.ranOnUntilOff(j) // else once it is off (startDestination)
	}
	_, state, failed, byHand := j.offWords()
	switch {
	case j.srcOffWaiting:
		// The cutover waits for this word and records it itself.
	case heldForSource(j) && j.srcOffOK:
		// The new VM was held back for this word: it is started now. An
		// agent says in how long (ten seconds): it is started when that
		// time has passed.
		how := m.offWho(j) + " said so"
		if j.srcOffIn > 0 {
			how = m.offWho(j) + " said that it is in " + j.srcOffIn.Round(time.Second).String()
		}
		m.heldSourceGone(j, j.srcOffAt, j.srcOffAt.Add(j.srcOffIn), how, j.srcOffIn)
	case !j.srcOffOK:
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, failed+" (see the line above): "+byHand+" now, or two machines are on the network with one address", nil)
		m.srcStillOn(j)
	case late && j.SrcUnsure != nil && j.SrcUnsure.Off == nil:
		m.srcUnsureOver(j, m.offWho(j), j.srcOffAt)
	case late:
		j.logStep(trace.Info, "power.source-off", trace.PhOK, "the source is "+state+" now: "+m.offWho(j)+" said so after the new VM was started", nil)
	}
	m.groupPoke(j) // its group may be waiting for this word to tell the next tier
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
	st, _ := m.starterOf(j)
	return st
}

// starterOf is starterFor for whoever tells the source to go off next. err: hcimig is to
// start the new VM and cannot now, as while nobody is signed in to its platform. nil
// without that: a person starts it, and the source goes off first. m.mu held.
func (m *Manager) starterOf(j *Job) (dest.Starter, error) {
	drv, err := m.driverFor(j)
	if err != nil || drv.Manual() {
		return nil, err
	}
	st, _ := drv.(dest.Starter)
	return st, nil
}

// startDestination starts the new VM as the last step of a cutover. When
// the source was told to shut down, the new VM is started when the source
// is off, as far as that can be known (see SourceOffWait). m.mu held;
// released during the wait and the platform call.
func (m *Manager) startDestination(j *Job, st dest.Starter, told bool) error {
	defer func() { j.StartOrdered, j.SrcWaitSince = nil, nil }() // the platform's answer is known
	mode, wait := "", time.Duration(0)
	meet := ": the two must not be on the network together"
	if j.NetApart == "address" {
		meet = ". It has another address than the source, so it is not held back for longer"
	} else if j.NetApart != "" {
		meet = ". The two are on networks that do not meet, so it is not held back for longer"
	}
	if src := m.Nodes[j.SourceNode]; told && src != nil && src.Machine != nil && !src.Machine.BootImage {
		switch p := src.Machine.Platform; p {
		case "linux", "windows":
			mode, wait = "agent", AgentHeadStart[p]
			most := AgentWordWait
			if most < wait || j.NetApart != "" {
				most = wait
			}
			if j.after() == "disconnect" {
				j.logf("the new VM is started when the source has disabled its network cards (it says in how long, once hcimig is removed from it; %s at most)%s", most.Round(time.Second), meet)
			} else {
				j.logf("the new VM is started when the source has shut itself down (it says in how long, once hcimig is removed from it; %s at most)%s", most.Round(time.Second), meet)
			}
		case "image":
		default:
			mode, wait = "reader", SourceOffWait
			_, state, _, _ := j.offWords()
			j.logf("the new VM is started when the source's platform says the source is %s (%s at most)", state, wait.Round(time.Second))
		}
	}
	var signs srcSigns
	if mode != "" {
		// Kept on disk: a manager that is restarted in this wait goes on
		// waiting (heldAfterRestart).
		now := time.Now().UTC()
		j.SrcWaitSince = &now
		m.save()
	}
	said, saidOK := false, false
	t0 := time.Now()
	j.srcOffWaiting = mode != ""
	// The customer's gate before the new VM is started (hooks.go): asked
	// when the source has been dealt with, right before the start.
	gate, gated := m.hookCall(j, hookStart, nil), false
	var gateRes outResult
	// A Windows agent says that its machine goes off the network, disables the
	// cards, and says so when they are still enabled. That second word can come at
	// any moment from here on: saidNo is asked before each order to start.
	saidNo := func() bool {
		return mode != "" && m.offWaits(j, mode, !j.srcOffAt.IsZero(), j.srcOffOK, m.srcSignsOf(j, time.Now())) == "failed"
	}
	stop := func() (no bool) {
		m.locked(func() { no = saidNo() })
		return no
	}
	start := func() error {
		if gate != nil && !gated {
			gateRes, gated = gate.do(), true
			if !gate.agreed(gateRes) {
				return errHookHeld
			}
		}
		if stop() {
			return errSourceHeld
		}
		m.locked(func() { m.ranOnUntilOff(j) }) // before the new VM answers at the source's address
		return m.startNew(j, st, stop)
	}
	word := j.srcOffAt // of the word that the start below goes by
	err := m.platform(j, "starting the new VM", func() error {
		switch mode {
		case "agent":
			m.waitAgentOff(j, t0, wait)
		case "reader":
			m.waitReaderOff(j, wait)
		default:
			return start()
		}
		why, kept := "", error(nil)
		m.locked(func() {
			if j.CutSrc == "" { // it stays on (keptAtWork)
				if kept = m.servicesLast(j); kept == nil {
					kept = errSourceHeld
				}
				return
			}
			said, saidOK, word = !j.srcOffAt.IsZero(), j.srcOffOK, j.srcOffAt
			signs = m.srcSignsOf(j, time.Now())
			if why = m.offWaits(j, mode, said, saidOK, signs); why == "" {
				j.SrcWaitSince = nil // from here on it is the start itself (orderStart)
			}
		})
		if kept != nil {
			return kept
		}
		if why != "" {
			return errSourceHeld // not known to be off: not started (below)
		}
		return start()
	})
	j.srcOffWaiting = false
	for err != nil {
		if !errors.Is(err, errSourceHeld) {
			if !saidNo() {
				break
			}
			// Not started, by the hook or by the platform (which may have
			// started it all the same: refusedRuns), and its source stays on:
			// that first.
			if !errors.Is(err, errHookHeld) {
				j.StartRefused = clip(trace.Redact(err.Error()), 500)
			}
		}
		// The word may have come since the wait ended.
		said, saidOK, word = !j.srcOffAt.IsZero(), j.srcOffOK, j.srcOffAt
		signs = m.srcSignsOf(j, time.Now())
		if why := m.offWaits(j, mode, said, saidOK, signs); why != "" {
			if gated {
				m.hookTaken(j, gate, gateRes) // its line in the record; it is asked again before the start
			}
			m.holdForSource(j, mode, why, signs, wait)
			return errSourceHeld
		}
		j.SrcWaitSince = nil
		j.srcOffWaiting = true
		err = m.platform(j, "starting the new VM", start)
		j.srcOffWaiting = false
	}
	if gated {
		if herr := m.hookTaken(j, gate, gateRes); herr != nil {
			m.hookHold(j, herr)
			return errHookHeld
		}
	}
	if err != nil {
		return err
	}
	if mode != "" && (!said || !saidOK || mode == "agent" && signs.there != "" && !signs.apart) {
		m.startUnsure(j, said, saidOK, signs)
	} else if mode == "agent" {
		_, state, _, _ := j.offWords()
		then := ""
		if j.srcOffHeld && j.after() == "shutdown" {
			// With the pause kept, the agent names the moment its cards
			// go down; the shutdown follows.
			state, then = "off the network", " (it shuts down after that)"
		}
		in := "at once"
		if j.srcOffIn > 0 {
			in = "in " + j.srcOffIn.Round(time.Second).String()
		}
		if j.srcOffAt.Before(t0) {
			// Told earlier, in its application group's order (appgroupcut.go).
			j.logStep(trace.Info, "power.source-off", trace.PhOK, fmt.Sprintf("the hcimig on the source had said, %s before this start, that the source is %s %s%s; the new VM was started when that time had passed", t0.Sub(j.srcOffAt).Round(time.Second), state, in, then), nil)
		} else {
			j.logStep(trace.Info, "power.source-off", trace.PhOK, fmt.Sprintf("the hcimig on the source said, %s after it was told, that the source is %s %s%s; the new VM was started when that time had passed", j.srcOffAt.Sub(t0).Round(time.Second), state, in, then), nil)
		}
	}
	if mode == "reader" && said && saidOK {
		_, state, _, _ := j.offWords()
		if j.srcOffAt.Before(t0) {
			j.logStep(trace.Info, "power.source-off", trace.PhOK, fmt.Sprintf("the source is %s (its platform said so %s before this start, when its application group told it); the new VM was started", state, t0.Sub(j.srcOffAt).Round(time.Second)), nil)
		} else {
			j.logStep(trace.Info, "power.source-off", trace.PhOK, fmt.Sprintf("the source is %s (its platform said so after %s); the new VM was started then", state, j.srcOffAt.Sub(t0).Round(time.Second)), nil)
		}
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	m.cutoverDone(j, drv, true)
	if !j.srcOffAt.Equal(word) {
		// A word that came while the platform started the new VM is one after
		// the start.
		ok, in := j.srcOffOK, j.srcOffIn
		j.srcOffAt = time.Time{}
		m.sourceSaid(j, ok, in)
	}
	return nil
}

// cutoverNIC: the model for the network cards of the job's new VM, from
// the job's setting and its last pass, and why (dest.CutoverNICModel).
func (j *Job) cutoverNIC() (model, why string) {
	var p Pass
	if n := len(j.Passes); n > 0 {
		p = j.Passes[n-1]
	}
	return dest.CutoverNICModel(j.Params["nic_model"], p.VirtioNet, p.OwnNIC)
}

// ownNIC: the card the adaptation's record names for a system that has a
// driver for neither the VirtIO card nor the e1000 (finalize.sh,
// win_own_card). Only the model it can name is taken.
func ownNIC(log string) string {
	if strings.Contains(log, "RESULT nic_model=rtl8139") {
		return "rtl8139"
	}
	return ""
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
		m.logEvent(j, "WARNING: "+j.VM.NICNote, trace.Event{Level: trace.Warn, Step: "boot.nic-model", Msg: j.VM.NICNote, F: trace.F{"nic_model": j.NICAfter, "asked": asked}})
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
	case "own-driver":
		return "network cards: " + model + " (the migrated system has a driver of its own for this card, and none for the VirtIO card or the e1000)"
	}
	return "network cards: " + model + " (the migrated system was not found to carry the VirtIO network driver; e1000 is one every system knows)"
}

// onVirtio: the new VM's disks are on VirtIO after p, a final copy of j: the system in it has
// the driver, nobody chose IDE for this machine, and the platform took the disks so.
func (j *Job) onVirtio(p *Pass) bool {
	return p.Virtio && j.Params["virtio"] != "off" && (j.VM == nil || !j.VM.IDEKept)
}

// cutoverDone records a finished cutover on a destination hcimig operates.
// m.mu held.
func (m *Manager) cutoverDone(j *Job, drv dest.Driver, started bool) {
	bus, a := "IDE disk", "an"
	if n := len(j.Passes); n > 0 && j.onVirtio(&j.Passes[n-1]) {
		bus, a = "VirtIO disk", "a"
	}
	j.State, j.Detail = "done", "the new VM boots from its own disk ("+bus+")"
	for _, note := range []string{j.VM.DiskNote, j.VM.CopyNote} {
		if note != "" {
			j.Detail += "; " + note
		}
	}
	if j.IDEHidden > 0 {
		j.Detail += ideHiddenNote(j)
	}
	j.logf("CUTOVER complete: VM %q now boots from disk 1 as %s %s (started: %v)", j.VM.Name, a, bus, started)
	j.HookHold, j.StartRefused = nil, ""
	if j.VMCardsOff != nil && started {
		j.VMCardsOff.Runs = true
	}
	if started {
		m.addrOnWordLine(j)
	}
	m.servicesKeep(j)
	m.agentGoesNow(j)
	m.copiedSecretEnds(m.Nodes[j.SourceNode])
	m.hookAfterCutover(j, started)
	m.networkNote(j) // before the tools note: that one is rewritten as answers come
	m.oldToolsNote(j, started)
	m.toolsExpect(j, drv)
	m.checkBegin(j, drv, started) // the check after the cutover (aftercheckrun.go)
	m.sourceKeepsNothing(j)
}

// sourceKeepsNothing: the migration is over and there is no next copy, so what
// its reader kept for one on the source's platform is given back, whoever
// operates the destination (the lab, 2026-12-26: it stayed there after a
// cutover onto a VM that a person had made). m.mu held.
func (m *Manager) sourceKeepsNothing(j *Job) {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil || src.VMRef == "" {
		return
	}
	c := m.Conns[src.Conn]
	if c == nil {
		return
	}
	switch src.Machine.Platform {
	case "hyperv":
		// The host agent keeps up to two reference points on the source VM
		// (the lab, 2026-12-06: two stayed on the VM after a cutover). One
		// that does not know the word ignores it; they then go when the VM is
		// no longer read or hcimig is removed from the host.
		if _, n := m.collectorOf(c); n != nil && n.online() {
			m.enqueue(n, Command{Cmd: "release", Connection: c.Name, VM: src.VMRef, Job: j.ID})
			j.logStep(trace.Info, "source.refpoint-remove", trace.PhOK, "the Hyper-V host is told to remove the change tracking reference points this migration kept on the source VM (at most two): there is no next copy", trace.F{"vm": src.VMRef})
		}
	case "nutanix":
		m.nutanixRelease(c, src.VMRef) // its reader keeps a snapshot
	}
}

// cutoverBegins records, when a cutover starts, what the record of that
// cutover is compared with later: the source's addresses card by card and
// its machine identity; what an earlier cutover left is cleared, but for a
// source that is still off by it (cutagain.go). m.mu held.
func (m *Manager) cutoverBegins(j *Job) {
	switch a, d := j.SrcBackAsk, j.SrcDown; {
	case a != nil && a.Unheard != nil: // told to shut down for that one, and not heard to be off
		j.SrcOffOrder = a.Unheard
	case a != nil: // told to come back, and not heard to have
		j.stillOurs(a.Net, a.Cards)
	case d != nil && !d.Unsure:
		j.stillOurs(d.Net, nil)
	default:
		if net, off := m.cutLeftOff(j); off {
			j.stillOurs(net, nil)
		}
	}
	j.OffBeforeFinal, j.AgentLater, j.AddrSrcSeen, j.StartedAnyway, j.SrcOffFinal = "", false, false, "", ""
	j.NetApart, j.SrcWaitSince, j.SrcUnsure, j.SvcUnsure, j.offWatch, j.srcToldAt = "", nil, nil, nil, nil, time.Time{}
	if o := j.Old; o != nil && o.StartsWith != "" && j.SrcOffFirst {
		j.Old = &OldMachine{StartsWith: o.StartsWith} // it is off since the try before
	} else {
		j.Old = nil
	}
	j.SrcWasOff, j.SrcOnForFinal, j.CutAfter, j.CutSrc = false, false, "", ""
	j.SrcOffSaid, j.SrcStarted, j.srcLooked, j.srcLookUnsure = nil, nil, nil, ""
	j.SrcBackAsk, j.SrcDown = nil, nil // the source goes off again for this one
	j.FromCopy = nil
	if !j.SrcOffFirst {
		j.SrcCut = nil // else it is off since then
	}
	j.SrcNetShut, j.SrcNetKeep, j.SrcNetStays = nil, false, false
	j.VMAddrs, j.ToolsReport = nil, nil // what the new VM reported after an earlier cutover, before "Go back"
	j.AnswerBetween, j.between = nil, nil
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil {
		return
	}
	j.SrcAddrsCut = nil
	if src.Machine.BootImage {
		return // it reports what the hcimig image holds, nothing of its own
	}
	have := false
	for _, n := range jobMachine(j, src.Machine).NICs {
		var as []string
		for _, a := range n.Addrs {
			as = append(as, a)
			have = true
		}
		j.SrcAddrsCut = append(j.SrcAddrsCut, as)
	}
	if !have {
		j.SrcAddrsCut = nil
	}
	if id := src.Machine.MachineID; id != "" {
		j.SrcMachineID = id
	}
}

// cutIPs: the source's own addresses when the cutover started (without the
// prefix), else what it has now; none when it was started from the hcimig
// image (onImage), and none that moves between it and another machine
// (standin.go). m.mu held.
func (m *Manager) cutIPs(j *Job) []string { return notShared(j, m.allIPs(j)) }

// allIPs: with those that move. m.mu held.
func (m *Manager) allIPs(j *Job) []string {
	if m.onImage(j) {
		return nil
	}
	if len(j.SrcAddrsCut) == 0 {
		return nodeIPs(m.Nodes[j.SourceNode])
	}
	var out []string
	for _, as := range j.SrcAddrsCut {
		for _, a := range as {
			if i := strings.IndexByte(a, '/'); i > 0 {
				a = a[:i]
			}
			out = append(out, a)
		}
	}
	return out
}

// heldStartTime records the time of a cutover whose new VM was held (a
// hook, a source not confirmed off) and started later: the record had
// "cutover took —" and cutover_seconds 0 (lab, 2026-12-10). held: how long
// it waited for a person; it is kept apart (Pass.Held) and not counted in
// the cutover's time. why: what it waited for (read before the start clears the
// hold; "": its source was not confirmed off). Whether the machine was out of service meanwhile is
// the report's "time without the machine" (the source off to the start),
// which does count it. m.mu held.
func (m *Manager) heldStartTime(j *Job, held time.Duration, why string) {
	if j.State != "done" || len(j.Passes) == 0 {
		return
	}
	p := &j.Passes[len(j.Passes)-1]
	if !p.Final || !p.OK || p.Start.IsZero() {
		return
	}
	p.Held += held.Seconds()
	total := time.Since(p.Start) - time.Duration(p.Held*float64(time.Second))
	if total < 0 {
		total = 0
	}
	p.Cutover = total.Seconds()
	if _, state, _, _ := j.offWords(); why == "" {
		why = "the source was not confirmed " + state
	}
	j.logStep(trace.Info, "cutover.time", trace.PhOK, fmt.Sprintf("cutover took %s, not counted: %s in which the new VM waited for a person (%s)",
		total.Round(time.Second), held.Round(time.Second), why), trace.F{"total_s": int64(total.Seconds()), "held_s": int64(held.Seconds())})
	bitlockerLine(j)
}

// agentGoesNow removes hcimig from a source that is kept, now that the
// cutover is over (Job.AgentLater, set by sourceOff). m.mu held.
func (m *Manager) agentGoesNow(j *Job) {
	if !j.AgentLater {
		return
	}
	j.AgentLater = false
	if src := m.Nodes[j.SourceNode]; src != nil && !j.KeepAgent && src.AgentFiles != nil {
		m.startUninstall(src, j, "", false)
	}
}

// bootCanStart refuses the order to switch the new VM to its own disk and
// start it unless the cutover got that far: the new VM was held back because
// the source was not confirmed off, or the cutover stopped after a final
// copy that copied everything. The API took the order in any state (a new
// VM switched and started from a half-copied disk, with the job then
// "done"). A new VM whose adaptation failed after a whole final copy can be
// started: "Start a VM whose adaptation failed" (docs/changes.md 6.1).
// heldGivenUp: a cutover that waited for a person is given up. Its holds
// end, and its final copy is marked as given up: the source works on, so
// the new VM is never started from that copy ("boot" refuses, the console
// offers "cut over again"). The lab, release 144: given up alone or with
// its group while it waited at the address check, the machine kept a final
// copy without the mark, and "Start the new VM" was still offered and
// taken. m.mu held.
func heldGivenUp(j *Job) {
	j.SourceHold, j.HookHold, j.StartRefused = nil, nil, ""
	if n := len(j.Passes); n > 0 && j.Passes[n-1].Final && j.Passes[n-1].OK {
		j.Passes[n-1].GivenUp = true
	}
}

// startByHand starts the new VM of a cutover that stopped at that step: the
// job action "boot", and "try again" in the cutover of an application group
// (groupRetry). Everything that must hold before a new VM is started on a
// person's order is asked here, so that both ask the same: not after a
// person went back, not from a copy that was given up, the source looked
// at again, and the customer's hook. m.mu held; released for the platform.
func (m *Manager) startByHand(j *Job, arg string) error {
	if err := j.strayWrote(); err != nil {
		return err
	}
	if m.goneCameBack(j, j.VM != nil && j.VM.OwnDisk) {
		return errors.New(j.Detail)
	}
	// Only for the go-back that this state is: a machine that a person
	// went back from on an earlier day keeps that record (the lab,
	// release 145: its given-up cutover of today was refused with the
	// go-back's sentence).
	if n := len(j.Passes); n > 0 && j.Passes[n-1].GivenUp && j.SourceHold == nil && j.Back != nil && j.FailedStep == stepGoBack {
		return errors.New("the new VM is not started from this copy: somebody went back to the source, and it has worked on since. Start the new VM from the boot image again, then cut over again")
	}
	if n := len(j.Passes); n > 0 && j.Passes[n-1].GivenUp && j.SourceHold == nil {
		// Its group's cutover was given up after this machine's final
		// copy: the source ran on since, so this copy is not started.
		again := "Cut over again (the machine alone, or its group)"
		if j.GivenUpSwitched {
			again = restartFirst
		}
		return errors.New("the new VM is not started from this copy: its cutover was given up, and the source has worked on since. " + again)
	}
	if j.SourceHold != nil && j.SourceHold.Later {
		return errors.New(laterText(j))
	}
	if h := j.SourceHold; h != nil && h.Why == "address" {
		// The cutover waits before the switch, because an address of
		// the source answered on the new VM's network (addrcheck.go).
		return m.addrHoldAction(j, arg)
	}
	if h := j.SourceHold; h != nil && h.Why == "adapt" {
		return m.adaptHoldAction(j, arg)
	}
	if arg == "cards-off" && cutoverHeld(j) && heldForSource(j) {
		return m.startCardsOff(j)
	}
	if arg == "look" || arg == "cards-off" || arg == "address-clear" {
		return errors.New("this cutover does not wait for an IP address of the source")
	}
	if err := bootCanStart(j); err != nil {
		return err
	}
	if arg == "without-hook" && j.SourceHold != nil {
		// Pressed on a page from before the source said that it stays on.
		return errors.New("this cutover does not wait for its hook any more: " + j.Detail)
	}
	m.servicesFresh(j)
	atSwitch := stoppedAtSwitch(j) // (its cutover goes on, and asks for that itself)
	if directoryStopped(j) && !atSwitch && m.svcHolds(j) && !m.runsAlready(j) && m.svcHolds(j) {
		if h := j.SourceHold; h == nil || h.Why != holdServices {
			m.servicesWait(j)
		}
		return errors.New("the new VM was not started: the source has not confirmed that the services stopped on it for the final copy stay stopped" + directoryWaits)
	}
	step, why := "source.services", m.servicesRanAgain(j)
	if why != "" && directoryRan(j) {
		j.logStep(trace.Warn, step, trace.PhFail, why, nil)
		m.save()
		return errors.New(why)
	}
	if why == "" && atSwitch && j.FromCopy == nil {
		step = "boot.switch-to-disk"
		if why = m.wentOnSince(j); why != "" {
			why = "the new VM was not started: the source was left running after the final copy, and " + why + ". What was written there since is not on the new VM. Cut over again: a new final copy brings it over"
		}
	}
	if why != "" && j.CutSrc == "" && !heldForSource(j) && !j.srcSvcTold {
		// The source went on while it waited: started from that copy all the
		// same only on a person's second word.
		j.srcSvcTold = true
		j.logStep(trace.Warn, step, trace.PhFail, why, nil)
		m.save()
		return errors.New(why + ". To start the new VM from this copy anyway, start it once more")
	}
	if j.SrcSvcAgain != "" && arg != "source-confirmed" {
		j.srcSvcTold = true // their word holds at the start itself too (servicesLast)
	}
	if atSwitch {
		return m.goOnFromCopy(j)
	}
	if cutoverHeld(j) {
		released := m.now()
		if ok, err := m.releaseAfterRun(j, arg != "source-confirmed"); !ok {
			m.save()
			return err
		}
		if j.HookHold != nil && j.SourceHold == nil && j.SrcStarted == nil && j.srcLooked != nil && !j.srcLooked.At.Before(released) {
			// Held by its hook after the source was taken as off: the
			// release says what the look found, as the release of an
			// address hold does (the lab, release 145: no line, and the
			// report went by the line written before the hold). Of a source
			// that ran meanwhile releaseAfterRun has said more.
			m.srcLookedAtRelease(j)
		}
		if j.SourceHold != nil && (j.SrcOffFirst || j.SrcNetOffFirst || j.SrcWasOff) && j.State == "failed" {
			// Held before the source was taken as off (srclook.go,
			// srcLookBeforeStart): it is now, with what is known.
			m.sourceOff(j, m.Nodes[j.SourceNode])
		}
	}
	if h := j.SourceHold; h != nil {
		// Held because the source was not confirmed off (SourceHold).
		_, state, _, _ := j.offWords()
		does := "started the new VM"
		if n := j.VMCardsOff; n != nil && n.Runs {
			does = "had the new VM's network cards connected"
		}
		switch {
		case h.Why == holdServices:
			if j.SrcSvcStay != svcStaySaid {
				j.logStep(trace.Warn, "source.services", trace.PhOK, "a person "+does+" although the source had not confirmed that the services stopped on it for the final copy stay stopped ("+strings.Join(h.Services, ", ")+")", trace.F{"services": h.Services})
			}
		case arg == "source-confirmed":
			j.logf("the cutover goes on: the source is %s", state)
		case h.Why == "ran": // releaseAfterRun said what the person's word was about
		case h.TooLate != nil:
			j.logStep(trace.Warn, "power.source-off", trace.PhOK, "a person "+does+" from the final copy, although the source worked on for "+durWords(h.TooLate.Seconds, nil)+" after it: what was written to the source in that time is not on the new VM", nil)
		default:
			j.logStep(trace.Warn, "power.source-off", trace.PhOK, "a person "+does+" although hcimig could not confirm that the source is "+state, nil)
			on := h.Why == "failed" || h.Why == "answers"
			if h.Watched {
				on = h.Answers != nil && h.QuietSince == nil
			}
			j.SrcUnsure = &SrcUnsure{At: time.Now().UTC(), Text: "a person " + does + " while the source was not confirmed " + state, On: on, Person: true}
			j.srcOffLate = true
		}
	}
	// The customer's gate before the new VM is started (hooks.go):
	// asked here too, unless a person starts a VM that the hook held
	// on their own word.
	if m.hcimigStarts(j) {
		if arg == "without-hook" && j.HookHold != nil {
			j.logStep(trace.Warn, "hook."+hookStart, trace.PhSkip, "a person started the new VM although the cutover hook before the start had not agreed", nil)
		} else if err := m.hookGate(j, hookStart); err != nil {
			// The word on the source was given (above): what holds
			// the new VM from here on is the hook alone.
			j.SourceHold = nil
			m.hookHold(j, err)
			m.hookHeldState(j)
			m.save()
			return errors.New(err.Error() + ". The new VM was not started")
		}
	}
	heldSince := time.Time{}
	if h := j.SourceHold; h != nil {
		heldSince = h.At
	} else if h := j.HookHold; h != nil {
		heldSince = h.At
	}
	// Read before the start: the cutover's end clears the hook's hold
	// (cutoverDone), and the time line then blamed the source (the lab,
	// release 144: "the source was not confirmed off" for a hook).
	why = ""
	switch h := j.SourceHold; {
	case j.HookHold != nil:
		why = "the cutover hook before the start did not agree"
	case h != nil && h.Why == holdServices:
		why = "the source had not confirmed that its services stay stopped"
	}
	if h := j.SourceHold; h != nil && (h.Untaken || h.Lost) {
		// The order to go off, which never reached the source, is given
		// again: it finds it when it comes back.
		if src := m.Nodes[j.SourceNode]; src != nil {
			h.Untaken, h.Lost = false, false
			m.sourceOff(j, src)
			j.srcOffLate = true
		}
	}
	start := m.bootDestination
	if j.VMCardsOff != nil && j.HookHold == nil || j.VMCardsOff != nil && j.VMCardsOff.Runs {
		start = m.connectNew // switched and perhaps started already, with its cards disconnected
	}
	word := j.srcOffAt
	err := start(j)
	if !j.srcOffAt.Equal(word) && !j.srcOffOK {
		m.srcStillOn(j) // it said so while the platform was asked
	}
	if err == nil && !heldSince.IsZero() {
		m.heldStartTime(j, time.Since(heldSince), why)
	}
	if err == nil && (j.SourceHold != nil || j.HookHold != nil) {
		j.SourceHold, j.HookHold = nil, nil
		m.save()
	}
	return err
}

func bootCanStart(j *Job) error {
	if startUnknown(j) {
		return errors.New(startUnknownText)
	}
	if j.State == "done" {
		return errors.New("the cutover is over: the new VM already starts from its own disk")
	}
	if j.State != "failed" {
		return errors.New("the new VM can only be started here when its cutover stopped right before the start; this machine is " + stateWords(j.State) + ". Cut over instead")
	}
	if j.SourceHold != nil {
		return nil
	}
	if len(j.Passes) == 0 {
		return errors.New("nothing was copied yet: the new VM has no system to start from. Run a copy, then cut over")
	}
	if lp := j.Passes[len(j.Passes)-1]; !lp.Final || !lp.OK {
		return errors.New("the last copy was not a finished final copy: the new VM's disks may be behind the source or half written. Cut over again")
	}
	return nil
}

// stateWords: a job's state in a sentence.
func stateWords(st string) string {
	switch st {
	case "":
		return "not started"
	case "synced":
		return "copied and waiting for its cutover"
	case "syncing":
		return "copying"
	case "cutover":
		return "in its cutover"
	case "new":
		return "not set up yet: it has no new VM"
	case "provisioned":
		return "waiting for its new VM to report in"
	case "ready":
		return "ready for its first copy"
	case "failed":
		return "stopped with an error"
	case "done":
		return "cut over already"
	}
	return st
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
	if j.State == "syncing" {
		// The lab, release 144: "job is syncing: a pass can start when…"
		// did not say what the person can do.
		return errors.New("a copy of this machine is running: a cutover can be ordered when it has ended (or stop the copy first); nothing was changed")
	}
	return fmt.Errorf("no cutover can start now: this machine is %s", stateWords(j.State))
}

// startCutover starts the cutover of a job: copies first while there is much
// to bring over (the source keeps running during them, rounds.go), then the
// final pass. m.mu held.
func (m *Manager) startCutover(j *Job) error {
	m.takeAttached(j, m.Nodes[j.SourceNode], false)
	if m.takeStandIns(j, m.Nodes[j.SourceNode]) && m.pairs != nil {
		*m.pairs = pairIdx{} // made before it said so
	}
	m.rolesFromSource(j, m.Nodes[j.SourceNode], false)
	if why := m.cutoverHold(j); why != "" {
		return errors.New(why)
	}
	j.PairJobs, j.SameNode = m.pairJobs(j), nil
	now := time.Now()
	if why, left := m.disksWait(j); why != "" {
		// Without a copy that ended well the final copy brings everything
		// over: the disks are read through meanwhile.
		if _, copied := lastCopyEnd(j); copied {
			return m.cutoverAfterDisks(j, now, why, left)
		}
	}
	if why, step := m.waitsBefore(j); why != "" && j.CutoverPlan == nil { // (a planned one waits in cutoverPlanTick)
		j.aheadSoon = true // whoever orders it has perhaps just seen to it
		return m.cutoverWaitsBefore(j, now, why, step)
	}
	if err := m.scpCheckBeforeCutover(j, true); err != nil {
		return fmt.Errorf("SCP would not take the new VM: %v", err)
	}
	j.cutoverNow = true
	defer func() { j.cutoverNow = false }()
	err := m.startCutoverPass(j, now)
	if err == nil {
		m.ordersFirst(j)
	}
	var g errCollectorGate
	if errors.As(err, &g) && j.CutoverPlan == nil {
		// The collector (or the Hyper-V host service) is away for its
		// update: the cutover starts by itself as soon as it is back
		// (cutoverPlanTick).
		j.waitsToCutOver(now, waitWords(string(g)))
		back := "the collector is back"
		if strings.HasPrefix(string(g), "the Hyper-V host service") {
			back = "the host service is back"
		}
		j.logStep(trace.Warn, "cutover.wait-collector", trace.PhStart, "the cutover waits: "+string(g)+"; it starts by itself as soon as "+back, nil)
		m.save()
		return nil
	}
	if waits, werr := m.sourceGated(j, now, err); waits {
		return werr
	}
	return err
}

func (m *Manager) startCutoverPass(j *Job, now time.Time) (err error) {
	asItWas := j.asItWas()
	_, off := m.cutLeftOff(j)
	off = off || j.SrcOffFirst || j.SrcNetOffFirst
	defer func() {
		if err != nil {
			asItWas() // refused: nothing was changed
		}
	}()
	j.cutoverAsked(now)
	m.cutoverBegins(j)
	m.answerBeforeStart(j) // the look the check after the cutover compares with (aftercheckrun.go)
	n := m.nextRound(j, now, time.Time{}, now)
	if off && n.what == "catch-up" {
		// An earlier try, or the cutover before this one, took the source off
		// and nothing serves: a copy first would only make that longer.
		n = roundNext{}
	}
	if m.groupHolding(j) != nil && (n.what == "catch-up" && !n.tried || off) {
		// Its application group has had these copies while every source
		// served (groupCopiesBefore). Now the application is down: only a
		// copy that has to compare everything, after a try that failed,
		// still comes first, and only from a source that is not off yet.
		n = roundNext{}
	}
	if n.what == "compare" {
		// The record is not proven: compare everything first, while the
		// source keeps serving (trust.go).
		j.AuditNext = true
		if err := m.startPass(j, false); err != nil {
			j.AuditNext = false
			return err
		}
		j.copyComesFirst(now, n.takes)
		j.logStep(trace.Info, "cutover.compare-first", trace.PhStart, fmt.Sprintf(m.notTrustedWhy(j)+": hcimig compares the whole disk first (about %s), %s. "+
			"The final copy follows by itself and relies on the record only for the minutes since", roundMin(n.takes), m.srcMeanwhile(j)), trace.F{"expected_s": int64(n.takes.Seconds())})
		return nil
	}
	if j.trackingDead() {
		j.logStep(trace.Warn, "cutover.compare-first", trace.PhSkip, "the final copy compares the whole disks: "+trackingDeadWords(j), trace.F{"expected_s": int64(compareTime(j).Seconds())})
	}
	if t := m.recordTrust(j); t.Mode == RecordTrusted && !j.NoMemo && !j.trackingDead() {
		// Said in the record too, not only in the forecast (the lab,
		// 2026-12-05): why no compare of the whole disks comes first.
		how := "it is proven on real systems"
		if t.From != "default" {
			how = "as chosen"
		}
		j.logStep(trace.Info, "cutover.compare-first", trace.PhSkip, "no compare of the whole disks before this cutover: this source's record of what changed is trusted ("+how+")", trace.F{"record": t.Mech, "proven": t.Proven})
	}
	if n.what == "catch-up" {
		if err := m.startPass(j, false); err != nil {
			return err
		}
		j.copyComesFirst(now, n.takes)
		by := ""
		if until, _ := m.finalUntil(j); !until.IsZero() {
			by = " when it is over by " + clockAt(until) + "; later than that a person decides"
		}
		if n.first {
			j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, "no copy of this machine has ended well yet: the first one is made now, and "+m.srcMeanwhile(j)+". The final copy follows by itself"+by, trace.F{"first": true})
			return nil
		}
		if n.disks {
			j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, "no copy has "+strings.Join(j.DisksToCome, ", ")+" yet: it is copied first, and "+m.srcMeanwhile(j)+". The final copy follows by itself"+by, trace.F{"disks": j.DisksToCome})
			return nil
		}
		f := trace.F{"last_copy_age_s": int64(n.since.Seconds()), "left_s": int64(n.left.Seconds())}
		if n.tried && n.since <= catchUpAfter {
			f["after_attempt"] = true
			j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, "a cutover was tried before and did not happen: what it wrote to the new VM's disks is compared again, with what the source wrote since the last good copy. "+
				"That copy is made first, while the source keeps running; the final copy follows by itself and has only the last moments to bring over", f)
			return nil
		}
		j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, fmt.Sprintf("the last copy began %s ago: what the source wrote since then%s is copied first%s, while the source keeps running. "+
			"The final copy follows by itself, %s, and has only the last moments to bring over", n.since.Round(time.Second), leftWords(n.left), n.from(), m.finalHeld(j)), f)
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
	for _, j := range m.plansDue(now) {
		at := j.CutoverPlan
		if j.State == "done" || j.State == "cutover" || j.ThenCutover {
			j.CutoverPlan, j.PlanWait = nil, ""
			continue
		}
		why := ""
		switch {
		case j.Paused:
			why = planPaused
		case j.State == "syncing":
			why = "a copy is still running"
		case j.State != "synced":
			why = "the machine is not copied and ready (it is " + stateWords(j.State) + ")"
			m.trySooner(j)
		default:
			if src := m.Nodes[j.SourceNode]; m.srcPutBack(j) {
				why = putBackSaid(src)
			} else if src == nil || !src.online() {
				why = "the source is not reporting in"
			}
		}
		if why == "" {
			why, _ = m.disksWait(j) // newdisks.go
		}
		if why == "" {
			why = m.planWaitsForPair(j, *at)
		}
		if why == "" {
			why, _ = m.waitsBefore(j)
		}
		if why == "" && !m.platAnswered(j) {
			continue // its platform is being asked (platanswer.go)
		}
		if why == "" && m.planTooLate(j, *at, now) {
			why = "it could not be started in time"
			if m.hookApplies(j, hookBefore) {
				why += " (the cutover hook is asked before each cutover, and its answer came too late or was still to come)"
			}
			if j.PlanWait != "" {
				why += ". It waited until then: " + j.PlanWait
			}
		}
		words, short := j.planWords(), "the planned cutover"
		ordered := j.orderedNow()
		if ordered {
			short = words
		}
		if why == "" && !j.hookOKFor.Equal(*at) && m.hookApplies(j, hookBefore) {
			// The customer's gate first (hooks.go), outside this round:
			// when it agrees the cutover starts, when not it is dropped
			// with the reason.
			if !j.hookAsking {
				j.hookAsking = true
				go m.plannedAfterHook(j.ID, *at)
			}
			continue
		}
		if why == "" {
			// A machine of its wave needs a look after its cutover: the
			// planned cutovers that are left wait (goback.go).
			why = m.waveHeld(j)
		}
		if why == "" {
			// A machine found to be a domain controller after its cutover
			// was planned: the plan waits for a person's choice, with the
			// reason, and is not tried every tick (roles.go). So it does where
			// the final copy would end in what could not be read.
			if why = m.toDecide(j); m.readOnceMore(j, *at) {
				why = "one more copy tries the parts of the source again that could not be read"
			}
		}
		if why == "" && m.heldLong(j, now) {
			continue
		}
		if why == "" {
			if j.planUntil(*at).After(at.Add(cutoverPlanGrace)) {
				j.CutoverPlan = &now // it waited for its new VM or for another machine: its time begins now
			}
			if !j.planSaid.Equal(*at) { // not again at every tick while it is refused
				j.planSaid = *at
				j.logStep(trace.Info, "cutover.plan", trace.PhStart, words+" starts now", trace.F{"at": *at})
			}
			if !ordered { // who ordered it is noted already
				j.plannedBy() // for the hand-off record
			}
			if err := m.startCutover(j); err != nil {
				why, j.CutoverPlan = err.Error(), at // its hook is not asked again for that time
			} else {
				j.CutoverPlan, j.PlanWait = nil, ""
				m.save()
				continue
			}
		}
		until := j.planUntil(*at)
		if now.After(until) || m.waveWindowOver(j, now) {
			if m.waveWindowOver(j, now) {
				why += "; the cutover window of wave " + j.Wave + " is over"
			}
			j.CutoverPlan, j.PlanWait = nil, ""
			j.PlanMissed = &PlanMiss{At: *at, Why: why, When: now.UTC()}
			j.logStep(trace.Warn, "cutover.plan", trace.PhFail, fmt.Sprintf("%s was not started within %s: %s. Nothing was changed. Plan it again, or cut over now",
				words, durWords(until.Sub(*at).Seconds(), nil), why), trace.F{"at": *at, "why": why})
			m.save()
			continue
		}
		if why != j.PlanWait {
			if !sameWait(why, j.PlanWait) {
				j.logStep(trace.Warn, "cutover.plan", trace.PhSkip, fmt.Sprintf("%s waits: %s. It starts by itself as soon as that is over, until %s",
					short, why, until.Format("15:04 MST")), trace.F{"at": *at, "why": why})
			}
			j.PlanWait = why
		}
	}
}

// planTooLate: the hour of grace of a planned cutover has passed, or the
// window of its wave that the time was in is over. m.mu held.
func (m *Manager) planTooLate(j *Job, at, now time.Time) bool {
	if now.After(j.planUntil(at)) {
		return true
	}
	w := m.Waves[j.Wave]
	return w != nil && w.WindowEnd != nil && !at.After(*w.WindowEnd) && now.After(*w.WindowEnd)
}

// displaysFound: the display adapters the adapted system is known to do
// well with: of a Linux, those its kernels have a driver for (the line
// "RESULT display=std,cirrus (...)"); of Windows 8 and Server 2012 and
// later, Standard VGA, on which their own basic display driver offers more
// than on Cirrus (Server 2025 on HCI 6.12: 1920x1080 against 1280x1024).
// Windows before that keeps Cirrus: XP has a driver for it and none for
// Standard VGA (640x480 and a driver prompt).
func displaysFound(log string) string {
	if a := adaptOf(&Pass{Finalize: log}); a.System == "windows" {
		if build, _ := strconv.Atoi(a.OSVersion); build >= 9200 { // the adaptation names the build
			return dest.DisplayStd
		}
		return ""
	}
	i := strings.LastIndex(log, "RESULT display=")
	if i < 0 {
		return ""
	}
	s := log[i+len("RESULT display="):]
	if k := strings.IndexAny(s, " \n\r"); k >= 0 {
		s = s[:k]
	}
	return s
}

// cutoverDisplay: the display adapter of j's new VM after the cutover, and
// whether a person chose it.
func (j *Job) cutoverDisplay(found string) (string, bool) {
	d, why := dest.CutoverDisplay(j.Params["display"], j.Spec != nil && strings.EqualFold(j.Spec.Firmware, "uefi"), found)
	return d, why == "job" || why == "uefi"
}

// CutoverTarget is how long a cutover may take, whatever the size of the
// disks: from the click to the new VM being started.
const CutoverTarget = 5 * time.Minute

// bootDestination switches the new VM from the boot image to its own disk and
// starts it, when the job says so. The order to start it is on disk before it
// is given (orderStart). A new VM that was switched before and runs by now was
// started by an order whose answer was lost, or by a person on the platform:
// it is not switched, which would power its system off. m.mu held; released
// during the platform calls.
func (m *Manager) bootDestination(j *Job) error {
	st := m.starterFor(j)
	if st == nil || !j.StartDest || j.VM == nil {
		return m.switchDestination(j, j.StartDest, true)
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	runs, err := m.newVMRuns(j, drv)
	if err != nil {
		return fmt.Errorf("the platform did not say whether the new VM runs already: %w", err)
	}
	if runs {
		j.logStep(trace.Info, "power.dest-on", trace.PhOK, "the platform says that the new VM runs already, from its own disk: it is not started again", trace.F{"vmid": j.VM.ID})
	} else {
		if err := m.switchDestination(j, false, false); err != nil {
			return err
		}
		err := m.platform(j, "starting the new VM", func() error {
			if err := m.orderStart(j); err != nil {
				return err
			}
			return st.Start(j.VM)
		})
		j.StartOrdered = nil
		if err != nil {
			return err
		}
	}
	m.cutoverDone(j, drv, true)
	return nil
}

// switchDestination switches the new VM to its own disk, starts it when
// start is set, and records the cutover as finished when finish is set
// (a cutover that starts the VM as a separate last step finishes there).
// m.mu held; released during the platform call.
func (m *Manager) switchDestination(j *Job, start, finish bool) error {
	if err := j.strayWrote(); err != nil {
		return err
	}
	lt := m.jt(j)
	drv, err := m.driverFor(j)
	if err != nil {
		lt.Failed("boot.switch-to-disk", "cannot use the destination", err, nil)
		return err
	}
	m.traceDriver(drv, j)
	if drv.Manual() {
		nm, _ := j.cutoverNIC()
		j.State, j.Detail = "done", dest.AfterCutover(j.Spec, len(j.Passes) > 0 && j.Passes[len(j.Passes)-1].Virtio, nm, j.startAfter)
		m.networkNote(j)
		lt.Skipped("boot.switch-to-disk", "manual destination: "+j.Detail, nil)
		j.logf("CUTOVER complete. %s", j.Detail)
		m.agentGoesNow(j)
		m.copiedSecretEnds(m.Nodes[j.SourceNode])
		m.hookAfterCutover(j, false)
		m.checkBegin(j, drv, false) // the check after the cutover: here only what the new system itself reports
		m.sourceKeepsNothing(j)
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
		m.logEvent(j, "WARNING: "+msg, trace.Event{Level: trace.Warn, Step: "boot.ide-disks", Msg: msg, F: trace.F{"disks": len(j.Spec.DiskMB), "seen_on_ide": lim, "hidden": j.IDEHidden}})
	}
	if j.VM == nil {
		// Asked for a machine whose new VM was never made (or was removed).
		err := errors.New("this machine has no new VM yet: create it and copy first")
		lt.Failed("boot.switch-to-disk", "there is no new VM to switch", err, nil)
		return err
	}
	sp := lt.Step("boot.switch-to-disk", trace.F{"vmid": j.VM.ID, "start": start, "virtio": virtio})
	bo := dest.BootOptions{Start: start, Virtio: virtio, OS: j.Spec.OS}
	if rcv := m.Nodes[j.Receiver]; rcv != nil && rcv.online() && time.Since(rcv.LastSeen) < 30*time.Second {
		bo.Runs = true
	}
	if lim := m.ideDisks(j); virtio && lim > 0 && len(j.Spec.DiskMB) > lim {
		bo.MustVirtio = true
	}
	if j.cardsOff {
		// A person's choice after the source's address answered on this
		// VM's network (addrcheck.go): no card of it is on a network when
		// it starts.
		bo.Disconnect = true
		sp.Set("cards", "disconnected")
	}
	// The network cards: VirtIO when the adaptation found the driver, else
	// e1000, or the RTL8139 where the system knows only that one; the job's nic_model wins. Separate from the disk:
	// virtio=off keeps the disk on IDE and says nothing about the cards.
	nicWhy := ""
	bo.NICModel, nicWhy = j.cutoverNIC()
	found := ""
	if n := len(j.Passes); n > 0 {
		found = j.Passes[n-1].Displays
	}
	bo.Display, bo.DisplaySet = j.cutoverDisplay(found)
	if m.evenCores(j); dest.OtherCores(j.VM, j.Spec) {
		// The VM copied with more cores than its system gets: the system's
		// own number from here on.
		bo.CPUs = j.Spec.CPUs
	}
	// The guest type: what the adaptation found in the guest (Windows Server
	// 2022 Standard) over the platform's label (VMware called that VM
	// "Windows Server 2016", seen 2026-12-04); the label only when the
	// adaptation found none.
	if len(j.Passes) > 0 {
		// The machine is named by it from now on (report, CSV, lists).
		m.osFromAdapt(j, m.Nodes[j.SourceNode], adaptOf(&j.Passes[len(j.Passes)-1]))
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
	bo.UUID, bo.DiskSerials = m.uuidAtSwitch(j), m.serialsAtSwitch(j)
	if sd, ok := drv.(*scpdest.Driver); ok {
		sd.AtSwitch(m.placeAtSwitch(j))
	}
	vm, said := ownCopy(j.VM)
	err = sp.End(m.platform(j, "switching the new VM to its own disk", func() error { return drv.BootDisk(vm, bo) }))
	said()
	m.ordersDone(j, err)
	if err != nil {
		return err
	}
	j.VM.OwnDisk = true
	m.uuidSaid(j, "boot.switch-to-disk")
	j.serialsSaid(bo.DiskSerials)
	if j.cardsOff && j.VMCardsOff == nil {
		j.VMCardsOff = &VMCardsOff{At: time.Now().UTC()} // every card (connectNew)
	}
	if j.VM.DiskHint != "" {
		// Not a fault: a plain line of the record, with the machine.
		j.addLog("new VM: " + j.VM.DiskHint)
	}
	m.recordNICModel(j, bo.NICModel, nicWhy)
	if j.VM.CopyNote != "" {
		m.logEvent(j, "WARNING: "+j.VM.CopyNote, trace.Event{Level: trace.Warn, Step: "boot.copy-card", Msg: j.VM.CopyNote, F: trace.F{"mac": j.VM.CopyMAC}})
	}
	if j.VM.DiskNote != "" {
		// What the platform really did with the disk type (read back by
		// the driver): the record and the machine's line go by that, not
		// by what was asked.
		j.addLog("WARNING: " + j.VM.DiskNote)
		if lim := m.ideDisks(j); j.VM.IDEKept && lim > 0 && len(j.Spec.DiskMB) > lim {
			j.IDEHidden = len(j.Spec.DiskMB) - lim
			msg := ideHiddenText(len(j.Spec.DiskMB), lim)
			m.logEvent(j, "WARNING: "+msg, trace.Event{Level: trace.Warn, Step: "boot.ide-disks", Msg: msg, F: trace.F{"disks": len(j.Spec.DiskMB), "seen_on_ide": lim, "hidden": j.IDEHidden}})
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
	vm := j.VM
	if test && j.Test != nil {
		vm = j.Test.VM
	}
	copyMAC(vm, o)
	left := j.CardsLeft
	if src != nil && src.Machine != nil {
		left = cardsLeft(j, src.Machine)
	}
	if b, err := json.Marshal(left); err == nil && len(left) > 0 {
		o[transfer.OptCardsLeft] = string(b)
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
	if src != nil && src.Machine != nil && len(src.Machine.NotMounted) > 0 {
		o["not_mounted"] = strings.Join(src.Machine.NotMounted, "\n")
	}
	if v := j.Params["firmware"]; v != "" {
		// The adaptation's own lines said "bios" beside a job that said
		// uefi (the lab, release 94): it reads the source's record.
		o["firmware"] = v
	}
	if m.Options.NoGuestTools || j.Params["guest_tools"] == "off" {
		o["guest_tools"] = "0"
	}
	if m.Options.NoRemoveOldTools || j.Params["remove_old_tools"] == "off" {
		// The old platform's guest tools stay in the copied system
		// (finalize.sh, block oldtools): found and said, not removed.
		o["remove_old_tools"] = "0"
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
	// The disks of the new VM are VirtIO disks after the adaptation, when it finds the driver:
	// then the ramdisks of a Linux need no other (finalize.sh ramdisk_needs). Not said of a
	// machine that a person runs: its disks may be moved.
	if drv, err := m.driverFor(j); err == nil && !drv.Manual() && !m.endsOnIDE(j) {
		o["disk_after"] = "virtio"
	}
	if test {
		// Why, for the adaptation's own line: not "switched off in
		// Settings" (said so for a test VM on the lab, 2026-12-06).
		o["restore_ip"], o["restore_ip_why"] = "0", "test"
		return
	}
	if v := m.addrOption(j, rcv); v != "" {
		o["card_addrs"] = v
	}
	m.toolsReportOptions(j, o)
	if m.addrMode(j) != "off" {
		// The boot image looks, after the adaptation, whether the source's
		// addresses answer on the new VM's network (addrcheck.go).
		o["addr_probe"] = "1"
	}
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
	defer func() { m.idx = nil }()
	defer m.keepPairs()()
	m.nodeTransitions()
	m.restTick()
	m.readerRestTick()
	m.reapParked()
	m.checkRemovals()
	m.toolsTick()
	m.oldToolsTick()
	m.nsTick()
	m.checkTick()
	m.verdictTick()
	m.noToolsTick()
	m.keptToolsTick(time.Now())
	m.scpWarmTick()
	m.archiveTick(time.Now())
	m.hciSourceTick()
	m.recheckTick()
	m.licenceTick()
	m.ordersTick(time.Now())
	m.cutoverPlanTick()
	m.appGroupTick()
	m.toldTick(m.now())
	m.longPlansTick(m.now())
	m.compareTick()
	m.autoStartTick()
	m.cutoverFirstTick()
	m.hoursTick()
	m.speedTick()
	m.apartTick()
	m.paceTick()
	m.queueTick()
	m.diskTick()
	m.collectorPendingTick()
	m.collectorWaitTick()
	m.readerWaitTick()
	m.sourceWaitTick()
	m.passWatchTick()
	m.startLookTick()
	m.startBackTick()
	m.imageAgainTick()
	m.roomTick(time.Now())
	m.clocksTick(time.Now())
	m.srcBackOnTick()
	m.srcWatchTick()
	m.goneTick()
	m.oldTick()
	m.oldOrderTick()
	m.srcLeftTick()
	m.keptTick()
	m.offWatchTick()
	m.srcPauseTick()
	m.srcServicesTick()
	m.reimageTick()
	m.copyNetTick()
	m.refusedTick()
	m.elsewhereTick()
	m.ownTick()
	m.seenTick()
	m.sitesTick()
	m.lostVMTick()
	m.testTick()
	m.sameNodeTick()
	m.credentialTick() // the new VMs' key renews by itself (credentials.go)
	for _, j := range m.Jobs {
		// A pass whose source stopped reporting (agent killed, machine
		// powered off, network gone) must not stay "running" forever.
		if j.busy != "" {
			continue // a platform call for this job is running (Manager.platform)
		}
		if j.GroupWait != nil {
			continue // its copy is over: its new VM waits for its application group
		}
		if j.fromCopyCut() {
			if j.fromCopyRuns() {
				m.fromCopyLook(j)
			}
			continue // nothing is read from its source
		}
		if j.State == "syncing" || j.State == "cutover" {
			if j.Stopping != nil {
				continue // stop.go closes it, confirmed or not
			}
			if src := m.Nodes[j.SourceNode]; src == nil || time.Since(src.LastSeen) > m.silentAfter && !m.stillArriving(j) {
				m.jt(j).Event(trace.Warn, "schedule", fmt.Sprintf("the source has not reported in for %s during a copy: the copy counts as failed", m.silentAfter), nil)
				lost := j.PassNo
				m.passDone(j, nil, m.silentText(j))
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
		if j.PausedCopy && !j.Paused {
			m.copyGoesOn(j)
			continue
		}
		if copyStands(j) {
			continue // started by what it waits for
		}
		follows := shadowDue(j)
		if j.IntervalMin <= 0 && !follows || j.NextSync.IsZero() || time.Now().Before(j.NextSync) || j.Paused || m.srcPutBack(j) {
			continue
		}
		if m.groupKeepsCopies(j) {
			continue // its application group is cutting over and orders its copies
		}
		if cutoverHeld(j) || startUnknown(j) {
			continue // a person decides about its cutover: a copy would end that wait (heldOver)
		}
		if _, in := m.noCopies(j, m.now()); in {
			continue // it begins at their end (nextSyncOf)
		}
		if m.copyTooLate(j, m.now()) != nil {
			continue // its cutover comes first
		}
		if j.State == "synced" || j.State == "ready" || j.State == "failed" {
			if m.partnerCopied(j) {
				j.NextSync = time.Now().Add(time.Minute) // after that one
				continue
			}
			if err := m.startPass(j, false); err != nil {
				j.NextSync = time.Now().Add(2 * time.Minute)
				if why := strings.TrimSuffix(err.Error(), "."); !sameWait(why, j.schedSaid) { // once, not every 2 minutes of a night in which it is off
					j.schedSaid = why
					m.jt(j).Event(trace.Warn, "schedule", "the scheduled copy could not start: "+why+". It is tried again every 2 minutes until it can", nil)
				}
				continue
			}
			j.schedSaid = ""
			if j.IntervalMin <= 0 {
				j.NextSync = time.Time{} // once: with no schedule a person sees to one that fails
			}
			switch {
			case j.State != "syncing": // one that waits says for what itself
			case follows:
				m.jt(j).Event(trace.Info, "schedule", "the last copy read everything while Windows ran, which is not a state that a VM can be started from: one from shadow copies follows now", nil)
			default:
				m.jt(j).Event(trace.Info, "schedule", fmt.Sprintf("the scheduled copy started (every %d min)", j.IntervalMin), nil)
			}
		}
	}
}

// nextSyncOf: when the job's next copy is planned, nil when none is. One that is
// due at a time without copies begins at its end, or when a planned cutover needs it. One that
// would still run at the time of that cutover does not begin. m.mu held.
func (m *Manager) nextSyncOf(j *Job) *time.Time {
	if j.NextSync.IsZero() {
		return nil
	}
	t := j.NextSync
	due := t
	if now := m.now(); due.Before(now) {
		due = now
	}
	if n, in := m.noCopies(j, due); in {
		if t = n.ends(); t.IsZero() {
			return nil
		}
	} else if m.copyTooLate(j, due) != nil {
		return nil
	}
	return &t
}

// View is the state shown to the operator, encoded: no secrets.
func (m *Manager) View() json.RawMessage { return m.view(stateOpts{}) }

// view: slim leaves out of each job what grows without bound (its log,
// its passes, the memo of the last pass): GET /api/state?slim=1.
// stateOpts: what GET /api/state leaves out (docs/api-reference.md, "GET /api/state").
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
		Secret     string `json:"secret,omitempty"`
		NextSecret string `json:"next_secret,omitempty"`
		Online     bool   `json:"online"`
		// UninstallCommand removes hcimig from that machine by hand.
		UninstallCommand string `json:"uninstall_command,omitempty"`
		// SeeTo: as a job's (aheadView), of a source that has none yet.
		SeeTo string `json:"see_to,omitempty"`
		// BoundToID: the licence service whose licence is bound to its hardware id.
		BoundToID string `json:"bound_to_id,omitempty"`
		Off       bool   `json:"off,omitempty"` // nodeRow.Off
		// Far: of a source at another site (farsource.go).
		Far *FarSource `json:"far,omitempty"`
	}
	type jobView struct {
		*Job
		Token      string    `json:"token,omitempty"`
		ToolsKey   *struct{} `json:"tools_key,omitempty"` // never shown
		NoStartKey *struct{} `json:"no_start_key,omitempty"`
		Hourly     *struct{} `json:"hourly,omitempty"`      // long; cutover-time says what it comes to
		FailedStep string    `json:"failed_step,omitempty"` // only while failed
		// Adapting: the cutover's guest adaptation runs; it cannot be stopped.
		Adapting bool `json:"adapting,omitempty"`
		// Forecast: what a cutover started now would read, and for how long.
		Forecast *CutoverForecast `json:"cutover_forecast,omitempty"`
		// LeftS: the seconds the running copy still takes (timeleft.go).
		LeftS int64 `json:"left_s,omitempty"`
		// Slim: the number of passes and the last one, instead of all.
		PassCount *int  `json:"pass_count,omitempty"`
		LastPass  *Pass `json:"last_pass,omitempty"`
		*passSummary
		// PauseHold: whether the source's writes are kept paused until it
		// is off the network, and who decided (pausehold.go).
		PauseHold *PauseHoldView `json:"pause_hold"`
		// NetShut: what the setting net_shut comes to (netshut.go).
		NetShut bool `json:"net_shut"`
		// NextSync: left out when there is none (not the zero time).
		NextSync *time.Time `json:"next_sync,omitempty"`
		// QueueUntil: its copy waits until then for a time in which it may run
		// (copyhours.go).
		QueueUntil *time.Time `json:"queue_until,omitempty"`
		// Times: also where limit_mbps or copy_priority says it. SpeedNow: how fast
		// its copies may go now, where anybody has said it (timeshare.go).
		Times    *Times    `json:"times,omitempty"`
		SpeedNow *SpeedNow `json:"speed_now,omitempty"`
		// CutoverWaits, WaitsFor, CutoverOrdered: as orderView says them.
		CutoverWaits   string     `json:"cutover_waits,omitempty"`
		WaitsFor       *PairWait  `json:"cutover_waits_for,omitempty"`
		CutoverOrdered *time.Time `json:"cutover_ordered,omitempty"`
		// GroupPlan: when its application group is to cut over, and it with it.
		GroupPlan *time.Time `json:"group_plan,omitempty"`
		// LastCopy: what the new VM could be started from without its source.
		LastCopy *LastCopy `json:"last_copy,omitempty"`
		// OldNow: the old machine of one that is cut over (oldback.go).
		OldNow *OldNow `json:"old_now,omitempty"`
		aheadView
		// SourceOff: whether its source is switched off, as far as is known (srcOffSaid).
		SourceOff *bool `json:"source_off,omitempty"`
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
	var far farSites
	if !o.noJobs {
		far = m.farSites()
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
		nodes = append(nodes, nodeView{Node: n, Online: n.online(), UninstallCommand: ManualCommand(n.AgentFiles), SeeTo: m.seeToOf(n), BoundToID: boundToID(n), Off: m.offNow(n), Far: far.of(n)})
	}
	sort.Slice(nodes, func(a, b int) bool { return nodes[a].Name < nodes[b].Name })
	jobs := []jobView{}
	for _, j := range m.Jobs {
		if o.noJobs || o.ids != nil && !o.ids[j.ID] {
			continue
		}
		ordered := m.orderViewOf(j)
		jv := jobView{Job: j, GroupPlan: m.groupPlanOf(j), LastCopy: m.lastCopyOf(j), OldNow: m.oldNow(j), SourceOff: m.srcOffSaid(j), CutoverWaits: ordered.CutoverWaits, WaitsFor: ordered.WaitsFor, CutoverOrdered: ordered.CutoverOrdered, NextSync: m.nextSyncOf(j), QueueUntil: m.queueUntil(j), Times: j.times(), SpeedNow: m.speedNow(j), Adapting: m.adapting(j), Forecast: m.forecastFor(j), LeftS: m.leftFor(j, m.now()), PauseHold: pauseHoldViewOf(j, m.Nodes[j.SourceNode]), NetShut: netShutWanted(j), aheadView: m.aheadViewOf(j)}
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
			c.Log, c.Passes, c.Memo, c.EmptyAs = nil, nil, nil, nil
			c.RolesSaid, c.AttachedSaid, c.ApartSaid, c.CallsSaid = nil, nil, false, "" // the manager's own notes of the lines it wrote
			if c.Origin != nil && c.Origin.Notes != "" {
				// The VM's notes (up to 2,000 characters) are on the
				// job's own answer, not in a list of many.
				c.Origin = c.Origin.lean()
			}
			c.Plan = nil // what an imported list said: on the machine's own page (GET /api/jobs/<id>), not in every row
			if c.Check != nil && len(c.Check.Rows) > 0 {
				// The rows of the check after the cutover: on the
				// machine's own answer, not in a list of many.
				k := *c.Check
				k.Rows = nil
				c.Check = &k
			}
			c.AnswerBefore, c.AnswerBetween, c.Marks = nil, nil, nil
			c.ServesUDP, c.Users, c.Calls, c.NewLook, c.NewClock, c.NewServices, c.NewDrives, c.WebLook, c.NoStart, c.Desk, c.Activation, c.KernelsLeft = nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil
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
		leanConns(conns)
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
// (docs/api-reference.md "GET /api/state?slim=1").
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
		if p.FromCopy {
			continue // no copy
		}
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
		if n.wasOn = on; on {
			n.backAt = m.now()
		}
		if n.Rest != nil {
			continue // ended by the manager, which said so
		}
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

// readByRecord: the disk was read by the source's record of writes (only
// what it reported as written, and check blocks). A small disk whose check
// blocks are all of its blocks has nothing left "not read" and was not
// read without a record: the lab (2026-12-11) saw a 64 MiB disk said "0 B
// written ... reading only that" by the reader and "had no record and was
// compared in full" in the pass's line. A disk whose record was proven
// wrong (Audited) was compared in full.
func readByRecord(d transfer.DiskStats) bool {
	return d.NotRead > 0 || (!d.Audited && (d.Written > 0 || d.Sampled > 0))
}

// readForWritten: what p read of the source because it had been written.
func (p *Pass) readForWritten() int64 {
	if p.WrittenRead > 0 {
		return p.WrittenRead
	}
	return p.Written // a pass from before that figure: whole blocks
}

// writtenWords: what the source's record named as written since the last
// pass (its areas) and what was read for it (whole blocks, or the places of
// them): two figures of one thing, said as such (the lab, release 144:
// the reader said "45.4 MiB written" and the pass "340.0 MiB were
// written"). Named 0: a reader that does not say it.
func writtenWords(p *Pass) string {
	named, read := p.Named, p.readForWritten()
	if named > 0 && named != read {
		return fmt.Sprintf("the source's record named %s written since the last copy (%s read for it)", transfer.Human(named), transfer.Human(read))
	}
	return fmt.Sprintf("%s were written on the source since the last copy", transfer.Human(read))
}

// passLine is the one-line result of a pass that ended well.
func passLine(p *Pass) string {
	if p.Unchanged {
		return fmt.Sprintf("copy done in %.0fs: the source has not changed since the last copy, so it was checked, not read again (%s, nothing to send)", p.Seconds, transfer.Human(p.Compared))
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
		return fmt.Sprintf("copy done in %.0fs: %s; %s, %s changed (%s on the wire). The other %s were not read again",
			p.Seconds, writtenWords(p), read, transfer.Human(p.Changed), transfer.Human(p.Wire), transfer.Human(p.NotRead))
	}
	return fmt.Sprintf("copy done in %.0fs: %s compared, %s changed (%s on the wire)", p.Seconds, transfer.Human(p.Compared), transfer.Human(p.Changed), transfer.Human(p.Wire))
}
