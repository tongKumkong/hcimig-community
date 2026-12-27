package manager

import (
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// A file server with disks of 100 GB, 2 TB and 500 GB, 400 GB of it in use,
// read at an even 300 MB/s: the time left follows the clock, from the first
// half minute to the end, also where one disk ends and the next begins. It
// said 1 h 42 min five minutes into a copy of 25, because the disks to come
// counted with their full size.
func TestTimeLeftOverSeveralDisks(t *testing.T) {
	const mb, every, speed = int64(1e6), 64, 300 // one in 64 of the empty blocks is read
	sizes := []int64{100_000 * mb, 2_000_000 * mb, 500_000 * mb}
	var all int64
	for _, s := range sizes {
		all += s
	}
	toRead := func(size int64) int64 { data := size * 400 / 2600; return data + (size-data)/every }
	j := &Job{ID: "j", State: "syncing", PassNo: 1}
	now := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	start, disk, done, last := now, 0, int64(0), 0.0
	var read int64 // of this disk
	report := func() {
		left := toRead(sizes[disk]) - read
		for _, s := range sizes[disk+1:] {
			left += toRead(s)
		}
		scanned := int64(float64(read) / float64(toRead(sizes[disk])) * float64(sizes[disk]))
		p := &transfer.Progress{Phase: "syncing", Disk: disk, Disks: 3, DiskSize: sizes[disk], Scanned: scanned, TotalSize: all, TotalDone: done + scanned,
			ReadBytes: read, ReadMS: read / 1e6, ReadLeft: left}
		j.paceFeed(p)
		j.Progress = p
		j.leftSeen(p, 1, now)
		got, want := float64(j.leftS(now)), float64(left)/float64(speed*mb)
		at := now.Sub(start)
		if at < leftFirst {
			if got != 0 {
				t.Fatalf("after %s: %.0f s, a guess", at, got)
			}
			return
		}
		if left > 0 && (got < want*0.9 || got > want*1.25+900 || got > want*1.25+300 && want < 7000) {
			t.Fatalf("after %s: %.0f min said, %.0f min true", at, got/60, want/60)
		}
		if last > 0 && got > last*1.25 {
			t.Fatalf("after %s: it rose from %.0f to %.0f min", at, last/60, got/60)
		}
		last = got
	}
	for disk < len(sizes) {
		report()
		now = now.Add(10 * time.Second)
		read += 10 * speed * mb
		if read >= toRead(sizes[disk]) {
			read = toRead(sizes[disk])
			report() // the disk's end is reported
			done += sizes[disk]
			disk, read = disk+1, 0
		}
	}
	if min := now.Sub(start).Minutes(); min < 20 || min > 30 {
		t.Fatalf("the copy of the model took %.0f min", min)
	}
}

// Without a report for a minute nothing is said, nor for the first half
// minute of the next copy, nor once a machine no longer copies.
func TestTimeLeftIsNoGuess(t *testing.T) {
	const gb = int64(1e9)
	j := &Job{ID: "j", State: "syncing", PassNo: 1}
	now := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	feed := func(pass int, done int64) {
		p := &transfer.Progress{Phase: "syncing", Disks: 1, TotalSize: 100 * gb, Scanned: done, TotalDone: done}
		j.paceFeed(p)
		j.Progress = p
		j.leftSeen(p, pass, now)
	}
	for i := int64(0); i <= 6; i++ {
		feed(1, i*gb)
		now = now.Add(10 * time.Second)
	}
	now = now.Add(-10 * time.Second)
	if got := j.leftS(now); got != 1200 { // 94 GB at 0.1 GB/s are 940 s, said as 20 minutes
		t.Fatalf("%d s", got)
	}
	// Its source reports in, with the same numbers: a copy that stands still says no time.
	if j.Heard = (&PassHeard{SourceAt: now}); j.leftS(now) != 0 {
		t.Fatalf("%d s although it stands still", j.leftS(now))
	}
	j.Heard = nil
	if got := j.leftS(now.Add(61 * time.Second)); got != 0 {
		t.Fatalf("%d s although nothing was heard for a minute", got)
	}
	j.State = "synced"
	if got := j.leftS(now); got != 0 {
		t.Fatalf("%d s for a machine that does not copy", got)
	}
	j.State = "syncing"
	feed(2, 0)
	now = now.Add(10 * time.Second)
	feed(2, gb)
	if got := j.leftS(now); got != 0 {
		t.Fatalf("%d s ten seconds into the next copy", got)
	}
	for _, c := range [][2]int64{{30, 60}, {61, 120}, {599, 600}, {600, 600}, {601, 900}, {5000, 5100}, {7200, 7200}, {7201, 8100}} {
		if got := shownLeft(float64(c[0])); got != c[1] {
			t.Errorf("%d s is shown as %d, want %d", c[0], got, c[1])
		}
	}
}
