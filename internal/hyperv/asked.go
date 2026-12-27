package hyperv

// The checkpoint of a copy, from the moment it is asked for until it is gone.
//
// A recovery checkpoint can take Hyper-V many minutes (a guest that is slow to
// flush), and Hyper-V goes on making it when the call that asked for it has
// ended: given up at its time limit, or ended with its program. It gets
// hcimig's name only in a second step. A copy that looked for the name alone
// found nothing, said "was never created", and the checkpoint stayed on the VM
// and grew with everything the VM wrote.
//
// So it is on this host's record before it is asked for, with the checkpoints
// the VM had then, and afterwards with Hyper-V's own job and the checkpoint's
// id. When the answer is lost, Hyper-V's job is asked what it made. Only a
// checkpoint that Hyper-V itself names as this copy's, or that carries
// hcimig's name, is ever removed. One that is only new since then can be a
// backup product's: it is said, with its time and the line that removes it,
// and a person decides.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/trace"
)

// askedCheckpoint is what this host's record holds of a copy's checkpoint.
type askedCheckpoint struct {
	VM     string    `json:"vm"`
	VMName string    `json:"vm_name"`
	Job    string    `json:"job"`
	Name   string    `json:"name"` // the name hcimig gives it
	Asked  time.Time `json:"asked"`
	Before []string  `json:"before,omitempty"` // the ids of the VM's checkpoints before
	HvJob  string    `json:"hv_job,omitempty"` // Hyper-V's job that makes it
	ID     string    `json:"id,omitempty"`     // its id, as Hyper-V gave it

	seen time.Time // when its reader last showed that it runs (askedBeat)
}

func (a askedCheckpoint) file() string {
	return strings.ToLower(a.VM) + "__" + a.Name + ".checkpoint"
}

// askedSave writes the record; without a folder it is kept in memory.
func (c *Client) askedSave(a askedCheckpoint) error {
	name := a.file()
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	if c.cfg.LedgerDir == "" {
		if c.led.asked == nil {
			c.led.asked = map[string]askedCheckpoint{}
		}
		c.led.asked[name] = a
		return nil
	}
	if err := os.MkdirAll(c.cfg.LedgerDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(a, "", " ")
	p := filepath.Join(c.cfg.LedgerDir, name)
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// askedForget: the checkpoint is gone, or was never made.
func (c *Client) askedForget(a askedCheckpoint) {
	name := a.file()
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	delete(c.led.asked, name)
	if c.cfg.LedgerDir != "" {
		os.Remove(filepath.Join(c.cfg.LedgerDir, name))
	}
}

// askedAll lists the records of a VM's copies (vm "": of every VM).
func (c *Client) askedAll(vm string) []askedCheckpoint {
	c.led.mu.Lock()
	defer c.led.mu.Unlock()
	var out []askedCheckpoint
	add := func(a askedCheckpoint) {
		if a.VM != "" && (vm == "" || strings.EqualFold(a.VM, vm)) {
			out = append(out, a)
		}
	}
	for _, a := range c.led.asked {
		a.seen = time.Now() // of this very process
		add(a)
	}
	if c.cfg.LedgerDir == "" {
		return out
	}
	es, _ := os.ReadDir(c.cfg.LedgerDir)
	for _, e := range es {
		if !strings.HasSuffix(e.Name(), ".checkpoint") {
			continue
		}
		var a askedCheckpoint
		p := filepath.Join(c.cfg.LedgerDir, e.Name())
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &a) == nil {
			if st, err := os.Stat(p); err == nil {
				a.seen = st.ModTime()
			}
			add(a)
		}
	}
	return out
}

// While a reader has a checkpoint it renews the time of the record's file, so
// that the host check can tell a running copy's checkpoint from one that a
// reader left when it was ended by force.
const (
	askedBeat  = time.Minute
	askedStale = 5 * time.Minute
)

// inUse: the reader that asked for the checkpoint runs.
func (a askedCheckpoint) inUse() bool { return time.Since(a.seen) < askedStale }

// askedKeep renews the record until end is called.
func (c *Client) askedKeep(a askedCheckpoint) (end func()) {
	if c.cfg.LedgerDir == "" {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(askedBeat)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-t.C:
				os.Chtimes(filepath.Join(c.cfg.LedgerDir, a.file()), now, now)
			}
		}
	}()
	return func() { close(done) }
}

// askedLook goes through the records of a VM, given its checkpoints as they
// are now: what a person must know of one that may be hcimig's, and the
// records whose checkpoint is gone are dropped (another job's only when its
// reader has ended: it may be asking for one right now). prefix: this job's.
func (c *Client) askedLook(vm string, cps []psCheckpoint, prefix string) (warn []string) {
	for _, a := range c.askedAll(vm) {
		left := false
		if a.ID == "" {
			if may := a.mayBe(cps); len(may) > 0 {
				warn = append(warn, a.mayBeWords(may))
				left = true
			}
		}
		for _, cp := range cps {
			left = left || a.ID != "" && strings.EqualFold(cp.ID, a.ID)
		}
		if !left && (jobPrefix(a.Job) == prefix || !a.inUse()) {
			c.askedForget(a)
		}
	}
	return warn
}

// askedFor: how long after it was asked for a checkpoint can still be this
// copy's: Hyper-V's work for a guest that hangs, and then some.
const askedFor = 2 * time.Hour

// mayBe picks the checkpoints that can be the one asked for, when nobody can
// say: a recovery checkpoint that was not there before, without a name of
// hcimig's, made since it was asked for.
func (a askedCheckpoint) mayBe(cps []psCheckpoint) (out []psCheckpoint) {
	had := map[string]bool{}
	for _, id := range a.Before {
		had[strings.ToLower(id)] = true
	}
	for _, cp := range cps {
		if had[strings.ToLower(cp.ID)] || !strings.EqualFold(cp.Type, "Recovery") || strings.HasPrefix(cp.Name, CheckpointPrefix) {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, cp.Created); err == nil && (t.Before(a.Asked.Add(-time.Minute)) || t.After(a.Asked.Add(askedFor))) {
			continue
		}
		out = append(out, cp)
	}
	return out
}

// mayBeWords says, for a person, that these may be hcimig's.
func (a askedCheckpoint) mayBeWords(cps []psCheckpoint) string {
	var each []string
	for _, cp := range cps {
		made := cp.Created
		if t, err := time.Parse(time.RFC3339Nano, cp.Created); err == nil {
			made = t.UTC().Format("2006-01-02 15:04") + " UTC"
		}
		each = append(each, fmt.Sprintf("%q, made %s; to remove it, in PowerShell on the host: %s", cp.Name, made, removeLine(a.VMName, cp.Name)))
	}
	return fmt.Sprintf("a recovery checkpoint on VM %q is probably hcimig's: a copy asked for one at %s UTC and Hyper-V never said whether it was made. It is not removed by hcimig, because a backup product may have made it in the same minutes. Look that no backup of this VM is running, then remove it, because it grows with everything the VM writes: %s",
		a.VMName, a.Asked.UTC().Format("2006-01-02 15:04"), strings.Join(each, "; "))
}

// hvJobRE: Hyper-V's job as scriptRCTCheckpoint writes it before it waits.
var hvJobRE = regexp.MustCompile(`(?m)^hcimig-job ([A-Za-z0-9_]+\.InstanceID="[0-9A-Fa-f-]+")\s*$`)

// lastHvJob is the job of the last try in what the script wrote; "" when it
// had not come that far.
func lastHvJob(out []byte) string {
	m := hvJobRE.FindAllSubmatch(out, -1)
	if len(m) == 0 {
		return ""
	}
	return string(m[len(m)-1][1])
}

// scriptCheckpointJob asks Hyper-V what has become of the job that makes a
// checkpoint, and which checkpoints it names as made.
func scriptCheckpointJob(job string) string {
	return prelude + wmiPrelude + `$j = $null
try { $j = [wmi]('\\.\' + $ns + ':' + ` + psQuote(job) + `); $j.Get() } catch { $j = $null }
if(-not $j){ Out-Json @{ known=$false }; exit 0 }
$made = @(Get-Made $j)
Out-Json @{ known=$true; state=[int]$j.JobState; made=@($made | ForEach-Object { $_ -replace '^Microsoft:','' }) }
`
}

type psCheckpointJob struct {
	Known flag         `json:"known"`
	State num          `json:"state"`
	Made  list[string] `json:"made"`
}

// findOwn finds the copy's checkpoint when the answer to the call that asked
// for it was lost. While Hyper-V is still making it, it is waited for: a
// checkpoint that turns up after hcimig has looked is one nobody removes.
// "" when none was made. An error when it cannot be told.
func (s *Session) findOwn(ctx context.Context) (string, error) {
	c := s.c
	deadline := time.Now().Add(c.cfg.MergeTimeout)
	told := false
	pause := c.cfg.PollEvery
	for fails := 0; ; time.Sleep(pause) {
		asked := time.Now()
		// The job first, then the list: what a finished job made is on it.
		var j psCheckpointJob
		known := s.own.HvJob != "" && c.run(ctx, s.tl, "checkpoint-job", scriptCheckpointJob(s.own.HvJob), &j) == nil && bool(j.Known)
		st, err := c.status(ctx, s.tl, s.vm)
		pause = askonce.Pause(c.cfg.PollEvery, 4*time.Since(asked)) // as in waitMergedState
		if err != nil {
			if fails++; fails < 3 {
				continue
			}
			return "", fmt.Errorf("hyperv: the checkpoint %q may still be on the VM: its checkpoints could not be listed (%v). If it is there, remove it in PowerShell on the host: %s", s.CheckpointName, err, removeLine(s.vmName, s.CheckpointName))
		}
		fails = 0
		for _, cp := range st.Checkpoints {
			if cp.Name == s.CheckpointName {
				return cp.ID, nil
			}
		}
		kinds, _ := doing(st.Ops)
		making := kinds["checkpoint"]
		if known {
			making = j.State < 7
		}
		if !making {
			may := s.own.mayBe(st.Checkpoints)
			var made []string
			for _, cp := range may {
				for _, m := range j.Made {
					if strings.EqualFold(cp.ID, m) {
						made = append(made, cp.ID)
					}
				}
			}
			switch {
			case len(made) == 1:
				s.tl.Event(trace.Info, "source.snapshot-remove", fmt.Sprintf("Hyper-V made the checkpoint this copy had asked for after the copy had stopped waiting for it (%s, not named yet)", made[0]), trace.F{"checkpoint_id": made[0]})
				return made[0], nil
			case len(may) > 0:
				return "", fmt.Errorf("hyperv: %s", s.own.mayBeWords(may))
			}
			return "", nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("hyperv: Hyper-V is still making the checkpoint this copy asked for on VM %q, %s after the copy gave it up: once it is done it stays on the VM, without a name of hcimig's. The next copy of this VM and the host check look for it", s.vmName, c.cfg.MergeTimeout)
		}
		if !told {
			told = true
			s.tl.Event(trace.Info, "source.snapshot-remove", "Hyper-V is still making the checkpoint this copy asked for: it is waited for and then removed", nil)
		}
	}
}
