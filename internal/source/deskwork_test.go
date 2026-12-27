package source

import (
	"fmt"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func namesOf(l []inventory.ByHand) (out []string) {
	for _, h := range l {
		out = append(out, h.What)
	}
	return out
}

// A program that is at work in somebody's session day and night is named, whatever it is
// called: by the processor it uses, or by the machine it talks with. What people have
// open besides is not.
func TestDeskProgramsAtWork(t *testing.T) {
	start := time.Date(2026, 1, 5, 6, 0, 0, 0, time.UTC)
	// p is a program as each look finds it: percent of one processor, and how it is.
	type p struct {
		percent float64
		deskProgram
	}
	first := func(name string, percent float64, more func(d *deskProgram)) p {
		d := deskProgram{name: name, session: 1, first: true}
		if more != nil {
			more(&d)
		}
		return p{percent, d}
	}
	all := []p{
		first("control", 1.5, nil),
		first("link", 0.2, func(d *deskProgram) { d.to = []string{"192.0.2.10"} }),
		first("orders", 0.02, func(d *deskProgram) { d.to = []string{"192.0.2.20"} }), // left open, nobody works with it
		first("tray", 0.2, nil),
		first("chat", 3, func(d *deskProgram) { d.away = true }),
		first("admin", 2, func(d *deskProgram) { d.first = false }), // somebody who signed in later
	}
	look := func(n int, but func(n int, d *deskProgram, used *time.Duration)) (out []deskProgram) {
		for i, x := range all {
			d := x.deskProgram
			d.pid, d.start = uint32(100+i), 1
			d.cpu = time.Duration(float64(n) * float64(deskEvery) * x.percent / 100)
			if but != nil {
				but(n, &d, &d.cpu)
			}
			out = append(out, d)
		}
		return append(out,
			deskProgram{name: "erp", pid: 90, start: 1, session: 1, first: true, cpu: time.Duration(n) * time.Minute},
			deskProgram{name: "erp", pid: 91, start: 1, session: 2, first: true, cpu: time.Duration(n) * time.Minute}) // on the desks of two
	}
	run := func(looks int, but func(n int, d *deskProgram, used *time.Duration)) (*deskWork, time.Time) {
		w, at := &deskWork{}, start
		for n := 0; n <= looks; n++ {
			w.take(at, look(n, but))
			at = at.Add(deskEvery)
		}
		return w, at
	}
	day := int(deskLong / deskEvery)
	w, now := run(day-1, nil)
	if got := w.list(now); len(got) != 0 {
		t.Errorf("before a day is over: %+v", got)
	}
	w, now = run(day, nil)
	want := []inventory.ByHand{
		{What: "a program in somebody's session (control)", Fix: ownService, Desk: "control"},
		{What: "a program in somebody's session (link, connected to 192.0.2.10)", Fix: ownService, Desk: "link"}}
	if got := w.list(now); !reflect.DeepEqual(got, want) {
		t.Errorf("after a day:\n%+v\nwant\n%+v", got, want)
	}

	// It has a pause: the day begins anew. One that a person stops for a moment is started
	// with another process number, and goes on.
	pause := func(n int, d *deskProgram, used *time.Duration) {
		if d.name == "control" && n > day/2 {
			*used -= time.Duration(float64(deskEvery) * 1.5 / 100)
		}
		if d.name == "link" && n > day/2 {
			d.pid, d.start, *used = 777, 2, *used-time.Duration(float64(day/2)*float64(deskEvery)*0.2/100)
		}
	}
	w, now = run(day, pause)
	if got := namesOf(w.list(now)); !reflect.DeepEqual(got, []string{want[1].What}) {
		t.Errorf("with a pause: %q", got)
	}
	// It ends: it is named for an hour more (somebody closed it for the cutover), and then
	// no more.
	w, now = run(day, nil)
	w.take(now, nil)
	if got := namesOf(w.list(now)); len(got) != 2 {
		t.Errorf("closed a moment ago: %q", got)
	}
	if got := namesOf(w.list(now.Add(2 * time.Hour))); len(got) != 0 {
		t.Errorf("closed long ago: %q", got)
	}
	// The machine stood still for a night: nothing is known of that time.
	w, now = run(day/2, nil)
	for n := day/2 + 1; n <= day; n++ {
		w.take(now.Add(9*time.Hour), look(n, nil))
		now = now.Add(deskEvery)
	}
	if got := w.list(now.Add(9 * time.Hour)); len(got) != 0 {
		t.Errorf("after a night without a look: %+v", got)
	}
	// A message to the internet now and then makes no chat of it; a connection to there at
	// most looks does.
	w, now = run(day, func(n int, d *deskProgram, _ *time.Duration) { d.away = d.away || n%20 == 7 })
	if got := namesOf(w.list(now)); len(got) != 2 {
		t.Errorf("with a message now and then: %q", got)
	}
}

// One that a file in a Startup folder starts is known at once, by how long it has run:
// a data logger may use next to nothing.
func TestDeskProgramsOfTheStartupFolder(t *testing.T) {
	now := time.Date(2026, 1, 5, 6, 0, 0, 0, time.UTC)
	w := &deskWork{}
	w.take(now, []deskProgram{
		{name: "scale", pid: 1, session: 1, startup: true, age: deskLong},
		{name: "new", pid: 2, session: 1, startup: true, age: time.Hour},
		{name: "opened", pid: 3, session: 1, age: 90 * time.Hour},
		{name: "remote", pid: 4, session: 1, startup: true, age: 90 * time.Hour, away: true},
	})
	if got, want := namesOf(w.list(now)), []string{"a program in somebody's session (scale)"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	files := []string{"\\scale.exe\n", startupText("Labels.lnk", utf16le(`L`+"\x00"+`C:\Plant\Labels.exe`)), startupText("go.cmd", []byte("start \"\" \"c:\\Hall 2\\HMI.EXE\" /run\r\n"))}
	for exe, want := range map[string]bool{"scale": true, "labels": true, "Hmi": true, "abels": false, "plant": false, "cale": false} {
		if got := startedFrom(files, exe); got != want {
			t.Errorf("%s: %v", exe, got)
		}
	}
}

// On a PC a program with a port open is named when another machine uses it.
func TestDeskProgramsThatOthersUse(t *testing.T) {
	now := time.Date(2026, 1, 5, 6, 0, 0, 0, time.UTC)
	w := &deskWork{}
	w.take(now, []deskProgram{{name: "httpd", pid: 1, session: 1, asked: true}, {name: "sync", pid: 2, session: 1, asked: true, away: true}, {name: "tool", pid: 3, session: 1}})
	w.take(now.Add(deskEvery), []deskProgram{{name: "httpd", pid: 1, session: 1}, {name: "tool", pid: 3, session: 1}})
	for name, want := range map[string]bool{"HTTPD": true, "sync": false, "tool": false, "other": false} {
		if got := w.asked(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := w.list(now.Add(deskEvery)); len(got) != 0 { // its port is what names it
		t.Errorf("%+v", got)
	}
}

func TestOfThisSite(t *testing.T) {
	in := ofSite([]netip.Prefix{netip.MustParsePrefix("198.51.100.7/24"), netip.MustParsePrefix("2001:db8:1::5/64")})
	for a, want := range map[string]bool{"10.1.2.3": true, "192.168.7.7": true, "198.51.100.200": true, "198.51.101.1": false, "203.0.113.9": false,
		"fd00::1": true, "fe80::1": true, "2001:db8:1::9": true, "2001:db8:2::9": false, "::ffff:10.0.0.1": true} {
		if got := in(netip.MustParseAddr(a)); got != want {
			t.Error(fmt.Sprint(a, ": ", got))
		}
	}
}
