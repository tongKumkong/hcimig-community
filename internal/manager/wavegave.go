package manager

// What a machine has from its wave.
//
// A wave says three things for its machines: how often they copy, how fast
// one copy may send, and what is done to the sources at the cutover. Each
// holds for a machine only where nobody chose for the machine itself.
//
//   - The copy interval and the source choice are written into the machine
//     when it joins and marked in Job.WaveGave. A marked setting follows the
//     wave when the wave is changed, until the cutover starts; a person who
//     chooses for the machine takes the mark away. When the machine leaves
//     the wave the source choice ends ("nothing chosen": nothing is done to
//     the source), the interval stays as the machine's own, so that it goes
//     on copying.
//   - The speed is a ceiling, not a setting: the lower of the machine's own
//     and its wave's holds (timesfor.go). It ends when the machine leaves the
//     wave, and follows the wave at once.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
)

func (j *Job) gave(k string) bool {
	for _, x := range j.WaveGave {
		if x == k {
			return true
		}
	}
	return false
}

func (j *Job) setGave(k string, on bool) {
	out := j.WaveGave[:0:0]
	for _, x := range j.WaveGave {
		if x != k {
			out = append(out, x)
		}
	}
	if on {
		out = append(out, k)
		sort.Strings(out)
	}
	j.WaveGave = out
}

var afterWords = map[string]string{"keep": "left running, on the network", "disconnect": "its network cards are disabled, it keeps running", "shutdown": "shut down"}

// waveGiveAfter gives j the wave's choice for the sources ("keep" when the
// wave has none) and marks it; said in the machine's record when it changes
// what will be done. A source that cannot be taken off the network is left
// as it is. Returns whether the machine's choice changed. m.mu held.
func (m *Manager) waveGiveAfter(j *Job, w *Wave) bool {
	after := orText(w.SourceAfter, "keep")
	if after == "disconnect" {
		// The wave's choice for a source that cannot do it: nothing is
		// done to this one, and its record says why.
		if why := cannotDisconnect(m.Nodes[j.SourceNode]); why != "" {
			after = "keep"
			if j.SourceAfter != "keep" || !j.gave("source_after") {
				j.logStep(trace.Warn, "job.option", trace.PhSkip, "wave "+w.Name+" takes its sources off the network at the cutover; "+why+". This source is left as it is until someone chooses", trace.F{"wave": w.Name})
			}
		}
	}
	was := j.SourceAfter
	j.setAfter(after)
	j.setGave("source_after", true)
	if was == after {
		return false
	}
	if was != "" {
		// Not at the first join of a machine nobody chose for: that is in
		// the job's first lines already.
		j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("the source at cutover: %s (the choice of wave %s; it was: %s)", afterWords[after], w.Name, afterWords[was]),
			trace.F{"source_after": after, "was": was, "wave": w.Name})
	}
	return true
}

// waveGive gives j what its wave w says where nobody chose for the machine.
// m.mu held.
func (m *Manager) waveGive(j *Job, w *Wave) {
	if w.IntervalMin > 0 && j.IntervalMin == 0 {
		j.IntervalMin = w.IntervalMin
		j.setGave("interval", true)
	}
	if j.SourceAfter == "" || j.gave("source_after") {
		m.waveGiveAfter(j, w)
	}
}

// waveTakeBack ends what j has from the wave it is leaving. m.mu held.
func (m *Manager) waveTakeBack(j *Job) {
	if j.gave("source_after") && j.State != "done" && j.State != "cutover" {
		if was := j.SourceAfter; was != "" && was != "keep" {
			j.logStep(trace.Warn, "job.option", trace.PhOK, fmt.Sprintf("the source at cutover: nothing chosen any more, so nothing is done to it (%q was the choice of wave %s, which the machine left). Choose again for this machine if it is still wanted",
				afterWords[was], j.Wave), trace.F{"was": was, "wave": j.Wave})
		}
		j.setAfter("")
	}
	j.WaveGave = nil // the interval stays, as the machine's own
}

// waveApplied: what a change of a wave did to its machines.
type waveApplied struct {
	SourceAfter int `json:"source_after"` // machines whose source choice changed with the wave
	Interval    int `json:"interval"`     // machines whose copy interval changed with the wave
	// Own: machines not cut over that keep a choice of their own that
	// differs from the wave's.
	OwnSourceAfter int `json:"own_source_after"`
	OwnInterval    int `json:"own_interval"`
}

// waveReapply carries a changed wave to its machines that have their
// settings from it (not to one whose cutover has started). m.mu held.
func (m *Manager) waveReapply(old, now *Wave) waveApplied {
	var out waveApplied
	for _, j := range m.Jobs {
		if j.Wave != now.Name || j.State == "done" || j.State == "cutover" {
			continue
		}
		if old.IntervalMin != now.IntervalMin {
			switch {
			case j.gave("interval"):
				j.IntervalMin, j.Daily = now.IntervalMin, nil
				if now.IntervalMin > 0 {
					if !j.NextSync.IsZero() || j.State == "synced" {
						j.NextSync = time.Now().Add(time.Duration(now.IntervalMin) * time.Minute)
					}
				} else {
					j.setGave("interval", false)
				}
				j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("copies by themselves: %s (wave %s was changed)", intervalWords(now.IntervalMin), now.Name), trace.F{"interval_min": now.IntervalMin, "wave": now.Name})
				out.Interval++
			case j.IntervalMin == 0 && now.IntervalMin > 0:
				// The wave has an interval now: a machine without one gets it.
				j.IntervalMin = now.IntervalMin
				j.setGave("interval", true)
				if j.State == "synced" {
					j.NextSync = time.Now().Add(time.Duration(now.IntervalMin) * time.Minute)
				}
				j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("copies by themselves: %s (wave %s was changed)", intervalWords(now.IntervalMin), now.Name), trace.F{"interval_min": now.IntervalMin, "wave": now.Name})
				out.Interval++
			}
		}
		if j.SourceAfter == "" || j.gave("source_after") {
			if m.waveGiveAfter(j, now) {
				out.SourceAfter++
			}
		}
	}
	own := m.waveOwn(now, nil)
	out.OwnSourceAfter, out.OwnInterval = own.OwnSourceAfter, own.OwnInterval
	return out
}

// waveOwn counts the machines of w, not cut over, whose own choice differs
// from the wave's; only those sees keeps (nil: all). m.mu held.
func (m *Manager) waveOwn(w *Wave, sees func(*Job) bool) waveApplied {
	var out waveApplied
	for _, j := range m.Jobs {
		if j.Wave != w.Name || j.State == "done" || sees != nil && !sees(j) {
			continue
		}
		if !j.gave("source_after") && j.SourceAfter != "" && j.SourceAfter != orText(w.SourceAfter, "keep") {
			out.OwnSourceAfter++
		}
		if w.IntervalMin > 0 && !j.gave("interval") && j.IntervalMin != w.IntervalMin {
			out.OwnInterval++
		}
	}
	return out
}

// waveSources: what will be done to the sources of w's machines whose
// cutover has not begun, by choice ("keep" also where nothing is chosen), so that a
// person planning the wave's cutover sees how many sources stay on the
// network beside their new VMs. Only the machines sees keeps (nil: all).
// m.mu held.
func (m *Manager) waveSources(w *Wave, sees func(*Job) bool) map[string]int {
	out := map[string]int{"keep": 0, "disconnect": 0, "shutdown": 0}
	for _, j := range m.Jobs {
		if j.Wave != w.Name || sees != nil && !sees(j) {
			continue
		}
		if stage := waveStage(j, m.manualDest(j)); stage != "done" && stage != "cutover" { // those that a plan is for
			m.countSource(out, j)
		}
	}
	return out
}

// countSource counts what will be done to the source of j. "off": of those left as they
// are, the ones that are switched off, or gone, and so on no network. m.mu held.
func (m *Manager) countSource(out map[string]int, j *Job) {
	after := j.after()
	out[after]++
	if after == "keep" && (m.srcOffNow(j) || j.sourceGone()) {
		out["off"]++
	}
}

func intervalWords(min int) string {
	if min <= 0 {
		return "none (a person starts each copy)"
	}
	return fmt.Sprintf("every %d min", min)
}

// renameWave gives wave old the name to: its machines, the accounts limited
// to it and its settings move with it. Machines already archived keep the
// old name in their record. m.mu held.
func (m *Manager) renameWave(old, to string) (int, error) {
	to = strings.TrimSpace(to)
	w := m.Waves[old]
	switch {
	case w == nil:
		return 0, fmt.Errorf("there is no wave called %q", old)
	case to == "" || strings.ContainsAny(to, "/?#"):
		return 0, errors.New("a wave needs a name without / ? #")
	case to == old:
		return 0, nil
	case m.Waves[to] != nil:
		return 0, fmt.Errorf("there is already a wave called %q", to)
	}
	m.bt.mu.Lock()
	for _, b := range m.bt.byID {
		if b.Wave == old && b.State == "running" {
			m.bt.mu.Unlock()
			return 0, fmt.Errorf("machines are still being added to wave %s: rename it when that has finished", old)
		}
	}
	m.bt.mu.Unlock()
	delete(m.Waves, old)
	w.Name = to
	m.Waves[to] = w
	n := 0
	for _, j := range m.Jobs {
		if j.Wave == old {
			j.Wave = to
			j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("its wave %s is called %s now", old, to), trace.F{"wave": to, "was": old})
			n++
		}
	}
	for _, a := range m.Accounts {
		for i, x := range a.Scope.Waves {
			if strings.EqualFold(x, old) {
				a.Scope.Waves[i] = to
			}
		}
	}
	return n, nil
}
