package hyperv

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"

	"hcimig/internal/transfer"
)

// Runner runs one PowerShell script on the Hyper-V host and returns what it
// wrote to standard output. op is a short name of the operation ("list",
// "inventory", "checkpoint", ...) used in the trail and by test fakes. All
// PowerShell of this package goes through one Runner, so tests replace it.
type Runner interface {
	Run(ctx context.Context, op, script string) ([]byte, error)
}

// RunnerFunc adapts a function to Runner.
type RunnerFunc func(ctx context.Context, op, script string) ([]byte, error)

// Run calls f.
func (f RunnerFunc) Run(ctx context.Context, op, script string) ([]byte, error) {
	return f(ctx, op, script)
}

// PowerShell runs scripts with the Windows PowerShell of this machine:
// powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass
// -EncodedCommand <UTF-16LE base64>, which avoids every quoting problem.
type PowerShell struct {
	Exe string // default powershell.exe
}

// Run implements Runner.
func (p PowerShell) Run(ctx context.Context, op, script string) ([]byte, error) {
	if runtime.GOOS != "windows" {
		return nil, errors.New("Hyper-V is read through PowerShell on the Hyper-V host itself: run hcimig there (Windows)")
	}
	exe := p.Exe
	if exe == "" {
		exe = "powershell.exe"
	}
	cmd := exec.CommandContext(ctx, exe, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", EncodeCommand(script))
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		return out.Bytes(), fmt.Errorf("%v: %s", err, psError(msg))
	}
	return out.Bytes(), nil
}

// EncodeCommand is the -EncodedCommand form of a script.
func EncodeCommand(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, c := range u {
		b[i*2], b[i*2+1] = byte(c), byte(c>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

var psNoise = regexp.MustCompile(`(?m)^\s*(\+ |At line:|CategoryInfo|FullyQualifiedErrorId|\+ ~).*$`)

var (
	clixmlErr = regexp.MustCompile(`(?s)<S S="(?:Error|error)">(.*?)</S>`)
	clixmlTag = regexp.MustCompile(`(?s)<[^>]*>`)
	clixmlEsc = regexp.MustCompile(`_x([0-9A-Fa-f]{4})_`)
	xmlEnts   = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&amp;", "&")
)

// unCLIXML turns what PowerShell writes to stderr when it is not a console
// ("#< CLIXML <Objs ...><S S="Error">text_x000D__x000A_</S>...") back into
// the text of its error lines. Anything else is returned as it is.
func unCLIXML(s string) string {
	i := strings.Index(s, "#< CLIXML")
	if i < 0 {
		return s
	}
	head, x := s[:i], s[i+len("#< CLIXML"):]
	var parts []string
	for _, m := range clixmlErr.FindAllStringSubmatch(x, -1) {
		parts = append(parts, m[1])
	}
	t := strings.Join(parts, "")
	if len(parts) == 0 {
		t = clixmlTag.ReplaceAllString(x, " ")
	}
	t = clixmlEsc.ReplaceAllStringFunc(t, func(e string) string {
		n, err := strconv.ParseUint(e[2:6], 16, 32)
		if err != nil {
			return e
		}
		return string(rune(n))
	})
	return head + xmlEnts.Replace(t)
}

// psError keeps the message of a PowerShell error record and drops the
// position lines, capped in length.
func psError(s string) string {
	s = unCLIXML(s)
	s = psNoise.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 600 {
		s = s[:600] + "..."
	}
	if s == "" {
		s = "PowerShell failed without a message"
	}
	return s
}

// prelude starts every script: stop at the first error, and Out-Json, which
// writes JSON with every non-ASCII character escaped so the console code page
// cannot mangle VM names (Thai names arrive intact).
const prelude = `$ErrorActionPreference='Stop'
$ProgressPreference='SilentlyContinue'
function Out-Json($o){ $j = $o | ConvertTo-Json -Depth 8 -Compress; [regex]::Replace($j, '[^\x00-\x7F]', { param($m) '\u{0:x4}' -f [int][char]$m.Value }) }
`

var guidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsGUID reports whether s looks like a Hyper-V id. Only such ids, and
// names this package makes itself, are ever put into a script.
func IsGUID(s string) bool { return guidRE.MatchString(s) }

var safeName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// ownerPS: the other node of this host's cluster that runs a VM now; empty
// when the VM is no role of a cluster, or this node has it.
const ownerPS = `function Get-Owner($id){
  $o = ''; try { $o = [string](Get-ClusterGroup -VMId $id -ErrorAction Stop).OwnerNode } catch {}
  if($o -and @([string]$env:COMPUTERNAME, [Net.Dns]::GetHostName()) -notcontains $o){ $o } else { '' }
}
`

// psVM selects one VM by its id ($vm). One that its cluster runs on another
// node now is said to be there: Hyper-V's own words are only that it was
// unable to find a virtual machine.
func psVM(id string) string {
	return ownerPS + `$vm = Get-VM -Id '` + id + `' -ErrorAction SilentlyContinue
if(-not $vm){
  $o = Get-Owner '` + id + `'
  if($o){ throw ('the VM ` + transfer.MovedText + `: its cluster runs it on ' + $o + ' now') }
  $vm = Get-VM -Id '` + id + `'
}
`
}

func scriptOwner(id string) string {
	return prelude + ownerPS + `Out-Json @{ owner=[string](Get-Owner '` + id + `') }
`
}

// drivesPS writes the hard disk drives of $vm as $drv: controller slot,
// path, pass-through disk number, shared flag; and with $vhd set, the
// virtual disk facts from Get-VHD.
const drivesPS = `function Get-Drives($vm, $vhd){
  $r = @()
  foreach($x in @(Get-VMHardDiskDrive -VM $vm)){
    $h = @{ ct=[string]$x.ControllerType; cn=[int]$x.ControllerNumber; cl=[int]$x.ControllerLocation; path=[string]$x.Path; disknum=$x.DiskNumber; shared=[bool]$x.SupportPersistentReservations }
    if($vhd -and $x.Path -and $x.DiskNumber -eq $null){
      $h.exists = [bool](Test-Path -LiteralPath $x.Path)
      try { $v = Get-VHD -Path $x.Path; $h.size=[int64]$v.Size; $h.format=[string]$v.VhdFormat; $h.type=[string]$v.VhdType; $h.parent=[string]$v.ParentPath; $h.lss=[int]$v.LogicalSectorSize }
      catch { $h.vhd_error = [string]$_.Exception.Message }
      if($v -and -not $h.vhd_error){
        try {
          $b = $v; $n = 0
          while($b.ParentPath -and $n -lt 64){ $b = Get-VHD -Path $b.ParentPath; $n++ }
          if(-not $b.ParentPath){ $h.base=[string]$b.Path; $h.base_id=[string]$b.DiskIdentifier }
        } catch {}
      }
    }
    $r += $h
  }
  $r
}
function Get-Ops($vm){
  $r = @()
  try { $r += @((Get-WmiObject -Namespace 'root\virtualization\v2' -Class Msvm_ComputerSystem -Filter ("Name='" + [string]$vm.Id + "'")).OperationalStatus | ForEach-Object { [string]$_ }) } catch {}
  try { $r += @($vm.OperationalStatus | ForEach-Object { [string]$_ }) } catch {}
  $r
}
function Get-Checkpoints($vm){
  $r = @()
  foreach($c in @(Get-VMSnapshot -VM $vm -ErrorAction SilentlyContinue)){
    $hd = @(); foreach($x in @($c.HardDrives)){ $hd += @{ ct=[string]$x.ControllerType; cn=[int]$x.ControllerNumber; cl=[int]$x.ControllerLocation; path=[string]$x.Path } }
    $r += @{ id=[string]$c.Id; name=[string]$c.Name; type=[string]$c.SnapshotType; created=$c.CreationTime.ToUniversalTime().ToString('o'); drives=$hd }
  }
  $r
}
`

// fcPS: Get-FC says whether a VM has a virtual Fibre Channel adapter. The disks
// it reaches through one are on a SAN and are in no list of Hyper-V's. (A
// Hyper-V without the cmdlet, on Windows 10 or 11, has no such adapter.)
const fcPS = `function Get-FC($vm){ try { return [bool](@(Get-VMFibreChannelHba -VM $vm -ErrorAction Stop).Count) } catch { return $false } }
`

func scriptList() string {
	return prelude + fcPS + guestPS + `$out = @()
foreach($vm in @(Get-VM)){
  $d = @(Get-VMHardDiskDrive -VM $vm -ErrorAction SilentlyContinue)
  $sz = [int64]0; $notes = @()
  foreach($x in $d){
    if($x.DiskNumber -ne $null){ $notes += 'passthrough' }
    elseif($x.SupportPersistentReservations -or ([string]$x.Path) -like '*.vhds'){ $notes += 'shared' }
    elseif($x.Path){ try { $sz += (Get-VHD -Path $x.Path).Size } catch {} }
  }
  if(Get-FC $vm){ $notes += 'fc' }
  $cp = @(Get-VMSnapshot -VM $vm -ErrorAction SilentlyContinue).Count
  $out += @{ id=[string]$vm.Id; name=[string]$vm.Name; state=[string]$vm.State; generation=[int]$vm.Generation; cpus=[int]$vm.ProcessorCount; memory=[int64]$vm.MemoryStartup; dynamic_memory=[bool]$vm.DynamicMemoryEnabled; memory_assigned=[int64]$vm.MemoryAssigned; memory_demand=[int64]$vm.MemoryDemand; memory_maximum=[int64]$vm.MemoryMaximum; disks=$d.Count; disk_bytes=$sz; checkpoints=$cp; clustered=[bool]$vm.IsClustered; replication=[string]$vm.ReplicationState; replica_mode=[string]$vm.ReplicationMode; notes=$notes }
}
$os = ''; try { $os = [string](Get-WmiObject Win32_OperatingSystem).Caption } catch {}
Out-Json @{ host=[string]$env:COMPUTERNAME; os=$os; vms=$out; guests=@(Get-Guests '') }
`
}

func scriptInventory(id string) string {
	return prelude + drivesPS + fcPS + guestPS + psVM(id) + `$nics = @()
foreach($n in @(Get-VMNetworkAdapter -VM $vm)){
  $v = $null; try { $v = Get-VMNetworkAdapterVlan -VMNetworkAdapter $n } catch {}
  $mode = ''; $vlan = 0; if($v){ $mode=[string]$v.OperationMode; $vlan=[int]$v.AccessVlanId }
  $nics += @{ name=[string]$n.Name; mac=[string]$n.MacAddress; switch=[string]$n.SwitchName; vlan_mode=$mode; vlan=$vlan; legacy=[bool]$n.IsLegacy }
}
$fw = $null
if($vm.Generation -eq 2){
  $f = Get-VMFirmware -VM $vm; $bo = @()
  foreach($b in @($f.BootOrder)){
    $e = @{ type=[string]$b.BootType }; $dv = $b.Device
    if($dv -and $dv.ControllerType -ne $null){ $e.ct=[string]$dv.ControllerType; $e.cn=[int]$dv.ControllerNumber; $e.cl=[int]$dv.ControllerLocation; $e.path=[string]$dv.Path }
    $bo += $e
  }
  $fw = @{ secure_boot=[string]$f.SecureBoot; boot=$bo }
}
$cf = $false
if($vm.IsClustered){ try { $cf = 1 -eq [int](Get-ClusterResource -VMId $vm.Id | Where-Object { [string]$_.ResourceType -eq 'Virtual Machine' } | Get-ClusterParameter -Name ShutdownAction).Value } catch {} }
$tpm = ''
if($vm.Generation -eq 2){ try { $tpm = $(if((Get-VMSecurity -VM $vm -ErrorAction Stop).TpmEnabled){'on'}else{'off'}) } catch {} }
$os = ''; try { $os = [string](Get-WmiObject Win32_OperatingSystem).Caption } catch {}
Out-Json @{ id=[string]$vm.Id; name=[string]$vm.Name; state=[string]$vm.State; generation=[int]$vm.Generation; cpus=[int]$vm.ProcessorCount;
  memory=[int64]$vm.MemoryStartup; dynamic_memory=[bool]$vm.DynamicMemoryEnabled; clustered=[bool]$vm.IsClustered; auto_start=[string]$vm.AutomaticStartAction; cluster_restarts=$cf; replication=[string]$vm.ReplicationState;
  checkpoint_type=[string]$vm.CheckpointType; snapshot_path=[string]$vm.SnapshotFileLocation; memory_assigned=[int64]$vm.MemoryAssigned; memory_demand=[int64]$vm.MemoryDemand; memory_maximum=[int64]$vm.MemoryMaximum; version=[string]$vm.Version; path=[string]$vm.Path; host=[string]$env:COMPUTERNAME; host_os=$os;
  disks=@(Get-Drives $vm $true); fc=(Get-FC $vm); nics=$nics; firmware=$fw; tpm=$tpm; checkpoints=@(Get-Checkpoints $vm);
  guests=@(Get-Guests " WHERE SystemName='` + strings.ToUpper(id) + `'") }
`
}

// scriptCheckpoint takes a checkpoint named name and reports it, the
// warnings Hyper-V gave (a production checkpoint that fell back to a
// standard one says so there), and the drives with the parent of each new
// differencing file.
func scriptCheckpoint(id, name string) string {
	return prelude + drivesPS + psVM(id) + `$w = @()
$c = $null
try { $c = Checkpoint-VM -VM $vm -SnapshotName '` + name + `' -Passthru -WarningVariable w -WarningAction SilentlyContinue }
catch { Write-Error ([string]$_.Exception.Message) }
$found = @(Get-Checkpoints $vm | Where-Object { $_.name -eq '` + name + `' })
Out-Json @{ checkpoint_id=[string]$(if($c){$c.Id}else{''}); checkpoint_type=[string]$vm.CheckpointType; warnings=@($w | ForEach-Object { [string]$_ });
  found=$found; drives=@(Get-Drives $vm $true) }
`
}

// scriptRemove removes one checkpoint by id (and nothing else: no child
// checkpoints, no other names).
func scriptRemove(id, cpID string) string {
	return prelude + psVM(id) + `$c = @(Get-VMSnapshot -VM $vm -ErrorAction SilentlyContinue | Where-Object { [string]$_.Id -eq '` + cpID + `' })
if($c.Count -eq 0){ Out-Json @{ removed=$false; missing=$true }; exit 0 }
Remove-VMSnapshot -VMSnapshot $c[0] -Confirm:$false
Out-Json @{ removed=$true; missing=$false }
`
}

// scriptLook reports the power state, how long the VM has run (Uptime, 0
// when it is off) and its network adapters that are on a virtual switch.
// Nothing is changed (manager/srclook.go).
func scriptLook(id string) string {
	return prelude + psVM(id) + `$on = @()
foreach($n in @(Get-VMNetworkAdapter -VM $vm)){ if($n.SwitchName){ $on += ([string]$n.Name + ' (' + [string]$n.MacAddress + ') on virtual switch "' + [string]$n.SwitchName + '"') } }
Out-Json @{ state=[string]$vm.State; uptime_s=[int64]$vm.Uptime.TotalSeconds; cards_on=@($on) }
`
}

// scriptStatus reports power state, status text, drives and checkpoints.
func scriptStatus(id string) string {
	return prelude + drivesPS + psVM(id) + `Out-Json @{ state=[string]$vm.State; status=[string]$vm.Status; ops=@(Get-Ops $vm); drives=@(Get-Drives $vm $false); checkpoints=@(Get-Checkpoints $vm) }
`
}

// scriptStatusDisks is scriptStatus with each drive's file looked at
// (its parent): what the checkpoint asks again when Hyper-V changed the
// chain of files while it was taken.
func scriptStatusDisks(id string) string {
	return prelude + drivesPS + psVM(id) + `Out-Json @{ state=[string]$vm.State; status=[string]$vm.Status; drives=@(Get-Drives $vm $true); checkpoints=@(Get-Checkpoints $vm) }
`
}

// cmdletsOf names the cmdlets a script calls, for the trail (never the
// script itself).
var cmdletRE = regexp.MustCompile(`\b(Get|Checkpoint|Remove|Test|Set|Connect|Disconnect|Start|Stop)-(VM[A-Za-z]*|VHD|Path|WmiObject)\b`)

func cmdletsOf(script string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range cmdletRE.FindAllString(script, -1) {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

// autoStartMark stands in the line that scriptShutdown writes into a VM's
// notes; scriptStart finds the line by it.
const autoStartMark = "automatic start with the host was"

// scriptShutdown asks the guest to shut down through the integration
// services (Stop-VM without -TurnOff) and waits for it.
//
// A VM set to "always start this virtual machine automatically" starts at the
// next restart of its host, also when it was off: weeks after the cutover the
// old server would be back beside the new one, with its name and address. So
// that setting becomes "nothing", with a line in the VM's notes in the same
// call: it is never changed without saying what it was. scriptStart is the way
// back. The two other settings do not start a VM that was off.
func scriptShutdown(id string) string {
	return prelude + psVM(id) + `if([string]$vm.State -ne 'Off'){ Stop-VM -VM $vm -Force }
$vm = Get-VM -Id '` + id + `'
$auto = ''; $autoErr = ''
if([string]$vm.State -eq 'Off' -and [string]$vm.AutomaticStartAction -eq 'Start'){
  $old = [string]$vm.Notes; if($old){ $old += [Environment]::NewLine }
  $line = 'hcimig ' + (Get-Date -Format 'yyyy-MM-dd HH:mm') + ': migrated to Sangfor HCI and shut down. Its ` + autoStartMark + ` "always start" and is "nothing" now, so that it does not come back beside the new machine. To go back, start it and set the automatic start action to "always start" again.'
  try { Set-VM -VM $vm -AutomaticStartAction Nothing -Notes ($old + $line); $auto = 'nothing' } catch { $autoErr = [string]$_.Exception.Message }
}
Out-Json @{ state=[string]$vm.State; auto=$auto; auto_error=$autoErr }
`
}

// scriptStart starts a VM that is off: the way back for a source that was
// shut down for a cutover which then did not happen. A VM in any other
// state is left as it is and its state is returned. An automatic start that
// scriptShutdown took away (its line is in the VM's notes) is given back, and
// the line is taken out.
func scriptStart(id string) string {
	return prelude + psVM(id) + `$auto = ''; $autoErr = ''
if([string]$vm.State -eq 'Off'){
  $lines = @(([string]$vm.Notes) -split "\r?\n")
  $keep = @($lines | Where-Object { $_ -notlike 'hcimig *` + autoStartMark + `*' })
  if($keep.Count -lt $lines.Count){
    try {
      if([string]$vm.AutomaticStartAction -eq 'Nothing'){ Set-VM -VM $vm -AutomaticStartAction Start; $auto = 'start' }
      Set-VM -VM $vm -Notes ($keep -join [Environment]::NewLine)
    } catch { $autoErr = [string]$_.Exception.Message }
  }
}
if([string]$vm.State -eq 'Off'){ Start-VM -VM $vm }
$vm = Get-VM -Id '` + id + `'
Out-Json @{ state=[string]$vm.State; auto=$auto; auto_error=$autoErr }
`
}

// scriptDisconnect takes a VM off the network without stopping it. Hyper-V
// has no "connected" setting on a network adapter: disconnecting one removes
// its virtual switch. So the switch of every adapter is first written into
// the VM's notes (where a person looks when the VM must go back), and
// returned. The adapters themselves, their MAC addresses and VLAN settings
// are not changed.
//
// All of them or none: when Hyper-V refuses one (failed: which, and why), those
// that came off before it are connected again and the line goes out of the
// notes. was, and the line that then stays, name only those that are still off,
// because connecting them failed too. The one refused is looked at: it may have
// come off all the same.
func scriptDisconnect(id string) string {
	return prelude + psVM(id) + `$nics = @(Get-VMNetworkAdapter -VM $vm)
$was = @()
foreach($n in $nics){
  if($n.SwitchName){
    $vl = ''
    try { $v = Get-VMNetworkAdapterVlan -VMNetworkAdapter $n; if($v -and [string]$v.OperationMode -eq 'Access'){ $vl = [string]$v.AccessVlanId } } catch {}
    $was += @{ id=[string]$n.Id; name=[string]$n.Name; switch=[string]$n.SwitchName; mac=[string]$n.MacAddress; vlan=$vl }
  }
}
$noted = $false
$failed = ''
$head = 'hcimig ' + (Get-Date -Format 'yyyy-MM-dd HH:mm') + ': migrated to Sangfor HCI, network adapters disconnected. They were: '
function Get-Line($l){ $head + (@($l | ForEach-Object { $t = $_.name + ' (' + $_.mac + ') on virtual switch "' + $_.switch + '"'; if($_.vlan){ $t += ' VLAN ' + $_.vlan }; $t }) -join '; ') + '. To go back, connect each to the same virtual switch; if the guest still shows the adapter as disconnected, disconnect and connect it once more.' }
if($was.Count -gt 0){
  $line = Get-Line $was
  try { $old = [string]$vm.Notes; if($old){ $old += [Environment]::NewLine }; Set-VM -VM $vm -Notes ($old + $line); $noted = $true } catch {}
  $came = @()
  foreach($n in $nics){
    if(-not $n.SwitchName){ continue }
    $id = [string]$n.Id
    try { Disconnect-VMNetworkAdapter -VMNetworkAdapter $n; $came += $id } catch {
      $failed = [string]$n.Name + ' (' + [string]$n.MacAddress + '): ' + $_.Exception.Message
      try { foreach($x in @(Get-VMNetworkAdapter -VM (Get-VM -Id '` + id + `'))){ if([string]$x.Id -eq $id -and -not $x.SwitchName){ $came += $id } } } catch { $came += $id }
      break
    }
  }
  if($failed){
    $off = @()
    foreach($w in $was){
      if($came -notcontains $w.id){ continue }
      try { foreach($n in $nics){ if([string]$n.Id -eq $w.id){ Connect-VMNetworkAdapter -VMNetworkAdapter $n -SwitchName $w.switch } } }
      catch { $off += $w; $failed += '; ' + $w.name + ' (' + $w.mac + ') could not be connected to virtual switch "' + $w.switch + '" again: ' + $_.Exception.Message }
    }
    $was = $off
    if($noted){
      $now = @()
      if($off.Count -gt 0){ $now = @(Get-Line $off) }
      try {
        $keep = @(([string](Get-VM -Id '` + id + `').Notes) -split "\r?\n" | ForEach-Object { if($_ -eq $line){ $now } else { $_ } })
        Set-VM -VM $vm -Notes ($keep -join [Environment]::NewLine)
        $noted = $off.Count -gt 0
      } catch {}
    }
  }
}
Out-Json @{ was=@($was); noted=$noted; failed=$failed }
`
}

// scriptReconnect is the way back from scriptDisconnect when the cutover it
// was done for did not happen: each adapter it names, found by its own id,
// is connected to the virtual switch it was on. An adapter that is on a
// switch again (somebody connected it meanwhile) is left as it is; one that
// is gone, or a switch that is gone, is said and the rest go on. The line
// the disconnect wrote into the VM's notes is taken out again when it is
// still the last line and every adapter is back.
//
// Each adapter is connected, disconnected and connected again. Seen on a
// Windows Server 2022 host with a Windows Server 2022 guest (2026-12-10):
// after a checkpoint taken while the adapter was off its switch, which is
// what the final copy does, the first connect did not reach the guest in 6
// of 10 tries (host: connected; guest: media disconnected, for minutes),
// and a second disconnect and connect brought the link up in 6 of 6. The
// host cannot see the guest's link, so the second round is always made.
func scriptReconnect(id string, was []WasConnected) string {
	var want []string
	for _, w := range was {
		want = append(want, "@{ id="+psQuote(w.ID)+"; name="+psQuote(w.Name)+"; sw="+psQuote(w.Switch)+" }")
	}
	return prelude + psVM(id) + `$nics = @(Get-VMNetworkAdapter -VM $vm)
$want = @(` + strings.Join(want, ",") + `)
$done = @()
$failed = @()
foreach($w in $want){
  $n = $nics | Where-Object { [string]$_.Id -eq $w.id } | Select-Object -First 1
  if(-not $n){ $failed += ($w.name + ': this adapter is no longer on the VM'); continue }
  if($n.SwitchName){ continue }
  try {
    Connect-VMNetworkAdapter -VMNetworkAdapter $n -SwitchName $w.sw
    # Once more, off and on. A checkpoint taken while the adapter was off
    # its switch, as the final copy does, leaves the guest deaf to the next
    # connect: the host says connected, the guest's link stays down. A
    # second disconnect and connect reaches it (lab, 2026-12-10).
    Start-Sleep -Seconds 3
    Disconnect-VMNetworkAdapter -VMNetworkAdapter $n
    Start-Sleep -Seconds 2
    Connect-VMNetworkAdapter -VMNetworkAdapter $n -SwitchName $w.sw
    $done += ([string]$n.Name + ' on virtual switch "' + $w.sw + '"')
  } catch { $failed += ([string]$n.Name + ' to virtual switch "' + $w.sw + '": ' + $_.Exception.Message) }
}
$noted = $false
if($failed.Count -eq 0){
  try {
    $lines = @(([string]$vm.Notes) -split "\r?\n")
    if($lines.Count -gt 0 -and $lines[$lines.Count-1] -like 'hcimig *network adapters disconnected*'){
      $keep = @()
      if($lines.Count -gt 1){ $keep = @($lines[0..($lines.Count-2)]) }
      Set-VM -VM $vm -Notes ($keep -join [Environment]::NewLine)
      $noted = $true
    }
  } catch {}
}
Out-Json @{ done=@($done); failed=@($failed); noted=$noted }
`
}
