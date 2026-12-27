package hyperv

// What Hyper-V is doing with a VM right now, beside running it: a merge, a
// move, a backup. Read from OperationalStatus: the numbers of
// Msvm_ComputerSystem (Microsoft's documentation of the WMI provider gives
// 32768 to 32774) and the names Get-VM has for them. Not from the status
// text of Get-VM: that is in the language of the host's Windows.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vhdx"
)

// opMerging: the files of removed checkpoints are being merged. Hyper-V gives a
// new checkpoint in the middle of it and goes on, and the files it merges
// cannot be read until it is done (the lab, 2026-12-25).
const opMerging = "merging"

// opWords: what each state is, in words for the record; the number and a
// part of the name it goes by.
var opWords = []struct{ num, name, kind, words string }{
	{"32768", "creatingsnapshot", "checkpoint", "a checkpoint of it is being taken"},
	{"32769", "applyingsnapshot", "apply", "a checkpoint of it is being applied"},
	{"32770", "deletingsnapshot", "checkpoint", "a checkpoint of it is being removed"},
	{"32772", "mergingdisks", opMerging, transfer.MergeText},
	{"32773", "exportingvirtualmachine", "export", "it is being exported"},
	{"32774", "migratingvirtualmachine", "move", "it is being moved to another host"},
	{"", "storagemigration", "storage", "its disk files are being moved"},
	{"", "backingupvirtualmachine", "backup", "it is being backed up"},
}

// doing: what Hyper-V says it is doing with the VM: the kinds, and the same
// in words. Both empty when it only runs (or is off), and for a state this
// build has no word for.
func doing(ops []string) (kinds map[string]bool, words []string) {
	for _, w := range opWords {
		for _, o := range ops {
			o = strings.ToLower(strings.TrimSpace(o))
			if (w.num != "" && o == w.num) || strings.Contains(o, w.name) {
				if kinds == nil {
					kinds = map[string]bool{}
				}
				if !kinds[w.kind] {
					words = append(words, w.words)
				}
				kinds[w.kind] = true
				break
			}
		}
	}
	return kinds, words
}

// merging: Hyper-V is merging files of this VM.
func (st *psStatus) merging() bool {
	return mergingNow(st.Ops) || strings.Contains(strings.ToLower(st.Status), "merg")
}

func mergingNow(ops []string) bool {
	k, _ := doing(ops)
	return k[opMerging]
}

// youngCheckpoint: a recovery checkpoint this young is taken as a backup that
// is at work; an older one was left behind, and waiting for it brings nothing.
const youngCheckpoint = 24 * time.Hour

// foreignRecovery is the newest recovery checkpoint (the kind only programs
// take: backups) that is not hcimig's and is younger than youngCheckpoint;
// nil when there is none.
func foreignRecovery(cps []psCheckpoint, now time.Time) (young *psCheckpoint, made time.Time) {
	for i, cp := range cps {
		if !strings.EqualFold(cp.Type, "Recovery") || strings.HasPrefix(cp.Name, CheckpointPrefix) {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, cp.Created)
		if err != nil || now.Sub(t) > youngCheckpoint || (young != nil && !t.After(made)) {
			continue
		}
		young, made = &cps[i], t
	}
	return young, made
}

// removeLine is the PowerShell line that removes a checkpoint. A recovery
// checkpoint, hcimig's kind as well as a backup product's, has no "Delete" in
// Hyper-V Manager.
func removeLine(vm, checkpoint string) string {
	return "Get-VMSnapshot -VMName " + psQuote(vm) + " -Name " + psQuote(checkpoint) + " | Remove-VMSnapshot"
}

// atWork says what Hyper-V is doing with the VM, in the words of
// transfer.HeldText, so that the manager tries again by itself; nil when it
// only runs it.
func (st *psStatus) atWork(vm string) error {
	if _, words := doing(st.Ops); len(words) > 0 {
		return fmt.Errorf("hyperv: %s: VM %q: %s", transfer.HeldText, vm, strings.Join(words, "; "))
	}
	return nil
}

// held is atWork that also takes another program's checkpoint for its work.
func (st *psStatus) held(vm string, now time.Time) error {
	if err := st.atWork(vm); err != nil {
		return err
	}
	if cp, made := foreignRecovery(st.Checkpoints, now); cp != nil {
		return fmt.Errorf("hyperv: %s: VM %q has a recovery checkpoint that is not hcimig's (%q, taken %s UTC), as a backup makes one while it runs. "+
			"If nothing is running that will remove it, remove it in PowerShell on the host: %s", transfer.HeldText, vm, cp.Name, made.UTC().Format("2006-01-02 15:04"), removeLine(vm, cp.Name))
	}
	return nil
}

// WouldRefuse says that somebody is at work on the VM right now (a backup, an
// export, a move, a merge), so that Hyper-V may refuse the checkpoint of a
// final copy or its files cannot be read; nil when nobody is, and when it cannot
// be asked (Open says it then). Asked before anything is done to the source
// for a cutover. Nothing is changed.
func (c *Client) WouldRefuse(ctx context.Context, id, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if !IsGUID(id) {
		return nil
	}
	st, err := c.status(ctx, nil, id)
	if err != nil {
		return nil
	}
	return st.held(name, time.Now())
}

// mergeFirst: how long a copy waits for Hyper-V to end a merge before it leaves
// the waiting to the manager, where it holds no copy's place.
var mergeFirst = 5 * time.Minute

// afterMerge returns once Hyper-V merges no files of the VM: v, or the VM as it
// is after the merge, which gives the disks other files. A merge that takes
// longer than mergeFirst is an error in the words of transfer.HeldText. One
// that failed is not waited for: Hyper-V is not at it any more, and begins it
// again with the copy's own checkpoint (scriptMergeFailed).
func (c *Client) afterMerge(ctx context.Context, tl *trace.Logger, v *psVMInfo, o Options) (*psVMInfo, error) {
	if !mergingNow(v.Ops) {
		return v, nil
	}
	tl.Event(trace.Info, "source.snapshot", transfer.MergeText+", and they cannot be read meanwhile: this copy begins when that is done", trace.F{"vm": v.Name})
	o.waits("Hyper-V to merge the files of a removed checkpoint")
	pause := c.cfg.PollEvery
	for began := time.Now(); ; {
		if o.Stopped != nil && o.Stopped() {
			return nil, errors.New("hyperv: the copy was stopped before it began: Hyper-V was still merging the files of a removed checkpoint")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pause):
		}
		asked := time.Now()
		st, err := c.status(ctx, tl, v.ID)
		pause = askonce.Pause(c.cfg.PollEvery, 4*time.Since(asked)) // as in waitMergedState
		took := time.Since(began).Round(time.Second)
		if err == nil && !st.merging() {
			if v, err = c.info(ctx, tl, v.ID); err != nil {
				return nil, err
			}
			if !mergingNow(v.Ops) {
				tl.Event(trace.Info, "source.snapshot", fmt.Sprintf("the merge is over after %s", took), trace.F{"vm": v.Name})
				return v, nil
			}
		}
		if time.Since(began) >= mergeFirst {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("hyperv: %s: VM %q: %s (waited for %s). No checkpoint was taken and nothing was read", transfer.HeldText, v.Name, transfer.MergeText, took)
		}
	}
}

// whyRefused: Hyper-V refused the pass checkpoint. When somebody else is at
// work on the VM, that is said as the reason: nothing is wrong, it passes, and
// the copy is tried again by itself. Not when Hyper-V did not answer in time:
// what it is doing then is hcimig's own checkpoint.
func (s *Session) whyRefused(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, errNoAnswer) {
		return err
	}
	st, serr := s.c.status(ctx, s.tl, s.vm)
	if serr != nil {
		return err
	}
	if held := st.held(s.vmName, time.Now()); held != nil {
		return fmt.Errorf("%v. Nothing was read. %w", held, err)
	}
	return err
}

// whyUnreadable: a disk file could not be opened. When Hyper-V was writing to
// it, that is no failure of the copy, which is tried again by itself: a merge
// began after the look (afterMerge), or one that had failed began again with
// the copy's own checkpoint. One that has ended by the time Hyper-V is asked is
// known by the file: what was unfinished in it is not there any more.
func (s *Session) whyUnreadable(ctx context.Context, file string, err error) error {
	if !errors.Is(err, vhdx.ErrLogNotEmpty) {
		return err
	}
	if st, serr := s.c.status(ctx, s.tl, s.vm); serr == nil {
		if held := st.atWork(s.vmName); held != nil {
			return fmt.Errorf("%v. Nothing was read. %w", held, err)
		}
	}
	vd, now := s.c.cfg.OpenDisk(file)
	if now == nil {
		vd.Close()
	}
	if errors.Is(now, vhdx.ErrLogNotEmpty) {
		return err
	}
	return fmt.Errorf("hyperv: %s: VM %q: Hyper-V was still writing to a file of its disks, as at the end of a merge. Nothing was read. %w", transfer.HeldText, s.vmName, err)
}
