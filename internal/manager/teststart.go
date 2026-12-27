package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// A test start shows what the migrated machine looks like on the new
// platform without asking anything of the source: no final copy, no held
// writes, no command to it at all.
//
// The platform clones the migration's new VM as it is after the last copy
// (dest.TestCloner). The clone starts from the boot image, reports in and
// is recognised by its MAC addresses as the test copy of that job: it gets
// one order, "adapt" (the guest adaptation a cutover runs, on its own
// disks, no copy), and never a copy. The manager then switches it to its
// disk with every network card disconnected and starts it. The job goes on
// as before (it stays "synced", copies continue, a cutover is possible).
// "End test" powers the clone off and moves it to the platform's Recycle
// Bin.
//
// What a test VM is not: it does not hold what the source wrote after the
// last copy, it has MAC addresses of its own, and a Windows in it does not
// get the source's fixed addresses back (restore_ip off). A Linux keeps its
// own network files, so a fixed address in them is the source's: that is
// why the cards are disconnected, and why a test network must be one the
// source is not on.

// TestRun is the test start of a job, from the clone to "End test".
type TestRun struct {
	VM *dest.VM `json:"vm,omitempty"`
	// State: cloning | booting (the clone starts from the boot image) |
	// adapting | adapted (waits for the platform call) | starting | running
	// | failed | ending.
	State   string    `json:"state"`
	Detail  string    `json:"detail,omitempty"`
	Started time.Time `json:"started"`
	// DataAsOf: when the copy ended whose data the test VM holds.
	DataAsOf *time.Time `json:"data_as_of,omitempty"`
	// Node: the clone while the boot image runs in it.
	Node      string     `json:"node,omitempty"`
	BootedAt  *time.Time `json:"booted_at,omitempty"`  // started from the boot image
	RunningAt *time.Time `json:"running_at,omitempty"` // started from its own disk
	// Machine: the copied machine as the last copy's reader described it
	// (what the adaptation is told).
	Machine *inventory.Machine `json:"machine,omitempty"`
	Virtio  bool               `json:"virtio,omitempty"`
	// VirtioNet: the adaptation found the VirtIO network driver.
	VirtioNet bool   `json:"virtio_net,omitempty"`
	OwnNIC    string `json:"own_nic,omitempty"`  // as Pass.OwnNIC
	Displays  string `json:"displays,omitempty"` // as Pass.Displays
	Log       string `json:"log,omitempty"`      // the adaptation's own log
	late      bool   // "has not reported in" was said
	busy      bool   // a platform call for the test VM is running
}

// testReportIn: how long a test copy may take to report in before the
// page says where to look.
const testReportIn = 15 * time.Minute

// testName: the test VM's name on the platform.
func testName(j *Job) string {
	n := j.VM.Name
	if n == "" {
		n = j.Name
	}
	if len(n) > 54 {
		n = n[:54]
	}
	return n + "-test"
}

// testLive: why no test VM is made after a copy that was read while Windows ran
// (readlive.go), and how to get one that it can be made of.
const testLive = "the last copy was read while Windows was running, without shadow copies: files that were being written then may not fit together on the new VM. Choose \"Copy changes now\", and start the test when that copy is over"

// testCloning: what the job is busy with while the platform clones.
const testCloning = "making a test copy of the new VM"

// testStart checks that a test start can be made and starts it; the
// platform's work (a clone takes a minute or more: 50 s for 20 GB on the
// lab) goes on after the answer, and the job's test shows where it
// stands. m.mu held.
func (m *Manager) testStart(j *Job) error {
	if j.Test != nil {
		return fmt.Errorf("this machine has a test VM already (%s): end that test first", j.Test.VM.Name)
	}
	if err := j.strayWrote(); err != nil {
		return err
	}
	if j.State != "synced" {
		return fmt.Errorf("a test start needs a finished copy and no copy running (the job is %s): run a copy, then try again", j.State)
	}
	if j.VM == nil || j.VM.ID == "" {
		return errors.New("this machine has no new VM on a platform")
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	tc, ok := drv.(dest.TestCloner)
	ri, canStart := drv.(dest.Reimager)
	_, canRemove := drv.(dest.Remover)
	if !ok || !canStart || !canRemove || drv.Manual() {
		return errors.New("a test start needs a destination hcimig can clone the new VM on (Sangfor HCI, signed in). On this destination: clone the new VM on the platform yourself while no copy runs, and note that the clone holds the copied system before its adaptation")
	}
	st, ok := m.receiverStatus(j)
	if !ok || st.Machine == nil || len(st.Machine.Disks) == 0 {
		return errors.New("the new VM does not hold the description of the copied machine (it was restarted since the last copy): run a copy, then try again")
	}
	ended, ok := lastCopyEnd(j)
	if !ok {
		return errors.New("no copy of this machine has ended well yet")
	}
	if !j.Passes[len(j.Passes)-1].OK {
		return errors.New("the last copy was stopped before its end, and parts of it are on the new VM's disks: a test VM would have data of two different times. Run a copy, then try again")
	}
	if j.Passes[len(j.Passes)-1].Shadow == passLive {
		return errors.New(testLive)
	}
	if why, _ := m.disksWait(j); why != "" {
		return errors.New(why + ": start the test when that is over")
	}
	asOf := &ended
	m.traceDriver(drv, j)
	name := testName(j)
	live := ""
	if v := liveIn(j, &j.Passes[len(j.Passes)-1]); len(v) > 0 {
		live = ". That copy read " + strings.Join(v, ", ") + " without a shadow copy: files that were being written there at that time may be incomplete on the test VM"
	}
	t := &TestRun{State: "cloning", Started: time.Now(), DataAsOf: asOf, Machine: st.Machine, VM: &dest.VM{Name: name}}
	j.Test = t
	j.logStep(trace.Info, "test.clone", trace.PhStart, fmt.Sprintf("test start: the platform makes a copy of the new VM %q, named %q. The source is not asked anything and keeps running; the test VM will hold the data of the copy that ended at %s%s",
		j.VM.Name, name, m.shownClock(*asOf), live), trace.F{"vmid": j.VM.ID, "name": name, "data_as_of": asOf})
	// Busy from here until the clone is made: no copy writes to the disks
	// being cloned, and no other action on the job comes in between.
	j.busy = testCloning
	m.save()
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.testMake(j, t, drv, tc, ri, name)
	}()
	return nil
}

// testMake has the platform make the test copy and starts it from the
// boot image. m.mu held; released during the platform calls.
func (m *Manager) testMake(j *Job, t *TestRun, drv dest.Driver, tc dest.TestCloner, ri dest.Reimager, name string) {
	if m.Jobs[j.ID] != j || j.Test != t {
		j.busy = ""
		return
	}
	var vm *dest.VM
	if err := m.platform(j, testCloning, func() (e error) { vm, e = tc.CloneForTest(j.VM, name); return }); err != nil {
		t.State, t.Detail = "failed", "the test copy could not be made: "+err.Error()
		j.logStep(trace.Warn, "test.clone", trace.PhFail, t.Detail+". Nothing was changed on the new VM. End the test to clear this, then try again", nil)
		m.save()
		return
	}
	t.VM = vm
	now := time.Now()
	t.State, t.BootedAt = "booting", &now
	t.Detail = "the test VM starts from the boot image and reports in by itself"
	j.logStep(trace.Info, "test.clone", trace.PhOK, fmt.Sprintf("test VM %q made (id %s); the new VM is unchanged", vm.Name, vm.ID), trace.F{"vmid": vm.ID, "macs": vm.MACs})
	m.save()
	// From the current boot image, as a new VM is restarted from it
	// (Reimage also gives a UEFI VM the cores the image needs).
	own, said := ownCopy(vm)
	err := m.testPlatform(j, t, func() error { return ri.Reimage(own) })
	if said(); err != nil {
		t.State, t.Detail = "failed", "the test VM could not be started from the boot image: "+err.Error()
		j.logStep(trace.Warn, "test.report-in", trace.PhFail, t.Detail+". End the test to remove it, then try again", trace.F{"vmid": vm.ID})
		m.save()
		return
	}
	// The platform's tools image, as a cutover puts it in before it adapts:
	// a Windows system takes its VirtIO disk driver from it. Without it a
	// Windows test VM stayed on an IDE disk (the lab, 2026-12-06), so the
	// test did not show the start from the disk the cutover gives.
	if j.KeptTools != nil && m.keepsTools(j) && m.toolsImageWanted(j) {
		// That platform cannot put it in: the test VM gets what the new VM had of it.
		j.logStep(trace.Info, "test.tools-image", trace.PhOK, "the test VM gets the platform's tools from the manager, which kept them from the new VM: "+m.toolsImageUse(j), nil)
	} else if tl, ok := drv.(dest.ToolsLoader); ok && m.toolsImageWanted(j) {
		if err := m.testPlatform(j, t, func() error { return tl.LoadTools(vm) }); err != nil {
			j.logStep(trace.Warn, "test.tools-image", trace.PhFail, fmt.Sprintf("the platform's tools image could not be loaded into the test VM (%v): a Windows system on it starts from an IDE disk, which is not what the cutover gives; the test goes on", err), trace.F{"vmid": vm.ID})
		} else {
			j.logStep(trace.Info, "test.tools-image", trace.PhOK, "the platform's tools image is in the test VM's CD drive, as at a cutover: "+m.toolsImageUse(j), trace.F{"vmid": vm.ID})
		}
	}
	m.save()
	// It may have reported in while the call still ran.
	for _, n := range m.Nodes {
		if n.Kind == "receiver" && n.JobID == "" && n.online() {
			m.testReported(n)
		}
	}
}

// testPlatform runs a platform call for the test VM without the manager's
// lock. The job is not marked busy: the call does not touch its new VM.
// m.mu held; released during the call.
func (m *Manager) testPlatform(j *Job, t *TestRun, call func() error) error {
	t.busy = true
	m.mu.Unlock()
	var err error
	func() {
		defer func() {
			m.mu.Lock()
			t.busy = false
		}()
		err = call()
	}()
	return err
}

// testOf: the job whose test VM has one of n's MAC addresses.
func (m *Manager) testOf(n *Node) *Job {
	for _, j := range m.Jobs {
		if j.Test != nil && j.Test.VM != nil && overlap(j.Test.VM.MACs, n.MACs) {
			return j
		}
	}
	return nil
}

// testReported: n is a machine started from the boot image. When it is the
// test copy of a job it is taken as that (true) and never as a new VM: it
// gets the order to adapt, once. m.mu held.
func (m *Manager) testReported(n *Node) bool {
	j := m.Jobs[n.TestOf]
	if n.TestOf != "" && (j == nil || j.Test == nil || j.Test.Node != n.ID) {
		// The test it belonged to is over: it is no new VM either.
		return true
	}
	if j == nil {
		if j = m.testOf(n); j == nil {
			return false
		}
	}
	t := j.Test
	if t.Node != "" && t.Node != n.ID {
		// It reported in as a new node (its program started again): the
		// earlier record of it goes, so that it is never taken for
		// another machine later.
		delete(m.Nodes, t.Node)
	}
	n.TestOf, n.JobID, t.Node = j.ID, j.ID, n.ID
	switch t.State {
	case "booting":
	case "adapting":
		// It was restarted while it adapted: the adaptation starts again
		// from what is on the disks, as a cutover's second try does.
		j.logStep(trace.Warn, "test.report-in", trace.PhOK, "the test VM reported in again while its system was being adapted (it was restarted): the adaptation is run again", trace.F{"receiver": n.ID})
	default:
		return true // adapted, starting, running, failed, ending: nothing to order
	}
	o := map[string]string{}
	m.adaptOptions(j, m.Nodes[j.SourceNode], m.Nodes[j.Receiver], o, true)
	t.State, t.Detail = "adapting", "the copied system on the test VM is being adapted to the new platform"
	j.logStep(trace.Info, "test.report-in", trace.PhOK, fmt.Sprintf("the test VM %q reported in (%s): its copied system is adapted now, as a cutover does it. It takes no copy", t.VM.Name, strings.Join(n.IPs, ", ")),
		trace.F{"receiver": n.ID, "ips": n.IPs, "macs": n.MACs})
	m.enqueue(n, Command{Cmd: "adapt", Job: j.ID, Machine: t.Machine, Options: o, Tools: m.toolsFor(j, n)})
	m.save()
	return true
}

// testStatus reads what the test VM's boot image reports. m.mu held.
func (m *Manager) testStatus(n *Node) {
	j := m.Jobs[n.TestOf]
	if j == nil || j.Test == nil || j.Test.Node != n.ID || j.Test.State != "adapting" {
		return
	}
	var st transfer.Status
	if json.Unmarshal(n.Status, &st) != nil {
		return
	}
	t := j.Test
	switch st.Phase {
	case "finalized":
		t.Log = st.Log
		t.Virtio = strings.Contains(st.Log, "RESULT virtio=yes")
		t.VirtioNet, t.OwnNIC = strings.Contains(st.Log, "RESULT virtio_net=yes"), ownNIC(st.Log)
		t.Displays = displaysFound(st.Log)
		t.State, t.Detail = "adapted", "adapted; the test VM is switched to its own disk"
		j.logStep(trace.Info, "test.adapt", trace.PhOK, "the test VM's system is adapted", trace.F{"virtio": t.Virtio})
		m.save()
		go m.testKick(j.ID)
	case "failed":
		t.Log = st.Log
		t.State, t.Detail = "failed", "the adaptation of the test VM's system failed: "+lastLine(st.Log, st.LastError)
		j.logStep(trace.Warn, "test.adapt", trace.PhFail, t.Detail+". A cutover would have met the same: look at the steps above. End the test to remove the test VM", nil)
		m.save()
	}
}

// lastLine: the last line of log that says something, or alt.
func lastLine(log, alt string) string {
	lines := strings.Split(strings.TrimSpace(log), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return alt
}

func (m *Manager) testKick(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.Jobs[id]; j != nil {
		m.testBoot(j)
	}
}

// testBoot switches the adapted test VM to its own disk, every card
// disconnected, and starts it. m.mu held; released during the call.
func (m *Manager) testBoot(j *Job) {
	t := j.Test
	if t == nil || t.State != "adapted" || t.busy {
		return
	}
	drv, err := m.driverFor(j)
	if err != nil {
		t.State, t.Detail = "failed", "cannot use the destination: "+err.Error()
		m.save()
		return
	}
	// The driver's own lines (the edit it sent, the disk type) belong in
	// this job's record: without this they went nowhere, and a test VM
	// found on an IDE disk could not be explained (the lab, 2026-12-06).
	m.traceDriver(drv, j)
	bo := dest.BootOptions{Start: true, Virtio: j.Params["virtio"] != "off" && t.Virtio, OS: j.Spec.OS, Disconnect: true}
	// The cards' model as a cutover sets it: the test shows whether the
	// system comes up with them (its cards stay disconnected).
	bo.NICModel, _ = dest.CutoverNICModel(j.Params["nic_model"], t.VirtioNet, t.OwnNIC)
	bo.Display, bo.DisplaySet = j.cutoverDisplay(t.Displays) // what the test's console shows is what the cutover gives
	if m.evenCores(j); dest.OtherCores(j.VM, j.Spec) {
		bo.CPUs = j.Spec.CPUs
	}
	if lim := m.ideDisks(j); bo.Virtio && lim > 0 && len(j.Spec.DiskMB) > lim {
		bo.MustVirtio = true
	}
	if a := adaptOf(&Pass{Finalize: t.Log}); a.OSName != "" && (a.System == "windows" || a.System == "linux") {
		bo.OS = a.OSName
	}
	t.State, t.Detail = "starting", "the test VM is switched to its own disk and started, its network cards disconnected"
	sp := m.jt(j).Step("test.start", trace.F{"vmid": t.VM.ID, "virtio": bo.Virtio, "disconnect": true})
	if n := m.Nodes[t.Node]; n != nil {
		n.switchedOff() // the boot image in it ends here
	}
	vm, said := ownCopy(t.VM)
	err = m.testPlatform(j, t, func() error { return drv.BootDisk(vm, bo) })
	said()
	sp.End(err)
	if j.Test != t {
		return
	}
	if err != nil {
		t.State, t.Detail = "failed", "the test VM could not be started from its own disk: "+err.Error()
		j.logStep(trace.Warn, "test.start", trace.PhFail, t.Detail+". End the test to remove the test VM", nil)
		m.save()
		return
	}
	now := time.Now()
	t.State, t.RunningAt = "running", &now
	t.Detail = ""
	if vm.DiskHint != "" {
		j.addLog("test VM: " + vm.DiskHint)
	}
	if vm.DiskNote != "" {
		// What the platform did with the disk type, read back by the
		// driver: a cutover of this job would end the same way.
		t.Detail = vm.DiskNote
		j.addLog("warning (test VM): " + vm.DiskNote)
	}
	// The boot image in it is gone: its node goes with it.
	m.testForget(j)
	t.Node = ""
	j.logStep(trace.Info, "test.start", trace.PhOK, fmt.Sprintf("the test VM %q runs: it was started from its own disk, with its network cards disconnected. Look at it on its console. The source was not touched and the migration goes on. End the test when you have seen enough", vm.Name),
		trace.F{"vmid": vm.ID, "seconds": int(now.Sub(t.Started).Seconds())})
	m.save()
}

// testEnd powers the test VM off and has the platform remove it (HCI: to
// its Recycle Bin). m.mu held; released during the call.
func (m *Manager) testEnd(j *Job) error {
	t := j.Test
	if t == nil {
		return errors.New("this machine has no test VM")
	}
	if t.busy || t.State == "cloning" {
		return errors.New("the platform is working on the test VM right now; try again in a moment")
	}
	if t.VM == nil || t.VM.ID == "" {
		j.Test = nil
		m.save()
		return nil
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	rm, ok := drv.(dest.Remover)
	if !ok || drv.Manual() {
		return fmt.Errorf("hcimig does not operate this destination: delete the test VM %q on the platform", t.VM.Name)
	}
	m.traceDriver(drv, j)
	was := t.State
	t.State = "ending"
	vm := t.VM
	err = m.testPlatform(j, t, func() error { return rm.Remove(vm) })
	gone := errors.Is(err, dest.ErrVMGone)
	if err != nil && !gone {
		t.State = was
		j.logStep(trace.Warn, "test.end", trace.PhFail, fmt.Sprintf("the test VM %q could not be removed: %v. It is still on the platform", vm.Name, err), trace.F{"vmid": vm.ID})
		m.save()
		return fmt.Errorf("the test VM %s could not be removed: %v", vm.Name, err)
	}
	m.testForget(j)
	kept, how := m.copyDeleted(j, drv, vm, copyTest, gone), "was powered off and removed"
	if gone {
		how, kept = "was no longer on the platform: it was deleted there", ""
	}
	if j.Test == t {
		j.Test = nil
	}
	j.logStep(trace.Info, "test.end", trace.PhOK, fmt.Sprintf("the test ended: the test VM %q %s%s. The new VM and the source were not touched", vm.Name, how, kept), trace.F{"vmid": vm.ID})
	m.save()
	return nil
}

// testForget drops the node records of j's test VM. m.mu held.
func (m *Manager) testForget(j *Job) {
	for id, n := range m.Nodes {
		if n.Kind == "receiver" && n.TestOf == j.ID {
			delete(m.Nodes, id)
		}
	}
}

// testTick: a test VM that waits for a platform call gets it; one that
// does not report in is said so, with where to look. m.mu held.
func (m *Manager) testTick() {
	for _, j := range m.Jobs {
		t := j.Test
		if t == nil || t.busy {
			continue
		}
		switch {
		case t.State == "cloning" && j.busy == "":
			// No platform call runs: the manager was restarted while the
			// platform made the copy, and does not know its id.
			t.State, t.Detail = "failed", fmt.Sprintf("the manager was restarted while the platform made the test copy: if a VM named %q is on the platform, delete it there. End the test to clear this", t.VM.Name)
			j.logStep(trace.Warn, "test.clone", trace.PhFail, t.Detail, nil)
			m.save()
		case t.State == "starting":
			t.State = "adapted" // the manager was restarted during the switch: done again
			go m.testKick(j.ID)
		case t.State == "ending":
			t.State, t.Detail = "failed", "the manager was restarted while the test VM was being removed: end the test again"
			m.save()
		case t.State == "adapted":
			go m.testKick(j.ID)
		case t.State == "booting" && t.BootedAt != nil && !t.late && time.Since(*t.BootedAt) > testReportIn:
			t.late = true
			t.Detail = fmt.Sprintf("the test VM has not reported in for %s: look at its screen on the platform (it needs an address on the network the new VM uses). End the test to remove it", testReportIn)
			j.logStep(trace.Warn, "test.report-in", trace.PhFail, t.Detail, trace.F{"vmid": t.VM.ID})
			m.save()
		}
	}
}
