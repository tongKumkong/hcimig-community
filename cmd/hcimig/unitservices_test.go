package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// unitHost is a made-up machine with systemd: its units, and what systemctl
// would say and do.
type unitHost struct {
	units map[string]map[string]string
	calls []string
	fail  map[string]string // command -> what it says when it fails
	old   bool              // it does not know a property that it is asked for, says the others and ends with 1
}

func (u *unitHost) add(name, state string, props ...string) {
	if u.units == nil {
		u.units = map[string]map[string]string{}
	}
	p := map[string]string{"Id": name, "LoadState": "loaded", "ActiveState": state, "Result": "success", "CanStart": "yes", "Transient": "no"}
	for _, x := range props {
		k, v, _ := strings.Cut(x, "=")
		p[k] = v
	}
	u.units[name] = p
}

func (u *unitHost) run(limit time.Duration, name string, args ...string) (string, int, error) {
	cmd := name + " " + strings.Join(args, " ")
	if args[0] == "show" {
		n := args[len(args)-1]
		p := u.units[n]
		if p == nil {
			return "Id=" + n + "\nLoadState=not-found\nActiveState=inactive\n", 0, nil
		}
		var b strings.Builder
		for k, v := range p {
			fmt.Fprintf(&b, "%s=%s\n", k, v)
		}
		if u.old {
			return b.String(), 1, errors.New("exit status 1")
		}
		return b.String(), 0, nil
	}
	u.calls = append(u.calls, cmd)
	if say, ok := u.fail[cmd]; ok {
		return say, 1, errors.New("exit status 1")
	}
	switch args[0] {
	case "stop":
		u.stop(args[1])
	case "start":
		u.units[args[1]]["ActiveState"] = "active"
	case "is-system-running":
		return u.units["system"]["ActiveState"] + "\n", 0, nil
	}
	return "", 0, nil
}

// stop: what systemd takes down with a unit (unit-dependency-atom.c,
// UNIT_ATOM_PROPAGATE_STOP).
func (u *unitHost) stop(n string) {
	p := u.units[n]
	if p == nil || p["ActiveState"] == "inactive" {
		return
	}
	p["ActiveState"] = "inactive"
	for _, k := range []string{"RequiredBy", "RequisiteOf", "BoundBy", "ConsistsOf", "PropagatesStopTo"} {
		for _, d := range strings.Fields(p[k]) {
			u.stop(d)
		}
	}
}

func (u *unitHost) up() (up []string) {
	for n, p := range u.units {
		if p["ActiveState"] == "active" && strings.HasSuffix(n, ".service") {
			up = append(up, n)
		}
	}
	sort.Strings(up)
	return up
}

func (u *unitHost) control(t *testing.T, note *[]string) linuxServices {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "run/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	return linuxServices{root: root, run: u.run, note: func(s string) { *note = append(*note, s) }}
}

// A service of any product, by the name a person types: what goes down with
// it is stopped before it in the right order and written down, what would
// start it again (a socket, a timer) before all of it, and everything comes
// back.
func TestUnitsStoppedAndStarted(t *testing.T) {
	var note []string
	u := &unitHost{}
	u.add("system", "running")
	u.add("DmServiceDMSERVER.service", "active", "RequiredBy=erp.service idle.service", "RequisiteOf=report.service", "BoundBy=", "ConsistsOf=dmap.service", "TriggeredBy=dm.socket dm-backup.timer", "WantedBy=multi-user.target")
	u.add("erp.service", "active", "RequiredBy=portal.service multi-user.target")
	u.add("portal.service", "active")
	u.add("multi-user.target", "active")
	u.add("idle.service", "inactive")
	u.add("report.service", "active")
	u.add("dmap.service", "active")
	u.add("dm.socket", "active")
	u.add("dm-backup.timer", "inactive")
	ran := u.up()
	ctl := u.control(t, &note)
	st := &memStore{}
	got, err := stopServicesFor(svcLog(), ctl, st, "job1", []string{"DmServiceDMSERVER"}, time.Minute, nil)
	want := []string{"dm.socket", "portal.service", "erp.service", "report.service", "dmap.service", "DmServiceDMSERVER.service"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("stopped %v, want %v (%v)", got, want, err)
	}
	u.calls = nil
	word := startServicesBack(svcLog(), ctl, st, "job1", "the cutover did not happen")
	var starts []string
	for _, c := range u.calls {
		if strings.HasPrefix(c, "systemctl start ") {
			starts = append(starts, strings.TrimPrefix(c, "systemctl start "))
		}
	}
	if word == nil || len(word.Failed) != 0 || !reflect.DeepEqual(starts, []string{"dm.socket", "DmServiceDMSERVER.service", "dmap.service", "report.service", "erp.service", "portal.service"}) {
		t.Errorf("started %v, word %+v", starts, word)
	}
	if up := u.up(); !reflect.DeepEqual(up, ran) {
		t.Errorf("runs now %v, ran before %v", up, ran)
	}
	if st.rec != nil || len(note) != 0 {
		t.Fatalf("record %+v, notes %v", st.rec, note)
	}
}

// The systemctl of RHEL 7 ends with 1 for a property that came later, and has said all the
// others: the services are stopped, and come back. One that says nothing of the unit is
// still a failure.
func TestUnitsOfASystemdThatDoesNotKnowAll(t *testing.T) {
	var note []string
	u := &unitHost{old: true}
	u.add("system", "running")
	u.add("db.service", "active", "RequiredBy=erp.service", "TriggeredBy=db.socket")
	u.add("erp.service", "active")
	u.add("db.socket", "active")
	ctl, st := u.control(t, &note), &memStore{}
	got, err := stopServicesFor(svcLog(), ctl, st, "job1", []string{"db"}, time.Minute, nil)
	if want := []string{"db.socket", "erp.service", "db.service"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("stopped %v, want %v (%v)", got, want, err)
	}
	if word := startServicesBack(svcLog(), ctl, st, "job1", "the cutover did not happen"); word == nil || len(word.Failed) != 0 || len(u.up()) != 2 {
		t.Errorf("runs now %v, word %+v", u.up(), word)
	}
	for _, c := range []struct {
		say  string
		code int
	}{{"Failed to get D-Bus connection: Operation not permitted", 1}, {"Id=db.service\nActiveState=active\n", -1}} {
		ctl.run = func(time.Duration, string, ...string) (string, int, error) {
			return c.say, c.code, errors.New("no answer")
		}
		if s, err := ctl.Look("db"); err == nil || !strings.Contains(err.Error(), "systemctl show: no answer") {
			t.Errorf("%q, %d: %+v, %v", c.say, c.code, s, err)
		}
	}
}

// What must not be stopped, or could not be started again, is refused
// before anything is done.
func TestUnitsNotStopped(t *testing.T) {
	var note []string
	for _, c := range []struct{ name, say string }{
		{"iscsid", "data.mount needs it"},
		{"broker", "stopping it would stop dbus.service"},
		{"hcimig-agent", "stopping it would stop hcimig-agent.service"},
		{"once", "could not start it again"},
		{"masked", "could not start it again"},
		{"auditd", "does not let auditd.service be stopped by hand"},
		{"log", "does not let auditd.service be stopped by hand"},
		{"docker-1234.scope", "not a service"},
		{"multi-user.target", "not a service"},
		{"no such", "is not a service's name"},
		{"-x", "is not a service's name"},
		{"nope", "no service called"},
	} {
		u := &unitHost{}
		u.add("iscsid.service", "active", "RequiredBy=data.mount")
		u.add("data.mount", "active")
		u.add("broker.service", "active", "BoundBy=dbus.service")
		u.add("dbus.service", "active")
		u.add("hcimig-agent.service", "active")
		u.add("once.service", "active", "Transient=yes")
		u.add("masked.service", "active", "LoadState=masked", "CanStart=no")
		u.add("auditd.service", "active", "CanStop=no")
		u.add("log.service", "active", "RequiredBy=auditd.service")
		st := &memStore{}
		_, err := stopServicesFor(svcLog(), u.control(t, &note), st, "job1", []string{c.name}, time.Minute, nil)
		if err == nil || !strings.Contains(err.Error(), c.say) || len(u.calls) != 0 || st.rec != nil {
			t.Errorf("%s: error %v, calls %v, record %+v", c.name, err, u.calls, st.rec)
		}
	}
}

// A service that had to be ended by force: said, and the copy goes on. One
// that runs again right after its stop: the final copy is not made.
func TestUnitStopAsItEnded(t *testing.T) {
	var note []string
	u := &unitHost{}
	u.add("system", "running")
	u.add("db.service", "active", "Result=timeout")
	ctl := u.control(t, &note)
	if err := ctl.Stop("db", time.Minute); err != nil || len(note) != 1 || !strings.Contains(note[0], "ended by force") {
		t.Fatalf("error %v, notes %v", err, note)
	}
	again := &unitHost{}
	again.add("system", "running")
	again.add("ha.service", "active")
	ctl2 := again.control(t, &note)
	ctl2.run = func(limit time.Duration, name string, args ...string) (string, int, error) {
		out, code, err := again.run(limit, name, args...)
		again.units["ha.service"]["ActiveState"] = "active"
		return out, code, err
	}
	if err := ctl2.Stop("ha", time.Minute); err == nil || !strings.Contains(err.Error(), "something starts it") {
		t.Fatalf("error %v", err)
	}
	// Nothing is started into a machine that goes down: the record keeps it.
	u.units["system"]["ActiveState"] = "stopping"
	if err := ctl.Start("db", time.Minute); err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("error %v", err)
	}
}

// A newer systemctl writes a name with a backslash in quotes.
func TestUnitListRead(t *testing.T) {
	got := unitList(`a.service "sys\\x2dtem.service" $'b\\x2dc.service'`)
	if !reflect.DeepEqual(got, []string{"a.service", `sys\x2dtem.service`, `b\x2dc.service`}) {
		t.Fatal(got)
	}
}

// Without systemd: real scripts, run as they are. One whose "status" is
// worth nothing is stopped, and started again all the same.
func TestInitScriptsStoppedAndStarted(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "etc/init.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	trail := filepath.Join(root, "trail")
	script := func(name, status string) {
		// $LC_ALL: the locale a daemon would be given; the machine's own scripts
		// set theirs only where there is none.
		body := "#!/bin/sh\ncase $1 in\nstart) echo start " + name + " $LC_ALL >>" + trail + "; touch " + root + "/" + name + ".up; sleep 30 & ;;\nstop) echo stop " + name + " >>" + trail + "; rm -f " + root + "/" + name + ".up ;;\nstatus) " + status + " ;;\nesac\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(root, name+".up"), nil, 0o644)
	}
	script("goodd", "test -f "+root+"/goodd.up || exit 3")
	script("dumbd", "exit 0")
	script("downd", "exit 3")
	var note []string
	ctl := linuxServices{root: root, run: runSystem, note: func(s string) { note = append(note, s) }}
	st := &memStore{}
	got, err := stopServicesFor(svcLog(), ctl, st, "job1", []string{"goodd", "dumbd.service", "downd"}, time.Minute, nil)
	if err != nil || !reflect.DeepEqual(got, []string{"goodd", "dumbd"}) {
		t.Fatalf("stopped %v, %v", got, err)
	}
	if len(note) != 1 || !strings.Contains(note[0], "dumbd") {
		t.Fatalf("notes %v", note)
	}
	t0 := time.Now()
	word := startServicesBack(svcLog(), ctl, st, "job1", "the cutover did not happen")
	if word == nil || !reflect.DeepEqual(word.Started, []string{"dumbd", "goodd"}) || word.Failed != nil {
		t.Fatalf("%+v", word)
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("waited %s for a daemon that holds on to the output", d)
	}
	b, _ := os.ReadFile(trail)
	if string(b) != "stop goodd\nstop dumbd\nstart dumbd\nstart goodd\n" {
		t.Fatalf("what ran:\n%s", b)
	}
}
