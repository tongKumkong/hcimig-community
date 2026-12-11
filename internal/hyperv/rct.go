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
// a disk whose size changed, a reference point Hyper-V no longer has, an
// answer that does not cover the disk, any error.
//
// At most two reference points are kept per job (this pass's and the one
// before, so that a pass that failed does not cost the next one a full
// comparison). They are destroyed when the job's reader is detached (job
// deleted, or taken over by another host) and when hcimig is removed from
// the host; the host check lists those it still keeps.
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
	"sort"
	"strconv"
	"strings"
	"sync"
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
		t.Why = "checkpoints are turned off for this VM: every copy compares the whole disk; turn checkpoints on to get short cutovers"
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
	RCT  string `json:"rct"`  // the RCT id Hyper-V gave this disk
	Size int64  `json:"size"` // the disk's size at that pass
	Path string `json:"path"` // the file that was read
}

// rctEntry is one reference point kept for a job.
type rctEntry struct {
	Checkpoint string             `json:"checkpoint"` // id of the recovery checkpoint it was made from
	RefPoint   string             `json:"ref_point"`  // InstanceID of the reference point
	Made       time.Time          `json:"made"`
	Disks      map[string]rctDisk `json:"disks"` // by slot ("SCSI 0:0")
}

// rctLedger is the record of one VM and one job.
type rctLedger struct {
	VM      string     `json:"vm"`
	VMName  string     `json:"vm_name,omitempty"`
	Job     string     `json:"job"`
	Entries []rctEntry `json:"entries"`
}

// ledgers keeps the ledgers in memory when no directory is set (tests,
// rehearsals) and serializes access within this process.
type ledgers struct {
	mu   sync.Mutex
	mem  map[string]*rctLedger
	drop map[string]bool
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
// success.
const wmiPrelude = `$ns = 'root\virtualization\v2'
function Wait-HvJob($r, $what){
  if($r.ReturnValue -eq 4096){
    $j = [wmi]$r.Job
    while($j.JobState -eq 3 -or $j.JobState -eq 4){ Start-Sleep -Milliseconds 500; $j = [wmi]$r.Job }
    if($j.JobState -ne 7){ throw ($what + ' failed: ' + [string]$j.ErrorDescription + ' (' + [string]$j.ErrorCode + ')') }
  } elseif($r.ReturnValue -ne 0){ throw ($what + ' failed with code ' + [string]$r.ReturnValue) }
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
// before the try without the guest. Not yet run on a real host.
func scriptRCTCheckpoint(id, name string) string {
	return prelude + drivesPS + wmiPrelude + psVM(id) + `$w = @()
$svc = Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemSnapshotService
$vsms = Get-WmiObject -Namespace $ns -Class Msvm_VirtualSystemManagementService
$cs = Get-WmiObject -Namespace $ns -Class Msvm_ComputerSystem -Filter "Name='` + id + `'"
$sd = ([wmiclass]('\\.\' + $ns + ':Msvm_VirtualSystemSnapshotSettingData')).CreateInstance()
$sd.ConsistencyLevel = 1
$sd.IgnoreNonSnapshottableDisks = $true
$backup = ''; $copyRefused = ''
if($sd.PSObject.Properties['GuestBackupType']){ $sd.GuestBackupType = 2; $backup = 'copy' }
$consistency = 'application'; $refused = ''
$ok = $true
$r = $svc.CreateSnapshot($cs, $sd.GetText(1), 32768)
try { Wait-HvJob $r 'CreateSnapshot' } catch { $ok = $false; $refused = [string]$_.Exception.Message }
if(-not $ok -and $backup -eq 'copy'){
  $copyRefused = $refused; $refused = ''
  $sd.GuestBackupType = 0; $backup = ''
  $ok = $true
  $r = $svc.CreateSnapshot($cs, $sd.GetText(1), 32768)
  try { Wait-HvJob $r 'CreateSnapshot' } catch { $ok = $false; $refused = [string]$_.Exception.Message }
}
if(-not $ok){
  $sd.ConsistencyLevel = 2
  $consistency = 'crash'; $backup = ''
  $r = $svc.CreateSnapshot($cs, $sd.GetText(1), 32768)
  try { Wait-HvJob $r 'CreateSnapshot' } catch { throw ($refused + '; asked again without the guest''s help: ' + [string]$_.Exception.Message) }
}
$snap = $null
if($r.ResultingSnapshot){ $snap = [wmi]$r.ResultingSnapshot }
if(-not $snap){ $snap = @($cs.GetRelated('Msvm_VirtualSystemSettingData','Msvm_SnapshotOfVirtualSystem',$null,$null,$null,$null,$false,$null) | Sort-Object CreationTime)[-1] }
$snap.ElementName = '` + name + `'
$m = $vsms.ModifySystemSettings($snap.GetText(1))
try { Wait-HvJob $m 'ModifySystemSettings' } catch { $w += ('the recovery checkpoint could not be named: ' + [string]$_.Exception.Message) }
$found = @(Get-Checkpoints $vm | Where-Object { $_.name -eq '` + name + `' })
Out-Json @{ checkpoint_id=([string]$snap.InstanceID -replace '^Microsoft:',''); checkpoint_type='Recovery'; consistency=$consistency; guest_backup=$backup; copy_refused=$copyRefused; refused=$refused; warnings=$w; found=$found; drives=@(Get-Drives $vm $true) }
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
func scriptRCTMatch(vm string, paths, ids, driveIDs []string) string {
	return prelude + wmiPrelude + psVM(vm) + `$ims = Get-WmiObject -Namespace $ns -Class Msvm_ImageManagementService
$ids = @(` + psStrings(ids) + `)
$dids = @(` + psStrings(driveIDs) + `)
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
  $k = $place[([string]$p).ToLower()]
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

// scriptRCTChanges asks what was written to the file path since the RCT id
// limit, over the whole size, in as many calls as Hyper-V needs
// (ProcessedByteLength says how far each got). The argument list is filled
// by name, so that both documented forms of the method (with and without
// TargetSnapshotId) are called correctly.
func scriptRCTChanges(path, limit string, size int64) string {
	return prelude + wmiPrelude + `$ims = Get-WmiObject -Namespace $ns -Class Msvm_ImageManagementService
$size = [uint64]` + strconv.FormatInt(size, 10) + `
$off = [uint64]0; $offs = @(); $lens = @(); $calls = 0
while($off -lt $size){
  $in = $ims.GetMethodParameters('GetVirtualDiskChanges')
  $in.Path = ` + psQuote(path) + `
  $in.LimitId = ` + psQuote(limit) + `
  $in.ByteOffset = $off
  $in.ByteLength = $size - $off
  $r = $ims.InvokeMethod('GetVirtualDiskChanges', $in, $null)
  if($r.ReturnValue -ne 0){ throw ('GetVirtualDiskChanges failed with code ' + [string]$r.ReturnValue) }
  $calls++
  $offs += @($r.ChangedByteOffsets | ForEach-Object { [string]$_ })
  $lens += @($r.ChangedByteLengths | ForEach-Object { [string]$_ })
  $done = [uint64]$r.ProcessedByteLength
  if($done -eq 0){ break }
  $off += $done
}
Out-Json @{ offsets=$offs; lengths=$lens; processed=[string]$off; calls=$calls }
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

// psQuote is a single-quoted PowerShell string.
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
	c := d.s.c
	l, err := c.ledgerLoad(d.s.vm, d.s.job)
	if err != nil {
		return nil, err
	}
	var e *rctEntry
	if l != nil {
		for i := range l.Entries {
			if strings.EqualFold(l.Entries[i].Checkpoint, cp) {
				e = &l.Entries[i]
			}
		}
	}
	if e == nil {
		return nil, fmt.Errorf("no reference point is on record for the last pass (checkpoint %s): it was not converted, was removed, or this host's record was lost", cp)
	}
	rd, ok := e.Disks[slot]
	if !ok || rd.RCT == "" {
		return nil, fmt.Errorf("Hyper-V gave no change tracking id for disk %s at the last pass", slot)
	}
	size := d.info.Size
	if rd.Size != size {
		return nil, fmt.Errorf("disk %s was %d bytes at the last pass and is %d bytes now", slot, rd.Size, size)
	}
	var r psRCTChanges
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.CallTimeout)
	defer cancel()
	if err := c.run(ctx, d.s.tl, "rct-changes", scriptRCTChanges(d.file, rd.RCT, size), &r); err != nil {
		return nil, err
	}
	return rctExtents(r, size)
}

// rctExtents checks Hyper-V's answer and turns it into extents: the lists
// pair up, every area lies inside the disk, and the answer covers the
// whole disk.
func rctExtents(r psRCTChanges, size int64) ([]transfer.Extent, error) {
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

var _ transfer.ChangeTracker = (*Disk)(nil)

// ---------------------------------------------------------------------------
// After the pass.

// convertOwn turns this pass's recovery checkpoint into a reference point,
// waits for the merge like a removal, records it and destroys this job's
// older reference points. When the conversion fails the checkpoint is
// removed as usual: nothing is left behind, the next pass compares
// everything.
func (s *Session) convertOwn(ctx context.Context) error {
	c := s.c
	if s.CheckpointID == "" {
		return s.removeOwn(ctx)
	}
	if s.nothing {
		// Not "copied nothing": also said of a copy stopped after it had
		// sent data (the lab, release 144: 6 MiB sent).
		s.tl.Event(trace.Info, "source.refpoint", "this copy did not finish (refused, stopped, paused or failed): its checkpoint is removed, not kept as a reference point; the reference point of the last good copy stays, and the next copy reads what was written since that one", nil)
		return s.removeOwn(ctx)
	}
	if c.dropRequested(s.vm) {
		s.tl.Event(trace.Info, "source.refpoint", "this VM's reader was detached: the checkpoint is removed, not kept as a reference point", nil)
		err := s.removeOwn(ctx)
		c.dropVM(ctx, s.tl, s.vm, "")
		return err
	}
	var paths, slots []string
	for _, d := range s.disks {
		paths = append(paths, d.file)
		slots = append(slots, d.slot)
	}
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
		s.tl.Event(trace.Warn, "source.refpoint", fmt.Sprintf("the checkpoint could not be kept as a reference point (%v): it is removed; the next copy compares the whole disks", err), nil)
		return s.removeOwn(ctx)
	}
	// The conversion merges the differencing files like a removal.
	merged, err := c.waitMergedState(ctx, s.tl, s.vm, s.CheckpointID, s.before, s.diffs, sent)
	if err != nil {
		s.tl.Event(trace.Warn, "source.refpoint", "reference point made, but the merge could not be followed: "+err.Error(), nil)
	}
	// Which id is which disk's: asked when the files are at rest.
	asked := false
	if merged && err == nil && len(r.IDs) > 0 {
		var mr psRCTConvert
		if merr := c.run(ctx, s.tl, "rct-match", scriptRCTMatch(s.vm, paths, r.IDs, r.DriveIDs), &mr); merr != nil {
			s.tl.Event(trace.Warn, "source.refpoint", "Hyper-V's change tracking ids could not be asked about: "+merr.Error(), nil)
		} else {
			r.Disks, asked = mr.Disks, true
			byDrive := 0
			for _, x := range mr.Disks {
				if x.By == "drive" {
					byDrive++
				}
			}
			s.tl.Event(trace.Debug, "source.refpoint", fmt.Sprintf("change tracking ids: %d of %d disk(s) got the id the reference point names for their drive; for the others every id was asked about", byDrive, len(mr.Disks)), trace.F{"by_drive": byDrive, "disks": len(mr.Disks), "ids": len(r.IDs), "drive_ids": len(r.DriveIDs)})
		}
	} else if len(r.IDs) > 0 {
		s.tl.Event(trace.Info, "source.refpoint", "the checkpoint's file is not merged yet: the change tracking ids are not asked about now (it would open the disk files); the next copy compares the disks whole", nil)
	}
	e := rctEntry{Checkpoint: s.CheckpointID, RefPoint: r.RefPoint, Made: time.Now().UTC(), Disks: map[string]rctDisk{}}
	var missing []string
	for i, d := range s.disks {
		rd := rctDisk{Size: d.info.Size, Path: d.file}
		for _, x := range r.Disks {
			if strings.EqualFold(x.Path, d.file) {
				rd.RCT = x.RCT
			}
		}
		if rd.RCT == "" {
			missing = append(missing, slots[i])
		}
		e.Disks[slots[i]] = rd
	}
	if len(missing) > 0 && asked {
		// Only when they were asked about: a pass that did not ask has
		// said why, one line above.
		s.tl.Event(trace.Warn, "source.refpoint", fmt.Sprintf("Hyper-V's change tracking ids could not be matched to disk(s) %s: the next copy compares those disks whole", strings.Join(missing, ", ")), trace.F{"ids": len(r.IDs)})
	}
	name := ledgerName(s.vm, s.job)
	c.led.mu.Lock()
	l, lerr := c.ledgerLoadLocked(name)
	if l == nil {
		l = &rctLedger{VM: s.vm, Job: s.job}
	}
	l.VMName = s.vmName
	l.Entries = append(l.Entries, e)
	var old []rctEntry
	if len(l.Entries) > rctKeep {
		old = append(old, l.Entries[:len(l.Entries)-rctKeep]...)
		l.Entries = append([]rctEntry(nil), l.Entries[len(l.Entries)-rctKeep:]...)
	}
	if lerr == nil {
		lerr = c.ledgerSaveLocked(l, name)
	}
	c.led.mu.Unlock()
	if lerr != nil {
		// Without the record the reference point could not be found again
		// (nor removed later): give it back now.
		s.tl.Event(trace.Warn, "source.refpoint", "the record of reference points could not be written ("+lerr.Error()+"): the new one is removed; the next copy compares the whole disks", nil)
		c.destroyRefPoint(ctx, s.tl, r.RefPoint)
		return nil
	}
	after := "the next copy reads only what is written from now on"
	if len(missing) == len(s.disks) && len(missing) > 0 {
		// Said one line above why (the ids were not asked about, or none
		// matched): this line must not promise the opposite.
		after = "the copy after the next one reads only what is written (the next one compares the disks whole, see above)"
	} else if len(missing) > 0 {
		after = "the next copy reads only what is written on the disks whose ids are known, and compares the others whole"
	}
	s.tl.Event(trace.Info, "source.refpoint", fmt.Sprintf("checkpoint kept as reference point %s: %s", r.RefPoint, after), trace.F{"ref_point": r.RefPoint})
	var kept []rctEntry
	for _, o := range old {
		if err := c.destroyRefPoint(ctx, s.tl, o.RefPoint); err != nil {
			kept = append(kept, o)
		}
	}
	if len(kept) > 0 {
		// Kept on record so that the next pass, a detach or the host check
		// tries again.
		c.led.mu.Lock()
		if l, _ := c.ledgerLoadLocked(name); l != nil {
			l.Entries = append(kept, l.Entries...)
			c.ledgerSaveLocked(l, name)
		}
		c.led.mu.Unlock()
	}
	return nil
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
		n := c.dropVM(ctx, c.tl(), vm, "")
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
	return c.dropVM(ctx, c.tl().With(job, 0), vm, job)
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
			out = append(out, RefPoint{VM: l.VM, VMName: l.VMName, Job: l.Job, ID: e.RefPoint, Made: e.Made})
		}
	}
	return out, nil
}

// DropAll destroys every reference point on record (hcimig is removed from
// the host); returns how many are left.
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
	return left
}
