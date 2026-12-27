package manager

// A Windows that waits for a restart to finish what was installed in it.
//
// Updates, a role or a feature that ask for a restart are finished while Windows
// shuts down and at its next start. In a cutover that work falls into the
// source's shutdown before the final copy, or into the new VM's first start,
// where the page can only say that it was not heard yet. So a person is told
// while a restart can still be planned: in the Cut over and Plan dialogs, on
// the machine's page, on its wave's and its application group's, and by ctl. It
// is told and no more: no cutover waits for it.
//
// Machine.RestartWaitSince says it. An agent reads it in its running Windows
// with every inventory: it is gone minutes after the restart. Of a VM read
// through its platform the look at the copied disks tells (roles.go). What that
// said is kept on the node, because the reader's own inventories know nothing of
// it (seenOS), and as long as it stands every copy is followed by another look.

import (
	"fmt"
	"sort"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// waitFromLook takes from a look at the copied disks since when their Windows
// waits for a restart. A look that recognised no system says nothing. m.mu held.
func (m *Manager) waitFromLook(j *Job, src *Node, g *inventory.GuestLook) {
	if src == nil || src.Machine == nil || g == nil || g.Platform == "" || !platform.IsAgentless(src.Machine.Platform) {
		return
	}
	was := src.SeenWait
	src.SeenWait = g.RestartWaitSince
	src.Machine = seenOS(src, src.Machine)
	m.restartWaitSaid(j, was, src.SeenWait)
}

// restartWaitSaid writes into the machine's record that its Windows began to
// wait for a restart, or no longer does. Whether it wrote. m.mu held.
func (m *Manager) restartWaitSaid(j *Job, was, is *time.Time) bool {
	if j == nil || j.State == "done" || (was == nil) == (is == nil) {
		return false
	}
	msg, f := "Windows on the source no longer waits for a restart", trace.F(nil)
	if is != nil {
		msg = fmt.Sprintf("Windows on the source has been waiting for a restart since %s, to finish updates or a changed role or feature. Without a restart before the cutover this is done during it", is.UTC().Format("2006-01-02 15:04 MST"))
		f = trace.F{"restart_wait_since": is}
	}
	j.addLog(msg)
	m.jt(j).Log(trace.Event{Level: trace.Info, Step: "inventory", Ph: trace.PhOK, Msg: msg, F: f, InJobLog: true})
	return true
}

// restartWait: since when the source of j waits for a restart that a person can
// still give it before the cutover (nil: it does not, or it is too late). m.mu
// held.
func (m *Manager) restartWait(j *Job) *time.Time {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil || j.State == "cutover" || j.State == "done" || m.srcOffNow(j) { // (nobody starts it for that)
		return nil
	}
	return src.Machine.RestartWaitSince
}

// shutdownNeeds: what does not run in the source of j, so that its platform cannot
// ask its system to shut down, although that is chosen for the cutover to come.
// m.mu held.
func (m *Manager) shutdownNeeds(j *Job) string {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil || j.State == "cutover" || j.State == "done" || j.after() != "shutdown" || m.srcOffNow(j) {
		return ""
	}
	return src.Machine.ShutdownNeeds
}

// someJobs: those of a wave or a group of which something is true, by name: the
// first of them, and how many they are.
type someJobs struct {
	Count int      `json:"count"`
	Names []string `json:"names"`
	// IDs: all of them, where one order settles it for all.
	IDs []string `json:"ids,omitempty"`
}

const someJobsNames = 10

// someOf: nil for none. m.mu held.
func someOf(js []*Job, is func(*Job) bool) *someJobs {
	var names []string
	for _, j := range js {
		if is(j) {
			names = append(names, j.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	s := &someJobs{Count: len(names), Names: names}
	if len(names) > someJobsNames {
		s.Names = names[:someJobsNames]
	}
	return s
}

// putRight adds to the answer for a wave or a group whose sources a person can
// still put right before the cutover, on which something hangs that does not come
// along (attached.go), whose new VMs do not start as they do (otherstart.go), and whose
// computer names others have as well where they go (samename.go). m.mu held.
func (m *Manager) putRight(out map[string]interface{}, js []*Job) {
	out["restart_waits"] = someOf(js, func(j *Job) bool { return m.restartWait(j) != nil })
	out["shutdown_needs"] = someOf(js, func(j *Job) bool { return m.shutdownNeeds(j) != "" })
	out["attached"] = someOf(js, func(j *Job) bool { return len(m.jobKinds(j)) > 0 })
	out["other_start"] = someOf(js, func(j *Job) bool { return j.OtherStart != nil && j.State != "cutover" && j.State != "done" })
	out["same_name"] = someOf(js, func(j *Job) bool {
		return j.State != "cutover" && j.State != "done" && m.sameNameOf(j, false) != nil
	})
	var ids []string
	leases := someOf(js, func(j *Job) bool {
		k := m.keepMACOf(j)
		if k == nil || k.Why != "dhcp" || k.On || k.By != "settings" {
			return false
		}
		ids = append(ids, j.ID)
		return true
	})
	if leases != nil {
		leases.IDs = ids
	}
	out["dhcp"] = leases
}
