package inventory

import (
	"strings"
	"testing"
)

func followPlan() *PlainPlan {
	md := func(name, id string, size int64) Disk {
		return Disk{Name: name, Path: "/dev/" + name, Size: size, Plain: &PlainDisk{Kind: "md", Dev: "/dev/" + name, ID: id}}
	}
	return &PlainPlan{
		Disks: []Disk{
			{Name: "vda", Size: 8 << 30},
			{Name: "vdb", Size: 4 << 30, Blank: []BlankPart{{Name: "vdb1", Of: "md126"}, {Name: "vdb2", Of: "md127"}}},
			md("md126", "aaaa", 1<<30), md("md127", "bbbb", 2<<30),
		},
		Changes: []PlainChange{{Set: "md RAID set md126 (raid1)", Disk: "md126"}, {Set: "md RAID set md127 (raid1)", Disk: "md127"}},
	}
}

func names(p *PlainPlan) string {
	var n []string
	for _, d := range p.Disks {
		s := d.Name
		if d.Plain != nil {
			s += "=" + d.Plain.ID + "@" + d.Path
		}
		n = append(n, s)
	}
	return strings.Join(n, " ")
}

// The system numbered two sets the other way round at a restart: the
// migration keeps its names and its order, and reads each set where the
// system has it now.
func TestFollowIDsWhenTheNumbersSwapped(t *testing.T) {
	p := followPlan()
	// As set up: md126 was the set bbbb, md127 the set aaaa.
	moved, err := p.FollowIDs(map[string]string{"md126": "bbbb", "md127": "aaaa"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(p), "vda vdb md126=bbbb@/dev/md127 md127=aaaa@/dev/md126"; got != want {
		t.Fatalf("disks %q, want %q", got, want)
	}
	if len(moved) != 2 || !strings.Contains(moved[0]+moved[1], "copies as md126 is called md127 by the system now") {
		t.Fatalf("moved: %q", moved)
	}
	if b := p.Disks[1].Blank; b[0].Of != "md127" || b[1].Of != "md126" {
		t.Fatalf("the blank parts name %s and %s", b[0].Of, b[1].Of)
	}
	if p.Changes[0].Disk != "md127" || p.Changes[1].Disk != "md126" {
		t.Fatalf("changes: %+v", p.Changes)
	}
	// The plan it was made from is another value: Clone.
	q := followPlan()
	c := q.Clone()
	c.FollowIDs(map[string]string{"md126": "bbbb", "md127": "aaaa"})
	if names(q) != names(followPlan()) || q.Disks[1].Blank[0].Of != "md126" || q.Changes[0].Disk != "md126" {
		t.Fatalf("following a clone changed the plan itself: %s", names(q))
	}
}

func TestFollowIDsLeavesWhatDidNotMove(t *testing.T) {
	p := followPlan()
	moved, err := p.FollowIDs(map[string]string{"md126": "aaaa", "md127": "bbbb"})
	if err != nil || len(moved) != 0 || names(p) != names(followPlan()) {
		t.Fatalf("%v %q %s", err, moved, names(p))
	}
	// No ids known (an older manager, a set whose id could not be read).
	if moved, err := p.FollowIDs(nil); err != nil || moved != nil {
		t.Fatal(err, moved)
	}
	if moved, err := p.FollowIDs(map[string]string{"md126": ""}); err != nil || moved != nil || names(p) != names(followPlan()) {
		t.Fatal(err, moved)
	}
	var none *PlainPlan
	if moved, err := none.FollowIDs(map[string]string{"md0": "x"}); err != nil || moved != nil {
		t.Fatal(err, moved)
	}
}

// The migration's set moved to a number that was free, and a set that is
// not of this migration took its old number: that one gets the free name.
func TestFollowIDsOneSetOfTheMigration(t *testing.T) {
	p := followPlan()
	moved, err := p.FollowIDs(map[string]string{"md127": "aaaa"})
	if err != nil || len(moved) != 1 {
		t.Fatal(err, moved)
	}
	if got, want := names(p), "vda vdb md126=bbbb@/dev/md127 md127=aaaa@/dev/md126"; got != want {
		t.Fatalf("disks %q, want %q", got, want)
	}
	// A name the system does not use now at all.
	p = followPlan()
	if _, err := p.FollowIDs(map[string]string{"md5": "bbbb"}); err != nil {
		t.Fatal(err)
	}
	// (md5 stands before md126: numbers as numbers, the reader's order.)
	if got, want := names(p), "vda vdb md5=bbbb@/dev/md127 md126=aaaa@/dev/md126"; got != want {
		t.Fatalf("disks %q, want %q", got, want)
	}
}

// A set on USB is not among the disks of a machine, and can have changed its number
// with one that is: each is known by its own id, and has its place in the order.
func TestFollowIDsOverSetsOnUSB(t *testing.T) {
	p := followPlan()
	usb := p.Disks[3] // called md127 now, the set bbbb
	usb.Index = 3
	p.Disks, p.USBDisks = p.Disks[:3:3], []Disk{usb}
	if _, err := p.FollowIDs(map[string]string{"md127": "aaaa"}); err != nil {
		t.Fatal(err)
	}
	if got, want := names(p)+" | "+names(&PlainPlan{Disks: p.USBDisks}), "vda vdb md127=aaaa@/dev/md126 | md126=bbbb@/dev/md127"; got != want || p.USBDisks[0].Index != 2 {
		t.Fatalf("disks %q (at %d), want %q", got, p.USBDisks[0].Index, want)
	}
	// It was chosen, too.
	m, err := (&Machine{Plain: p}).AsPlain([]string{"vda", "md127", "md126"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(&PlainPlan{Disks: m.Disks}), "vda md126=bbbb@/dev/md127 md127=aaaa@/dev/md126"; got != want {
		t.Fatalf("a copy reads %q, want %q", got, want)
	}
	if _, err := (&Machine{Plain: p}).AsPlain([]string{"vda", "md5"}); err == nil || !strings.Contains(err.Error(), "(vda, vdb, md127, md126): missing md5") {
		t.Fatalf("a disk that is not there: %v", err)
	}
}

// The migration's own set is gone and another one has its name: nothing
// may be read under that name.
func TestFollowIDsRefusesAnotherSetUnderTheName(t *testing.T) {
	p := followPlan()
	_, err := p.FollowIDs(map[string]string{"md127": "cccc"})
	if err == nil || !strings.Contains(err.Error(), "copies as md127 (its id: cccc) is not on this machine now") || !strings.Contains(err.Error(), "another set (id bbbb)") {
		t.Fatalf("err %v", err)
	}
	// Gone, and the name is free too: left to AsPlain, which says what is missing.
	p = followPlan()
	if _, err := p.FollowIDs(map[string]string{"md9": "cccc"}); err != nil {
		t.Fatal(err)
	}
}

// A set with a short number beside the renumbered ones (md5, md126, md127):
// after the names are put right the disks stand in the reader's order,
// numbers as numbers, as in the pass before.
func TestFollowIDsKeepsTheReadersOrder(t *testing.T) {
	md := func(name, id string) Disk {
		return Disk{Name: name, Path: "/dev/" + name, Size: 1 << 30, Plain: &PlainDisk{Kind: "md", Dev: "/dev/" + name, ID: id}}
	}
	p := &PlainPlan{Disks: []Disk{{Name: "vda", Size: 8 << 30}, md("md5", "cccc"), md("md126", "aaaa"), md("md127", "bbbb")}}
	if _, err := p.FollowIDs(map[string]string{"md5": "cccc", "md126": "bbbb", "md127": "aaaa"}); err != nil {
		t.Fatal(err)
	}
	if got, want := names(p), "vda md5=cccc@/dev/md5 md126=bbbb@/dev/md127 md127=aaaa@/dev/md126"; got != want {
		t.Fatalf("disks %q, want %q", got, want)
	}
	for _, c := range [][2]string{{"md5", "md126"}, {"md9", "md10"}, {"md126", "md127"}, {"dm-2", "dm-10"}, {"md127", "sda"}} {
		if !setNameLess(c[0], c[1]) || setNameLess(c[1], c[0]) {
			t.Fatalf("%s is not before %s", c[0], c[1])
		}
	}
}
