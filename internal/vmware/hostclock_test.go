package vmware

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/trace"
)

// rightNow is the right time on the fake's clock; f.mu held.
func (f *fakeVC) rightNow() time.Time {
	return f.began.Add(time.Duration(f.clock) * time.Minute)
}

func (f *fakeVC) right() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rightNow()
}

// hostTime: the clock of the one ESXi host, as vCenter hands it on.
func (f *fakeVC) hostTime(w http.ResponseWriter, req *node) (string, bool) {
	if sys := req.child("_this").ref(); sys.String() != "HostDateTimeSystem:dateTimeSystem-9" {
		f.t.Errorf("QueryDateTime asked of %s", sys)
	}
	if f.deny["host-clock"] {
		writeFault(w, "NoPermission", "Permission to perform this operation was denied.", `<object type="HostSystem">host-9</object><privilegeId>System.Read</privilegeId>`)
		return "", true
	}
	return `<returnval>` + f.rightNow().Add(f.hostAhead).Format("2006-01-02T15:04:05.000000Z") + `</returnval>`, false
}

// asked opens a VM as its first copy does and says what a person is asked;
// nil: the copy goes on.
func asked(t *testing.T, c *Client, o Options) *ClockError {
	t.Helper()
	o.AskClock, o.EnableCBT = true, true
	s, err := c.Open("vm-1", o)
	var e *ClockError
	if errors.As(err, &e) {
		return e
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return nil
}

// VMware Tools can set the clock of a running VM to its host's time when a
// snapshot is taken and when it is removed, also with the periodic
// synchronisation off. On a host whose clock is wrong the first copy moved the
// clock of a production server, and so did taking away what an earlier copy
// had left on it, before anybody was asked.
func TestAWrongHostClockIsAskedAboutBeforeAnythingIsDone(t *testing.T) {
	for ahead, left := range map[time.Duration]func(*fakeVM){
		2*time.Hour + 20*time.Minute: func(*fakeVM) {},
		-3 * time.Hour:               func(vm *fakeVM) { vm.snaps = []fakeSnap{{id: "snapshot-old", name: "hcimig-20260101T000000Z"}} },
		61 * time.Second:             func(vm *fakeVM) { vm.unmerged = true },
	} {
		f := newFake(t)
		vm, _ := f.webVM("vm-1", "poweredOn")
		left(vm)
		f.hostAhead = ahead + 300*time.Millisecond
		c := connect(t, f)
		c.now = func() time.Time { return f.right().Add(400 * time.Millisecond) }
		e := asked(t, c, Options{ResetCBT: true, Consolidate: true})
		if e == nil {
			t.Fatalf("%v: nobody was asked", ahead)
		}
		if vm.cbtAsked+vm.cbtOff+vm.merges+len(f.created)+len(f.removed) != 0 {
			t.Errorf("%v: the VM was changed before the answer: tracking %d/%d, snapshots taken %v, removed %v, disks merged %d time(s)", ahead, vm.cbtAsked, vm.cbtOff, f.created, f.removed, vm.merges)
		}
		if e.VM != "web01" || e.Clock.Host != "esx01.example" || e.Clock.Ahead() != ahead || e.Clock.Own.Nanosecond()+e.Clock.Says.Nanosecond() != 0 {
			t.Errorf("%v: %+v, %v ahead", ahead, e, e.Clock.Ahead())
		}
		// The next copy, or this one on a person's word: it goes on, and its
		// record says it.
		s, err := c.Open("vm-1", Options{Consolidate: true})
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Join(s.Machine.Notes, "\n"); !strings.Contains(n, "clock of its host esx01.example") || !strings.Contains(n, "time.synchronize.continue") || len(vm.snaps) != 1 || vm.unmerged {
			t.Errorf("%v: %d snapshot(s), notes %q", ahead, len(vm.snaps), n)
		}
		s.Close()
	}
}

// Nobody is asked about the clock of a VM that cannot be copied in any case.
func TestARefusalComesBeforeTheClockQuestion(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.disks[0].mode = "independent_persistent"
	f.hostAhead = time.Hour
	if _, err := connect(t, f).Open("vm-1", Options{AskClock: true}); err == nil || !strings.Contains(err.Error(), "independent") {
		t.Fatal(err)
	}
}

func TestTheClockQuestionSaysWhatAPersonNeeds(t *testing.T) {
	own := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		ahead time.Duration
		says  []string
	}{
		{2*time.Hour + 20*time.Minute, []string{"2 h 20 min ahead of", "11:20:00", "09:00:00"}},
		{-90 * time.Second, []string{"1 min 30 s behind", "08:58:30", "09:00:00"}},
		{-49 * time.Hour, []string{"2 d 1 h behind", "2026-02-27 08:00:00", "2026-03-01 09:00:00"}},
	} {
		e := &ClockError{VM: "web01", Clock: HostClock{Host: "esx01.example", Says: own.Add(tc.ahead), Own: own}}
		for _, w := range append(tc.says, "web01", "esx01.example", "can set the clock", "when it is removed", "all VMs of the host", "each = 0: time.synchronize.continue, .restore, .resume.disk, .resume.host, .shrink, .tools.startup, .tools.enable.", "accept-clock", "Nothing was done to the VM") {
			if !strings.Contains(e.Error(), w) {
				t.Errorf("%v: no %q in %q", tc.ahead, w, e)
			}
		}
	}
}

func TestTheClockIsNotAskedAboutInVain(t *testing.T) {
	set := func(v string, keys ...string) map[string]string {
		x := `<OptionValue xsi:type="OptionValue"><key>svga.present</key><value xsi:type="xsd:string">TRUE</value></OptionValue>`
		for _, k := range keys {
			x += `<OptionValue xsi:type="OptionValue"><key>time.synchronize.` + k + `</key><value xsi:type="xsd:string">` + v + `</value></OptionValue>`
		}
		return map[string]string{"config.extraConfig": val("ArrayOfOptionValue", x)}
	}
	all := []string{"continue", "restore", "resume.disk", "resume.host", "shrink", "tools.startup", "tools.enable"}
	tools := func(x string) map[string]string { return map[string]string{"config.tools": val("ToolsConfigInfo", x)} }
	for name, tc := range map[string]struct {
		ahead  time.Duration
		power  string
		tools  string
		denied bool
		more   map[string]string
		asked  bool
	}{
		"right to the minute":             {ahead: 50 * time.Second},
		"powered off":                     {ahead: time.Hour, power: "poweredOff"},
		"no Tools in the guest":           {ahead: time.Hour, tools: "guestToolsNotRunning"},
		"the account may not ask":         {ahead: time.Hour, denied: true},
		"keeps its own time":              {ahead: time.Hour, more: set("0", all...)},
		"the same in words":               {ahead: time.Hour, more: set("FALSE", all...)},
		"all switched on":                 {ahead: time.Hour, more: set("1", all...), asked: true},
		"only one switched off":           {ahead: time.Hour, more: set("0", all[0]), asked: true},
		"all but one switched off":        {ahead: time.Hour, more: set("0", all[1:]...), asked: true},
		"never set":                       {ahead: time.Hour, more: tools("<syncTimeWithHostAllowed>false</syncTimeWithHostAllowed><syncTimeWithHost>false</syncTimeWithHost>")},
		"follows the host's all the time": {ahead: time.Hour, more: tools("<syncTimeWithHostAllowed>true</syncTimeWithHostAllowed><syncTimeWithHost>true</syncTimeWithHost>")},
		"the usual settings":              {ahead: time.Hour, more: tools("<syncTimeWithHostAllowed>true</syncTimeWithHostAllowed><syncTimeWithHost>false</syncTimeWithHost>"), asked: true},
	} {
		f := newFake(t)
		vm, _ := f.webVM("vm-1", orStr(tc.power, "poweredOn"))
		vm.tools, vm.more = orStr(tc.tools, "guestToolsRunning"), tc.more
		f.hostAhead, f.deny = tc.ahead, map[string]bool{"host-clock": tc.denied}
		// vCenter's own clock says nothing about its hosts'.
		f.ahead = 5 * time.Hour
		if e := asked(t, connect(t, f), Options{}); (e != nil) != tc.asked {
			t.Errorf("%s: %v", name, e)
		}
	}
}

// Connected to the ESXi itself, its CurrentTime is the host's clock.
func TestTheClockOfAnESXiConnectedDirectly(t *testing.T) {
	f := newFake(t)
	f.apiType = "HostAgent"
	f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	if e := asked(t, c, Options{}); e != nil {
		t.Fatal(e)
	}
	f.ahead = time.Hour
	if e := asked(t, c, Options{}); e == nil || e.Clock.Ahead() < 59*time.Minute || f.count("QueryDateTime") != 0 {
		t.Fatalf("%v, QueryDateTime %d time(s)", e, f.count("QueryDateTime"))
	}
}

// The answer is from some moment while the call ran.
func TestTheClockCallsOwnLengthIsAllowedFor(t *testing.T) {
	for ahead, want := range map[time.Duration]bool{3 * time.Minute: false, 6 * time.Minute: true, -3 * time.Minute: true} {
		f := newFake(t)
		f.webVM("vm-1", "poweredOn")
		f.hostAhead = ahead
		c := connect(t, f)
		n := time.Duration(-1)
		c.now = func() time.Time { n++; return f.right().Add(n * 4 * time.Minute) } // the call takes 4 minutes
		if e := asked(t, c, Options{}); (e != nil) != want {
			t.Errorf("%v: %v", ahead, e)
		}
	}
}

// An account that may not ask for the clock has a line for whoever looks for
// it, and no warning at every copy.
func TestAClockThatMayNotBeReadIsNoWarning(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.deny = map[string]bool{"host-clock": true}
	var mu sync.Mutex
	var lines []trace.Event
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard, Sink: func(e *trace.Event) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, *e)
	}})
	c, err := Connect(Config{URL: f.srv.URL, User: "admin", Password: "pw", Trace: tl})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if e := asked(t, c, Options{}); e != nil {
		t.Fatal(e)
	}
	said := 0
	mu.Lock()
	defer mu.Unlock()
	for _, e := range lines {
		if strings.Contains(e.Msg, "QueryDateTime") {
			if said++; e.Level != trace.Debug {
				t.Errorf("%s: %s", e.Level, e.Msg)
			}
		}
	}
	if said == 0 {
		t.Error("nothing says that the host's clock could not be read")
	}
}

// The deep check of a connection takes a snapshot of a running VM too.
func TestTheDeepCheckLooksAtTheHostsClockFirst(t *testing.T) {
	f := probeFake(t, "VirtualCenter")
	f.hostAhead = 2*time.Hour + 30*time.Second // against the real clock here
	_, c := probe(f, "pw", ProbeOptions{Deep: true, VM: "web01"})
	if s := c["snapshot"]; s.Status != compat.Warn || len(f.created) != 0 || !strings.Contains(s.Detail, "2 h ahead") || !strings.Contains(s.Detail, "esx01.example") || s.Fix == "" {
		t.Fatalf("%+v, snapshots %v", s, f.created)
	}
}

// Less than a minute: nobody is asked, and whoever looks later for a jump in the
// machine's logs finds a line about it.
func TestASmallDifferenceOfTheHostsClockIsInTheRecord(t *testing.T) {
	for ahead, want := range map[time.Duration]string{40 * time.Second: " s ahead of", -40 * time.Second: " s behind", 3 * time.Second: ""} {
		f := newFake(t)
		f.webVM("vm-1", "poweredOn")
		f.hostAhead = ahead
		var mu sync.Mutex
		var said []string
		c, err := Connect(Config{URL: f.srv.URL, User: "admin", Password: "pw", Logf: func(s string, a ...interface{}) {
			mu.Lock()
			defer mu.Unlock()
			if s = fmt.Sprintf(s, a...); strings.Contains(s, "can set the clock") {
				said = append(said, s)
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		if e := asked(t, c, Options{}); e != nil {
			t.Fatal(e)
		}
		c.Close()
		mu.Lock()
		if (len(said) == 1) != (want != "") || want != "" && !strings.Contains(said[0], want+" this computer's") {
			t.Errorf("%s: %q", ahead, said)
		}
		mu.Unlock()
	}
}
