package source

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

// settler is this running machine as the end of its final copy needs it
// (transfer.Settler): the record of writes of all its disks cut at one
// moment, and the pause of all writes a person asked for, which begins only
// when little is left to read. What it does with the system is in functions,
// so that the tests run anywhere (local_linux.go fills them).
type settler struct {
	disks []settleDisk
	// step is track.Tracker.Step for the disks that are recorded.
	step func(names, since []string) []track.Stepped
	// stepAround is step with looks around its moment, where a step takes long
	// (transfer.Looker). nil: it does not.
	stepAround func(names, since []string, before, after []func()) []track.Stepped
	// state names what a disk holds by the system's own count of its writes
	// ("" = no proof): what is left for a disk that is not recorded.
	state  func(d int) string
	flush  func(limit time.Duration) bool
	whole  func() error // FlushDisks
	room   func() int64
	freeze func() (thaw func(), held func() error, err error)
	late   bool // the pause is wanted, and made at the end
	// allHeld: the writes have been paused since the pass opened the disks,
	// on everything that is mounted. past: how many bytes were written to a
	// disk since then that swapping does not account for: something wrote
	// there that has no file system.
	allHeld bool
	past    func(d int) int64

	mu   sync.Mutex
	thaw func()
	held func() error
}

type settleDisk struct {
	name   string
	as     string // the name it is recorded by
	cut    string // the pass's own cut; "" = its writes are not recorded
	why    string // why not
	opened string // state when the pass opened it
	wants  func([]transfer.Extent) []transfer.Extent
	at     string // the cut the next step counts from
}

func (z *settler) Flush(limit time.Duration) bool { return z.flush(limit) }
func (z *settler) FlushDisks() error              { return z.whole() }
func (z *settler) Room() int64                    { return z.room() }

// Wait: a source has nobody to wait for; whoever ordered the copy may
// (cmd/hcimig/settling.go).
func (z *settler) Wait(time.Duration) (bool, error) { return false, nil }

// WillStop, Stop, Stopped: nor does it stop services; they are its to say when
// (Options.Stop, Session.LateStop).
func (z *settler) WillStop() bool { return false }
func (z *settler) Stop() error    { return nil }
func (z *settler) Stopped() bool  { return false }

func (z *settler) Step(first bool) (at time.Time, areas []transfer.StepAreas, err error) {
	return z.take(first, z.step)
}

func (z *settler) Looks() bool { return z.stepAround != nil }

func (z *settler) StepAround(before, after []func()) (at time.Time, areas []transfer.StepAreas, err error) {
	return z.take(false, func(names, since []string) []track.Stepped { return z.stepAround(names, since, before, after) })
}

func (z *settler) take(first bool, step func(names, since []string) []track.Stepped) (at time.Time, areas []transfer.StepAreas, err error) {
	areas = make([]transfer.StepAreas, len(z.disks))
	var names, since []string
	var of []int
	for i := range z.disks {
		d := &z.disks[i]
		if d.cut == "" {
			continue
		}
		if first || d.at == "" {
			d.at = d.cut
		}
		names, since, of = append(names, d.as), append(since, d.at), append(of, i)
	}
	if at = time.Now(); len(names) > 0 {
		for k, r := range step(names, since) {
			d := &z.disks[of[k]]
			if r.Err != nil {
				return at, nil, fmt.Errorf("%s: %w", d.name, r.Err)
			}
			d.at, at = r.Token, r.At
			areas[of[k]] = transfer.StepAreas{Written: d.wants(r.Written), Begun: d.wants(r.Begun), Unseen: r.Unseen, Late: r.Late, Soon: r.Soon}
		}
	}
	// A disk without a record is fine for as long as nothing at all is
	// written to it. Asked after the others' moment: what was written to it
	// before that shows.
	for i := range z.disks {
		if d := &z.disks[i]; d.cut == "" && !z.unwritten(i) {
			why := fmt.Sprintf("the writes to %s are not recorded (%s)", d.name, d.why)
			if z.allHeld {
				n := z.pastPause(i)
				if n == 0 {
					continue
				}
				why += fmt.Sprintf(", and %s were written there past the pause, by something without a file system, such as a database or a virtual machine on a volume of its own", transfer.Human(n))
			}
			return at, nil, &transfer.NoRecordError{Why: why}
		}
	}
	return at, areas, nil
}

func (z *settler) pastPause(i int) int64 {
	if z.past == nil {
		return 0
	}
	return z.past(i)
}

// pastPause is settler.past from the system's own counts, from now on: what was
// written to the devices on a disk that nothing else lies on, which is where
// programs write. What a RAID set or a volume manager writes below them for
// itself (md marks its set clean a moment after the last write) changes nothing
// that a copy needs, and neither does swapping, which no pause holds.
func pastPause(sys, proc string, disks []settleDisk) func(d int) int64 {
	swaps, swapFile := map[string]bool{}, false
	for _, l := range strings.Split(readSmall(filepath.Join(proc, "swaps")), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[1] == "partition" {
			dev := f[0]
			if real, err := filepath.EvalSymlinks(dev); err == nil {
				dev = real
			}
			swaps[filepath.Base(dev)] = true
		} else if len(f) > 1 && f[1] == "file" {
			swapFile = true
		}
	}
	count := func(d int) (n int64) {
		n = writtenOn(sys, filepath.Join(sys, strings.ReplaceAll(disks[d].as, "/", "!")), swaps, map[string]bool{})
		for _, l := range strings.Split(readSmall(filepath.Join(proc, "vmstat")), "\n") {
			if f := strings.Fields(l); swapFile && len(f) == 2 && f[0] == "pswpout" {
				out, _ := strconv.ParseInt(f[1], 10, 64)
				n -= out * int64(os.Getpagesize())
			}
		}
		return n
	}
	from := make([]int64, len(disks))
	for i := range disks {
		from[i] = count(i)
	}
	return func(d int) int64 {
		if n := count(d) - from[d]; n > 0 {
			return n
		}
		return 0
	}
}

// writtenOn: the bytes written to the devices that lie on dev (a directory of
// /sys/block) and that nothing else lies on, each once; without those in but.
func writtenOn(sys, dev string, but, seen map[string]bool) (n int64) {
	name := filepath.Base(dev)
	if seen[name] {
		return 0
	}
	seen[name] = true
	on, _ := os.ReadDir(filepath.Join(dev, "holders"))
	for _, h := range on {
		n += writtenOn(sys, filepath.Join(sys, h.Name()), but, seen)
	}
	in, _ := os.ReadDir(dev)
	parts := false
	for _, p := range in {
		if _, err := os.Stat(filepath.Join(dev, p.Name(), "partition")); err == nil {
			parts = true
			n += writtenOn(sys, filepath.Join(dev, p.Name()), but, seen)
		}
	}
	if f := strings.Fields(readSmall(filepath.Join(dev, "stat"))); len(on) == 0 && !parts && !but[name] && len(f) > 6 {
		w, _ := strconv.ParseInt(f[6], 10, 64)
		n += w << 9
	}
	return n
}

func (z *settler) unwritten(i int) bool {
	was := z.disks[i].opened
	return was != "" && z.state(i) == was
}

func (z *settler) Still() bool {
	for i := range z.disks {
		if !z.unwritten(i) && (!z.allHeld || z.pastPause(i) > 0) {
			return false
		}
	}
	return true
}

func (z *settler) WillPause() bool {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.late && z.thaw == nil
}

func (z *settler) Pause() error {
	thaw, held, err := z.freeze()
	if err != nil {
		return err
	}
	z.mu.Lock()
	z.thaw, z.held = thaw, held
	z.mu.Unlock()
	return nil
}

// Resume lets the writes go on; harmless when nothing is paused.
func (z *settler) Resume(bool) {
	z.mu.Lock()
	thaw := z.thaw
	z.thaw, z.held = nil, nil
	z.mu.Unlock()
	if thaw != nil {
		thaw()
	}
}

// stillHeld is Session.Held for a pause that comes late.
func (z *settler) stillHeld() error {
	z.mu.Lock()
	held := z.held
	z.mu.Unlock()
	if held == nil {
		return nil
	}
	return held()
}

var _ transfer.Settler = (*settler)(nil)

// freezable: the kinds of file system whose writes the system can hold.
var freezable = map[string]bool{"ext3": true, "ext4": true, "xfs": true, "btrfs": true, "reiserfs": true, "jfs": true, "f2fs": true, "ext2": true}

// notHeld names the mounted file systems (/proc/self/mounts) that a pause of
// all writes does not hold although they can be written to: freezing is
// something each kind of file system offers or does not (ZFS and FAT do not).
// Those that hold nothing on this machine's disks are left out.
func notHeld(mounts string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range strings.Split(mounts, "\n") {
		f := strings.Fields(l)
		if len(f) < 4 || freezable[f[2]] || seen[f[0]] {
			continue
		}
		local := strings.HasPrefix(f[0], "/dev/") || f[2] == "zfs"
		if !local || strings.HasPrefix(f[0], "/dev/loop") || (","+f[3]+",") != strings.ReplaceAll(","+f[3]+",", ",ro,", ",") {
			continue
		}
		seen[f[0]] = true
		out = append(out, mountPath(f[1])+" ("+f[2]+")")
	}
	return out
}

func mountPath(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`).Replace(s)
}

// roomFor: how much of the disks the last rounds of a final copy keep in
// memory, from what the machine has available: a sixteenth of it, because
// this program may take twice that for a moment, and not more than what is
// read within a second or two.
func roomFor(available int64) int64 {
	const least, most = 16 << 20, 256 << 20
	switch n := available / 16; {
	case n < least:
		return least
	case n > most:
		return most
	default:
		return n
	}
}

// memAvailable is what the system can give a program without using its swap
// (from /proc/meminfo; kernels before 3.14 do not say, and what is free or
// holds files stands for it).
func memAvailable(meminfo string) int64 {
	kb := map[string]int64{}
	for _, l := range strings.Split(meminfo, "\n") {
		if f := strings.Fields(l); len(f) >= 2 {
			kb[f[0]], _ = strconv.ParseInt(f[1], 10, 64)
		}
	}
	if n := kb["MemAvailable:"]; n > 0 {
		return n << 10
	}
	return (kb["MemFree:"] + kb["Cached:"]/2) << 10
}
