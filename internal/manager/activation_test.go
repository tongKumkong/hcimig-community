package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// activationRig: a Windows that is cut over; its system reports.
func activationRig(t *testing.T, roles ...inventory.Role) (*checkRig, *Job) {
	t.Helper()
	r := newCheckRig(t)
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	r.source("src-a", "192.0.2.60", true, "Windows Server 2019 Standard")
	j := r.cut(t, "a", lookPlaced, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		if roles != nil {
			j.GuestRoles = &GuestRoles{Roles: roles, At: time.Now()}
		}
		r.m.lookBefore(j)
	})
	r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
	at := j.newFrom()
	j.NewLook.FirstAt = &at // it was heard before
	return r, j
}

// hearLicence: the new Windows says so long after the start what its licence service says.
// m.mu held.
func hearLicence(m *Manager, j *Job, after time.Duration, state, why, key string) time.Duration {
	in := &toolsReportIn{Activation: &inventory.Activation{State: state, Why: why, Key: key}}
	now := j.newFrom().Add(after)
	m.mu.Unlock()
	defer m.mu.Lock()
	again, _ := m.lookSaid(j.ID, in, now)
	return again
}

// A Windows that lost its activation runs on, and nobody hears of it on the night of the
// move. It says so itself; what a person has to do depends on the kind of its key, and the
// row goes when it is done.
func TestAWindowsThatIsNoLongerActivated(t *testing.T) {
	const on, off, moved = inventory.Activated, inventory.NotActivated, "0xC004F00F"
	for name, c := range map[string]struct {
		key, state, why string
		after           time.Duration
		text            string // "": nobody has anything to do
		again           time.Duration
	}{
		"activated by a server":        {"Volume:GVLK", on, "", time.Minute, "", 0},
		"activated so far":             {"Volume:MAK", on, "", time.Minute, "", activationAgain},
		"activated":                    {"Volume:MAK", on, "", licenceSure, "", 0},
		"never activated":              {"Retail", off, "0xC004F034", time.Minute, "", 0},
		"one key for many machines":    {"Volume:MAK", off, moved, time.Minute, "its Windows is no longer activated (0xC004F00F): to its licence the new VM is another machine. Run \"slmgr /ato\" on the new VM", activationAgain},
		"with some days left":          {"Retail", off, "0x4004F00D", time.Minute, "its Windows is no longer activated (0x4004F00D): ", activationAgain},
		"a maker's copy":               {"OEM:COA", off, moved, time.Minute, "its licence came with the old machine (OEM) and stays with that. Put in the key of another licence", activationAgain},
		"a server nobody knew of":      {"Volume:CSVLK", off, moved, time.Minute, "its Windows is not activated, so it activates no other PC. Run \"slmgr /ato\" on the new VM", activationAgain},
		"asks a server by itself":      {"Volume:GVLK", off, moved, 2 * time.Hour, "", activationAgain},
		"has no answer from it":        {"Volume:GVLK", off, moved, kmsTries, "and has had no answer since the new VM started. Run \"slmgr /ato\" on the new VM: its answer says what is in the way", activationAgain},
		"activated by a Hyper-V host":  {"VT:IA", on, "", time.Minute, "good only on a Hyper-V host (AVMA), and does not stay activated here", activationAgain},
		"says nothing that is known":   {"Retail", "?", "", time.Minute, "", 0},
		"its licence service is slow":  {"", inventory.ActivationAsked, "", time.Minute, "", openAgain},
		"its licence service is stuck": {"", inventory.ActivationAsked, "", licenceSlow, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			r, j := activationRig(t)
			if again := hearLicence(r.m, j, c.after, c.state, c.why, c.key); again != c.again || (again == 0) == j.lookOpen() {
				t.Errorf("%s: again %s, want %s; open %v", name, again, c.again, j.lookOpen())
			}
			row := j.Check.row(rowActivation)
			if c.text == "" {
				if row != nil || j.Check.State != checkOK {
					t.Fatalf("%+v, %s", row, j.Check.State)
				}
				return
			}
			if row == nil {
				t.Fatalf("%s: no row", name)
			}
			rowIs(t, j, rowActivation, rowLook, c.text)
			if j.Check.State != checkLook || !j.Check.wayOnly() {
				t.Fatalf("%s, up: %v", j.Check.State, j.Check.wayOnly())
			}
			// Said once, and gone when it is done.
			n := len(j.Log)
			hearLicence(r.m, j, c.after+activationAgain, c.state, c.why, c.key)
			if len(j.Log) != n {
				t.Fatalf("said again: %q", j.Log[n:])
			}
			// The new key is in, and not activated: the page does not ask for it any more, and says
			// what is next (the lab, 2026-12-27).
			next := c.text
			if strings.HasPrefix(c.key, "OEM") || c.key == inventory.KeyFromHost {
				next = "its Windows has another product key now, and is not activated with it yet (0xC004F014). Run \"slmgr /ato\" on the new VM"
			}
			for i := 0; i < 2; i++ {
				hearLicence(r.m, j, c.after+time.Hour, off, "0xC004F014", "Volume:MAK")
				rowIs(t, j, rowActivation, rowLook, next)
				if !j.lookOpen() || j.Check.State != checkLook {
					t.Fatalf("half done: %s, open %v", j.Check.State, j.lookOpen())
				}
			}
			if again := hearLicence(r.m, j, c.after+2*time.Hour, on, "", "Volume:MAK"); again != 0 || j.lookOpen() {
				t.Fatalf("done, and asked for again in %s", again)
			}
			rowIs(t, j, rowActivation, rowChecked, "its Windows is activated")
			if j.Check.State != checkOK {
				t.Fatal(j.Check.State, j.Check.Why)
			}
		})
	}
	// A key that asks a server of the site takes the place of one that is good on a Hyper-V host
	// only, whatever the reason that Windows gives; the same maker's key is no other one.
	for _, why := range []string{"0xC004F056", moved} {
		r, j := activationRig(t)
		hearLicence(r.m, j, time.Minute, off, why, inventory.KeyFromHost)
		hearLicence(r.m, j, 20*time.Minute, off, why, inventory.KeyKMSClient)
		rowIs(t, j, rowActivation, rowLook, "its Windows has another product key now, and is not activated with it yet ("+why+")")
	}
	// Before that the report names a maker's copy by what its disks say: not a second time.
	r, j := activationRig(t)
	j.LookSaid = []string{inventory.NoteOEM}
	if _, notes := openKeys(r.m, j); !contains(notes, "licence.oem") {
		t.Errorf("a maker's copy that said nothing: %v", notes)
	}
	hearLicence(r.m, j, time.Minute, off, moved, "OEM:SLP")
	if _, notes := openKeys(r.m, j); contains(notes, "licence.oem") {
		t.Errorf("said twice: %v", notes)
	}
}

// An activation server: said before the cutover with what to do after it, and nothing to
// arrange before. Then its own word decides, whatever the reason, and the report asks a
// person only where the new VM said nothing.
func TestAnActivationServer(t *testing.T) {
	kms := inventory.GuestFacts{ProductType: "ServerNT", Licences: map[string]string{"sppsvc": inventory.LicenceKMS}}.Roles()
	m, _ := testManager(t)
	j, src := agentRig(t, m, inventory.Machine{Roles: kms}, Job{SourceAfter: "shutdown"})
	m.mu.Lock()
	const line = "this machine activates Windows and Office on other PCs (KMS, service sppsvc). Its own activation is bound to the old hardware, and without it the new VM activates nobody. After the cutover, run \"slmgr /ato\" on the new VM"
	if preflightLines(j, line) != 1 {
		t.Errorf("the check before starting:\n%s", strings.Join(j.Log, "\n"))
	}
	if r := dialogRow(m.cutoverCheckOf(j).Roles, inventory.RoleLicence); r == nil || r.Bound != "activation" || r.Note != line {
		t.Errorf("the dialog: %+v", r)
	}
	if v := m.aheadViewOf(j); v.SeeTo != "" || len(m.jobKinds(j)) != 0 {
		t.Errorf("to arrange before: %q %q", v.SeeTo, m.jobKinds(j))
	}
	if points, notes := openKeys(m, j); !contains(points, "licence.activation:KMS") || contains(notes, "licence") {
		t.Errorf("left to do: %v, notes %v", points, notes)
	}
	delete(m.Jobs, j.ID)
	if got := m.seeToOf(src); got != "" {
		t.Errorf("before it is set up: %q", got)
	}
	m.mu.Unlock()

	r, j := activationRig(t, kms...)
	if again := hearLicence(r.m, j, time.Minute, inventory.Activated, "", "Volume:CSVLK"); again != activationAgain || j.Check.row(rowActivation) != nil {
		t.Fatalf("activated at the start: again %s, %+v", again, j.Check.row(rowActivation))
	}
	hearLicence(r.m, j, 20*time.Minute, inventory.NotActivated, "0xC004F009", "Volume:CSVLK")
	rowIs(t, j, rowActivation, rowLook, "its Windows is not activated, so it activates no other PC. Run \"slmgr /ato\" on the new VM")
	if points, _ := openKeys(r.m, j); contains(points, "licence.activation:KMS") {
		t.Errorf("asked for twice: %v", points)
	}
	if again := hearLicence(r.m, j, licenceSure, inventory.Activated, "", "Volume:CSVLK"); again != 0 {
		t.Errorf("activated for sure: again %s", again)
	}
	b, _ := json.Marshal(j)
	if !strings.Contains(string(b), `"activation":{"state":"activated","key":"Volume:CSVLK","said_at":"`) {
		t.Errorf("%s", b)
	}
	// The next start begins anew.
	r.m.lookBegin(j, time.Now())
	if j.Activation != nil {
		t.Errorf("%+v", j.Activation)
	}
}
