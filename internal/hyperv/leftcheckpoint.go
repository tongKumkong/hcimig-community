package hyperv

// Checkpoints of hcimig's that no running copy holds: a reader was ended by
// force, or the VM went to another node of its cluster while it was read. They
// grow with everything the VM writes, and Hyper-V Manager shows no way to
// delete a recovery checkpoint. The host check lists them, and an operator's
// clean-up (ctl check --remove-left-over) and the removal of hcimig from the
// host take them away.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// LeftCheckpoint is one of them.
type LeftCheckpoint struct {
	VM, VMName, ID, Name string
	Job                  string // as its name says; "" when it was not named yet
	Made                 time.Time
	Bytes                int64 // what the VM's differencing files take now
	// Here: a reader of this host asked for it and has ended, so nothing
	// reads from it any more. Otherwise a reader on another node may.
	Here bool
	// Maybe: new since a copy asked for a checkpoint, but nothing says that
	// it is hcimig's (asked.go). Never removed by hcimig.
	Maybe bool
}

// ownCheckpointsPS puts hcimig's checkpoints and every recovery checkpoint on
// this host into $cps, and for hcimig's how much the differencing files of
// their VMs take. $names: the names of the VMs by id, in upper case.
const ownCheckpointsPS = `$cps = @(); $size = @{}
foreach($s in @(Get-WmiObject -Namespace 'root\virtualization\v2' -Class Msvm_VirtualSystemSettingData | Where-Object { [string]$_.VirtualSystemType -like '*:Snapshot:*' })){
  $rec = [string]$s.VirtualSystemType -like '*:Snapshot:Recovery'; $own = [string]$s.ElementName -like 'hcimig-*'
  if(-not $rec -and -not $own){ continue }
  $vm = ([string]$s.VirtualSystemIdentifier).ToUpper()
  if($own -and -not $size.ContainsKey($vm)){
    $n = [int64]0
    try { Get-VMHardDiskDrive -VM (Get-VM -Id $vm) | Where-Object { [string]$_.Path -like '*.avhd*' } | ForEach-Object { $n += [int64](Get-Item -LiteralPath $_.Path).Length } } catch {}
    $size[$vm] = $n
  }
  $made = ''; try { $made = $s.ConvertToDateTime($s.CreationTime).ToUniversalTime().ToString('o') } catch {}
  $cps += @{ id=([string]$s.InstanceID -replace '^Microsoft:',''); name=[string]$s.ElementName; type=$(if($rec){'Recovery'}else{'Standard'}); vm=$vm; vm_name=[string]$names[$vm]; created=$made; bytes=[int64]$size[$vm] }
}
`

func scriptLeftCheckpoints() string {
	return prelude + `$names = @{}
Get-VM | ForEach-Object { $names[([string]$_.Id).ToUpper()] = [string]$_.Name }
` + ownCheckpointsPS + `Out-Json @{ checkpoints=$cps }
`
}

type psOwnCheckpoint struct {
	psCheckpoint
	VM     string `json:"vm"`
	VMName string `json:"vm_name"`
	Bytes  num    `json:"bytes"`
}

// LeftCheckpoints lists them. A checkpoint of a copy that runs on this host is
// not one of them. ended: every reader of this host has ended.
func (c *Client) LeftCheckpoints(ctx context.Context, ended bool) ([]LeftCheckpoint, error) {
	var r struct {
		Checkpoints list[psOwnCheckpoint] `json:"checkpoints"`
	}
	if err := c.run(ctx, nil, "left-checkpoints", scriptLeftCheckpoints(), &r); err != nil {
		return nil, err
	}
	return c.leftOf(r.Checkpoints, ended), nil
}

func (c *Client) leftOf(cps []psOwnCheckpoint, ended bool) (out []LeftCheckpoint) {
	asked := c.askedAll("")
	for _, x := range cps {
		l := LeftCheckpoint{VM: strings.ToLower(x.VM), VMName: x.VMName, ID: x.ID, Name: x.Name, Bytes: int64(x.Bytes)}
		l.Made, _ = time.Parse(time.RFC3339Nano, x.Created)
		if l.VMName == "" {
			l.VMName = l.VM
		}
		job, named := refPointMark(x.Name)
		l.Job = job
		used := false
		for _, a := range asked {
			if !strings.EqualFold(a.VM, x.VM) {
				continue
			}
			switch {
			case strings.EqualFold(a.ID, x.ID) || a.Name == x.Name:
				l.Here = true
			case a.ID == "" && !named && len(a.mayBe([]psCheckpoint{x.psCheckpoint})) == 1:
				l.Maybe = true
			default:
				continue
			}
			used = used || a.inUse() && !ended
		}
		if l.Here {
			l.Maybe = false
		}
		if (named || l.Here || l.Maybe) && !used {
			out = append(out, l)
		}
	}
	return out
}

// Words: `"hcimig-…" on VM web01, made 2026-12-24 01:02 UTC, 12 GiB in its
// differencing files`.
func (l LeftCheckpoint) Words() string {
	s := fmt.Sprintf("%q on VM %s", l.Name, l.VMName)
	if !l.Made.IsZero() {
		s += ", made " + l.Made.UTC().Format("2006-01-02 15:04") + " UTC"
	}
	if l.Bytes > 0 {
		s += ", the VM's differencing files take " + transfer.Human(l.Bytes)
	}
	return s
}

// leftCheckpointWords: what the host check says of them, and what to do.
func leftCheckpointWords(left []LeftCheckpoint) (detail, fix string) {
	var ours, maybe, lines []string
	for _, l := range left {
		if l.Maybe {
			maybe = append(maybe, l.Words())
		} else {
			ours = append(ours, l.Words())
		}
		lines = append(lines, l.Line())
	}
	if len(ours) > 0 {
		detail = "no copy on this host reads from them, and they grow with everything the VM writes: " + strings.Join(ours, "; ")
		fix = "when no copy of the VM runs, remove them with: hcimig ctl check <this host's connection> --remove-left-over. Or in PowerShell on the host: " + strings.Join(lines, "; ")
	}
	if len(maybe) > 0 {
		if detail != "" {
			detail += ". "
		}
		detail += "probably hcimig's, because a copy asked for a checkpoint in the same minutes and Hyper-V never said whether it was made: " + strings.Join(maybe, "; ")
		if fix == "" {
			fix = "look that no backup of the VM is running, then remove it in PowerShell on the host: " + strings.Join(lines, "; ")
		}
	}
	return detail, fix
}

// Line is the PowerShell line that removes it.
func (l LeftCheckpoint) Line() string { return removeLine(l.VMName, l.Name) }

// LeftCheckpointGone is what became of one in a clean-up.
type LeftCheckpointGone struct {
	LeftCheckpoint
	Removed bool
	Why     string // why it was not
}

// DropLeft says what is known when they are removed.
type DropLeft struct {
	// Copying: the jobs that copy right now, on any host. Told: the manager
	// said so; without its word a checkpoint that a reader on another node
	// can have asked for stays.
	Copying []string
	Told    bool
	Ended   bool // every reader of this host has ended (hcimig leaves it)
}

// DropLeftCheckpoints removes them, and drops the records whose checkpoint is
// gone. Hyper-V merges the files by itself afterwards.
func (c *Client) DropLeftCheckpoints(ctx context.Context, o DropLeft) ([]LeftCheckpointGone, error) {
	left, err := c.LeftCheckpoints(ctx, o.Ended)
	if err != nil {
		return nil, err
	}
	now := map[string]bool{}
	for _, j := range o.Copying {
		now[strings.ToLower(markOf(j))] = true
	}
	tl := c.tl()
	var gone []LeftCheckpointGone
	for _, l := range left {
		g := LeftCheckpointGone{LeftCheckpoint: l}
		switch {
		case l.Maybe:
			g.Why = "it is only probably hcimig's (a copy asked for one in those minutes): a backup product may have made it"
		case !l.Here && !o.Told:
			g.Why = "a copy on another host may still read from it"
		case !l.Here && now[strings.ToLower(l.Job)]:
			g.Why = "its migration copies right now"
		default:
			tl.Event(trace.Info, "source.snapshot-remove", "removing a checkpoint left by an earlier copy: "+l.Words(), trace.F{"checkpoint": l.Name, "checkpoint_id": l.ID, "vm": l.VMName, "left_over": true})
			if err := c.removeCheckpoint(ctx, tl, l.VM, l.ID, nil, nil, true); err != nil {
				g.Why = err.Error()
				break
			}
			g.Removed = true
		}
		gone = append(gone, g)
	}
	for _, a := range c.askedAll("") {
		there := a.inUse() && !o.Ended
		for _, g := range gone {
			there = there || !g.Removed && strings.EqualFold(g.VM, a.VM) && (strings.EqualFold(g.ID, a.ID) || g.Name == a.Name || g.Maybe)
		}
		if !there {
			c.askedForget(a)
		}
	}
	return gone, nil
}
