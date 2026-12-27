package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// An agent's changed inventory, sent with a poll, replaces the one from its
// enrolment: the next job's pre-check says what is true now.
func TestFreshInventoryReachesThePreflight(t *testing.T) {
	m, _ := testManager(t)
	disks := []inventory.Disk{{Name: "vda", Size: 8 << 30, Boot: true, Bootable: true}, {Name: "vdc", Size: 2 << 30}, {Name: "vdd", Size: 2 << 30}}
	whole := "md RAID set md9 (raid1, 2 of 2 members: vdc3, vdd1; state active) is copied with its disks (vdc, vdd)"
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "db1", Machine: &inventory.Machine{Hostname: "db1", Platform: "linux", OS: "CentOS 6", Firmware: "bios",
		Disks: disks, NICs: []inventory.NIC{{Name: "eth0"}}, Notes: []string{whole}}}, "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	degraded := "md RAID set md9 (raid1, 1 of 2 members: vdc3; faulty: vdd1; state active) is copied with its disks (vdc, vdd). It is degraded on the source now (1 member(s) missing or faulty)"
	fresh := &inventory.Machine{Hostname: "db1", Platform: "linux", OS: "CentOS 6", Firmware: "bios", Disks: disks, NICs: []inventory.NIC{{Name: "eth0"}},
		Notes: []string{degraded}, Sets: []inventory.DiskSet{{Name: "md RAID set md9 (raid1)", Disks: []string{"vdc", "vdd"}}}}

	// Not with a wrong secret, and not another kind of machine.
	m.noteMachine(n.ID, "wrong", fresh)
	other := *fresh
	other.Platform = "windows"
	m.noteMachine(n.ID, n.Secret, &other)
	if got := m.Nodes[n.ID].Machine.Notes[0]; got != whole {
		t.Fatalf("an inventory that must not be taken was taken: %s", got)
	}

	m.noteMachine(n.ID, n.Secret, fresh)
	if got := m.Nodes[n.ID].Machine.Notes[0]; got != degraded {
		t.Fatalf("the fresh inventory was not taken: %s", got)
	}
	pf := strings.Join(Preflight(m.Nodes[n.ID].Machine), "\n")
	if !strings.Contains(pf, "faulty: vdd1") || strings.Contains(pf, "disks that are not in this migration") {
		t.Fatalf("pre-check with every disk:\n%s", pf)
	}
	// The same machine with vdd left out of the migration: said first.
	part := *m.Nodes[n.ID].Machine
	part.Disks = disks[:2]
	got := Preflight(&part)
	if len(got) == 0 || !strings.HasPrefix(got[0], "md RAID set md9 (raid1) has parts on disks that are not in this migration: vdd (copied: vdc)") {
		t.Fatalf("a set's disk left out:\n%s", strings.Join(got, "\n"))
	}
}

func TestNotesDiff(t *testing.T) {
	before := []string{"/ has 812 MiB free", "md RAID set md0 (raid, state clean)"}
	now := []string{"/ has 640 MiB free", "md RAID set md0 (raid, state clean). It is degraded"}
	added, gone := notesDiff(before, now)
	if len(added) != 1 || !strings.Contains(added[0], "degraded") || len(gone) != 1 || gone[0] != before[1] {
		t.Fatalf("added %q gone %q", added, gone)
	}
	if a, g := notesDiff(before, []string{"/ has 1 MiB free", before[1]}); len(a)+len(g) != 0 {
		t.Fatalf("only a figure changed: %q %q", a, g)
	}
	// A set that runs normally goes between these states with every write.
	if a, g := notesDiff(before, []string{before[0], "md RAID set md0 (raid, state write-pending)"}); len(a)+len(g) != 0 {
		t.Fatalf("a running set's state is not a change: %q %q", a, g)
	}
	if a, _ := notesDiff(before, []string{before[0], "md RAID set md0 (raid, state inactive)"}); len(a) != 1 {
		t.Fatalf("a set that stopped is a change: %q", a)
	}
}

// A reader of a VM through its platform, started by a collector, sends the
// VM's description again when it changed: a disk added to the VM after the
// reader enrolled is on the new VM made for the next job (the lab,
// 2026-12-10: the job was made with 1 disk of 2, and adding the machine
// again read the same old record).
func TestPlatformReaderRecordIsRefreshed(t *testing.T) {
	m, _ := testManager(t)
	one := []inventory.Disk{{Name: "Hard disk 1", Size: 60 << 30, Boot: true, Bootable: true}}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "vc-win2022-G1", Machine: &inventory.Machine{Hostname: "g1", Platform: "vmware", OS: "Windows Server 2022", Firmware: "uefi",
		CPUs: 2, MemoryMB: 4096, Disks: one, NICs: []inventory.NIC{{Name: "Network adapter 1", MAC: "00:50:56:00:00:01"}}}}, "192.0.2.20")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	n.Via = "hcimig-collector-5bc3"
	fresh := *n.Machine
	m.mu.Unlock()
	fresh.Disks = append(append([]inventory.Disk(nil), one...), inventory.Disk{Name: "Hard disk 2", Size: 2 << 30})
	m.noteMachine(n.ID, n.Secret, &fresh)
	j := addJob(t, m, n)
	if len(j.Spec.DiskMB) != 2 {
		t.Fatalf("the new VM is made for %d disk(s) (%v); the VM has 2", len(j.Spec.DiskMB), j.Spec.DiskMB)
	}
}

// A Hyper-V VM's reader looks at the VM without opening its disks; its
// first copy finds the BitLocker volumes, and its next inventory carries
// them (cmd/hcimig, withSeen). The lab (2026-12-11): nothing said it before
// the cutover. Now the machine's check before starting, its page (the same
// lines) and the report say it, once.
func TestEncryptionFoundByACopyIsSaidBeforeTheCutover(t *testing.T) {
	m, _ := testManager(t)
	disks := []inventory.Disk{{Name: "Hard disk 0:0", Size: 60 << 30, Boot: true, Bootable: true}, {Name: "Hard disk 0:1", Size: 20 << 30}}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "dc1", VMRef: "dc1", Machine: &inventory.Machine{Hostname: "dc1", Platform: "hyperv", OS: "Windows Server 2022", Firmware: "uefi",
		CPUs: 2, MemoryMB: 4096, Disks: disks, NICs: []inventory.NIC{{Name: "Network Adapter", MAC: "00:15:5d:00:00:01"}}}}, "192.0.2.30")
	if err != nil {
		t.Fatal(err)
	}
	j := addJob(t, m, n)
	pre := func() string {
		m.mu.Lock()
		defer m.mu.Unlock()
		var l []string
		for _, s := range j.Log {
			if strings.Contains(s, "preflight: ") && strings.Contains(s, "BitLocker") {
				l = append(l, s)
			}
		}
		return strings.Join(l, "\n")
	}
	if s := pre(); s != "" {
		t.Fatalf("BitLocker said before anything was read: %s", s)
	}
	m.mu.Lock()
	seen := *n.Machine
	m.mu.Unlock()
	seen.Disks = append([]inventory.Disk(nil), disks...)
	seen.Disks[0].Encrypted = "BitLocker, partition 3"
	seen.Disks[1].Encrypted = "BitLocker suspended, partition 2"
	m.noteMachine(n.ID, n.Secret, &seen)
	s := pre()
	if strings.Count(s, "\n") != 1 || !strings.Contains(s, "disk Hard disk 0:0 holds a BitLocker volume (BitLocker, partition 3)") || !strings.Contains(s, "recovery key at its first start on HCI: that is expected") ||
		!strings.Contains(s, "disk Hard disk 0:1 holds a BitLocker volume (BitLocker suspended, partition 2)") || !strings.Contains(s, "Resume-BitLocker") {
		t.Fatalf("after the first copy the check before starting says:\n%s", s)
	}
	// The next looks say the same: nothing more in the record, also when a
	// reader started again forgot and found it once more.
	m.noteMachine(n.ID, n.Secret, &seen)
	bare := seen
	bare.Disks = disks
	m.noteMachine(n.ID, n.Secret, &bare)
	m.noteMachine(n.ID, n.Secret, &seen)
	if got := pre(); got != s {
		t.Fatalf("said again:\n%s", got)
	}
	// The lab, release 148: suspended, then resumed. Each change is said,
	// also a word said before; the last line is the state now.
	susp := seen
	susp.Disks = append([]inventory.Disk(nil), seen.Disks...)
	susp.Disks[0].Encrypted = "BitLocker suspended, partition 3"
	m.noteMachine(n.ID, n.Secret, &susp)
	m.noteMachine(n.ID, n.Secret, &seen)
	all := pre()
	lines := strings.Split(all, "\n")
	if len(lines) != 4 || !strings.Contains(lines[2], "disk Hard disk 0:0 holds a BitLocker volume (BitLocker suspended, partition 3)") ||
		!strings.Contains(lines[3], "disk Hard disk 0:0 holds a BitLocker volume (BitLocker, partition 3)") {
		t.Fatalf("locked, suspended, locked again:\n%s", all)
	}
	// A reader started again that finds the same word says nothing.
	m.noteMachine(n.ID, n.Secret, &bare)
	m.noteMachine(n.ID, n.Secret, &seen)
	if got := pre(); got != all {
		t.Fatalf("said again after a restart:\n%s", got)
	}
	h := reportPageOf(t, m, "job="+j.ID)
	if !strings.Contains(h, "Encrypted on the source") || !strings.Contains(h, "Hard disk 0:0 (BitLocker, partition 3)") {
		t.Fatal("the report does not say which volumes are encrypted")
	}
}

// The lab, release 148: the disks were opened at the start of a copy, but
// the pre-check heard of BitLocker only when the copy ended (the reader's
// look is taken between copies). The copy's first progress carries it.
func TestEncryptionSaidWhenTheCopyStarts(t *testing.T) {
	m, _ := testManager(t)
	disks := []inventory.Disk{{Name: "Hard disk 0:0", Size: 60 << 30, Boot: true, Bootable: true}}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "dc1", VMRef: "dc1", Machine: &inventory.Machine{Hostname: "dc1", Platform: "hyperv", OS: "Windows Server 2022", Firmware: "uefi",
		CPUs: 2, MemoryMB: 4096, Disks: disks, NICs: []inventory.NIC{{Name: "Network Adapter", MAC: "00:15:5d:00:00:01"}}}}, "192.0.2.30")
	if err != nil {
		t.Fatal(err)
	}
	j := addJob(t, m, n)
	count := func() int {
		m.mu.Lock()
		defer m.mu.Unlock()
		c := 0
		for _, s := range j.Log {
			if strings.Contains(s, "preflight: disk Hard disk 0:0 holds a BitLocker volume (BitLocker, partition 2)") {
				c++
			}
		}
		return c
	}
	rep := &Report{Job: j.ID, Pass: j.PassNo, Progress: &transfer.Progress{TotalSize: 100, Phase: "syncing"}, SourceEncrypted: map[string]string{"Hard disk 0:0": "BitLocker, partition 2"}}
	if err := m.report(n.ID, n.Secret, rep); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatalf("not said when the copy started: %v", j.Log)
	}
	// The look after the copy says the same: nothing more.
	m.mu.Lock()
	seen := *n.Machine
	m.mu.Unlock()
	if seen.Disks[0].Encrypted != "BitLocker, partition 2" {
		t.Fatalf("the source's record: %+v", seen.Disks)
	}
	m.noteMachine(n.ID, n.Secret, &seen)
	m.report(n.ID, n.Secret, rep)
	if count() != 1 {
		t.Fatalf("said again: %v", j.Log)
	}
}

// What a machine is used for comes with its fresh inventory as well. It was taken with the
// next copy only: until then the dialog spoke of what the machine had been, and a plan that
// would be refused was not said, for as long as no copy ran.
func TestWhatAMachineIsUsedForIsTakenAtOnce(t *testing.T) {
	f := newGroupFix(t)
	j := f.add("dc02", "", 1, "keep", "windows", "")
	now := func(roles ...inventory.Role) (held string, said interface{}) {
		t.Helper()
		var mc inventory.Machine
		var id, secret string
		f.with(func(m *Manager) {
			n := m.Nodes[j.SourceNode]
			n.Secret, n.JobID, mc = "s", j.ID, *n.Machine
			id, secret, mc.Roles = n.ID, n.Secret, roles
			if len(mc.Disks) == 0 {
				mc.Disks = []inventory.Disk{{Name: "disk0", Size: 1 << 30}}
			}
		})
		f.m.noteMachine(id, secret, &mc)
		f.with(func(m *Manager) { m.cutoverPlanTick(); held = j.PlanHeld })
		_, out := asked(t, f.m, "GET", "/api/jobs/"+j.ID+"/cutover-check", "")
		return held, out["roles"]
	}
	f.with(func(m *Manager) { at := time.Now().Add(6 * time.Hour); j.CutoverPlan = &at })
	if held, said := now(); held != "" || len(said.([]interface{})) != 0 {
		t.Fatalf("a plain server: %q, %v", held, said)
	}
	if held, said := now(inventory.Role{Kind: inventory.RoleDC}); !strings.Contains(held, "domain controller") || !has(said, "kind:domain-controller") {
		t.Errorf("it became a domain controller, hours before its planned cutover: held %q, the dialog has %v", held, said)
	}
	if held, said := now(); held != "" || len(said.([]interface{})) != 0 {
		t.Errorf("and is none any more: held %q, the dialog has %v", held, said)
	}
	if n := strings.Count(logOf(j), "guest.roles"); n > 2 {
		t.Errorf("said %d times:\n%s", n, logOf(j))
	}
}
