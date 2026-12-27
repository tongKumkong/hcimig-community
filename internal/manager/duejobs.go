package manager

import (
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// What a source starts by itself around the time of its cutover (inventory.Scheduled): the closing
// of a day, a backup, a file that is sent to a bank. A job that the final copy cuts into is not
// finished on the new VM, and one whose time comes while neither of the two machines runs is not
// started. And a source that stays on beside its new VM does all of its jobs a second time.
//
// That is said where a time is chosen and where a cutover is ordered, for the jobs that were really
// found on this machine and are due then. Nothing waits for them, and nothing is stopped or changed
// on the source: whether one matters is known by whoever set it up.

const (
	dueNamed = 3
	dueLong  = time.Hour        // so long a job may run whose last time is not known
	dueLeast = 30 * time.Minute // the least that a cutover is taken to last
	dueApart = 3 * time.Hour    // one that starts again within that time is not worth a word
	dueStep  = 15 * time.Minute
)

// DueJob is one job that a cutover at a time cuts into.
type DueJob struct {
	Name    string    `json:"name"`
	Machine string    `json:"machine,omitempty"` // of several machines: on which one
	At      time.Time `json:"at"`                // when it starts, or started
	TookS   int64     `json:"took_s,omitempty"`  // about how long it took last; 0: not known
}

// DueJobs: those of one machine or of several together, by their time; More: so many besides these.
type DueJobs struct {
	Jobs []DueJob `json:"jobs"`
	More int      `json:"more,omitempty"`
}

// SomeNames is a list of which only the first are named.
type SomeNames struct {
	Names []string `json:"names"`
	N     int      `json:"n"` // of all
}

func someNames(l []string) *SomeNames {
	if len(l) == 0 {
		return nil
	}
	out := &SomeNames{Names: l, N: len(l)}
	if len(l) > dueNamed {
		out.Names = l[:dueNamed]
	}
	return out
}

// dueOf is a machine, what it starts by itself, and how long its cutover may take.
type dueOf struct {
	name string
	jobs []inventory.ScheduledJob
	zone *time.Location
	long time.Duration
}

// scheduledOf: what the source of j starts by itself, nil where nobody can say. m.mu held.
func (m *Manager) scheduledOf(j *Job) *inventory.Scheduled {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil {
		return nil
	}
	return inventory.CleanScheduled(src.Machine.Scheduled)
}

// scheduledFromLook takes it from a look at the copied disks of a source that nothing of hcimig
// runs in. A look that recognised no system says nothing. m.mu held.
func scheduledFromLook(src *Node, g *inventory.GuestLook) {
	if src == nil || src.Machine == nil || g.Platform == "" || g.Facts == nil {
		return
	}
	src.SeenScheduled = g.Facts.Scheduled
	src.Machine = seenOS(src, src.Machine)
}

// startNames: the names of all of them, nil for none.
func startNames(s *inventory.Scheduled) *SomeNames {
	var l []string
	for i := 0; s != nil && i < len(s.Jobs); i++ {
		l = append(l, s.Jobs[i].Name)
	}
	return someNames(l)
}

// dueOf: nil where nothing is known, or where the source does not run: nothing starts there. m.mu held.
func (m *Manager) dueOf(j *Job) *dueOf {
	s := m.scheduledOf(j)
	if s == nil || len(s.Jobs) == 0 || !m.srcServes(j) || j.State == "done" || j.State == "cutover" {
		return nil
	}
	d := &dueOf{name: j.Name, jobs: s.Jobs, zone: zoneOf(s.Zone), long: dueLeast}
	if d.zone == nil {
		return nil
	}
	if f := m.forecastFor(j); f != nil {
		if l := time.Duration(2 * (f.Seconds + f.UpSeconds) * float64(time.Second)); l > d.long {
			d.long = l
		}
	}
	return d
}

// dueSpan: a cutover that begins between from and to cuts into job.
type dueSpan struct {
	from, to time.Time
	job      DueJob
}

// spans: those of its jobs for a cutover that begins between from and to.
func (d *dueOf) spans(from, to time.Time) (out []dueSpan) {
	for i := range d.jobs {
		s := &d.jobs[i]
		took := time.Duration(s.TookS) * time.Second
		if took == 0 {
			took = dueLong
		}
		starts := s.Between(from.Add(-took-dueApart), to.Add(d.long+dueApart), d.zone)
		for k, at := range starts {
			if k+1 < len(starts) && starts[k+1].Sub(at) <= dueApart || k > 0 && at.Sub(starts[k-1]) <= dueApart || !at.Before(to.Add(d.long)) {
				continue
			}
			out = append(out, dueSpan{at.Add(-d.long), at.Add(took), DueJob{Name: s.Name, At: at.UTC(), TookS: s.TookS}})
		}
	}
	return out
}

// dueList is what these machines start by themselves, for cutovers that begin within a stretch of time.
type dueList struct {
	spans []dueSpan
}

func dueWithin(ds []*dueOf, from, to time.Time) *dueList {
	out := &dueList{}
	for _, d := range ds {
		l := d.spans(from, to)
		for i := range l {
			if len(ds) > 1 {
				l[i].job.Machine = d.name
			}
		}
		out.spans = append(out.spans, l...)
	}
	return out
}

// at: the jobs that a cutover at t cuts into, nil for none.
func (d *dueList) at(t time.Time) *DueJobs {
	var l []DueJob
	for i := range d.spans {
		if s := &d.spans[i]; t.After(s.from) && t.Before(s.to) {
			l = append(l, s.job)
		}
	}
	if l == nil {
		return nil
	}
	sort.Slice(l, func(a, b int) bool {
		if !l[a].At.Equal(l[b].At) {
			return l[a].At.Before(l[b].At)
		}
		return l[a].Machine+"\x00"+l[a].Name < l[b].Machine+"\x00"+l[b].Name
	})
	out := &DueJobs{Jobs: l}
	if n := len(l) - dueNamed; n > 0 {
		out.Jobs, out.More = l[:dueNamed], n
	}
	return out
}

// near: the first quarter of an hour from at on at which none is due, else the last one before it, of
// those from from to to; nil for none.
func (d *dueList) near(at, from, to time.Time) *time.Time {
	t := at
	if t.Before(from) {
		t = from
	}
	if t.Truncate(dueStep) != t {
		t = t.Truncate(dueStep).Add(dueStep)
	}
	for s := t; !s.After(to); s = s.Add(dueStep) {
		if d.at(s) == nil {
			s = s.UTC()
			return &s
		}
	}
	if t.After(to) {
		t = to.Truncate(dueStep)
	}
	for ; !t.Before(from); t = t.Add(-dueStep) {
		if d.at(t) == nil {
			t = t.UTC()
			return &t
		}
	}
	return nil
}

// takeTime: the time that is offered instead of at, between from and to: one in the hours in which
// least changes and at which no job is due, else only one without a job. nil: at is as good as any,
// or no better one is known.
func takeTime(at, from, to time.Time, c *ChangeHours, d *dueList) *time.Time {
	due := d.at(at) != nil
	if c != nil && c.Least != nil {
		quiet, last := c.Least.From, c.Least.To.Add(-time.Hour) // the hour after it is a quiet one too
		if last.After(to) {
			last = to
		}
		if in := !at.Before(quiet) && at.Before(c.Least.To); in && !due && (c.Busy == 0 || !at.After(last)) {
			return nil
		}
		if t := d.near(at, quiet, last); t != nil {
			return t
		}
	}
	if !due {
		return nil
	}
	return d.near(at, from, to.Add(-dueLeast))
}

// OwnTimes: programs that start jobs of their own at times that hcimig does not see. Machines: on
// which of several.
type OwnTimes struct {
	Programs []string   `json:"programs"`
	Machines *SomeNames `json:"machines,omitempty"`
}

func ownTimes(ds []*dueOf) *OwnTimes {
	out := &OwnTimes{}
	var on []string
	for _, d := range ds {
		has := false
		for _, s := range d.jobs {
			if !s.Elsewhere {
				continue
			}
			has = true
			name := s.Name
			if len(ds) > 1 { // without its instance
				name, _, _ = strings.Cut(name, " (")
			}
			if !contains(out.Programs, name) {
				out.Programs = append(out.Programs, name)
			}
		}
		if has {
			on = append(on, d.name)
		}
	}
	if on == nil {
		return nil
	}
	if len(ds) > 1 {
		out.Machines = someNames(on)
	}
	return out
}
