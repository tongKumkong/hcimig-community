package hyperv

// Resilient change tracking (RCT): what keeps the cutover of a Hyper-V VM
// short whatever the size of its disks.
//
// Hyper-V (configuration version 8.0 and later, Windows Server 2016 and
// later) records, for every virtual disk, which areas are written. A
// "reference point" names a moment of that record. The flow, the one backup
// products use:
//
//  1. Open takes a recovery checkpoint (WMI Msvm_VirtualSystemSnapshotService
//     CreateSnapshot, type 32768) instead of a standard one, for a running
//     VM and for one that is off: the disk files are frozen while they are
//     read, writes go to the new .avhdx.
//  2. The sender asks what was written since the previous pass:
//     Msvm_ImageManagementService.GetVirtualDiskChanges on the frozen file,
//     with the previous pass's RCT id as LimitId. Only that is read.
//  3. Close converts the recovery checkpoint into a reference point
//     (ConvertToReferencePoint: the .avhdx is merged back as with a removal,
//     and the reference point keeps one RCT id per disk) and destroys the
//     reference points of this job older than the one before it.
//
// The token of a pass (transfer.ChangeTracker) names the VM, the recovery
// checkpoint and the disk slot. Which reference point that checkpoint became
// is written in this host's ledger (Config.LedgerDir, one small file per VM
// and job, never on the VM's storage): a reader that restarted still finds
// it. Any doubt means "compare everything", said in the log: no ledger entry,
// a disk whose size changed or whose file is another one, a reference point
// Hyper-V no longer has, an answer that does not cover the disk, any error.
//
// The entry is on record as soon as the point is made, before the merge is
// waited for: which of its change tracking ids belongs to which disk can
// only be asked when the files are at rest, and a merge can outlast every
// wait (a large differencing file, another product's checkpoint on top, a
// reader that ends). The ids then stay on record as they came, and the next
// copy matches them (Session.matchIDs). An id that no disk took is not the
// end either: the changes since an OLDER good copy contain the changes
// since the last one, so the next copy asks from the newest older point
// that has an id for the disk (rctLedger.baseFor). Never from a newer one,
// and not when the VM may have been set back to a checkpoint in between
// (rctEntry.holdsSince).
//
// Two reference points of good copies are kept per job (this pass's and the
// one before, so that a pass that failed does not cost the next one a full
// comparison), and one more only while neither of the two has an id for
// every disk. A copy that was paused, stopped or broken off part way (the
// connection to the new VM was lost, the free-space watch ended it),
// after it had compared whole blocks, keeps its checkpoint as one more
// reference point, marked unfinished in the ledger: the next copy of the
// same reader goes on from it (Disk.AskChangedSince, transfer's go-on)
// instead of comparing from the first block. Such a point is never a good
// copy's: it is no base for reading only what was written, it never
// pushes out a good one, a newer one replaces it and the next good copy
// destroys it. A copy that was refused, or whose VM could not be read, keeps
// nothing. Every point is destroyed
// when the job's reader is detached (job deleted, or taken over by another
// host), at the job's cutover and when hcimig is removed from the host;
// the host check lists those it still keeps. Before a copy goes by a
// reference point, Hyper-V is asked whether it still has it (a person may
// have destroyed it; Hyper-V was seen answering for its ids all the same).
//
// A reference point keeps the name of the checkpoint it was made from,
// hcimig-<job>-<UTC time>: one with that name that no record holds is left
// over from an earlier copy or job. The host check lists such points, and
// they are destroyed with their job (cutover, detach), when hcimig is
// removed from the host and when an operator asks (ctl check
// --remove-left-over). A reference point without that name is never
// destroyed: other backup products keep theirs on the same VMs.
//
// What the unfinished kind takes on trust from Hyper-V, as the good kind
// does: that the reference point converted from a checkpoint names the
// moment the checkpoint was taken (what the pass read), not the moment of
// the conversion; that its change tracking ids are asked about like any
// other; and that converting disturbs the VM no more than removing the
// checkpoint does (the same merge). The first is what the good kind has
// been proven on (the compare of the whole disk found nothing missed); for
// a copy that stopped part way it has not been run on a real host.
//
// The WMI classes, methods, argument names and the shape of their answers
// below come from Microsoft's documentation of the Hyper-V WMI provider
// (root\virtualization\v2); the tests run against a fake that answers in
// that shape. Run for real on Windows Server 2022 only
// (platform.TestedVersions).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// rctKeep is how many reference points a job keeps: this pass's and the
// previous one.
const rctKeep = 2

// rctMinVersion is the first VM configuration version with resilient change
// tracking (Windows Server 2016).
const rctMinVersion = 8

// rctVersion reads a configuration version ("9.0", "5.0"); 0 when unknown.
func rctVersion(v string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return 0
	}
	return f
}

// rctTracking says whether a VM's cutover can be short, and why.
func rctTracking(v *psVMInfo) *inventory.Tracking {
	t := &inventory.Tracking{How: "Hyper-V resilient change tracking"}
	ver := rctVersion(v.Version)
	switch {
	case strings.TrimSpace(v.Version) == "":
		t.Why = "Hyper-V did not report this VM's configuration version: every copy compares the whole disk"
	case ver < rctMinVersion:
		t.Why = fmt.Sprintf("this VM's configuration version is %s: every copy compares the whole disk; upgrade the configuration version (8.0 or later, Windows Server 2016 or later) to get short cutovers", v.Version)
	case strings.EqualFold(v.CheckpointType, "Disabled"):
		t.Why = "checkpoints are turned off for this VM, perhaps on purpose: it is copied only while it is shut down, and every copy compares the whole disk. With checkpoints on it is copied while it runs, and its cutover is short"
	default:
		t.Short = true
		t.Why = fmt.Sprintf("configuration version %s: Hyper-V records what is written between copies, the final copy reads only that", v.Version)
	}
	return t
}

// rctUsable: the reader uses resilient change tracking for this VM.
func rctUsable(v *psVMInfo) bool { return rctTracking(v).Short }

// ---------------------------------------------------------------------------
// The ledger: which reference point each pass's checkpoint became.

// rctDisk is one disk of a reference point.
type rctDisk struct {
	RCT  string `json:"rct"`            // the RCT id Hyper-V gave this disk
	Size int64  `json:"size"`           // the disk's size at that pass
	Path string `json:"path"`           // the file that was read
	Base string `json:"base,omitempty"` // the file at the bottom of its chain
	// Refused: a later copy asked with this point's ids and the disk knows
	// none of them (matchIDs): it was set back to before this copy.
	Refused bool `json:"refused,omitempty"`
}

// rctEntry is one reference point kept for a job.
//
// Unfinished marks the reference point of a copy that was paused, stopped or
// broken off part way (Session.KeepUnfinished): it is kept only so that the
// next copy of the same reader can go on from what that copy compared
// (Disk.AskChangedSince). It is never a good copy: no copy that reads only
// what was written goes by it (ChangedSince refuses it), it does not count
// in rctKeep, at most one is kept per job, and the next good copy destroys
// it.
type rctEntry struct {
	Checkpoint string             `json:"checkpoint"` // id of the recovery checkpoint it was made from
	RefPoint   string             `json:"ref_point"`  // InstanceID of the reference point
	Made       time.Time          `json:"made"`
	Disks      map[string]rctDisk `json:"disks"` // by slot ("SCSI 0:0")
	// IDs and DriveIDs: the point's change tracking ids and the drives it
	// names for them, in the same order, as the conversion gave them, while
	// they are not matched to the disks yet; both empty once they are.
	IDs      []string `json:"ids,omitempty"`
	DriveIDs []string `json:"drive_ids,omitempty"`
	// Covers: the checkpoints of later good copies that left no point of
	// their own (their conversion failed): what was written since this
	// point contains what was written since them.
	Covers []string `json:"covers,omitempty"`
	// Others: the checkpoints the VM had when this copy took its own (nil:
	// not known, a record of an earlier release). See holdsSince.
	Others     []string         `json:"others"`
	Unfinished bool             `json:"unfinished,omitempty"`
	How        string           `json:"how,omitempty"`   // unfinished: "paused", "stopped" or "broken off"
	Reach      map[string]int64 `json:"reach,omitempty"` // unfinished: per slot, the end of the last block it compared
}

// complete: the point has a change tracking id for each of its disks.
func (e rctEntry) complete() bool {
	for _, d := range e.Disks {
		if d.RCT == "" {
			return false
		}
	}
	return len(e.Disks) > 0
}

// has: the point has an id for the disk at slot, or ids that are not
// matched to the disks yet.
func (e rctEntry) has(slot string) bool { return e.Disks[slot].RCT != "" || len(e.IDs) > 0 }

// holdsSince: what was written since this point holds all that the disk at
// slot differs in from a later good copy (its rctDisk, and the checkpoints the
// VM had then).
//
// That is so only while the VM's history has no branch. A person who takes a
// checkpoint between the two copies and goes back to it after the later one
// (an update that went wrong) undoes what was written in between: the new VM
// holds it, and Hyper-V's answer from the older point has no word of it. From
// the later copy's own point Hyper-V refuses to answer then; so an older one is
// asked only when the VM had no checkpoint at the later copy that is newer
// than this point.
func (e rctEntry) holdsSince(slot string, d rctDisk, others []string) bool {
	mine, ok := e.Disks[slot]
	if !ok || others == nil || d.Refused || mine.Size != d.Size || !sameChain(mine, d) {
		return false
	}
	had := map[string]bool{}
	for _, id := range e.Others {
		had[strings.ToLower(id)] = true
	}
	for _, id := range others {
		if !had[strings.ToLower(id)] {
			return false
		}
	}
	return true
}

// sameChain: two copies read the same disk, by the files (Disk.sameFile, for
// two that are both on record).
func sameChain(a, b rctDisk) bool {
	for _, p := range []string{a.Path, a.Base} {
		if p != "" && (strings.EqualFold(p, b.Path) || strings.EqualFold(p, b.Base)) {
			return true
		}
	}
	return false
}

// rctLedger is the record of one VM and one job.
type rctLedger struct {
	VM      string     `json:"vm"`
	VMName  string     `json:"vm_name,omitempty"`
	Job     string     `json:"job"`
	Entries []rctEntry `json:"entries"`
}

// baseFor finds the good copy whose reference point answers, for the disk at
// slot, for the copy that checkpoint cp belongs to: its own (own), or the
// newest older one that use accepts. Entries are in the order their copies
// were made, and an older point's answer contains a newer one's (holdsSince);
// a newer point is never used: it would leave out what was written between the
// two. found: cp is on record at all.
func (l *rctLedger) baseFor(cp, slot string, use func(rctEntry) bool) (e *rctEntry, own, found bool) {
	if l == nil {
		return nil, false, false
	}
	at := -1
	for i := range l.Entries {
		x := &l.Entries[i]
		if strings.EqualFold(x.Checkpoint, cp) {
			at, own = i, true
		} else if !x.Unfinished {
			for _, c := range x.Covers {
				if strings.EqualFold(c, cp) {
					at, own = i, false
				}
			}
		}
	}
	if at < 0 {
		return nil, false, false
	}
	if own && l.Entries[at].Unfinished {
		return &l.Entries[at], true, true // the caller says why not
	}
	last := &l.Entries[at]
	for i := at; i >= 0; i-- {
		if x := &l.Entries[i]; !x.Unfinished && use(*x) && (i == at || x.holdsSince(slot, last.Disks[slot], last.Others)) {
			return x, own && i == at, true
		}
	}
	return nil, false, true
}

// trim splits the entries of good copies (oldest first) into those that
// stay and those that go: the newest rctKeep stay, and while none of these
// has an id for every disk, the newest older one that has.
func trim(good []rctEntry) (stay, gone []rctEntry) {
	if len(good) <= rctKeep {
		return good, nil
	}
	cut := len(good) - rctKeep
	spare := cut
	for i := len(good) - 1; i >= 0; i-- {
		if good[i].complete() {
			spare = i
			break
		}
	}
	for i, e := range good {
		if i >= cut || i == spare {
			stay = append(stay, e)
		} else {
			gone = append(gone, e)
		}
	}
	return stay, gone
}

// ledgers keeps the ledgers in memory when no directory is set (tests,
// rehearsals) and serializes access within this process.
type ledgers struct {
	mu     sync.Mutex
	mem    map[string]*rctLedger
	drop   map[string]bool
	making map[string]string          // markMaking without a directory
	asked  map[string]askedCheckpoint // asked.go without a directory
}

func ledgerName(vm, job string) string {
	return strings.ToLower(vm) + "__" + strings.TrimSuffix(strings.TrimPrefix(jobPrefix(job), CheckpointPrefix), "-") + ".json"
}

func (c *Client) ledgerLoad(vm, job string) (*rctLedger, error) {
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	return c.ledgerLoadLocked(ledgerName(vm, job))
}

func (c *Client) ledgerLoadLocked(name string) (*rctLedger, error) {
	if c.cfg.LedgerDir == "" {
		if l := c.led.mem[name]; l != nil {
			cp := *l
			cp.Entries = append([]rctEntry(nil), l.Entries...)
			return &cp, nil
		}
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(c.cfg.LedgerDir, name))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l rctLedger
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("record of reference points %s is damaged: %v", name, err)
	}
	return &l, nil
}

// ledgerSave writes a ledger (nil or empty: removes it).
func (c *Client) ledgerSave(l *rctLedger, name string) error {
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	return c.ledgerSaveLocked(l, name)
}

func (c *Client) ledgerSaveLocked(l *rctLedger, name string) error {
	if c.cfg.LedgerDir == "" {
		if c.led.mem == nil {
			c.led.mem = map[string]*rctLedger{}
		}
		if l == nil || len(l.Entries) == 0 {
			delete(c.led.mem, name)
		} else {
			cp := *l
			cp.Entries = append([]rctEntry(nil), l.Entries...)
			c.led.mem[name] = &cp
		}
		return nil
	}
	p := filepath.Join(c.cfg.LedgerDir, name)
	if l == nil || len(l.Entries) == 0 {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(c.cfg.LedgerDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(l, "", " ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ledgerAll lists every ledger of this host.
func (c *Client) ledgerAll() ([]*rctLedger, []string, error) {
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	var names []string
	if c.cfg.LedgerDir == "" {
		for n := range c.led.mem {
			names = append(names, n)
		}
	} else {
		es, err := os.ReadDir(c.cfg.LedgerDir)
		if err != nil && !os.IsNotExist(err) {
			return nil, nil, err
		}
		for _, e := range es {
			if strings.HasSuffix(e.Name(), ".json") && strings.Contains(e.Name(), "__") {
				names = append(names, e.Name())
			}
		}
	}
	sort.Strings(names)
	var out []*rctLedger
	var kept []string
	for _, n := range names {
		l, err := c.ledgerLoadLocked(n)
		if err != nil || l == nil {
			continue
		}
		out = append(out, l)
		kept = append(kept, n)
	}
	return out, kept, nil
}

// ---------------------------------------------------------------------------
// Scripts. Shape from Microsoft's documentation of the Hyper-V WMI provider,
// not yet seen from a real host.

// wmiPrelude finds the services and defines Wait-HvJob, which waits for an
// asynchronous WMI method (return value 4096) and fails on anything but
// success. A job is over from state 7 (completed) on; 32768 is completed as
// well, with warnings (Microsoft's samples for these classes count it so):
// taken for a failure, it made hcimig ask for a second checkpoint while the
// first one stayed.
//
// The other two are for a checkpoint: Say-Job writes Hyper-V's job at once, so
// that a call given up at its time limit leaves word of what goes on, and
// Get-Made lists the settings objects (checkpoints) a job says it made.
const wmiPrelude = `$ns = 'root\virtualization\v2'
$jobWarn = New-Object Collections.ArrayList
function Wait-HvJob($r, $what){
  if($r.ReturnValue -eq 4096){
    $j = [wmi]$r.Job
    while([int]$j.JobState -ge 2 -and [int]$j.JobState -lt 7){ Start-Sleep -Milliseconds 500; $j = [wmi]$r.Job }
    if([int]$j.JobState -eq 32768){ [void]$jobWarn.Add($what + ' completed with a warning: ' + [string]$j.ErrorDescription) }
    elseif([int]$j.JobState -ne 7){ throw ($what + ' failed: ' + [string]$j.ErrorDescription + ' (' + [string]$j.ErrorCode + ')') }
  } elseif($r.ReturnValue -ne 0){ throw ($what + ' failed with code ' + [string]$r.ReturnValue) }
}
function Say-Job($r){
  try { $p = [string]([wmi]$r.Job).__RELPATH; if($p -and $p -notmatch '[{}]'){ [Console]::Out.WriteLine('hcimig-job ' + $p); [Console]::Out.Flush() } } catch {}
}
function Get-Made($j){
  $j.GetRelated('Msvm_VirtualSystemSettingData','Msvm_AffectedJobElement',$null,$null,$null,$null,$false,$null) | ForEach-Object { [string]$_.InstanceID }
}
`

// scriptRCTCheckpoint takes a recovery checkpoint (the kind backup products
// take, and the only kind that can become a reference point), names it like
// the other checkpoints of this package and reports it in the shape of
// scriptCheckpoint.
//
// It is asked for with the guest's help first (application-consistent). A
// guest without Hyper-V's backup service (a Linux without hyperv-daemons, a
// guest that is still starting) makes Hyper-V refuse that outright (32770,
// seen on Windows Server 2022); the checkpoint is then taken without the
// guest (crash-consistent, which the same call was seen to give), and the
// answer says so with Hyper-V's reason.
//
// With the guest's help, the guest's backup service is asked for a backup
// of the type "copy" (GuestBackupType 2 of the checkpoint settings), the
// type the Windows agent uses: an application's writer then truncates no
// log and moves no differential base. Hyper-V before Windows Server 2016
// has no such setting; there it is not asked and the answer says so
// (guest_backup empty). A host that refuses the checkpoint with the
// setting is asked once more without it (copy_refused keeps its reason),
// before the try without the guest. Seen on a real host only where the guest
// cannot help at all: both are refused then, with the same reason.
//
// ask false: the guest is known not to be able to help (askGuest), and the
// checkpoint is taken without it at once, as after two refusals. Each refusal
// leaves two Error events in Hyper-V's own log (18016 and 18012 in its VMMS Admin
// log; the lab, 2026-12-26).
//
// Which checkpoint the call made: the one its answer names; else the new one
// that Hyper-V's job names as made; else the only new one. Never the newest by
// time: a backup product may have made that one. When it cannot be told, no
// checkpoint is touched and the answer says which are new (unsure).
func scriptRCTCheckpoint(id, name string, ask bool) string {
	level, backup, again := "$sd.ConsistencyLevel = 1\n", "$sd.GuestBackupType = 2; $backup = 'copy'", "$refused + '; asked again without the guest''s help: ' + "
	asks := `$ok = $true
$r = $svc.CreateSnapshot($cs, $sd.GetText(1), 32768)
Say-Job $r
try { Wait-HvJob $r 'CreateSnapshot' } catch { $ok = $false; $refused = [string]$_.Exception.Message }
if(-not $ok -and $backup -eq 'copy'){
  $copyRefused = $refused; $refused = ''
  $sd.GuestBackupType = 0; $backup = ''
  $ok = $true
  $r = $svc.CreateSnapshot($cs, $sd.GetText(1), 32768)
  Say-Job $r
  try { Wait-HvJob $r 'CreateSnapshot' } catch { $ok = $false; $refused = [string]$_.Exception.Message }
}
`
	if !ask {
		level, backup, again, asks = "", "$sd.GuestBackupType = 0", "", "$ok = $false\n"
	}
	return prelude + drivesPS + wmiPrelude + psVM(id) + `$w = @()
$svc = Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemSnapshotService
$vsms = Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemManagementService
$cs = Get-WmiObject -Namespace $ns -Class Msvm_ComputerSystem -Filter "Name='` + id + `'"
$sd = ([wmiclass]('\\.\' + $ns + ':Msvm_VirtualSystemSnapshotSettingData')).CreateInstance()
` + level + `$sd.IgnoreNonSnapshottableDisks = $true
$backup = ''; $copyRefused = ''
if($sd.PSObject.Properties['GuestBackupType']){ ` + backup + ` }
$consistency = 'application'; $refused = ''
function Get-Snaps(){ $cs.GetRelated('Msvm_VirtualSystemSettingData','Msvm_SnapshotOfVirtualSystem',$null,$null,$null,$null,$false,$null) }
$had = @(Get-Snaps | ForEach-Object { [string]$_.InstanceID })
` + asks + `if(-not $ok){
  $sd.ConsistencyLevel = 2
  $consistency = 'crash'; $backup = ''
  $r = $svc.CreateSnapshot($cs, $sd.GetText(1), 32768)
  Say-Job $r
  try { Wait-HvJob $r 'CreateSnapshot' } catch { throw (` + again + `[string]$_.Exception.Message) }
}
$snap = $null
if($r.ResultingSnapshot){ $snap = [wmi]$r.ResultingSnapshot }
if(-not $snap){
  $new = @(Get-Snaps | Where-Object { $had -notcontains [string]$_.InstanceID })
  $ids = @()
  if($r.Job){ try { $ids = @(Get-Made ([wmi]$r.Job)) } catch {} }
  $own = @($new | Where-Object { $ids -contains [string]$_.InstanceID })
  if($own.Count -eq 1){ $snap = $own[0] } elseif($new.Count -eq 1){ $snap = $new[0] }
  else { Out-Json @{ unsure=@($new | ForEach-Object { [string]$_.InstanceID -replace '^Microsoft:','' }) }; exit 0 }
}
$snap.ElementName = '` + name + `'
$m = $vsms.ModifySystemSettings($snap.GetText(1))
try { Wait-HvJob $m 'ModifySystemSettings' } catch { $w += ('the recovery checkpoint could not be named: ' + [string]$_.Exception.Message) }
$found = @(Get-Checkpoints $vm | Where-Object { $_.name -eq '` + name + `' })
Out-Json @{ checkpoint_id=([string]$snap.InstanceID -replace '^Microsoft:',''); checkpoint_type='Recovery'; consistency=$consistency; guest_backup=$backup; copy_refused=$copyRefused; refused=$refused; warnings=@($w + @($jobWarn)); found=$found; drives=@(Get-Drives $vm $true) }
`
}

// scriptRCTConvert turns the recovery checkpoint cpID into a reference
// point and reports its id, its RCT ids and, in the same order, the drives
// it names for them. Which id belongs to which file read is settled
// afterwards (scriptRCTMatch): a one-byte question about the file with the
// id, and only an id the file accepts is used. The question is asked with its
// arguments by name: by position the WMI adapter takes them in its own
// (alphabetical) order and every id seemed to fit every file (seen on
// Windows Server 2022). Only the return value 0 is a fit; an id of another
// disk gives 4096.
//
// Which reference point the conversion made: the one the call names; else
// the one that carries the checkpoint's own id (what Hyper-V was seen to
// do); else the only one that was not there before. Never the newest by
// time: the creation time comes back empty, and a wrong one on record
// leaves the right one on the VM for good.
func scriptRCTConvert(id, cpID string, paths []string) string {
	return prelude + wmiPrelude + `$svc = Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemSnapshotService
$ims = Get-WmiObject -Namespace $ns -Class Msvm_ImageManagementService
$snap = @(Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemSettingData -Filter "VirtualSystemIdentifier='` + id + `'" | Where-Object { [string]$_.InstanceID -eq 'Microsoft:` + cpID + `' -or [string]$_.ConfigurationID -eq '` + cpID + `' })[0]
if(-not $snap){ Out-Json @{ missing=$true }; exit 0 }
$before = @(Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemReferencePoint -Filter "VirtualSystemIdentifier='` + id + `'" | ForEach-Object { [string]$_.InstanceID })
$r = $svc.ConvertToReferencePoint($snap)
Wait-HvJob $r 'ConvertToReferencePoint'
$rp = $null
if($r.ResultingReferencePoint){ $rp = [wmi]$r.ResultingReferencePoint }
if(-not $rp){
  $all = @(Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemReferencePoint -Filter "VirtualSystemIdentifier='` + id + `'")
  $own = @($all | Where-Object { [string]$_.InstanceID -eq 'Microsoft:` + cpID + `' })
  $new = @($all | Where-Object { $before -notcontains [string]$_.InstanceID })
  if($own.Count -eq 1){ $rp = $own[0] } elseif($new.Count -eq 1){ $rp = $new[0] }
  else { Out-Json @{ ref_point=''; unsure=@($new | ForEach-Object { [string]$_.InstanceID }) }; exit 0 }
}
$ids = @($rp.ResilientChangeTrackingIdentifiers)
$dids = @($rp.VirtualDiskIdentifiers)
Out-Json @{ ref_point=[string]$rp.InstanceID; ids=@($ids | ForEach-Object { [string]$_ }); drive_ids=@($dids | ForEach-Object { [string]$_ }) }
`
}

// scriptRCTMatch finds which change tracking id belongs to which disk file:
// an id fits a file when Hyper-V answers a question about one byte of it.
// Asked only AFTER the conversion's merge has ended. The question opens the
// file, and asked in the conversion's own script it came while Hyper-V was
// starting the merge: the ids then matched no file (the next copy compared
// the whole disk), and on the lab (release 94) the merge failed in that
// same second with "the file is being used by another process" and the
// machine stayed on its differencing file (my reading of the two, from the
// times; the merge's failure is Hyper-V's own event 19100).
//
// Which id is asked about: the reference point lists its drives beside its
// ids, in the same order (VirtualDiskIdentifiers, e.g.
// Microsoft:<vm>\<controller>\0\1\L; the drive itself is ...\0\1\D: seen
// on Windows Server 2022). The id of the drive that holds the file is asked
// about first, alone. Only when that list cannot be used, or its id does
// not fit, the other ids are asked about as before. A question with another
// disk's id makes Hyper-V write two Error events into its own log (16000
// "no change tracking data", 15268): with every id asked about every disk,
// each copy of a VM with two disks left four of them there (the lab,
// 2026-12-10). The answer 0 is still the only thing that makes a fit.
//
// now: for a file that is held by a checkpoint, the file the drive writes to
// meanwhile (the drive is found by that one); nil when the files are the
// drives' own.
func scriptRCTMatch(vm string, paths, ids, driveIDs []string, now map[string]string) string {
	at := ""
	for _, p := range paths {
		if n := now[p]; n != "" {
			at += `$at[` + psQuote(strings.ToLower(p)) + `] = ` + psQuote(strings.ToLower(n)) + "\n"
		}
	}
	return prelude + wmiPrelude + psVM(vm) + `$ims = Get-WmiObject -Namespace $ns -Class Msvm_ImageManagementService
$ids = @(` + psStrings(ids) + `)
$dids = @(` + psStrings(driveIDs) + `)
$at = @{}
` + at + `
function Fits($p, $x){ try {
    $in = $ims.GetMethodParameters('GetVirtualDiskChanges')
    $in.Path = $p
    $in.LimitId = [string]$x
    $in.ByteOffset = [uint64]0
    $in.ByteLength = [uint64]1
    $q = $ims.InvokeMethod('GetVirtualDiskChanges', $in, $null)
    return ([int]$q.ReturnValue -eq 0)
  } catch { return $false } }
$place = @{}
try { foreach($d in @(Get-VMHardDiskDrive -VM $vm)){ if($d.Path){ $place[([string]$d.Path).ToLower()] = (([string]$d.Id) -replace '\\[^\\]*$','') } } } catch {}
$disks = @()
foreach($p in @(` + psStrings(paths) + `)){
  $ok = @(); $by = 'asked'; $tried = $null
  $f = ([string]$p).ToLower()
  $k = $(if($at[$f]){ $place[$at[$f]] } else { $place[$f] })
  if($k -and $ids.Count -gt 0 -and $dids.Count -eq $ids.Count){
    $hit = @(0..($ids.Count - 1) | Where-Object { ((([string]$dids[$_]) -replace '\\[^\\]*$','') -ieq $k) })
    if($hit.Count -eq 1){ $tried = [string]$ids[$hit[0]]; if(Fits $p $tried){ $ok = @($tried); $by = 'drive' } }
  }
  if($by -ne 'drive'){ foreach($x in $ids){ if([string]$x -ne $tried -and (Fits $p $x)){ $ok += [string]$x } } }
  $disks += @{ path=$p; rct=$(if($ok.Count -eq 1){ $ok[0] } else { '' }); matched=$ok.Count; by=$by }
}
Out-Json @{ disks=$disks }
`
}

// rctAsk is the question about one disk: what was written to the file path since
// the change tracking id limit, which came with the reference point point.
type rctAsk struct {
	point, path, limit string
	size               int64
}

// rctAtOnce: how many disks one script asks about. PowerShell gets a script in its
// command line, and that has 32,767 characters in Windows.
const rctAtOnce = 8

// scriptRCTChanges asks what was written to each of these files of a VM, over its
// whole size, in as many calls as Hyper-V needs (ProcessedByteLength says how far
// each got). A file whose reference point Hyper-V no longer has is not asked about,
// and one that cannot be answered for does not cost the others their answer. The
// argument list is filled by name, so that both documented forms of the method
// (with and without TargetSnapshotId) are called correctly.
func scriptRCTChanges(vm string, asks []rctAsk) string {
	each := ""
	for _, a := range asks {
		each += "$disks += Get-Written " + psQuote(a.point) + " " + psQuote(a.path) + " " + psQuote(a.limit) + " " + strconv.FormatInt(a.size, 10) + "\n"
	}
	return prelude + wmiPrelude + `$have = @(Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemReferencePoint -Filter "VirtualSystemIdentifier='` + vm + `'" | ForEach-Object { [string]$_.InstanceID })
$ims = Get-WmiObject -Namespace $ns -Class Msvm_ImageManagementService
function Get-Written($point, $path, $limit, [uint64]$size){
  if($have -notcontains $point){ return @{ gone=$true } }
  try {
    $off = [uint64]0; $offs = @(); $lens = @(); $calls = 0
    while($off -lt $size){
      $in = $ims.GetMethodParameters('GetVirtualDiskChanges')
      $in.Path = $path
      $in.LimitId = $limit
      $in.ByteOffset = $off
      $in.ByteLength = $size - $off
      $r = $ims.InvokeMethod('GetVirtualDiskChanges', $in, $null)
      if($r.ReturnValue -ne 0){ throw ('GetVirtualDiskChanges failed with code ' + [string]$r.ReturnValue) }
      $calls++
      $offs += @(foreach($x in $r.ChangedByteOffsets){ [string]$x })
      $lens += @(foreach($x in $r.ChangedByteLengths){ [string]$x })
      $done = [uint64]$r.ProcessedByteLength
      if($done -eq 0){ break }
      $off += $done
    }
    return @{ offsets=$offs; lengths=$lens; processed=[string]$off; calls=$calls }
  } catch { return @{ error=[string]$_.Exception.Message } }
}
$disks = @()
` + each + `Out-Json @{ disks=$disks }
`
}

// scriptRCTDestroy destroys one reference point by its InstanceID (and
// nothing else).
func scriptRCTDestroy(refPoint string) string {
	return prelude + wmiPrelude + `$svc = Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemReferencePointService
$rp = @(Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemReferencePoint | Where-Object { [string]$_.InstanceID -eq ` + psQuote(refPoint) + ` })
if($rp.Count -eq 0){ Out-Json @{ destroyed=$false; missing=$true }; exit 0 }
$r = $svc.DestroyReferencePoint($rp[0])
Wait-HvJob $r 'DestroyReferencePoint'
Out-Json @{ destroyed=$true; missing=$false }
`
}

// scriptRCTList lists the reference points Hyper-V has, of one VM (vm, an
// id) or of every VM (vm ""): the InstanceID, the name it carries and the
// VM's id and name. Nothing is changed. A reference point made from one of
// hcimig's checkpoints carries that checkpoint's name,
// hcimig-<job>-<UTC time> (seen on Windows Server 2022: the lab's host
// listed them with ElementName so); refPointMark reads it.
func scriptRCTList(vm string) string {
	f := ""
	if vm != "" {
		f = ` -Filter "VirtualSystemIdentifier='` + vm + `'"`
	}
	return prelude + wmiPrelude + `$names = @{}
try { foreach($v in @(Get-VM)){ $names[([string]$v.Id).ToUpper()] = [string]$v.Name } } catch {}
$rps = @(Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemReferencePoint` + f + ` | ForEach-Object { @{ id=[string]$_.InstanceID; name=[string]$_.ElementName; vm=[string]$_.VirtualSystemIdentifier; vm_name=[string]$names[([string]$_.VirtualSystemIdentifier).ToUpper()] } })
Out-Json @{ asked=$true; rps=$rps }
`
}

type psRCTList struct {
	Asked flag `json:"asked"`
	RPs   list[struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		VM     string `json:"vm"`
		VMName string `json:"vm_name"`
	}] `json:"rps"`
}

// hvRefPoint is one reference point as Hyper-V lists it.
type hvRefPoint struct{ ID, Name, VM, VMName string }

// listRefPoints asks Hyper-V which reference points it has (vm "": of every
// VM). An answer that does not say it listed them is an error.
func (c *Client) listRefPoints(ctx context.Context, tl *trace.Logger, vm string) ([]hvRefPoint, error) {
	if vm != "" && !IsGUID(vm) {
		return nil, fmt.Errorf("%q is not a VM id", vm)
	}
	var r psRCTList
	ctx, cancel := context.WithTimeout(ctx, c.cfg.CallTimeout)
	defer cancel()
	if err := c.run(ctx, tl, "rct-list", scriptRCTList(vm), &r); err != nil {
		return nil, err
	}
	if !bool(r.Asked) {
		return nil, errors.New("Hyper-V's answer did not list its reference points")
	}
	out := make([]hvRefPoint, 0, len(r.RPs))
	for _, x := range r.RPs {
		out = append(out, hvRefPoint{ID: x.ID, Name: x.Name, VM: x.VM, VMName: x.VMName})
	}
	return out, nil
}

// refPointMarkRE: the name of a checkpoint hcimig takes (jobPrefix plus the
// UTC time, session.go), which the reference point made from it keeps.
var refPointMarkRE = regexp.MustCompile(`^hcimig-([A-Za-z0-9._-]{1,40})-([0-9]{8}T[0-9]{6}Z)$`)

// refPointMark: the job named by a reference point's name when the name is
// hcimig's mark; ok false for every other name (another product's, a
// person's), which hcimig never removes.
func refPointMark(name string) (job string, ok bool) {
	m := refPointMarkRE.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// markOf: how a job is written in the names of its checkpoints.
func markOf(job string) string {
	return strings.TrimSuffix(strings.TrimPrefix(jobPrefix(job), CheckpointPrefix), "-")
}

// written asks Hyper-V what was written to these disks (by slot) since the
// reference point of each. One question for all: every PowerShell takes its time to
// start, and a final copy asks with its source off.
func (s *Session) written(since map[string]rctEntry) (map[string]psRCTWritten, error) {
	var asks []rctAsk
	var slots []string
	for _, d := range s.disks {
		if e, ok := since[d.slot]; ok {
			asks = append(asks, rctAsk{e.RefPoint, d.File(), e.Disks[d.slot].RCT, d.info.Size})
			slots = append(slots, d.slot)
		}
	}
	out := map[string]psRCTWritten{}
	for len(asks) > 0 {
		n := len(asks)
		if n > rctAtOnce {
			n = rctAtOnce
		}
		var r psRCTChanges
		if err := s.c.run(context.Background(), s.tl, "rct-changes", scriptRCTChanges(s.vm, asks[:n]), &r); err != nil {
			return nil, err
		}
		if len(r.Disks) != n {
			return nil, fmt.Errorf("Hyper-V was asked about %d disk(s) and answered for %d", n, len(r.Disks))
		}
		for i, w := range r.Disks {
			w.from = asks[i].point
			out[slots[i]] = w
		}
		asks, slots = asks[n:], slots[n:]
	}
	return out, nil
}

// writtenSince is what Hyper-V says of disk d, whose base for the good copy of
// checkpoint cp is e. The first disk has the others asked about with it, as the
// copy wants to know it of each. Where that question failed, each is asked about
// alone, so that one of them does not have the others compared whole; not where
// it had no answer in its time.
func (s *Session) writtenSince(cp string, d *Disk, e rctEntry) (psRCTWritten, error) {
	s.wroteMu.Lock()
	defer s.wroteMu.Unlock()
	if s.wroteCP != cp {
		since := map[string]rctEntry{d.slot: e}
		s.baseMu.Lock() // ids of an older point may be matched here: a disk in ChangedSince waits for it
		for _, o := range s.disks {
			// One that cannot be asked about says why when its turn comes.
			if b, _, err := s.baseOf(cp, o.slot); err == nil && o.fits(b) == nil {
				since[o.slot] = b
			}
		}
		s.baseMu.Unlock()
		s.wroteCP = cp
		s.wrote, s.wroteErr = s.written(since)
	}
	if w := s.wrote[d.slot]; w.from == e.RefPoint || errors.Is(s.wroteErr, errNoAnswer) {
		return w, s.wroteErr
	}
	one, err := s.written(map[string]rctEntry{d.slot: e})
	return one[d.slot], err
}

// fits: nil when the disk is the one that the copy of entry e read.
func (d *Disk) fits(e rctEntry) error {
	rd := e.Disks[d.slot]
	if rd.Size != d.info.Size {
		return fmt.Errorf("disk %s was %d bytes at the last pass and is %d bytes now", d.slot, rd.Size, d.info.Size)
	}
	if err := d.sameFile(rd); err != nil {
		return fmt.Errorf("%v at the last pass", err)
	}
	return nil
}

// refPointGone: the reason already found in this pass why the reference
// point made from checkpoint cp cannot be used; nil when none was found.
func (s *Session) refPointGone(cp string) error {
	s.rpMu.Lock()
	defer s.rpMu.Unlock()
	return s.rpGone[strings.ToLower(cp)]
}

// refPointLost: Hyper-V no longer has the reference point of entry e, which is a
// doubt: the copy compares the disks whole. Hyper-V was seen answering for a change
// tracking id whose point had been destroyed by hand, so it is not asked then. Said
// once in the record of the pass, and the point is taken off this host's record, so
// that the host check does not go on listing it. kind: "of the last good copy" or
// "of the copy that stopped".
func (s *Session) refPointLost(e rctEntry, kind string) error {
	s.rpMu.Lock()
	defer s.rpMu.Unlock()
	key := strings.ToLower(e.Checkpoint)
	if why := s.rpGone[key]; why != nil {
		return why
	}
	why := fmt.Errorf("reference point %s %s is no longer on this host (removed outside hcimig?): this copy compares the disks whole", e.RefPoint, kind)
	if s.rpGone == nil {
		s.rpGone = map[string]error{}
	}
	s.rpGone[key] = why
	line := why.Error()
	if err := s.c.forgetRefPoint(s.vm, s.job, e.RefPoint); err != nil {
		line += "; it could not be taken off this host's record of reference points (" + err.Error() + ")"
	} else {
		line += "; it is taken off this host's record of reference points"
	}
	s.tl.Event(trace.Warn, "source.refpoint", line, trace.F{"ref_point": e.RefPoint, "gone": true})
	return why
}

// forgetRefPoint takes one reference point off the record of a VM and job
// (Hyper-V no longer has it).
func (c *Client) forgetRefPoint(vm, job, id string) error {
	name := ledgerName(vm, job)
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	l, err := c.ledgerLoadLocked(name)
	if err != nil || l == nil {
		return err
	}
	var kept []rctEntry
	for _, e := range l.Entries {
		if !strings.EqualFold(e.RefPoint, id) {
			kept = append(kept, e)
		}
	}
	l.Entries = kept
	return c.ledgerSaveLocked(l, name)
}

// psQuote: one PowerShell single-quoted literal (typographic quotes too).
func psQuote(s string) string { return proto.PSQuote(s) }

func psStrings(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = psQuote(s)
	}
	return strings.Join(q, ",")
}

type psRCTConvert struct {
	Missing  flag         `json:"missing"`
	RefPoint string       `json:"ref_point"`
	Unsure   list[string] `json:"unsure"`
	IDs      list[string] `json:"ids"`
	// DriveIDs: the reference point's drives, in the order of IDs.
	DriveIDs list[string] `json:"drive_ids"`
	Disks    list[struct {
		Path    string `json:"path"`
		RCT     string `json:"rct"`
		Matched num    `json:"matched"`
		By      string `json:"by"` // drive: the id the reference point names for that drive; asked: every id was asked about
	}] `json:"disks"`
}

type psRCTChanges struct {
	Disks list[psRCTWritten] `json:"disks"`
}

// psRCTWritten is the answer for one disk, asked from the reference point from.
// Gone: Hyper-V no longer has that point.
type psRCTWritten struct {
	from      string
	Gone      flag         `json:"gone"`
	Error     string       `json:"error"`
	Offsets   list[string] `json:"offsets"`
	Lengths   list[string] `json:"lengths"`
	Processed string       `json:"processed"`
	Calls     num          `json:"calls"`
}

type psRCTDestroy struct {
	Destroyed flag `json:"destroyed"`
	Missing   flag `json:"missing"`
}

// ---------------------------------------------------------------------------
// Tokens and the questions of the sender.

const rctTokenPrefix = "hvrct:"

func rctToken(vm, cp, slot string) string { return rctTokenPrefix + vm + ":" + cp + ":" + slot }

func parseRCTToken(t string) (vm, cp, slot string, ok bool) {
	if !strings.HasPrefix(t, rctTokenPrefix) {
		return "", "", "", false
	}
	p := strings.SplitN(strings.TrimPrefix(t, rctTokenPrefix), ":", 3)
	if len(p) != 3 || !IsGUID(p[0]) || !IsGUID(p[1]) || p[2] == "" {
		return "", "", "", false
	}
	return p[0], p[1], p[2], true
}

// ChangeToken names this pass's recovery checkpoint and the disk's slot
// (transfer.ChangeTracker); "" when the VM is read without resilient change
// tracking.
func (d *Disk) ChangeToken() string { return d.change }

// ChangedSince asks Hyper-V what was written to this disk between the pass
// named by token and this one. Any doubt is an error: everything is compared.
func (d *Disk) ChangedSince(token string) ([]transfer.Extent, error) {
	if d.change == "" || d.s == nil {
		return nil, errors.New("this pass reads the VM without resilient change tracking")
	}
	vm, cp, slot, ok := parseRCTToken(token)
	if !ok {
		return nil, fmt.Errorf("the last pass's record %q is not a Hyper-V change tracking record", token)
	}
	_, _, myslot, _ := parseRCTToken(d.change)
	if !strings.EqualFold(vm, d.s.vm) || slot != myslot {
		return nil, fmt.Errorf("the last pass's record names another VM or disk (%s %s)", vm, slot)
	}
	if why := d.s.refPointGone(cp); why != nil {
		return nil, why // found for another disk of this pass
	}
	// The disks are asked about at the same time. The first of them has the ids matched for
	// all, and the others go by what is on record then.
	d.s.baseMu.Lock()
	e, own, err := d.s.baseOf(cp, slot)
	d.s.baseMu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := d.fits(e); err != nil {
		return nil, err
	}
	r, err := d.s.writtenSince(cp, d, e)
	switch {
	case err != nil:
		return nil, err
	case bool(r.Gone):
		return nil, d.s.refPointLost(e, "of the last good copy")
	}
	if !own {
		d.s.tl.Event(trace.Info, "source.refpoint", fmt.Sprintf("disk %s: the last copy's reference point has no change tracking id for it; Hyper-V is asked from the older reference point %s (%s) instead: its answer holds everything written since then, so a part of what the last copy read is read again", slot, e.RefPoint, e.Made.UTC().Format("2006-01-02 15:04 UTC")), trace.F{"slot": slot, "ref_point": e.RefPoint})
	}
	return rctExtents(r, d.info.Size)
}

// baseOf finds the reference point from which Hyper-V can say what was
// written to the disk at slot since the good copy of checkpoint cp: that
// copy's own, or the newest older one with an id for this disk (own false).
// Ids that were not matched to the disks when their copy ended are matched
// first, on the files this pass holds.
func (s *Session) baseOf(cp, slot string) (rctEntry, bool, error) {
	for try := 0; ; try++ {
		l, err := s.c.ledgerLoad(s.vm, s.job)
		if err != nil {
			return rctEntry{}, false, err
		}
		e, own, found := l.baseFor(cp, slot, func(x rctEntry) bool {
			return x.Disks[slot].RCT != "" || (len(x.IDs) > 0 && !s.asked(x.RefPoint))
		})
		switch {
		case !found:
			return rctEntry{}, false, fmt.Errorf("no reference point is on record for the last pass (checkpoint %s): it was not converted, was removed, or this host's record was lost", cp)
		case e == nil:
			return rctEntry{}, false, l.whyNone(cp, slot)
		case e.Unfinished:
			return rctEntry{}, false, fmt.Errorf("reference point %s is of a copy that was %s part way, not of a good copy: no copy that reads only what was written goes by it", e.RefPoint, e.How)
		case e.Disks[slot].RCT != "":
			return *e, own, nil
		}
		s.matchIDs(*e)
	}
}

// whyNone: the copy of checkpoint cp is on record, and no point can answer for
// the disk at slot.
func (l *rctLedger) whyNone(cp, slot string) error {
	older := false
	for _, x := range l.Entries {
		if strings.EqualFold(x.Checkpoint, cp) {
			if x.Disks[slot].Refused {
				return fmt.Errorf("disk %s does not know the change tracking id that Hyper-V gave for it at the last pass: the VM was probably set back to a checkpoint, or its disk file restored, since then", slot)
			}
			break
		}
		older = older || !x.Unfinished && x.Disks[slot].RCT != ""
	}
	if older {
		return fmt.Errorf("Hyper-V gave no change tracking id for disk %s at the last pass, and the older reference point on record cannot answer for it: the VM may have been set back to a checkpoint taken after that point, or the disk has another file since", slot)
	}
	return fmt.Errorf("Hyper-V gave no change tracking id for disk %s at the last pass, and no older reference point on record has one", slot)
}

// asked: this pass has asked for the ids of reference point id already.
func (s *Session) asked(id string) bool {
	s.matchMu.Lock()
	defer s.matchMu.Unlock()
	return s.matched[strings.ToLower(id)]
}

// matchIDs asks which of the change tracking ids of entry e belongs to which
// disk, on the files this pass holds, and puts the answer on record. The ids
// were not matched when their copy ended: the merge had not ended by then,
// or the reader ended before it. Once per pass and point; a disk whose file
// is another one than at that copy gets no id. A disk that knows none of them
// is marked: it was set back to before that copy, and no older point may
// answer for it either (holdsSince).
func (s *Session) matchIDs(e rctEntry) {
	s.matchMu.Lock()
	defer s.matchMu.Unlock()
	key := strings.ToLower(e.RefPoint)
	if s.matched[key] {
		return
	}
	if s.matched == nil {
		s.matched = map[string]bool{}
	}
	s.matched[key] = true
	var paths []string
	now, slotOf := map[string]string{}, map[string]string{}
	for _, d := range s.disks {
		if rd, ok := e.Disks[d.slot]; ok && rd.RCT == "" && d.sameFile(rd) == nil {
			file := d.File()
			paths = append(paths, file)
			now[file] = s.diffs[d.slot]
			slotOf[strings.ToLower(file)] = d.slot
		}
	}
	if len(paths) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.c.cfg.CallTimeout)
	defer cancel()
	var r psRCTConvert
	if err := s.c.run(ctx, s.tl, "rct-match", scriptRCTMatch(s.vm, paths, e.IDs, e.DriveIDs, now), &r); err != nil {
		s.tl.Event(trace.Warn, "source.refpoint", "the change tracking ids of reference point "+e.RefPoint+" could not be asked about: "+err.Error(), nil)
		return
	}
	n := 0
	err := s.c.editEntry(s.vm, s.job, e.RefPoint, func(x *rctEntry) {
		n = x.take(r, func(path string) string { return slotOf[strings.ToLower(path)] })
		for _, slot := range slotOf {
			if d := x.Disks[slot]; d.RCT == "" {
				d.Refused = true
				x.Disks[slot] = d
			}
		}
	})
	line := fmt.Sprintf("the change tracking ids of reference point %s were not matched to the disks when its copy ended; asked now: %d of %d disk(s) have theirs", e.RefPoint, n, len(e.Disks))
	if err != nil {
		line += "; this could not be written into this host's record of reference points (" + err.Error() + ")"
	}
	s.tl.Event(trace.Info, "source.refpoint", line, trace.F{"ref_point": e.RefPoint, "matched": n, "disks": len(e.Disks)})
}

// take puts Hyper-V's answer to scriptRCTMatch into the entry: the id of
// each disk it names (slotOf: the slot of a file asked about, "" for none).
// The ids have been asked about then and are not kept beside. Returns how
// many disks of the entry have an id.
func (e *rctEntry) take(r psRCTConvert, slotOf func(path string) string) int {
	disks := map[string]rctDisk{}
	n := 0
	for slot, d := range e.Disks {
		for _, x := range r.Disks {
			if x.RCT != "" && slotOf(x.Path) == slot {
				d.RCT = x.RCT
			}
		}
		if d.RCT != "" {
			n++
		}
		disks[slot] = d
	}
	e.Disks, e.IDs, e.DriveIDs = disks, nil, nil
	return n
}

// editEntry changes the entry of one reference point on record. One that is
// not on record any more (its job went meanwhile) is left out: it is never
// put back.
func (c *Client) editEntry(vm, job, refPoint string, edit func(*rctEntry)) error {
	name := ledgerName(vm, job)
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	l, err := c.ledgerLoadLocked(name)
	if err != nil || l == nil {
		return err
	}
	for i := range l.Entries {
		if strings.EqualFold(l.Entries[i].RefPoint, refPoint) {
			edit(&l.Entries[i])
			return c.ledgerSaveLocked(l, name)
		}
	}
	return nil
}

// sameFile: nil when this disk is read from the file that rd was read from.
// Another name alone is no other disk: a checkpoint taken or merged since
// puts a differencing file in front of it or takes one away, and the file
// at the bottom of the chain stays. A disk whose file was moved, restored or
// exchanged has another one there, and that Hyper-V's record covers what
// happened to it meanwhile is not proven. The error ends in what is to be
// said of the earlier copy.
func (d *Disk) sameFile(rd rctDisk) error {
	chain := d.chain()
	for i, p := range chain {
		if strings.EqualFold(p, rd.Path) || (i == len(chain)-1 && strings.EqualFold(p, rd.Base)) {
			return nil
		}
	}
	return fmt.Errorf("disk %s is read from %s now and was read from %s", d.slot, chain[0], rd.Path)
}

// chain: the files this disk is read from, the one opened first, the one at
// the bottom last.
func (d *Disk) chain() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return chainOf(d.vd, d.file)
}

func chainOf(vd VirtualDisk, file string) []string {
	if h, ok := vd.(interface{ Chain() []string }); ok {
		if l := h.Chain(); len(l) > 0 {
			return l
		}
	}
	return []string{file}
}

func (d *Disk) base() string { l := d.chain(); return l[len(l)-1] }

// RecordKept: Hyper-V can be asked what is written after the good copy that
// token belongs to: its reference point, or an older one of the same job, has
// a change tracking id for the disk or ids that the next copy matches. False:
// the next copy compares this disk whole, and the copy's record must not say
// otherwise (a cutover would shut the source down for it).
func (c *Client) RecordKept(job, token string) bool {
	vm, cp, slot, ok := parseRCTToken(token)
	if !ok {
		return false
	}
	l, err := c.ledgerLoad(vm, job)
	if err != nil {
		return false
	}
	e, _, _ := l.baseFor(cp, slot, func(x rctEntry) bool { return x.has(slot) })
	return e != nil && !e.Unfinished
}

// rctExtents checks Hyper-V's answer and turns it into extents: the lists
// pair up, every area lies inside the disk, and the answer covers the
// whole disk.
func rctExtents(r psRCTWritten, size int64) ([]transfer.Extent, error) {
	if r.Error != "" {
		return nil, fmt.Errorf("hyperv: rct-changes: %s", r.Error)
	}
	if len(r.Offsets) != len(r.Lengths) {
		return nil, fmt.Errorf("Hyper-V gave %d offsets and %d lengths", len(r.Offsets), len(r.Lengths))
	}
	done, err := strconv.ParseInt(r.Processed, 10, 64)
	if err != nil || done < size {
		return nil, fmt.Errorf("Hyper-V answered for %s of the disk's %d bytes", r.Processed, size)
	}
	out := make([]transfer.Extent, 0, len(r.Offsets))
	for i := range r.Offsets {
		o, e1 := strconv.ParseInt(r.Offsets[i], 10, 64)
		n, e2 := strconv.ParseInt(r.Lengths[i], 10, 64)
		if e1 != nil || e2 != nil || o < 0 || n < 0 || o > size || n > size-o {
			return nil, fmt.Errorf("Hyper-V named an area outside the disk (%s+%s)", r.Offsets[i], r.Lengths[i])
		}
		if n > 0 {
			out = append(out, transfer.Extent{Offset: o, Length: n})
		}
	}
	return out, nil
}

var (
	_ transfer.ChangeTracker = (*Disk)(nil)
	_ transfer.ZerosHinter   = (*Disk)(nil)
)

// LeavesOutZeros (transfer.ZerosHinter): after two checkpoints of a running
// Windows Server 2022 were removed, blocks of its page file differed that
// Hyper-V did not name, and all of them read as zeros. Why is not known. Space
// that a Linux guest gave back (TRIM) was named whenever that was tried.
func (d *Disk) LeavesOutZeros() bool { return d.change != "" }

// AskChangedSince answers the question of a copy that goes on from one
// that did not finish (transfer.ChangeAsker): what was
// written between the moment that copy read from (token: its checkpoint and
// this disk's slot) and the moment this pass reads. The copy's checkpoint
// was kept as a reference point marked unfinished (KeepUnfinished), and
// Hyper-V is asked from its change tracking ids in the same way as for a
// copy that reads only what was written.
//
// The answer is worked out for every disk of the VM at once, at the first
// question: when one disk cannot be answered for, no disk is, and the
// whole copy compares from the first block (the reason is the error).
func (d *Disk) AskChangedSince(token string) ([]transfer.Extent, error) {
	if d.change == "" || d.s == nil {
		return nil, errors.New("this pass reads the VM without resilient change tracking")
	}
	if atomic.LoadInt32(&d.closed) != 0 {
		return nil, ErrClosed
	}
	vm, cp, slot, ok := parseRCTToken(token)
	if !ok {
		return nil, fmt.Errorf("the record of the copy that stopped (%q) is not a Hyper-V change tracking record", token)
	}
	_, _, myslot, _ := parseRCTToken(d.change)
	if !strings.EqualFold(vm, d.s.vm) || slot != myslot {
		return nil, fmt.Errorf("the record of the copy that stopped names another VM or disk (%s %s)", vm, slot)
	}
	all, err := d.s.goOnAnswer(cp)
	if err != nil {
		return nil, err
	}
	ext, ok := all[slot]
	if !ok {
		return nil, fmt.Errorf("disk %s was not asked about", slot)
	}
	return append([]transfer.Extent(nil), ext...), nil
}

var _ transfer.ChangeAsker = (*Disk)(nil)

// goOnAnswer asks once per pass, for every disk, what was written since the
// reference point of the copy that stopped at checkpoint cp.
func (s *Session) goOnAnswer(cp string) (map[string][]transfer.Extent, error) {
	s.goMu.Lock()
	defer s.goMu.Unlock()
	if s.goAsked && strings.EqualFold(s.goCP, cp) {
		return s.goExt, s.goErr
	}
	s.goAsked, s.goCP = true, cp
	s.goExt, s.goErr = s.askSince(cp)
	if s.goErr != nil {
		s.goExt = nil
		s.goErr = fmt.Errorf("%v; so no disk of this VM goes on from that copy", s.goErr)
	}
	return s.goExt, s.goErr
}

// askSince: the written areas of every disk since the reference point made
// from checkpoint cp, or the first reason why that cannot be said.
func (s *Session) askSince(cp string) (map[string][]transfer.Extent, error) {
	c := s.c
	l, err := c.ledgerLoad(s.vm, s.job)
	if err != nil {
		return nil, fmt.Errorf("this host's record of reference points cannot be read (%v)", err)
	}
	pick := func() *rctEntry {
		for i := range l.Entries {
			if strings.EqualFold(l.Entries[i].Checkpoint, cp) {
				return &l.Entries[i]
			}
		}
		return nil
	}
	var e *rctEntry
	if l != nil {
		if e = pick(); e != nil && len(e.IDs) > 0 {
			s.matchIDs(*e)
			if l, err = c.ledgerLoad(s.vm, s.job); err != nil {
				return nil, fmt.Errorf("this host's record of reference points cannot be read (%v)", err)
			}
			if e = nil; l != nil {
				e = pick()
			}
		}
	}
	if e == nil {
		return nil, fmt.Errorf("no reference point is on record for the copy that stopped (checkpoint %s): a copy that was refused, whose VM could not be read, or that ended before it had compared a whole block, keeps none, and a later copy, a detach of the reader or the removal of hcimig from the host removes it", cp)
	}
	since := map[string]rctEntry{}
	for _, d := range s.disks {
		rd, ok := e.Disks[d.slot]
		switch {
		case !ok || rd.RCT == "":
			return nil, fmt.Errorf("Hyper-V gave no change tracking id for disk %s when the copy stopped", d.slot)
		case rd.Size != d.info.Size:
			return nil, fmt.Errorf("disk %s was %d bytes when the copy stopped and is %d bytes now", d.slot, rd.Size, d.info.Size)
		}
		if err := d.sameFile(rd); err != nil {
			return nil, fmt.Errorf("%v when the copy stopped", err)
		}
		since[d.slot] = *e
	}
	r, err := s.written(since)
	if err != nil {
		return nil, err
	}
	out := map[string][]transfer.Extent{}
	for _, d := range s.disks {
		if r[d.slot].Gone {
			return nil, s.refPointLost(*e, "of the copy that stopped")
		}
		ext, err := rctExtents(r[d.slot], d.info.Size)
		if err != nil {
			return nil, fmt.Errorf("disk %s: %v", d.slot, err)
		}
		out[d.slot] = ext
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// After the pass.

// convertOwn turns this pass's recovery checkpoint into a reference point and
// puts it on record, then sees to the rest (settle). When the conversion
// fails the checkpoint is removed as usual: nothing is left behind.
func (s *Session) convertOwn(ctx context.Context) error {
	c := s.c
	if s.CheckpointID == "" {
		return s.removeOwn(ctx)
	}
	if s.nothing {
		// Not "copied nothing": also said of a copy stopped after it had
		// sent data (the lab, release 144: 6 MiB sent).
		s.tl.Event(trace.Info, "source.refpoint", "this copy did not finish and leaves nothing for the next one to go on from (refused, the VM could not be read, or it ended before it had compared a whole block): its checkpoint is removed, not kept as a reference point; the reference point of the last good copy stays, and the next copy reads what was written since that one", nil)
		return s.removeOwn(ctx)
	}
	if c.dropRequested(s.vm) {
		s.tl.Event(trace.Info, "source.refpoint", "this VM's reader was detached: the checkpoint is removed, not kept as a reference point", nil)
		err := s.removeOwn(ctx)
		c.dropVM(ctx, s.tl, s.vm, "")
		return err
	}
	var paths []string
	for _, d := range s.disks {
		paths = append(paths, d.File())
	}
	// Until it is on record, the point being made is not taken for one
	// left over from an earlier copy.
	defer c.markMaking(s.vm, s.job, s.CheckpointName)()
	var r psRCTConvert
	sent := time.Now()
	err := c.run(ctx, s.tl, "rct-convert", scriptRCTConvert(s.vm, s.CheckpointID, paths), &r)
	if err == nil && bool(r.Missing) {
		err = errors.New("the recovery checkpoint is gone")
	}
	if err == nil && r.RefPoint == "" {
		err = errors.New("Hyper-V named no reference point")
		if len(r.Unsure) > 0 {
			// Converted, but which one is ours cannot be told: none is
			// touched (another product may have made one in the same
			// moment), and the operator gets their ids.
			err = fmt.Errorf("Hyper-V made the reference point but did not name it, and %d new ones are on the VM (%s): none is removed by hcimig", len(r.Unsure), strings.Join(r.Unsure, ", "))
		}
	}
	if err != nil {
		next := "the next copy compares the whole disks"
		if s.unfinished == nil && c.coverCopy(s.vm, s.job, s.CheckpointID, s.onRecord(), s.others()) {
			next = "the next copy asks Hyper-V from the reference point of an earlier good copy, whose answer holds what is written after this one too"
		}
		s.tl.Event(trace.Warn, "source.refpoint", fmt.Sprintf("the checkpoint could not be kept as a reference point (%v): it is removed; %s", err, next), nil)
		return s.removeOwn(ctx)
	}
	// On record before the merge is waited for, with the ids as Hyper-V
	// gave them: a merge that outlasts the wait, or a reader that ends in
	// it, then costs neither the point nor its ids.
	e := rctEntry{Checkpoint: s.CheckpointID, RefPoint: r.RefPoint, Made: time.Now().UTC(), Disks: s.onRecord(), IDs: r.IDs, DriveIDs: r.DriveIDs, Others: s.others()}
	if un := s.unfinished; un != nil {
		e.Unfinished, e.How, e.Reach = true, un.how, map[string]int64{}
		for k, v := range un.reach {
			e.Reach[k] = v
		}
	}
	if err := c.record(s.vm, s.vmName, s.job, e); err != nil {
		// Without the record the reference point could not be found again
		// (nor removed later): give it back now.
		s.tl.Event(trace.Warn, "source.refpoint", "the record of reference points could not be written ("+err.Error()+"): the new one is removed; the next copy compares the whole disks", nil)
		c.destroyRefPoint(ctx, s.tl, r.RefPoint)
		return nil
	}
	if s.final {
		// The new VM is started on this copy's report: the merge goes on
		// beside the cutover, not in front of it.
		s.tl.Event(trace.Info, "source.refpoint", "checkpoint converted to reference point "+r.RefPoint+"; Hyper-V merges its file while the cutover goes on", trace.F{"ref_point": r.RefPoint})
		c.goOnLater(s.vm, func(ctx context.Context) { s.settle(ctx, e, sent) })
		return nil
	}
	s.settle(ctx, e, sent)
	return nil
}

// onRecord: this copy's disks as its entry names them, without ids.
func (s *Session) onRecord() map[string]rctDisk {
	out := map[string]rctDisk{}
	for _, d := range s.disks {
		out[d.slot] = rctDisk{Size: d.info.Size, Path: d.File(), Base: d.base()}
	}
	return out
}

// others: the checkpoints the VM had when this copy took its own; never nil.
func (s *Session) others() []string { return append([]string{}, s.own.Before...) }

// record puts the reference point just made on this host's record.
func (c *Client) record(vm, vmName, job string, e rctEntry) error {
	name := ledgerName(vm, job)
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	l, err := c.ledgerLoadLocked(name)
	if err != nil {
		return err
	}
	if l == nil {
		l = &rctLedger{VM: vm, Job: job}
	}
	l.VMName = vmName
	l.Entries = append(l.Entries, e)
	return c.ledgerSaveLocked(l, name)
}

// coverKeep: how many copies without a point of their own an entry names.
const coverKeep = 8

// coverCopy notes, for a good copy that left no reference point of its own
// (checkpoint cp, its disks, and the checkpoints the VM had), that the newest
// one on record of a good copy of this job is older and answers for it too.
// false: there is none, it does not (holdsSince), or it could not be written.
func (c *Client) coverCopy(vm, job, cp string, disks map[string]rctDisk, others []string) bool {
	name := ledgerName(vm, job)
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	l, err := c.ledgerLoadLocked(name)
	if err != nil || l == nil {
		return false
	}
	for i := len(l.Entries) - 1; i >= 0; i-- {
		if e := &l.Entries[i]; !e.Unfinished {
			for slot, d := range disks {
				if !e.holdsSince(slot, d, others) {
					return false
				}
			}
			e.Covers = append(append([]string(nil), e.Covers...), cp)
			if n := len(e.Covers); n > coverKeep {
				e.Covers = e.Covers[n-coverKeep:]
			}
			return c.ledgerSaveLocked(l, name) == nil
		}
	}
	return false
}

// settle ends what the conversion began: it waits for the merge like a
// removal, finds out which change tracking id belongs to which disk and
// gives back the reference points that are not needed any more. When the
// merge does not end in time (or ctx does: a new copy of the VM begins), the
// ids stay on record as they are and the next copy matches them.
func (s *Session) settle(ctx context.Context, e rctEntry, sent time.Time) {
	c := s.c
	merged, drive, err := c.waitMergedState(ctx, s.tl, s.vm, s.CheckpointID, s.before, s.diffs, sent)
	if err != nil {
		s.tl.Event(trace.Warn, "source.refpoint", "reference point made, but the merge could not be followed: "+err.Error(), nil)
	}
	ctx = context.Background() // what follows is short, and not cut off
	// Which id is which disk's: asked when the files are at rest.
	asked := false
	switch {
	case len(e.IDs) == 0:
	case !merged || err != nil:
		s.tl.Event(trace.Info, "source.refpoint", "the checkpoint's file is not merged yet: the change tracking ids are not asked about now (it would open the disk files); they stay on record, and the next copy asks which disk each belongs to", nil)
	default:
		var paths []string
		slotOf, now := map[string]string{}, map[string]string{}
		for _, d := range s.disks {
			at := drive[d.slot]
			file := d.fileAfter(ctx, at)
			paths = append(paths, file)
			slotOf[strings.ToLower(file)] = d.slot
			if at != "" && !strings.EqualFold(at, file) {
				now[file] = at // another checkpoint lies on top
			}
		}
		var mr psRCTConvert
		if merr := c.run(ctx, s.tl, "rct-match", scriptRCTMatch(s.vm, paths, e.IDs, e.DriveIDs, now), &mr); merr != nil {
			s.tl.Event(trace.Warn, "source.refpoint", "Hyper-V's change tracking ids could not be asked about: "+merr.Error()+"; they stay on record, and the next copy asks again", nil)
			break
		}
		asked = true
		byDrive := 0
		for _, x := range mr.Disks {
			if x.By == "drive" {
				byDrive++
			}
		}
		s.tl.Event(trace.Debug, "source.refpoint", fmt.Sprintf("change tracking ids: %d of %d disk(s) got the id the reference point names for their drive; for the others every id was asked about", byDrive, len(mr.Disks)), trace.F{"by_drive": byDrive, "disks": len(mr.Disks), "ids": len(e.IDs), "drive_ids": len(e.DriveIDs)})
		e.take(mr, func(path string) string { return slotOf[strings.ToLower(path)] })
		if werr := c.editEntry(s.vm, s.job, e.RefPoint, func(x *rctEntry) { x.Disks, x.IDs, x.DriveIDs = e.Disks, e.IDs, e.DriveIDs }); werr != nil {
			s.tl.Event(trace.Warn, "source.refpoint", "which change tracking id belongs to which disk could not be written into this host's record of reference points ("+werr.Error()+"): the next copy asks again", nil)
		}
	}
	var missing []string
	if len(e.IDs) == 0 {
		for _, d := range s.disks {
			if e.Disks[d.slot].RCT == "" {
				missing = append(missing, d.slot)
			}
		}
	}
	if e.Unfinished {
		if len(missing) > 0 {
			// A copy that goes on needs every disk's id (one disk without
			// it and the whole copy compares from the first block): such a
			// point is of no use, and it is not left on the VM.
			s.tl.Event(trace.Info, "source.refpoint", fmt.Sprintf("this copy was %s part way; its checkpoint became reference point %s, but Hyper-V's change tracking id of disk(s) %s is not known (see above), so the next copy could not go on from it: it is removed now, and the next copy compares from the first block. The reference points of the last good copies stay as they were", e.How, e.RefPoint, strings.Join(missing, ", ")), trace.F{"ref_point": e.RefPoint})
			if c.destroyRefPoint(ctx, s.tl, e.RefPoint) == nil {
				c.forgetRefPoint(s.vm, s.job, e.RefPoint)
			}
			return
		}
		s.tl.Event(trace.Info, "source.refpoint", fmt.Sprintf("this copy was %s part way: its checkpoint is kept as reference point %s for the next copy to go on from (last block compared: %s). It is not a good copy: no copy that reads only what was written goes by it, the reference points of the last good copies stay as they were, and the next good copy removes this one", e.How, e.RefPoint, reachWords(s.disks, e.Reach)),
			trace.F{"ref_point": e.RefPoint, "unfinished": e.How, "reach": e.Reach})
	} else {
		// A disk without an id is not lost while an older point has one.
		var older, whole []string
		for _, slot := range missing {
			if c.RecordKept(s.job, rctToken(s.vm, e.Checkpoint, slot)) {
				older = append(older, slot)
			} else {
				whole = append(whole, slot)
			}
		}
		if len(whole) > 0 && asked {
			s.tl.Event(trace.Warn, "source.refpoint", fmt.Sprintf("Hyper-V's change tracking ids could not be matched to disk(s) %s: the next copy compares those disks whole", strings.Join(whole, ", ")), trace.F{"ids": len(e.Disks) - len(missing)})
		}
		if len(older) > 0 {
			s.tl.Event(trace.Info, "source.refpoint", fmt.Sprintf("Hyper-V's change tracking ids could not be matched to disk(s) %s: for those the next copy asks from the reference point of an earlier good copy", strings.Join(older, ", ")), nil)
		}
		after := "the next copy reads only what is written from now on"
		if len(whole) == len(s.disks) && len(whole) > 0 {
			// This line must not promise the opposite of the one above.
			after = "the copy after the next one reads only what is written (the next one compares the disks whole)"
		} else if len(whole) > 0 {
			after = "the next copy reads only what is written on the disks whose ids are known, and compares the others whole"
		}
		s.tl.Event(trace.Info, "source.refpoint", fmt.Sprintf("checkpoint kept as reference point %s: %s", e.RefPoint, after), trace.F{"ref_point": e.RefPoint})
	}
	c.tidy(ctx, s.tl, s.vm, s.job)
}

// tidy gives back the reference points of a job that are not needed any
// more, after the newest one was put on record: those of good copies beyond
// trim, and that of a copy that did not finish once a good copy or a newer
// unfinished one came after it. An unfinished one never pushes out a good
// one. One that cannot be destroyed stays on record: the next copy, a detach
// or the host check tries again.
func (c *Client) tidy(ctx context.Context, tl *trace.Logger, vm, job string) {
	l, err := c.ledgerLoad(vm, job)
	if err != nil || l == nil {
		return
	}
	var good, gone []rctEntry
	for i, e := range l.Entries {
		if !e.Unfinished {
			good = append(good, e)
		} else if i != len(l.Entries)-1 {
			gone = append(gone, e)
		}
	}
	_, old := trim(good)
	for _, e := range append(gone, old...) {
		if c.destroyRefPoint(ctx, tl, e.RefPoint) == nil {
			c.forgetRefPoint(vm, job, e.RefPoint)
		}
	}
}

// later is what goes on for a VM after its session was closed.
type later struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// goOnLater runs f beside the caller: the end of a final copy's merge, which
// the cutover does not wait for. f's context ends when a new copy of the VM
// begins (endLater).
func (c *Client) goOnLater(vm string, f func(ctx context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	w := &later{cancel: cancel, done: make(chan struct{})}
	c.laterMu.Lock()
	if c.laterOf == nil {
		c.laterOf = map[string]*later{}
	}
	before := c.laterOf[strings.ToLower(vm)]
	c.laterOf[strings.ToLower(vm)] = w
	c.laterMu.Unlock()
	go func() {
		defer close(w.done)
		defer cancel()
		if before != nil {
			<-before.done
		}
		f(ctx)
	}()
}

// endLater ends the waiting of goOnLater for a VM and returns when what it
// still had to do is done.
func (c *Client) endLater(vm string) {
	c.laterMu.Lock()
	w := c.laterOf[strings.ToLower(vm)]
	c.laterMu.Unlock()
	if w != nil {
		w.cancel()
		<-w.done
	}
}

// reachWords: "disk SCSI 0:0 at 12 GiB of 40 GiB, disk SCSI 0:1 none". Not "up
// to": a copy that reads only what was written compares its check blocks, all over
// the disk, before the rest.
func reachWords(disks []*Disk, reach map[string]int64) string {
	var parts []string
	ds := append([]*Disk(nil), disks...)
	sort.Slice(ds, func(i, j int) bool { return ds[i].slot < ds[j].slot })
	for _, d := range ds {
		if n, ok := reach[d.slot]; ok {
			parts = append(parts, fmt.Sprintf("disk %s at %s of %s", d.slot, transfer.Human(n), transfer.Human(d.info.Size)))
		} else {
			parts = append(parts, fmt.Sprintf("disk %s none", d.slot))
		}
	}
	return strings.Join(parts, ", ")
}

// destroyRefPoint destroys one reference point; one that is already gone
// is fine.
func (c *Client) destroyRefPoint(ctx context.Context, tl *trace.Logger, id string) error {
	var r psRCTDestroy
	if err := c.run(ctx, tl, "rct-destroy", scriptRCTDestroy(id), &r); err != nil {
		tl.Event(trace.Warn, "source.refpoint-remove", fmt.Sprintf("reference point %s was not removed (%v): tried again later", id, err), nil)
		return err
	}
	if bool(r.Missing) {
		tl.Event(trace.Info, "source.refpoint-remove", "reference point "+id+" is already gone", nil)
	} else {
		tl.Event(trace.Info, "source.refpoint-remove", "reference point "+id+" removed", nil)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Detach, removal, the host check.

func dropName(vm string) string { return strings.ToLower(vm) + ".drop" }

// dropRequested: the host agent asked to give back this VM's reference
// points (its reader was detached).
func (c *Client) dropRequested(vm string) bool {
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	if c.cfg.LedgerDir == "" {
		return c.led.drop[strings.ToLower(vm)]
	}
	_, err := os.Stat(filepath.Join(c.cfg.LedgerDir, dropName(vm)))
	return err == nil
}

// RequestDrop is called by the host agent when the reader of a VM is
// detached (its job was deleted, or taken over elsewhere): every reference
// point hcimig keeps for that VM is to be destroyed. A reader still closing
// its pass sees the request and removes its checkpoint instead of keeping
// it. DropPending does the work.
func (c *Client) RequestDrop(vm string) error {
	if !IsGUID(vm) {
		return fmt.Errorf("hyperv: %q is not a VM id", vm)
	}
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	if c.cfg.LedgerDir == "" {
		if c.led.drop == nil {
			c.led.drop = map[string]bool{}
		}
		c.led.drop[strings.ToLower(vm)] = true
		return nil
	}
	if err := os.MkdirAll(c.cfg.LedgerDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.cfg.LedgerDir, dropName(vm)), []byte(time.Now().UTC().Format(time.RFC3339)), 0o600)
}

// CancelDrop is called when a reader for the VM is attached again.
func (c *Client) CancelDrop(vm string) {
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	if c.cfg.LedgerDir == "" {
		delete(c.led.drop, strings.ToLower(vm))
		return
	}
	os.Remove(filepath.Join(c.cfg.LedgerDir, dropName(vm)))
}

// DropPending destroys the reference points of every VM whose drop was
// requested and returns how many are still kept for them (a failure, or a
// reader that has not finished yet). A request is kept until older than
// keepFor and nothing is left.
func (c *Client) DropPending(ctx context.Context, keepFor time.Duration) int {
	var vms []string
	var ages []time.Time
	c.led.mu.Lock()
	if c.cfg.LedgerDir == "" {
		for v := range c.led.drop {
			vms = append(vms, v)
			ages = append(ages, time.Time{})
		}
	} else if es, err := os.ReadDir(c.cfg.LedgerDir); err == nil {
		for _, e := range es {
			if strings.HasSuffix(e.Name(), ".drop") {
				vms = append(vms, strings.TrimSuffix(e.Name(), ".drop"))
				var t time.Time
				if fi, err := e.Info(); err == nil {
					t = fi.ModTime()
				}
				ages = append(ages, t)
			}
		}
	}
	c.led.mu.Unlock()
	left := 0
	for i, vm := range vms {
		jobs := c.jobsOf(vm)
		n := c.dropVM(ctx, c.tl(), vm, "")
		// Points of the same jobs with hcimig's mark that the record lost
		// go with them; those of other jobs wait for the removal of
		// hcimig from the host, or an operator's clean-up.
		for _, j := range jobs {
			_, l, _ := c.DropLeftOvers(ctx, c.tl(), vm, j)
			n += l
		}
		left += n
		if n == 0 && time.Since(ages[i]) > keepFor {
			c.CancelDrop(vm)
		}
	}
	return left
}

// DropJob destroys the reference points on record for one job of a VM: its
// migration is over (cut over), there is no next copy to read by them.
// Those of another job of the same VM, and everything not made by hcimig,
// stay. Returns how many could not be destroyed (they stay on record and go
// when the reader is detached or hcimig is removed from the host).
func (c *Client) DropJob(ctx context.Context, vm, job string) int {
	if job == "" {
		return 0
	}
	// The lines belong to the job: its record then shows that the points
	// went, not only that the host was told (the manager files a host
	// agent's line under a job of its own connection).
	tl := c.tl().With(job, 0)
	left := c.dropVM(ctx, tl, vm, job)
	// The job's points with hcimig's mark that its record does not hold
	// (an earlier build, a record lost) go too.
	if IsGUID(vm) {
		_, l, _ := c.DropLeftOvers(ctx, tl, vm, job)
		left += l
	}
	return left
}

// jobsOf: the jobs that have reference points on record for a VM.
func (c *Client) jobsOf(vm string) []string {
	ls, _, err := c.ledgerAll()
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range ls {
		if strings.EqualFold(l.VM, vm) && len(l.Entries) > 0 {
			out = append(out, l.Job)
		}
	}
	return out
}

// dropVM destroys every reference point on record for a VM, of every job
// (job ""), or of one job; returns how many could not be destroyed.
func (c *Client) dropVM(ctx context.Context, tl *trace.Logger, vm, job string) int {
	ls, names, err := c.ledgerAll()
	if err != nil {
		tl.Event(trace.Warn, "source.refpoint-remove", "the record of reference points cannot be read: "+err.Error(), nil)
		return 1
	}
	left := 0
	for i, l := range ls {
		if !strings.EqualFold(l.VM, vm) || (job != "" && !strings.EqualFold(l.Job, job)) {
			continue
		}
		var kept []rctEntry
		for _, e := range l.Entries {
			if err := c.destroyRefPoint(ctx, tl, e.RefPoint); err != nil {
				kept = append(kept, e)
			}
		}
		l.Entries = kept
		left += len(kept)
		c.ledgerSave(l, names[i])
	}
	return left
}

// RefPoint is one reference point hcimig keeps on this host.
type RefPoint struct {
	VM, VMName, Job, ID string
	Made                time.Time
	// Unfinished: "paused" or "stopped" for the point of a copy that did
	// not finish, kept for the next copy to go on from (not a good copy's);
	// "" for a good copy's. Reach: per slot, the end of the last block compared.
	Unfinished string
	Reach      map[string]int64
}

// RefPoints lists the reference points hcimig keeps on this host (from its
// record; Hyper-V is not asked).
func (c *Client) RefPoints() ([]RefPoint, error) {
	ls, _, err := c.ledgerAll()
	if err != nil {
		return nil, err
	}
	var out []RefPoint
	for _, l := range ls {
		for _, e := range l.Entries {
			rp := RefPoint{VM: l.VM, VMName: l.VMName, Job: l.Job, ID: e.RefPoint, Made: e.Made}
			if e.Unfinished {
				rp.Unfinished, rp.Reach = e.How, e.Reach
				if rp.Unfinished == "" {
					rp.Unfinished = "stopped"
				}
			}
			out = append(out, rp)
		}
	}
	return out, nil
}

// DropAll destroys every reference point on record (hcimig is removed from
// the host), and every one with hcimig's mark that is left over from an
// earlier copy or job; returns how many are left.
func (c *Client) DropAll(ctx context.Context) int {
	ls, _, err := c.ledgerAll()
	if err != nil {
		return 1
	}
	seen := map[string]bool{}
	left := 0
	for _, l := range ls {
		if !seen[strings.ToLower(l.VM)] {
			seen[strings.ToLower(l.VM)] = true
			left += c.dropVM(ctx, c.tl(), l.VM, "")
		}
	}
	_, n, _ := c.DropLeftOvers(ctx, c.tl(), "", "")
	return left + n
}

// ---------------------------------------------------------------------------
// Reference points left over: hcimig's mark, not in hcimig's record.
//
// A reference point keeps the name of the checkpoint it was made from;
// hcimig names its checkpoints hcimig-<job>-<UTC time> (refPointMark). One
// with that name that no record of this host holds was left by an earlier
// copy or job (an earlier build, a record lost or removed by hand). Only
// such a name is ever removed: other backup products keep their own
// reference points on the same VMs.

// LeftOver is a reference point with hcimig's mark that is not in hcimig's
// record.
type LeftOver struct {
	VM, VMName, Job, ID, Name string
}

// makingName: the file that says a pass is turning its checkpoint into a
// reference point that is not on record yet (kept apart from the record
// files, which end in .json).
func makingName(vm, job string) string {
	return strings.TrimSuffix(ledgerName(vm, job), ".json") + ".making"
}

// makingKeep: a mark of a conversion older than this is no longer
// believed (its pass ended without taking it away).
const makingKeep = 24 * time.Hour

// markMaking says, until done is called, that the checkpoint cpName of
// this VM and job is being turned into a reference point: the clean-up of
// left-over points leaves it alone (it is not on record yet).
func (c *Client) markMaking(vm, job, cpName string) (done func()) {
	name := makingName(vm, job)
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	if c.cfg.LedgerDir == "" {
		if c.led.making == nil {
			c.led.making = map[string]string{}
		}
		c.led.making[name] = cpName
		return func() {
			c.led.mu.Lock()
			delete(c.led.making, name)
			c.led.mu.Unlock()
		}
	}
	p := filepath.Join(c.cfg.LedgerDir, name)
	if os.MkdirAll(c.cfg.LedgerDir, 0o700) == nil {
		os.WriteFile(p, []byte(cpName), 0o600)
	}
	return func() { os.Remove(p) }
}

// makingNow: the checkpoint names being turned into reference points now.
func (c *Client) makingNow() map[string]bool {
	out := map[string]bool{}
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	if c.cfg.LedgerDir == "" {
		for _, n := range c.led.making {
			out[strings.ToLower(n)] = true
		}
		return out
	}
	es, _ := os.ReadDir(c.cfg.LedgerDir)
	for _, e := range es {
		if !strings.HasSuffix(e.Name(), ".making") {
			continue
		}
		p := filepath.Join(c.cfg.LedgerDir, e.Name())
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > makingKeep {
			os.Remove(p)
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			out[strings.ToLower(strings.TrimSpace(string(b)))] = true
		}
	}
	return out
}

// leftOversOf picks, from what Hyper-V lists, the reference points with
// hcimig's mark that no record of this host holds and no pass is making.
func (c *Client) leftOversOf(rps []hvRefPoint) ([]LeftOver, error) {
	ls, _, err := c.ledgerAll()
	if err != nil {
		return nil, fmt.Errorf("the record of reference points cannot be read: %v", err)
	}
	onRecord := map[string]bool{}
	for _, l := range ls {
		for _, e := range l.Entries {
			onRecord[strings.ToLower(e.RefPoint)] = true
		}
	}
	making := c.makingNow()
	var out []LeftOver
	for _, p := range rps {
		job, ok := refPointMark(p.Name)
		if !ok || onRecord[strings.ToLower(p.ID)] || making[strings.ToLower(p.Name)] {
			continue
		}
		out = append(out, LeftOver{VM: p.VM, VMName: p.VMName, Job: job, ID: p.ID, Name: p.Name})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].VMName != out[j].VMName {
			return out[i].VMName < out[j].VMName
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// LeftOvers asks Hyper-V for the reference points with hcimig's mark that
// are not in hcimig's record (vm "": of every VM).
func (c *Client) LeftOvers(ctx context.Context, vm string) ([]LeftOver, error) {
	rps, err := c.listRefPoints(ctx, nil, vm)
	if err != nil {
		return nil, err
	}
	return c.leftOversOf(rps)
}

// DropLeftOvers destroys the reference points with hcimig's mark that are
// not in hcimig's record: of one VM (vm) or of every VM (vm ""), of one job
// (job, as the mark names it) or of every job (job ""). Each gets a line.
// A reference point without hcimig's mark is never touched. Returns how
// many were removed and how many could not be.
func (c *Client) DropLeftOvers(ctx context.Context, tl *trace.Logger, vm, job string) (removed, left int, err error) {
	gone, err := c.DropLeftOversNamed(ctx, tl, vm, job)
	for _, g := range gone {
		if g.Removed {
			removed++
		} else {
			left++
		}
	}
	return removed, left, err
}

// LeftOverGone is a reference point DropLeftOversNamed tried to remove:
// Removed says whether it went.
type LeftOverGone struct {
	LeftOver
	Removed bool
}

// DropLeftOversNamed is DropLeftOvers naming each point it tried, for the
// report of an operator's clean-up (ctl check --remove-left-over).
func (c *Client) DropLeftOversNamed(ctx context.Context, tl *trace.Logger, vm, job string) (gone []LeftOverGone, err error) {
	if tl == nil {
		tl = c.tl()
	}
	lo, err := c.LeftOvers(ctx, vm)
	if err != nil {
		tl.Event(trace.Warn, "source.refpoint-remove", "Hyper-V could not be asked for reference points left over from an earlier copy or job ("+err.Error()+"): none was removed", nil)
		return nil, err
	}
	for _, p := range lo {
		if job != "" && !strings.EqualFold(p.Job, markOf(job)) {
			continue
		}
		if _, ok := refPointMark(p.Name); !ok {
			continue // never without hcimig's mark
		}
		n := p.VMName
		if n == "" {
			n = p.VM
		}
		tl.Event(trace.Info, "source.refpoint-remove", fmt.Sprintf("reference point %s (%s) on VM %s is left over from an earlier copy or job and is not in hcimig's record: it carries hcimig's name and is removed", p.ID, p.Name, n),
			trace.F{"ref_point": p.ID, "name": p.Name, "vm": n, "job": p.Job, "left_over": true})
		p.VMName = n
		gone = append(gone, LeftOverGone{LeftOver: p, Removed: c.destroyRefPoint(ctx, tl, p.ID) == nil})
	}
	return gone, nil
}
