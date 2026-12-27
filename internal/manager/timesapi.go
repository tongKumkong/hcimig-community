package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// TimesOf is one setting as GET /api/times shows it.
type TimesOf struct {
	For   string `json:"for"`
	Name  string `json:"name,omitempty"`
	Times *Times `json:"times"`
	// Now: what it says at this moment, Until when it says something else.
	Now   string     `json:"now"`
	Mbps  int        `json:"now_mbps,omitempty"`
	Until *time.Time `json:"until,omitempty"`
	// Copies run now that it holds for, final ones not counted; UsesMbps: what they send
	// together, as far as they have said.
	Copies   int     `json:"copies"`
	UsesMbps float64 `json:"uses_mbps"`
}

// TimesPlace is a place from which agents report, at another site than the manager.
type TimesPlace struct {
	Name     string `json:"name"`
	Machines int    `json:"machines"`
}

// hTimes serves /api/times (docs/api-reference.md): GET what is set, POST one of them.
func (m *Manager) hTimes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var in struct {
			For   string `json:"for"`
			Name  string `json:"name"`
			Times *Times `json:"times"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		m.mu.Lock()
		by, err := m.setTimes(in.For, strings.TrimSpace(in.Name), in.Times, reqZone(r))
		m.mu.Unlock()
		if err != nil {
			fail(w, statusOf(err, 400), err)
			return
		}
		m.auditAs(r, "times.set", by.key(), trace.F{"times": by.t.Words()})
		m.tr.Event(trace.Info, "api", "Times and speed of "+by.whose()+": "+by.t.Words(), trace.F{"for": by.Kind, "name": by.Name, "times": by.t})
		m.nudge()
	default:
		wrongMethod(w, "GET or POST")
		return
	}
	m.mu.Lock()
	out := lockedJSON(m.timesView(reqZone(r)))
	m.mu.Unlock()
	writeJSON(w, 200, out)
}

// hTimesAsk serves POST /api/times/ask: what times would come to, before they are set.
func (m *Manager) hTimesAsk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var in TimesAsk
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		fail(w, 400, err)
		return
	}
	m.mu.Lock()
	a, err := m.timesAsk(acctOf(r), &in, reqZone(r))
	var out json.RawMessage
	if err == nil {
		out = lockedJSON(a)
	}
	m.mu.Unlock()
	if err != nil {
		fail(w, statusOf(err, 400), err)
		return
	}
	writeJSON(w, 200, out)
}

// setTimes sets one for everything, a source, a place, a destination or a wave; nil: nothing
// is said there any more. m.mu held.
func (m *Manager) setTimes(kind, name string, t *Times, asked *time.Location) (by timesBy, err error) {
	if t != nil {
		if t, err = t.check(m.nameZone(asked), m.now()); err != nil {
			return by, err
		}
	}
	defer func() {
		if err == nil {
			m.speedAnew()
			m.save()
		}
	}()
	missing := func(what string) error { return notFoundErr{fmt.Errorf("there is no %s named %q", what, name)} }
	switch by = (timesBy{kind, name, t}); kind {
	case timesAll:
		if name != "" {
			return by, errors.New(`name: nothing with "all"`)
		}
		m.Options.Times = m.Options.Times.kept(t)
	case timesSource:
		c := m.Conns[name]
		if c == nil {
			return by, missing("connection")
		}
		c.Times = c.Times.kept(t)
	case timesSite:
		if name == "" {
			return by, errors.New("name: the place that agents report from (GET /api/times lists those at another site)")
		}
		sites := map[string]*Times{}
		for at, s := range m.Options.SiteTimes {
			sites[at] = s
		}
		if sites[name] = sites[name].kept(t); t == nil {
			delete(sites, name)
		}
		m.Options.SiteTimes = sites
	case timesDest:
		d := m.Dests[name]
		if d == nil {
			return by, missing("destination")
		}
		d.Times = d.Times.kept(t)
	case timesWave:
		w := m.Waves[name]
		if w == nil {
			return by, missing("wave")
		}
		n := *w // who shows the wave reads it without the lock
		n.setTimes(w.times().kept(t))
		m.Waves[name] = &n
	default:
		return by, fmt.Errorf("for: %s, %s, %s, %s or %s (a machine has its own in its settings)", timesAll, timesSource, timesSite, timesDest, timesWave)
	}
	return by, nil
}

// timesView: m.mu held.
func (m *Manager) timesView(asked *time.Location) map[string]interface{} {
	now := m.now()
	list := []TimesOf{}
	at := map[string]int{}
	add := func(kind, name string, t *Times) {
		if t == nil {
			return
		}
		s := t.at(now)
		v := TimesOf{For: kind, Name: name, Times: t, Now: s.do, Mbps: s.mbps}
		if !s.until.IsZero() {
			v.Until = &s.until
		}
		at[timesBy{Kind: kind, Name: name}.key()] = len(list)
		list = append(list, v)
	}
	add(timesAll, "", m.Options.Times)
	for _, c := range sortedConns(m.Conns) {
		add(timesSource, c.Name, c.Times)
	}
	var names []string
	for name := range m.Options.SiteTimes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		add(timesSite, name, m.Options.SiteTimes[name])
	}
	for _, d := range sortedDests(m.Dests) {
		add(timesDest, d.Name, d.Times)
	}
	names = names[:0]
	for name := range m.Waves {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		add(timesWave, name, m.Waves[name].times())
	}
	own := 0
	for _, j := range m.Jobs {
		if j.State == "done" {
			continue
		}
		if j.times() != nil {
			own++
		}
		if !running(j) || j.final || len(list) == 0 {
			continue
		}
		uses := m.speedOf(j).uses(m.countsReads(j, m.timesAt(j, now))) / 1000
		for _, by := range m.timesOf(j) {
			if i, ok := at[by.key()]; ok {
				list[i].Copies++
				list[i].UsesMbps += uses
			}
		}
	}
	for i := range list {
		list[i].UsesMbps = trace.Round(list[i].UsesMbps, 1)
	}
	zone := m.nameZone(asked)
	return map[string]interface{}{"times": list, "machines": own, "places": m.timesPlaces(), "zone": zoneSaid(zone), "seen": m.hoursSeen(zone)}
}

// timesPlaces: the other sites from which agents in machines report. m.mu held.
func (m *Manager) timesPlaces() []TimesPlace {
	rounds, count := m.placeRounds(), map[string]int{}
	for _, n := range m.Nodes {
		if at := agentPlace(n); at != "" && farSite(n, rounds) != "" {
			count[at]++
		}
	}
	out := []TimesPlace{}
	for at, n := range count {
		out = append(out, TimesPlace{at, n})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// zoneSaid is l as zoneOf reads it.
func zoneSaid(l *time.Location) string {
	return orText(strings.TrimPrefix(l.String(), "UTC"), "UTC") // "UTC+07:00" was made of "+07:00"
}
