package hyperv

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/transfer"
)

// scriptSelfCheck reports what the host agent needs: the Windows and
// PowerShell versions, the Hyper-V module, whether this process may
// manage Hyper-V (elevated, or a member of Hyper-V Administrators), the
// VM list, whether checkpoints can be taken (the cmdlet and the right to
// use it: nothing is created) and the free space where checkpoints go.
func scriptSelfCheck() string {
	return prelude + `$r = @{}
try { $os = Get-WmiObject Win32_OperatingSystem; $r.os=[string]$os.Caption; $r.os_version=[string]$os.Version; $r.build=[string]$os.BuildNumber } catch { $r.os_error=[string]$_.Exception.Message }
try { $r.ubr=[string](Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion').UBR } catch {}
$r.ps_version=[string]$PSVersionTable.PSVersion
$r.module=[bool](Get-Module -ListAvailable -Name Hyper-V)
$p = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
$r.elevated=[bool]$p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$r.hv_admin=$false; try { $r.hv_admin=[bool]$p.IsInRole((New-Object Security.Principal.SecurityIdentifier('S-1-5-32-578'))) } catch {}
$r.checkpoint_cmd=[bool](Get-Command Checkpoint-VM -ErrorAction SilentlyContinue)
$paths = @()
$names = @{}
try { $vms=@(Get-VM); $r.vms=$vms.Count; foreach($v in $vms){ $names[([string]$v.Id).ToUpper()] = [string]$v.Name; if($v.SnapshotFileLocation){ $paths += [string]$v.SnapshotFileLocation } } } catch { $r.vms_error=[string]$_.Exception.Message }
try { $r.refpoints = @(Get-WmiObject -Namespace 'root\virtualization\v2' -Class Msvm_VirtualSystemReferencePoint | Where-Object { [string]$_.ElementName -like 'hcimig-*' } | ForEach-Object { @{ id=[string]$_.InstanceID; name=[string]$_.ElementName; vm=[string]$_.VirtualSystemIdentifier; vm_name=[string]$names[([string]$_.VirtualSystemIdentifier).ToUpper()] } }); $r.refpoints_asked=$true } catch { $r.refpoints_error=[string]$_.Exception.Message }
try { ` + ownCheckpointsPS + `$r.checkpoints = $cps } catch {}
try { $paths += [string](Get-VMHost).VirtualHardDiskPath } catch {}
$sp = @(); $seen = @{}
foreach($x in $paths){
  try { $root=[IO.Path]::GetPathRoot($x) } catch { continue }
  if(-not $root -or $seen[$root]){ continue }; $seen[$root]=1
  try { $d = New-Object IO.DriveInfo($root); $sp += @{ path=$root; free=[int64]$d.AvailableFreeSpace } } catch { $sp += @{ path=$root; error=[string]$_.Exception.Message } }
}
$r.space=$sp
Out-Json $r
`
}

type psSelf struct {
	OS            string `json:"os"`
	OSVersion     string `json:"os_version"`
	Build         string `json:"build"`
	UBR           string `json:"ubr"` // the last number of the build: which monthly update is installed
	OSError       string `json:"os_error"`
	PSVersion     string `json:"ps_version"`
	Module        flag   `json:"module"`
	Elevated      flag   `json:"elevated"`
	HVAdmin       flag   `json:"hv_admin"`
	CheckpointCmd flag   `json:"checkpoint_cmd"`
	VMs           num    `json:"vms"`
	VMsError      string `json:"vms_error"`
	Space         list[struct {
		Path  string `json:"path"`
		Free  num    `json:"free"`
		Error string `json:"error"`
	}] `json:"space"`
	// The reference points Hyper-V has whose name starts with hcimig-
	// (refpoints_asked: the list was read; refpoints_error: why not).
	RefPoints list[struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		VM     string `json:"vm"`
		VMName string `json:"vm_name"`
	}] `json:"refpoints"`
	RefPointsAsked flag `json:"refpoints_asked"`
	// hcimig's checkpoints and the recovery checkpoints of others.
	Checkpoints    list[psOwnCheckpoint] `json:"checkpoints"`
	RefPointsError string                `json:"refpoints_error"`
}

// SelfCheck checks, read-only, what the host agent needs on this Hyper-V
// host. Nothing is created: whether a checkpoint can be taken is judged
// from the cmdlet and the rights (a real checkpoint is taken by the first
// copy of a running VM). The route was run on Windows Server 2022; another
// Windows version is said to be not tested (a warning, never a failure).
func (c *Client) SelfCheck(ctx context.Context, target string) *compat.Report {
	rn := compat.NewRunner("hyperv", target, false, c.tl())
	r := rn.R
	r.Product = "Windows Hyper-V"
	var s *psSelf
	rn.Run(compat.Spec{ID: "powershell", Title: "PowerShell answers", Core: true,
		Blocks: "nothing can be read on this host",
		Fix:    "run the hcimig host agent on the Hyper-V host itself, in a PowerShell window opened with Run as administrator",
		// The host agent is there, and Hyper-V does not answer it (a real host
		// whose disk driver hung, 2026-12-26).
		Late: "look at this host in Hyper-V Manager. If its VMs are not shown there either, Hyper-V itself hangs: look for disk errors in the host's System log. If they are shown, check again in a few minutes"},
		func(ck *compat.Check) error {
			var x psSelf
			if err := c.run(ctx, nil, "selfcheck", scriptSelfCheck(), &x); err != nil {
				return err
			}
			s = &x
			ck.Detail = "Windows PowerShell " + x.PSVersion
			if maj, _ := strconv.Atoi(strings.SplitN(x.PSVersion, ".", 2)[0]); maj > 0 && maj < 3 {
				ck.Detail += ": version 3.0 or later is needed (ConvertTo-Json)"
				ck.Fix = "install Windows Management Framework 3.0 or later"
				return fmt.Errorf("PowerShell too old")
			}
			return nil
		})
	skip := func(sp compat.Spec) bool {
		if s == nil {
			rn.Skip(sp, "PowerShell did not answer")
			return true
		}
		return false
	}
	vs := compat.Spec{ID: "version", Title: "Windows version"}
	if !skip(vs) {
		r.Version = s.Build
		r.About = strings.TrimSpace("Hyper-V on " + s.OS)
		rn.Run(vs, func(ck *compat.Check) error {
			*ck = r.VersionCheck("hyperv")
			ck.Detail = strings.TrimSpace(s.OS + " " + s.OSVersion)
			if s.UBR != "" {
				ck.Detail += "." + s.UBR
			}
			if !r.Tested {
				// In Windows' own names: the list holds build numbers.
				ck.Detail += ": not tested with this Windows version (tested: Windows Server 2022)"
			}
			if s.OSError != "" {
				ck.Detail = "could not read the Windows version: " + s.OSError
			}
			return nil
		})
	}
	ms := compat.Spec{ID: "hyperv-module", Title: "Hyper-V PowerShell module", Core: true,
		Blocks: "VMs cannot be listed or read on this host",
		Fix:    "add the Hyper-V Module for Windows PowerShell (Server Manager > Add Roles and Features > Remote Server Administration Tools > Hyper-V Module)"}
	if !skip(ms) {
		rn.Run(ms, func(ck *compat.Check) error {
			if !bool(s.Module) {
				return fmt.Errorf("the Hyper-V module is not installed")
			}
			ck.Detail = "installed"
			return nil
		})
	}
	es := compat.Spec{ID: "elevated", Title: "Allowed to manage Hyper-V", Core: true,
		Blocks: "VMs cannot be listed, checkpointed or read",
		Fix:    "start the host agent from a PowerShell window opened with Run as administrator (or as a member of Hyper-V Administrators)"}
	if !skip(es) {
		rn.Run(es, func(ck *compat.Check) error {
			switch {
			case bool(s.Elevated):
				ck.Detail = "running as administrator"
			case bool(s.HVAdmin):
				ck.Detail = "member of Hyper-V Administrators"
			default:
				return fmt.Errorf("not running as administrator and not a member of Hyper-V Administrators")
			}
			return nil
		})
	}
	ls := compat.Spec{ID: "list-vms", Title: "List the VMs", Core: true, Needs: []string{compat.NeedList},
		Blocks: "no VM can be picked on this host", Fix: "run the host agent as administrator on the Hyper-V host"}
	if !skip(ls) {
		rn.Run(ls, func(ck *compat.Check) error {
			if s.VMsError != "" {
				return fmt.Errorf("%s", psError(s.VMsError))
			}
			ck.Detail = fmt.Sprintf("%d VM(s)", int64(s.VMs))
			return nil
		})
	}
	cs := compat.Spec{ID: "checkpoint", Title: "Checkpoints can be taken", Needs: []string{compat.NeedLive},
		Blocks: "running VMs cannot be copied (a copy takes a checkpoint); VMs that are off still work",
		Fix:    "run the host agent as administrator; Checkpoint-VM comes with the Hyper-V module"}
	if !skip(cs) {
		rn.Run(cs, func(ck *compat.Check) error {
			if !bool(s.CheckpointCmd) {
				return fmt.Errorf("the Checkpoint-VM cmdlet is missing")
			}
			if !bool(s.Elevated) && !bool(s.HVAdmin) {
				return fmt.Errorf("not allowed to manage Hyper-V")
			}
			ck.Detail = "Checkpoint-VM is available and allowed (checked without taking one)"
			return nil
		})
	}
	ss := compat.Spec{ID: "checkpoint-space", Title: "Free space where checkpoints go"}
	if !skip(ss) {
		rn.Run(ss, func(ck *compat.Check) error {
			if len(s.Space) == 0 {
				ck.Status, ck.Detail = compat.Skip, "no checkpoint location found"
				return nil
			}
			var parts []string
			low := false
			for _, p := range s.Space {
				if p.Error != "" {
					parts = append(parts, p.Path+": unknown ("+psError(p.Error)+")")
					continue
				}
				gb := float64(p.Free) / (1 << 30)
				parts = append(parts, fmt.Sprintf("%s %.0f GB free", p.Path, gb))
				if gb < 10 {
					low = true
				}
			}
			ck.Detail = strings.Join(parts, ", ")
			if low {
				ck.Status = compat.Warn
				ck.Fix = "a checkpoint grows with what the VM writes during a copy; free space there or copy the VM while it is off"
			}
			return nil
		})
	}
	rs := compat.Spec{ID: "reference-points", Title: "Reference points kept by hcimig"}
	rn.Run(rs, func(ck *compat.Check) error {
		rps, err := c.RefPoints()
		if err != nil {
			ck.Status, ck.Detail = compat.Warn, "the record of reference points cannot be read: "+err.Error()
			return nil
		}
		// Hyper-V's own list: points with hcimig's mark that the record
		// does not hold (left over from an earlier copy or job).
		var leftLine, leftFix string
		if s != nil && bool(s.RefPointsAsked) {
			var hv []hvRefPoint
			for _, x := range s.RefPoints {
				hv = append(hv, hvRefPoint{ID: x.ID, Name: x.Name, VM: x.VM, VMName: x.VMName})
			}
			if lo, lerr := c.leftOversOf(hv); lerr == nil && len(lo) > 0 {
				leftLine = leftOverWords(lo)
				leftFix = "remove them now with: hcimig ctl check <this host's connection> --remove-left-over (only reference points named by hcimig are removed; those of other products stay), or they go when hcimig is removed from this host"
			}
		} else if s != nil && s.RefPointsError != "" {
			leftLine = "Hyper-V could not be asked for reference points left over from an earlier copy or job: " + s.RefPointsError
		}
		if len(rps) == 0 {
			ck.Detail = "none"
			if leftLine != "" {
				ck.Status, ck.Detail, ck.Fix = compat.Warn, "none kept. "+leftLine, leftFix
			}
			return nil
		}
		var parts, unParts []string
		old := false
		for _, p := range rps {
			n := p.VMName
			if n == "" {
				n = p.VM
			}
			if p.Unfinished != "" {
				var reach []string
				slots := make([]string, 0, len(p.Reach))
				for s := range p.Reach {
					slots = append(slots, s)
				}
				sort.Strings(slots)
				for _, s := range slots {
					reach = append(reach, fmt.Sprintf("disk %s at %s", s, transfer.Human(p.Reach[s])))
				}
				unParts = append(unParts, fmt.Sprintf("%s (job %s, %s, a copy %s part way; last block compared: %s)", n, p.Job, p.Made.UTC().Format("2006-01-02 15:04 UTC"), p.Unfinished, strings.Join(reach, ", ")))
			} else {
				parts = append(parts, fmt.Sprintf("%s (job %s, %s)", n, p.Job, p.Made.UTC().Format("2006-01-02 15:04 UTC")))
			}
			old = old || time.Since(p.Made) > refPointOld
		}
		var said []string
		if len(parts) > 0 {
			said = append(said, fmt.Sprintf("%d kept so that the next copy reads only what was written: %s", len(parts), strings.Join(parts, "; ")))
		}
		if len(unParts) > 0 {
			said = append(said, fmt.Sprintf("%d of a copy that did not finish (paused, stopped or broken off), kept so that the next copy goes on from it (not a good copy: the next good copy removes it): %s", len(unParts), strings.Join(unParts, "; ")))
		}
		if leftLine != "" {
			said = append(said, leftLine)
		}
		ck.Detail = strings.Join(said, ". ")
		var fixes []string
		if old {
			fixes = append(fixes, "a reference point older than 14 days may be left behind: remove its machine in the console (its reference points go with it), or remove hcimig from this host")
		}
		if leftFix != "" {
			fixes = append(fixes, "for those left over: "+leftFix)
		}
		if old || leftLine != "" {
			ck.Status = compat.Warn
			ck.Fix = strings.Join(fixes, "; ")
		}
		return nil
	})
	if s != nil {
		// A line only when there is one to do something about.
		if left := c.leftOf(s.Checkpoints, false); len(left) > 0 {
			rn.Run(compat.Spec{ID: "left-checkpoints", Title: "Checkpoints left by hcimig"}, func(ck *compat.Check) error {
				ck.Status = compat.Warn
				ck.Detail, ck.Fix = leftCheckpointWords(left)
				return nil
			})
		}
	}
	return rn.Done()
}

// leftOverWords: "left over from an earlier copy or job: 3 reference points
// on VM a (jobs x, y), 1 on VM b (job z), not in hcimig's record".
func leftOverWords(lo []LeftOver) string {
	type vmLeft struct {
		n    int
		jobs []string
	}
	by := map[string]*vmLeft{}
	var order []string
	for _, p := range lo {
		n := p.VMName
		if n == "" {
			n = p.VM
		}
		v := by[n]
		if v == nil {
			v = &vmLeft{}
			by[n] = v
			order = append(order, n)
		}
		v.n++
		seen := false
		for _, j := range v.jobs {
			seen = seen || j == p.Job
		}
		if !seen {
			v.jobs = append(v.jobs, p.Job)
		}
	}
	var parts []string
	for i, n := range order {
		v := by[n]
		what := fmt.Sprint(v.n)
		if i == 0 {
			what += map[bool]string{true: " reference point", false: " reference points"}[v.n == 1]
		}
		jw := "job"
		if len(v.jobs) > 1 {
			jw = "jobs"
		}
		parts = append(parts, fmt.Sprintf("%s on VM %s (%s %s)", what, n, jw, strings.Join(v.jobs, ", ")))
	}
	return "left over from an earlier copy or job: " + strings.Join(parts, ", ") + ", not in hcimig's record"
}

// refPointOld: a reference point this old is listed as possibly left behind.
const refPointOld = 14 * 24 * time.Hour
