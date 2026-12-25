//go:build linux

package source

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A /sys tree like the lab's CentOS 6.6 (RAID 1 on two partitions, RAID 5
// on three whole disks) plus a degraded and a stopped set.
func mdTree(t *testing.T) string {
	t.Helper()
	sys := t.TempDir()
	w := func(p, s string) {
		p = filepath.Join(sys, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set := func(name, level, want, degraded, state string, members ...string) {
		w("block/"+name+"/md/level", level)
		w("block/"+name+"/md/raid_disks", want)
		w("block/"+name+"/md/degraded", degraded)
		w("block/"+name+"/md/array_state", state)
		for _, m := range members {
			w("block/"+name+"/slaves/"+m+"/dev", "8:1")
		}
	}
	for _, p := range []string{"sdb/sdb1", "sdc/sdc1", "sdg/sdg1", "sdh/sdh2"} {
		w("block/"+p+"/partition", "1")
	}
	for _, d := range []string{"sdd", "sde", "sdf", "sda"} {
		w("block/"+d+"/size", "1000")
	}
	set("md0", "raid1", "2", "0", "clean", "sdc1", "sdb1")
	set("md1", "raid5", "3", "0", "active", "sdd", "sde", "sdf")
	set("md2", "raid1", "2", "1", "clean", "sdg1")
	set("md10", "raid1", "2", "0", "inactive", "sdh2")
	// As on the lab after "mdadm --fail": the failed member is still a
	// slave of the set, and its own state says faulty.
	for _, p := range []string{"sdi/sdi3", "sdj/sdj1"} {
		w("block/"+p+"/partition", "1")
	}
	set("md9", "raid1", "2", "1", "active", "sdi3", "sdj1")
	w("block/md9/md/dev-sdi3/state", "in_sync")
	w("block/md9/md/dev-sdj1/state", "faulty,write_error")
	// As on the lab after "mdadm --add": the member is back among the
	// slaves as a spare while the set fills it again.
	for _, p := range []string{"sdk/sdk1", "sdl/sdl1"} {
		w("block/"+p+"/partition", "1")
	}
	set("md11", "raid1", "2", "1", "active", "sdk1", "sdl1")
	w("block/md11/md/dev-sdk1/state", "in_sync")
	w("block/md11/md/dev-sdl1/state", "spare")
	if err := os.MkdirAll(filepath.Join(sys, "block/md127/md"), 0o755); err != nil { // not set up
		t.Fatal(err)
	}
	return sys
}

func TestMdSetsAndNotes(t *testing.T) {
	sets := mdSets(mdTree(t))
	if len(sets) != 6 || sets[0].Name != "md0" || sets[1].Name != "md1" || sets[2].Name != "md2" || sets[3].Name != "md9" || sets[4].Name != "md10" || sets[5].Name != "md11" {
		t.Fatalf("sets %+v", sets)
	}
	if got := strings.Join(sets[0].Disks, ","); got != "sdb,sdc" || strings.Join(sets[0].Members, ",") != "sdb1,sdc1" {
		t.Fatalf("md0 on %q: %+v", got, sets[0])
	}
	if got := strings.Join(sets[1].Disks, ","); got != "sdd,sde,sdf" {
		t.Fatalf("md1 on %q", got)
	}
	notes := mdNotes(sets)
	if len(notes) != 6 {
		t.Fatalf("%d notes: %q", len(notes), notes)
	}
	for i, want := range []string{
		"md RAID set md0 (raid1, 2 of 2 members: sdb1, sdc1; state clean) is copied with its disks (sdb, sdc) and put together again by the system on the new VM, so every one of these disks must be in the migration",
		"md1 (raid5, 3 of 3 members: sdd, sde, sdf; state active)",
		"md2 (raid1, 1 of 2 members: sdg1; state clean)",
		"md9 (raid1, 1 of 2 members: sdi3; faulty: sdj1; state active) is copied with its disks (sdi, sdj)",
		"md10 (raid1, 1 of 2 members: sdh2; state inactive)",
		"md11 (raid1, 1 of 2 members: sdk1; being rebuilt: sdl1; state active)",
	} {
		if !strings.Contains(notes[i], want) {
			t.Errorf("note %d:\n%s\nwant\n%s", i, notes[i], want)
		}
	}
	if strings.Contains(notes[0], "degraded") || strings.Contains(notes[1], "not started") {
		t.Errorf("a whole set is called broken: %q", notes[:2])
	}
	if !strings.Contains(notes[2], "It is degraded on the source now (1 member(s) missing or faulty)") || !strings.Contains(notes[3], "degraded on the source now") {
		t.Errorf("degraded set: %s", notes[2])
	}
	if !strings.Contains(notes[4], "It is not started on the source now") || strings.Contains(notes[4], "degraded on the source") {
		t.Errorf("stopped set: %s", notes[4])
	}
	if !strings.Contains(notes[5], "It is being rebuilt on the source now") || strings.Contains(notes[5], "missing or faulty") {
		t.Errorf("set being rebuilt: %s", notes[5])
	}
	if got := mdNotes(mdSets(t.TempDir())); len(got) != 0 {
		t.Errorf("a system without md: %q", got)
	}
}

func TestMdLeftOut(t *testing.T) {
	sets := mdSets(mdTree(t))
	all := map[string]bool{"sda": true, "sdb": true, "sdc": true, "sdd": true, "sde": true, "sdf": true, "sdg": true, "sdh": true, "sdi": true, "sdj": true}
	if got := mdLeftOut(sets, all); len(got) != 0 {
		t.Fatalf("every disk copied: %q", got)
	}
	// sdc and sdf left out: md0 and md1 are named; md2 and md10 (all of their disks copied) are not.
	delete(all, "sdc")
	delete(all, "sdf")
	got := mdLeftOut(sets, all)
	if len(got) != 2 || !strings.Contains(got[0], "md0 (raid1") || !strings.Contains(got[0], "has parts on disks that are not in this migration: sdc (copied: sdb)") ||
		!strings.Contains(got[1], "md1 (raid5") || !strings.Contains(got[1], "parts on disks that are not in this migration: sdf (copied: sdd, sde)") {
		t.Fatalf("two disks left out: %q", got)
	}
	// A set with none of its disks in the copy is the operator's choice.
	if got := mdLeftOut(sets, map[string]bool{"sda": true}); len(got) != 0 {
		t.Fatalf("only the system disk copied: %q", got)
	}
	// Two disks of one set missing: "are".
	if got := mdLeftOut(sets, map[string]bool{"sdd": true}); len(got) != 1 || !strings.Contains(got[0], "not in this migration: sde, sdf (copied") {
		t.Fatalf("two of three missing: %q", got)
	}
}
