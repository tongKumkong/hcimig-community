package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// groupLater: d passes for a group that is cutting over.
func groupLater(m *Manager, g *AppGroup, d time.Duration) {
	back := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		b := t.Add(-d)
		return &b
	}
	c := g.Cut
	c.Asked = c.Asked.Add(-d)
	for id, mem := range c.Members {
		mem.CopyAsked, mem.FinalAsked = back(mem.CopyAsked), back(mem.FinalAsked)
		j := m.Jobs[id]
		j.CutoverAsked = back(j.CutoverAsked)
		for i := range j.Passes {
			j.Passes[i].Start = j.Passes[i].Start.Add(-d)
		}
	}
}

// groupOf: machines of tiers 1, 2, 3 whose last copy began that long ago and
// whose platform names what was written since.
func groupOf(f *groupFix, platform, after string, ago time.Duration) (db, app, web *Job) {
	memo := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}, Changes: []string{"52 aa/7"}}
	js := []*Job{}
	for i, n := range []string{"db", "app", "web"} {
		j := f.add(n, "shop", i+1, after, platform, "host-"+n)
		f.with(func(m *Manager) {
			j.Memo, j.Params = memo, map[string]string{"change_record": RecordTrusted}
			j.Passes = []Pass{{OK: true, Start: time.Now().Add(-ago), Seconds: 1000, Changed: 95000 << 20, Compared: 2 << 40}}
		})
		js = append(js, j)
	}
	return js[0], js[1], js[2]
}

// copied ends a machine's running ordinary copy: it wrote rate MiB/s since the
// one before.
func (f *groupFix) copied(name string, rate float64) {
	f.t.Helper()
	f.with(func(m *Manager) {
		j := m.Jobs[name]
		if j.State != "syncing" {
			f.t.Fatalf("%s is %s (%s), no copy runs", name, j.State, j.Detail)
		}
		n := len(j.Passes)
		wrote := int64(rate * j.Passes[n-1].Start.Sub(j.Passes[n-2].Start).Seconds())
		m.passDone(j, &transfer.SendResult{Memo: j.Memo, Disks: []transfer.DiskStats{{Size: 2 << 40, Blocks: 2 << 20, Written: wrote, NotRead: 2<<20 - wrote, SentBytes: wrote << 20}}}, "")
		m.groupPoke(j)
	})
}

// orders: the copies ordered from a machine's source: c an ordinary one, F the
// final one.
func (f *groupFix) orders(name string) (s string) {
	f.with(func(*Manager) {
		for _, c := range f.cmds(name, "sync") {
			s += map[bool]string{true: "F", false: "c"}[c.Final]
		}
	})
	return s
}

// A machine that had its copy early and waited for the slowest gets another
// one with the others, while every source serves; from the first final copy
// on the application is down, and no ordinary copy is made any more. Until
// 2026-12-24 the database got that copy with the web servers off.
func TestGroupCopiesEndTogetherBeforeTheFirstSourceGoesOff(t *testing.T) {
	for _, c := range []struct{ platform, after string }{{"vmware", "shutdown"}, {"hyperv", "shutdown"}, {"scp", "disconnect"}, {"linux", "keep"}, {"windows", "shutdown"}, {"nutanix", "keep"}} {
		f := newGroupFix(t)
		_, _, web := groupOf(f, c.platform, c.after, 100*time.Minute)
		if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
			t.Fatalf("%s: %d %v", c.platform, code, out["_raw"])
		}
		all := func(want string) {
			t.Helper()
			if got := fmt.Sprintf("web %s app %s db %s", f.orders("web"), f.orders("app"), f.orders("db")); got != want {
				t.Fatalf("%s: orders %s, want %s (%s)", c.platform, got, want, f.phase("shop"))
			}
		}
		all("web c app c db c")
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 2*time.Minute) })
		f.copied("web", 5)
		f.copied("app", 5)
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 40*time.Minute) })
		f.tick()
		all("web c app c db c")
		f.copied("db", 5) // the slowest: 40 minutes
		all("web cc app cc db cc")
		f.with(func(m *Manager) {
			if !strings.Contains(logOf(web), "(round 2)") {
				t.Fatalf("%s: web's record does not say why it is copied again: %q", c.platform, web.Log)
			}
			groupLater(m, m.AppGroups["shop"], 2*time.Minute)
		})
		f.copied("web", 5)
		f.copied("app", 5)
		if f.finals("web")+f.finals("app")+f.finals("db") != 0 {
			t.Fatalf("%s: a final copy before every machine was fresh", c.platform)
		}
		f.copied("db", 5)
		// All are fresh at once: tier 3 goes first, and then only final copies.
		if c.after != "keep" && c.platform != "windows" {
			all("web ccF app cc db cc")
			var cards []NetCard
			if c.after == "disconnect" {
				cards = []NetCard{{ID: "4000"}}
			}
			f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 15*time.Minute) }) // it took its time to shut down
			f.offSaid("web", cards...)
			all("web ccF app ccF db cc")
			f.offSaid("app", cards...)
		}
		all("web ccF app ccF db ccF")
	}
}

// Many machines behind few places: a round takes long for all of them, however
// short each copy is. The quiet ones are not copied again and again.
func TestQuietMachinesOfAGroupAreNotCopiedInEveryRound(t *testing.T) {
	f := newGroupFix(t)
	groupOf(f, "linux", "keep", 20*time.Hour)
	f.post("/api/app-groups/shop/cutover", "")
	rounds := 1
	for ; f.finals("web") == 0 && rounds < 9; rounds++ {
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 25*time.Minute) })
		for _, n := range []string{"web", "app", "db"} {
			busy := false
			f.with(func(m *Manager) { busy = m.Jobs[n].State == "syncing" })
			if busy {
				f.copied(n, 0.05)
			}
		}
	}
	if got := f.orders("db"); got != "ccF" {
		t.Fatalf("orders of the database: %s", got)
	}
}

// The two minutes a tier is waited for count from the start of its final
// copies, and only while they run: one that waits for a backup to end has not
// taken its moment, and the database must not be copied before it. When they
// run out the group's page says so.
func TestTierBehindWaitsForAFinalCopyThatHasNotStarted(t *testing.T) {
	f := newGroupFix(t)
	groupMomentWait = 2 * time.Minute
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	f.post("/api/app-groups/shop/cutover", "")
	if f.finals("app") != 1 || f.finals("db") != 0 {
		t.Fatalf("app %d db %d", f.finals("app"), f.finals("db"))
	}
	f.with(func(m *Manager) {
		// Refused because another program is at work; tried again by itself.
		m.passDone(app, nil, transfer.HeldText+": a backup")
		if app.RetryAt == nil {
			t.Fatalf("not the case that is meant: %s %s", app.State, app.Detail)
		}
		groupLater(m, m.AppGroups["shop"], 5*time.Minute)
	})
	f.tick()
	if f.finals("db") != 0 {
		t.Fatal("the database is copied before the application, which waits for a backup")
	}
	f.with(func(m *Manager) {
		now := time.Now().Add(-time.Second)
		app.RetryAt = &now
		m.runRetry(app)
		groupLater(m, m.AppGroups["shop"], time.Minute)
	})
	f.tick()
	if f.finals("app") != 2 || f.finals("db") != 0 {
		t.Fatalf("a minute after its second start: app %d db %d", f.finals("app"), f.finals("db"))
	}
	f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 61*time.Second) })
	f.tick()
	if f.finals("db") != 1 {
		t.Fatal("two minutes after its second start the tier behind goes on")
	}
	f.with(func(m *Manager) {
		if notes := strings.Join(m.groupCutNotes(m.AppGroups["shop"].Cut), "\n"); !strings.Contains(notes, "app: ") || !strings.Contains(notes, "can be newer than") {
			t.Fatalf("the group's page does not say that the order may be broken: %q", notes)
		}
	})
}

// lookAsked: the question whether a final copy could begin that waits for a
// machine's reader ("" none), taken from its orders.
func (f *groupFix) lookAsked(name string) (id string, off bool) {
	f.with(func(m *Manager) {
		n := m.Nodes["s-"+name]
		var rest []Command
		for _, c := range n.queue {
			if c.Cmd == CmdSourceLook && c.Options["final"] == "1" {
				id, off = c.Options["id"], c.Options["off"] == "1"
				continue
			}
			rest = append(rest, c)
		}
		n.queue = rest
	})
	return id, off
}

// Before the first source of a group goes off every reader is asked whether a
// final copy could begin: a backup that began on the database after its copy
// is waited for with everything still serving, and the group then goes on by
// itself. Until 2026-12-24 the web server was off when it was found.
func TestGroupWaitsForABackupBeforeTheFirstSourceGoesOff(t *testing.T) {
	names := []string{"web", "app", "db"}
	start := func() *groupFix {
		f := newGroupFix(t)
		for i, n := range names {
			f.add(n, "shop", 3-i, "shutdown", "vmware", "host-"+n)
		}
		f.with(func(m *Manager) {
			for _, n := range names {
				m.Nodes["s-"+n].Knows = []string{KnowsSourceLook}
			}
		})
		f.post("/api/app-groups/shop/cutover", "")
		return f
	}
	say := func(f *groupFix, name, refuses string) {
		t.Helper()
		id, off := f.lookAsked(name)
		if id == "" || !off {
			t.Fatalf("%s: its reader is not asked (%q, off first: %v)", name, id, off)
		}
		f.with(func(m *Manager) {
			m.sourceLookSaid(m.Jobs[name], &SourceLook{ID: id, On: true, State: "poweredOn", Refuses: refuses})
		})
	}
	backup := "vmware: " + transfer.HeldText + ": VM \"db\" has a snapshot that is not hcimig's"
	f := start()
	say(f, "web", "")
	say(f, "app", "")
	say(f, "db", backup)
	f.tick()
	if f.finals("web") != 0 || f.phase("shop") != "copies-before" {
		t.Fatalf("a source goes off while a backup is at work on the database: %s", f.phase("shop"))
	}
	f.with(func(m *Manager) {
		if notes := strings.Join(m.groupCutNotes(m.AppGroups["shop"].Cut), "\n"); !strings.Contains(notes, "db: another program is at work on it, so no source of the group is switched off yet") {
			t.Fatalf("the group's page: %q", notes)
		}
		for _, n := range names { // a minute later all are asked again
			mem := m.AppGroups["shop"].Cut.Members[n]
			mem.readySaid = mem.readySaid.Add(-groupReadyAgain)
		}
	})
	f.tick()
	for _, n := range names {
		say(f, n, "")
	}
	if f.finals("web") != 1 || f.finals("app") != 0 {
		t.Fatalf("the backup is over: web %d app %d, %s", f.finals("web"), f.finals("app"), f.phase("shop"))
	}
	f.with(func(m *Manager) {
		if notes := m.groupCutNotes(m.AppGroups["shop"].Cut); len(notes) != 0 {
			t.Fatalf("still said: %q", notes)
		}
	})

	// A refusal that no waiting ends: nothing is done, with the reason.
	f = start()
	say(f, "db", "vmware: VM \"db\" has snapshots (\"old\"): its base disks are stale")
	if f.phase("shop") != "not-started" || f.finals("web") != 0 {
		t.Fatalf("a machine that cannot be read: %s", f.phase("shop"))
	}

	// A backup that does not end in time.
	f = start()
	say(f, "db", backup)
	f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], groupCopiesBeforeMax+time.Minute) })
	f.tick()
	if f.phase("shop") != "not-started" || f.finals("web") != 0 {
		t.Fatalf("a backup of more than three hours: %s", f.phase("shop"))
	}

	// A reader that does not answer is not waited for longer than for any look.
	was := srcLookWait
	defer func() { srcLookWait = was }()
	srcLookWait = time.Millisecond
	f = start()
	time.Sleep(3 * time.Millisecond)
	f.tick()
	if f.finals("web") != 1 {
		t.Fatalf("no answer: %s", f.phase("shop"))
	}
}

// A Windows machine with its own agent has no platform to ask. The agent says
// whether another program is making its shadow copy: the same wait.
func TestGroupWaitsForAnotherShadowCopyOnAWindowsMachine(t *testing.T) {
	f := newGroupFix(t)
	f.add("web", "shop", 2, "shutdown", "vmware", "host-web")
	f.add("db", "shop", 1, "keep", "windows", "")
	f.with(func(m *Manager) {
		m.Nodes["s-db"].Knows = []string{KnowsFinalLook}
		m.Jobs["db"].Shadow = &ShadowNote{Mode: "writers", Volumes: []string{"C:"}, Apart: []string{"D:"}}
	})
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) {
		if q := told(m.Nodes["s-db"], CmdSourceLook); q == nil || strings.Join(q.NeedShadow, " ") != "C: D:" {
			t.Fatalf("which volumes must have a shadow copy: %+v", q)
		}
	})
	say := func(refuses string) {
		t.Helper()
		id, off := f.lookAsked("db")
		if id == "" || off || f.finals("web") != 0 {
			t.Fatalf("asked %q, off first %v, web's final copies %d", id, off, f.finals("web"))
		}
		f.with(func(m *Manager) {
			m.sourceLookSaid(m.Jobs["db"], &SourceLook{ID: id, On: true, State: "running", Refuses: refuses})
		})
	}
	say(transfer.HeldText + ": it is making its shadow copy (a backup?)")
	f.tick()
	if f.finals("web") != 0 || f.phase("shop") != "copies-before" {
		t.Fatalf("the web server goes off while the database cannot be copied: %s", f.phase("shop"))
	}
	f.with(func(m *Manager) {
		if m.Nodes["s-db"].Power != "" {
			t.Errorf("no platform said that it is %s", m.Nodes["s-db"].Power)
		}
		mem := m.AppGroups["shop"].Cut.Members["db"]
		mem.readySaid = mem.readySaid.Add(-groupReadyAgain)
	})
	f.tick()
	say("")
	if f.finals("web") != 1 {
		t.Fatalf("the other program is through: %s", f.phase("shop"))
	}
}

// What a machine's own cutover is refused for until a person has decided is
// named before the first source goes off: at the start, and when one of the
// copies before the final ones finds it out. Until 2026-12-24 the machine was
// refused when its turn came, and the group was held with the web server off.
func TestGroupNamesAMachineThatNeedsAWordBeforeTheFirstSourceGoesOff(t *testing.T) {
	start := func() (f *groupFix, db *Job) {
		f = newGroupFix(t)
		db, _, _ = groupOf(f, "vmware", "shutdown", 100*time.Minute)
		f.with(func(m *Manager) { m.Nodes["s-db"].Machine.Platform, db.SourceAfter = "windows", "keep" })
		return f, db
	}
	live := &ShadowNote{Live: []string{"D: (there is no room for one)"}}
	f, db := start()
	f.with(func(m *Manager) { m.liveSaid(db, live) })
	code, out := f.post("/api/app-groups/shop/cutover", "")
	if raw := fmt.Sprint(out["_raw"]); code != 409 || !strings.Contains(raw, "D: (there is no room for one)") || f.orders("web")+f.orders("db") != "" {
		t.Fatalf("started with a volume that was read without a shadow copy: %d %s", code, raw)
	}
	f.with(func(m *Manager) {
		if err := m.acceptLive(db, "yes"); err != nil {
			t.Fatal(err)
		}
	})
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("a person has accepted it: %d %v", code, out["_raw"])
	}

	for what, found := range map[string]func(*Manager, *Job){
		"without a shadow copy":    func(m *Manager, j *Job) { m.liveSaid(j, live) },
		"source could not be read": func(m *Manager, j *Job) { j.Unreadable = &UnreadableNote{Bytes: 4096} },
	} {
		f, db := start()
		if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
			t.Fatalf("%s: %d %v", what, code, out["_raw"])
		}
		f.copied("db", 5)
		f.with(func(m *Manager) { found(m, db) })
		f.copied("app", 5)
		f.copied("web", 5)
		f.with(func(m *Manager) {
			c := m.AppGroups["shop"].Cut
			if c.Phase != "not-started" || !strings.HasPrefix(c.Why, "on db: ") || !strings.Contains(c.Why, what) {
				t.Errorf("%s: %s, %q", what, c.Phase, c.Why)
			}
		})
		if f.orders("web")+f.orders("app")+f.orders("db") != "ccc" {
			t.Errorf("%s: a final copy was ordered: web %s, app %s, db %s", what, f.orders("web"), f.orders("app"), f.orders("db"))
		}
	}
}

// heldGroup: a group whose copies before its cutover run, and whose readers can
// be asked whether a final copy could begin. all checks the copies ordered so
// far; answer has readers that are asked say yes, and the database's what is
// given, a minute after their last answer.
func heldGroup(t *testing.T) (f *groupFix, all func(want string), answer func(db string, who ...string)) {
	f = newGroupFix(t)
	groupOf(f, "vmware", "shutdown", 100*time.Minute)
	f.with(func(m *Manager) {
		for _, n := range []string{"web", "app", "db"} {
			m.Nodes["s-"+n].Knows = []string{KnowsSourceLook}
		}
	})
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 2*time.Minute) })
	all = func(want string) {
		t.Helper()
		if got := fmt.Sprintf("web %s app %s db %s", f.orders("web"), f.orders("app"), f.orders("db")); got != want {
			t.Fatalf("orders %s, want %s (%s)", got, want, f.phase("shop"))
		}
	}
	answer = func(db string, who ...string) {
		t.Helper()
		f.with(func(m *Manager) {
			for _, mem := range m.AppGroups["shop"].Cut.Members {
				if !mem.readySaid.IsZero() {
					mem.readySaid = mem.readySaid.Add(-groupReadyAgain)
				}
			}
		})
		f.tick()
		for _, n := range who {
			id, _ := f.lookAsked(n)
			if id == "" {
				t.Fatalf("%s: its reader is not asked", n)
			}
			why := map[bool]string{true: db}[n == "db"]
			f.with(func(m *Manager) {
				m.sourceLookSaid(m.Jobs[n], &SourceLook{ID: id, On: true, State: "poweredOn", Refuses: why})
			})
		}
	}
	return f, all, answer
}

const backupOnDB = "vmware: " + transfer.HeldText + ": VM \"db\" has a snapshot that is not hcimig's"

// While a group waits for a backup nothing is copied: a copy of the machine it
// is at work on would be refused, and the others would have had all their rounds
// by the time it ends. Then every machine is copied again, and the first source
// goes off.
func TestAGroupMakesNoRoundsWhileItWaitsForABackup(t *testing.T) {
	f, all, answer := heldGroup(t)
	for _, n := range []string{"web", "app", "db"} {
		f.copied(n, 5)
	}
	answer(backupOnDB, "web", "app", "db")
	for i := 0; i < 4; i++ {
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 30*time.Minute) })
		answer(backupOnDB, "web", "app", "db")
		all("web c app c db c")
	}
	answer("", "web", "app", "db")
	all("web cc app cc db cc")
	for _, n := range []string{"web", "app", "db"} {
		f.copied(n, 5)
	}
	all("web ccF app cc db cc")
}

// A backup that is at work on a machine when its copy before the group's cutover
// is to begin is the same wait. Left to the copy's own tries the group was held
// for a person after half an hour, and went on up to an hour after the backup.
func TestAGroupsCopyThatMeetsABackupIsTheSameWait(t *testing.T) {
	f, all, answer := heldGroup(t)
	refused := func() (state string) {
		f.with(func(m *Manager) {
			db := m.Jobs["db"]
			m.passDone(db, nil, backupOnDB)
			m.groupPoke(db)
			state = db.State
		})
		return state
	}
	refused()
	f.copied("app", 5)
	for i := 0; i < 2; i++ {
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 20*time.Minute) })
		answer(backupOnDB, "db")
	}
	all("web c app c db c")
	f.with(func(m *Manager) {
		c := m.AppGroups["shop"].Cut
		if notes := strings.Join(m.groupCutNotes(c), "\n"); c.Hold != nil || !strings.Contains(notes, "db: "+groupHeldText) || strings.Contains(notes, "failed") {
			t.Fatalf("hold %+v, notes %q", c.Hold, notes)
		}
	})
	answer("", "db") // the web server's copy still runs
	all("web c app c db cc")
	f.copied("db", 5)
	f.copied("web", 5)
	all("web cc app cc db cc")

	// A reader that sees nothing of a program its copies meet: after some of
	// them the copy waits as any other does.
	f, _, _ = heldGroup(t)
	for i := 0; i < groupHeldCopies; i++ {
		if s := refused(); s != "synced" {
			t.Fatalf("refused %d times: %s", i+1, s)
		}
		f.with(func(m *Manager) {
			now, mem := time.Now(), m.AppGroups["shop"].Cut.Members["db"]
			mem.CopyAsked, mem.Held, m.Jobs["db"].State = &now, "", "syncing"
		})
	}
	if s := refused(); s != "failed" {
		t.Fatalf("refused each time: %s", s)
	}
}

// A wave's plan reached the group without a word about it: the person who
// planned heard at night that it was not started.
func TestAWavePlansNoGroupThatWaitsForAWord(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "windows", "")
	f.add("web", "shop", 2, "keep", "linux", "")
	if code, out := f.post("/api/waves", `{"name":"night"}`); code != 200 {
		t.Fatal(out["_raw"])
	}
	for _, id := range []string{"db", "web"} {
		if err := f.m.Action(id, "set-wave", "night"); err != nil {
			t.Fatal(err)
		}
	}
	f.with(func(m *Manager) { m.liveSaid(db, &ShadowNote{Live: []string{"D: (there is no room for one)"}}) })
	plan := func() (planned bool, raw string) {
		code, out := f.post("/api/waves/night/plan-cutover", `{"at":"`+time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339)+`"}`)
		if raw = fmt.Sprint(out["_raw"]); code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
		f.with(func(m *Manager) { planned = m.AppGroups["shop"].Plan != nil })
		return planned, raw
	}
	if planned, raw := plan(); planned || strings.Count(raw, "db waits for a person: ") != 2 || !strings.Contains(raw, "D: (there is no room for one)") {
		t.Fatalf("planned %v, with a volume that was read without a shadow copy: %s", planned, raw)
	}
	f.with(func(m *Manager) {
		if err := m.acceptLive(db, "yes"); err != nil {
			t.Fatal(err)
		}
	})
	if planned, raw := plan(); !planned {
		t.Fatalf("a person has accepted it: %s", raw)
	}
}
