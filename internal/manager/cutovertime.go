package manager

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"time"

	"hcimig/internal/transfer"
)

// What hcimig knows of a time for a cutover, for whoever plans one (GET
// /api/jobs/<id>/cutover-time, /api/waves/<wave>/cutover-time and
// /api/app-groups/<group>/cutover-time): in which hours around it least changes on the
// machine and in which most does, whether the time itself is among the busiest, which jobs of the
// machine are due then (duejobs.go), and when a wave or a group is finished (finish.go).
//
// Nobody has to set anything up for that: a copy says how much has changed since the one
// before it. The list of a machine's copies ends after fifty, which are two days, so the
// amounts of two weeks are kept apart from it (Hourly). Little change does not mean that
// nobody works on a machine, so it is never said that way, and nothing waits for it.

// Hourly is what changed on a source in each hour, as its copies found it.
type Hourly struct {
	From time.Time `json:"from"` // the hour of the first number
	To   time.Time `json:"to"`   // when the last of these copies began: later changes it has not seen
	MB   []int     `json:"mb"`   // MiB in each hour; -1: not known
}

const (
	hourlyKept = 14 * 24
	// hourlyApart: copies that are further apart do not tell in which hours it changed. (Every
	// four hours is what the console offers, and a copy takes its time too.)
	hourlyApart = 5 * time.Hour
)

// noteHours takes what the good copy that has just ended found changed. m.mu held.
func (j *Job) noteHours(res *transfer.SendResult) {
	n := len(j.Passes) - 1
	p, h := &j.Passes[n], j.Hourly
	if h == nil || !p.Start.After(h.To) || p.Start.Sub(h.To) > hourlyKept*time.Hour {
		at := p.Start.UTC()
		j.Hourly = &Hourly{From: at.Truncate(time.Hour), To: at, MB: []int{-1}}
		return
	}
	// A verify, and a copy that found the source's record wrong, also send what had been
	// wrong for longer. A machine that is off changes nothing.
	known := res != nil && p.Start.Sub(h.To) <= hourlyApart && !p.Rehash && !p.ReportWrong && !p.SourceOff && p.RecordMissed == 0 && p.UnnamedZeros == 0
	var bytes int64
	if known {
		for _, d := range res.Disks {
			if d.Named > 0 || d.Written == 0 && readByRecord(d) {
				bytes += d.Named // since the last good copy, whatever broke off after it
				continue
			}
			bytes += d.SentBytes
			known = known && j.Passes[n-1].OK && !j.Passes[n-1].FromCopy
		}
	}
	h.add(p.Start.UTC(), float64(bytes)/(1<<20), known)
}

// add: from h.To to that moment, so many MiB changed.
func (h *Hourly) add(to time.Time, mb float64, known bool) {
	took := to.Sub(h.To)
	for t := h.To.Truncate(time.Hour); !t.After(to); t = t.Add(time.Hour) {
		i := int(t.Sub(h.From) / time.Hour)
		if i == len(h.MB) {
			h.MB = append(h.MB, 0)
		}
		from, until := t, t.Add(time.Hour)
		if from.Before(h.To) {
			from = h.To
		}
		if until.After(to) {
			until = to
		}
		if !known {
			h.MB[i] = -1
		} else if h.MB[i] >= 0 {
			h.MB[i] += int(math.Round(mb * float64(until.Sub(from)) / float64(took)))
		}
	}
	h.To = to
	if n := len(h.MB) - hourlyKept; n > 0 {
		h.MB, h.From = append([]int(nil), h.MB[n:]...), h.From.Add(time.Duration(n)*time.Hour)
	}
}

// dayHours is what usually changes on a machine in each hour of the day, in MiB: the middle
// of what was found in that hour on at least two days. Working days and weekends count
// apart; one of which nothing is known yet is taken to be like the other.
type dayHours struct {
	mb     [2][24]int // [1]: Saturday and Sunday; -1: not known
	unseen [2]bool    // no two such days yet
	days   int
}

func weekend(t time.Time) int {
	if d := t.Weekday(); d == time.Saturday || d == time.Sunday {
		return 1
	}
	return 0
}

// byDay works them out by the clock of l.
func (h *Hourly) byDay(l *time.Location) *dayHours {
	var seen [2][24][]int
	days := [2]map[string]bool{{}, {}}
	for i, mb := range h.MB {
		t := h.From.Add(time.Duration(i) * time.Hour)
		if mb < 0 || t.Add(time.Hour).After(h.To) {
			continue
		}
		t = t.In(l)
		k := weekend(t)
		seen[k][t.Hour()] = append(seen[k][t.Hour()], mb)
		days[k][t.Format("2006-01-02")] = true
	}
	out := &dayHours{days: len(days[0]) + len(days[1])}
	for k := range seen {
		out.unseen[k] = len(days[k]) < 2
		for c := range seen[k] {
			l := seen[k][c]
			if len(l) < 2 {
				l = append(append([]int(nil), seen[0][c]...), seen[1][c]...)
			}
			out.mb[k][c] = middle(l)
		}
	}
	return out
}

// middle: the median of at least two; -1: there are fewer.
func middle(l []int) int {
	n := len(l)
	if n < 2 {
		return -1
	}
	sort.Ints(l)
	return (l[(n-1)/2] + l[n/2]) / 2
}

// usual is what byDay has for the hour of the day in which t lies, without the rest of it.
func (h *Hourly) usual(t time.Time, l *time.Location) int {
	var same, all []int
	k := weekend(t.In(l))
	for i := (int(t.Sub(h.From)/time.Hour)%24 + 24) % 24; i < len(h.MB); i += 24 {
		if at := h.From.Add(time.Duration(i) * time.Hour); h.MB[i] >= 0 && !at.Add(time.Hour).After(h.To) {
			if all = append(all, h.MB[i]); weekend(at.In(l)) == k {
				same = append(same, h.MB[i])
			}
		}
	}
	if len(same) < 2 {
		same = all
	}
	return middle(same)
}

// busier: how much longer a copy of j takes that brings over what its source writes in span before
// at, where more changes in that hour of the day than changed before its last copy. 0: not more, or
// its copies do not tell.
func (j *Job) busier(at time.Time, span time.Duration, l *time.Location) time.Duration {
	if j.Hourly == nil || span <= 0 {
		return 0
	}
	last, line := writtenIn(j, span), j.lineMbps()
	then := float64(j.Hourly.usual(at.Add(-span/2), l)) * (1 << 20) * span.Hours()
	if last < 0 || line <= 0 || then <= last {
		return 0
	}
	return ofSeconds(wireMbit(int64(then-last)) / line)
}

// at: what usually changes in the hour that begins with t, a time of the clock on the wall.
func (d *dayHours) at(t time.Time) int { return d.mb[weekend(t)][t.Hour()] }

// ChangeHours: when least and most changes on a machine, or on several together, within a day
// around the time that was asked about.
type ChangeHours struct {
	Days     int    `json:"days"`             // the copies of so many days say so (of several machines: the fewest)
	Machines int    `json:"machines"`         // so many of them
	Unseen   string `json:"unseen,omitempty"` // weekend, workday: no such day was among them, it is taken to be like the others
	// Least, Most: absent where it makes no difference.
	Least *ChangeSpan `json:"least,omitempty"`
	Most  *ChangeSpan `json:"most,omitempty"`
	// Busy: on so many machines about as much changes within an hour from the time asked about as at
	// their busiest; Bytes: on them, in an hour.
	Busy  int      `json:"busy,omitempty"`
	Names []string `json:"names,omitempty"`
	Bytes int64    `json:"bytes,omitempty"`
}

// ChangeSpan is a stretch of hours. Bytes: what changes in an hour of it. Busy: machines that
// are near their own busiest at its beginning all the same.
type ChangeSpan struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Bytes int64     `json:"bytes"`
	Busy  []string  `json:"busy,omitempty"`
}

const (
	changesBefore = 6 * time.Hour // so long before the time asked about the day begins that is looked at
	changesHours  = 2             // the shortest stretch: a cutover and a look at the new VM
	changesKnown  = 6             // of so many hours of the day something is known, else nothing is said
	changesTimes  = 4             // so many times as much, and
	changesMB     = 50            // so many MiB more in an hour, make a difference
	changesNames  = 3
)

// hoursOf is a machine and what its copies found.
type hoursOf struct {
	name string
	h    Hourly
	day  *dayHours
	peak int // the most that changes in an hour of the day that is looked at
}

// look works out the day around at by the clock of l. ok: enough of it is known; differs: it makes
// a difference on this machine when it is cut over.
func (x *hoursOf) look(at time.Time, l *time.Location) (ok, differ bool) {
	x.day = x.h.byDay(l)
	vals, known := make([]float64, 24), 0
	for k := range vals {
		v := x.day.at(at.Add(time.Duration(k)*time.Hour - changesBefore).In(l))
		if vals[k] = float64(v); v >= 0 {
			known++
		}
		if v > x.peak {
			x.peak = v
		}
	}
	low := quietLevel(vals)
	return known >= changesKnown, low >= 0 && differs(low, float64(x.peak), float64(x.peak)-low)
}

// busy: whether about as much changes in one of the two hours in which the one after at lies as in
// the busiest, and how much, in MiB.
func (x *hoursOf) busy(at time.Time, l *time.Location) (bool, int) {
	v := x.day.at(at.Truncate(time.Hour).In(l))
	if n := x.day.at(at.Add(time.Hour - time.Second).Truncate(time.Hour).In(l)); n > v {
		v = n
	}
	return 2*v >= x.peak, v
}

// changeHours works it out for these machines: the hours from..to, and the time at. nil: their
// copies do not tell, or it makes no difference.
func changeHours(ms []hoursOf, at, from, to time.Time, l *time.Location) *ChangeHours {
	out := &ChangeHours{}
	var all, differ []*hoursOf
	var unseen, days [2]bool
	for i := range ms {
		x := &ms[i]
		ok, d := x.look(at, l)
		if !ok {
			continue
		}
		all = append(all, x)
		if out.Machines++; out.Days == 0 || x.day.days < out.Days {
			out.Days = x.day.days
		}
		unseen[0], unseen[1] = unseen[0] || x.day.unseen[0], unseen[1] || x.day.unseen[1]
		if !d {
			continue
		}
		differ = append(differ, x)
		if yes, mb := x.busy(at, l); yes {
			out.Busy++
			out.Bytes += int64(mb) << 20
			if len(out.Names) < changesNames {
				out.Names = append(out.Names, x.name)
			}
		}
	}
	// The quietest hours are those in which each is farthest from its own busiest: else the largest
	// one alone would decide.
	first := from.Truncate(time.Hour)
	if first.Before(from) {
		first = first.Add(time.Hour)
	}
	var share, mb []float64
	for t := first; !t.Add(time.Hour).After(to); t = t.Add(time.Hour) {
		c, sum, known, bytes := t.In(l), 0.0, 0, 0
		for _, x := range differ {
			if v := x.day.at(c); v >= 0 {
				sum, known = sum+float64(v)/float64(x.peak), known+1
			}
		}
		for _, x := range all {
			if v := x.day.at(c); v > 0 {
				bytes += v
			}
		}
		days[weekend(c)] = true
		if 2*known < len(differ) || known == 0 {
			share, mb = append(share, -1), append(mb, -1)
			continue
		}
		share, mb = append(share, sum/float64(known)), append(mb, float64(bytes))
	}
	if days[1] && unseen[1] {
		out.Unseen = "weekend"
	} else if days[0] && unseen[0] {
		out.Unseen = "workday"
	}
	if a, b := quietHours(share, int(at.Truncate(time.Hour).Sub(first)/time.Hour)); b > 0 {
		c, d := peakHours(mb)
		if differs(quietLevel(share), share[peakAt(share)], mean(mb[c:d])-mean(mb[a:b])) {
			span := func(a, b int) *ChangeSpan {
				return &ChangeSpan{From: first.Add(time.Duration(a) * time.Hour).UTC(), To: first.Add(time.Duration(b) * time.Hour).UTC(), Bytes: int64(mean(mb[a:b]) * (1 << 20))}
			}
			out.Least, out.Most = span(a, b), span(c, d)
			for _, x := range differ {
				if yes, _ := x.busy(out.Least.From, l); yes && len(out.Least.Busy) < changesNames {
					out.Least.Busy = append(out.Least.Busy, x.name)
				}
			}
		}
	}
	if out.Least == nil && out.Busy == 0 {
		return nil
	}
	return out
}

// differs: the busiest hours are worth a word beside the quietest. more: what changes in an hour
// of them beyond that, in MiB.
func differs(least, most, more float64) bool { return most >= changesTimes*least && more >= changesMB }

func mean(l []float64) float64 {
	sum := 0.0
	for _, v := range l {
		sum += v
	}
	return sum / float64(len(l))
}

// quietLevel: what changes in the quietest hours of l, changesHours in a row; -1: not known. Below 0 in l:
// not known.
func quietLevel(l []float64) float64 {
	out := -1.0
	for i := 0; i+changesHours <= len(l); i++ {
		s, ok := 0.0, true
		for _, v := range l[i : i+changesHours] {
			s, ok = s+v, ok && v >= 0
		}
		if s /= changesHours; ok && (out < 0 || s < out) {
			out = s
		}
	}
	return out
}

// quietHours: of the stretches [a, b) of l that are about as quiet as the quietest hours, the one
// nearest to hour by, of two that are as near the later one; b = 0: there is none.
func quietHours(l []float64, by int) (a, b int) {
	quiet, far := quietLevel(l), 0
	if quiet < 0 {
		return 0, 0
	}
	quiet = math.Max(2*quiet, l[peakAt(l)]/50)
	for i := 0; i < len(l); i++ {
		from := i
		for i < len(l) && l[i] >= 0 && l[i] <= quiet {
			i++
		}
		away := 0
		if by < from {
			away = from - by
		} else if by >= i {
			away = by - i + 1
		}
		if i-from >= changesHours && (b == 0 || away <= far) {
			a, b, far = from, i, away
		}
	}
	return a, b
}

// peakAt: where most of l is.
func peakAt(l []float64) int {
	at := 0
	for i := range l {
		if l[i] > l[at] {
			at = i
		}
	}
	return at
}

// peakHours: the stretch [a, b) around the most of l in which there is at least half as much.
func peakHours(l []float64) (a, b int) {
	a = peakAt(l)
	half := l[a] / 2
	for b = a + 1; b < len(l) && l[b] >= half; b++ {
	}
	for a > 0 && l[a-1] >= half {
		a--
	}
	return a, b
}

// CutoverTime is what hcimig knows of a time for a cutover. Finish: of several machines, when all are
// finished (finish.go). Due: jobs of the machine that it would cut into; OwnTimes: programs whose jobs
// do not show (duejobs.go). Take: the time to offer instead, where there is a better one.
type CutoverTime struct {
	At       time.Time    `json:"at"`
	Finish   *Finish      `json:"finish,omitempty"`
	Changes  *ChangeHours `json:"changes,omitempty"`
	Due      *DueJobs     `json:"due,omitempty"`
	OwnTimes *OwnTimes    `json:"own_times,omitempty"`
	Take     *time.Time   `json:"take,omitempty"`
}

// hCutoverTime answers for the machines that of names (the error: there is no such thing for this
// account), of a wave for its window; group: they are those of an application group. Without ?at= it is
// about now.
func (m *Manager) hCutoverTime(w http.ResponseWriter, r *http.Request, group bool, of func() ([]*Job, *Wave, error)) {
	var at time.Time
	if s := r.URL.Query().Get("at"); s != "" {
		var err error
		if at, err = time.Parse(time.RFC3339, s); err != nil {
			fail(w, 400, fmt.Errorf("at: %q is not a time such as 2026-01-31T20:00:00+07:00", s))
			return
		}
	}
	m.mu.Lock()
	now := m.now()
	if at.Before(now) {
		at = now
	}
	from := at.Add(-changesBefore)
	if from.Before(now) {
		from = now
	}
	to := from.Add(24 * time.Hour)
	js, wv, err := of()
	if err != nil {
		m.mu.Unlock()
		fail(w, 404, err)
		return
	}
	l := reqZone(r)
	if l == nil {
		l = m.nameZone(nil)
	}
	var start, end time.Time
	var fin *Finish
	if wv != nil || group {
		fin = m.finishOf(js, at)
		_, start, end = m.windowAt(js, at)
	}
	if wv != nil && wv.WindowStart != nil {
		start = *wv.WindowStart
	}
	if wv != nil && wv.WindowEnd != nil {
		end = *wv.WindowEnd
	}
	if from.Before(start) {
		from = start
	}
	if !end.IsZero() && to.After(end) {
		to = end
	}
	last := to // to begin at, and be finished in time
	if fin != nil && !end.IsZero() {
		if by := end.Add(-fin.takes); by.Before(last) {
			last = by
		}
	}
	var ms []hoursOf
	var ds []*dueOf
	for _, j := range js {
		if d := m.dueOf(j); d != nil {
			ds = append(ds, d)
		}
		if h := j.Hourly; h != nil && j.State != "done" && j.State != "cutover" {
			ms = append(ms, hoursOf{name: j.Name, h: Hourly{h.From, h.To, append([]int(nil), h.MB...)}})
		}
	}
	m.mu.Unlock()
	sort.Slice(ms, func(a, b int) bool { return ms[a].name < ms[b].name })
	sort.Slice(ds, func(a, b int) bool { return ds[a].name < ds[b].name })
	a, b := from, to
	if at.Before(a) { // of a wave: outside of its window
		a = at
	}
	if at.After(b) {
		b = at
	}
	due := dueWithin(ds, a, b)
	out := CutoverTime{At: at.UTC(), Finish: fin, Changes: changeHours(ms, at, from, to, l), Due: due.at(at), OwnTimes: ownTimes(ds)}
	out.Take = takeTime(at, from, last, out.Changes, due)
	if out.Take == nil && fin != nil && fin.BeginBy != nil {
		out.Take = due.near(*fin.BeginBy, from, *fin.BeginBy)
	}
	writeJSON(w, 200, out)
}
