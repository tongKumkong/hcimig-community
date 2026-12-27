package hci

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/dest"
)

// copySite is an HCI whose destination names a network for the copies ("copy-net", a
// virtual switch), and a new VM of a machine with two network cards.
func copySite(t *testing.T, cards ...dest.NICSpec) *lostSite {
	t.Helper()
	quick(t)
	s := newLostSite(t, "")
	s.f.isos, s.d.p["iso"] = []string{"custom.iso"}, "custom.iso"
	s.d.p["copy_network"] = "copy-net"
	spec := lostSpec("Debian GNU/Linux 12")
	if spec.NICs = cards; len(cards) == 0 {
		spec.NICs = []dest.NICSpec{{Model: dest.CopyNICModel, Connect: true}, {Model: dest.CopyNICModel, Connect: true}}
	}
	vm, err := s.d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	s.vm, s.f.running, s.f.edits = vm, map[string]bool{vm.ID: true}, nil
	return s
}

// nets: the VM's cards as HCI has them, "" for none.
func (s *lostSite) nets(id string) (out []string) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	for _, k := range netSlots(Config(s.f.vms[id])) {
		out = append(out, k+" "+s.f.vms[id][k].(string))
	}
	return out
}

const onCopyNet, onOwnNet = "peer_device_id=sw-temp,", "peer_vlan_group_id=pg-1,"

func card(l []string, i int, want ...string) bool {
	if i >= len(l) {
		return false
	}
	for _, w := range want {
		if !strings.Contains(strings.ToLower(l[i]), strings.ToLower(w)) {
			return false
		}
	}
	return true
}

// A new VM has its own cards on their own networks and one more, the last, on the network
// for the copies.
func TestANewVMHasACardForTheCopy(t *testing.T) {
	s := copySite(t)
	l := s.nets(s.vm.ID)
	if len(l) != 3 || !card(l, 0, "net0", onOwnNet) || !card(l, 1, "net1", onOwnNet) || !card(l, 2, "net2 virtio=", onCopyNet, "connect=on", s.vm.CopyMAC) {
		t.Fatalf("cards %q, copy card %s", l, s.vm.CopyMAC)
	}
	if len(s.vm.MACs) != 2 || s.vm.CopyMAC == "" || strings.Contains(strings.Join(s.vm.MACs, " "), s.vm.CopyMAC) || s.vm.CopyMAC != strings.ToLower(s.vm.CopyMAC) {
		t.Errorf("its own cards %v, the copy card %s", s.vm.MACs, s.vm.CopyMAC)
	}
	// No setting: no such card.
	delete(s.d.p, "copy_network")
	vm, err := s.d.Create(lostSpec("Debian GNU/Linux 12"))
	if err != nil || vm.CopyMAC != "" || len(s.nets(vm.ID)) != 1 {
		t.Errorf("without the setting: %+v %v, cards %q", vm, err, s.nets(vm.ID))
	}
}

// A VM whose own card is on that network already needs no other one, when it is made and
// when it is started from the image again; a card that is not connected, as on the source,
// leads nowhere.
func TestACardOfItsOwnOnTheNetworkForTheCopy(t *testing.T) {
	for _, c := range []struct {
		connect bool
		want    int
	}{{true, 2}, {false, 3}} {
		s := copySite(t)
		s.d.p["networks"] = "\ncopy-net" // the second card's
		spec := lostSpec("Debian GNU/Linux 12")
		spec.NICs = []dest.NICSpec{{Connect: true}, {Connect: c.connect}}
		vm, err := s.d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		look := func(when string) {
			if l := s.nets(vm.ID); len(l) != c.want || (vm.CopyMAC != "") != (c.want == 3) || !card(l, 1, onCopyNet, map[bool]string{true: "connect=on", false: "connect=off"}[c.connect]) {
				t.Errorf("connected %v, %s: %q, copy card %q", c.connect, when, l, vm.CopyMAC)
			}
		}
		look("made")
		if err := s.d.BootDisk(vm, dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1}); err != nil || len(s.nets(vm.ID)) != 2 {
			t.Fatalf("%v %q", err, s.nets(vm.ID))
		}
		if err := s.d.Reimage(vm); err != nil {
			t.Fatal(err)
		}
		look("from the image again")
	}
}

// Where that network has no DHCP, the image that its new VMs start from names the addresses.
func TestTheImageNamesTheAddresses(t *testing.T) {
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "plain.iso", With: func(more map[string]string) *dest.Image { return &dest.Image{Name: "for " + more["net_range"]} }}, nil
	})
	t.Cleanup(func() { dest.SetSiteImage(nil) })
	const rng = "198.51.100.200-198.51.100.220/24"
	for give, want := range map[string]string{"": "plain.iso", rng: "for " + rng} {
		d := &driver{p: map[string]string{"copy_network": "copy-net", "copy_range": give}}
		if img, auto, err := d.siteImage(); err != nil || !auto || img.Name != want {
			t.Errorf("%q: %+v %v, want %s", give, img, err, want)
		}
	}
}

func TestANetworkForTheCopyThatIsNotThere(t *testing.T) {
	s := copySite(t)
	s.d.p["copy_network"] = "Cellar"
	if err := s.d.Check(lostSpec("Debian GNU/Linux 12")); err == nil || !strings.Contains(err.Error(), `network while copying: network "Cellar" not found`) {
		t.Errorf("the check before a VM is made: %v", err)
	}
	s.d.p["copy_network"], s.d.p["copy_range"] = "copy-net", "198.51.100.200"
	if err := s.d.Check(lostSpec("Debian GNU/Linux 12")); err == nil || !strings.Contains(err.Error(), "such as") {
		t.Errorf("a range that is none: %v", err)
	}
}

// The switch to the system's own disk takes the card out while the VM is off: the system
// never sees it. Its own cards get what they get without one.
func TestTheCopyCardIsTakenOutAtTheSwitch(t *testing.T) {
	for _, off := range []bool{false, true} {
		s := copySite(t)
		copyMAC := s.vm.CopyMAC
		started, named := 0, ""
		s.f.failEdit = func(v url.Values) string {
			started = s.f.starts
			for k := range v {
				if v.Get("net2") == "" && strings.HasSuffix(k, "net2") {
					named = k
				}
			}
			return ""
		}
		if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1, NICModel: "e1000", Disconnect: off,
			MACs: []string{"00:50:56:aa:bb:01", "00:50:56:aa:bb:02"}}); err != nil {
			t.Fatal(err)
		}
		on := map[bool]string{false: "connect=on", true: "connect=off"}[off]
		l := s.nets(s.vm.ID)
		if len(l) != 2 || !card(l, 0, "net0 e1000=00:50:56:aa:bb:01,", onOwnNet, on) || !card(l, 1, "net1 e1000=00:50:56:aa:bb:02,", onOwnNet, on) {
			t.Errorf("disconnected %v: %q", off, l)
		}
		if s.vm.CopyMAC != "" || s.vm.CopyNote != "" || started != 0 || !s.on() {
			t.Errorf("disconnected %v: copy card %q (it was %s), note %q; started before the last edit: %d", off, s.vm.CopyMAC, copyMAC, s.vm.CopyNote, started)
		}
		if n := s.vm.NICNote; n != "" || named != "" {
			t.Errorf("%s; the edit without the card has %q", n, named)
		}
	}
}

// Of a Windows without its tools HCI shows "Support VirtIO: no" although its disks are on
// VirtIO, and an edit that sends this back puts them on IDE: the one for the card names it.
func TestTheCopyCardOfAWindowsAtTheSwitch(t *testing.T) {
	s := copySite(t)
	s.f.winAsHCI = true
	if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: "Windows Server 2019", Virtio: true, CPUs: 1}); err != nil || len(s.nets(s.vm.ID)) != 2 || s.f.realBus[s.vm.ID] != "yes" || s.vm.IDEKept {
		t.Errorf("%v, disks on VirtIO %q, %+v, %q", err, s.f.realBus[s.vm.ID], s.vm, s.nets(s.vm.ID))
	}
}

// An HCI that keeps the card: it is disconnected and the person is told. The cutover goes on.
func TestACopyCardThatHCIKeeps(t *testing.T) {
	gone := func(form url.Values) bool { return form.Get("net0") != "" && form.Get("net2") == "" }
	for name, set := range map[string]func(*fakeHCI){
		"left in": func(f *fakeHCI) { f.cardsStay = true },
		"refused": func(f *fakeHCI) {
			f.failEdit = func(v url.Values) string { return map[bool]string{true: "net2 is required"}[gone(v)] }
		},
		"not even off": func(f *fakeHCI) { f.cardsStay, f.keepNet = true, true },
	} {
		s := copySite(t)
		set(s.f)
		if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		l, still := s.nets(s.vm.ID), name == "not even off"
		if len(l) != 3 || !card(l, 0, "connect=on") || !card(l, 1, "connect=on") || !card(l, 2, map[bool]string{false: "connect=off", true: "connect=on"}[still]) || !s.on() {
			t.Errorf("%s: %q, running %v", name, l, s.on())
		}
		if s.vm.CopyMAC == "" || !strings.Contains(s.vm.CopyNote, strings.ToUpper(s.vm.CopyMAC)) || !strings.Contains(s.vm.CopyNote, map[bool]string{false: ", disconnected: remove it on HCI while", true: ": disconnect it on HCI, and remove it while"}[still]) {
			t.Errorf("%s: copy card %q, note %q", name, s.vm.CopyMAC, s.vm.CopyNote)
		}
		if still {
			continue
		}
		// Cards that are connected again later: this one is not among them.
		if _, err := s.d.SetCards(s.vm, false, nil); err != nil {
			t.Fatal(err)
		}
		if got, err := s.d.SetCards(s.vm, true, nil); err != nil || !reflect.DeepEqual(got, []string{"net0", "net1"}) || !card(s.nets(s.vm.ID), 2, "connect=off") {
			t.Errorf("%s, connected again: %v %v, %q", name, got, err, s.nets(s.vm.ID))
		}
		// Back to the boot image: the same card is used again. The system's own ones are
		// connected again, also where a person had connected this one.
		if _, err := s.d.SetCards(s.vm, false, nil); err != nil {
			t.Fatal(err)
		}
		cfg := s.f.vms[s.vm.ID]
		cfg["net2"] = cardConnect(cfg["net2"].(string), true)
		if err := s.d.Reimage(s.vm); err != nil || len(s.nets(s.vm.ID)) != 3 || !card(s.nets(s.vm.ID), 2, "connect=on", s.vm.CopyMAC) || s.vm.CopyNote != "" {
			t.Errorf("%s, from the image again: %v, %q, note %q", name, err, s.nets(s.vm.ID), s.vm.CopyNote)
		}
		if l := s.nets(s.vm.ID); !card(l, 0, "connect=on") || !card(l, 1, "connect=on") {
			t.Errorf("%s, from the image again: its own cards: %q", name, l)
		}
	}
}

// A person removed the card that HCI had kept: nothing is said of it any more.
func TestACopyCardThatAPersonRemoved(t *testing.T) {
	for _, image := range []bool{false, true} {
		s := copySite(t)
		opt := dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1}
		s.f.cardsStay = true
		if err := s.d.BootDisk(s.vm, opt); err != nil || s.vm.CopyNote == "" {
			t.Fatalf("%v, note %q", err, s.vm.CopyNote)
		}
		s.f.cardsStay = false
		delete(s.f.vms[s.vm.ID], "net2")
		again := func() error { return s.d.BootDisk(s.vm, opt) }
		if image {
			again = func() error { return s.d.Reimage(s.vm) }
		}
		if err := again(); err != nil || s.vm.CopyNote != "" || (s.vm.CopyMAC != "") != image || len(s.nets(s.vm.ID)) != map[bool]int{false: 2, true: 3}[image] {
			t.Errorf("from the image %v: %v, copy card %q, note %q, %q", image, err, s.vm.CopyMAC, s.vm.CopyNote, s.nets(s.vm.ID))
		}
	}
}

// HCI does not say what the VM has: the card is not forgotten, and not called gone.
func TestACopyCardWhileHCIDoesNotAnswer(t *testing.T) {
	s := copySite(t)
	mac := s.vm.CopyMAC
	c, err := s.d.client()
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.d.copyNet(c)
	if err != nil {
		t.Fatal(err)
	}
	s.f.lose = func(string, string) string { return "502" }
	s.d.copyCardIn(c, s.vm, n, "yes", "provision.reimage")
	if s.vm.CopyMAC != mac {
		t.Errorf("given back: the card %s is forgotten", mac)
	}
	s.d.copyCardOut(c, s.vm, "yes", "boot.switch-to-disk")
	if s.vm.CopyMAC != mac || !strings.Contains(s.vm.CopyNote, "disconnect it on HCI, and remove it") {
		t.Errorf("taken out: copy card %q, note %q", s.vm.CopyMAC, s.vm.CopyNote)
	}
}

// Restarted from the boot image after a cutover, the VM has a card for the copy again; so
// has one that was made before the destination named that network.
func TestReimageGivesTheCopyCardBack(t *testing.T) {
	s := copySite(t)
	opt := dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1}
	if err := s.d.BootDisk(s.vm, opt); err != nil {
		t.Fatal(err)
	}
	own := s.nets(s.vm.ID)
	for i := 0; i < 2; i++ { // the second time it is there already
		if err := s.d.Reimage(s.vm); err != nil {
			t.Fatal(err)
		}
		l := s.nets(s.vm.ID)
		if len(l) != 3 || !reflect.DeepEqual(l[:2], own) || !card(l, 2, "net2 virtio=", s.vm.CopyMAC, onCopyNet, "connect=on") || s.vm.CopyMAC == "" || len(s.vm.MACs) != 2 || !s.on() {
			t.Fatalf("%d: %q, copy card %q", i, l, s.vm.CopyMAC)
		}
	}
	// The destination names another network now: the card moves there.
	s.d.p["copy_network"] = "lab__aaaaaaaaaa"
	mac := s.vm.CopyMAC
	if err := s.d.Reimage(s.vm); err != nil || !card(s.nets(s.vm.ID), 2, "peer_device_id=sw-lab-a,", mac) || len(s.nets(s.vm.ID)) != 3 {
		t.Errorf("another network: %v, %q", err, s.nets(s.vm.ID))
	}
	// One that is not there: said before anything is done to the VM.
	s.d.p["copy_network"] = "Cellar"
	if err := s.d.Reimage(s.vm); err == nil || !strings.Contains(err.Error(), "Cellar") || !s.on() {
		t.Errorf("a network that HCI does not have: %v, running %v", err, s.on())
	}
	// None any more: the card stays until the switch.
	delete(s.d.p, "copy_network")
	if err := s.d.Reimage(s.vm); err != nil || len(s.nets(s.vm.ID)) != 3 || s.vm.CopyMAC != mac {
		t.Errorf("no such network any more: %v, %q", err, s.nets(s.vm.ID))
	}
	if err := s.d.BootDisk(s.vm, opt); err != nil || len(s.nets(s.vm.ID)) != 2 {
		t.Errorf("switched: %v, %q", err, s.nets(s.vm.ID))
	}
}

// A person took all cards out of the VM, and the destination names no network for the copies
// any more: the VM gets none, and starts from the image as it is.
func TestReimageOfAVMWithoutAnyCard(t *testing.T) {
	s := copySite(t)
	for _, k := range []string{"net0", "net1", "net2"} {
		delete(s.f.vms[s.vm.ID], k)
	}
	delete(s.d.p, "copy_network")
	if err := s.d.Reimage(s.vm); err != nil || !s.on() || s.vm.CopyMAC != "" || len(s.nets(s.vm.ID)) != 0 {
		t.Errorf("%v, running %v, copy card %q, %q", err, s.on(), s.vm.CopyMAC, s.nets(s.vm.ID))
	}
}

// An HCI that adds no card to a VM: the VM runs the image with the cards it has, and the
// record says what to do.
func TestReimageWhenHCIAddsNoCard(t *testing.T) {
	for name, set := range map[string]func(*fakeHCI){
		"ignored": func(f *fakeHCI) { f.keepNet = true },
		"refused": func(f *fakeHCI) {
			f.failEdit = func(v url.Values) string { return map[bool]string{true: "too many cards"}[v.Get("net1") != ""] }
		},
	} {
		s := copySite(t, dest.NICSpec{Connect: true})
		if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1}); err != nil || len(s.nets(s.vm.ID)) != 1 {
			t.Fatalf("%v %q", err, s.nets(s.vm.ID))
		}
		set(s.f)
		if err := s.d.Reimage(s.vm); err != nil || !s.on() {
			t.Errorf("%s: %v, running %v", name, err, s.on())
		}
		if l := s.nets(s.vm.ID); len(l) != 1 || s.vm.CopyMAC != "" || !strings.Contains(s.rec.String(), "copies in its own network") {
			t.Errorf("%s: %q, copy card %q\n%s", name, l, s.vm.CopyMAC, s.rec)
		}
	}
}

// A test start: the copy of the VM has the card too, by an address of its own, and starts
// its system without it.
func TestATestCopyHasACopyCard(t *testing.T) {
	s := copySite(t)
	clone, err := s.d.CloneForTest(s.vm, "web01-test")
	if err != nil {
		t.Fatal(err)
	}
	l := s.nets(clone.ID)
	if len(l) != 3 || len(clone.MACs) != 2 || clone.CopyMAC == "" || clone.CopyMAC == s.vm.CopyMAC || !card(l, 2, clone.CopyMAC, onCopyNet) || !card(l, 0, clone.MACs[0]) || !card(l, 1, clone.MACs[1]) {
		t.Fatalf("%q, own %v, copy card %q", l, clone.MACs, clone.CopyMAC)
	}
	if err := s.d.Reimage(clone); err != nil || len(s.nets(clone.ID)) != 3 {
		t.Fatalf("%v %q", err, s.nets(clone.ID))
	}
	if err := s.d.BootDisk(clone, dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, Disconnect: true}); err != nil || len(s.nets(clone.ID)) != 2 || clone.CopyMAC != "" {
		t.Fatalf("%v %q", err, s.nets(clone.ID))
	}
	if len(s.nets(s.vm.ID)) != 3 || s.vm.CopyMAC == "" {
		t.Errorf("the new VM itself: %q", s.nets(s.vm.ID))
	}
}

// A look at the disks of a VM that does not start: it has the card for that time.
func TestALookHasACopyCard(t *testing.T) {
	s := copySite(t)
	if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1}); err != nil {
		t.Fatal(err)
	}
	was, err := s.d.LookReady(s.vm, dest.LookWas{})
	if err != nil {
		t.Fatal(err)
	}
	before := s.nets(s.vm.ID)
	if err := s.d.LookStart(s.vm, was); err != nil || !card(s.nets(s.vm.ID), 2, onCopyNet, "connect=on") || s.vm.CopyMAC == "" {
		t.Fatalf("%v %q", err, s.nets(s.vm.ID))
	}
	if own, err := s.d.LookEnd(s.vm, was, dest.LookBack{Image: true, Start: true}); own || err != nil || !reflect.DeepEqual(s.nets(s.vm.ID), before) || s.vm.CopyMAC != "" || !s.on() {
		t.Errorf("own %v %v: %q, it had %q", own, err, s.nets(s.vm.ID), before)
	}
	// It started from its own disk after all: the card goes out of the running VM too.
	if err := s.d.LookStart(s.vm, was); err != nil {
		t.Fatal(err)
	}
	if own, err := s.d.LookEnd(s.vm, was, dest.LookBack{Runs: true}); !own || err != nil || !reflect.DeepEqual(s.nets(s.vm.ID), before) || !s.on() {
		t.Errorf("own %v %v: %q", own, err, s.nets(s.vm.ID))
	}
}

// The same for a Windows whose disks are on IDE, although the manager remembers VirtIO: HCI
// refuses an edit that names VirtIO, and the card is given and taken all the same.
func TestALookAtAWindowsOnIDEHasACopyCard(t *testing.T) {
	s := copySite(t)
	id := s.vm.ID
	if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1}); err != nil {
		t.Fatal(err)
	}
	s.f.winAsHCI, s.f.realBus = true, map[string]string{id: "no"}
	s.f.vms[id]["ostype"], s.f.vms[id]["use_vblk"] = "ws1964", "no"
	was, err := s.d.LookReady(s.vm, dest.LookWas{Virtio: true})
	if err != nil {
		t.Fatal(err)
	}
	was.Virtio = true
	if err := s.d.LookStart(s.vm, was); err != nil || len(s.nets(id)) != 3 || s.f.realBus[id] != "no" {
		t.Fatalf("%v %q, disks on VirtIO %s", err, s.nets(id), s.f.realBus[id])
	}
	if _, err := s.d.LookEnd(s.vm, was, dest.LookBack{Image: true, Start: true}); err != nil || len(s.nets(id)) != 2 || s.vm.CopyNote != "" {
		t.Errorf("%v %q, note %q", err, s.nets(id), s.vm.CopyNote)
	}
}

// The creation whose answer was lost: the VM is known by all its cards, and what is found
// has its copy card.
func TestALostCreationWithACopyCard(t *testing.T) {
	s := copySite(t)
	lost := false
	s.f.lose = func(_, path string) string {
		if strings.HasSuffix(path, "/qemu/create") && !lost {
			lost = true
			return "done-cut"
		}
		return ""
	}
	vm, err := s.d.Create(lostSpec("Debian GNU/Linux 12"))
	if err != nil || vm.ID == "" || vm.CopyMAC == "" || len(s.nets(vm.ID)) != 2 {
		t.Fatalf("%+v %v", vm, err)
	}
	asked := &dest.VM{Name: vm.Name, MACs: vm.MACs, CopyMAC: vm.CopyMAC}
	if got, whole, err := s.d.FindAsked(asked, 2); err != nil || !whole || got == nil || got.ID != vm.ID || got.CopyMAC != vm.CopyMAC {
		t.Errorf("%+v %v %v", got, whole, err)
	}
	asked.CopyMAC = ""
	if got, _, _ := s.d.FindAsked(asked, 2); got != nil {
		t.Errorf("a VM with other cards was taken for it: %+v", got)
	}
	// A machine that has no network card of its own is known by this one.
	bare := lostSpec("Debian GNU/Linux 12")
	bare.Name, bare.NICs, lost = "bare", nil, false
	if vm, err = s.d.Create(bare); err != nil || len(vm.MACs) != 0 || vm.CopyMAC == "" {
		t.Fatalf("%+v %v", vm, err)
	}
	if got, _, err := s.d.FindAsked(&dest.VM{Name: "bare", CopyMAC: vm.CopyMAC}, 2); err != nil || got == nil || got.ID != vm.ID {
		t.Errorf("without a card of its own: %+v %v", got, err)
	}
}

// An edit that takes a card out and whose answer is lost is looked for in the settings.
func TestShowsThatACardIsOut(t *testing.T) {
	cfg := Config{"net0": "virtio=FE:FC:FE:00:00:01,connect=on"}
	if yes, sure := shows(cfg, map[string]string{"net1": ""}); !yes || !sure {
		t.Errorf("it is out: %v %v", yes, sure)
	}
	cfg["net1"] = "virtio=FE:FC:FE:00:00:02,connect=on"
	if yes, sure := shows(cfg, map[string]string{"net1": ""}); yes || !sure {
		t.Errorf("it is there: %v %v", yes, sure)
	}
}

// The check of a destination says that the network is not there; the deep check tries what
// the switch does.
func TestProbeWithANetworkForTheCopies(t *testing.T) {
	probe := func(net string, stay bool) map[string]compat.Check {
		f, u := newProbeFake(t)
		f.cardsStay = stay
		return byID(Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "hci1", Deep: true,
			Params: map[string]string{"storage": "DS1", "network": "DefaultEdge", "copy_network": net, "iso": "custom.iso", "iso_unlisted": "1"}}))
	}
	if c := probe("Cellar", false)["networks"]; c.Status != compat.Fail || !strings.Contains(c.Detail, "Cellar") {
		t.Errorf("%+v", c)
	}
	c := probe("copy-net", false)
	if d := c["vm-config"]; c["networks"].Status != compat.OK || d.Status != compat.OK || !strings.Contains(d.Detail, "the network card for the copy taken out") {
		t.Errorf("%+v\n%+v", c["networks"], d)
	}
	if d := probe("copy-net", true)["vm-config"]; d.Status != compat.OK || !strings.Contains(d.Detail, "HCI kept the network card") {
		t.Errorf("%+v", d)
	}
	if d := probe("", false)["vm-config"]; d.Status != compat.OK || strings.Contains(d.Detail, "card for the copy") {
		t.Errorf("without such a network: %+v", d)
	}
}
