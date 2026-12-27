package manager

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

func netRig(t *testing.T, after string) (*Manager, *Job, *Node) {
	m, j, src, _ := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine = &inventory.Machine{Platform: "windows", Disks: src.Machine.Disks, NICs: src.Machine.NICs}
	src.Knows = []string{KnowsServices, KnowsNetShut}
	j.Params = map[string]string{"net_shut": "on"}
	if err := j.setAfter(after); err != nil {
		t.Error(err)
	}
	return m, j, src
}

// Only where a person chose that the source goes off, only with an agent
// inside a Windows that knows how, and only where the setting says so.
func TestNetworkIsShutOnlyWhereItFits(t *testing.T) {
	win := &Node{Machine: &inventory.Machine{Platform: "windows"}, Knows: []string{KnowsNetShut}}
	stays := &Node{Machine: &inventory.Machine{Platform: "windows", NetStays: "its disk PhysicalDrive2 is reached over the network (iSCSI)"}, Knows: win.Knows}
	on, set := map[string]string{"net_shut": "on"}, func(kv ...string) map[string]string {
		p := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			p[kv[i]] = kv[i+1]
		}
		return p
	}
	for _, c := range []struct {
		name string
		j    *Job
		src  *Node
		want bool
	}{
		{"shut down", &Job{SourceAfter: "shutdown", Params: on}, win, true},
		{"disconnect", &Job{SourceAfter: "disconnect", Params: on}, win, true},
		{"left running", &Job{SourceAfter: "keep", Params: on}, win, false},
		{"switched off", &Job{SourceAfter: "shutdown", Params: set("net_shut", "off")}, win, false},
		{"nobody chose", &Job{SourceAfter: "shutdown"}, win, netShutAuto},
		{"left to hcimig", &Job{SourceAfter: "disconnect", Params: set("net_shut", "auto")}, win, netShutAuto},
		{"off after the cutover, as a person set it", &Job{SourceAfter: "shutdown", Params: set("shutdown_order", "after")}, win, false},
		{"the setting of its own counts before that one", &Job{SourceAfter: "shutdown", Params: set("shutdown_order", "after", "net_shut", "on")}, win, true},
		{"an older agent", &Job{SourceAfter: "shutdown", Params: on}, &Node{Machine: win.Machine}, false},
		{"a Linux agent", &Job{SourceAfter: "shutdown", Params: on}, &Node{Machine: &inventory.Machine{Platform: "linux"}, Knows: win.Knows}, false},
		{"on the hcimig image", &Job{SourceAfter: "shutdown", Params: on}, &Node{Machine: &inventory.Machine{Platform: "windows", BootImage: true}, Knows: win.Knows}, false},
		{"a VMware VM", &Job{SourceAfter: "shutdown", Params: on}, &Node{Machine: &inventory.Machine{Platform: "vmware"}, Knows: win.Knows}, false},
		{"no machine known", &Job{SourceAfter: "shutdown", Params: on}, &Node{}, false},
		{"no source", &Job{SourceAfter: "shutdown", Params: on}, nil, false},
		{"its disks come over the network", &Job{SourceAfter: "shutdown", Params: on}, stays, false},
	} {
		if got := netShutFits(c.j, c.src, c.j.after()); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// Such a machine's agent is asked all the same (it decides at that moment), but
	// nothing is promised: neither before the cutover, nor when the source is said to
	// have gone on (its network was never shut).
	j := &Job{SourceAfter: "shutdown", Params: on}
	if !netShutAsked(j, stays) {
		t.Error("the agent is not asked")
	}
	if s := finalCopyHold(j, stays) + freezeInstead(j, stays); strings.Contains(s, "network is shut") || strings.Contains(s, "network shut") {
		t.Errorf("promised: %s", s)
	}
	m, _ := testManager(t)
	m.Nodes["s"], j.SourceNode = stays, "s"
	if s := m.sourceWentOn(j, m.now(), false, false); s != "" {
		t.Errorf("it went on: %q", s)
	}
}

// The order, the source's word, the order that ends it, and what the record
// says of the time in between.
func TestNetworkShutThroughTheCutover(t *testing.T) {
	for _, after := range []string{"shutdown", "disconnect"} {
		m, j, src := netRig(t, after)
		m.mu.Lock()
		vms := after == "disconnect" // it runs virtual machines of its own, which that does not hold
		if vms {
			src.Machine.Roles = inventory.GuestFacts{VMHost: "Hyper-V", VMs: 1}.Roles()
		}
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		if lastCmdLocked(src).ShutNet {
			t.Fatal("ordered for a copy that is not the final one")
		}
		m.passDone(j, nil, "")
		if err := m.startPass(j, true); err != nil {
			t.Fatal(err)
		}
		if c := lastCmdLocked(src); !c.Final || !c.ShutNet {
			t.Fatalf("%s: the final order: final %v, shut %v", after, c.Final, c.ShutNet)
		}
		m.mu.Unlock()
		t0 := time.Now()
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, NetShutMS: 5000}); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if j.SrcNetShut == nil || t0.Sub(*j.SrcNetShut) < 4*time.Second || !strings.Contains(j.Detail, "network is shut") {
			t.Fatalf("%s: the word: since %v, %q", after, j.SrcNetShut, j.Detail)
		}
		if loggedIn(j, "(Hyper-V host; when it last reported: 1 virtual machine runs on it now) are not held by that") != vms {
			t.Errorf("%s: its own virtual machines: %s", after, strings.Join(j.Log, "\n"))
		}
		moment := time.Now().UTC()
		j.FinalMoment = &moment
		m.srcPauseTick()
		if j.SrcNetShut == nil || lastCmdLocked(src).Cmd == "release-source" {
			t.Fatalf("%s: opened during the cutover", after)
		}
		if !m.sourceOff(j, src) || !lastCmdLocked(src).NetShut || !loggedIn(j, "with its network shut until then") {
			t.Fatalf("%s: the order to go off: %+v", after, lastCmdLocked(src))
		}
		// The cutover is over before the machine is down: not opened.
		j.State = "done"
		m.srcPauseTick()
		if lastCmdLocked(src).Cmd == "release-source" {
			t.Fatalf("%s: a source on its way down is told to open its network", after)
		}
		m.sourceSaid(j, true, 10*time.Second)
		if r := j.RanOn; r == nil || !r.Kept || !r.Net || r.Seconds < 14 || !loggedIn(j, "served nobody after its final copy") || loggedIn(j, "went on running") {
			t.Fatalf("%s: the record: %+v", after, j.RanOn)
		}
		if loggedIn(j, "served nobody after its final copy, except through the virtual machines") != vms {
			t.Errorf("%s: whom it served: %s", after, strings.Join(j.Log, "\n"))
		}
		if got := awaySince(j, &Pass{}); !got.Equal(*j.SrcNetShut) {
			t.Errorf("%s: users are without it since %v, want %v", after, got, *j.SrcNetShut)
		}
		if pausedSecs(j) != 0 {
			t.Errorf("%s: the report calls its writes paused", after)
		}
		m.mu.Unlock()
	}
}

// Windows ends hcimig on its way down before its services. Only a source that
// says that its network stays shut all the same has served nobody to the end
// (the lab, 2026-12-25: 52 confirmed writes were on no copy, and the record said
// that what it had confirmed was on the new VM).
func TestWhoWasServedWhileWindowsWentDown(t *testing.T) {
	for _, c := range []struct {
		after, how string
		open       bool
	}{
		{"shutdown", "an older agent", true},
		{"shutdown", "its word when it was told", false},
		{"shutdown", "its word when hcimig was removed", false},
		{"disconnect", "", false}, // no network card works any more
	} {
		t.Run(c.after+": "+c.how, func(t *testing.T) {
			m, j, src := netRig(t, c.after)
			m.mu.Lock()
			defer m.mu.Unlock()
			if err := m.startPass(j, true); err != nil {
				t.Fatal(err)
			}
			m.netShutSaid(j, &Report{Pass: j.PassNo, NetShutMS: 1})
			moment := time.Now().UTC()
			j.FinalMoment = &moment
			if !m.sourceOff(j, src) {
				t.Fatal("not told to go off")
			}
			switch c.how {
			case "its word when it was told":
				if !m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: j.PassNo, Ph: trace.PhOK, F: trace.F{"off_in_s": 10, "net_stays": true}}) {
					t.Fatal("not its word")
				}
			case "its word when hcimig was removed":
				j.SrcNetStays = (&UninstallResult{NetStays: true}).NetStays
				m.sourceSaid(j, true, 10*time.Second)
			default:
				m.sourceSaid(j, true, 10*time.Second)
			}
			r := j.RanOn
			if r == nil || !r.Net || r.Open != c.open || loggedIn(j, "Windows opens it some seconds before its services") != c.open {
				t.Errorf("open at the end: want %v, the record: %+v", c.open, r)
			}
			if loggedIn(j, "is on the new VM") {
				t.Error("the order says already what only the end can show")
			}
		})
	}
}

// A cutover that is over without having taken the source off, and a source
// that opened by itself.
func TestNetworkOpensWhenTheCutoverDoesNotHappen(t *testing.T) {
	for _, state := range []string{"failed", "synced"} {
		m, j, src := netRig(t, "shutdown")
		m.mu.Lock()
		if err := m.startPass(j, true); err != nil {
			t.Fatal(err)
		}
		m.netShutSaid(j, &Report{Pass: j.PassNo, NetShutMS: 1})
		j.State = state
		n := len(src.queue)
		m.srcPauseTick()
		m.srcPauseTick()
		if j.SrcNetShut != nil || len(src.queue) != n+1 || lastCmdLocked(src).Cmd != "release-source" {
			t.Fatalf("%s: marked %v, %d new command(s)", state, j.SrcNetShut, len(src.queue)-n)
		}
		m.mu.Unlock()
	}
	m, j, src := netRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.netShutSaid(j, &Report{Pass: j.PassNo, NetShutMS: 60000})
	moment := time.Now().Add(-50 * time.Second).UTC()
	j.FinalMoment = &moment
	at := time.Now().Add(-20 * time.Second)
	open := &trace.Event{Step: "source.net-open", Role: "source", Pass: j.PassNo, T: at}
	if !m.netOpenEvent(j, open) || j.SrcNetShut != nil || j.FinalLetGo == nil {
		t.Fatalf("its own word: %v, let go %v", j.SrcNetShut, j.FinalLetGo)
	}
	m.sourceOff(j, src)
	if lastCmdLocked(src).NetShut {
		t.Error("the order says that its network is shut")
	}
	m.sourceSaid(j, true, 0)
	if r := j.RanOn; r == nil || r.Kept || r.Seconds < 19 || r.Seconds > 40 {
		t.Errorf("it ran on from when it opened: %+v", r)
	}
	// A late line of an earlier time it was shut changes nothing.
	m.netShutSaid(j, &Report{Pass: j.PassNo, NetShutMS: 1})
	if m.netOpenEvent(j, &trace.Event{Step: "source.net-open", Role: "source", Pass: j.PassNo - 1, T: at}) || j.SrcNetShut == nil {
		t.Error("an old line opened it in the record")
	}
}

// A copy that ends with the network open again: the manager believes the
// report, not an earlier one.
func TestReportSaysTheNetworkIsOpenAgain(t *testing.T) {
	m, j, _ := netRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.netShutSaid(j, &Report{Pass: j.PassNo, NetShutMS: 1})
	m.netShutSaid(j, &Report{Pass: j.PassNo}) // progress says nothing about it
	if j.SrcNetShut == nil {
		t.Fatal("a report of progress opened it")
	}
	m.netShutSaid(j, &Report{Pass: j.PassNo, Done: true})
	if j.SrcNetShut != nil || j.Detail != finalRunning {
		t.Fatalf("still shut in the record: %v, %q", j.SrcNetShut, j.Detail)
	}
}

// Its network shut, a source does not answer a manager behind an address
// translation: that silence is no sign that the machine is off.
func TestSilenceOfAShutNetworkIsNotOff(t *testing.T) {
	m, j, src := netRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	told := now.Add(-time.Minute)
	src.tookAt, src.LastSeen = told.Add(time.Second), told.Add(time.Second)
	j.srcToldAt = told
	j.offWatch = &offWatch{told: told, addr: "192.0.2.10", port: 3389, open: true, quiet: now.Add(-30 * time.Second), misses: 5, last: now}
	if s := m.srcSignsOf(j, now); s.gone.IsZero() {
		t.Fatalf("an open network, silent since: %+v", s)
	}
	j.SrcNetShut, j.SrcNetKeep = &told, true
	if s := m.srcSignsOf(j, now); !s.gone.IsZero() {
		t.Error("the silence of a shut network is taken as a machine that is off")
	}
	// One look was answered: it lets this manager in, and then stops.
	j.offWatch.ans = &AnswerLook{Addr: "192.0.2.10", Port: 3389, How: "accepted", At: told}
	if s := m.srcSignsOf(j, now); s.gone.IsZero() {
		t.Errorf("it answered and stopped: %+v", s)
	}
}

func TestWordsForAWindowsWithItsNetworkShut(t *testing.T) {
	m, j, src := netRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := finalCopyHold(j, src); !strings.Contains(got, "network shut") {
		t.Errorf("the final copy runs %q", got)
	}
	j.setAfter("keep")
	if got := finalCopyHold(j, src); strings.Contains(got, "network shut") {
		t.Errorf("left running, the final copy runs %q", got)
	}
	if got := freezeInstead(j, src); !strings.Contains(got, "network is shut") {
		t.Errorf("instead of a pause: %q", got)
	}
}

// Switched off, the cutover goes as with an agent that cannot do it, and
// nothing is said of a network that is shut.
func TestNothingIsSaidOfANetworkLeftOpen(t *testing.T) {
	for _, after := range []string{"shutdown", "disconnect"} {
		m, j, src := netRig(t, after)
		m.mu.Lock()
		if err := m.setSettings(j, `{"net_shut":"off"}`); err != nil {
			t.Error(err)
		}
		lines := len(j.Log)
		if err := m.startPass(j, true); err != nil {
			t.Error(err)
		}
		if c := lastCmdLocked(src); !c.Final || c.ShutNet || len(c.LetIn) != 0 {
			t.Errorf("%s: the final order: %+v", after, c)
		}
		moment := time.Now().UTC()
		j.FinalMoment = &moment
		if !m.sourceOff(j, src) || lastCmdLocked(src).NetShut {
			t.Errorf("%s: the order to go off: %+v", after, lastCmdLocked(src))
		}
		m.sourceSaid(j, true, 0)
		older := *src
		older.Knows = []string{KnowsServices}
		if got, want := freezeInstead(j, src), freezeInstead(j, &older); got != want {
			t.Errorf("%s: instead of a pause: %q, want %q", after, got, want)
		}
		if got := finalCopyHold(j, src); got != "while the source keeps running" {
			t.Errorf("%s: the final copy runs %q", after, got)
		}
		if said := strings.Join(j.Log[lines:], "\n"); strings.Contains(said, "network is shut") || strings.Contains(said, "network shut") || strings.Contains(said, "network was shut") {
			t.Errorf("%s: the record: %s", after, said)
		}
		if j.RanOn == nil || j.RanOn.Kept || j.RanOn.Net {
			t.Errorf("%s: the source ran on, the record has %+v", after, j.RanOn)
		}
		m.mu.Unlock()
	}
}

// Chosen by a person, and the agent is too old: that is said, once, and not
// where nobody chose or the machine is left running.
func TestAskedForAndNotShutIsSaid(t *testing.T) {
	for _, c := range []struct {
		after, set string
		said       bool
	}{{"shutdown", "on", true}, {"disconnect", "on", true}, {"keep", "on", false}, {"shutdown", "auto", false}, {"shutdown", "off", false}} {
		m, j, src := netRig(t, c.after)
		m.mu.Lock()
		src.Knows, j.Params["net_shut"] = []string{KnowsServices}, c.set
		if err := m.startPass(j, true); err != nil {
			t.Error(err)
		}
		if got := loggedIn(j, "although this machine's setting net_shut is on"); got != c.said || lastCmdLocked(src).ShutNet {
			t.Errorf("%+v: said %v, %v", c, got, j.Log)
		}
		m.mu.Unlock()
	}
}

// net_shut on a machine that is set up: taken for a Windows with the agent
// only, told in the record, and what it comes to is on the job for the page.
func TestNetShutSetting(t *testing.T) {
	m, j, src := netRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range []struct {
		arg, kept, said string
		shut            bool
	}{
		{`{"net_shut":"off"}`, "off", "the source's network stays open during the final copy", false},
		{`{"net_shut":"auto"}`, "", "left to hcimig", netShutAuto},
		{`{"net_shut":"on"}`, "on", "network is shut for everything but hcimig from before the final copy", true},
	} {
		if err := m.setSettings(j, c.arg); err != nil {
			t.Errorf("%s: %v", c.arg, err)
		}
		if v, set := j.Params["net_shut"]; v != c.kept || set != (c.kept != "") || !loggedIn(j, c.said) || netShutFits(j, src, "shutdown") != c.shut {
			t.Errorf("%s: kept %q, shut %v, %v", c.arg, v, netShutFits(j, src, "shutdown"), j.Log)
		}
	}
	for _, bad := range []string{`{"net_shut":"yes"}`, `{"net_shut":true}`} {
		if err := m.setSettings(j, bad); err == nil || !strings.Contains(err.Error(), "auto, on or off") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	for _, mach := range []*inventory.Machine{{Platform: "linux"}, {Platform: "vmware"}, {Platform: "windows", BootImage: true}, nil} {
		src.Machine, j.Params = mach, nil
		if err := m.setSettings(j, `{"net_shut":"on"}`); err == nil || !strings.Contains(err.Error(), "only for a Windows machine") {
			t.Errorf("%+v: %v", mach, err)
		}
		if err := m.setSettings(j, `{"net_shut":"off"}`); err != nil {
			t.Errorf("%+v off: %v", mach, err)
		}
	}
	for v, ok := range map[string]bool{"auto": true, "on": true, "off": true, "": false, "after": false} {
		if err := checkJobParams(map[string]string{"net_shut": v}); (err == nil) != ok {
			t.Errorf("net_shut=%q: %v", v, err)
		}
	}
}

// What "auto" does is one constant. The demo that this manager serves follows
// it; the documents say it in one sentence per language, which has to be
// changed with it.
func TestDocsSayWhatNetShutAutoIs(t *testing.T) {
	if want := fmt.Sprintf("W.NET_SHUT = %v;", netShutAuto); !strings.Contains(string(webAssetsAll()["demo.js"].body), want) {
		t.Errorf("the demo is served without %q", want)
	}
	is, not := "on", "off"
	if !netShutAuto {
		is, not = not, is
	}
	for name, says := range map[string]string{
		"changes.md":    "**In this release `auto` is `%s`.**",
		"changes.th.md": "**ใน release นี้ `auto` คือ `%s`**",
	} {
		b, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf(says, is); strings.Count(string(b), want) != 1 || strings.Contains(string(b), fmt.Sprintf(says, not)) {
			t.Errorf("docs/%s, 2.5, has to say once: %s (netShutAuto is %v)", name, want, netShutAuto)
		}
	}
}

// The looks at a source whose network is shut go to a port that lets them in.
func TestLookAtAShutNetworkGoesWhereItIsLetIn(t *testing.T) {
	at := time.Now()
	shares := AnswerLook{Port: 445, How: "accepted", Open: []AnswerPort{{Port: 445}, {Port: 135}}}
	for _, c := range []struct {
		name string
		shut *time.Time
		b    AnswerLook
		port int
		open bool
	}{
		{"on its network", nil, shares, 445, true},
		{"shut", &at, shares, 135, true},
		{"shut, with remote desktop", &at, AnswerLook{Port: 1433, How: "accepted", Open: []AnswerPort{{Port: 1433}, {Port: 5985}, {Port: 3389}}}, 3389, true},
		{"shut, and nowhere let in", &at, AnswerLook{Port: 445, How: "accepted", Open: []AnswerPort{{Port: 445}}}, 445, true},
		{"shut, and it refused", &at, AnswerLook{Port: 3389, How: "refused"}, 3389, false},
	} {
		if port, open := lookPort(&Job{SrcNetShut: c.shut}, &c.b); port != c.port || open != c.open {
			t.Errorf("%s: port %d (accepted before: %v), want %d (%v)", c.name, port, open, c.port, c.open)
		}
	}
}
