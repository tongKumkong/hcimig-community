package manager

import (
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/trace"
)

// A source that is left running while the new VM is started beside it is a
// warning in the record, with a whole sentence (the old one ended in the
// middle: "... while it is"). A new VM that is left off, or a source that
// is a switched-off machine on the boot image, is an ordinary line.
func TestLeftAloneLine(t *testing.T) {
	run := &Node{Name: "src", Machine: &inventory.Machine{}}
	img := &Node{Name: "img", Machine: &inventory.Machine{BootImage: true}}
	file := &Node{Name: "file", Machine: &inventory.Machine{Platform: "image"}}
	for _, c := range []struct {
		j     *Job
		src   *Node
		level string
		has   string
	}{
		{&Job{StartDest: true}, run, trace.Warn, "both will be on the network with the same name and, where the new VM keeps it, the same address"},
		{&Job{StartDest: false}, run, trace.Info, "The new VM is not started"},
		{&Job{StartDest: true}, img, trace.Info, "started from the hcimig image"},
		{&Job{StartDest: true}, file, trace.Info, "a disk image file"},
		{&Job{StartDest: true, KeepMAC: true}, file, trace.Info, "a disk image file"},
		{&Job{StartDest: true, KeepMAC: true}, run, trace.Warn, "one MAC address on one network"},
		{&Job{StartDest: true, KeepMAC: true}, img, trace.Warn, "one MAC address on one network"},
		{&Job{StartDest: false, KeepMAC: true}, img, trace.Info, "started from the hcimig image"},
	} {
		lvl, text := leftAloneLine(c.j, c.src, false, false)
		if lvl != c.level || !strings.Contains(text, c.has) || strings.HasSuffix(text, "while it is") || !strings.HasPrefix(text, "nothing is done to the source") {
			t.Errorf("start %v, source %s: level %q text %q", c.j.StartDest, c.src.Name, lvl, text)
		}
	}
	// Where a person starts the new VMs, hcimig does not start this one, whatever was chosen
	// (the lab, 27 December: "the new VM is started as the last step of the cutover").
	for off, has := range map[bool]string{false: "The new VM is not started; do not start it with the same address", true: "it was off before the cutover and stays off, as it is. Do not start the source while"} {
		if lvl, text := leftAloneLine(&Job{StartDest: true, KeepMAC: true}, run, off, true); lvl != trace.Info || !strings.Contains(text, has) || strings.Contains(text, "is started") {
			t.Errorf("by hand, off %v: level %q text %q", off, lvl, text)
		}
	}
}

// A tenant or a VM group without the resource pool was accepted and then
// dropped without a word: the VM was made on the HCI itself (the lab,
// 2026-12-05). It is refused when the job is made.
func TestTenantOrGroupNeedsThePool(t *testing.T) {
	m, _ := testManagerSCP(t)
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	for _, tg := range []*Target{{Group: "g1"}, {Tenant: "t1"}, {CreateGroup: true}, {Destination: "x", Group: "g1"}} {
		_, err := m.CreateJob(&Job{SourceNode: "s1", Target: tg})
		if err == nil || !strings.Contains(err.Error(), "needs the resource pool") {
			t.Errorf("target %+v: err = %v, want a refusal that names the pool", *tg, err)
		}
	}
}

// A machine that was migrated before is added again: not refused, but the
// new job's record says so (the lab, 2026-12-05: nothing was said).
func TestAddedAgainAfterItsMigration(t *testing.T) {
	m, _ := testManagerSCP(t)
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	said := func(j *Job) bool {
		for _, l := range j.Log {
			if strings.Contains(l, "this source was migrated before") {
				return true
			}
		}
		return false
	}
	tg := func() *Target {
		return &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}
	}
	j1, err := m.CreateJob(&Job{SourceNode: "s1", Target: tg()})
	if err != nil {
		t.Fatal(err)
	}
	if said(j1) {
		t.Fatal("a first migration is called a second one")
	}
	m.mu.Lock()
	j1.State = "done"
	for i := 0; i < 6; i++ { // the pre-check's lines after it
		m.Nodes["s1"].Machine.Notes = append(m.Nodes["s1"].Machine.Notes, fmt.Sprintf("note %d of the machine", i))
	}
	m.mu.Unlock()
	j2, err := m.CreateJob(&Job{SourceNode: "s1", Target: tg()})
	if err != nil {
		t.Fatal(err)
	}
	if !said(j2) {
		t.Fatalf("no word about the earlier migration: %v", j2.Log)
	}
	if n := strings.Count(strings.Join(j2.Log, "\n"), "this source was migrated before"); n != 1 {
		t.Fatalf("said %d times: %v", n, j2.Log)
	}
	// The agent is installed again and enrolls under a new id: the same
	// machine (its name, a card's MAC address), so it is still said.
	m.mu.Lock()
	j2.State = "done"
	scpNode(m, "s1-again", "00:50:56:00:00:01")
	m.Nodes["s1-again"].Name = "s1"
	scpNode(m, "other", "00:50:56:00:00:02")
	scpNode(m, "s1-twin", "00:50:56:00:00:09") // another machine of the same name
	m.Nodes["s1-twin"].Name = "s1"
	m.mu.Unlock()
	j3, err := m.CreateJob(&Job{SourceNode: "s1-again", Target: tg()})
	if err != nil {
		t.Fatal(err)
	}
	if !said(j3) {
		t.Fatalf("an agent installed again is not known as the machine migrated before: %v", j3.Log)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range []string{"other", "s1-twin"} {
		if e := m.migratedBefore(&Job{SourceNode: id}, m.Nodes[id]); e != nil {
			t.Fatalf("%s is another machine and is called migrated before (%s)", id, e.ID)
		}
	}
}

// The words for a source that is older than the manager fit what it is: a
// machine started from the image has no install command to run again.
func TestAgentOlderWordsForABootImage(t *testing.T) {
	img := agentOlderText(&Node{Name: "old", Version: "1", Machine: &inventory.Machine{BootImage: true}}, "2")
	agent := agentOlderText(&Node{Name: "a", Version: "1", Machine: &inventory.Machine{}}, "2")
	if strings.Contains(img, "install command") || !strings.Contains(img, "current boot image") || !strings.Contains(agent, "install command") {
		t.Fatalf("image: %q\nagent: %q", img, agent)
	}
	// A reader of a Hyper-V host service: the host's program, not a
	// service on the source.
	rd := agentOlderText(&Node{Name: "erp-hv", Version: "1", Via: "HV01", Machine: &inventory.Machine{Platform: "hyperv"}}, "2")
	if strings.Contains(rd, "runs as the service") || !strings.Contains(rd, "when HV01 is updated") {
		t.Fatalf("reader: %q", rd)
	}
}
