package source

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

// The settler's steps: the disks with a record are cut together, each from
// where its last step ended, the first of an attempt from the pass's own cut;
// a disk without a record is fine while nothing is written to it.
func TestSettlerSteps(t *testing.T) {
	when := time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC)
	var asked [][]string
	n := 0
	fail := ""
	states := map[int]string{2: "w=5"}
	all := func(e []transfer.Extent) []transfer.Extent { return e }
	z := &settler{
		disks: []settleDisk{
			{name: "sda", as: "sda", cut: "a0", wants: all},
			{name: "md0", as: "md127", cut: "m0", wants: func([]transfer.Extent) []transfer.Extent { return nil }},
			{name: "sdc", as: "sdc", why: "its kernel does not say", opened: "w=5", wants: all},
		},
		step: func(names, since []string) []track.Stepped {
			n++
			asked = append(asked, append(append([]string(nil), names...), since...))
			var out []track.Stepped
			for _, name := range names {
				r := track.Stepped{Token: name + "-" + string(rune('0'+n)), At: when, Written: []transfer.Extent{{Offset: int64(n) << 20, Length: 4096}}, Begun: []transfer.Extent{{Offset: 1, Length: 1}}}
				if name == fail {
					r.Err = errors.New("the kernel lost 3 trace event(s) during it")
				}
				out = append(out, r)
			}
			return out
		},
		state: func(i int) string { return states[i] },
	}
	at, areas, err := z.Step(true)
	if err != nil || !at.Equal(when) || len(areas) != 3 || len(areas[0].Written) != 1 || len(areas[0].Begun) != 1 || areas[1].Written != nil || areas[2].Written != nil {
		t.Fatalf("%v %v %v", at, areas, err)
	}
	z.Step(false)
	z.Step(true)
	want := [][]string{{"sda", "md127", "a0", "m0"}, {"sda", "md127", "sda-1", "md127-1"}, {"sda", "md127", "a0", "m0"}}
	if !reflect.DeepEqual(asked, want) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
	if z.Still() {
		// sda has no state of its own here: only its record says something.
		t.Fatal("still, without any proof")
	}
	// Something is written to the disk without a record.
	states[2] = "w=6"
	var none *transfer.NoRecordError
	if _, _, err = z.Step(false); !errors.As(err, &none) || !strings.Contains(none.Why, "sdc") || !strings.Contains(none.Why, "does not say") {
		t.Fatalf("a write to the disk without a record: %v", err)
	}
	// ... which a pause of everything since the open rules out.
	z.allHeld = true
	if _, _, err = z.Step(false); err != nil || !z.Still() {
		t.Fatalf("paused since the open: %v, still %v", err, z.Still())
	}
	z.allHeld, states[2], fail = false, "w=5", "md127"
	if _, _, err = z.Step(false); err == nil || errors.As(err, &none) || !strings.Contains(err.Error(), "md0: the kernel lost") {
		t.Fatalf("a lost event: %v", err)
	}
}

func TestSettlerStill(t *testing.T) {
	state := []string{"a", "b"}
	z := &settler{disks: []settleDisk{{name: "sda", opened: "a"}, {name: "sdb", opened: "b"}}, state: func(i int) string { return state[i] }}
	if !z.Still() {
		t.Fatal("nothing was written")
	}
	state[1] = "c"
	if z.Still() {
		t.Fatal("sdb was written to")
	}
	state[1] = ""
	if z.Still() {
		t.Fatal("no proof is no proof")
	}
	z.disks[1].opened = ""
	if z.Still() {
		t.Fatal("no proof at the open is no proof")
	}
}

// A pause that comes late: wanted until it is made, wanted again once it is
// over (a new attempt), its guard's word passed on only while it lasts.
func TestSettlerLatePause(t *testing.T) {
	made, ended := 0, 0
	expired := error(nil)
	var fail error
	z := &settler{late: true, freeze: func() (func(), func() error, error) {
		if fail != nil {
			return nil, nil, fail
		}
		made++
		return func() { ended++ }, func() error { return expired }, nil
	}}
	if !z.WillPause() || z.stillHeld() != nil {
		t.Fatal("nothing is paused yet, and it is wanted")
	}
	fail = errors.New("freeze /: input/output error")
	if err := z.Pause(); err == nil || !z.WillPause() {
		t.Fatalf("a pause that failed: %v", err)
	}
	fail = nil
	if err := z.Pause(); err != nil || z.WillPause() || made != 1 {
		t.Fatalf("%v, made %d", err, made)
	}
	expired = &FreezeExpiredError{Minutes: 60}
	if z.stillHeld() == nil {
		t.Fatal("the guard let go, and nobody hears it")
	}
	z.Resume(true)
	z.Resume(false)
	if ended != 1 || z.stillHeld() != nil || !z.WillPause() {
		t.Fatalf("ended %d times, held %v", ended, z.stillHeld())
	}
	if (&settler{}).WillPause() {
		t.Fatal("no pause was asked for")
	}
}

func TestNotHeldByAPause(t *testing.T) {
	got := notHeld(`sysfs /sys sysfs rw,nosuid 0 0
/dev/mapper/rl-root / xfs rw,relatime 0 0
/dev/sda1 /boot/efi vfat rw,relatime 0 0
tank /tank zfs rw,xattr 0 0
tank/pg\040data /srv/pg\040data zfs rw,xattr 0 0
/dev/sr0 /mnt/cd iso9660 ro,relatime 0 0
/dev/loop3 /snap/core/1 squashfs ro 0 0
/dev/sdb1 /data ext4 rw 0 0
/dev/sdc1 /win ntfs3 rw 0 0
/dev/sdc1 /win2 ntfs3 rw 0 0
nas:/export /net nfs4 rw 0 0
tmpfs /run tmpfs rw 0 0`)
	want := []string{"/boot/efi (vfat)", "/tank (zfs)", "/srv/pg data (zfs)", "/win (ntfs3)"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestRoomForTheLastRounds(t *testing.T) {
	for _, c := range []struct{ mb, want int64 }{{100, 16}, {1024, 64}, {3000, 187}, {64000, 256}} {
		if got := roomFor(c.mb<<20) >> 20; got != c.want {
			t.Errorf("%d MiB available: %d MiB, want %d", c.mb, got, c.want)
		}
	}
	if n := memAvailable("MemTotal: 4000 kB\nMemFree: 100 kB\nMemAvailable: 2000 kB\nCached: 1000 kB"); n != 2000<<10 {
		t.Errorf("available: %d", n)
	}
	if n := memAvailable("MemTotal: 4000 kB\nMemFree: 100 kB\nCached: 1000 kB"); n != 600<<10 {
		t.Errorf("an old kernel: %d", n)
	}
}
