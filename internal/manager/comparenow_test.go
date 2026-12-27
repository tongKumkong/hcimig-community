package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// goes: the running copy of j has read so many MB a second for two minutes, and most of its
// time went by in waiting for what limit names. m.mu held.
func goes(j *Job, mbs float64, limit string) {
	now := time.Now()
	p := &transfer.Progress{Phase: "syncing", TotalSize: 1 << 40, TotalDone: 1 << 30}
	switch limit {
	case "read":
		p.ReadMS = 1e6
	case "wait":
		p.WaitMS = 1e6
	case "send":
		p.SendMS = 1e6
	case "pack":
		p.PackMS = 1e6
	}
	j.Progress, j.leftPass = p, j.PassNo
	j.leftAt = []leftSample{{at: now.Add(-2 * time.Minute)}, {at: now, done: int64(mbs * 120e6), read: int64(mbs * 120e6)}}
}

// The lab, 2026-12-26: a compare before a cutover was announced as "about 2 min", as the last
// one had taken 111 s on a quiet evening, and took 31: other copies ran beside it. How long it
// takes is said by what the copies that run now get from the same host, datastore and link.
func TestTheCompareBeforeACutoverTakesAsLongAsTheCopiesBesideItSay(t *testing.T) {
	const size = 24 << 30
	at := func(t *testing.T, m *Manager, name, host string, mbs float64, limit string) *Job {
		j := firstCopy(t, m, name, "vmware", host, "manual")
		goes(j, mbs, limit)
		return j
	}
	for _, c := range []struct {
		name   string
		beside func(t *testing.T, m *Manager)
		want   string
	}{
		{"nobody", func(*testing.T, *Manager) {}, "about 2 min"},
		{"a slow one from the same host", func(t *testing.T, m *Manager) { at(t, m, "a", "h1", 13, "read") }, "about 35 min"},
		{"nothing stands out in it", func(t *testing.T, m *Manager) { at(t, m, "a", "h1", 13, "") }, "about 35 min"},
		{"two from the same host: the faster one shows what the host gives", func(t *testing.T, m *Manager) {
			at(t, m, "a", "h1", 1, "read")
			at(t, m, "b", "h1", 26, "read")
		}, "about 20 min"},
		{"a slow one to the same datastore", func(t *testing.T, m *Manager) { at(t, m, "a", "h2", 13, "wait") }, "about 35 min"},
		{"one that its own host makes slow", func(t *testing.T, m *Manager) { at(t, m, "a", "h2", 13, "read") }, "about 2 min"},
		{"one that its own machine makes slow", func(t *testing.T, m *Manager) { at(t, m, "a", "h1", 13, "pack") }, "about 2 min"},
		{"a fast one", func(t *testing.T, m *Manager) { at(t, m, "a", "h1", 400, "read") }, "about 2 min"},
		{"one that is held by a limit of its own", func(t *testing.T, m *Manager) {
			j := at(t, m, "a", "h1", 13, "read")
			s := m.speedOf(j)
			s.said, s.saidAt = CopySpeed{SpeedWay: SpeedWay{Kbps: 100000}}, time.Now()
		}, "about 2 min"},
		{"one that only began", func(t *testing.T, m *Manager) {
			at(t, m, "a", "h1", 13, "read").leftAt[0].at = time.Now().Add(-10 * time.Second)
		}, "about 2 min"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, j, src := lateRig(t)
			m.mu.Lock()
			defer m.mu.Unlock()
			m.Options.CopiesPerHost = 4
			src.Machine.Host = "h1"
			j.Params["change_record"] = RecordChecked
			j.Passes[0].Seconds, j.Passes[0].Compared, j.Passes[0].Unused = 111, 2*size, size
			c.beside(t, m)
			plan := time.Now().Add(4 * time.Hour)
			j.CutoverPlan = &plan
			f := m.forecastFor(j)
			if f == nil || !f.CompareFirst || !strings.Contains(f.Why, c.want+",") {
				t.Fatalf("the forecast says %+v", f)
			}
			// The one ahead of the planned time begins that much earlier: with half again its
			// time and a quarter of an hour to spare, at a round time.
			need := time.Duration(f.CompareSeconds*1.5)*time.Second + compareMargin
			if d := plan.Sub(m.compareStartsNow()[j.ID]) - need; d < -time.Second || d > startsEvery {
				t.Errorf("for a compare of %.0f s it starts %s off", f.CompareSeconds, d)
			}
			j.CutoverPlan = nil
			if err := m.startCutoverPass(j, time.Now()); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(logOf(j), "compares the whole disk first ("+c.want+")") {
				t.Errorf("the record says %v", j.Log)
			}
		})
	}
}

// The same for the copy of what was written since the last one.
func TestTheCopyAheadOfACutoverStartsEarlierBesideSlowCopies(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine.Host = "h1"
	day := 24 * time.Hour
	j.Passes = []Pass{
		{OK: true, Start: time.Now().Add(-4 * day), Seconds: 7200, Compared: 1 << 40},
		{OK: true, Start: time.Now().Add(-3 * day), Seconds: 600, Compared: 1 << 40, NotRead: 1, Written: 60e9},
		{OK: true, Start: time.Now().Add(-2 * day), Seconds: 600, Compared: 1 << 40, NotRead: 1, Written: 60e9},
	}
	plan := time.Now().Add(6 * time.Hour)
	j.CutoverPlan = &plan
	ahead := func() time.Duration { return plan.Sub(m.compareStartsNow()[j.ID]) }
	if d := ahead(); d > 52*time.Minute+startsEvery {
		t.Fatalf("alone it starts %s before", d)
	}
	goes(firstCopy(t, m, "a", "vmware", "h1", "manual"), 25, "read")
	m.gives = nil
	// 60 GB a day, and two days and a quarter: 135 GB at 25 MB a second are an hour and a half.
	if d := ahead(); d < 150*time.Minute || d > 160*time.Minute+startsEvery {
		t.Errorf("beside a copy that gets 25 MB a second it starts %s before", d)
	}
}
