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

	"hcimig/internal/transfer"
)

// opMerging: the files of removed checkpoints are being merged.
const opMerging = "merging"

// opWords: what each state is, in words for the record; the number and a
// part of the name it goes by.
var opWords = []struct{ num, name, kind, words string }{
	{"32768", "creatingsnapshot", "checkpoint", "a checkpoint of it is being taken"},
	{"32769", "applyingsnapshot", "apply", "a checkpoint of it is being applied"},
	{"32770", "deletingsnapshot", "checkpoint", "a checkpoint of it is being removed"},
	{"32772", "mergingdisks", opMerging, "Hyper-V is merging the files of a removed checkpoint"},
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
	k, _ := doing(st.Ops)
	return k[opMerging] || strings.Contains(strings.ToLower(st.Status), "merg")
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

// held says who else is at work on the VM, in the words of transfer.HeldText,
// so that the manager tries again by itself; nil when nobody is seen. merge:
// a merge counts too. It does not stop a checkpoint as a rule (Hyper-V goes on
// with it afterwards), so it is the reason only where one was refused.
func (st *psStatus) held(vm string, merge bool, now time.Time) error {
	kinds, words := doing(st.Ops)
	if !merge && len(kinds) == 1 && kinds[opMerging] {
		words = nil
	}
	if len(words) > 0 {
		return fmt.Errorf("hyperv: %s: VM %q: %s", transfer.HeldText, vm, strings.Join(words, "; "))
	}
	if cp, made := foreignRecovery(st.Checkpoints, now); cp != nil {
		return fmt.Errorf("hyperv: %s: VM %q has a recovery checkpoint that is not hcimig's (%q, taken %s UTC), as a backup makes one while it runs. "+
			"If nothing is running that will remove it, remove it in PowerShell on the host: %s", transfer.HeldText, vm, cp.Name, made.UTC().Format("2006-01-02 15:04"), removeLine(vm, cp.Name))
	}
	return nil
}

// WouldRefuse says that another program is at work on the VM right now (a
// backup, an export, a move), so that Hyper-V may refuse the checkpoint of a
// final copy; nil when nobody is, and when it cannot be asked (Open says it
// then). Asked before anything is done to the source for a cutover. Nothing
// is changed.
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
	return st.held(name, false, time.Now())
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
	if held := st.held(s.vmName, true, time.Now()); held != nil {
		return fmt.Errorf("%v. Nothing was read. %w", held, err)
	}
	return err
}
