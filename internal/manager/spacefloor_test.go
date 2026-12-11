package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
)

// What a reader says when it refused, or ended, a copy for the free space
// of the source datastore (internal/spaceguard writes these texts).
func spaceRefusal(final bool) string {
	low := &spaceguard.LowError{When: spaceguard.Before, VM: "web01", Final: final, Floor: 50 << 30, Rule: "5 % of it, at least 10 GiB",
		Store: spaceguard.Store{Name: "ds-prod-01", Capacity: 1000 << 30, Free: 30 << 30}}
	return low.Error()
}

func spaceStopped(final bool) string {
	low := &spaceguard.LowError{When: spaceguard.During, VM: "web01", Final: final, Floor: 50 << 30, Rule: "5 % of it, at least 10 GiB",
		Store: spaceguard.Store{Name: "ds-prod-01", Capacity: 1000 << 30, Free: 40 << 30}}
	return low.Error()
}

func vmwareSource(m *Manager, src *Node) {
	m.mu.Lock()
	src.Machine = &inventory.Machine{Platform: "vmware", Disks: src.Machine.Disks, NICs: src.Machine.NICs}
	src.AgentFiles = nil
	m.mu.Unlock()
}

// A copy the reader refused, or ended, because the source datastore is
// short of free space is not a failure somebody is called for: it waits,
// hours apart, and becomes one only when the room never came back.
func TestCopyWaitsForSpaceOnTheSourceDatastore(t *testing.T) {
	m, j, src, clk := retryRig(t)
	vmwareSource(m, src)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	pass := lastCmd(m, src).Pass
	m.mu.Lock()
	m.passDone(j, nil, spaceRefusal(false))
	if j.State != "failed" || j.RetryNo != 1 || j.RetryMax != len(spaceBackoff) || j.RetryWhy != retryWhySpace || j.RetryAt == nil || !j.RetryAt.Equal(clk.now().Add(15*time.Minute)) {
		t.Fatalf("after the refusal: %s no=%d of %d why=%q at=%v", j.State, j.RetryNo, j.RetryMax, j.RetryWhy, j.RetryAt)
	}
	if !strings.HasPrefix(j.Detail, "waits: its source datastore is short of free space — trying again at ") || !strings.Contains(j.Detail, "(1 of 6)") ||
		!strings.Contains(j.Detail, `datastore "ds-prod-01" has 30.0 GiB free of 1000.0 GiB`) || j.FailedStep != "source.space" {
		t.Fatalf("the machine's line and step: %q %q", j.Detail, j.FailedStep)
	}
	// The machine's row: it waits by itself, it is not one that needs you.
	row := m.jobRow(j, m.rowContext())
	if row.Turn != "auto" || row.Group == "problem" || row.Cause != "retrying:source.space" {
		t.Fatalf("a wait for space is shown as needing a person: turn %q group %q cause %q", row.Turn, row.Group, row.Cause)
	}
	// Not due yet.
	m.runRetry(j)
	if j.State != "failed" {
		t.Fatal("tried again early")
	}
	// Each try that finds the datastore still short waits longer.
	for i, wait := range spaceBackoff[1:] {
		clk.add(9 * time.Hour)
		src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
		m.runRetry(j)
		if j.State != "syncing" || j.PassNo != pass+i+1 {
			t.Fatalf("try %d did not start: %s pass %d (%s)", i+1, j.State, j.PassNo, j.Detail)
		}
		if c := lastCmdLocked(src); c.Final || c.Space == nil {
			t.Fatalf("try %d: an ordinary copy with the floor: %+v", i+1, c)
		}
		m.passDone(j, nil, spaceStopped(false))
		if j.RetryNo != i+2 || j.RetryAt == nil || !j.RetryAt.Equal(clk.now().Add(wait)) || j.RetryWhy != retryWhySpace {
			t.Fatalf("after try %d: no=%d wait=%v", i+1, j.RetryNo, j.RetryAt)
		}
	}
	// The sixth try fails too: now it is a failure for a person, with the
	// reason and what to do.
	clk.add(9 * time.Hour)
	src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	m.runRetry(j)
	m.passDone(j, nil, spaceRefusal(false))
	if j.RetryAt != nil || j.RetryNo != 0 || j.RetryWhy != "" || !strings.Contains(j.Detail, "gave up after 6 automatic tries") || !strings.Contains(j.Detail, "ds-prod-01") || j.FailedStep != "source.space" {
		t.Fatalf("after six tries: %v %d %q %q", j.RetryAt, j.RetryNo, j.RetryWhy, j.Detail)
	}
	if row := m.jobRow(j, m.rowContext()); row.Turn != "you" || row.Group != "problem" || row.Cause != "failed:source.space" {
		t.Fatalf("a wait that ended without room needs a person: turn %q group %q cause %q", row.Turn, row.Group, row.Cause)
	}
	// Room came back: the try that works says so and the count starts over.
	m.passDone(j, nil, spaceRefusal(false))
	clk.add(time.Hour)
	src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	m.runRetry(j)
	m.passDone(j, nil, "")
	if j.RetryNo != 0 || j.RetryWhy != "" || j.RetryAt != nil || j.State == "failed" {
		t.Fatalf("after the try that worked: %s %d %q", j.State, j.RetryNo, j.RetryWhy)
	}
	m.mu.Unlock()
	back := 0
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "pass.retry" && strings.Contains(e.Msg, "the source datastore has room again") {
			back++
		}
		if e.Step == "pass.retry" && strings.Contains(e.Msg, "the connection is back") {
			t.Fatalf("a wait for space is reported as a connection that came back: %s", e.Msg)
		}
	}
	if back != 1 {
		t.Fatalf("%d line(s) saying the room came back", back)
	}
	// A wait and a lost connection do not share their count.
	m.mu.Lock()
	m.passDone(j, nil, spaceRefusal(false))
	m.passDone(j, nil, "connection reset by peer")
	if j.RetryWhy != "" || j.RetryNo != 1 || j.RetryMax != m.retryMax() || !strings.HasPrefix(j.Detail, "connection lost") {
		t.Fatalf("a network failure after a wait: why %q no %d of %d %q", j.RetryWhy, j.RetryNo, j.RetryMax, j.Detail)
	}
	m.passDone(j, nil, spaceStopped(false))
	if j.RetryWhy != retryWhySpace || j.RetryNo != 1 || !j.RetryAt.Equal(clk.now().Add(15*time.Minute)) {
		t.Fatalf("a wait after a network failure: why %q no %d", j.RetryWhy, j.RetryNo)
	}
	m.mu.Unlock()
	// A person stops the wait: the line goes back to the reason.
	if err := m.Action(j.ID, "stop-retry", ""); err != nil || j.RetryAt != nil || j.RetryWhy != "" || spaceWaiting(j.Detail) {
		t.Fatalf("stop-retry: %v %q", err, j.Detail)
	}
}

// A cutover does not wait for hours: the final copy that was refused or
// ended is a failure now, the reason says that nothing was switched, and a
// source that was taken off the network for it is connected again.
func TestCutoverDoesNotWaitForSpace(t *testing.T) {
	m, j, src, _ := retryRig(t)
	cards := []NetCard{{ID: "nic-1", Name: "Network adapter 1", Net: "VM Network"}}
	vmwareSource(m, src)
	m.mu.Lock()
	if err := j.setAfter("disconnect"); err != nil {
		t.Fatal(err)
	}
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.passDone(j, nil, "")
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	if c := lastCmdLocked(src); !c.Final || !c.DisconnectFirst || c.Space == nil {
		t.Fatalf("the final copy's order carries the floor: %+v", c)
	}
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, SourceNetOff: &NetOff{Cards: cards}}); err != nil {
		t.Fatal(err)
	}
	reason := spaceStopped(true)
	if !strings.Contains(reason, "The cutover did not happen") {
		t.Fatalf("a final copy's reason: %s", reason)
	}
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: reason}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "failed" || j.RetryAt != nil || j.RetryWhy != "" || j.FailedStep != "source.space" || j.Detail != reason {
		t.Fatalf("after the final copy: %s retry %v step %q\n%s", j.State, j.RetryAt, j.FailedStep, j.Detail)
	}
	if !j.SrcNetOffFirst {
		t.Fatal("the word that the source is off the network was lost")
	}
	m.srcBackOnTick()
	if c := lastCmdLocked(src); c.Cmd != "reconnect-source" || len(c.Cards) != 1 || j.SrcNetOffFirst {
		t.Fatalf("the source is put back on the network: last command %q %+v", c.Cmd, c.Cards)
	}
	said := false
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "pass.retry" && strings.Contains(e.Msg, "a cutover does not wait for free space") {
			said = true
		}
	}
	if !said {
		t.Fatal("the trail does not say why nothing is tried again")
	}
}

// "Copy, then cut over": the copy before the cutover is refused; the
// cutover does not start and nothing is left pending.
func TestCopyBeforeACutoverDoesNotWaitForSpace(t *testing.T) {
	m, j, src, _ := retryRig(t)
	vmwareSource(m, src)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	j.ThenCutover = true
	m.passDone(j, nil, spaceRefusal(false))
	if j.RetryAt != nil || j.ThenCutover || j.State != "failed" || j.FailedStep != "source.space" {
		t.Fatalf("retry %v, then-cutover %v, %s %q", j.RetryAt, j.ThenCutover, j.State, j.FailedStep)
	}
}

// The floor goes with the order to copy only where a snapshot or a
// checkpoint grows on the source's storage, with what Settings says.
func TestFloorSentWithTheOrder(t *testing.T) {
	for platform, want := range map[string]bool{"vmware": true, "hyperv": true, "nutanix": false, "scp": false, "": false} {
		m, j, src, _ := retryRig(t)
		m.mu.Lock()
		src.Machine = &inventory.Machine{Platform: platform, Disks: src.Machine.Disks, NICs: src.Machine.NICs}
		m.Options.SourceFreePct, m.Options.SourceFreeGiB = 8, 50
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		c := lastCmdLocked(src)
		m.mu.Unlock()
		if (c.Space != nil) != want {
			t.Fatalf("%q: floor sent %v, want %v", platform, c.Space != nil, want)
		}
		if want && (c.Space.SharePct != 8 || c.Space.AmountGiB != 50 || c.Space.Need != 0) {
			t.Fatalf("%q: %+v", platform, c.Space)
		}
		b, _ := json.Marshal(c)
		if strings.Contains(string(b), `"space"`) != want {
			t.Fatalf("%q: on the wire: %s", platform, b)
		}
	}
}

// What the VM is expected to write during its next copy, from its own
// earlier copies.
func TestSpaceNeed(t *testing.T) {
	t0 := time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)
	j := &Job{}
	j.Passes = []Pass{{Start: t0, Seconds: 3600, OK: true}, {Start: t0.Add(time.Hour), Seconds: 600, OK: true, Written: 3600 << 20}}
	if spaceNeed(j) != int64(1200)<<20 {
		t.Fatal("a machine whose new VM has no description yet")
	}
	j.Passes = nil
	j.Spec = &dest.VMSpec{DiskMB: []int64{200 << 10}} // 200 GiB
	if spaceNeed(j) != 0 {
		t.Fatal("no copy yet: nothing can be said")
	}
	j.Passes = []Pass{{Start: t0, Seconds: 3600, OK: true}}
	if spaceNeed(j) != 0 {
		t.Fatal("one copy: nothing can be said")
	}
	// An hour later a copy of what changed: 3.6 GiB written in that hour
	// (1 MiB/s), and the copy took 10 minutes. Next copy: 600 s at 1 MiB/s,
	// doubled.
	j.Passes = append(j.Passes, Pass{Start: t0.Add(time.Hour), Seconds: 600, OK: true, Written: 3600 << 20})
	if got, want := spaceNeed(j), int64(1200)<<20; got != want {
		t.Fatalf("need %d, want %d", got, want)
	}
	// A failed copy after it changes nothing; a compare run says nothing.
	j.Passes = append(j.Passes, Pass{Start: t0.Add(2 * time.Hour), Seconds: 30, Error: "x"})
	if spaceNeed(j) != int64(1200)<<20 {
		t.Fatal("a failed copy changed the estimate")
	}
	j.Passes = append(j.Passes, Pass{Start: t0.Add(3 * time.Hour), Seconds: 900, OK: true, Rehash: true})
	if spaceNeed(j) != 0 {
		t.Fatal("a copy that compared everything says nothing about what was written")
	}
	// Never more than the disks: a snapshot cannot grow past them.
	j.Passes = []Pass{{Start: t0, Seconds: 3600, OK: true}, {Start: t0.Add(2 * time.Minute), Seconds: 86400, OK: true, Written: 100 << 30}}
	if got := spaceNeed(j); got != 200<<30 {
		t.Fatalf("capped at the disks: %d", got)
	}
}

// Settings: the floor is shown with its default, changed within its range,
// recorded, and 0 goes back to the default.
func TestFloorInSettings(t *testing.T) {
	m, srv := testManager(t)
	var opts struct {
		Pct      int           `json:"source_free_pct"`
		GiB      int           `json:"source_free_gib"`
		Ceilings []ceilingView `json:"ceilings"`
	}
	get := func() {
		t.Helper()
		opts.Ceilings = nil
		_, b := apiDo(t, m, "GET", srv.URL+"/api/options", "")
		if err := json.Unmarshal(b, &opts); err != nil {
			t.Fatalf("%v %s", err, b)
		}
	}
	view := func(key string) ceilingView {
		for _, c := range opts.Ceilings {
			if c.Key == key {
				return c
			}
		}
		t.Fatalf("%s is not in the list a page shows", key)
		return ceilingView{}
	}
	get()
	if opts.Pct != 5 || opts.GiB != 10 || view("source_free_pct") != (ceilingView{Key: "source_free_pct", Value: 5, Default: 5, Max: 50}) ||
		view("source_free_gib") != (ceilingView{Key: "source_free_gib", Value: 10, Default: 10, Max: 100000}) {
		t.Fatalf("defaults: %+v", opts)
	}
	m.mu.Lock()
	if f := m.spaceFloor(); f.Floor(1000<<30) != 50<<30 || f.Floor(100<<30) != 10<<30 {
		t.Fatalf("the default floor: %+v", f)
	}
	m.mu.Unlock()
	for _, bad := range []string{`{"source_free_pct":51}`, `{"source_free_pct":-1}`, `{"source_free_gib":100001}`} {
		code, b := apiPost(t, m, srv.URL+"/api/options", bad)
		if code != 400 || !strings.Contains(string(b), "or 0 for the default") || strings.Contains(string(b), "the most") {
			t.Fatalf("%s: %d %s", bad, code, b)
		}
	}
	if code, b := apiPost(t, m, srv.URL+"/api/options", `{"source_free_pct":8,"source_free_gib":50}`); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	get()
	if opts.Pct != 8 || opts.GiB != 50 || !view("source_free_pct").Set || view("source_free_gib").Value != 50 {
		t.Fatalf("set: %+v", opts)
	}
	m.mu.Lock()
	if f := m.spaceFloor(); f.SharePct != 8 || f.AmountGiB != 50 || f.Floor(1000<<30) != 80<<30 {
		t.Fatalf("the floor from Settings: %+v", f)
	}
	m.mu.Unlock()
	said, audited := false, false
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "api" && e.Level == trace.Info && strings.Contains(e.Msg, "per cent of a source datastore kept free while a snapshot is held set to 8") {
			said = true
		}
	}
	if _, ab := apiDo(t, m, "GET", srv.URL+"/api/audit?limit=50", ""); strings.Contains(string(ab), `"settings.change"`) && strings.Contains(string(ab), `"source_free_pct":8`) {
		audited = true
	}
	if !said || !audited {
		t.Fatalf("the change is in the trail (%v) and the audit record (%v)", said, audited)
	}
	if code, _ := apiPost(t, m, srv.URL+"/api/options", `{"source_free_pct":0}`); code != 200 {
		t.Fatal(code)
	}
	get()
	if opts.Pct != 5 || view("source_free_pct").Set || opts.GiB != 50 {
		t.Fatalf("back to the default: %+v", opts)
	}
}

// A reader the manager starts itself gets a floor that Settings changed
// with its arguments, for the pre-check line of a machine that is added;
// with the defaults nothing is added to them.
func TestFloorInTheReadersArguments(t *testing.T) {
	m, _ := testManager(t)
	c := &Connection{Name: "vc", Kind: "vsphere", URL: "https://192.0.2.10/sdk", User: "svc-hcimig", password: "x"}
	m.mu.Lock()
	defer m.mu.Unlock()
	args, _, err := vsphereKind{}.agentArgs(m, c, "vm-1", "")
	if err != nil || strings.Contains(strings.Join(args, " "), "--source-free") {
		t.Fatalf("default floor: %v %v", args, err)
	}
	m.Options.SourceFreePct, m.Options.SourceFreeGiB = 8, 50
	args, _, _ = vsphereKind{}.agentArgs(m, c, "vm-1", "")
	if s := strings.Join(args, " "); !strings.Contains(s, "--source-free-pct 8") || !strings.Contains(s, "--source-free-gib 50") {
		t.Fatalf("a floor from Settings: %v", args)
	}
}
