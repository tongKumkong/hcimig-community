package manager

// Updating a collector: the collector VM runs from RAM and keeps nothing on
// disk, so updating it means starting it again from the manager's current
// image. The manager replaces the VM with the calls a deployment and a
// removal already make (proven on a real ESXi), keeping the name, place,
// datastore, network, addresses and the list of VMs it reads:
//
//  1. upload   the new ISO next to the old one (a different file name,
//              derived from its content), so the old VM can always be
//              started again;
//  2. remove   the old VM (power off, delete);
//  3. create   the VM again with the same name and settings, new ISO;
//  4. power-on it;
//  5. enroll   wait until it reports in (same name: the manager knows it
//              and sends it its VMs again; their readers enrol again as the
//              same sources, and a copy cut short is retried by itself);
//  6. cleanup  delete the old ISO.
//
// A failed step puts the old collector back (its VM, or a VM created again
// from the old ISO, started again) and says what failed; the list of VMs is
// never touched. Recreating the VM rather than changing the CD of the
// existing one uses no vSphere call that has not run on a real ESXi. A
// collector on a Nutanix cluster is updated the same way through Prism
// (collectorsite.go): its ISO is an image named after its content.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
)

// CollectorUpdate is a running or failed update of a collector.
type CollectorUpdate struct {
	State    string `json:"state"` // running | failed
	Step     string `json:"step"`  // upload | remove | create | power-on | enroll | cleanup
	Progress int    `json:"progress,omitempty"`
	Late     bool   `json:"late,omitempty"` // the new VM has not reported in within the deploy deadline
	Detail   string `json:"detail,omitempty"`
	From     string `json:"from,omitempty"` // version it ran
	To       string `json:"to,omitempty"`   // the manager's version
	OldISO   string `json:"old_iso,omitempty"`
	NewISO   string `json:"new_iso,omitempty"`
	// Leftover: ISOs of earlier attempts the VM does not use, deleted at the end.
	Leftover []string  `json:"leftover,omitempty"`
	Auto     bool      `json:"auto,omitempty"` // started by the manager itself
	Started  time.Time `json:"started"`
	newCode  string    // join code id of a remote collector's new ISO
	// The gate with the copies (collectorgate.go): committed once the
	// collector VM is touched; putOff: why it must not be; interrupt: a
	// person asked to go ahead although a copy runs. Guarded by m.mu.
	committed bool
	putOff    string
	interrupt bool
}

// Options are the operator's switches in Settings.
type Options struct {
	// Own: the name by which machines call this manager, or the card (addresses.go;
	// default: by the IP of its first card).
	Own *ownSet `json:"own,omitempty"`
	// NoCollectorAutoUpdate: collectors are updated only when someone asks
	// (default: by themselves when idle).
	NoCollectorAutoUpdate bool `json:"no_collector_auto_update,omitempty"`
	// NoAgentAutoUpdate: agents that run as the service are not asked to
	// update themselves (agentupdate.go; default: they are, between copies).
	NoAgentAutoUpdate bool `json:"no_agent_auto_update,omitempty"`
	// ForgetSignins: platform passwords stay in memory only and have to be
	// typed again after every restart (default: kept on the data disk, see
	// vault.go).
	ForgetSignins bool `json:"forget_signins,omitempty"`
	// SecondFactorMust: who may order something needs a second factor to sign in
	// (secondfactor.go), from their next sign-in.
	SecondFactorMust bool `json:"second_factor_must,omitempty"`
	// NoChangeTracking: changed-block tracking is not switched on on VMware
	// source VMs. Default: it is (a setting of the VM that backup products
	// switch on too), so that a later copy of a running VM, and its
	// cutover, reads only what was written since the copy before.
	NoChangeTracking bool `json:"no_change_tracking,omitempty"`
	// SkipUnused: areas of a VMware disk that tracking reports as never
	// written are not read. Default off: that list was caught being wrong
	// on the lab (vmware.Options.SkipUnused).
	SkipUnused bool `json:"skip_unused,omitempty"`
	// ChangeRecord: per kind of source, how far its record of what changed
	// is trusted: off | checked | trusted; absent: the default (trusted when
	// the record is proven on real systems, else checked). trust.go.
	ChangeRecord map[string]string `json:"change_record,omitempty"`
	// WindowsLiveCopies: copies of a Windows machine with the agent are read
	// while Windows runs, without shadow copies, where the record of its writes
	// is trusted (readlive.go). Default off: every copy makes a shadow copy set.
	WindowsLiveCopies bool `json:"windows_live_copies,omitempty"`
	// NoGuestTools: the destination platform's guest tools are not
	// installed in the migrated system (default: they install themselves
	// at its first start).
	NoGuestTools bool `json:"no_guest_tools,omitempty"`
	// NoRestoreIP: a migrated Windows does not get its fixed (static) IP
	// settings back at its first start (default: it does, when the cards
	// can be told apart; finalize.sh, block winnet).
	NoRestoreIP bool `json:"no_restore_ip,omitempty"`
	// NoRemoveOldTools: the OLD platform's guest tools (VMware Tools,
	// open-vm-tools ...) stay in the migrated system (default: they are
	// taken out of the copy, never of the source; finalize.sh, block
	// oldtools).
	NoRemoveOldTools bool `json:"no_remove_old_tools,omitempty"`
	// NoAddressCheck: the boot image in a new VM does not look, before the
	// VM's start, whether the source's addresses answer on its network
	// (default: it looks, and a cutover waits for a person when one does;
	// addrcheck.go). A machine's own address_check setting wins.
	NoAddressCheck bool `json:"no_address_check,omitempty"`
	// NoAnswerLook: after a cutover the manager does not look whether the
	// new VM answers on its address (a few TCP connects; aftercheckrun.go).
	// A machine's own answer_look setting wins. CheckTellMinutes: how long
	// a new VM may stay "not checked yet" before a person is told once (0:
	// by how long this destination's new VMs take).
	NoAnswerLook     bool `json:"no_answer_look,omitempty"`
	CheckTellMinutes int  `json:"check_tell_minutes,omitempty"`
	// CopiesPerHost: how many copies may read from one platform host (an
	// ESXi host) at the same time; the others wait their turn. 0, the
	// default: the manager finds the number for each host by itself, from
	// how fast the host answers (pace.go). CopiesPerHostMax: the most it
	// goes to by itself (0 = 4).
	CopiesPerHost    int `json:"copies_per_host,omitempty"`
	CopiesPerHostMax int `json:"copies_per_host_max,omitempty"`
	// Ceilings of what the manager finds by itself (queue.go, create.go);
	// 0 = the default: copies at once writing to one datastore (16), read
	// at one other site (16), of this manager in all (100); new VMs created
	// at once on one destination platform (8).
	CopiesPerDatastoreMax    int `json:"copies_per_datastore_max,omitempty"`
	CopiesPerSiteMax         int `json:"copies_per_site_max,omitempty"`
	CopiesTotalMax           int `json:"copies_total_max,omitempty"`
	CreatesPerDestinationMax int `json:"creates_per_destination_max,omitempty"`
	// SourceFreePct, SourceFreeGiB: the free space hcimig keeps on a source
	// datastore (or Hyper-V volume) while a snapshot or checkpoint of a
	// running VM grows there (spacefloor.go): the larger of this share of
	// the store and this amount. 0 = the default (5 per cent, 10 GiB).
	SourceFreePct int `json:"source_free_pct,omitempty"`
	SourceFreeGiB int `json:"source_free_gib,omitempty"`
	// BatchParallelMax: the most readers a batch add starts at once
	// (batch.go; 0: 32).
	BatchParallelMax int `json:"batch_parallel_max,omitempty"`
	// HandoverParallelMax: the most hand-overs to SCP an act on many
	// machines runs at once (actops.go; 0: 8).
	HandoverParallelMax int `json:"handover_parallel_max,omitempty"`
	// ArchiveAfterDays: finished machines leave the state and the lists
	// this many days after their cutover (housekeeping.go; 0: 30).
	ArchiveAfterDays int `json:"archive_after_days,omitempty"`
	// TimeZone: the zone job names are made in (timezone.go; "": the
	// zone of whoever asks).
	TimeZone string `json:"time_zone,omitempty"`
	// ReportCustomer, ReportLogo: whose machines these are and a picture
	// (a data URL, PNG or JPEG) for the first page of the migration report
	// (reportmore.go).
	ReportCustomer string `json:"report_customer,omitempty"`
	ReportLogo     string `json:"report_logo,omitempty"`
	// ReportPaper: what else stands on every report (reportpaper.go).
	ReportPaper ReportPaper `json:"report_paper"`
	// CarryTags: after a hand-over to SCP the source VM's tags are put on
	// the new VM as SCP tags (handoff.go, scp.AddTags). Default off: the
	// calls are from SCP's document and were never run on a real SCP.
	CarryTags bool `json:"carry_tags,omitempty"`
	// Times: how fast copies go, and when, for all of them together; SiteTimes:
	// for those of the agents that report from one place (timesfor.go).
	Times     *Times            `json:"times,omitempty"`
	SiteTimes map[string]*Times `json:"site_times,omitempty"`
}

// versionOlder says whether build version a is older than b. Versions are
// dotted numbers (2026.12.02); anything else ("dev", "") is never older.
func versionOlder(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	if pa == nil || pb == nil {
		return false
	}
	for i := 0; i < len(pa) || i < len(pb); i++ {
		x, y := 0, 0
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			return x < y
		}
	}
	return false
}

func versionParts(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" || v[0] < '0' || v[0] > '9' {
		return nil
	}
	var out []int
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r < '0' || r > '9' }) {
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

// outdated: the collector reports an older build than the manager, and was
// not already started from this manager's image (then the image itself is
// older, and starting it again would not help). m.mu held.
func (m *Manager) outdated(col *Collector, n *Node) bool {
	if n == nil {
		return false
	}
	// Rebuild: its settings changed (an address typed on its console): it
	// gets a new image with them even when the build is the same.
	return col.Rebuild || (versionOlder(n.Version, m.cfg.Version) && col.Built != m.cfg.Version)
}

// collectorConsoleNet takes over an address that was typed on a collector's
// own console: the collector runs from memory, so the address would be gone
// after its next restart and it could not report in on a network without
// DHCP. The address becomes the collector's setting and its image is built
// again with it as soon as no copy runs through it (the same way a
// collector is updated). m.mu held.
func (m *Manager) collectorConsoleNet(n *Node, cn *ConsoleNet) {
	if cn == nil || strings.TrimSpace(cn.IP) == "" {
		return
	}
	for _, c := range m.Conns {
		col := c.Collector
		if col == nil || col.NodeID != n.ID || col.Remote {
			continue
		}
		if col.IP == cn.IP && col.GW == cn.GW && col.DNS == cn.DNS {
			return // already its setting (the new image reports the same)
		}
		was := col.IP
		col.IP, col.GW, col.DNS, col.Rebuild = cn.IP, cn.GW, cn.DNS, true
		m.save()
		if was == "" {
			was = "DHCP"
		}
		m.tr.Event(trace.Info, "collector.address", fmt.Sprintf("collector %q: the address %s typed on its console is taken over (was: %s); its image is built again with it when no copy runs through it, so it survives a restart",
			col.Name, cn.IP, was), trace.F{"collector": col.Name, "connection": c.Name, "ip": cn.IP, "gw": cn.GW, "dns": cn.DNS, "was": was})
	}
}

// collectorBusy is a copy running through the collector, if any. m.mu held.
func (m *Manager) collectorBusy(col *Collector) *Job {
	var found *Job
	for _, j := range m.Jobs {
		if s := m.Nodes[j.SourceNode]; s != nil && s.Via == col.Name && (j.State == "syncing" || j.State == "cutover") {
			if found == nil || j.Name < found.Name {
				found = j
			}
		}
	}
	return found
}

// updateCollector starts an update asked by a person (console or ctl).
// interrupt: go ahead although a copy runs through the collector.
func (m *Manager) updateCollector(c *Connection, interrupt bool) error {
	_, err := m.updateCollectorAsk(c, interrupt, false)
	return err
}

// updateCollectorAsk: interrupt (force) goes ahead over running copies;
// wait keeps the update pending until they end (collectorask.go).
func (m *Manager) updateCollectorAsk(c *Connection, interrupt, wait bool) (pending bool, err error) {
	if !collectorKind(c.Kind) {
		return false, errors.New("only a collector at a VMware site or on a Nutanix cluster can be updated")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	col, n := m.collectorOf(c)
	if col == nil {
		return false, errors.New("this connection has no collector")
	}
	if u := col.Update; u != nil && u.State == "running" {
		return false, errors.New("the collector is already being updated")
	}
	if col.deploying() || col.State == "removing" || col.State == "waiting" {
		return false, fmt.Errorf("the collector is %s; wait until that is finished", col.State)
	}
	if col.State == "failed" && col.Update == nil {
		return false, errors.New("this collector was not set up: remove it, or put a collector there again")
	}
	if c.password == "" {
		return false, errors.New(noPasswordText)
	}
	if pending, err := m.askCollector(c, col, "update", interrupt, wait); pending || err != nil {
		return pending, err
	}
	m.startUpdateLocked(c, col, n, false)
	col.Update.interrupt = interrupt
	return false, nil
}

// collectorRefused answers a refused update or removal: 409 with the
// machines when copies run, 400 otherwise. It reports whether it answered.
func collectorRefused(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	var busy errCollectorBusy
	if errors.As(err, &busy) {
		writeJSON(w, 409, map[string]interface{}{"error": err.Error(), "code": "busy", "jobs": busy.jobs, "job": busy.jobs[0]})
		return true
	}
	fail(w, 400, err)
	return true
}

// autoUpdateCollector updates a collector that reports an older build when
// nothing runs through it, unless automatic updates are off. Called when
// the collector polls. m.mu held.
func (m *Manager) autoUpdateCollector(n *Node) {
	if m.Options.NoCollectorAutoUpdate || n.Kind != "collector" {
		return
	}
	for _, c := range m.Conns {
		col := c.Collector
		if !collectorKind(c.Kind) || col == nil || col.NodeID != n.ID || col.State != "ready" || col.Update != nil ||
			c.password == "" || !m.outdated(col, n) || m.collectorBusy(col) != nil || time.Now().Before(col.updateAfter) || m.collectorKeep(col, false) != "" {
			continue
		}
		why := fmt.Sprintf("collector %s runs hcimig %s, the manager %s, and no copy runs through it: updating it", col.Name, n.Version, m.cfg.Version)
		if col.Rebuild && !versionOlder(n.Version, m.cfg.Version) {
			why = fmt.Sprintf("collector %s got new settings (address %s) and no copy runs through it: building its image again", col.Name, col.IP)
		}
		m.tr.Event(trace.Info, "collector.update", why,
			trace.F{"collector": col.Name, "connection": c.Name, "from": n.Version, "to": m.cfg.Version, "auto": true, "rebuild": col.Rebuild})
		m.startUpdateLocked(c, col, n, true)
	}
}

// startUpdateLocked records the update and runs it. m.mu held.
func (m *Manager) startUpdateLocked(c *Connection, col *Collector, n *Node, auto bool) {
	from := ""
	if n != nil {
		from = n.Version
	}
	if prev := col.Update; prev != nil && from == "" {
		from = prev.From
	}
	u := &CollectorUpdate{State: "running", Step: "upload", From: from, To: m.cfg.Version, OldISO: col.ISO, Auto: auto, Started: time.Now()}
	if prev := col.Update; prev != nil {
		seen := map[string]bool{col.ISO: true, "": true}
		for _, x := range append(append([]string(nil), prev.Leftover...), prev.OldISO, prev.NewISO) {
			if !seen[x] {
				seen[x] = true
				u.Leftover = append(u.Leftover, x)
			}
		}
	}
	col.Update = u
	m.save()
	go m.runUpdate(c, col, u)
}

func (m *Manager) runUpdate(c *Connection, col *Collector, u *CollectorUpdate) {
	f := trace.F{"collector": col.Name, "connection": c.Name, "from": u.From, "to": u.To, "auto": u.Auto}
	ff := func(extra trace.F) trace.F {
		out := trace.F{}
		for k, v := range f {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	// current: the update is still this one (the collector was not removed).
	current := func() bool { return m.curConn(c).Collector == col && col.Update == u }
	step := func(s string) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		if !current() {
			return false
		}
		u.Step, u.Progress = s, 0
		m.save()
		m.nudge()
		return true
	}
	failed := func(why string) {
		m.mu.Lock()
		if current() {
			u.State, u.Progress, u.Detail = "failed", 0, why
			if col.VMRef == "" {
				col.State, col.Detail = "failed", why
			}
			if jc := m.Codes[u.newCode]; jc != nil && !jc.Revoked && col.JoinCode != u.newCode {
				jc.Revoked = true
			}
			m.save()
		}
		m.mu.Unlock()
		m.tr.Event(trace.Error, "collector.update", fmt.Sprintf("updating collector %s failed: %s", col.Name, why), f)
		m.nudge()
	}
	con := siteConsole(c.Kind)
	unchanged := func() string {
		m.mu.Lock()
		defer m.mu.Unlock()
		if col.VMRef == "" {
			return "Nothing was changed in " + con + "."
		}
		return "Nothing was changed; the collector runs as before."
	}
	m.mu.Lock()
	cur := m.curConn(c)
	m.mu.Unlock()
	m.tr.Event(trace.Info, "collector.update", fmt.Sprintf("updating collector %s on %s: hcimig %s -> %s", col.Name, c.Name, orUnknown(u.From), orUnknown(u.To)),
		ff(trace.F{"place": col.Place, "datastore": col.Datastore, "network": col.Network, "vm_ref": col.VMRef, "iso": col.ISO}))

	// 1. The new ISO, next to the old one.
	sp := m.tr.Step("collector.update.upload", ff(trace.F{"datastore": col.Datastore}))
	cl, err := m.openSite(cur)
	if err != nil {
		sp.End(err)
		failed("signing in to " + con + ": " + err.Error() + ". " + unchanged())
		return
	}
	ok, err := cl.findPlace(col.Place)
	if err != nil {
		cl.close()
		sp.End(err)
		failed("listing the hosts: " + err.Error() + ". " + unchanged())
		return
	}
	if !ok {
		cl.close()
		err := fmt.Errorf("the host or cluster %s is not in vSphere any more", col.Place)
		sp.End(err)
		failed(err.Error() + ". Nothing was changed; remove the collector and put one there again.")
		return
	}
	extra := map[string]string{"mode": "collector", "name": col.Name, "ip": col.IP, "gw": col.GW, "dns": col.DNS}
	{
		// Every collector enrolls with its own join code (nodeidentity.go).
		m.mu.Lock()
		code, jc, err := m.collectorCodeLocked(col.Name, col.Remote)
		if err == nil {
			u.newCode = jc.ID
			extra["enroll"] = code
			if col.Remote {
				extra["manager"] = m.publicURL()
			}
			m.save()
		}
		m.mu.Unlock()
		if err != nil {
			cl.close()
			sp.End(err)
			failed("a new join code is needed for a collector at another site: " + err.Error() + ". Nothing was changed.")
			return
		}
		sp.Set("remote", true)
		sp.Set("join_code_id", u.newCode)
	}
	iso, err := m.SiteISO(extra)
	if err != nil {
		cl.close()
		sp.End(fmt.Errorf("preparing the collector ISO: %v", err))
		failed("preparing the collector ISO: " + err.Error() + ". " + unchanged())
		return
	}
	newISO := cl.isoName(col, iso, u.OldISO)
	m.mu.Lock()
	u.NewISO = newISO
	m.save()
	m.mu.Unlock()
	sp.Set("bytes", len(iso))
	sp.Set("path", cl.isoShown(col, newISO))
	every := func(pct int) {
		m.mu.Lock()
		u.Progress = pct
		m.mu.Unlock()
		sp.Progress(fmt.Sprintf("uploading the new collector ISO: %d%%", pct), trace.F{"percent": pct}, false)
		if pct%5 == 0 {
			m.nudge()
		}
	}
	if err := sp.End(cl.upload(col, newISO, iso, every)); err != nil {
		m.updateDeleteISO(cl, col, newISO, "the partly uploaded new ISO")
		cl.close()
		failed("uploading the new ISO: " + err.Error() + ". " + unchanged())
		return
	}

	// 2. The point of no return: from here the collector is away for a few
	// minutes. Not while a copy of its readers runs or a cutover is near
	// (collectorgate.go): then the update is put off.
	m.mu.Lock()
	why := ""
	if current() {
		if why = m.collectorKeep(col, u.interrupt); why != "" {
			col.Update, col.updateAfter = nil, time.Now().Add(collectorPutOffFor)
			m.save()
		} else {
			u.committed = true
		}
	}
	m.mu.Unlock()
	if why != "" {
		m.updateDeleteISO(cl, col, newISO, "the new ISO of the update that was put off")
		cl.close()
		m.tr.Event(trace.Info, "collector.update", fmt.Sprintf("the update of collector %s is put off: %s. The collector runs on as before; the update is tried again when nothing runs through it", col.Name, why),
			ff(trace.F{"why": why}))
		m.nudge()
		return
	}
	// 2b. The old VM goes (the name must be free for the new one).
	if !step("remove") {
		cl.close()
		return
	}
	m.mu.Lock()
	oldRef := col.VMRef
	m.mu.Unlock()
	if oldRef != "" {
		sp = m.tr.Step("collector.update.remove", ff(trace.F{"vm_ref": oldRef}))
		if err := sp.End(cl.removeVM(oldRef)); err != nil {
			note := m.updateRestartOld(cl, col, oldRef)
			m.updateDeleteISO(cl, col, newISO, "the new ISO")
			cl.close()
			failed("deleting the old collector VM: " + err.Error() + ". " + note)
			return
		}
		m.mu.Lock()
		col.VMRef = ""
		if cpus, mem := cl.size(); cpus > 0 && mem > 0 {
			col.CPUs, col.MemoryMB = cpus, mem
		}
		m.save()
		m.mu.Unlock()
	} else {
		m.tr.Step("collector.update.remove", ff(nil)).Skip("the collector has no VM in " + con + " (an earlier attempt deleted it)")
	}

	// 3. The VM again, same name and settings, new ISO.
	if !step("create") {
		cl.close()
		return
	}
	sp = m.tr.Step("collector.update.create", ff(trace.F{"place": col.Place, "datastore": col.Datastore, "network": col.Network, "iso": newISO}))
	ref, err := cl.create(col, newISO)
	sp.Set("vm_ref", ref)
	if err := sp.End(err); err != nil {
		note := m.updateRecreateOld(cl, col, u, "")
		cl.close()
		failed("creating the new collector VM: " + err.Error() + ". " + note)
		return
	}
	m.mu.Lock()
	col.VMRef, col.ISO = ref, newISO
	m.save()
	m.mu.Unlock()

	// 4. Start it.
	if !step("power-on") {
		cl.close()
		return
	}
	sp = m.tr.Step("collector.update.power-on", ff(trace.F{"vm_ref": ref}))
	if err := sp.End(cl.powerOn(ref)); err != nil {
		note := m.updateRecreateOld(cl, col, u, ref)
		cl.close()
		failed("starting the new collector VM: " + err.Error() + ". " + note)
		return
	}
	poweredAt := time.Now()
	cl.close() // the wait can be longer than a vSphere session lives

	// 5. Wait until it reports in.
	if !step("enroll") {
		return
	}
	sp = m.tr.Step("collector.update.enroll", ff(trace.F{"vm_ref": ref}))
	deadline, giveUp := poweredAt.Add(m.collectorWait), poweredAt.Add(4*m.collectorWait)
	var version string
	for {
		time.Sleep(200 * time.Millisecond)
		m.mu.Lock()
		if !current() {
			m.mu.Unlock()
			sp.Skip("the update was replaced or the collector removed")
			return
		}
		if col.Enrolled.After(poweredAt) {
			if n := m.Nodes[col.NodeID]; n != nil {
				version = n.Version
			}
			m.mu.Unlock()
			break
		}
		now := time.Now()
		if now.After(deadline) && !u.Late {
			u.Late = true
			u.Detail = fmt.Sprintf("The new collector VM %s was started %s ago and has not reported in. Open its console in %s: "+
				"it shows the network state, and you can set its IP address there (key 2) or the manager's address (key 3).", col.Name, roundMin(m.collectorWait), con)
			m.save()
			m.mu.Unlock()
			sp.Event(trace.Warn, u.Detail, nil)
			m.nudge()
			continue
		}
		if now.After(giveUp) {
			u.State, u.Progress = "failed", 0
			u.Detail = fmt.Sprintf("The new collector VM %s was started %s ago and has not reported in. Open its console in %s to see why; "+
				"the old ISO %s is kept on the datastore.", col.Name, roundMin(4*m.collectorWait), con, u.OldISO)
			m.save()
			m.mu.Unlock()
			sp.End(errors.New("the new collector VM did not report in"))
			m.nudge()
			return
		}
		m.mu.Unlock()
	}
	sp.Set("version", version)
	stale := u.To != "" && versionOlder(version, u.To)
	if stale {
		sp.End(fmt.Errorf("the new collector VM reports hcimig %s, the manager is %s", version, u.To))
	} else {
		sp.EndMsg(nil, fmt.Sprintf("the new collector VM reported in (hcimig %s); its VMs are sent to it again", orUnknown(version)))
	}

	// 6. The old ISO goes (the new VM runs); a remote collector's old join code too.
	step("cleanup")
	m.mu.Lock()
	cur = m.curConn(c)
	if col.Remote && u.newCode != "" {
		if jc := m.Codes[col.JoinCode]; jc != nil && !jc.Revoked && col.JoinCode != u.newCode {
			jc.Revoked = true
		}
		col.JoinCode = u.newCode
	}
	m.mu.Unlock()
	var drop []string // what the new VM does not use
	for _, x := range append([]string{u.OldISO}, u.Leftover...) {
		if x != "" && x != newISO {
			drop = append(drop, x)
		}
	}
	note := "no old ISO to delete"
	if len(drop) > 0 {
		cl, err := m.openSite(cur)
		if err != nil {
			m.tr.Step("collector.update.cleanup", ff(trace.F{"paths": drop})).Skip(
				"cannot sign in to " + con + " (" + err.Error() + "): the old ISO is left on the datastore " + col.Datastore + "; delete " + strings.Join(drop, ", ") + " there in " + con)
			note = "the old ISO is left on the datastore"
		} else {
			for i, x := range drop {
				what := "the old ISO"
				if x != u.OldISO {
					what = "an ISO of an earlier attempt"
				}
				if r := m.updateDeleteISO(cl, col, x, what); i == 0 {
					note = r
				}
			}
			cl.close()
		}
	}
	if stale {
		m.mu.Lock()
		col.Built = u.To // starting it again from the same image would not help
		col.Rebuild = false
		m.mu.Unlock()
		failed(fmt.Sprintf("the new collector VM reports in but still runs hcimig %s: the boot image hcimig-boot.iso next to the manager is older than the manager (%s). "+
			"Replace it with the image of the same build, then try again. The collector works meanwhile.", orUnknown(version), u.To))
		return
	}
	m.mu.Lock()
	if current() {
		col.Update = nil
		col.Built = u.To
		col.Rebuild = false
		m.save()
	}
	m.mu.Unlock()
	m.tr.Done("collector.update", fmt.Sprintf("collector %s updated from hcimig %s to %s; %s", col.Name, orUnknown(u.From), orUnknown(version), note), ff(trace.F{"vm_ref": ref, "iso": newISO}))
	m.nudge()
}

func orUnknown(v string) string {
	if v == "" {
		return "(unknown)"
	}
	return v
}

// collectorISOName names a collector's ISO after its content, so a new image
// never overwrites the one the running VM uses.
func collectorISOName(name string, iso []byte, old string) string {
	h := sha256.Sum256(iso)
	p := "hcimig/" + name + "-" + hex.EncodeToString(h[:5]) + ".iso"
	if p == old {
		p = "hcimig/" + name + "-" + hex.EncodeToString(h[:5]) + "b.iso"
	}
	return p
}

// updateRestartOld starts the old VM again after deleting it failed (it may
// have been powered off). It returns what happened, for the card.
func (m *Manager) updateRestartOld(cl collectorSite, col *Collector, ref string) string {
	sp := m.tr.Step("collector.update.restore", trace.F{"collector": col.Name, "vm_ref": ref, "how": "start the old VM again"})
	if err := sp.End(cl.powerOn(ref)); err != nil {
		return "The old collector VM could not be started again either (" + err.Error() + "); start it in " + cl.console() + "."
	}
	return "The old collector runs again."
}

// updateRecreateOld puts the old collector back after the new VM could not
// be created or started: the new VM (newRef, if any) is deleted and a VM is
// created again from the old ISO and started. m.mu not held.
func (m *Manager) updateRecreateOld(cl collectorSite, col *Collector, u *CollectorUpdate, newRef string) string {
	iso := u.OldISO
	if iso == "" {
		iso = u.NewISO // nothing older to go back to
	}
	sp := m.tr.Step("collector.update.restore", trace.F{"collector": col.Name, "iso": iso, "new_vm_ref": newRef, "how": "create the VM again from the old ISO"})
	if newRef != "" {
		if err := cl.removeVM(newRef); err != nil {
			sp.End(fmt.Errorf("deleting the new VM: %v", err))
			return "The new VM " + col.Name + " is left in " + cl.console() + " and could not be deleted (" + err.Error() + "); try again."
		}
		m.mu.Lock()
		col.VMRef = ""
		m.save()
		m.mu.Unlock()
	}
	ref, err := cl.create(col, iso)
	if err == nil {
		m.mu.Lock()
		col.VMRef, col.ISO = ref, iso
		m.save()
		m.mu.Unlock()
		err = cl.powerOn(ref)
	}
	sp.Set("vm_ref", ref)
	if sp.End(err) != nil {
		if ref == "" {
			return "The collector could not be created again from the old ISO either (" + err.Error() + "): it is not running. Try again."
		}
		return "The collector was created again from the old ISO but could not be started (" + err.Error() + "); start it in " + cl.console() + " or try again."
	}
	if iso != u.NewISO && u.NewISO != "" {
		m.updateDeleteISO(cl, col, u.NewISO, "the new ISO")
	}
	return "The old collector was created again from its ISO and started; it reports in by itself."
}

// updateDeleteISO deletes one ISO of the collector (never its folder while
// another ISO is in it). A failure is a warning. It returns what happened.
func (m *Manager) updateDeleteISO(cl collectorSite, col *Collector, rel, what string) string {
	path := cl.isoShown(col, rel)
	sp := m.tr.Step("collector.update.cleanup", trace.F{"collector": col.Name, "path": path, "what": what})
	res, err := cl.deleteISO(col, rel)
	sp.Set("iso", res.ISO)
	sp.Set("folder", res.Folder)
	if err != nil {
		sp.Event(trace.Warn, what+" could not be deleted: "+err.Error()+"; delete "+path+" in "+cl.console(), nil)
		sp.EndMsg(nil, what+" left on the datastore")
		return what + " " + path + " could not be deleted: " + err.Error()
	}
	msg := what + " " + path + " deleted"
	if res.ISO == "not-found" {
		msg = what + " " + path + " was already gone"
	}
	sp.EndMsg(nil, msg)
	return msg
}

// updateView is the collector's update for the console, nil when there is
// nothing to say. m.mu held.
func (m *Manager) updateView(c *Connection, col *Collector, n *Node) map[string]interface{} {
	if !collectorKind(c.Kind) {
		return nil
	}
	auto := !m.Options.NoCollectorAutoUpdate
	var v map[string]interface{}
	if u := col.Update; u != nil {
		v = map[string]interface{}{"state": u.State, "step": u.Step, "progress": u.Progress, "late": u.Late, "detail": u.Detail,
			"from": u.From, "to": u.To, "auto": u.Auto, "started": u.Started}
	} else {
		if col.State != "ready" || !m.outdated(col, n) {
			return nil
		}
		v = map[string]interface{}{"state": "available", "from": n.Version, "to": m.cfg.Version, "auto": auto}
		if c.password == "" {
			v["state"] = "waiting-signin"
		} else if auto && m.collectorBusy(col) != nil {
			v["state"] = "waiting-copy"
		}
	}
	if j := m.collectorBusy(col); j != nil {
		v["job"] = j.Name
	}
	return v
}

// hCollectorUpdate: POST /api/connections/<name>/collector/update
// {"interrupt": true} to go ahead while a copy runs through it.
func (m *Manager) hCollectorUpdate(w http.ResponseWriter, r *http.Request, c *Connection) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var in struct {
		Interrupt bool `json:"interrupt"` // force
		Force     bool `json:"force"`
		Wait      bool `json:"wait"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in); err != nil && err != io.EOF {
			fail(w, 400, err)
			return
		}
	}
	force := in.Interrupt || in.Force
	pending, err := m.updateCollectorAsk(c, force, in.Wait)
	if collectorRefused(w, err) {
		return
	}
	m.tr.Event(trace.Info, "collector.update", fmt.Sprintf("update of the collector of %s asked from %s (interrupt running copies: %v, wait for them: %v)", c.Name, r.RemoteAddr, force, in.Wait),
		trace.F{"connection": c.Name, "interrupt": force, "wait": in.Wait, "pending": pending})
	m.audit(r, "collector.update", c.Name, trace.F{"force": force, "wait": in.Wait, "pending": pending})
	writeJSON(w, 200, map[string]bool{"ok": true, "pending": pending})
}

// optionLimit: a number setting of POST /api/options and its bounds.
type optionLimit struct {
	v    *int
	max  int
	what string
}

// optionCeilings: the ceilings, in the order hOptions hands them over.
var optionCeilings = []optionLimit{{nil, 1000, "copies at once writing to one datastore"},
	{nil, 1000, "copies at once read at one other site"},
	{nil, 10000, "copies at once in all"},
	{nil, 100, "new VMs created at once on one destination"},
	{nil, 500, "readers a batch add starts at once"},
	{nil, 100, "hand-overs to SCP at once"},
	{nil, 3650, "days before a finished machine is archived"}}

// optionFloors: the room kept free on a source datastore.
var optionFloors = []optionLimit{{nil, spaceguard.MaxSharePct, "per cent of a source datastore kept free while a snapshot is held"},
	{nil, spaceguard.MaxAmountGiB, "GiB kept free on a source datastore while a snapshot is held"}}

// checkOptionsIn: every field of POST /api/options that can be refused, in
// the order they were refused before: nil when all of them can be applied.
func checkOptionsIn(record map[string]string, perHost, perHostMax, tell *int, tz *string, ceilings, floors []*int) error {
	if len(record) > 0 {
		if err := checkRecordModes(record); err != nil {
			return err
		}
	}
	if perHost != nil && (*perHost < 0 || *perHost > 16) {
		return errors.New("copies at the same time from one host: a number from 1 to 16, or 0 to let the manager find it")
	}
	if perHostMax != nil && (*perHostMax < 0 || *perHostMax > 16) {
		return errors.New("the most copies at the same time from one host the manager goes to by itself: a number from 1 to 16, or 0 for the default (4)")
	}
	for i, v := range ceilings {
		if c := optionCeilings[i]; v != nil && (*v < 0 || *v > c.max) {
			return fmt.Errorf("the most %s: a number from 1 to %d, or 0 for the default", c.what, c.max)
		}
	}
	for i, v := range floors {
		if c := optionFloors[i]; v != nil && (*v < 0 || *v > c.max) {
			return fmt.Errorf("the %s: a number from 1 to %d, or 0 for the default", c.what, c.max)
		}
	}
	if tell != nil && (*tell < 0 || *tell > 24*60) {
		return errors.New("check_tell_minutes: 0 (by how long this destination's new VMs take) to 1440")
	}
	if tz != nil {
		if t := strings.TrimSpace(*tz); t != "" && zoneOf(t) == nil {
			return fmt.Errorf("time_zone: a zone name such as Asia/Bangkok, an offset such as +07:00, or empty for the zone of whoever asks (not %q)", t)
		}
	}
	return nil
}

// hOptions: GET /api/options, POST {"collector_auto_update": bool}.
func (m *Manager) hOptions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var in struct {
			CollectorAutoUpdate *bool `json:"collector_auto_update"`
			AgentAutoUpdate     *bool `json:"agent_auto_update"`
			KeepSignins         *bool `json:"keep_signins"`
			SecondFactorMust    *bool `json:"second_factor_required"`
			SkipUnused          *bool `json:"skip_unused"`
			TrackChanges        *bool `json:"track_changes"`
			// ChangeRecord: kind -> off | checked | trusted | default.
			ChangeRecord     map[string]string `json:"change_record"`
			GuestTools       *bool             `json:"guest_tools"`
			RestoreIP        *bool             `json:"restore_ip"`
			RemoveOldTools   *bool             `json:"remove_old_tools"`
			AddressCheck     *bool             `json:"address_check"`
			AnswerLook       *bool             `json:"answer_look"`
			CheckTellMinutes *int              `json:"check_tell_minutes"`
			CarryTags        *bool             `json:"carry_tags"`
			WindowsLive      *bool             `json:"windows_live_copies"`
			CopiesPerHost    *int              `json:"copies_per_host"`
			CopiesPerHostMax *int              `json:"copies_per_host_max"`
			// Ceilings (0 = default).
			CopiesPerDatastoreMax    *int    `json:"copies_per_datastore_max"`
			CopiesPerSiteMax         *int    `json:"copies_per_site_max"`
			CopiesTotalMax           *int    `json:"copies_total_max"`
			CreatesPerDestinationMax *int    `json:"creates_per_destination_max"`
			BatchParallelMax         *int    `json:"batch_parallel_max"`
			HandoverParallelMax      *int    `json:"handover_parallel_max"`
			ArchiveAfterDays         *int    `json:"archive_after_days"`
			TimeZone                 *string `json:"time_zone"`
			// The floor on a source datastore (0 = default).
			SourceFreePct *int `json:"source_free_pct"`
			SourceFreeGiB *int `json:"source_free_gib"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		{
			// The audit record: which settings were sent, with their new
			// values (none of them is a secret).
			set := map[string]interface{}{}
			if b, err := json.Marshal(in); err == nil {
				json.Unmarshal(b, &set)
			}
			for k, v := range set {
				if mm, ok := v.(map[string]interface{}); v == nil || ok && len(mm) == 0 {
					delete(set, k)
				}
			}
			m.auditAs(r, "settings.change", "", trace.F{"set": set})
		}
		// Every field is checked before any is applied: a refused request
		// changes nothing.
		if err := checkOptionsIn(in.ChangeRecord, in.CopiesPerHost, in.CopiesPerHostMax, in.CheckTellMinutes, in.TimeZone,
			[]*int{in.CopiesPerDatastoreMax, in.CopiesPerSiteMax, in.CopiesTotalMax, in.CreatesPerDestinationMax, in.BatchParallelMax, in.HandoverParallelMax, in.ArchiveAfterDays},
			[]*int{in.SourceFreePct, in.SourceFreeGiB}); err != nil {
			fail(w, 400, err)
			return
		}
		if in.SecondFactorMust != nil {
			a := acctOf(r)
			m.mu.Lock()
			// Not before it is known to work here, for the one who asks for it. (The
			// admin token has none: a program.)
			if *in.SecondFactorMust && *m.factorOf(a) == nil && (a != nil || m.validSession(sessionOf(r))) {
				m.mu.Unlock()
				fail(w, 409, errors.New("second_factor_required: set up the second factor of your own sign-in first, so that it is known to work before everybody needs one"))
				return
			}
			m.Options.SecondFactorMust = *in.SecondFactorMust
			m.save()
			m.mu.Unlock()
		}
		if in.AgentAutoUpdate != nil {
			m.mu.Lock()
			m.Options.NoAgentAutoUpdate = !*in.AgentAutoUpdate
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("automatic agent updates switched %s", map[bool]string{true: "on", false: "off"}[*in.AgentAutoUpdate]),
				trace.F{"agent_auto_update": *in.AgentAutoUpdate})
		}
		if in.CollectorAutoUpdate != nil {
			m.mu.Lock()
			m.Options.NoCollectorAutoUpdate = !*in.CollectorAutoUpdate
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("automatic collector updates switched %s", map[bool]string{true: "on", false: "off"}[*in.CollectorAutoUpdate]),
				trace.F{"collector_auto_update": *in.CollectorAutoUpdate})
			m.nudge()
		}
		if in.SkipUnused != nil {
			m.mu.Lock()
			m.Options.SkipUnused = *in.SkipUnused
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("skipping unused areas of VMware disks switched %s (applies to VMs added from now on)", map[bool]string{true: "on", false: "off"}[*in.SkipUnused]),
				trace.F{"skip_unused": *in.SkipUnused})
		}
		if len(in.ChangeRecord) > 0 {
			m.mu.Lock()
			err := m.setRecordModes(in.ChangeRecord)
			if err == nil {
				m.save()
			}
			m.mu.Unlock()
			if err != nil {
				fail(w, 400, err)
				return
			}
			m.tr.Event(trace.Info, "api", "the trust in the sources' records of what changed was changed", trace.F{"change_record": in.ChangeRecord})
		}
		if in.TrackChanges != nil {
			m.mu.Lock()
			m.Options.NoChangeTracking = !*in.TrackChanges
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", map[bool]string{true: "hcimig switches changed-block tracking on for VMware and SCP source VMs added from now on", false: "hcimig no longer switches changed-block tracking on for source VMs added from now on"}[*in.TrackChanges],
				trace.F{"track_changes": *in.TrackChanges})
		}
		if in.GuestTools != nil {
			m.mu.Lock()
			m.Options.NoGuestTools = !*in.GuestTools
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("installing the platform's guest tools at the first start switched %s", map[bool]string{true: "on", false: "off"}[*in.GuestTools]),
				trace.F{"guest_tools": *in.GuestTools})
		}
		if in.CopiesPerHost != nil {
			if *in.CopiesPerHost < 0 || *in.CopiesPerHost > 16 {
				fail(w, 400, errors.New("copies at the same time from one host: a number from 1 to 16, or 0 to let the manager find it"))
				return
			}
			m.mu.Lock()
			m.Options.CopiesPerHost = *in.CopiesPerHost
			m.queueTick() // a higher number lets waiting copies start now
			m.save()
			m.mu.Unlock()
			what := fmt.Sprintf("set to %d", *in.CopiesPerHost)
			if *in.CopiesPerHost == 0 {
				what = "left to the manager to find for each host"
			}
			m.tr.Event(trace.Info, "api", "copies at the same time from one host: "+what, trace.F{"copies_per_host": *in.CopiesPerHost})
		}
		if in.CopiesPerHostMax != nil {
			if *in.CopiesPerHostMax < 0 || *in.CopiesPerHostMax > 16 {
				fail(w, 400, errors.New("the most copies at the same time from one host the manager goes to by itself: a number from 1 to 16, or 0 for the default (4)"))
				return
			}
			m.mu.Lock()
			m.Options.CopiesPerHostMax = *in.CopiesPerHostMax
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("the most copies at once from one host the manager goes to by itself set to %d", m.paceCeil()), trace.F{"copies_per_host_max": *in.CopiesPerHostMax})
		}
		for i, to := range []*int{&m.Options.CopiesPerDatastoreMax, &m.Options.CopiesPerSiteMax, &m.Options.CopiesTotalMax,
			&m.Options.CreatesPerDestinationMax, &m.Options.BatchParallelMax, &m.Options.HandoverParallelMax, &m.Options.ArchiveAfterDays} {
			c := optionCeilings[i]
			c.v = []*int{in.CopiesPerDatastoreMax, in.CopiesPerSiteMax, in.CopiesTotalMax, in.CreatesPerDestinationMax, in.BatchParallelMax, in.HandoverParallelMax, in.ArchiveAfterDays}[i]
			if c.v == nil {
				continue
			}
			m.mu.Lock()
			*to = *c.v
			m.queueTick()
			m.autoStartTick()
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("the most %s set to %d (0 = the default)", c.what, *c.v), trace.F{"what": c.what, "value": *c.v})
		}
		for i, to := range []*int{&m.Options.SourceFreePct, &m.Options.SourceFreeGiB} {
			c := optionFloors[i]
			c.v = []*int{in.SourceFreePct, in.SourceFreeGiB}[i]
			if c.v == nil {
				continue
			}
			m.mu.Lock()
			*to = *c.v
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("the %s set to %d (0 = the default); it applies from the next copy that starts", c.what, *c.v), trace.F{"what": c.what, "value": *c.v})
		}
		if in.RemoveOldTools != nil {
			m.mu.Lock()
			m.Options.NoRemoveOldTools = !*in.RemoveOldTools
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("taking the old platform's guest tools out of a migrated system switched %s (applies to cutovers from now on)", map[bool]string{true: "on", false: "off"}[*in.RemoveOldTools]),
				trace.F{"remove_old_tools": *in.RemoveOldTools})
		}
		if in.RestoreIP != nil {
			m.mu.Lock()
			m.Options.NoRestoreIP = !*in.RestoreIP
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("giving a migrated Windows its fixed IP settings back switched %s", map[bool]string{true: "on", false: "off"}[*in.RestoreIP]),
				trace.F{"restore_ip": *in.RestoreIP})
		}
		if in.AddressCheck != nil {
			m.mu.Lock()
			m.Options.NoAddressCheck = !*in.AddressCheck
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("looking, before a new VM is started, whether its source's address answers on its network switched %s", map[bool]string{true: "on", false: "off"}[*in.AddressCheck]),
				trace.F{"address_check": *in.AddressCheck})
		}
		if in.AnswerLook != nil {
			m.mu.Lock()
			m.Options.NoAnswerLook = !*in.AnswerLook
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("looking, after a cutover, whether the new VM answers on its address switched %s", map[bool]string{true: "on", false: "off"}[*in.AnswerLook]),
				trace.F{"answer_look": *in.AnswerLook})
		}
		if in.CheckTellMinutes != nil {
			v := *in.CheckTellMinutes
			if v < 0 || v > 24*60 {
				fail(w, 400, errors.New("check_tell_minutes: 0 (by how long this destination's new VMs take) to 1440"))
				return
			}
			m.mu.Lock()
			m.Options.CheckTellMinutes = v
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("the wait before a person is told that a migrated machine is not checked yet set to %d minutes (0: adaptive)", v), trace.F{"check_tell_minutes": v})
		}
		if in.CarryTags != nil {
			m.mu.Lock()
			m.Options.CarryTags = *in.CarryTags
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("putting a source VM's tags on its new VM in SCP switched %s", map[bool]string{true: "on", false: "off"}[*in.CarryTags]),
				trace.F{"carry_tags": *in.CarryTags})
		}
		if in.WindowsLive != nil {
			m.mu.Lock()
			m.Options.WindowsLiveCopies = *in.WindowsLive
			m.save()
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("reading the copies between of Windows machines while Windows runs, without shadow copies, switched %s", map[bool]string{true: "on", false: "off"}[*in.WindowsLive]),
				trace.F{"windows_live_copies": *in.WindowsLive})
		}
		if in.TimeZone != nil {
			tz := strings.TrimSpace(*in.TimeZone)
			if tz != "" && zoneOf(tz) == nil {
				fail(w, 400, fmt.Errorf("time_zone: a zone name such as Asia/Bangkok, an offset such as +07:00, or empty for the zone of whoever asks (not %q)", tz))
				return
			}
			m.mu.Lock()
			m.Options.TimeZone = tz
			m.setShownZone()
			m.save()
			m.mu.Unlock()
		}
		if in.KeepSignins != nil {
			m.mu.Lock()
			m.Options.ForgetSignins = !*in.KeepSignins
			m.save()
			m.vaultSave() // writes them now, or erases what was kept
			m.mu.Unlock()
			m.tr.Event(trace.Info, "api", fmt.Sprintf("keeping platform sign-ins on the data disk switched %s", map[bool]string{true: "on", false: "off"}[*in.KeepSignins]),
				trace.F{"keep_signins": *in.KeepSignins})
		}
	default:
		wrongMethod(w, "GET or POST")
		return
	}
	m.mu.Lock()
	out := m.optionsView()
	m.mu.Unlock()
	writeJSON(w, 200, out)
}

// optionsView: the switches as the console shows them. m.mu held.
func (m *Manager) optionsView() map[string]interface{} {
	out := m.optionsView0()
	if m.Options.CarryTags {
		// Sent only when on (the default is off): the state every console
		// reads at sign-in is at its size budget.
		out["carry_tags"] = true
	}
	if m.Options.WindowsLiveCopies {
		out["windows_live_copies"] = true // the same
	}
	if m.Options.SecondFactorMust {
		out["second_factor_required"] = true // the same
	}
	if m.Options.Times != nil {
		out["times"] = m.Options.Times
	}
	if len(m.Options.SiteTimes) > 0 {
		out["site_times"] = m.Options.SiteTimes
	}
	return out
}

func (m *Manager) optionsView0() map[string]interface{} {
	return map[string]interface{}{"collector_auto_update": !m.Options.NoCollectorAutoUpdate, "agent_auto_update": !m.Options.NoAgentAutoUpdate, "version": m.cfg.Version,
		// keep_signins: the switch; signins_kept: they really are on a disk
		// (the switch is on AND this manager's data survives a restart).
		"skip_unused": m.Options.SkipUnused, "track_changes": !m.Options.NoChangeTracking, "guest_tools": !m.Options.NoGuestTools,
		"restore_ip": !m.Options.NoRestoreIP, "remove_old_tools": !m.Options.NoRemoveOldTools, "address_check": !m.Options.NoAddressCheck, "answer_look": !m.Options.NoAnswerLook, "check_tell_minutes": m.Options.CheckTellMinutes, "copies_per_host": m.Options.CopiesPerHost, "copies_per_host_max": m.paceCeil(),
		"copies_per_datastore_max": orDefault(m.Options.CopiesPerDatastoreMax, storeCeil), "copies_per_site_max": orDefault(m.Options.CopiesPerSiteMax, siteCeil),
		"copies_total_max": orDefault(m.Options.CopiesTotalMax, totalCeil), "creates_per_destination_max": m.createCeil(),
		"archive_after_days": orDefault(m.Options.ArchiveAfterDays, defaultArchiveDays), "time_zone": m.Options.TimeZone,
		"keep_signins": !m.Options.ForgetSignins, "signins_kept": m.keepSignins(), "persistent": !m.cfg.DataInMemory,
		"change_record":         m.recordModesView(),
		"batch_parallel_max":    orDefault(m.Options.BatchParallelMax, batchParallelMax),
		"handover_parallel_max": orDefault(m.Options.HandoverParallelMax, opParallelMax),
		"source_free_pct":       orDefault(m.Options.SourceFreePct, spaceguard.DefaultSharePct),
		"source_free_gib":       orDefault(m.Options.SourceFreeGiB, spaceguard.DefaultAmountGiB),
		"ceilings":              m.ceilingsView()}
}

// ceilingView is one ceiling for a page to show and change: its value
// now, the default, the most it can be, and whether a person set it
// (POST /api/options with its key; 0 goes back to the default).
type ceilingView struct {
	Key     string `json:"key"`
	Value   int    `json:"value"`
	Default int    `json:"default"`
	Max     int    `json:"max"`
	Set     bool   `json:"set"`
}

// ceilingsView: the ceilings the manager never goes above, in the order a
// page shows them. m.mu held.
func (m *Manager) ceilingsView() []ceilingView {
	o := &m.Options
	out := []ceilingView{}
	for _, c := range []struct {
		key       string
		v, d, max int
	}{{"copies_per_host_max", o.CopiesPerHostMax, paceCeiling, 16},
		{"copies_per_datastore_max", o.CopiesPerDatastoreMax, storeCeil, 1000},
		{"copies_per_site_max", o.CopiesPerSiteMax, siteCeil, 1000},
		{"copies_total_max", o.CopiesTotalMax, totalCeil, 10000},
		{"creates_per_destination_max", o.CreatesPerDestinationMax, createCeil, 100},
		{"batch_parallel_max", o.BatchParallelMax, batchParallelMax, 500},
		{"handover_parallel_max", o.HandoverParallelMax, opParallelMax, 100},
		// Not ceilings but a floor, changed in the same place: the free
		// space kept on a source datastore (spacefloor.go).
		{"source_free_pct", o.SourceFreePct, spaceguard.DefaultSharePct, spaceguard.MaxSharePct},
		{"source_free_gib", o.SourceFreeGiB, spaceguard.DefaultAmountGiB, spaceguard.MaxAmountGiB}} {
		out = append(out, ceilingView{Key: c.key, Value: orDefault(c.v, c.d), Default: c.d, Max: c.max, Set: c.v > 0})
	}
	return out
}
