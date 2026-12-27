package scpdest

import (
	"strings"
	"testing"

	"hcimig/internal/dest"
)

const srcUUID = "7aa01942-eefe-09d5-5fb8-4b7e5c2d92c5"

// SCP gives a new VM the hardware id of its source when it makes it, never later. An SCP
// that refuses it makes the VM without, and that is said: no migration fails for it.
func TestANewVMGetsTheHardwareIDThroughSCP(t *testing.T) {
	quickLost(t)
	const os = "Debian GNU/Linux 12"
	for name, c := range map[string]struct {
		refuse, old, drop bool
		asked             int
		made, after, note string
	}{
		"taken":                          {asked: 1, made: srcUUID, after: srcUUID},
		"refused":                        {refuse: true, asked: 2, note: "SCP did not take the new VM with the hardware id of its source"},
		"another setting is refused":     {old: true, asked: 3, made: srcUUID, after: srcUUID},
		"both are refused":               {refuse: true, old: true, asked: 4, note: "The UUID is not allowed"},
		"lost at the switch to its disk": {drop: true, asked: 1, made: srcUUID, note: "took the hardware id of its source from the new VM again"},
	} {
		t.Run(name, func(t *testing.T) {
			d, f := newDriver(t, nil)
			f.RefuseUUID, f.OldDisks, f.DropUUID = c.refuse, c.old, c.drop
			spec := lostSpec(os)
			spec.UUID = srcUUID
			vm, err := d.Create(spec)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(f.Calls("POST /janus/20180725/servers/config")); n != c.asked || vm.GivenUUID != c.made {
				t.Errorf("%d VMs asked for, want %d; it has %q, want %q (%s)", n, c.asked, vm.GivenUUID, c.made, vm.UUIDNote)
			}
			if found, _, err := d.FindAsked(vm, 2); err != nil || found == nil || found.GivenUUID != c.made {
				t.Errorf("found again: %+v %v", found, err)
			}
			if err := d.BootDisk(vm, dest.BootOptions{OS: os, Virtio: true}); err != nil {
				t.Fatal(err)
			}
			if vm.GivenUUID != c.after || (vm.UUIDNote != "") != (c.note != "") || !strings.Contains(vm.UUIDNote, c.note) {
				t.Errorf("after the switch: %q, want %q; note %q", vm.GivenUUID, c.after, vm.UUIDNote)
			}
		})
	}
	// Not asked for: SCP chooses, and nothing is said.
	d, _ := newDriver(t, nil)
	if vm, err := d.Create(lostSpec(os)); err != nil || vm.GivenUUID != "" || vm.UUIDNote != "" {
		t.Errorf("not asked for: %+v %v", vm, err)
	}
	// A no that left a VM behind: the person deletes it and tries again, without the id.
	d, f := newDriver(t, nil)
	f.RefuseUUID, f.KeepRefused = true, true
	spec := lostSpec(os)
	spec.UUID = srcUUID
	left, err := d.Create(spec)
	if err == nil || left == nil {
		t.Fatalf("a refused VM that SCP kept: %+v %v", left, err)
	}
	if _, err := d.RemoveHalfMade(left.ID, spec.Name); err != nil {
		t.Fatal(err)
	}
	if vm, err := d.Create(spec); err != nil || vm.GivenUUID != "" || !strings.Contains(vm.UUIDNote, "The UUID is not allowed") {
		t.Errorf("tried again: %+v %v", vm, err)
	}
	if d.GivesHardwareID() {
		t.Error("a VM that is there cannot get it through SCP")
	}
}
