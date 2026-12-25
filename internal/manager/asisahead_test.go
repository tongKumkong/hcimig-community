package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// A system hcimig cannot adapt is named when the machine is set up. A
// firewall on FreeBSD got "no problems found" until 2026-12-24, and the
// words "nothing was adapted" came at the cutover, seconds before its source
// went off.
func TestPreflightNamesASystemItCannotAdapt(t *testing.T) {
	check := func(platform, os string) string {
		return strings.Join(Preflight(&inventory.Machine{Platform: platform, OS: os,
			Disks: []inventory.Disk{{Name: "Hard disk 1", Size: 1 << 30, Boot: true, Bootable: true}}, NICs: []inventory.NIC{{Name: "Network adapter 1"}}}), "\n")
	}
	for _, os := range []string{"FreeBSD 14 or later versions (64-bit)", "Oracle Solaris 11 (64-bit)", "pfSense 2.7.2"} {
		got := check("vmware", os)
		if !strings.Contains(got, "("+os+") as it is and cannot adapt it") || !strings.Contains(got, `ifconfig_em0_name="vmx0"`) || !strings.Contains(got, "test start") {
			t.Errorf("%s: %q", os, got)
		}
	}
	// A Linux or Windows, a name that says nothing, and an agent, which is
	// in a system hcimig knows.
	for _, x := range [][2]string{{"vmware", "Rocky Linux 9 (64-bit)"}, {"vmware", "Other (64-bit)"}, {"vmware", ""}, {"linux", "Rocky Linux 9.6"}} {
		if got := check(x[0], x[1]); got != "no problems found" {
			t.Errorf("%q: %q", x, got)
		}
	}
}

// What the platform calls "Other", or calls wrongly, is known after the
// first copy: the look at the copied disks recognises no system. That is said
// once, before the cutover, and taken back when a later look reads it.
func TestALookThatFindsNoSystemIsSaid(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	mk := func(id, os string) (*Job, func(g inventory.GuestLook, at time.Time)) {
		src := r.source("src-"+id, "192.0.2.60", true, os)
		rcv := &Node{ID: "rcv-" + id, Name: id, Kind: "receiver", JobID: id, LastSeen: time.Now()}
		m.Nodes[rcv.ID] = rcv
		j := &Job{ID: id, Name: id, Destination: "d", State: "synced", SourceNode: src.ID, Receiver: rcv.ID}
		m.Jobs[id] = j
		return j, func(g inventory.GuestLook, at time.Time) {
			rcv.Status, _ = json.Marshal(&transfer.Status{Phase: "idle", Guest: &g, GuestAt: &at})
			m.lookStatus(rcv)
		}
	}
	at := time.Now().Add(-time.Hour)
	j, look := mk("other", "Other (64-bit)")
	if got := m.cutoverCheckOf(j).NotAdapted; got != "" {
		t.Fatalf("nothing is known before the first look: %q", got)
	}
	look(inventory.GuestLook{}, at)
	look(inventory.GuestLook{}, at.Add(time.Minute))
	if n := logCount(j, "preflight: no Linux or Windows was recognised on the copied disks (the source's platform calls it Other (64-bit))"); n != 1 || m.cutoverCheckOf(j).NotAdapted != "?" {
		t.Fatalf("said %d times, check %q: %v", n, m.cutoverCheckOf(j).NotAdapted, j.Log)
	}
	look(inventory.GuestLook{Platform: "linux", OS: "Rocky Linux 9.6"}, at.Add(2*time.Minute))
	if m.cutoverCheckOf(j).NotAdapted != "" {
		t.Fatal("a later look read the system: it will be adapted")
	}

	// Named by the platform: the pre-check said it, the look does not again.
	j, look = mk("bsd", "FreeBSD 13 (64-bit)")
	if got := m.cutoverCheckOf(j).NotAdapted; got != "FreeBSD 13 (64-bit)" {
		t.Fatalf("known by its name: %q", got)
	}
	look(inventory.GuestLook{}, at)
	if n := logCount(j, "preflight: "); n != 0 {
		t.Fatalf("said again: %v", j.Log)
	}
	// Left as it is by choice: that was a person's decision.
	j.Params = map[string]string{"adapt": "off"}
	if got := m.cutoverCheckOf(j).NotAdapted; got != "" {
		t.Fatalf("left as it is by choice: %q", got)
	}
	// Encrypted is another matter, with words of its own.
	j, look = mk("enc", "Microsoft Windows Server 2019 (64-bit)")
	look(inventory.GuestLook{Encrypted: "/dev/sdb: BitLocker, partition 3"}, at)
	if j.NoSystem || m.cutoverCheckOf(j).NotAdapted != "" {
		t.Fatalf("encrypted: %+v", j.NoSystem)
	}
}

// More disks than IDE shows such a system: said when it is set up. An
// adapted system gets VirtIO, so nothing is said of it.
func TestDisksASystemThatIsNotAdaptedDoesNotSee(t *testing.T) {
	var got dest.BootOptions
	dest.Register("ide3-asis-test", func(map[string]string) (dest.Driver, error) { return ideDriver{&got}, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["ide3"] = &Destination{Name: "ide3", Driver: "ide3-asis-test"}
	m.mu.Unlock()
	for _, x := range []struct {
		name, os string
		disks    int
		said     bool
	}{{"bsd51", "FreeBSD 14 or later versions (64-bit)", 5, true}, {"bsd52", "FreeBSD 14 or later versions (64-bit)", 3, false}, {"lin53", "Rocky Linux 9 (64-bit)", 5, false}} {
		n := disksSource(t, m, x.name, "scsi", x.disks)
		m.locked(func() { n.Machine.OS, n.Machine.Platform = x.os, "vmware" })
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: "ide3"})
		if err != nil {
			t.Fatalf("%s: %v", x.name, err)
		}
		m.locked(func() {
			if said := logCount(j, "on IDE its system sees only 3 of them") == 1; said != x.said {
				t.Errorf("%s with %d disks: said %v: %v", x.os, x.disks, said, j.Log)
			}
		})
	}
}
