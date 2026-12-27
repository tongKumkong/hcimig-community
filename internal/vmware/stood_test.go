package vmware

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/platform"
)

const webLog = "Lab/DC One|datastore 1|web01/vmware.log"

// stoodStill writes into the VM's log what ESXi writes when the VM goes on after a stop.
func (f *fakeVC) stoodStill(vm *fakeVM, k int) {
	for _, us := range vm.stops[k] {
		f.files[webLog] = append(f.files[webLog], fmt.Sprintf("2026-12-10T01:02:03.456Z In(05) vcpu-0 - Checkpoint_Unstun: vm stopped for %d us\n", us)...)
	}
}

// loggedVM: a running VM whose log lies beside its disks and has older stops in it.
func loggedVM(t *testing.T, stops [2][]int) (*fakeVC, *fakeVM) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.stops = stops
	vm.more = map[string]string{"config.files.logDirectory": val("xsd:string", "[datastore 1] web01/")}
	f.files[webLog] = []byte("2026-12-09T22:00:00.000Z In(05) vcpu-0 - Checkpoint_Unstun: vm stopped for 31000000 us\n")
	return f, vm
}

// lastDay answers for the statistics of 5 minutes each since startTime.
func (f *fakeVC) lastDay(q *node) string {
	from, err := time.Parse(time.RFC3339, q.str("startTime"))
	if err != nil {
		f.t.Errorf("startTime %q", q.str("startTime"))
	}
	var at, disk, cpu strings.Builder
	for t := from; t.Before(f.rightNow()); t = t.Add(5 * time.Minute) {
		d, c := f.day(t.UTC().Hour())
		at.WriteString("<sampleInfo>" + tag("timestamp", t.Format(time.RFC3339)) + tag("interval", "300") + "</sampleInfo>")
		disk.WriteString(tag("value", fmt.Sprint(d)))
		cpu.WriteString(tag("value", fmt.Sprint(c)))
	}
	series := func(id string, b *strings.Builder) string {
		return "<value><id>" + tag("counterId", id) + tag("instance", "") + "</id>" + b.String() + "</value>"
	}
	return "<returnval>" + at.String() + series("170", &cpu) + series("176", &disk) + "</returnval>"
}

func (f *fakeVC) logAsked() (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.rawURIs {
		if strings.Contains(u, "vmware.log") {
			n++
		}
	}
	return n
}

func copyOnce(t *testing.T, c *Client, o Options, beforeClose func()) platform.Stood {
	t.Helper()
	s, err := c.Open("vm-1", o)
	if err != nil {
		t.Fatal(err)
	}
	if beforeClose != nil {
		beforeClose()
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return s.Stood()
}

// A copy says how long the VM stood still for it, by the VM's own log: the longest stop
// while its snapshot was made and while it was removed, and none that was there before or
// that another program's snapshot made in between.
func TestHowLongTheVMStoodStillForACopy(t *testing.T) {
	f, vm := loggedVM(t, [2][]int{{120000, 300400}, {90000, 4210000, 800000}})
	c := connect(t, f)
	between := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.files[webLog] = append(f.files[webLog], "2026-12-10T01:05:00.000Z In(05) vcpu-0 - Checkpoint_Unstun: vm stopped for 9000000 us\n"...)
	}
	if st := copyOnce(t, c, Options{}, between); st.Made != 300 || st.Gone != 4210 {
		t.Fatalf("%+v", st)
	}
	// The log was begun anew meanwhile, and its lines look as they did in ESXi 6.
	anew := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.files[webLog] = []byte("2026-12-10T01:05:00.000Z| vmx| I125: Log for VMware ESX\n2026-12-10T01:05:01.000Z| vcpu-0| I125: Checkpoint_Unstun: vm stopped for 7000000 us\n")
	}
	if st := copyOnce(t, c, Options{}, anew); st.Made != 300 || st.Gone != 4210 {
		t.Fatalf("a log begun anew: %+v", st)
	}
	// A copy of which nobody asks it is not slower for it: the last one of a cutover, and
	// one of a VM that is off.
	n := f.logAsked()
	if st := copyOnce(t, c, Options{Final: true}, nil); st.Longest() != 0 || f.logAsked() != n {
		t.Fatalf("the final copy: %+v, asked %d times", st, f.logAsked()-n)
	}
	vm.power = "poweredOff"
	if st := copyOnce(t, c, Options{}, nil); st.Longest() != 0 || f.logAsked() != n {
		t.Fatalf("a VM that is off: %+v, asked %d times", st, f.logAsked()-n)
	}
}

// A log that is not given out, or that says nothing of a stop, is no trouble for the copy:
// nothing is said, and it is let be for a day.
func TestALogThatSaysNothingOfAStop(t *testing.T) {
	for _, c := range []struct {
		what string
		make func(f *fakeVC, vm *fakeVM)
	}{
		{"no such file", func(f *fakeVC, vm *fakeVM) { delete(f.files, webLog) }},
		{"no line of it", func(f *fakeVC, vm *fakeVM) { vm.stops = [2][]int{} }},
		{"logging is off", func(f *fakeVC, vm *fakeVM) { vm.more = nil }},
		{"another host holds it", func(f *fakeVC, vm *fakeVM) { f.logSays = http.StatusInternalServerError }},
		{"the whole file whatever is asked for", func(f *fakeVC, vm *fakeVM) { f.logSays = http.StatusOK }},
	} {
		t.Run(c.what, func(t *testing.T) {
			f, vm := loggedVM(t, [2][]int{{300000}, {4200000}})
			cl := connect(t, f)
			c.make(f, vm)
			for i := 0; i < 2; i++ {
				if st := copyOnce(t, cl, Options{}, nil); st.Longest() != 0 {
					t.Fatalf("%+v", st)
				}
			}
			asked := f.logAsked()
			if asked > 4 {
				t.Errorf("asked %d times in two copies", asked)
			}
			if c.what == "logging is off" {
				return
			}
			// A day later it may be another one.
			cl.now = func() time.Time { return f.right().Add(25 * time.Hour) }
			f.mu.Lock()
			f.logSays, vm.stops = 0, [2][]int{{300000}, {4200000}}
			f.files[webLog] = []byte("begun anew\n")
			f.mu.Unlock()
			if st := copyOnce(t, cl, Options{}, nil); st.Gone != 4200 {
				t.Errorf("a day later: %+v", st)
			}
		})
	}
}

// Quiescing fails, and the copy is made without it: every stop on the way to its snapshot is
// this copy's, and the log is of use at its end too.
func TestAStopOfASnapshotThatHadToBeMadeAgain(t *testing.T) {
	f, vm := loggedVM(t, [2][]int{{2500000}, {400000}})
	vm.toolsMissing = true
	c := connect(t, f)
	if st := copyOnce(t, c, Options{Quiesce: true}, nil); st.Made != 2500 || st.Gone != 400 {
		t.Fatalf("%+v", st)
	}
}

// The VM's log lies on a datastore on which it has no disk.
func TestALogOnAnotherDatastore(t *testing.T) {
	f, vm := loggedVM(t, [2][]int{{2500000}, {400000}})
	vm.stores = []string{"datastore-11", "datastore-12"}
	vm.more["config.files.logDirectory"] = val("xsd:string", "[vsanDatastore] 5f-web01/")
	c := connect(t, f)
	if copyOnce(t, c, Options{}, nil); f.logAsked() == 0 || !strings.Contains(strings.Join(f.rawURIs, " "), "/folder/5f-web01/vmware.log?dcPath=Lab%2FDC%20One&dsName=vsanDatastore") {
		t.Fatalf("asked %d times: %q", f.logAsked(), f.rawURIs)
	}
}

// After a long stop the copy says in which hours of the last day the VM did how much: by what
// went to its disks, and by its processors where nobody counts that.
func TestWhenTheVMDoesLeast(t *testing.T) {
	for _, c := range []struct {
		what   string
		stops  [2][]int
		day    func(hour int) (disk, cpu int)
		h2, h9 int // what is said of the hours 2 and 9; -1 and no list: nothing
	}{
		{"by its disks", [2][]int{{100000}, {4200000}}, func(h int) (int, int) { return 100 + h, 9000 - h }, 102, 109},
		{"by its processors", [2][]int{{100000}, {4200000}}, func(h int) (int, int) { return 0, 9000 - h }, 8998, 8991},
		{"a short stop", [2][]int{{100000}, {200000}}, func(h int) (int, int) { return 100 + h, 9000 - h }, -1, -1},
		{"nothing is counted", [2][]int{{100000}, {4200000}}, func(h int) (int, int) { return -1, -1 }, -1, -1},
	} {
		f := waitingVM(t, func(int) (int, int) { return 2, 2 })
		vm := f.vms["vm-1"]
		vm.stops, f.day = c.stops, c.day
		vm.more = map[string]string{"config.files.logDirectory": val("xsd:string", "[datastore 1] web01/")}
		f.files[webLog] = []byte("begun\n")
		st := copyOnce(t, connect(t, f), Options{}, nil)
		if c.h2 < 0 {
			if st.Busy != nil {
				t.Errorf("%s: %v", c.what, st.Busy)
			}
		} else if len(st.Busy) != 24 || st.Busy[2] != c.h2 || st.Busy[9] != c.h9 {
			t.Errorf("%s: %v", c.what, st.Busy)
		}
	}
}
