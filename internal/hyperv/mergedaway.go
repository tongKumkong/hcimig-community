package hyperv

// A disk is read from a chain of files, and Hyper-V can take one out of it under
// a copy: when another product removes a checkpoint that is older than the
// copy's (a backup that began before the copy and ends during it), and when the
// copy's own checkpoint makes Hyper-V begin a merge again that had failed. It
// merges the file into the one below, cuts it to its first 4 MB and deletes it.
//
// An open handle does not keep what was in it. Until 2026-12-25 every place that
// only this file held went over as zeros then, called unreadable, from a disk
// that had nothing (the lab: 18 places of an idle Linux), until the next copy
// read it again.
//
// What the copy's checkpoint holds is not changed by that, only where it lies.
// The file below is complete before the other one is cut (read block by block on
// the lab), and one whose tables are still being written is not opened
// (vhdx.ErrLogNotEmpty). So Hyper-V is asked for the checkpoint's files, and the
// copy reads on from those.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const mergedWhy = "Hyper-V deletes the file of a checkpoint once it is merged into the one below, for example when a backup ends and removes its checkpoint"

// mergedAway names a file this disk is read from that Hyper-V has merged into
// the one below; "" when all are there.
func (d *Disk) mergedAway() string {
	if m, ok := d.disk().(interface{ MergedAway() string }); ok {
		return m.MergedAway()
	}
	return ""
}

// AskPart (transfer.PartAsker): a place could not be read. When a file of the
// chain is gone, the disk is opened again where its data lies now, and the place
// can be read. Otherwise the disk itself is asked, as any other.
func (d *Disk) AskPart(int64) transfer.PartAnswer {
	if d.s == nil {
		return transfer.PartAnswer{}
	}
	d.s.moveMu.Lock()
	defer d.s.moveMu.Unlock()
	gone := d.mergedAway()
	if gone == "" || atomic.LoadInt32(&d.closed) != 0 {
		return transfer.PartAnswer{} // another worker has done it, or the place is damaged
	}
	a := transfer.PartAnswer{What: "the checkpoint file " + gone, Why: mergedWhy}
	a.Gone, a.Err = d.readOn(gone)
	return a
}

// readOn opens the files in which the data of the copy's checkpoint lies now. An
// error with over false: not yet, it is asked again.
func (d *Disk) readOn(gone string) (over bool, err error) {
	s := d.s
	if s.CheckpointID == "" {
		return true, errors.New("the copy has no checkpoint of its own")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var st psStatus
	if err := s.c.run(ctx, s.tl, "status-disks", scriptStatusDisks(s.vm), &st); err != nil {
		return false, err
	}
	file, listed := "", false
	for _, cp := range st.Checkpoints {
		if strings.EqualFold(cp.ID, s.CheckpointID) {
			listed = true
			for _, x := range cp.Drives {
				if x.slot() == d.slot {
					file = x.Path
				}
			}
		}
	}
	if !listed {
		return true, errors.New("hcimig's checkpoint is not on the VM any more")
	}
	notYet := fmt.Errorf("Hyper-V does not say yet where the data of disk %s is now", d.slot)
	if file == "" {
		return false, notYet
	}
	vd, err := s.c.cfg.OpenDisk(file)
	if err != nil {
		return false, err
	}
	was, now := d.chain(), chainOf(vd, file)
	switch {
	case has(now, gone):
		err = notYet
	case vd.Size() != d.info.Size || !hasAll(was, now):
		// Only files that were read before: a disk that was set back or
		// exchanged is another one.
		over, err = true, fmt.Errorf("Hyper-V names other files for disk %s of hcimig's checkpoint (%s)", d.slot, strings.Join(now, ", "))
	default:
		if err = d.take(vd, file); err == nil {
			s.tl.Event(trace.Info, "disk.open", fmt.Sprintf("disk %s: Hyper-V merged %s into %s while the copy read it (another program's checkpoint was removed, or an earlier merge was made good). The data is the same: the copy reads on from there", d.slot, gone, file),
				trace.F{"slot": d.slot, "merged": gone, "file": file})
			return false, nil
		}
		over = true
	}
	vd.Close()
	return over, err
}

// take makes vd what the disk is read from. What it was stays open for the reads
// that are under way in it.
func (d *Disk) take(vd VirtualDisk, file string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if atomic.LoadInt32(&d.closed) != 0 {
		return ErrClosed
	}
	d.left, d.vd, d.file = append(d.left, d.vd), vd, file
	return nil
}

func (d *Disk) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, vd := range append(d.left, d.vd) {
		vd.Close()
	}
	d.left = nil
}

// fileAfter: the file to ask Hyper-V about for this disk once its merges are
// over: the first of its files that is still there. drive is the one the drive
// writes to then, another one when Hyper-V merged further or another checkpoint
// lies on top.
func (d *Disk) fileAfter(ctx context.Context, drive string) string {
	files := d.chain()
	if drive == "" || strings.EqualFold(drive, files[0]) {
		return files[0]
	}
	for _, f := range files[:len(files)-1] {
		if !d.s.c.filesGone(ctx, d.s.tl, []string{f}) {
			return f
		}
	}
	return files[len(files)-1]
}

func has(files []string, f string) bool {
	for _, x := range files {
		if strings.EqualFold(x, f) {
			return true
		}
	}
	return false
}

func hasAll(files, these []string) bool {
	for _, f := range these {
		if !has(files, f) {
			return false
		}
	}
	return true
}
