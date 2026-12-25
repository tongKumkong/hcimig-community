package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// The migration keeps what stays with its disks and sends it with every copy's
// order: a restart of the source can give their names to others.
func TestDisksAreFollowedByTheirPlaces(t *testing.T) {
	m, _ := testManager(t)
	for _, c := range []struct {
		name   string
		places []string // of sda, sdb, sdc
		disks  []string // chosen
		want   map[string]string
	}{
		{"app1", []string{"naa.1", "naa.2", "naa.3"}, []string{"sda", "sdb"}, map[string]string{"sda": "naa.1", "sdb": "naa.2", "-sdc": "naa.3"}},
		{"app2", []string{"naa.1", "naa.2", "naa.3"}, nil, map[string]string{"sda": "naa.1", "sdb": "naa.2", "sdc": "naa.3"}},
		// One that nothing is known of: they are read by name, and none that is
		// left out may have the name of another then.
		{"app3", []string{"naa.1", "", "naa.3"}, []string{"sda", "sdb"}, map[string]string{"sda": "naa.1", "sdb": "", "-sdc": "naa.3"}},
		{"app4", []string{"", "", ""}, nil, nil}, // an older agent
	} {
		mc := &inventory.Machine{Hostname: c.name, Platform: "linux", OS: "Example Linux 9", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
			NICs: []inventory.NIC{{Name: "eth0", MAC: "52:54:00:00:00:0" + c.name[3:]}}}
		for i, p := range c.places {
			mc.Disks = append(mc.Disks, inventory.Disk{Index: i, Name: "sd" + string(rune('a'+i)), Size: int64(2+i) << 30, Bootable: i == 0, Place: p})
		}
		n, err := m.register(&RegisterReq{Kind: "agent", Name: c.name, Version: "test", Machine: mc}, "192.0.2.2"+c.name[3:])
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: c.disks})
		if err != nil {
			t.Fatal(err)
		}
		rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "vm-" + c.name, MACs: []string{"fe:fc:fe:00:01:0" + c.name[3:]}, DiskMB: j.Spec.DiskMB, IPs: []string{"127.0.0.1"}}, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Action(j.ID, "bind", rcv.ID); err != nil {
			t.Fatal(err)
		}
		pollCmds(t, m, rcv, nil)
		if err := m.Action(j.ID, "sync", ""); err != nil {
			t.Fatal(err)
		}
		sent := false
		for _, cmd := range pollCmds(t, m, n, nil) {
			if cmd.Cmd == "sync" {
				sent = true
				got := map[string]string{}
				for d, p := range cmd.DiskPlaces {
					got[d] = p
				}
				for d, p := range cmd.LeftPlaces {
					got["-"+d] = p
				}
				if a, b := fmt.Sprint(got), fmt.Sprint(c.want); a != b && len(got)+len(c.want) > 0 {
					t.Errorf("%s: the order says %s, want %s", c.name, a, b)
				}
			}
		}
		if !sent {
			t.Errorf("%s: no order for a copy", c.name)
		}
		if c.name != "app1" {
			continue
		}
		// The source restarted, and the disk that was left out has the name of
		// a chosen one: the record still pairs each name with its disk.
		b, _ := json.Marshal(mc)
		var now inventory.Machine
		if err := json.Unmarshal(b, &now); err != nil {
			t.Fatal(err)
		}
		now.Disks[1].Name, now.Disks[2].Name = "sdc", "sdb"
		m.noteMachine(n.ID, n.Secret, &now)
		copied, left := diskSplit(m.Jobs[j.ID], jobMachine(m.Jobs[j.ID], m.Nodes[n.ID].Machine))
		if got, want := fmt.Sprint(copied, left), fmt.Sprint([]HandoffDisk{{Name: "sda", Bytes: 2 << 30}, {Name: "sdb", Bytes: 3 << 30}}, []HandoffDisk{{Name: "sdc", Bytes: 4 << 30}}); got != want {
			t.Errorf("the record after the restart: %s, want %s", got, want)
		}
		if n := m.Nodes[n.ID].Machine.Disks[1].Name; n != "sdc" {
			t.Errorf("the machine's own inventory was changed: %s", n)
		}
	}
}

// The same beside software RAID that becomes plain disks: until now only the
// sets were followed there, and the disk that was left out was written over the
// data disk's copy when a restart gave it that disk's name.
func TestDisksBesidePlainDisksAreFollowed(t *testing.T) {
	m, _ := testManager(t)
	// names: what the system calls its disks at this start, by their places.
	mach := func(names map[string]string) *inventory.Machine {
		disk := func(place string, gb int64) inventory.Disk {
			return inventory.Disk{Name: names[place], Size: gb << 30, Place: place, Bootable: place == "system"}
		}
		system, data, backup := disk("system", 8), disk("data", 3), disk("backup", 3)
		md0 := inventory.Disk{Name: "md0", Path: "/dev/md0", Size: 2 << 30, Plain: &inventory.PlainDisk{Kind: "md", Dev: "/dev/md0", ID: "aaaa", Level: "raid1", Under: []string{names["half1"], names["half2"]}}}
		return &inventory.Machine{Hostname: "db1", Platform: "linux", OS: "Example Linux 9", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
			Disks: []inventory.Disk{system, data, backup, disk("half1", 2), disk("half2", 2)},
			NICs:  []inventory.NIC{{Name: "eth0", MAC: "52:54:00:00:00:01"}},
			Sets:  []inventory.DiskSet{{Name: "md RAID set md0 (raid1)", Disks: []string{names["half1"], names["half2"]}}},
			Plain: &inventory.PlainPlan{Disks: []inventory.Disk{system, data, backup, md0}, Dropped: []string{names["half1"], names["half2"]},
				Changes: []inventory.PlainChange{{Set: "md RAID set md0 (raid1)", Disk: "md0", Size: md0.Size, Note: "md RAID set md0 (raid1) becomes one plain disk"}}}}
	}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "db1", Version: "test", Machine: mach(map[string]string{"system": "sda", "data": "sdb", "backup": "sdc", "half1": "sdd", "half2": "sde"})}, "192.0.2.20")
	if err != nil {
		t.Fatal(err)
	}
	j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: []string{"sda", "sdb", "md0"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(j.Plain, j.DiskPlaces, j.LeftPlaces, j.PlainIDs), "true map[sda:system sdb:data] map[sdc:backup] map[md0:aaaa]"; got != want {
		t.Fatalf("the migration keeps %s, want %s", got, want)
	}
	// Everything has another name after a restart, the backup disk the data disk's.
	now := mach(map[string]string{"half1": "sda", "backup": "sdb", "system": "sdc", "half2": "sdd", "data": "sde"})
	before, _ := json.Marshal(now)
	m.noteMachine(n.ID, n.Secret, now)
	mc := jobMachine(m.Jobs[j.ID], m.Nodes[n.ID].Machine)
	var got []string
	for _, d := range mc.Disks {
		got = append(got, d.Name+" "+firstOf(d.Place, d.Path))
	}
	if s := strings.Join(got, ", "); s != "sda system, sdb data, md0 /dev/md0" {
		t.Errorf("the migration's disks after the restart: %s", s)
	}
	if after, _ := json.Marshal(m.Nodes[n.ID].Machine); string(after) != string(before) {
		t.Errorf("the machine's own inventory was changed:\n%s\n%s", before, after)
	}
	// A set of which one disk is left out is named by the same names.
	if all := disksAsNamed(now, j.DiskPlaces); len(all.Sets) != 1 || len(all.Plain.Dropped) != 2 || strings.Join(all.Sets[0].Disks, " ") != strings.Join(all.Plain.Dropped, " ") ||
		contains(all.Plain.Dropped, "sda") || contains(all.Plain.Dropped, "sdb") {
		t.Errorf("the set lies on %v, not copied are %v", all.Sets, all.Plain.Dropped)
	}
}

// A migration that an earlier release set up knows nothing that stays with its
// disks: it follows them from its agent's update on. Whether the names are still
// those of the day it was set up is known when the machine was not started again
// since; otherwise its record asks a person to look.
func TestAMigrationOfAnEarlierReleaseFollowsItsDisks(t *testing.T) {
	mach := func(places ...string) *inventory.Machine {
		mc := &inventory.Machine{Hostname: "app1", Platform: "linux", OS: "Example Linux 9", Firmware: "bios", CPUs: 2, MemoryMB: 2048, NICs: []inventory.NIC{{Name: "eth0", MAC: "52:54:00:00:00:01"}}}
		for i, p := range places {
			mc.Disks = append(mc.Disks, inventory.Disk{Name: "sd" + string(rune('a'+i)), Size: int64(i+4) << 30, Place: p, Bootable: i == 0})
		}
		return mc
	}
	for _, c := range []struct {
		name   string
		up     int64
		grown  int64 // what sdb had more at the earlier copy
		places []string
		want   string
		line   string
	}{
		{"running since before", 7200, 0, []string{"naa.1", "naa.2", "naa.3"}, "map[sda:naa.1 sdb:naa.2] map[sdc:naa.3]", "from now on its disks are followed"},
		{"started again since", 60, 0, []string{"naa.1", "naa.2", "naa.3"}, "map[sda:naa.1 sdb:naa.2] map[sdc:naa.3]", "the next copy reads sda (4.0 gib), sdb (5.0 gib); not copied: sdc (6.0 gib)"},
		{"not known since when", 0, 0, []string{"naa.1", "naa.2", "naa.3"}, "map[sda:naa.1 sdb:naa.2] map[sdc:naa.3]", "look on the source"},
		{"another disk by its size", 7200, 1 << 30, []string{"naa.1", "naa.2", "naa.3"}, "map[] map[]", ""},
		{"an agent of then", 7200, 0, []string{"", "", ""}, "map[] map[]", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := testManager(t)
			n, err := m.register(&RegisterReq{Kind: "agent", Name: "app1", Version: "old", Machine: mach("", "", "")}, "192.0.2.20")
			if err != nil {
				t.Fatal(err)
			}
			j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: []string{"sda", "sdb"}})
			if err != nil {
				t.Fatal(err)
			}
			if j.DiskPlaces != nil || j.LeftPlaces != nil {
				t.Fatalf("known of an agent that does not say it: %v %v", j.DiskPlaces, j.LeftPlaces)
			}
			j.Created = time.Now().Add(-time.Hour)
			j.SrcDisks = []transfer.DiskRef{{Name: "sda", Size: 4 << 30}, {Name: "sdb", Size: 5<<30 + c.grown}}
			for i := 0; i < 2; i++ { // the second time nothing is left to do
				if _, err := m.register(&RegisterReq{Kind: "agent", Name: "app1", ID: n.ID, Secret: n.Secret, Version: "test", Machine: mach(c.places...), Up: c.up}, "192.0.2.20"); err != nil {
					t.Fatal(err)
				}
			}
			if got := fmt.Sprint(j.DiskPlaces, j.LeftPlaces); got != c.want {
				t.Errorf("followed: %s, want %s", got, c.want)
			}
			log := strings.ToLower(strings.Join(j.Log, "\n"))
			if n := strings.Count(log, "set up with an earlier release of hcimig"); c.line == "" && n != 0 || c.line != "" && (n != 1 || !strings.Contains(log, c.line)) {
				t.Errorf("its record says so %d time(s):\n%s", n, log)
			}
		})
	}
}
