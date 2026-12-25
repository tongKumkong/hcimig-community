package hci

import (
	"errors"
	"strings"
	"testing"

	"hcimig/internal/dest"
)

// A storage policy the datastore does not have, or no longer has under that
// name, ends the creation before a VM is asked for: another one may keep fewer
// copies. An HCI that does not answer is not taken for one without it.
func TestStoragePolicyThatIsNotThere(t *testing.T) {
	quick(t)
	s := newLostSite(t, "")
	s.f.isos, s.d.p["iso"], s.d.p["storage_policy"] = []string{"custom.iso"}, "custom.iso", "gold"
	_, _, err := s.d.plan(lostSpec("Debian GNU/Linux 12"), false)
	if err == nil || !strings.Contains(err.Error(), `datastore DS1 has no storage policy "gold" (it has: 2_replica, 3_replica)`) {
		t.Fatalf("%v", err)
	}
	s.f.lose = func(_, path string) string {
		if strings.HasSuffix(path, "/policy_list") {
			return "cut"
		}
		return ""
	}
	if _, _, err := s.d.plan(lostSpec("Debian GNU/Linux 12"), false); !errors.Is(err, dest.ErrNoAnswer) {
		t.Errorf("HCI did not answer: %v", err)
	}
	// Without a name in the destination the list is only a wish.
	s.d.p["storage_policy"] = ""
	if _, p, err := s.d.plan(lostSpec("Debian GNU/Linux 12"), false); err != nil || p.policy != "" {
		t.Errorf("no policy named, no list: %+v %v", p, err)
	}
}

// A disk above the size where HCI's dynamic allocation ends is thin: known
// from the start above 16 TB, by HCI's own no between 8 and 16. The others
// stay dynamic, and what the destination says for all of them wins.
func TestVeryLargeDisks(t *testing.T) {
	quick(t)
	for _, c := range []struct {
		name, set string
		ends      int
		want      string
		said      string
	}{
		{"HCI takes them", "", 0, "metadata metadata off", "disk 3 (20 TB): thin"},
		{"HCI's manual is right", "", 8 << 10, "metadata off off", "asked once more, with disk 2 (9 TB), disk 3 (20 TB) thin instead of dynamic"},
		{"the destination says it", "full", 8 << 10, "full full full", ""},
	} {
		s := newLostSite(t, "")
		s.f.dynamicEndsGB, s.d.p["preallocate"] = c.ends, c.set
		spec := lostSpec("Debian GNU/Linux 12")
		spec.DiskMB = []int64{40 << 10, 9 << 20, 20 << 20}
		st, _ := s.c.pickStorage("DS1")
		nw, _ := s.c.pickNetwork("DefaultEdge")
		vm, err := s.d.createVM(s.c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []string
		for _, slot := range diskSlots(3) {
			v, _ := s.f.vms[vm.ID][slot].(string)
			i := strings.Index(v, "preallocate=")
			got = append(got, strings.SplitN(v[i+len("preallocate="):], ",", 2)[0])
		}
		if strings.Join(got, " ") != c.want || len(s.f.vms) != 1 {
			t.Errorf("%s: %v, want %s", c.name, got, c.want)
		}
		if !strings.Contains(s.rec.String(), c.said) || c.said == "" && strings.Contains(s.rec.String(), " thin") {
			t.Errorf("%s: the record says\n%s", c.name, s.rec)
		}
	}
}
