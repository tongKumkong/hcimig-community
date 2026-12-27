package vmware

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
)

// fakeStart is one VM on the start list of host-9; order -1: any.
type fakeStart struct {
	vm           string
	order        int
	delay        string
	beat, action string
	stop         string
}

// startList gives the host of the fake a start list.
func (f *fakeVC) startList(on bool, l ...fakeStart) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts, f.startsOn = l, on
	f.objs["autoStartManager-9"] = fakeObj{"HostAutoStartManager", "", "", ""}
	f.extra["host-9"]["configManager.autoStartManager"] = `<val xsi:type="ManagedObjectReference" type="HostAutoStartManager">autoStartManager-9</val>`
	f.showStarts()
}

func (f *fakeVC) showStarts() {
	var b strings.Builder
	fmt.Fprintf(&b, "<defaults><enabled>%v</enabled><startDelay>120</startDelay><stopDelay>120</stopDelay><waitForHeartbeat>false</waitForHeartbeat><stopAction>PowerOff</stopAction></defaults>", f.startsOn)
	for _, s := range f.starts {
		fmt.Fprintf(&b, `<powerInfo><key type="VirtualMachine">%s</key><startOrder>%d</startOrder><startDelay>%s</startDelay><waitForHeartbeat>%s</waitForHeartbeat><startAction>%s</startAction><stopDelay>-1</stopDelay><stopAction>%s</stopAction></powerInfo>`, s.vm, s.order, s.delay, s.beat, s.action, s.stop)
	}
	f.extra["autoStartManager-9"] = map[string]string{"config": val("HostAutoStartManagerConfig", b.String())}
}

// setStart does what an ESXi 6.5 did with it (the lab, 2026-12-26): the later ones
// move up when one leaves the list, and down when it is put back at its number; a
// number that leaves a gap is refused.
func (f *fakeVC) setStart(w http.ResponseWriter, req *node) (string, bool) {
	if f.deny["Host.Config.AutoStart"] {
		writeFault(w, "NoPermission", "Permission to perform this operation was denied.", `<object type="HostSystem">host-9</object><privilegeId>Host.Config.AutoStart</privilegeId>`)
		return "", true
	}
	if req.child("spec").child("defaults") != nil || len(req.child("spec").children("powerInfo")) != 1 {
		f.t.Errorf("more than this VM is changed: %s", req.encode("spec"))
	}
	e := req.child("spec").child("powerInfo")
	n := fakeStart{vm: e.child("key").ref().Value, order: int(e.int64("startOrder")), delay: e.str("startDelay"), beat: e.str("waitForHeartbeat"), action: e.str("startAction"), stop: e.str("stopAction")}
	var left []fakeStart
	last := 0
	for _, s := range f.starts {
		if s.vm != n.vm {
			left = append(left, s)
		}
	}
	sort.SliceStable(left, func(i, j int) bool { return left[i].order < left[j].order })
	for i := range left {
		if left[i].order > 0 {
			last++
			left[i].order = last
		}
	}
	if n.order > last+1 || n.order == 0 || n.action == "none" && n.order > 0 {
		writeFault(w, "InvalidArgument", "A specified parameter was not correct: vim.host.AutoStartManager.AutoPowerInfo.startOrder", "<invalidProperty>vim.host.AutoStartManager.AutoPowerInfo.startOrder</invalidProperty>")
		return "", true
	}
	for i := range left {
		if n.order > 0 && left[i].order >= n.order {
			left[i].order++
		}
	}
	f.starts = append(left, n)
	f.showStarts()
	return "", false
}

func (f *fakeVC) startsNow() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := append([]fakeStart{}, f.starts...)
	sort.SliceStable(l, func(i, j int) bool { return l[i].vm < l[j].vm })
	var out []string
	for _, s := range l {
		if s.action != "none" {
			out = append(out, fmt.Sprintf("%s:%d/%s/%s/%s", s.vm, s.order, s.delay, s.beat, s.stop))
		}
	}
	return strings.Join(out, " ")
}

// An ESXi host starts the VMs on its start list when it starts itself, also one
// that was shut down: the old server came back beside the new one at the host's
// next restart. A shutdown takes the VM off, never without the line in its notes
// that says how it stood there, and a start puts it back.
func TestTheStartListGoesWithTheShutdown(t *testing.T) {
	other := fakeStart{"vm-7", 1, "-1", "systemDefault", "powerOn", "systemDefault"}
	last := fakeStart{"vm-8", 3, "-1", "systemDefault", "powerOn", "systemDefault"}
	ours := func(order int, delay, beat, stop string) fakeStart {
		return fakeStart{"vm-1", order, delay, beat, "powerOn", stop}
	}
	for _, tc := range []struct {
		name, notes string
		mine        fakeStart
		place, off  string // how it is said to have stood there; the list without it
		back        string // "": as it was
		meanwhile   func(f *fakeVC)
	}{
		{name: "in the middle", notes: "Shop server.\nCall the DBA team first.", mine: ours(2, "90", "yes", "guestShutdown"), place: "order 2, delay 90 s, heartbeat yes", off: "vm-7:1/-1/systemDefault/systemDefault vm-8:2/-1/systemDefault/systemDefault"},
		{name: "as the host starts all", mine: ours(2, "-1", "systemDefault", "systemDefault"), place: "order 2", off: "vm-7:1/-1/systemDefault/systemDefault vm-8:2/-1/systemDefault/systemDefault"},
		{name: "in any order", notes: "one line", mine: ours(-1, "30", "systemDefault", "systemDefault"), place: "any order, delay 30 s", off: "vm-7:1/-1/systemDefault/systemDefault vm-8:2/-1/systemDefault/systemDefault",
			back: "vm-1:-1/30/systemDefault/systemDefault vm-7:1/-1/systemDefault/systemDefault vm-8:2/-1/systemDefault/systemDefault"},
		{name: "the list is shorter when it goes back", mine: ours(2, "-1", "no", "systemDefault"), place: "order 2, heartbeat no", off: "vm-7:1/-1/systemDefault/systemDefault vm-8:2/-1/systemDefault/systemDefault",
			back: "vm-1:-1/-1/no/systemDefault", meanwhile: func(f *fakeVC) { f.starts = nil; f.showStarts() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			vm, _ := f.webVM("vm-1", "poweredOff")
			vm.annotation = tc.notes
			f.startList(true, other, tc.mine, last)
			c := connect(t, f)
			before := f.startsNow()
			m, err := c.Inventory("vm-1")
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Join(m.Notes, "\n"); !m.StartsWithHost || !strings.Contains(n, "starts with its host also when it was off (it is on the start list of esx01.example)") {
				t.Fatalf("not said when it is added: %v %q", m.StartsWithHost, n)
			}
			a := c.OffStartList("vm-1")
			if a != (AutoStart{Changed: true, Host: "esx01.example", Place: tc.place}) || f.startsNow() != tc.off {
				t.Fatalf("%+v, the list is %s", a, f.startsNow())
			}
			if !strings.HasPrefix(vm.annotation, tc.notes) || !strings.Contains(vm.annotation, "hcimig ") || !strings.Contains(vm.annotation, "on the start list of host esx01.example ("+tc.place+") and is off it now") {
				t.Fatalf("notes %q", vm.annotation)
			}
			if again := c.OffStartList("vm-1"); again != (AutoStart{}) || strings.Count(vm.annotation, startMark) != 1 {
				t.Fatalf("a second shutdown: %+v, notes %q", again, vm.annotation)
			}
			if tc.meanwhile != nil {
				f.mu.Lock()
				tc.meanwhile(f)
				f.mu.Unlock()
			}
			want := tc.back
			if want == "" {
				want = before
			}
			if a = c.BackOnStartList("vm-1"); !a.Changed || a.Err != "" || f.startsNow() != want || vm.annotation != tc.notes {
				t.Fatalf("%+v, the list is %s, not %s; notes %q", a, f.startsNow(), want, vm.annotation)
			}
			if a = c.BackOnStartList("vm-1"); a != (AutoStart{}) {
				t.Fatalf("a VM without the line: %+v", a)
			}
		})
	}
}

// Nothing is changed that the notes do not say, and what could not be done is said.
func TestAStartListThatCannotBeChanged(t *testing.T) {
	mine := fakeStart{"vm-1", 1, "-1", "systemDefault", "powerOn", "systemDefault"}
	const there = "vm-1:1/-1/systemDefault/systemDefault"
	for _, tc := range []struct {
		name   string
		set    func(f *fakeVC)
		on     bool // the VM is still on the list
		said   string
		unseen bool
		noted  bool
	}{
		{name: "no right to change it", on: true, said: "Host.Config.AutoStart", set: func(f *fakeVC) { f.deny = map[string]bool{"Host.Config.AutoStart": true} }},
		{name: "the notes cannot be written", on: true, said: "notes", set: func(f *fakeVC) {
			f.onCall = func(m string, n int) string {
				if m == "ReconfigVM_Task" {
					return "NoPermission"
				}
				return ""
			}
		}},
		{name: "the answer is lost", noted: true, set: func(f *fakeVC) {
			f.onCall = func(m string, n int) string {
				if m == "ReconfigureAutostart" && n == 1 {
					return "lost"
				}
				return ""
			}
		}},
		{name: "the order did not get there", on: true, said: "503", set: func(f *fakeVC) {
			f.onCall = func(m string, n int) string {
				if m == "ReconfigureAutostart" {
					return "503"
				}
				return ""
			}
		}},
		{name: "the host may not be looked at", on: true, unseen: true, set: func(f *fakeVC) {
			f.onCall = func(m string, n int) string {
				if m == "RetrievePropertiesEx" && n >= 2 {
					return "NoPermission"
				}
				return ""
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			vm, _ := f.webVM("vm-1", "poweredOff")
			vm.annotation = "Shop server."
			f.startList(true, mine)
			c := connect(t, f)
			f.mu.Lock()
			f.calls = map[string]int{}
			tc.set(f)
			f.mu.Unlock()
			a := c.OffStartList("vm-1")
			if (f.startsNow() == there) != tc.on || a.Changed == tc.on || !strings.Contains(a.Err, tc.said) || (a.Err != "") != (tc.said != "") || (a.Unseen != "") != tc.unseen {
				t.Fatalf("%+v, the list is %q", a, f.startsNow())
			}
			if strings.Contains(vm.annotation, startMark) != tc.noted || !strings.HasPrefix(vm.annotation, "Shop server.") {
				t.Fatalf("notes %q", vm.annotation)
			}
		})
	}
	// A list that is switched off, a host without one, a VM that is not on it.
	for name, set := range map[string]func(f *fakeVC){
		"off":  func(f *fakeVC) { f.startList(false, mine) },
		"none": func(f *fakeVC) {},
		"other": func(f *fakeVC) {
			f.startList(true, fakeStart{"vm-7", 1, "-1", "systemDefault", "powerOn", "systemDefault"}, fakeStart{"vm-1", -1, "-1", "systemDefault", "none", "systemDefault"})
		},
	} {
		f := newFake(t)
		vm, _ := f.webVM("vm-1", "poweredOff")
		set(f)
		c := connect(t, f)
		m, err := c.Inventory("vm-1")
		if err != nil {
			t.Fatal(err)
		}
		if a := c.OffStartList("vm-1"); a != (AutoStart{}) || f.count("ReconfigureAutostart")+f.count("ReconfigVM_Task") != 0 || vm.annotation != "" || m.StartsWithHost || strings.Contains(strings.Join(m.Notes, " "), "starts with its host") {
			t.Errorf("%s: %+v, notes %q, %v", name, a, vm.annotation, m.Notes)
		}
	}
}
