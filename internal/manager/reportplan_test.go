package manager

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// planFixture: a wave of the next night with a machine of every kind.
func planFixture(t *testing.T) (m *Manager, night time.Time) {
	t.Helper()
	m = pageFixture(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC().Truncate(time.Minute)
	night = now.Add(26 * time.Hour)
	end, soon := night.Add(4*time.Hour), night.Add(30*time.Minute)
	m.Waves = map[string]*Wave{"W08 Shop": {Name: "W08 Shop", WindowStart: &night, WindowEnd: &end}}
	m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop", Plan: &soon}}
	n := 0
	mk := func(id string, mod func(j *Job, mc *inventory.Machine)) {
		n++
		mc := &inventory.Machine{Hostname: id, Platform: "vmware", OS: "Ubuntu 22.04", CPUs: 4, MemoryMB: 8192, Disks: []inventory.Disk{{Name: "Hard disk 1", Size: 100 << 30}},
			NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:8a:20:0" + string(rune('0'+n)), Addrs: []string{"192.0.2.10" + string(rune('0'+n)) + "/25"}}}}
		src := &Node{ID: "n-" + id, Kind: "agent", Name: id, LastSeen: now, Machine: mc}
		copyOf := func(ago time.Duration, secs float64, first bool) Pass {
			p := Pass{Start: now.Add(-ago), Seconds: secs, OK: true, Compared: 100 << 30, Changed: 1 << 30}
			if !first {
				p.NotRead = 99 << 30
			}
			return p
		}
		j := &Job{ID: id, Name: id, SourceNode: src.ID, State: "synced", Destination: "hci-bkk-01", Wave: "W08 Shop", StartDest: true, SourceAfter: "shutdown", ShutdownSrc: true, PassNo: 3,
			Token: "SECRET-" + id, Created: now, VM: &dest.VM{ID: "7" + id, Name: id, MACs: []string{"fe:fc:fe:3a:20:0" + string(rune('0'+n))}}, Params: map[string]string{"catch_up": "off"},
			Spec: &dest.VMSpec{Name: id, CPUs: 4, MemoryMB: 8192, DiskMB: []int64{102400}}, Passes: []Pass{copyOf(9*time.Hour, 3600, true), copyOf(3*time.Hour, 240, false), copyOf(time.Hour, 120, false)},
			Memo: &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{100 << 30}, Changes: []string{"52 aa/7"}}}
		j.Plan = &JobPlan{Owner: "Shop team"}
		mod(j, mc)
		m.Nodes[src.ID], m.Jobs[id] = src, j
	}
	first := night.Add(-2 * time.Hour)
	mk("shop-files", func(j *Job, mc *inventory.Machine) {
		j.CutoverPlan, j.State = &first, "syncing" // a copy runs just now: that changes nothing of the plan
		j.VM.Name = "shop-files-new"
		mc.Attached = []inventory.Attached{{Kind: inventory.AttachedTape, Name: "HP Ultrium 6-SCSI"}}
		j.Attached = mc.Attached
	})
	mk("shop-web", func(j *Job, mc *inventory.Machine) {
		j.AppGroup, j.AppTier = "shop", 2
		j.NewAddrs = []CardAddress{{Address: "198.51.100.12/25"}}
	})
	mk("shop-db", func(j *Job, mc *inventory.Machine) {
		j.AppGroup, j.AppTier, j.SourceAfter, j.ShutdownSrc = "shop", 1, "disconnect", false
		j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RolePostgres, Name: "PostgreSQL 14", Evidence: "x"}}}
	})
	mk("shop-dc", func(j *Job, mc *inventory.Machine) {
		mc.OS, j.SourceAfter, j.ShutdownSrc = "Microsoft Windows Server 2019 (64-bit)", "keep", false
		j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC, Name: "Active Directory", Evidence: "x"}}}
	})
	mk("shop-late", func(j *Job, mc *inventory.Machine) {
		j.State, j.PassNo, j.Passes, j.Memo, j.StartDest, j.Params = "new", 0, nil, nil, false, map[string]string{"shutdown_order": "after"}
	})
	mk("shop-done", func(j *Job, mc *inventory.Machine) { j.State = "done" })
	return m, night
}

var tagsOf = regexp.MustCompile(`<[^>]*>`)

// planText: the words of the page from one heading to the next.
func planText(page, from, to string) string {
	i := strings.Index(page, from)
	if i < 0 {
		return ""
	}
	page = page[i:]
	if k := strings.Index(page, to); to != "" && k > 0 {
		page = page[:k]
	}
	return strings.Join(strings.Fields(strings.NewReplacer("&#34;", `"`, "&#39;", "'").Replace(tagsOf.ReplaceAllString(page, " "))), " ")
}

// Before anything is switched off somebody has to approve it, and asks: what, when, how
// long, what can go wrong, what if it does. hcimig knows all of it.
func TestThePlanSaysWhatIsToComeInItsOrder(t *testing.T) {
	m, night := planFixture(t)
	page := reportPageOf(t, m, "format=plan&wave=W08+Shop&tz=0&lang=en")
	at := func(d time.Duration) string { return night.Add(d).Format("2006-01-02 15:04") }

	head := planText(page, "<header", "Found beforehand")
	for _, s := range []string{"Migration plan · wave", "W08 Shop", "5 machines", "Needs a decision first", "5 machines move to hci-bkk-01", "The first starts on " + at(-2*time.Hour) + ", the last on " + at(30*time.Minute) + ".",
		"For 2 machines the window of the wave is set, not a time.", "How long it takes is not known yet for 1 machine.", "Not possible as things are now: 1 machine, see below.", "1 more: cut over, or at it now", "3 min"} {
		if !strings.Contains(head, s) {
			t.Errorf("the head lacks %q:\n%s", s, head)
		}
	}
	risks := planText(page, "Found beforehand", "When each machine moves")
	for _, s := range []string{"Cannot be cut over as set up now shop-dc Somebody has to decide first.", "Not copied yet shop-late", "Gets another IP address shop-web At the cutover",
		"Something connected to it does not come along shop-files HP Ultrium 6-SCSI Arrange"} {
		if !strings.Contains(risks, s) {
			t.Errorf("found beforehand lacks %q:\n%s", s, risks)
		}
	}
	rows := planText(page, "When each machine moves", "What happens at a cutover")
	last := 0
	for _, s := range []string{
		at(-2*time.Hour) + " shop-files Owner: Shop team 3 min until the new VM starts hci-bkk-01 shop-files-new is shut down",
		at(0) + " – " + at(4*time.Hour) + " window of its wave shop-dc domain controller Owner: Shop team 3 min until the new VM starts hci-bkk-01 keeps running",
		"window of its wave shop-late Owner: Shop team not known yet known after the second copy hci-bkk-01 is not started by hcimig, as chosen is shut down after the final copy",
		at(30*time.Minute) + " shop-db shop · Tier 1 PostgreSQL",
		at(30*time.Minute) + " shop-web shop · Tier 2",
		"192.0.2.102 → 198.51.100.12",
	} {
		i := strings.Index(rows, s)
		if i < last {
			t.Errorf("the list lacks %q, or has it elsewhere (%d after %d):\n%s", s, i, last, rows)
			continue
		}
		last = i
	}
	if strings.Contains(page, "shop-done") || strings.Contains(page, "SECRET") {
		t.Error("the plan has a machine that is cut over, or a secret")
	}
	for _, s := range []string{"and the new VM starts. The new VM of 1 machine is not started by hcimig (see the list): a person has to start it when it is ready", "The machines of an application group are cut over together", "is taken off the network", "What was written on the new VM until then stays on that VM only.",
		"For the team that does the migration (name, date)", "For the owner of the machines (name, date)", "This plan says what was set up in hcimig"} {
		if !strings.Contains(page, s) {
			t.Errorf("the plan lacks %q", s)
		}
	}

	// Its lines to sign, its project and its year are those of the report.
	setPaper(t, m, `{"project":"Contract 12/2570","prepared_by":"Example Integrator","sign":["Chair of the committee","Member"]}`)
	th := reportPageOf(t, m, "format=plan&wave=W08+Shop&tz=0&lang=th")
	for _, s := range []string{"แผนการย้ายเครื่อง", "Contract 12/2570", "Chair of the committee (ชื่อ วันที่)", "ย้าย 5 เครื่องไปที่ hci-bkk-01", "ถูกตัดออกจากเครือข่าย"} {
		if !strings.Contains(th, s) {
			t.Errorf("in Thai the plan lacks %q", s)
		}
	}
	if d := (reportCtx{w: reportWords["th"], z: time.UTC}).short(night.Add(-2 * time.Hour)); !strings.Contains(th, d) || strings.Contains(th, at(-2*time.Hour)) {
		t.Errorf("in Thai its days are not written as in the report (%s)", d)
	}
	for _, x := range regexp.MustCompile(`(?:pl|p)\.[a-z]+\.[a-z0-9]+|%!|%[sd]|\(s\)`).FindAllString(tagsOf.ReplaceAllString(page+th, " "), 3) {
		t.Errorf("a word is missing: %q", x)
	}
}

func TestThePlanOfWhatIsReadyAndOfNothing(t *testing.T) {
	m, night := planFixture(t)
	one := reportPageOf(t, m, "format=plan&job=shop-files&tz=0&lang=en")
	m.mu.Lock()
	m.Jobs["shop-files"].Attached = nil
	m.mu.Unlock()
	for _, s := range []string{"Migration plan · one machine", "shop-files moves to hci-bkk-01", "Start: " + night.Add(-2*time.Hour).Format("2006-01-02 15:04") + ".", "Complete</span>", "For the owner of the machine (name, date)"} {
		if !strings.Contains(one, s) {
			t.Errorf("the plan of one machine lacks %q", s)
		}
	}
	if s := reportPageOf(t, m, "format=plan&job=shop-files&tz=0&lang=en"); !strings.Contains(s, "hcimig found nothing that stands in the way.") || strings.Contains(s, "A person has to start it") {
		t.Error("nothing found, and it is not said")
	}
	// A destination that a person operates: somebody has to be there to start the new VM. The plan
	// said "and the new VM starts" (lab, 2026-12-27).
	m.mu.Lock()
	m.Dests["hand"] = &Destination{Name: "hand", Driver: "manual"}
	was0 := m.Jobs["shop-files"].Destination
	m.Jobs["shop-files"].Destination = "hand"
	m.mu.Unlock()
	hand := tagsOf.ReplaceAllString(reportPageOf(t, m, "format=plan&job=shop-files&tz=0&lang=en"), " ")
	for _, s := range []string{"a person starts it", "until the new VM can be started", "the new VM is off then. A person has to start it: until that is done, nobody can work on the machine."} {
		if !strings.Contains(hand, s) {
			t.Errorf("a new VM that a person starts: the plan lacks %q", s)
		}
	}
	if th := reportPageOf(t, m, "format=plan&job=shop-files&tz=0&lang=th"); strings.Contains(hand, "and the new VM starts") || !strings.Contains(th, "ต้องมีคนเปิด VM ใหม่ และจะใช้งานเครื่องไม่ได้จนกว่าจะเปิด") || strings.Contains(th, "แล้วเปิด VM ใหม่") {
		t.Error("and it says that the new VM starts")
	}
	m.mu.Lock()
	m.Jobs["shop-files"].Destination = was0
	m.mu.Unlock()
	if s := reportPageOf(t, m, "format=plan&job=shop-done&lang=en"); !strings.Contains(s, "None of these machines is still to be cut over.") || strings.Contains(s, "What happens at a cutover") {
		t.Error("the plan of a machine that is cut over")
	}
	// The window of a wave is a time that was chosen: nobody has to set another one. One
	// that is over is none, and one without an end is not over.
	m.mu.Lock()
	m.Jobs["shop-late"].Params = nil
	m.mu.Unlock()
	was, to := night.Add(-72*time.Hour), night.Add(-70*time.Hour)
	for _, x := range []struct {
		from, to   *time.Time
		has, hasNo string
	}{
		{&night, nil, "Start: from " + night.Format("2006-01-02 15:04") + " on.", "not set yet"},
		{&was, nil, "Start: from " + was.Format("2006-01-02 15:04") + " on.", "not set yet"},
		{&was, &to, "No time is set yet for 1 machine.", "window of its wave"},
	} {
		m.mu.Lock()
		m.Waves["W08 Shop"].WindowStart, m.Waves["W08 Shop"].WindowEnd = x.from, x.to
		m.mu.Unlock()
		if s := reportPageOf(t, m, "format=plan&job=shop-dc&tz=0&lang=en"); !strings.Contains(s, x.has) || strings.Contains(s, x.hasNo) {
			t.Errorf("window %v to %v: the plan lacks %q or has %q", x.from, x.to, x.has, x.hasNo)
		}
	}
}

// Who wants the times as data takes them from the Excel file and the CSV.
func TestTheTimesOfThePlanStandInTheFilesToo(t *testing.T) {
	m, night := planFixture(t)
	group := night.Add(30*time.Minute).Format(time.RFC3339) + "|180"
	want := map[string]string{"shop-files": night.Add(-2*time.Hour).Format(time.RFC3339) + "|180", "shop-web": group, "shop-db": group, "shop-dc": "|180"}
	for _, r := range csvOfReport(t, m, "wave=W08+Shop") {
		if s := r["planned_at"] + "|" + r["expected_seconds"]; s != orText(want[r["machine"]], "|") {
			t.Errorf("CSV, %s: %q", r["machine"], s)
		}
	}
	_, book := bookOf(t, m, "wave=W08+Shop&lang=en&tz=0")
	for _, r := range book["Machines"][1:] {
		if planned, takes := r["Planned for (UTC+00:00)"], r["Expected to take (h:mm:ss)"]; (planned != "") != (r["Machine"] == "shop-files" || r["Machine"] == "shop-web" || r["Machine"] == "shop-db") ||
			(takes != "") != (r["Machine"] != "shop-late" && r["Machine"] != "shop-done") {
			t.Errorf("Excel, %s: planned %q, takes %q", r["Machine"], planned, takes)
		}
	}
}
