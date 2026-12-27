package manager

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// finalAgeQuiet: a new VM started this soon after its final copy is not
// worth a word.
const finalAgeQuiet = 10 * time.Minute

// finalCopyEnd: when the last good final copy ended.
func finalCopyEnd(j *Job) (time.Time, bool) {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if p := &j.Passes[i]; p.OK && p.Final {
			return p.Start.Add(time.Duration(p.Seconds * float64(time.Second))), true
		}
	}
	return time.Time{}, false
}

// noteFinalAge: a new VM started later than its cutover (after a hand-over
// to SCP that failed: "handover" again, "start-anyway") holds the source as
// it was at the final copy. The source is left untouched by default and may
// have run since: what it wrote since is not on the new VM. Said on the job
// (warning step, detail) before the VM starts (round 10 data-path review).
// Returns the words ("" when nothing to say). m.mu held.
func (m *Manager) noteFinalAge(j *Job, action string) string {
	end, ok := finalCopyEnd(j)
	if !ok {
		return ""
	}
	as := "the new VM holds the source as it was at its final copy, "
	if j.FromCopy != nil { // no final one was made (fromcopy.go)
		end, as = j.FromCopy.DataAt, "the new VM holds the source as it was at its last copy, "
	}
	age := time.Since(end)
	src := m.Nodes[j.SourceNode]
	if age < finalAgeQuiet || !m.seenRunning(j, src) {
		return ""
	}
	w := as + fmt.Sprintf("%s ago (%s). The source still runs: what it wrote since is not on the new VM", durWords(age.Round(time.Minute).Seconds(), nil), stamp(end))
	j.logStep(trace.Warn, "cutover.final-age", trace.PhOK, w, trace.F{"action": action, "final_end": end, "age_s": int64(age.Seconds())})
	return w
}

// seenRunning: the system of source src of j runs, as far as is known. An agent that
// reports in runs in it. The reader of a platform's VM reports in while that VM is off
// too, so there the last word on its power counts; and while a boot image reports in,
// the system does not run (the lab, 2026-12-27: a hand-over 35 minutes after the final
// copy said "still reports in" of a VM that had been off all the time). m.mu held.
func (m *Manager) seenRunning(j *Job, src *Node) bool {
	if src == nil || !src.online() {
		return false
	}
	if readThrough(src) {
		off, known := m.srcPower(j)
		return known && !off
	}
	return src.Machine == nil || !src.Machine.BootImage && src.Machine.Platform != "image"
}
