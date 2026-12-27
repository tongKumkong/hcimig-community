package manager

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// No test of this package asks a real web site: from the table of the looks, "address
// page", what the site answers: "200", "302 https://...", "silent"; "silent | 200" at the
// first time and from then on. One that is not in it answers 200.
func init() {
	webAsk = func(addr string, s inventory.WebSite, host string) (SiteAnswer, string) {
		dialMu.Lock()
		defer dialMu.Unlock()
		key := addr + " " + siteURL(s, host)
		said, ok := dialTable[key]
		turns := strings.Split(said, " | ")
		said = turns[len(turns)-1]
		if n := strings.Count(strings.Join(webAsked, "\n")+"\n", key+"\n"); n < len(turns) {
			said = turns[n]
		}
		webAsked = append(webAsked, key)
		switch {
		case !ok:
			return SiteAnswer{Status: 200}, siteAnswered
		case said == siteSilent || said == siteClosed:
			return SiteAnswer{}, said
		}
		n, to, _ := strings.Cut(said, " ")
		status, _ := strconv.Atoi(n)
		return SiteAnswer{status, to}, siteAnswered
	}
}

var webAsked []string // which pages were asked for, and where

// webRig: a machine with these web sites, asked for them when its cutover started.
func webRig(t *testing.T, table map[string]string, mod func(*Node, *Job), sites ...inventory.WebSite) (*checkRig, *Job) {
	t.Helper()
	r := newCheckRig(t)
	src := r.source("src-web", "192.0.2.60", false, "Ubuntu 22.04")
	src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Addrs: []string{"192.0.2.61/24"}})
	src.Machine.WebSites = sites
	src.Machine.Listens = []inventory.Listen{{Port: 80, By: "apache2"}, {Port: 443, By: "apache2"}}
	j := &Job{ID: "web", Name: "web", Destination: "d", State: "synced", StartDest: true, SourceNode: src.ID, SourceAfter: "shutdown", Tools: "waiting",
		VM: &dest.VM{ID: "1", Name: "web"}, Spec: &dest.VMSpec{Name: "web", DiskMB: []int64{1000}}, Passes: []Pass{{Final: true}}}
	if mod != nil {
		mod(src, j)
	}
	setDial(t, table)
	webAsked = nil
	r.m.mu.Lock()
	r.m.Jobs[j.ID] = j
	r.m.answerBeforeStart(j)
	r.m.mu.Unlock()
	tickUntil(t, r.m, "the look at the ports before the cutover", func() bool { return j.AnswerBefore != nil })
	tickUntil(t, r.m, "the look at the sites before the cutover", func() bool { return len(webSem) == 0 })
	return r, j
}

// goesOver ends the cutover of j, and the new VM answers as in table. m.mu held after it.
func goesOver(t *testing.T, r *checkRig, j *Job, table map[string]string) {
	t.Helper()
	setDial(t, table)
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	j.State = "cutover"
	r.m.passDone(j, &transfer.SendResult{FinalizeOK: true}, "")
	if j.State != "done" || j.Check == nil {
		t.Fatalf("cutover: %s %s %+v", j.State, j.Detail, j.Check)
	}
	j.Check.Looks, j.Check.Waits = len(answerAt), "" // the ports are looked at in answerports_test.go
}

// asksAt makes the round of questions that is due so long after the start. m.mu held, as
// around it.
func asksAt(t *testing.T, m *Manager, j *Job, after time.Duration) {
	t.Helper()
	from := time.Now().Add(-after)
	j.Check.Since, j.webNext = from, time.Time{}
	if up := j.Check.row(rowUp); up != nil && up.State == rowChecked {
		up.At = from
	}
	webAsked = nil
	m.webTick(j, time.Now())
	m.mu.Unlock()
	defer m.mu.Lock()
	tickUntil(t, m, "the new VM is asked for its sites", func() bool { return !j.webAsking && !j.checkAsking })
}

func site(name string, port int) inventory.WebSite {
	return inventory.WebSite{Name: name, Port: port, TLS: port == 443}
}

// Sixty sites behind one open port: the machine was called checked, and on Monday their
// owners called one after the other. Each is asked for by its name before and after. The
// one whose database is not there, the one bound to an address that did not come along and
// the one without its files are named; the one that was broken before is set apart.
func TestWebSitesAreAskedForByName(t *testing.T) {
	exam := site("exam.example.org", 80)
	exam.Addr = "192.0.2.61"
	sites := []inventory.WebSite{site("reg.example.org", 80), site("reg.example.org", 443), exam, site("files.example.org", 80), site("old.example.org", 80)}
	for i := 0; i < 55; i++ {
		sites = append(sites, site(fmt.Sprintf("s%d.example.org", i), 80))
	}
	before := map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60:443": "accepted", "192.0.2.61:80": "accepted",
		"192.0.2.60 http://reg.example.org/": "301 https://reg.example.org/", "192.0.2.60 http://old.example.org/": "500"}
	r, j := webRig(t, before, nil, sites...)
	if w := j.WebLook; w == nil || len(w.Sites) != 60 || len(webAsked) != 62 || w.Host != "192.0.2.60" || logCount(j, "asked for the web sites of the source by their names: 58 answered, and 1 did not work already: old.example.org (error 500)") != 1 {
		t.Fatalf("%+v\n%v", w, j.Log)
	}
	after := map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60:443": "accepted",
		"192.0.2.60 http://reg.example.org/": "301 https://reg.example.org/", "192.0.2.60 https://reg.example.org/": "500",
		"192.0.2.60 http://files.example.org/": "404", "192.0.2.60 http://old.example.org/": "500"}
	goesOver(t, r, j, after)
	m := r.m
	rowIs(t, j, rowWebsites, rowUnknown, "hcimig asks for its 58 web sites by name when the new VM answers. Broken before the cutover too, and not counted: old.example.org (error 500)")
	m.checkUp(j, "the platform reports its guest tools from inside the VM")
	g, mem := &AppGroup{Name: "g"}, &GroupMember{}
	if up, why := m.memberUp(g, j, mem, time.Now()); up || j.Check.State != checkPending || !strings.Contains(why, "asks for its web sites") {
		t.Fatalf("up before a site was asked for: %v %q", up, why)
	}
	asksAt(t, m, j, time.Minute)
	const missing = "reg.example.org (error 500); exam.example.org (no answer); files.example.org (error 404)"
	rowIs(t, j, rowWebsites, rowUnknown, "55 of 58 web sites answer as before the cutover. Not yet: "+missing+". hcimig asks again. Broken before")
	if up, why := m.memberUp(g, j, mem, time.Now()); up || !strings.Contains(why, "not every web site answers as before") {
		t.Fatalf("%v %q", up, why)
	}
	// The next round asks for those three alone.
	asksAt(t, m, j, 2*time.Minute)
	if got := strings.Join(webAsked, "\n"); got != "192.0.2.60 https://reg.example.org/\n192.0.2.60 http://files.example.org/" && got != "192.0.2.60 http://files.example.org/\n192.0.2.60 https://reg.example.org/" {
		t.Fatalf("asked for\n%s", got) // (nobody takes a connection at 192.0.2.61)
	}
	// Its system reports, and does not have the second address.
	j.VMAddrs = []VMAddr{{Addrs: []string{"192.0.2.60/24"}, From: "guest", At: time.Now()}}
	asksAt(t, m, j, answerAt[len(answerAt)-1])
	rowIs(t, j, rowWebsites, rowLook, "55 of 58 web sites answer as before the cutover. Not: reg.example.org (error 500); exam.example.org (bound to 192.0.2.61, which the new VM does not have); files.example.org (error 404). Open them in a browser, and look into the web server's log on the new VM. Broken before")
	if j.Check.State != checkLook || logCount(j, "the check after the cutover found: 55 of 58 web sites") != 1 || !j.webOpen() {
		t.Fatalf("%s, open %v: %v", j.Check.State, j.webOpen(), j.Log)
	}
	// The database and the files come: only the address is missing, and then nothing.
	setDial(t, map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60:443": "accepted", "192.0.2.61:80": "accepted", "192.0.2.60 http://reg.example.org/": "301 https://reg.example.org/"})
	asksAt(t, m, j, time.Hour)
	rowIs(t, j, rowWebsites, rowLook, "57 of 58 web sites answer as before the cutover. Not: exam.example.org (bound to 192.0.2.61, which the new VM does not have). Give the new VM that IP address, or change the address in the web server's settings")
	j.VMAddrs[0].Addrs = append(j.VMAddrs[0].Addrs, "192.0.2.61/24")
	asksAt(t, m, j, time.Hour)
	rowIs(t, j, rowWebsites, rowChecked, "all 58 web sites answer as before the cutover. Broken before the cutover too, and not counted: old.example.org (error 500)")
	if j.Check.State != checkOK || j.webOpen() {
		t.Fatalf("%s %s", j.Check.State, j.Check.Why)
	}
	webAsked = nil
	if m.webTick(j, time.Now()); j.webAsking || len(webAsked) != 0 {
		t.Fatal("it is asked again after all are there")
	}
}

// The ordinary web server with one site of no name: its front page is asked for at its
// address, and one sentence says that it works.
func TestAWebSiteWithoutAName(t *testing.T) {
	r, j := webRig(t, map[string]string{"192.0.2.60:80": "accepted"}, nil)
	if w := j.WebLook; w == nil || len(w.Sites) != 1 {
		t.Fatalf("%+v", w)
	}
	// It has a new address: it is asked in the same words there, and named where it is now. The
	// old address led to the old machine, which was still on and answered too (lab, 2026-12-27).
	goesOver(t, r, j, map[string]string{"192.0.2.77:80": "accepted", "192.0.2.77 http://192.0.2.60/": "302 http://192.0.2.60/install"})
	j.VMAddrs = []VMAddr{{Addrs: []string{"192.0.2.77/24"}, From: "guest", At: time.Now()}}
	r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
	asksAt(t, r.m, j, time.Minute)
	asksAt(t, r.m, j, answerAt[len(answerAt)-1]+time.Second)
	rowIs(t, j, rowWebsites, rowLook, "the web site does not answer as before the cutover: http://192.0.2.77 (leads to http://192.0.2.60/install). Open it in a browser")
	setDial(t, map[string]string{"192.0.2.77:80": "accepted"})
	asksAt(t, r.m, j, time.Hour)
	rowIs(t, j, rowWebsites, rowChecked, "the web site answers as before the cutover: http://192.0.2.77")

	// One that did not work before is not talked about.
	if _, j = webRig(t, map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60 http://192.0.2.60/": "503"}, nil); j.WebLook != nil {
		t.Fatalf("%+v", j.WebLook)
	}
}

// Where hcimig cannot ask, or nobody takes a connection on the port, the machine is not
// kept waiting for its sites, they are not called checked, and the finding stays with the
// row of the ports.
func TestWebSitesThatCannotBeAskedFor(t *testing.T) {
	r, j := webRig(t, map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60:443": "accepted"}, func(_ *Node, j *Job) { j.SourceAfter = "keep" }, site("a.example.org", 80), site("b.example.org", 443))
	goesOver(t, r, j, nil)
	rowIs(t, j, rowWebsites, rowUnknown, "hcimig could not ask the new VM for its 2 web sites. Open them in a browser")
	r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
	if j.Check.State != checkOK {
		t.Fatal(j.Check.State, j.Check.Why)
	}

	r, j = webRig(t, map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60:443": "accepted"}, nil, site("a.example.org", 80), site("b.example.org", 443))
	goesOver(t, r, j, map[string]string{"192.0.2.60:80": "accepted"})
	r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
	asksAt(t, r.m, j, time.Minute)
	rowIs(t, j, rowWebsites, rowUnknown, "1 of 2 web sites answer as before the cutover. hcimig asks for the others when their port is open")
	if j.webPause != openAgain/2 {
		t.Fatalf("the next questions wait %s", j.webPause)
	}
	asksAt(t, r.m, j, answerAt[len(answerAt)-1]+time.Second)
	rowIs(t, j, rowWebsites, rowUnknown, "1 of 2 web sites answer as before the cutover. hcimig could not ask for the others: open them in a browser")
	if j.webOpen() {
		t.Fatal("it goes on asking")
	}
}

// Two servers with an address that moves between them: the other one has it after the
// cutover, and mostly keeps it. The sites on it are asked for where they are; to give that
// address to the new VM as well would take them off the network.
func TestWebSitesOnAnAddressThatMoves(t *testing.T) {
	shop := site("shop.example.org", 443)
	shop.Addr = "192.0.2.50"
	for _, all := range []bool{false, true} { // the port is open on that address only, or on all of the machine
		before := map[string]string{"192.0.2.60:80": "accepted", "192.0.2.50:443": "accepted"}
		if all {
			before["192.0.2.60:443"] = "accepted"
		}
		r, j := webRig(t, before, func(src *Node, j *Job) {
			j.StandIns = []inventory.StandIn{{Kind: inventory.StandAddress, With: []string{"web2"}, Addrs: []string{"192.0.2.50"}}}
			src.Machine.StandIns, src.Machine.NICs[0].Addrs = j.StandIns, append(src.Machine.NICs[0].Addrs, "192.0.2.50/24")
		}, shop, site("intra.example.org", 80))
		if w := j.WebLook; w == nil || len(w.Sites) != 2 {
			t.Fatalf("%+v", w)
		}
		goesOver(t, r, j, map[string]string{"192.0.2.60:80": "accepted"})
		if l := siteAddrs(j); l != nil {
			t.Fatalf("before its system has reported: %v", l)
		}
		if all {
			j.AnswerBefore.runsAt(map[int]string{443: "web2"})
		}
		j.VMAddrs = []VMAddr{{Addrs: []string{"192.0.2.60/24"}, From: "guest", At: time.Now()}}
		r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
		asksAt(t, r.m, j, time.Minute)
		rowIs(t, j, rowWebsites, rowUnknown, "1 of 2 web sites answer as before the cutover. Not yet: shop.example.org (no answer). hcimig asks again")
		asksAt(t, r.m, j, answerAt[len(answerAt)-1]+time.Second)
		rowIs(t, j, rowWebsites, rowLook, "1 of 2 web sites answer as before the cutover. Not: shop.example.org (no answer). Open it in a browser")
		setDial(t, map[string]string{"192.0.2.60:80": "accepted", "192.0.2.50:443": "accepted"})
		asksAt(t, r.m, j, time.Hour)
		rowIs(t, j, rowWebsites, rowChecked, "all 2 web sites answer as before the cutover")
	}
}

// Of two web servers only one had the port open at a time, and now it is the other one:
// the row of the ports says so, and nobody has to open its sites in a browser.
func TestWebSitesThatRunOnTheOtherServer(t *testing.T) {
	sites := []inventory.WebSite{site("a.example.org", 443), site("b.example.org", 443)}
	for _, c := range []struct {
		what  string
		sites []inventory.WebSite
		want  string // "": no row
	}{
		{"all of them", sites, ""},
		{"some of them", append([]inventory.WebSite{site("c.example.org", 80)}, sites...), "the web site answers as before the cutover: c.example.org"},
	} {
		r, j := webRig(t, map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60:443": "accepted"}, func(src *Node, j *Job) {
			src.Machine.Listens = nil
			j.StandIns = []inventory.StandIn{standCluster}
			src.Machine.StandIns = j.StandIns
		}, c.sites...)
		func() {
			goesOver(t, r, j, map[string]string{"192.0.2.60:80": "accepted"})
			r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
			asksAt(t, r.m, j, time.Minute)
			j.AnswerBefore.runsAt(map[int]string{443: "web2"})
			asksAt(t, r.m, j, answerAt[1])
			if row := j.Check.row(rowWebsites); c.want == "" {
				if row != nil || j.webOpen() || j.Check.State != checkOK {
					t.Errorf("%s: %s, %+v", c.what, j.Check.State, row)
				}
				return
			}
			rowIs(t, j, rowWebsites, rowChecked, c.want)
		}()
	}
}

// Of the time before only what the source itself said counts: not an error while its
// services are being stopped or after it went off, and nothing once the new VM may answer.
func TestTheSourceAloneSaysHowItWas(t *testing.T) {
	bad := map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60 http://a.example.org/": "502"}
	for _, c := range []struct {
		name string
		tab  map[string]string
		mod  func(*Node, *Job)
		want string
	}{
		{"an error", bad, nil, "a.example.org 502 b.example.org 200"},
		{"its services are stopped", bad, func(_ *Node, j *Job) { j.Params = map[string]string{"stop_services": "php-fpm"} }, "b.example.org 200"},
		{"it was asleep", map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60 http://a.example.org/": "silent | 200"}, nil, "a.example.org 200 b.example.org 200"},
		{"too many at once", map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60 http://a.example.org/": "503 | 302 http://a.example.org/x"}, nil, "a.example.org 302 http://a.example.org/x b.example.org 200"},
		{"another address each time", map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60 http://a.example.org/": "302 http://a.example.org/(S(1))/ | 302 http://a.example.org/(S(2))/"}, nil, "a.example.org 302 b.example.org 200"},
		{"no answer", map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60 http://a.example.org/": siteSilent}, nil, "b.example.org 200"},
		{"nobody takes connections", map[string]string{"192.0.2.60:22": "accepted"}, nil, ""},
		{"no agent", bad, func(n *Node, j *Job) { n.Machine.Platform = "vmware" }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, j := webRig(t, c.tab, c.mod, site("a.example.org", 80), site("b.example.org", 80))
			var got []string
			if j.WebLook != nil {
				for _, s := range j.WebLook.Sites {
					if got = append(got, s.Name, strconv.Itoa(s.Was.Status)); s.Was.To != "" {
						got = append(got, s.Was.To)
					}
				}
			}
			if strings.Join(got, " ") != c.want {
				t.Fatalf("got %v, want %s", got, c.want)
			}
		})
	}
	// The new VM is about to start.
	r, j := webRig(t, map[string]string{"192.0.2.60:22": "accepted"}, nil)
	look := j.AnswerBefore
	r.m.mu.Lock()
	r.m.Jobs["web"].AnswerBetween = &AnswerLook{Addr: "192.0.2.60", How: "none"}
	r.m.mu.Unlock()
	setDial(t, map[string]string{"192.0.2.60:80": "accepted"})
	if r.m.webBefore("web", look, []inventory.WebSite{site("a.example.org", 80)}, false); j.WebLook != nil {
		t.Fatalf("an answer that the new VM can have given: %+v", j.WebLook)
	}
	// Switched off for this machine, nothing of an earlier cutover stands.
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	j.Params, j.WebLook = map[string]string{"answer_look": "off"}, &WebLook{}
	if r.m.answerBeforeStart(j); j.WebLook != nil {
		t.Fatal("the sites of an earlier cutover are kept")
	}
}

// What somebody else answers at the machine's address is not its web sites' word.
func TestWebSitesBehindAStranger(t *testing.T) {
	r, j := webRig(t, map[string]string{"192.0.2.60:22": "accepted", "192.0.2.60:80": "accepted", "192.0.2.60:443": "accepted"}, nil, site("a.example.org", 80), site("b.example.org", 443))
	j.AnswerBetween = &AnswerLook{Addr: "192.0.2.60", How: "accepted", Open: []AnswerPort{{Port: 443}}}
	goesOver(t, r, j, map[string]string{"192.0.2.60:22": "accepted", "192.0.2.60:80": "accepted", "192.0.2.60:443": "accepted"})
	r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
	asksAt(t, r.m, j, time.Minute)
	if len(webAsked) != 1 || !strings.Contains(webAsked[0], "a.example.org") {
		t.Fatalf("asked for %v", webAsked)
	}
	rowIs(t, j, rowWebsites, rowUnknown, "1 of 2 web sites answer as before")
}

// The questions end: after a day, with a person's word, and with their mark on this one
// finding; and a cutover that is refused leaves what the one before it knew.
func TestTheQuestionsForWebSitesEnd(t *testing.T) {
	bad := map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60 http://a.example.org/": "500"}
	start := func(t *testing.T) (*Manager, *Job) {
		r, j := webRig(t, map[string]string{"192.0.2.60:80": "accepted"}, nil, site("a.example.org", 80))
		goesOver(t, r, j, bad)
		r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
		asksAt(t, r.m, j, time.Minute)
		if j.Check.WaitsWeb == "" || j.Check.State != checkPending || !j.webOpen() || !r.m.checkOpen[j.ID] {
			t.Fatalf("%+v", j.Check)
		}
		return r.m, j
	}
	quiet := func(t *testing.T, m *Manager, j *Job) {
		t.Helper()
		webAsked, j.webNext = nil, time.Time{}
		if m.checkTick(); j.webAsking || len(webAsked) != 0 {
			t.Fatal("it is asked again")
		}
	}
	t.Run("a day", func(t *testing.T) {
		m, j := start(t)
		asksAt(t, m, j, checkStopAfter-time.Hour)
		if !j.webOpen() || j.webPause != openAgain {
			t.Fatalf("open %v, pause %s", j.webOpen(), j.webPause)
		}
		for i := 0; i < 6; i++ {
			asksAt(t, m, j, checkStopAfter-time.Hour)
		}
		if m.checkTick(); j.webPause != openAgainLate || j.Check.Closed {
			t.Fatalf("pause %s, closed %v", j.webPause, j.Check.Closed)
		}
		j.Check.Since = time.Now().Add(-checkStopAfter - time.Minute)
		j.Check.row(rowUp).At = j.Check.Since
		if quiet(t, m, j); j.webOpen() || !j.Check.Closed || j.Check.State != checkLook {
			t.Fatalf("open %v: %+v", j.webOpen(), j.Check)
		}
	})
	t.Run("a word", func(t *testing.T) {
		m, j := start(t)
		if err := m.checkedByPerson(j, "opened it"); err != nil || j.Check.State != checkOK || j.Check.WaitsWeb != "" {
			t.Fatalf("%v: %+v", err, j.Check)
		}
		quiet(t, m, j)
	})
	t.Run("a mark", func(t *testing.T) {
		m, j := start(t)
		asksAt(t, m, j, answerAt[len(answerAt)-1])
		j.Check.Settled = append(j.Check.Settled, PointMark{Key: rowWebsites, At: time.Now()})
		if quiet(t, m, j); j.webOpen() {
			t.Fatal("it goes on asking")
		}
	})
	t.Run("a system that took long to start", func(t *testing.T) {
		m, j := start(t)
		j.Check.Since, j.webNext = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
		j.Check.row(rowUp).At = time.Now().Add(-10 * time.Minute)
		m.webTick(j, time.Now())
		rowIs(t, j, rowWebsites, rowUnknown, "hcimig asks again") // its web server has the usual time
	})
	t.Run("a refused cutover", func(t *testing.T) {
		m, j := start(t)
		j.AnswerBefore.At = time.Now().Add(-time.Hour)
		look, back := j.WebLook, j.asItWas()
		if m.answerBeforeStart(j); j.WebLook != nil {
			t.Fatal("the new cutover begins with the answers of the last one")
		}
		if back(); j.WebLook != look {
			t.Fatal("lost")
		}
	})
}

func TestWhichWebSitesAreAskedFor(t *testing.T) {
	n := &Node{Machine: &inventory.Machine{Platform: "linux", NICs: []inventory.NIC{{Addrs: []string{"192.0.2.60/24", "127.0.0.1/8"}}},
		Listens: []inventory.Listen{{Port: 80}, {Port: 443}, {Port: 8080}}}}
	at := func(s inventory.WebSite, addr string) inventory.WebSite { s.Addr = addr; return s }
	n.Machine.WebSites = []inventory.WebSite{site("a.example.org", 443), at(site("b.example.org", 443), "192.0.2.60"), at(site("c.example.org", 443), "198.51.100.1"),
		at(site("d.example.org", 443), "127.0.0.1"), site("a b\r\nX: y", 443), site("UPPER.example.org", 443), site("e.example.org", 0), site("", 8080)}
	got := fmt.Sprint(webSitesOf(n))
	if want := fmt.Sprint([]inventory.WebSite{site("a.example.org", 443), at(site("b.example.org", 443), "192.0.2.60"), site("", 8080), site("", 80)}); got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	n.Machine.Platform = "vmware"
	n.VMRef = "vm-1"
	if l := webSitesOf(n); l != nil {
		t.Fatalf("a machine that is read from outside: %v", l)
	}
}

func TestWhatIsWorse(t *testing.T) {
	page, moved := SiteAnswer{200, ""}, SiteAnswer{302, "https://a.example.org/login"}
	for _, c := range []struct {
		was, now SiteAnswer
		worse    bool
	}{
		{page, page, false}, {page, SiteAnswer{204, ""}, false}, {page, SiteAnswer{404, ""}, true}, {page, SiteAnswer{503, ""}, true}, {page, SiteAnswer{}, true}, {page, moved, true},
		{moved, moved, false}, {moved, page, false}, {moved, SiteAnswer{301, moved.To}, false}, {moved, SiteAnswer{302, "https://a.example.org/install.php"}, true}, {moved, SiteAnswer{403, ""}, true},
		{SiteAnswer{302, ""}, moved, false}, {SiteAnswer{302, ""}, SiteAnswer{404, ""}, true},
		{SiteAnswer{401, ""}, SiteAnswer{401, ""}, false}, {SiteAnswer{403, ""}, page, false}, {SiteAnswer{404, ""}, SiteAnswer{403, ""}, false}, {SiteAnswer{401, ""}, SiteAnswer{500, ""}, true},
	} {
		if got := c.was.worse(c.now); got != c.worse {
			t.Errorf("%v, now %v: worse %v", c.was, c.now, got)
		}
	}
}

func TestOnlyTheFirstWebSitesAreNamed(t *testing.T) {
	w := &WebLook{Host: "192.0.2.60"}
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		w.Sites = append(w.Sites, SiteLook{WebSite: site(n+".example.org", 8080), Was: SiteAnswer{Status: 200}, Now: &SiteAnswer{}})
	}
	if got := siteList(w.Host, w.tally(nil).missing, nil); !strings.HasPrefix(got, "a.example.org:8080 (no answer); b.") || !strings.HasSuffix(got, "; e.example.org:8080 (no answer); and 2 more") {
		t.Fatal(got)
	}
}

// How a site is asked: by its name, whatever the address, over TLS too, as old as the
// server's may be; its certificate is not judged, and no redirect is followed.
func TestAskingForASite(t *testing.T) {
	var asked []string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sni := ""
		if r.TLS != nil {
			sni = r.TLS.ServerName
		}
		dialMu.Lock()
		asked = append(asked, r.Method+" "+r.Host+" "+sni)
		dialMu.Unlock()
		name, _, _ := net.SplitHostPort(r.Host)
		switch name {
		case "moved.example.org":
			http.Redirect(w, r, "/login;sid=1?from=%2F#x", http.StatusFound)
		case "get.example.org":
			if r.Method == "HEAD" {
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		case "bad.example.org":
			w.WriteHeader(http.StatusInternalServerError)
		case "mute.example.org":
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
		}
	})
	plain, secure, old := httptest.NewServer(h), httptest.NewTLSServer(h), httptest.NewUnstartedServer(h)
	old.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS10}
	old.StartTLS()
	for _, s := range []*httptest.Server{plain, secure, old} {
		s.Config.ErrorLog = nil
		defer s.Close()
	}
	port := func(s *httptest.Server) int { return s.Listener.Addr().(*net.TCPAddr).Port }
	for _, c := range []struct {
		name string
		srv  *httptest.Server
		tls  bool
		want string
		how  string
	}{
		{"a.example.org", plain, false, "200 ", siteAnswered},
		{"a.example.org", secure, true, "200 ", siteAnswered},
		{"a.example.org", old, true, "200 ", siteAnswered},
		{"moved.example.org", plain, false, "302 http://moved.example.org:%d/login", siteAnswered},
		{"get.example.org", plain, false, "200 ", siteAnswered},
		{"bad.example.org", secure, true, "500 ", siteAnswered},
		{"mute.example.org", plain, false, "0 ", siteSilent},
		{"a.example.org", plain, true, "0 ", siteSilent},
	} {
		s := inventory.WebSite{Name: c.name, Port: port(c.srv), TLS: c.tls}
		a, how := askSite("127.0.0.1", s, "192.0.2.60")
		if want := strings.Replace(c.want, "%d", strconv.Itoa(s.Port), 1); fmt.Sprintf("%d %s", a.Status, a.To) != want || how != c.how {
			t.Errorf("%s: %d %q %s, want %q %s", c.name, a.Status, a.To, how, want, c.how)
		}
	}
	all := strings.Join(asked, "\n")
	for _, part := range []string{fmt.Sprintf("HEAD a.example.org:%d \n", port(plain)), fmt.Sprintf("HEAD a.example.org:%d a.example.org\n", port(secure)), fmt.Sprintf("GET get.example.org:%d \n", port(plain))} {
		if !strings.Contains(all, part) {
			t.Errorf("%q was not asked:\n%s", part, all)
		}
	}
	plain.Close()
	if _, how := askSite("127.0.0.1", site("a.example.org", port(plain)), ""); how != siteClosed {
		t.Errorf("a closed port: %s", how)
	}
	for _, c := range []struct{ page, to, want string }{
		{"http://a.example.org/", "https://a.example.org:443?x=1", "https://a.example.org/"},
		{"http://a.example.org/", "//b.example.org:8080/x/../y", "http://b.example.org:8080/y"},
		{"http://a.example.org/", "", ""},
		{"http://a.example.org/", "http://[bad", ""},
	} {
		if got := leadsTo(c.page, c.to); got != c.want {
			t.Errorf("%q leads to %q, want %q", c.to, got, c.want)
		}
	}
}
