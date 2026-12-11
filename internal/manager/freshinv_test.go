package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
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
	if !strings.Contains(pf, "faulty: vdd1") || strings.Contains(pf, "NOT among the disks") {
		t.Fatalf("pre-check with every disk:\n%s", pf)
	}
	// The same machine with vdd left out of the migration: said first.
	part := *m.Nodes[n.ID].Machine
	part.Disks = disks[:2]
	got := Preflight(&part)
	if len(got) == 0 || !strings.HasPrefix(got[0], "md RAID set md9 (raid1) has parts on vdd, which is NOT among the disks of this migration (copied: vdc)") {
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
