package manager

import (
	"time"

	"hcimig/internal/transfer"
)

// How long a running copy still takes (left_s of a job and of its row in the
// machine list): what is left to read, at the speed of the last two minutes.
// The console, the list and ctl all show this one number.

const (
	leftWindow = 2 * time.Minute  // the speed is that of this last stretch
	leftEvery  = 5 * time.Second  // between two samples
	leftFirst  = 30 * time.Second // measured for less than this, it would be a guess
	leftSilent = time.Minute      // without a report for this long nothing is said
)

// leftSample: what the running copy had done at a moment.
type leftSample struct {
	at         time.Time
	done, read int64 // compared (Progress.TotalDone), and read from the source (Job.paceBytes)
}

// leftSeen notes a progress report of pass. After paceFeed; m.mu held.
func (j *Job) leftSeen(p *transfer.Progress, pass int, now time.Time) {
	s := j.leftAt
	if n := len(s); n > 0 && (pass != j.leftPass || p.TotalDone < s[n-1].done) {
		s = nil // another copy, or this one began again
	}
	j.leftPass = pass
	x := leftSample{now, p.TotalDone, j.paceBytes}
	if n := len(s); n > 1 && now.Sub(s[n-2].at) < leftEvery {
		s[n-1] = x
	} else {
		s = append(s, x)
	}
	for len(s) > 2 && now.Sub(s[1].at) >= leftWindow {
		s = s[1:]
	}
	j.leftAt = s
}

// leftS: the seconds the running copy still takes, rounded as it is shown;
// 0 while nothing can be said. m.mu held.
func (j *Job) leftS(now time.Time) int64 {
	p, n := j.Progress, len(j.leftAt)
	if p == nil || n < 2 || p.Phase != "syncing" || j.State != "syncing" && j.State != "cutover" {
		return 0
	}
	a, b := j.leftAt[0], j.leftAt[n-1]
	took := b.at.Sub(a.at)
	if took < leftFirst || now.Sub(b.at) > leftSilent {
		return 0
	}
	left, moved := p.TotalSize-p.TotalDone, b.done-a.done
	if p.ReadLeft > 0 {
		// Areas that were never written are passed over at once: what is
		// still to read says it, not the size of the disks.
		left, moved = p.ReadLeft, b.read-a.read
	}
	if left <= 0 || moved <= 0 {
		return 0
	}
	return shownLeft(float64(left) / float64(moved) * took.Seconds())
}

// shownLeft rounds a time left up: to a minute under ten, to five under two
// hours, to a quarter of an hour above. More would be more than is known,
// and the number would change at every look.
func shownLeft(s float64) int64 {
	step := int64(60)
	switch {
	case s >= 7200:
		step = 900
	case s >= 600:
		step = 300
	}
	return (int64(s) + step - 1) / step * step
}
