package hci

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/dest"
)

// The own disk of one node: HCI refuses a VM there as long as it chooses the node
// itself. That is said by the check and before a creation, and nothing is asked of
// HCI. An HCI of one node, and one that does not say its nodes, is tried.
func TestTheOwnDiskOfOneNodeIsSaidBeforeAnythingIsMade(t *testing.T) {
	quick(t)
	for _, c := range []struct {
		name, store string
		hosts       []map[string]interface{}
		no          bool
	}{
		{"four nodes", "local-node2", hostList(), true},
		{"one node", "local-node2", hostList()[:1], false},
		{"its nodes are not known", "local-node2", nil, false},
		{"a datastore of all nodes", "SAN-LUN", hostList(), false},
	} {
		s := newLostSite(t, "")
		s.f.hosts, s.d.p["storage"], s.d.p["iso"] = c.hosts, c.store, "none"
		spec := lostSpec("Debian GNU/Linux 12")
		_, _, err := s.d.plan(spec, true)
		if said := err != nil && strings.Contains(err.Error(), "datastore local-node2 is the own disk of one node") && strings.Contains(err.Error(), "Choose a datastore that every node uses"); said != c.no {
			t.Errorf("%s: %v", c.name, err)
		}
		if !c.no {
			continue
		}
		if vm, err := s.d.Create(spec); err == nil || vm != nil || len(s.f.vms) != 0 || len(s.f.uploaded) != 0 {
			t.Errorf("%s: created %+v (%v), %d VMs", c.name, vm, err, len(s.f.vms))
		}
		for _, call := range s.f.calls {
			if strings.HasSuffix(call, "/qemu/create") {
				t.Errorf("%s: asked for all the same", c.name)
			}
		}
	}
	f, u := newProbeFake(t)
	f.hosts = hostList()
	r := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Params: map[string]string{"storage": "local-node2", "network": "DefaultEdge"}})
	if ck := byID(r)["datastores"]; r.Verdict != compat.Blocked || ck.Status != compat.Fail || !strings.Contains(ck.Detail, "own disk of one node") || !strings.Contains(ck.Fix, "every node uses") || r.Blocking(compat.NeedCreate) == nil {
		t.Errorf("the check: %s %+v", r.Verdict, ck)
	}
}

// HCI's task for the new VM ends as failed. What HCI has nothing of is no
// half-made VM; one that it still shows is.
func TestARefusedCreationLeavesWhatHCIShows(t *testing.T) {
	quick(t)
	const no = "Failed to obtain the node information by node ID because no node information is available."
	for _, kept := range []bool{false, true} {
		s := newLostSite(t, "")
		s.f.taskAt = func(string) (int, string) {
			if !kept {
				s.f.mu.Lock()
				s.f.vms = map[string]map[string]interface{}{}
				s.f.mu.Unlock()
			}
			return -1, no
		}
		vm, err := s.make("Debian GNU/Linux 12")
		if err == nil || !strings.Contains(err.Error(), no) || (vm != nil) != kept || kept && vm.ID == "" {
			t.Errorf("HCI has kept it: %v; got %+v %v", kept, vm, err)
		}
	}
}

// HCI's task for the new VM stands at 40 % for longer than a small VM's may. With
// 9 TB of disks it is waited for, and the record says so. Where it does not end, the
// VM is taken when it is complete, and else looked for later: it is not half-made.
func TestALargeDiskTakesHCILonger(t *testing.T) {
	quick(t)
	defer func(m, tell time.Duration) { makeStill, taskTells = m, tell }(makeStill, taskTells)
	makeStill, taskTells = 50*time.Millisecond, 20*time.Millisecond
	const told = "has been at 40 % for"
	for _, c := range []struct {
		name    string
		tb      int64
		ends    bool // the task ends, after four times makeStill and when the record says that it stands
		missing bool // HCI does not show all disks yet
		made    bool
	}{
		{"large", 9, true, true, true},
		{"small, complete", 0, false, false, true},
		{"small, not complete", 0, false, true, false},
	} {
		s := newLostSite(t, "")
		spec, start := lostSpec("Debian GNU/Linux 12"), time.Now()
		spec.DiskMB[0] += c.tb << 20
		var line string
		s.f.taskAt = func(string) (int, string) {
			since := time.Since(start)
			if over := c.ends && since > 4*makeStill && (strings.Contains(s.rec.String(), told) || since > 20*time.Second); !over && c.missing {
				s.f.mu.Lock()
				for _, cfg := range s.f.vms {
					if d, ok := cfg["ide1"].(string); ok {
						line = d
						delete(cfg, "ide1")
					}
				}
				s.f.mu.Unlock()
				return 40, "Creating the disks"
			} else if over {
				s.f.mu.Lock()
				for _, cfg := range s.f.vms {
					cfg["ide1"] = line
				}
				s.f.mu.Unlock()
				return 100, ""
			}
			return 40, "Creating the disks"
		}
		st, _ := s.c.pickStorage("DS1")
		nw, _ := s.c.pickNetwork("DefaultEdge")
		vm, err := s.d.createVM(s.c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if vm == nil || vm.ID == "" || len(s.f.vms) != 1 {
			t.Fatalf("%s: %+v %v", c.name, vm, err)
		}
		if c.made != (err == nil) || !c.made && (!errors.Is(err, dest.ErrStillMaking) || errors.Is(err, dest.ErrNoAnswer) || !strings.Contains(err.Error(), "at 40 %") || !strings.Contains(err.Error(), "create the VM again when it has ended")) {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.ends && !strings.Contains(s.rec.String(), told) {
			t.Errorf("%s: the record does not say that it is waited for:\n%s", c.name, s.rec)
		}
	}
	if a, b, c := dest.DiskTime([]int64{500 << 10, 100 << 10}), dest.DiskTime([]int64{9 << 20}), dest.DiskTime([]int64{16 << 20, 16 << 20, 16 << 20, 16 << 20}); a != 0 || b != 90*time.Minute || c != 640*time.Minute {
		t.Errorf("600 GB: %s, 9 TB: %s, 64 TB: %s", a, b, c)
	}
}

// A manager that ended while HCI made the VM asks HCI's own task later: how far it
// is, also when the VM looks complete already, or why HCI did not make it. What HCI
// does not know any more is seen by the VM alone.
func TestHCISaysWhatBecameOfACutCreation(t *testing.T) {
	quick(t)
	s := newLostSite(t, "")
	var told []dest.VM
	spec := lostSpec("Debian GNU/Linux 12")
	spec.Asked = func(v dest.VM) { told = append(told, v) }
	st, _ := s.c.pickStorage("DS1")
	nw, _ := s.c.pickNetwork("DefaultEdge")
	vm, err := s.d.createVM(s.c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
	if err != nil || vm.Task != "" || len(told) != 2 || told[0].Task != "" || !strings.HasPrefix(told[1].Task, "UPID:") || told[1].ID != vm.ID {
		t.Fatalf("made: %+v %v; told %+v", vm, err, told)
	}
	for _, c := range []struct {
		name  string
		at    int
		said  string
		lose  string
		is    error
		words string
		whole bool
	}{
		{name: "at work", at: 40, said: "Creating the disks", is: dest.ErrStillMaking, words: "its task is at 40 %", whole: true},
		{name: "failed", at: -1, said: "the storage is gone", is: dest.ErrNotMade, words: "the storage is gone"},
		{name: "failed without a word", at: -1, is: dest.ErrNotMade, words: "does not say why"},
		{name: "ended", at: 100, whole: true},
		{name: "not known any more", lose: "denied", whole: true},
		{name: "no answer", lose: "cut", is: dest.ErrNoAnswer},
	} {
		s.f.mu.Lock()
		s.f.taskAt = func(upid string) (int, string) {
			if upid != told[1].Task {
				t.Errorf("%s: asked about %q", c.name, upid)
			}
			return c.at, c.said
		}
		s.f.lose = func(_, path string) string {
			if strings.HasSuffix(path, "/log/process") {
				return c.lose
			}
			return ""
		}
		s.f.mu.Unlock()
		found, whole, err := s.d.FindAsked(&told[1], 2)
		if found == nil || found.ID != vm.ID || found.Task != "" || whole != c.whole || (err == nil) != (c.is == nil) || c.is != nil && !errors.Is(err, c.is) || err != nil && !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s: %+v, complete %v: %v", c.name, found, whole, err)
		}
	}
}

// HCI ends its task between the look at the VM and the question about the task: the VM is
// there, whatever that look said. "HCI does not have it" would make a second one.
func TestATaskThatEndsAfterTheLookAtTheVM(t *testing.T) {
	quick(t)
	for _, shown := range []bool{false, true} { // before its task ended, without all of its disks
		s := newLostSite(t, "")
		var told []dest.VM
		spec := lostSpec("Debian GNU/Linux 12")
		spec.Asked = func(v dest.VM) { told = append(told, v) }
		st, _ := s.c.pickStorage("DS1")
		nw, _ := s.c.pickNetwork("DefaultEdge")
		vm, err := s.d.createVM(s.c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if err != nil || len(told) != 2 {
			t.Fatalf("made: %+v %v; told %+v", vm, err, told)
		}
		s.f.mu.Lock()
		made, part := s.f.vms, map[string]map[string]interface{}{}
		if shown {
			part[vm.ID] = map[string]interface{}{}
			for k, v := range made[vm.ID] {
				if k != "ide1" {
					part[vm.ID][k] = v
				}
			}
		}
		s.f.vms = part
		s.f.taskAt = func(string) (int, string) {
			s.f.mu.Lock()
			s.f.vms = made
			s.f.mu.Unlock()
			return 100, ""
		}
		s.f.mu.Unlock()
		if found, whole, err := s.d.FindAsked(&told[1], 2); err != nil || !whole || found == nil || found.ID != vm.ID {
			t.Errorf("shown before: %v: %+v, complete %v: %v", shown, found, whole, err)
		}
	}
}
