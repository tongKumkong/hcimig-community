package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

const finalizeLogAsIs = `[finalize] the copied system is left as it is (adapt=0): no driver added, no ramdisk rebuilt, no device or network name changed, no network setting or platform tool placed, no boot entry written
[finalize] RESULT adapted=as-is
[finalize] RESULT warnings=0
[finalize] finished: the copied system was left as it is
`

func setHardware(m *Manager, n *Node, hw *inventory.Hardware) {
	m.mu.Lock()
	n.Hardware = hw
	m.mu.Unlock()
}

// A migration set to leave the copied system as it is: the cutover tells
// the adaptation so, with no tools and no network settings placed, and the
// finished migration is no "Not adapted" fault.
func TestLeftAsItIsWhenTheMigrationSaysSo(t *testing.T) {
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "web11", "00:50:56:00:00:11", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{Params: map[string]string{"adapt": "off"}})
	if j.RaidAsIs {
		t.Error("a machine without software RAID is marked \"RAID copied as it is\"")
	}
	// A machine with software RAID: its sets are copied as they are, since
	// nothing in the system is changed to find plain disks.
	raid := plainSource(t, m, "db9")
	jr, err := m.CreateJob(&Job{SourceNode: raid.ID, Params: map[string]string{"adapt": "off"}})
	if err != nil {
		t.Fatal(err)
	}
	if jr.Plain || !jr.RaidAsIs || len(jr.Spec.DiskMB) != 3 {
		t.Fatalf("adapt=off with software RAID: plain=%v as-is=%v disks=%v", jr.Plain, jr.RaidAsIs, jr.Spec.DiskMB)
	}
	if log := strings.Join(jr.Log, "\n"); !strings.Contains(log, "left as it is on the destination") {
		t.Errorf("the record does not say why the sets are copied as they are:\n%s", log)
	}
	final := cutover(t, m, src, j, finalizeLogAsIs)
	if final.Options["adapt"] != "0" || final.Options["guest_tools"] != "0" || final.Options["restore_ip"] != "0" {
		t.Fatalf("the cutover does not tell the adaptation to leave the system: %q", final.Options)
	}
	if final.Options["agent_cleanup"] != "1" {
		t.Errorf("hcimig's own agent stays in a copy that is left as it is: %q", final.Options)
	}
	m.mu.Lock()
	state, na := j.State, j.NotAdapted
	m.mu.Unlock()
	if state != "done" || na != "asked" {
		t.Fatalf("state %q, not adapted %q", state, na)
	}
	if !hasEvent(m, "finalize.as-is", "") {
		t.Error("the job's record does not say that the system is left as it is")
	}
	for _, e := range m.tr.Recent(3000) {
		if e.Step == "finalize.not-adapted" && e.Level != "info" {
			t.Errorf("left as it is by choice is recorded as %s: %s", e.Level, e.Msg)
		}
		if strings.Contains(e.Msg, "not adapted: ") {
			t.Errorf("left as it is by choice is called a fault: %s", e.Msg)
		}
	}
	// The report: one line that says it, and no guest tools to install.
	m.mu.Lock()
	r := m.reportOf(j)
	m.mu.Unlock()
	todo := strings.Join(r.todo(reportWords["en"]), "\n")
	if !strings.Contains(todo, "Left as it is, as chosen") || strings.Contains(todo, "Not adapted") || strings.Contains(todo, "vmTools") {
		t.Errorf("the report's to-do for a system left as it is:\n%s", todo)
	}
	// It speaks of the network settings itself (a card pinned by its old
	// hardware address stays down: seen on the lab), not of Windows only,
	// and does not promise a VirtIO switch that needs a driver nobody added.
	if !strings.Contains(todo, "starts without a network until they are set for the new card") || strings.Contains(todo, "A Windows machine with a fixed IP address may need") {
		t.Errorf("the to-do's network item for a system left as it is:\n%s", todo)
	}
	r.Bus = "ide"
	todo = strings.Join(r.todo(reportWords["en"]), "\n")
	if !strings.Contains(todo, "stays on it") || strings.Contains(todo, "Once its guest tools run") {
		t.Errorf("the to-do's disk item for a system left as it is on an IDE disk:\n%s", todo)
	}
	for _, lang := range []string{"en", "th"} {
		if reportWords[lang]["do.asis"] == "" || reportWords[lang]["do.asis.ide"] == "" {
			t.Errorf("no words for it in %s", lang)
		}
	}
	// The platform's tools image is not put into the VM for it: nothing
	// would be taken from it.
	if hasEvent(m, "tools.load", "") {
		t.Error("the tools image was loaded for a system that is left as it is")
	}
}

// Nothing said in the migration: a VM is adapted as always, a destination
// that reports itself as a physical machine is left as it is.
func TestPhysicalDestinationIsLeftAsItIs(t *testing.T) {
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "web12", "00:50:56:00:00:12", linuxFiles())
	j, rcv := readyJob(t, m, src, &Job{})
	setHardware(m, rcv, &inventory.Hardware{Hypervisor: "KVM"})
	final := cutover(t, m, src, j, "[finalize] finished\n")
	if _, ok := final.Options["adapt"]; ok {
		t.Fatalf("a VM destination is not adapted: %q", final.Options)
	}

	src2 := agentWithFiles(t, m, "web13", "00:50:56:00:00:13", linuxFiles())
	j2, rcv2 := readyJob(t, m, src2, &Job{})
	setHardware(m, rcv2, &inventory.Hardware{Physical: true, Vendor: "Dell Inc.", Model: "PowerEdge R740"})
	final = cutover(t, m, src2, j2, finalizeLogAsIs)
	if final.Options["adapt"] != "0" || final.Options["guest_tools"] != "0" {
		t.Fatalf("a physical destination gets the platform's adaptation: %q", final.Options)
	}
	said := false
	for _, e := range m.tr.Recent(3000) {
		if e.Step == "finalize.as-is" && strings.Contains(e.Msg, "PowerEdge R740") && strings.Contains(e.Msg, "adapt=on") {
			said = true
		}
	}
	if !said {
		t.Error("the record does not name the machine and how to have it adapted all the same")
	}

	// Asked for all the same: adapted, but never the platform's tools.
	src3 := agentWithFiles(t, m, "web14", "00:50:56:00:00:14", linuxFiles())
	j3, rcv3 := readyJob(t, m, src3, &Job{Params: map[string]string{"adapt": "on"}})
	setHardware(m, rcv3, &inventory.Hardware{Physical: true, Vendor: "HPE", Model: "ProLiant DL380 Gen10"})
	final = cutover(t, m, src3, j3, "[finalize] finished\n")
	if _, ok := final.Options["adapt"]; ok {
		t.Fatalf("adapt=on is not followed on a physical destination: %q", final.Options)
	}
	if final.Options["guest_tools"] != "0" {
		t.Errorf("the platform's tools go onto a physical machine: %q", final.Options)
	}
}

func TestLeaveAsIsDecision(t *testing.T) {
	phys := &Node{Hardware: &inventory.Hardware{Physical: true, Vendor: "Lenovo", Model: "ThinkSystem SR650"}}
	vm := &Node{Hardware: &inventory.Hardware{Hypervisor: "VMware"}}
	unknown := &Node{}
	for _, c := range []struct {
		name   string
		j      *Job
		rcv    *Node
		asIs   bool
		inLine string
	}{
		{"vm, nothing said", &Job{}, vm, false, ""},
		{"unknown machine, nothing said", &Job{}, unknown, false, ""},
		{"no machine yet", &Job{}, nil, false, ""},
		{"vm, off", &Job{Params: map[string]string{"adapt": "off"}}, vm, true, "as this migration was set up"},
		{"physical, nothing said", &Job{}, phys, true, "ThinkSystem SR650"},
		{"physical, on", &Job{Params: map[string]string{"adapt": "on"}}, phys, false, "without the platform's tools"},
		{"physical, plain disks", &Job{Plain: true}, phys, false, "plain disks"},
		{"physical, plain disks, off", &Job{Plain: true, Params: map[string]string{"adapt": "off"}}, phys, true, "as this migration was set up"},
	} {
		asIs, line := leaveAsIs(c.j, c.rcv)
		if asIs != c.asIs || (c.inLine == "") != (line == "") || !strings.Contains(line, c.inLine) {
			t.Errorf("%s: as it is %v, line %q", c.name, asIs, line)
		}
	}
	for _, p := range []map[string]string{{"adapt": "0"}, {"adapt": "no"}, {"adapt": ""}} {
		if err := checkJobParams(p); err == nil {
			t.Errorf("%v was accepted", p)
		}
	}
	for _, v := range []string{"off", "on"} {
		if err := checkJobParams(map[string]string{"adapt": v}); err != nil {
			t.Errorf("adapt=%s refused: %v", v, err)
		}
	}
	if notAdapted("[finalize] RESULT adapted=as-is\n[finalize] finished") != "asked" {
		t.Error("the adaptation's result line is not read")
	}
	if notAdapted("[finalize] RESULT adapted=none\n") != "unknown" {
		t.Error("\"no system found\" is no longer told apart")
	}
}

// A destination machine says what it is when it registers, and the list of
// machines carries it.
func TestReceiverReportsItsHardware(t *testing.T) {
	m, _ := testManager(t)
	rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "bare-metal-1", MACs: []string{"3c:ec:ef:00:00:01"}, DiskMB: []int64{4096}, IPs: []string{"127.0.0.1"},
		Hardware: &inventory.Hardware{Physical: true, Vendor: "Supermicro", Model: "SYS-1029P"}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	hw := rcv.hardware()
	m.mu.Unlock()
	if hw == nil || !hw.Physical || !strings.Contains(hw.Text(), "Supermicro SYS-1029P") {
		t.Fatalf("hardware of the destination machine: %+v", hw)
	}
}
