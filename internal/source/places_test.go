package source

import (
	"bytes"
	"encoding/binary"
	"sort"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// Windows numbers its disks in the order in which it finds them: the disks of a
// migration are known again by the ids in their partition tables.
func TestDisksAreFollowedByTheirTables(t *testing.T) {
	gpt := func(id byte, sector int) []byte {
		b := make([]byte, 64<<10)
		copy(b[sector:], "EFI PART")
		b[sector+56] = id
		return b
	}
	mbr := func(id uint32) []byte {
		b := make([]byte, 64<<10)
		binary.LittleEndian.PutUint32(b[440:], id)
		b[510], b[511] = 0x55, 0xaa
		return b
	}
	disks := func(tables ...[]byte) (out []inventory.Disk) {
		for i, b := range tables {
			name := "PhysicalDrive" + string(rune('0'+i))
			if i == 3 {
				name = "PhysicalDrive12"
			}
			out = append(out, inventory.Disk{Name: name, Place: inventory.TableID(bytes.NewReader(b), 512)})
		}
		return out
	}
	system, data, backup, logs := mbr(0x1234), gpt(1, 512), gpt(2, 4096), gpt(3, 512)
	for _, c := range []struct {
		what        string
		then, since []inventory.Disk
		chosen      string
		want        string
	}{
		{"the backup disk was left out", disks(system, data, backup, logs), disks(system, backup, data, logs),
			"PhysicalDrive0 physicaldrive1 PhysicalDrive12", "PhysicalDrive0 PhysicalDrive2 PhysicalDrive12"},
		{"all: the order stays, 12 after 2", disks(system, data, backup, logs), disks(logs, system, data, backup),
			"", "PhysicalDrive1 PhysicalDrive2 PhysicalDrive12 PhysicalDrive0"},
		{"a new disk without a table: by name", disks(system, data, make([]byte, 64<<10)), disks(system, make([]byte, 64<<10), data),
			"", "PhysicalDrive0 PhysicalDrive1 PhysicalDrive2"},
		{"two disks with one id: by name", disks(system, data, data), disks(data, system, data),
			"PhysicalDrive1", "PhysicalDrive1"},
	} {
		o := Options{Disks: strings.Fields(c.chosen), Places: map[string]string{}}
		for _, d := range selectDisks(c.then, o) {
			o.Places[d.Name] = d.Place
		}
		all, err := followPlaces(c.since, &o, driveLess)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range selectDisks(all, o) {
			got = append(got, d.Name)
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s: %s is read, want %s", c.what, s, c.want)
		}
	}
}

// Beside RAID sets that are read as plain disks, the other disks are followed
// too: the names of the plan that the copy takes are those of now, a set keeps
// its own, and no member of a set is left out for a name of the day the agent
// was installed.
func TestDisksBesidePlainDisksAreFollowed(t *testing.T) {
	disks := func(order string) (out []inventory.Disk) {
		for i, p := range strings.Fields(order) {
			out = append(out, inventory.Disk{Name: "sd" + string(rune('a'+i)), Place: p})
		}
		return out
	}
	places, left := map[string]string{"sda": "system", "sdb": "data"}, map[string]string{"sdc": "backup"}
	ids := map[string]string{"md0": "aaaa"}
	for _, c := range []struct {
		what, since string
		o           Options
		pick, all   string // "" : refused
	}{
		{"nothing moved", "system data backup half1 half2", Options{PlainPick: []string{"sda", "sdb", "md0"}}, "sda sdb md0", "sda sdb sdc sdd sde"},
		{"the backup disk has the name of the data disk", "system backup data half1 half2", Options{PlainPick: []string{"sda", "sdb", "md0"}}, "sda sdc md0", "sda sdb sdc sdd sde"},
		{"a half of the set has it", "half1 half2 system backup data", Options{PlainPick: []string{"sda", "/dev/sdb", "md0"}}, "sdc sde md0", "sda sdc sdb sde sdd"},
		{"the backup disk was left out when the agent was installed", "system half1 half2 backup data", Options{Exclude: []string{"sdc"}}, "md0 sda sde", "sda sdb sde sdc sdd"},
		{"the data disk is gone", "system backup half1 half2", Options{PlainPick: []string{"sda", "sdb", "md0"}}, "", ""},
	} {
		o := c.o
		o.Plain, o.PlainIDs, o.Places, o.LeftPlaces = true, ids, places, left
		all, err := followPlaces(disks(c.since), &o, driveLess)
		if (err != nil) != (c.pick == "") {
			t.Errorf("%s: %v", c.what, err)
		}
		if err != nil || c.pick == "" {
			continue
		}
		var got []string
		for _, d := range all {
			got = append(got, d.Name)
		}
		pick := append([]string(nil), o.PlainPick...)
		if len(c.o.Exclude) > 0 {
			sort.Strings(pick)
		}
		if a, b := strings.Join(pick, " "), strings.Join(got, " "); a != c.pick || b != c.all || len(o.Exclude) > 0 || len(o.Disks) > 0 {
			t.Errorf("%s: takes %s of %s (without %v, only %v), want %s of %s", c.what, a, b, o.Exclude, o.Disks, c.pick, c.all)
		}
	}
}
