package manager

// Shut down first, then the final copy.
//
// A source VM that is read through its platform keeps running while the
// final copy reads a snapshot of it, and was shut down only after the new
// VM had been adapted: what it wrote in between (about 80 s on the lab,
// VMware to HCI, 2026-12-05) was on neither side. The guide tells people to
// stop the services on the source for the cutover; a person who chose "shut
// the source down" has said that the source's work ends here, so hcimig
// ends it at the one moment that loses nothing: before the final copy. The
// copy then reads the disks of a VM that is off, as they are, with no
// snapshot. This is the order of a planned failover in the replication
// products people know.
//
// Only where the reader's path for a powered-off VM uses the platform's
// record of changes (VMware; Hyper-V, whose reader takes its checkpoint of
// a VM that is off too and asks what was written): elsewhere a final copy
// of a VM that is off could mean reading every disk in full with the
// source down. The job setting shutdown_order=after keeps the old order.
//
// Hyper-V was added after the lab run of 2026-12-10 (a Windows Server 2022
// guest, generation 1): shut down after the cutover, the source had run 63
// s past the final copy's checkpoint, and three rounds of its writer were
// on the old VM only, with the job "done" and no word of it.
//
// If the cutover then does not happen (the final copy failed for good or
// was stopped, the guest could not be adapted, the new VM could not be
// switched to its own disk), the reader is told to start the source again:
// hcimig switched it off for a cutover, and without the cutover it puts it
// back as it was. While an automatic try of the final copy is pending the
// source stays off for it. Once the cutover has passed the point where the
// source used to be shut down, it stays off as after any cutover.

import (
	"time"

	"hcimig/internal/trace"
)

// srcShutAllow: how long the reader may take to shut the source down before
// the copy's silence is looked at: the guest's own shutdown (ten minutes at
// most, cmd/hcimig) and the power-off that follows when it did not end
// (five), with a margin.
const srcShutAllow = 17 * time.Minute

// srcUntouched is what a cutover that ends without the switch says of its
// source: usual when nothing was done to it, and the plain fact when it was
// shut down before the final copy (srcBackOnTick then starts it again).
func srcUntouched(j *Job, usual string) string {
	if j.SrcOffFirst {
		return "the source, which was shut down before the final copy, is started again (see the record for the result)"
	}
	return usual
}

// srcBackOnTick starts again the sources that were shut down for a cutover
// that is over without having happened. m.mu held.
func (m *Manager) srcBackOnTick() {
	for _, j := range m.Jobs {
		if !j.SrcOffFirst || j.State == "cutover" || j.State == "syncing" || j.RetryAt != nil || j.busy != "" || j.Stopping != nil {
			continue
		}
		j.SrcOffFirst = false
		if j.State == "done" {
			continue // the cutover happened: the source stays off
		}
		src := m.Nodes[j.SourceNode]
		if src == nil || !src.online() {
			j.logStep(trace.Warn, "power.source-on", "", "THE SOURCE IS STILL OFF: it was shut down before the final copy, the cutover did not happen, and its reader is not reporting, so hcimig cannot start it again. Start it on its own platform", nil)
		} else {
			m.enqueue(src, Command{Cmd: "start-source", Job: j.ID, Pass: j.PassNo})
			j.logStep(trace.Info, "power.source-on", trace.PhStart, "the cutover did not happen: the source, which was shut down before the final copy, is started again", trace.F{"source": src.Name})
		}
		m.save()
	}
}

// shutdownFirst: is the source of j shut down before its final copy?
func shutdownFirst(j *Job, src *Node) bool {
	if j.after() != "shutdown" || j.Params["shutdown_order"] == "after" {
		return false
	}
	if src == nil || src.Machine == nil || src.AgentFiles != nil {
		return false // an agent in the guest cannot outlive its machine's shutdown
	}
	return src.Machine.Platform == "vmware" || src.Machine.Platform == "hyperv"
}
