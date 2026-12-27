package hci

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// quick makes the waits of an unanswered call milliseconds.
func quick(t *testing.T) {
	ow, ap, os, tp, sp, ra := outageWait, askPauses, orderSettles, taskPoll, statusPoll, refusedAgain
	outageWait, askPauses, orderSettles, taskPoll, statusPoll, refusedAgain = 2*time.Second, []time.Duration{time.Millisecond}, 30*time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		outageWait, askPauses, orderSettles, taskPoll, statusPoll, refusedAgain = ow, ap, os, tp, sp, ra
	})
}

// lostSite is an HCI with a driver signed in to it, and one new VM that
// runs the boot image.
type lostSite struct {
	f   *fakeHCI
	c   *Client
	d   *driver
	vm  *dest.VM
	rec *bytes.Buffer
}

func newLostSite(t *testing.T, os string) *lostSite {
	t.Helper()
	f, u := newProbeFake(t)
	f.winAsHCI = true
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	s := &lostSite{f: f, c: c, rec: &bytes.Buffer{}}
	c.tr = trace.New(trace.Options{Stderr: s.rec})
	s.d = &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c, tl: c.tr}
	if os == "" {
		return s
	}
	if s.vm, err = s.make(os); err != nil {
		t.Fatal(err)
	}
	f.running = map[string]bool{s.vm.ID: true}
	f.calls, f.edits = nil, nil
	return s
}

func lostSpec(os string) *dest.VMSpec {
	return &dest.VMSpec{Name: "web01", CPUs: 1, MemoryMB: 2048, Firmware: "uefi", DiskBus: "virtio", OS: os, DiskMB: []int64{1024, 2048},
		NICs: []dest.NICSpec{{Model: dest.CopyNICModel, Connect: true}}}
}

func (s *lostSite) make(os string) (*dest.VM, error) {
	st, err := s.c.pickStorage("DS1")
	if err != nil {
		return nil, err
	}
	nw, err := s.c.pickNetwork("DefaultEdge")
	if err != nil {
		return nil, err
	}
	return s.d.createVM(s.c, &plan{st: st, net: nw, iso: "store-1:iso/hcimig-site-1.iso,media=cdrom"}, lostSpec(os))
}

// loseNth loses the answer of the n-th call from now on, in the way given.
func (s *lostSite) loseNth(n int, how string) {
	i := 0
	s.f.lose = func(string, string) string {
		i++
		if i == n {
			return how
		}
		return ""
	}
}

var ways = []string{"cut", "502", "done-cut", "done-502"}

// One answer of HCI lost, whichever it is and however it is lost, changes
// nothing about how a cutover's switch ends: the VM runs from its own
// VirtIO disks, with the source's address, the card the system has a driver
// for and an empty CD drive. It is never put on IDE and never left off.
func TestSwitchWithOneAnswerLost(t *testing.T) {
	quick(t)
	for _, os := range []string{"Microsoft Windows Server 2019 (64-bit)", "Debian GNU/Linux 12"} {
		o := dest.BootOptions{Start: true, OS: os, Virtio: true, CPUs: 1, NICModel: "e1000", MACs: []string{"00:50:56:aa:bb:01"}}
		clean := newLostSite(t, os)
		if err := clean.d.BootDisk(clean.vm, o); err != nil {
			t.Fatal(err)
		}
		calls := append([]string(nil), clean.f.calls...)
		if len(calls) < 10 {
			t.Fatalf("a switch of %d calls: %v", len(calls), calls)
		}
		for n := 1; n <= len(calls); n++ {
			for _, how := range ways {
				s := newLostSite(t, os)
				s.loseNth(n, how)
				at := fmt.Sprintf("%s, call %d (%s) %s", os, n, calls[n-1], how)
				if err := s.d.BootDisk(s.vm, o); err != nil {
					t.Errorf("%s: %v", at, err)
					continue
				}
				cfg := s.f.vms[s.vm.ID]
				net0, _ := cfg["net0"].(string)
				if s.f.realBus[s.vm.ID] != "yes" || s.vm.IDEKept || s.vm.DiskNote != "" {
					t.Errorf("%s: disks on VirtIO %q, IDE kept %v: %s", at, s.f.realBus[s.vm.ID], s.vm.IDEKept, s.vm.DiskNote)
				}
				if !s.f.running[s.vm.ID] || cfg["ide2"] != "none,media=cdrom" || cfg["boot"] != "cd" || cfg["ostype"] != ostype(os) || cfg["cores"] != "1" || !Config(cfg).UEFI() {
					t.Errorf("%s: running %v, cd %v, boot %v, type %v, cores %v", at, s.f.running[s.vm.ID], cfg["ide2"], cfg["boot"], cfg["ostype"], cfg["cores"])
				}
				if !strings.HasPrefix(net0, "e1000=00:50:56:AA:BB:01,") || s.vm.NICNote != "" || strings.Contains(s.rec.String(), "did not accept") {
					t.Errorf("%s: card %q, note %q", at, net0, s.vm.NICNote)
				}
			}
		}
	}
}

// HCI away for a while in the middle of the switch: the switch waits and
// goes on where it was.
func TestSwitchThroughAnOutage(t *testing.T) {
	quick(t)
	os := "Microsoft Windows Server 2019 (64-bit)"
	for _, from := range []int{3, 6, 9} {
		s := newLostSite(t, os)
		i := 0
		s.f.lose = func(string, string) string {
			if i++; i >= from && i < from+12 {
				return ways[i%2]
			}
			return ""
		}
		if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: os, Virtio: true, CPUs: 1}); err != nil {
			t.Fatalf("from call %d: %v", from, err)
		}
		if s.f.realBus[s.vm.ID] != "yes" || !s.f.running[s.vm.ID] || s.vm.IDEKept {
			t.Fatalf("from call %d: disks on VirtIO %q, running %v", from, s.f.realBus[s.vm.ID], s.f.running[s.vm.ID])
		}
		// Said by the call it met: an order, or a question how a task stands.
		if r := s.rec.String(); !(strings.Contains(r, "HCI does not answer") && strings.Contains(r, "HCI answers again after")) && !strings.Contains(r, "HCI says again how its task stands, after") {
			t.Fatalf("from call %d: the record does not say it: %s", from, r)
		}
	}
}

// HCI that stays away: the switch ends with an error that says so, and with
// nothing about IDE or a refusal in it.
func TestSwitchWhenHCIStaysAway(t *testing.T) {
	quick(t)
	outageWait = 40 * time.Millisecond
	os := "Microsoft Windows Server 2019 (64-bit)"
	s := newLostSite(t, os)
	gone := false
	s.f.lose = func(m, p string) string {
		if gone = gone || strings.HasSuffix(p, "/edit"); gone {
			return "502"
		}
		return ""
	}
	err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: os, Virtio: true, CPUs: 1})
	if err == nil || !errors.Is(err, dest.ErrNoAnswer) || !strings.Contains(err.Error(), "did not answer") || strings.Contains(err.Error(), "IDE") || s.vm.IDEKept || s.vm.DiskNote != "" {
		t.Fatalf("%v, VM %+v", err, s.vm)
	}
}

// What HCI refuses for a reason of the moment is asked once more before the
// disks are given up to IDE; what it refuses because of VirtIO is not.
func TestSwitchRefusedForAMoment(t *testing.T) {
	quick(t)
	os := "Microsoft Windows Server 2019 (64-bit)"
	s := newLostSite(t, os)
	n := 0
	s.f.failEdit = func(url.Values) string {
		if n++; n == 1 {
			return "The VM is locked by another task"
		}
		return ""
	}
	if err := s.d.BootDisk(s.vm, dest.BootOptions{OS: os, Virtio: true, CPUs: 1}); err != nil || s.vm.IDEKept || s.f.realBus[s.vm.ID] != "yes" {
		t.Fatalf("%v, %+v, disks on VirtIO %q", err, s.vm, s.f.realBus[s.vm.ID])
	}

	// HCI's no to VirtIO: at once on IDE, as before.
	s = newLostSite(t, os)
	s.f.realBus = map[string]string{s.vm.ID: "no"}
	if err := s.d.BootDisk(s.vm, dest.BootOptions{OS: os, Virtio: true, CPUs: 1}); err != nil || !s.vm.IDEKept {
		t.Fatalf("%v, %+v", err, s.vm)
	}
	puts := 0
	for _, c := range s.f.calls {
		if strings.HasSuffix(c, "/edit") {
			puts++
		}
	}
	if puts != 2 {
		t.Fatalf("%d edits asked of HCI, want the refused one and the one on IDE: %v", puts, s.f.calls)
	}
}

// One answer lost while a VM is created: there is one VM, never two, and
// the caller knows it. Only an order that HCI does not show as carried out
// ends in an error, which says that HCI did not answer.
func TestCreateWithOneAnswerLost(t *testing.T) {
	quick(t)
	os := "Debian GNU/Linux 12"
	clean := newLostSite(t, "")
	if _, err := clean.make(os); err != nil {
		t.Fatal(err)
	}
	calls := append([]string(nil), clean.f.calls...)
	first := 0
	for i, c := range calls { // after the sign-in
		if strings.HasSuffix(c, "/access/ticket") {
			first = i + 1
		}
	}
	for n := first + 1; n <= len(calls); n++ {
		for _, how := range ways {
			s := newLostSite(t, "")
			s.c = s.c.patiently()
			s.loseNth(n-first, how)
			at := fmt.Sprintf("call %d (%s) %s", n, calls[n-1], how)
			vm, err := s.make(os)
			if strings.HasSuffix(calls[n-1], "/qemu/create") && !strings.HasPrefix(how, "done-") {
				if !errors.Is(err, dest.ErrNoAnswer) || len(s.f.vms) != 0 || vm == nil || vm.ID != "" || len(vm.MACs) != 1 {
					t.Errorf("%s: %+v %v, %d VMs", at, vm, err, len(s.f.vms))
				}
				continue
			}
			if err != nil || len(s.f.vms) != 1 || vm == nil || s.f.vms[vm.ID] == nil {
				t.Errorf("%s: %+v %v, %d VMs", at, vm, err, len(s.f.vms))
				continue
			}
			cfg, _ := s.c.config(vm.ID)
			if !reflect.DeepEqual(cardMACs(cfg), vm.MACs) {
				t.Errorf("%s: addresses %v, on HCI %v", at, vm.MACs, cardMACs(cfg))
			}
		}
	}
}

// Another VM of the same name is never taken for the one that was asked
// for: the network addresses decide.
func TestCreateLostBesideAnotherOfTheName(t *testing.T) {
	quick(t)
	s := newLostSite(t, "Debian GNU/Linux 12")
	other := s.vm.ID
	s.f.lose = func(m, p string) string {
		if strings.HasSuffix(p, "/qemu/create") {
			return "cut"
		}
		return ""
	}
	if vm, err := s.make("Debian GNU/Linux 12"); !errors.Is(err, dest.ErrNoAnswer) || vm.ID != "" || len(s.f.vms) != 1 {
		t.Fatalf("%+v %v (the other one: %s)", vm, err, other)
	}
}

// A VM without a network card has only its name to be found by. HCI has none of
// that name: it was not made and can be asked for again. It has one: a person
// looks at it.
func TestCreateLostWithoutACard(t *testing.T) {
	quick(t)
	s := newLostSite(t, "Debian GNU/Linux 12")
	if vm, _, err := s.d.FindAsked(&dest.VM{Name: "web02"}, 1); vm != nil || err != nil {
		t.Errorf("none of that name: %+v %v", vm, err)
	}
	if vm, _, err := s.d.FindAsked(&dest.VM{Name: "web01"}, 1); vm != nil || err == nil || !strings.Contains(err.Error(), "(id "+s.vm.ID+")") {
		t.Errorf("one of that name: %+v %v", vm, err)
	}
}

// The creation's answer is lost, and HCI refuses to say what became of it
// (the account lost its rights meanwhile): the VM may be there, the caller is told
// that this is open, and no second one is asked for, also not with fewer cores or a
// thin disk, as after a refusal.
func TestCreateLostAndHCIRefusesToSay(t *testing.T) {
	quick(t)
	for _, large := range []bool{false, true} {
		s := newLostSite(t, "")
		s.f.hosts = hostList()
		orders := 0
		s.f.lose = func(m, p string) string {
			if create := strings.HasSuffix(p, "/qemu/create"); create {
				if orders++; orders == 1 {
					return "done-cut"
				}
			}
			if orders > 0 {
				return "denied"
			}
			return ""
		}
		spec := lostSpec("Debian GNU/Linux 12")
		if spec.TPM = large; large {
			spec.MemoryMB, spec.DiskMB = 8192, []int64{9 << 20}
		}
		st, _ := s.c.pickStorage("DS1")
		nw, _ := s.c.pickNetwork("DefaultEdge")
		vm, err := s.d.createVM(s.c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if !errors.Is(err, dest.ErrNoAnswer) || !strings.Contains(err.Error(), "Permission denied") || strings.Contains(err.Error(), "TPM") || vm == nil || len(vm.MACs) != 1 || len(s.f.vms) != 1 || orders != 1 {
			t.Errorf("large: %v: %+v %v, %d VMs, asked for %d times", large, vm, err, len(s.f.vms), orders)
		}
	}
}

// What answers in another form than HCI's does so again each time: that is a
// failure with its reason, and no silence that ends by itself.
func TestOtherFormOfAnswerIsNoSilence(t *testing.T) {
	quick(t)
	s := newLostSite(t, "")
	s.f.lose = func(m, p string) string {
		if strings.HasSuffix(p, "/gen_mac_addr") {
			return "page"
		}
		return ""
	}
	if vm, err := s.make("Debian GNU/Linux 12"); err == nil || errors.Is(err, dest.ErrNoAnswer) || !strings.Contains(err.Error(), "something unexpected") {
		t.Fatalf("%+v %v", vm, err)
	}
}

// Power, cards, the tools image and a delete with one answer lost: each is
// done once and said to be done.
func TestOrdersWithOneAnswerLost(t *testing.T) {
	quick(t)
	os := "Debian GNU/Linux 12"
	for _, c := range []struct {
		name string
		do   func(*lostSite) error
		ok   func(*lostSite) bool
	}{
		{"cards off", func(s *lostSite) error { _, err := s.d.SetCards(s.vm, false, nil); return err },
			func(s *lostSite) bool {
				n, _ := s.f.vms[s.vm.ID]["net0"].(string)
				return strings.Contains(n, "connect=off")
			}},
		{"stop", func(s *lostSite) error { return s.d.Stop(s.vm) }, func(s *lostSite) bool { return !s.f.running[s.vm.ID] }},
		{"start", func(s *lostSite) error { s.f.running = nil; return s.d.Start(s.vm) }, func(s *lostSite) bool { return s.f.running[s.vm.ID] }},
		{"tools", func(s *lostSite) error { return s.d.LoadTools(s.vm) }, func(s *lostSite) bool { return len(s.f.toolsLoads) > 0 }},
		{"remove", func(s *lostSite) error { return s.d.Remove(s.vm) }, func(s *lostSite) bool { return s.f.vms[s.vm.ID] == nil }},
		{"clone", func(s *lostSite) error { _, err := s.d.CloneForTest(s.vm, "web01-test"); return err }, func(s *lostSite) bool { return len(s.f.vms) == 2 && len(s.f.clones) == 1 }},
	} {
		clean := newLostSite(t, os)
		if err := c.do(clean); err != nil || !c.ok(clean) {
			t.Fatalf("%s: %v", c.name, err)
		}
		calls := append([]string(nil), clean.f.calls...)
		for n := 1; n <= len(calls); n++ {
			for _, how := range ways {
				s := newLostSite(t, os)
				s.loseNth(n, how)
				if err := c.do(s); err != nil || !c.ok(s) {
					t.Errorf("%s, call %d (%s) %s: %v, done %v", c.name, n, calls[n-1], how, err, c.ok(s))
				}
			}
		}
	}
}

// A sign-in that HCI refuses while a call is asked again ends the asking:
// a wrong password is not tried until the account is locked.
func TestRefusedSignInEndsTheAsking(t *testing.T) {
	quick(t)
	f, u := newProbeFake(t)
	d, err := New(map[string]string{"url": u, "_user": "admin", "_pass": probePass, "storage": "DS1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.(*driver).FreeSpace(); err != nil {
		t.Fatal(err)
	}
	f.expire, f.pass = true, "changed-meanwhile"
	c, err := d.(*driver).patient()
	if err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	_, err = c.pickStorage("DS1")
	var no *SignInRefused
	if !errors.As(err, &no) {
		t.Fatalf("%v", err)
	}
	tries := 0
	for _, c := range f.calls {
		if strings.HasSuffix(c, "/access/ticket") {
			tries++
		}
	}
	if tries != 1 {
		t.Fatalf("%d sign-ins with a refused password", tries)
	}
}

// HCI moves the VM to another node when the cutover powers it off: the order comes to nothing,
// at once or later, and is given again when the VM has arrived. A refusal that stays is told in
// HCI's words, and an order to start that is refused is not given again.
func TestAPowerOffDuringAMoveIsGivenAgain(t *testing.T) {
	quick(t)
	was := stopAgain
	stopAgain = 40 * time.Millisecond
	defer func() { stopAgain = was }()
	for name, c := range map[string]struct {
		set   func(*fakeHCI, string)
		do    string
		n     int
		wrong string
	}{
		"it is on its way":      {func(f *fakeHCI, id string) { f.busy = map[string]int{id: 5} }, "stop", 2, ""},
		"the order is lost":     {func(f *fakeHCI, id string) { f.deaf = 2 }, "stop", 3, ""},
		"refused for good":      {func(f *fakeHCI, id string) { f.failStop = "the VM is locked" }, "stop", orderTries, "the VM is locked"},
		"never through with it": {func(f *fakeHCI, id string) { f.deaf = 1 << 20 }, "stop", 0, `VM is "running" after 300ms, expected "stopped"`},
		"a start":               {func(f *fakeHCI, id string) { f.running, f.failStart = nil, "not enough memory" }, "start", 1, "not enough memory"},
	} {
		s := newLostSite(t, "Debian GNU/Linux 12")
		c.set(s.f, s.vm.ID)
		want, not, most := "stopped", "running", 5*time.Second
		if c.do == "start" {
			want, not = not, want
		}
		if c.n == 0 {
			most = 300 * time.Millisecond
		}
		err := s.c.turn(s.vm.ID, c.do, want, not, most)
		if c.wrong == "" && err != nil || c.wrong != "" && (err == nil || !strings.Contains(err.Error(), c.wrong)) {
			t.Errorf("%s: %v", name, err)
		}
		if n := s.count("/status/" + c.do); c.n > 0 && n != c.n || n == 0 {
			t.Errorf("%s: %d orders, want %d", name, n, c.n)
		}
		if on := s.f.running[s.vm.ID]; c.wrong == "" && on {
			t.Errorf("%s: it runs", name)
		}
	}
}
