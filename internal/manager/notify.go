package manager

// Notifications: people are told when hcimig needs them, without watching
// the console.
//
// Where they go (an admin sets it, Settings > Notifications): any number of
// destinations, each a webhook (an HTTPS POST of a small JSON document; a
// chat tool that takes {"text": ...} works as it is), LINE (notifyline.go) or
// email through the customer's own SMTP relay. Each destination names the
// kinds of event it wants.
//
// What is told. There is one definition of "needs you" in the manager: the
// rows of GET /api/machines (machines.go), whose group "problem" and cause
// are what Today shows. The watcher here reads those same rows every
// notifyWatchEvery and tells about a machine when it ENTERS that group (or
// its cause changes), never again while it stays there. A machine whose
// source, new VM or collector only stopped reporting is told about when it
// has been so for offline_minutes: a restart is not news. The milestones
// come from the same rows: a machine whose status becomes "done" (a
// cutover finished), a wave in which nothing moves by itself any more (a
// wave finished, with its counts). Other parts of the manager can tell
// through Manager.notify.
//
// What exists when the manager starts, or when the first destination is
// added, is the base line: nothing of it is told (a restart must not send
// every open problem again).
//
// At enterprise size: events are gathered for gather_seconds and sent as
// one message per kind and cause, with a count and the first names ("14
// machines need you. The collector or Hyper-V host c1 is not reporting in.
// Machines: a, b, c, d, e and 9 more"); a
// destination gets per_hour messages an hour at most, the last one of an
// hour says that no more come, and the first one afterwards says how many
// were not sent. Sending never happens under the manager's lock and never
// waits for it: a destination that hangs holds up its own messages only,
// its line is bounded, and no migration step waits for a message.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/textproto"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// The first values; all three are settings (gather_seconds, per_hour,
// offline_minutes) and none was measured at a real site yet.
const (
	notifyGatherDefault  = 30 // seconds events are gathered before they are sent
	notifyPerHourDefault = 30 // messages one destination gets in an hour
	notifyOfflineDefault = 10 // minutes something is silent before that is told
	notifyQueueMax       = 5000
	notifyDestMax        = 20
	notifyPendingMax     = 100 // messages waiting for one destination
	notifyListMax        = 20  // machines in a message's list
)

// Tests shorten these.
var (
	notifyStep       = time.Second      // the notifier's own tick (its own lock only)
	notifyWatchEvery = 15 * time.Second // how often the rows are looked at
	notifyRetry      = []time.Duration{0, 5 * time.Second, 30 * time.Second}
	notifyTimeout    = 15 * time.Second
	// notifyManual: the loop is not started; a test looks and sends itself.
	notifyManual = false
)

// The categories a destination chooses from, and the kinds in each.
var notifyCategories = []string{"problem", "offline", "platform", catStart, "cutover-done", "wave-done"}

// notifyFirst: what one is told that was told everything before 2026-12-27.
var notifyFirst = []string{"problem", "offline", "platform", "cutover-done", "wave-done"}

// NotifySettings is what Settings > Notifications holds.
type NotifySettings struct {
	Destinations   []*NotifyDest `json:"destinations,omitempty"`
	GatherSeconds  int           `json:"gather_seconds,omitempty"`
	PerHour        int           `json:"per_hour,omitempty"`
	OfflineMinutes int           `json:"offline_minutes,omitempty"`
	// Told: what was said of planned cutovers, by the machine's id (notifytold.go). Not in an answer of the API.
	Told map[string]*startTold `json:"told,omitempty"`
}

// NotifyDest is one destination. The address of a webhook, its shared
// secret, an SMTP password and a LINE token are not here: they are kept with
// the sign-ins (secret names notify/<id>/url and notify/<id>/secret).
type NotifyDest struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"` // webhook | email | line
	Off  bool   `json:"off,omitempty"`
	// Events: the categories it wants; empty: notifyFirst.
	Events []string `json:"events,omitempty"`
	// Zone: the time zone of whoever saved it last, for the times that people plan by.
	Zone string `json:"zone,omitempty"`
	// Webhook: Where is the address as it is shown (outWhere).
	Where       string `json:"where,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// Email.
	Host string   `json:"host,omitempty"`
	Port int      `json:"port,omitempty"`
	TLS  string   `json:"tls,omitempty"` // starttls (default) | tls | none
	User string   `json:"user,omitempty"`
	From string   `json:"from,omitempty"`
	To   []string `json:"to,omitempty"` // LINE: the ids of people and groups

	Created time.Time `json:"created"`
	By      string    `json:"by,omitempty"`
}

// NotifyResult: how the last message to a destination went.
type NotifyResult struct {
	At    time.Time `json:"at"`
	OK    bool      `json:"ok"`
	Kind  string    `json:"kind"`
	Error string    `json:"error"`
}

// notifyEvent is one thing to tell.
type notifyEvent struct {
	Kind, Category string
	At             time.Time
	ID, Name, Wave string // the machine ("" for a wave or a thing of the manager)
	Cause, Detail  string
	Asked          bool   // cutover.missed: a person had ordered it for now (PlanMiss.Asked)
	Group          string // the application group it is about
	Text           string // set by Manager.notify
	Counts         *waveNotifyCounts
	start          *startSaid // of a planned cutover (notifystart.go)
	whose
}

type waveNotifyCounts struct {
	Machines int `json:"machines"`
	Done     int `json:"done"`
	Problems int `json:"problems"`
}

// notifyMachine names a machine in a message.
type notifyMachine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	whose
}

// NotifyMessage is the JSON document a webhook gets (docs/api.md,
// "Notifications"). Fields are only ever added.
type NotifyMessage struct {
	Version  int       `json:"version"`
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Category string    `json:"category"`
	Time     time.Time `json:"time"`
	Manager  struct {
		ID   string `json:"id"`
		Name string `json:"name,omitempty"`
	} `json:"manager"`
	Text      string            `json:"text"`
	Count     int               `json:"count"`
	Machine   *notifyMachine    `json:"machine,omitempty"`
	Machines  []notifyMachine   `json:"machines,omitempty"`
	Wave      string            `json:"wave,omitempty"`
	AppGroup  string            `json:"app_group,omitempty"`
	Cause     string            `json:"cause,omitempty"`
	CauseText string            `json:"cause_text,omitempty"`
	Detail    string            `json:"detail,omitempty"`
	Counts    *waveNotifyCounts `json:"counts,omitempty"`
	Cutover   *NotifyCutover    `json:"cutover,omitempty"`
	Link      string            `json:"link,omitempty"`
	// HeldBack: messages this destination did not get in the hour before
	// (its limit). LimitReached: this is the last one of this hour.
	HeldBack     int  `json:"held_back,omitempty"`
	LimitReached bool `json:"limit_reached,omitempty"`
	Test         bool `json:"test,omitempty"`
}

// seenRow is what the watcher remembers of one machine.
//
// One stretch of trouble is one problem: from the moment a machine needs a
// person until it is fine again (or cut over). Its cause may change on the
// way (a failed job whose source went offline and came back, a new VM
// whose silence shows once its source reports again); each kind of event
// is told once in a stretch (toldAs), and a stretch already going when the
// watch began is not told at all (the lab, 2026-12-10: a job failed on 12-05
// was sent as new 39 s after its reader enrolled again, and three new VMs
// silent since 12-05 as "new-vm.silent").
type seenRow struct {
	key   string // "" fine | "done" | kind + "|" + cause
	state string // the job's state at the last look
	wrong int    // and how often something had gone wrong with it (Job.wrongs)
	since time.Time
	told  bool
	// quiet: in trouble when the watch began; nothing of this stretch is
	// told until its job does something, or something new goes wrong with
	// it. kinds: what was told in this stretch.
	quiet bool
	kinds map[string]bool
	miss  time.Time // its planned cutover was dropped then (PlanMiss.When), and no other is planned
}

// toldAs: what is told once in a stretch: a kind of event, and of a failure each
// step. A cutover that waits for its source goes on by itself when that is seen off;
// that it then waits for its hook, or was not started, is another thing to do.
func toldAs(kind, cause string) string {
	if strings.HasPrefix(cause, "failed:") {
		return kind + "|" + cause
	}
	return kind
}

// over: the stretch of trouble ended (the machine is fine or cut over).
func (s *seenRow) over() { s.quiet, s.kinds = false, nil }

// toldKind: this was told already in this stretch (or the stretch is one the
// watch found going).
func (s *seenRow) toldKind(kind, cause string) bool { return s.quiet || s.kinds[toldAs(kind, cause)] }

func (s *seenRow) tell(kind, cause string) {
	s.told = true
	if s.kinds == nil {
		s.kinds = map[string]bool{}
	}
	s.kinds[toldAs(kind, cause)] = true
}

// untell: the event about it was not sent, as that was over by then.
func (s *seenRow) untell(kind, cause string) {
	as := toldAs(kind, cause)
	delete(s.kinds, as)
	if as == kind && strings.HasPrefix(s.key, kind+"|") {
		s.told = false // what is wrong now is of the same kind, and counted as told with it
	}
}

type notifyDestState struct {
	sendMu  sync.Mutex // one message at a time to one destination
	sent    []time.Time
	held    int // not sent because of the hourly limit, not yet said
	pending int
	last    *NotifyResult
	month   *NotifyMonth // LINE
}

// notifier is the notifications' own state, under its own lock (never
// held together with m.mu while sending).
type notifier struct {
	mu        sync.Mutex
	running   bool
	queue     []notifyEvent
	first     time.Time // when the oldest queued event came
	dropped   int
	watched   time.Time
	baselined bool
	seen      map[string]*seenRow
	waveFin   map[string]int // the end of a wave, as it was told: how many were cut over
	dest      map[string]*notifyDestState
	wg        sync.WaitGroup
}

func (s *NotifySettings) gather() time.Duration {
	if s != nil && s.GatherSeconds > 0 {
		return time.Duration(s.GatherSeconds) * time.Second
	}
	return notifyGatherDefault * time.Second
}

func (s *NotifySettings) perHour() int {
	if s != nil && s.PerHour > 0 {
		return s.PerHour
	}
	return notifyPerHourDefault
}

func (s *NotifySettings) offlineAfter() time.Duration {
	if s != nil && s.OfflineMinutes > 0 {
		return time.Duration(s.OfflineMinutes) * time.Minute
	}
	return notifyOfflineDefault * time.Minute
}

// notifyOn: is there a destination that is switched on? m.mu held.
func (m *Manager) notifyOn() bool {
	if m.Notify == nil {
		return false
	}
	for _, d := range m.Notify.Destinations {
		if !d.Off {
			return true
		}
	}
	return false
}

// notify is the entry point for the rest of the manager: tell the
// destinations that want category about a machine (j may be nil), in one
// plain English sentence. It only puts the event in line: it never sends,
// never blocks and never takes m.mu, so it may be called with m.mu held (as
// wherever a job is touched) or without. Categories: problem (a person is
// needed), offline, platform, cutover-start, cutover-done, wave-done. kind is a stable
// name of the event ("cutover.held").
func (m *Manager) notify(category, kind string, j *Job, text string) {
	ev := notifyEvent{Kind: kind, Category: category, At: time.Now().UTC(), Text: text}
	if j != nil {
		ev.ID, ev.Name, ev.Wave, ev.whose = j.ID, j.Name, j.Wave, whoseJob(j)
	}
	m.notifyPush(ev)
}

func (m *Manager) notifyPush(evs ...notifyEvent) {
	n := &m.ntf
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.running {
		return // nobody to tell
	}
	for _, ev := range evs {
		if len(n.queue) >= notifyQueueMax {
			n.dropped++
			continue
		}
		if len(n.queue) == 0 {
			n.first = time.Now()
		}
		n.queue = append(n.queue, ev)
	}
}

// notifyEnsure starts the notifier when a destination is switched on. m.mu
// held (or before the manager is shared).
func (m *Manager) notifyEnsure() {
	if !m.notifyOn() {
		return
	}
	n := &m.ntf
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.running {
		return
	}
	n.running, n.baselined, n.seen, n.waveFin, n.watched = true, false, map[string]*seenRow{}, map[string]int{}, time.Time{}
	m.starts = nil
	if n.dest == nil {
		n.dest = map[string]*notifyDestState{}
	}
	if !notifyManual {
		go m.notifyLoop()
	}
}

func (m *Manager) closedNow() bool {
	m.sv.mu.Lock()
	defer m.sv.mu.Unlock()
	return m.sv.closed
}

// notifyLoop: looks at the rows every notifyWatchEvery and sends what was
// gathered. It ends when no destination is switched on, or with the
// manager.
func (m *Manager) notifyLoop() {
	n := &m.ntf
	for {
		time.Sleep(notifyStep)
		m.mu.Lock()
		on := m.notifyOn()
		gather := m.Notify.gather()
		m.mu.Unlock()
		if !on || m.closedNow() {
			n.mu.Lock()
			n.running, n.queue = false, nil
			n.mu.Unlock()
			return
		}
		n.mu.Lock()
		watch := time.Since(n.watched) >= notifyWatchEvery
		if watch {
			n.watched = time.Now()
		}
		n.mu.Unlock()
		if watch {
			m.notifyWatch(time.Now())
		}
		n.mu.Lock()
		due := len(n.queue) > 0 && time.Since(n.first) >= gather
		fresh := time.Since(n.watched) < 2*notifyStep
		if due && !fresh {
			n.watched = time.Now()
		}
		n.mu.Unlock()
		if due {
			if !fresh {
				// What is sent is checked against the machines as they are
				// now, not as the last look saw them (stillSo).
				m.notifyWatch(time.Now())
			}
			m.notifyFlush()
		}
	}
}

// notifyKind: what a row is to the notifications: the event's kind and
// category, "" when the row needs nobody.
func notifyKind(r *machineRow) (kind, category string) {
	if r.Group != "problem" {
		if r.Plan == "missed" {
			return "cutover.missed", "problem"
		}
		return "", ""
	}
	cause := r.Cause
	if i := strings.IndexByte(cause, ':'); i >= 0 {
		cause = cause[:i]
	}
	switch cause {
	case "pass-session-ended":
		return "", "" // it is ended and tried again within two minutes
	case "collector-offline":
		return "collector.offline", "offline"
	case "source-offline", causeSetBack, "manager-moved", "sites-offline":
		return "source.offline", "offline"
	case "receiver-offline", "vm-late":
		return "new-vm.silent", "offline"
	case "connection-locked", "destination-blocked", "destination-full":
		return "destination.unusable", "platform"
	case "handover":
		return "handover.failed", "problem"
	case causeNotThrough:
		return "machine.failed", "problem"
	case causePlanHeld, "vm-claimed", "vm-new-address", "source-elsewhere":
		// A claimed new VM waits for an answer, also while it is silent.
		return "machine.waiting", "problem"
	case "failed":
		if strings.HasPrefix(r.Cause, "failed:power.source-off") || strings.HasPrefix(r.Cause, "failed:hook.") {
			return "cutover.held", "problem"
		}
		if r.Cause == "failed:"+stepClock {
			return "machine.waiting", "problem"
		}
		return "machine.failed", "problem"
	}
	switch r.Status {
	case "src-offline", "src-offline-idle":
		return "source.offline", "offline"
	case "rcv-offline":
		return "new-vm.silent", "offline"
	case "failed":
		return "machine.failed", "problem"
	}
	return "machine.waiting", "problem"
}

// notifyWatch reads the rows and puts in line what became news since the
// last look. Not under m.mu (m.machines takes it in chunks).
func (m *Manager) notifyWatch(now time.Time) {
	m.mu.Lock()
	offAfter := m.Notify.offlineAfter()
	m.mu.Unlock()
	m.notifyStarts(now) // before what is over by now
	set := m.machines()
	n := &m.ntf
	n.mu.Lock()
	base := !n.baselined
	n.baselined = true
	var evs []notifyEvent
	here := make(map[string]bool, len(set.rows))
	type wc struct{ total, done, problem, other, silent int }
	waves := map[string]*wc{}
	for _, r := range set.rows {
		here[r.ID] = true
		kind, cat := notifyKind(r)
		key := ""
		switch {
		case kind != "":
			key = kind + "|" + r.Cause
		case r.Status == "done":
			key = "done"
		}
		if r.Wave != "" && r.Kind == "job" {
			w := waves[r.Wave]
			if w == nil {
				w = &wc{}
				waves[r.Wave] = w
			}
			w.total++
			switch {
			case r.Status == "done":
				w.done++
			case r.Group == "problem":
				w.problem++
			default:
				w.other++
			}
		}
		s := n.seen[r.ID]
		if s == nil {
			s = &seenRow{key: key, since: now, told: base || key == "done" || key == "", quiet: base && kind != ""}
			switch {
			case !s.quiet:
			case r.atStart:
				s.quiet, s.told = false, false // the start of this manager stopped its cutover
			case r.Cause == causePlanHeld || r.Plan == "held" && strings.HasPrefix(r.Cause, "connection-locked:") || strings.HasPrefix(r.Cause, "failed:"):
				// The first says what will happen, the second hides no other
				// trouble, as a silent source does. What comes of them is news:
				// that the cutover then did not start, or fails elsewhere.
				s.quiet = false
				s.tell(kind, r.Cause)
			case cat == "offline" && now.Sub(r.heard) < offAfter:
				// Silent for less than is waited for: it was not told yet.
				s.quiet, s.told = false, false
			}
			n.seen[r.ID] = s
		} else if s.quiet && r.Cause != causeNotThrough && (r.State != s.state || r.wrongs != s.wrong || r.LastPass != nil && r.LastPass.After(s.since)) {
			// Its job did something since the watch began: what is wrong now is
			// not from before. A source that a cutover had just shut down when the
			// manager was started anew was only silent at the first look. A job can
			// also go on and stop elsewhere between two looks (a short final copy,
			// then a hook that does not answer), or its source, which was to be
			// started when its reader reports again, could not be.
			s.quiet, s.key = false, ""
		}
		s.state, s.wrong = r.State, r.wrongs
		was := s.miss
		if s.miss = (time.Time{}); r.Plan == "missed" {
			s.miss = r.missed.When
		}
		if !base && kind != "cutover.missed" && s.miss.After(was) {
			// It is news beside a trouble that is older: of a source that was silent since the
			// afternoon nobody heard that its cutover in the night did not start.
			evs = append(evs, notifyEvent{Kind: "cutover.missed", Category: "problem", At: now.UTC(), ID: r.ID, Name: r.Name, Wave: r.Wave,
				Detail: r.missed.Why, Asked: r.missed.Asked, Group: r.missed.Group, whose: r.whose})
			if s.kinds == nil {
				s.kinds = map[string]bool{}
			}
			s.kinds["cutover.missed"] = true
		}
		if s.key != key {
			was := s.key
			if key == "" || key == "done" {
				s.over()
			}
			s.key, s.since, s.told = key, now, key == "" || s.toldKind(kind, r.Cause)
			if key == "done" {
				s.told = true
				if !base && was != "done" {
					evs = append(evs, notifyEvent{Kind: "cutover.done", Category: "cutover-done", At: now.UTC(), ID: r.ID, Name: r.Name, Wave: r.Wave, Detail: r.Note, whose: r.whose})
				}
			}
		}
		if kind == "" || s.told {
			continue
		}
		wait := time.Duration(0)
		if cat == "offline" {
			wait = offAfter
		}
		if now.Sub(s.since) < wait {
			if w := waves[r.Wave]; w != nil && r.Kind == "job" {
				w.silent++ // most report again before anybody is told
			}
			continue
		}
		s.tell(kind, r.Cause)
		ev := notifyEvent{Kind: kind, Category: cat, At: now.UTC(), ID: r.ID, Name: r.Name, Wave: r.Wave, Cause: r.Cause, Detail: r.Detail, whose: r.whose}
		if kind == "cutover.missed" {
			ev.Detail, ev.Asked, ev.Group = r.missed.Why, r.missed.Asked, r.missed.Group
		}
		evs = append(evs, ev)
	}
	for id := range n.seen {
		if !here[id] {
			delete(n.seen, id)
		}
	}
	// A wave is finished when nothing in it moves by itself any more and
	// nothing waits for its turn: every machine is cut over, or needs a
	// person. That is told again only when more of them are cut over.
	for name, w := range waves {
		said, was := n.waveFin[name]
		if was && w.done < said { // some went back, or were removed
			n.waveFin[name], said = w.done, w.done
		}
		if w.done == 0 || w.other > 0 || w.silent > 0 && !base || was && w.done == said {
			continue
		}
		n.waveFin[name] = w.done
		if !base {
			evs = append(evs, notifyEvent{Kind: "wave.done", Category: "wave-done", At: now.UTC(), Wave: name,
				Counts: &waveNotifyCounts{Machines: w.total, Done: w.done, Problems: w.problem}})
		}
	}
	for name := range n.waveFin {
		if waves[name] == nil {
			delete(n.waveFin, name)
		}
	}
	n.mu.Unlock()
	if len(evs) > 0 {
		m.notifyPush(evs...)
	}
}

// notifyGroup: the events of one flush that say the same thing.
type notifyGroup struct {
	kind, category, cause, text string
	whose                       string // of all its machines, "" when they differ
	evs                         []notifyEvent
}

// machines: how many it is about.
func (g *notifyGroup) machines() int {
	if s := g.evs[0].start; s != nil {
		return len(s.machines)
	}
	return len(g.evs)
}

// notifyMessages turns gathered events into messages: one per kind and
// cause, most machines first. zone: of the times that people plan by. Pure (tests).
func notifyMessages(evs []notifyEvent, managerID, managerName, console string, now time.Time, zone *time.Location) []*NotifyMessage {
	var order []string
	groups := map[string]*notifyGroup{}
	for i, ev := range evs {
		k := ev.Kind + "\x00" + ev.Cause + "\x00" + ev.Text + "\x00" + ev.Group
		if ev.Kind == "wave.done" {
			k += "\x00" + ev.Wave // one message per wave
		}
		if ev.start != nil {
			k += fmt.Sprint("\x00", i) // it is one message already
		}
		g := groups[k]
		if g == nil {
			g = &notifyGroup{kind: ev.Kind, category: ev.Category, cause: ev.Cause, text: ev.Text}
			groups[k] = g
			order = append(order, k)
		}
		g.evs = append(g.evs, ev)
	}
	sort.SliceStable(order, func(a, b int) bool { return groups[order[a]].machines() > groups[order[b]].machines() })
	var out []*NotifyMessage
	for _, k := range order {
		g := groups[k]
		msg := &NotifyMessage{Version: 1, ID: proto.NewToken()[:16], Kind: g.kind, Category: g.category, Time: now.UTC(), Count: len(g.evs), Cause: g.cause}
		msg.Manager.ID, msg.Manager.Name = managerID, managerName
		if s := g.evs[0].start; s != nil {
			s.fill(msg, console, zone)
			out = append(out, msg)
			continue
		}
		if g.cause != "" {
			msg.CauseText = causeText(g.cause)
		}
		wave, sameWave := g.evs[0].Wave, true
		var on []notifyMachine
		for _, ev := range g.evs {
			if ev.Wave != wave {
				sameWave = false
			}
			if ev.ID != "" {
				on = append(on, notifyMachine{ID: ev.ID, Name: ev.Name, whose: ev.whose})
			}
		}
		var names []string
		names, g.whose = notifyNames(on)
		if msg.Machines = on; len(on) > notifyListMax {
			msg.Machines = on[:notifyListMax]
		}
		if sameWave {
			msg.Wave = wave
		}
		first := g.evs[0]
		msg.AppGroup = first.Group
		if len(g.evs) == 1 && first.ID != "" {
			msg.Machine = &notifyMachine{ID: first.ID, Name: first.Name, whose: first.whose}
			msg.Machines = nil
			msg.Detail = first.Detail
			if console != "" {
				msg.Link = console + "/#/machine/" + pathEscape(first.ID)
			}
		} else if console != "" {
			switch {
			case g.kind == "wave.done" && wave != "":
				msg.Link = console + "/#/waves/" + pathEscape(wave)
			case g.category == "cutover-done":
				msg.Link = console + "/#/machines?view=table&group=done"
			default:
				msg.Link = console + "/#/machines?view=table&group=problem"
			}
		}
		if first.Group != "" && console != "" {
			msg.Link = console + "/#/groups/" + pathEscape(first.Group)
		}
		msg.Counts = first.Counts
		msg.Text = notifyText(g, msg, names)
		out = append(out, msg)
	}
	return out
}

// notifyNames: how a message names these machines, and whose they are: "" where they are not
// all of one, and then each name says it.
func notifyNames(ms []notifyMachine) (names []string, whose string) {
	for i, x := range ms {
		if w := x.words(); i == 0 {
			whose = w
		} else if w != whose {
			whose = ""
			break
		}
	}
	for _, x := range ms {
		name := x.Name
		if w := x.words(); w != "" && whose == "" {
			name += " (" + w + ")"
		}
		names = append(names, name)
	}
	return names, whose
}

// needYou: "1 needs you", "3 need you".
func needYou(n int) string {
	if n == 1 {
		return "1 needs you"
	}
	return fmt.Sprintf("%d need you", n)
}

// notifyText is what a message says, in plain sentences: which machine, what is
// the case, and what its page says of it; of many machines the first names.
func notifyText(g *notifyGroup, msg *NotifyMessage, names []string) string {
	n := len(g.evs)
	first := g.evs[0]
	inWave := ""
	if msg.Wave != "" && g.kind != "wave.done" {
		inWave = " (wave " + msg.Wave + ")"
	}
	if g.whose != "" { // with the wave in one pair of brackets
		inWave = strings.TrimSuffix(inWave, ")") + map[bool]string{true: " (", false: ", "}[inWave == ""] + g.whose + ")"
	}
	list, machines := namesOf(names), ""
	if list != "" {
		machines = ". Machines: " + list
	}
	what := msg.CauseText
	switch {
	case g.text != "":
		if n == 1 || first.ID == "" {
			if first.Name != "" {
				return first.Name + inWave + ": " + g.text
			}
			return g.text
		}
		return fmt.Sprintf("%d machines%s: %s%s", n, inWave, g.text, machines)
	case g.kind == "wave.done":
		c := first.Counts
		switch {
		case c == nil:
			return "Wave " + first.Wave + " is finished"
		case c.Problems > 0:
			return fmt.Sprintf("Wave %s: %d of %d machines are cut over, %s. Nothing in it goes on by itself", first.Wave, c.Done, c.Machines, needYou(c.Problems))
		case c.Machines == 1:
			return fmt.Sprintf("Wave %s is finished: its machine is cut over", first.Wave)
		}
		return fmt.Sprintf("Wave %s is finished: all %d machines are cut over", first.Wave, c.Machines)
	case g.kind == "cutover.done":
		if n == 1 {
			s := first.Name + inWave + " is cut over"
			if first.Detail != "" {
				s += " (" + first.Detail + ")"
			}
			return s
		}
		return fmt.Sprintf("%d machines%s are cut over: %s", n, inWave, list)
	case g.kind == "cutover.missed" && first.Group != "":
		what, left := first.Name, "Its source was"
		if n > 1 {
			what, left = fmt.Sprintf("%d machines", n), "Their sources were"
		}
		return fmt.Sprintf("Application group %s%s: the cutover of %s did not start: %s. %s left as before. Plan it again, or cut the group over now%s", first.Group, inWave, what,
			truncRunes(strings.TrimSuffix(strings.TrimSpace(first.Detail), "."), 300), left, map[bool]string{true: machines}[n > 1])
	case g.kind == "cutover.missed":
		if n > 1 {
			return fmt.Sprintf("%d machines%s: their cutovers did not start. Their sources were left as they were; each machine's page says why%s", n, inWave, machines)
		}
		s := ": its cutover did not start"
		if first.Asked {
			s = ": its cutover did not get to its final copy"
		}
		if d := strings.TrimSuffix(strings.TrimSpace(first.Detail), "."); d != "" {
			s += ": " + truncRunes(d, 300)
		}
		return first.Name + inWave + s + ". The source was left as it was. Plan it again, or cut over now"
	}
	needs, need := " needs you. ", " need you. "
	if first.Cause == causeNotThrough {
		needs, need = ": ", ": " // nothing has to be started
	}
	if n > 1 {
		if what == "" {
			what = "Their pages in the console say why"
		}
		return fmt.Sprintf("%d machines%s%s%s%s", n, inWave, need, what, machines)
	}
	if what == "" {
		what = "Its page in the console says why"
	}
	s := first.Name + inWave + needs + what
	if d := strings.TrimSpace(first.Detail); d != "" && !strings.Contains(what, d) {
		s += ". " + sentenceStart(truncRunes(d, 300))
	}
	return s
}

func pathEscape(s string) string {
	return strings.NewReplacer("%", "%25", " ", "%20", "/", "%2F", "?", "%3F", "#", "%23").Replace(s)
}

// notifyTarget is a destination as the sender needs it: its settings with
// the kept address and secret. Built under m.mu, used without it.
type notifyTarget struct {
	NotifyDest
	url, secret, helo string
	zone              *time.Location
}

// events: the categories it wants.
func (d *NotifyDest) events() []string {
	if len(d.Events) == 0 {
		return notifyFirst
	}
	return d.Events
}

func (d *NotifyDest) wants(category string) bool { return listHas(d.events(), category) }

// notifyTargets: the destinations that are switched on. m.mu held.
func (m *Manager) notifyTargets() []notifyTarget {
	if m.Notify == nil {
		return nil
	}
	var out []notifyTarget
	for _, d := range m.Notify.Destinations {
		if d.Off {
			continue
		}
		out = append(out, m.notifyTarget(d))
	}
	return out
}

func (m *Manager) notifyTarget(d *NotifyDest) notifyTarget {
	return notifyTarget{NotifyDest: *d, url: m.secretGet("notify/" + d.ID + "/url"), secret: m.secretGet("notify/" + d.ID + "/secret"), helo: m.advertise(), zone: m.nameZone(zoneOf(d.Zone))}
}

// stillSo leaves out of the gathered events the state of a machine that is
// over by the time they are sent: the watch saw the machine otherwise since
// (the lab, 2026-12-10: "cutover.held" arrived 15 s after the new VM was
// started, in the same message batch as "cutover.done"). What happened
// (a finished cutover or wave, a line of another part of the manager) is
// always sent. What is left out does not count as told. n.mu held.
func stillSo(evs []notifyEvent, seen map[string]*seenRow) []notifyEvent {
	out := evs[:0:0]
	for _, ev := range evs {
		if ev.ID != "" && ev.Text == "" && ev.Kind != "cutover.done" && ev.Kind != "wave.done" {
			if s := seen[ev.ID]; s == nil || s.key != ev.Kind+"|"+ev.Cause && !(ev.Kind == "cutover.missed" && !s.miss.IsZero()) {
				if s != nil {
					s.untell(ev.Kind, ev.Cause)
				}
				continue
			}
		}
		out = append(out, ev)
	}
	return out
}

// onceEach leaves out of what one receiver gets that a machine is cut over where the same messages
// say that it is migrated and needs a look, with the same reason.
func onceEach(evs []notifyEvent) []notifyEvent {
	look := map[string]bool{}
	for _, ev := range evs {
		if ev.Kind == "check.look" {
			look[ev.ID] = true
		}
	}
	out := evs[:0:0]
	for _, ev := range evs {
		if ev.Kind != "cutover.done" || !look[ev.ID] {
			out = append(out, ev)
		}
	}
	return out
}

// notifyFlush sends what was gathered. Not under m.mu.
func (m *Manager) notifyFlush() {
	n := &m.ntf
	n.mu.Lock()
	evs, dropped := stillSo(n.queue, n.seen), n.dropped
	n.queue, n.dropped = nil, 0
	n.mu.Unlock()
	if len(evs) == 0 {
		return
	}
	m.mu.Lock()
	targets := m.notifyTargets()
	id, name, console := m.ID, m.Name, m.consoleURL()
	perHour := m.Notify.perHour()
	m.mu.Unlock()
	now := time.Now()
	for i := range targets {
		t := targets[i]
		var mine []notifyEvent
		for _, ev := range evs {
			if t.wants(ev.Category) && (ev.start == nil || ev.start.to == nil || listHas(ev.start.to, t.ID)) {
				mine = append(mine, ev)
			}
		}
		if t.Kind != "webhook" { // a program goes by the kinds: it gets both
			mine = onceEach(mine)
		}
		if len(mine) == 0 {
			continue
		}
		msgs := notifyMessages(mine, id, name, console, now, t.zone)
		m.notifyQueue(t, msgs, perHour, dropped)
	}
}

// earlierMessages: how many, as the beginning of a sentence.
func earlierMessages(n int) string {
	if n == 1 {
		return "1 earlier message was"
	}
	return fmt.Sprintf("%d earlier messages were", n)
}

// notifyQueue applies a destination's hourly limit and its bounded line,
// then sends in the background, one message at a time per destination.
func (m *Manager) notifyQueue(t notifyTarget, msgs []*NotifyMessage, perHour, dropped int) {
	n := &m.ntf
	n.mu.Lock()
	ds := n.dest[t.ID]
	if ds == nil {
		ds = &notifyDestState{}
		n.dest[t.ID] = ds
	}
	now := time.Now()
	keep := ds.sent[:0]
	for _, at := range ds.sent {
		if now.Sub(at) < time.Hour {
			keep = append(keep, at)
		}
	}
	ds.sent = keep
	ds.held += dropped
	var send []*NotifyMessage
	for _, msg := range msgs {
		if len(ds.sent) >= perHour || ds.pending >= notifyPendingMax {
			ds.held += 1
			continue
		}
		ds.sent = append(ds.sent, now)
		ds.pending++
		if ds.held > 0 {
			msg.HeldBack = ds.held
			msg.Text = fmt.Sprintf("(%s not sent: this destination gets at most %d an hour. Today in the console shows what needs you.) %s", earlierMessages(ds.held), perHour, msg.Text)
			ds.held = 0
		}
		if len(ds.sent) >= perHour {
			msg.LimitReached = true
			msg.Text += fmt.Sprintf(" (This is message %d of %d this hour. No more come until %s: look at Today in the console.)", perHour, perHour, clockAt(ds.sent[0].Add(time.Hour)))
		}
		send = append(send, msg)
	}
	n.mu.Unlock()
	if len(send) == 0 {
		return
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		ds.sendMu.Lock()
		defer ds.sendMu.Unlock()
		var last error
		for _, msg := range send {
			err := m.notifyDeliver(t, msg, true)
			n.mu.Lock()
			ds.pending--
			ds.last = &NotifyResult{At: time.Now().UTC(), OK: err == nil, Kind: msg.Kind}
			if err != nil {
				ds.last.Error = err.Error()
			}
			n.mu.Unlock()
			if err != nil {
				m.tr.Event(trace.Warn, "notify.send", fmt.Sprintf("a notification could not be sent to %q: %v. Nothing else waits for it", t.Name, err), trace.F{"destination": t.Name, "kind": msg.Kind})
			}
			last = err
		}
		m.notifyCount(t, ds, last)
	}()
}

// notifyDeliver sends one message to one destination; with retry it tries
// again after the pauses of notifyRetry.
func (m *Manager) notifyDeliver(t notifyTarget, msg *NotifyMessage, retry bool) error {
	tries := notifyRetry
	if !retry {
		tries = tries[:1]
	}
	var err error
	for _, pause := range tries {
		if pause > 0 {
			time.Sleep(pause)
			if m.closedNow() {
				return err
			}
		}
		if err = notifySend(t, msg); err == nil {
			return nil
		}
		if permanentRefusal(err) {
			return err
		}
	}
	return err
}

// permanentRefusal: the mail relay answered with a permanent refusal
// (5xx: a recipient it does not take, a sender it may not relay for).
// Trying again gives the same answer, so it is not tried again (the lab,
// 2026-12-10: a 550 was tried three times). A 4xx is temporary and is.
// LINE's refusals say themselves which they are.
func permanentRefusal(err error) bool {
	var lr lineRefused
	if errors.As(err, &lr) {
		return lr.final
	}
	var tp *textproto.Error
	return errors.As(err, &tp) && tp.Code >= 500 && tp.Code < 600
}

// notifySend makes one try.
func notifySend(t notifyTarget, msg *NotifyMessage) error {
	switch t.Kind {
	case "webhook":
		if t.url == "" {
			return errors.New("its address is not kept on this manager any more: enter it again")
		}
		body, _ := json.Marshal(msg)
		res := postOut(outCall{URL: t.url, Fingerprint: t.Fingerprint, Secret: t.secret, Event: "notify." + msg.Kind, Body: body, Timeout: notifyTimeout})
		if !res.ok() {
			return errors.New(res.words())
		}
		return nil
	case "line":
		return lineSend(t, msg)
	case "email":
		subject := notifyFrom(msg) + truncRunes(msg.Text, 150)
		return sendMail(smtpConf{Host: t.Host, Port: t.Port, TLS: t.TLS, User: t.User, Password: t.secret, From: t.From, To: t.To, Fingerprint: t.Fingerprint, Helo: t.helo, Timeout: notifyTimeout}, subject, notifyMailBody(msg))
	}
	return fmt.Errorf("a destination of kind %q cannot be sent to", t.Kind)
}

// notifyFrom is how a message to people begins: which manager says it.
func notifyFrom(msg *NotifyMessage) string {
	if msg.Manager.Name != "" {
		return "[hcimig " + msg.Manager.Name + "] "
	}
	return "[hcimig] "
}

// notifyMailBody is the message as plain text.
func notifyMailBody(msg *NotifyMessage) string {
	var b strings.Builder
	b.WriteString(msg.Text + "\n")
	if msg.Machine == nil && len(msg.Machines) > 0 {
		b.WriteString("\n")
		for _, x := range msg.Machines {
			b.WriteString("  " + x.Name + "\n")
		}
		if msg.Count > len(msg.Machines) {
			fmt.Fprintf(&b, "  and %d more\n", msg.Count-len(msg.Machines))
		}
	}
	if msg.Link != "" {
		b.WriteString("\nOpen it in the console: " + msg.Link + "\n")
	}
	b.WriteString("\n-- \nSent by the hcimig manager")
	if msg.Manager.Name != "" {
		b.WriteString(" " + msg.Manager.Name)
	}
	b.WriteString(" (" + msg.Manager.ID + ") at " + msg.Time.Format(time.RFC3339) + ". Who is told what is set in its console under Settings, Notifications.\nhcimig is community-supported and not a Sangfor product.\n")
	return b.String()
}

// ---------------------------------------------------------------------------
// HTTP: /api/notifications (admins only: accounts.go lists no route here
// for other roles).
//
//	GET    /api/notifications             the settings and how each destination's last message went
//	POST   /api/notifications             {"settings": {...}} and/or {"destination": {...}} (with "id": change it)
//	DELETE /api/notifications/{id}
//	POST   /api/notifications/{id}/test   send a test message now and wait for the result

type notifyDestIn struct {
	ID          string    `json:"id"`
	Name        *string   `json:"name"`
	Kind        string    `json:"kind"`
	Off         *bool     `json:"off"`
	Events      *[]string `json:"events"`
	URL         *string   `json:"url"`
	Fingerprint *string   `json:"fingerprint"`
	Secret      *string   `json:"secret"`
	Host        *string   `json:"host"`
	Port        *int      `json:"port"`
	TLS         *string   `json:"tls"`
	User        *string   `json:"user"`
	Password    *string   `json:"password"`
	From        *string   `json:"from"`
	To          *[]string `json:"to"`
	Token       *string   `json:"token"`
}

// notifyView is the settings as the API gives them: never an address in
// full, a secret or a password.
func (m *Manager) notifyView() map[string]interface{} {
	s := m.Notify
	if s == nil {
		s = &NotifySettings{}
	}
	n := &m.ntf
	n.mu.Lock()
	defer n.mu.Unlock()
	dests := []map[string]interface{}{}
	for _, d := range s.Destinations {
		v := map[string]interface{}{"id": d.ID, "name": d.Name, "kind": d.Kind, "off": d.Off, "events": d.events(), "zone": d.Zone, "created": d.Created, "by": d.By,
			"has_secret": m.secretGet("notify/"+d.ID+"/secret") != ""}
		switch d.Kind {
		case "webhook":
			v["where"], v["fingerprint"] = d.Where, d.Fingerprint
			v["address_kept"] = m.secretGet("notify/"+d.ID+"/url") != ""
		case "line":
			v["to"], v["month"] = orList(d.To), nil
		default:
			v["host"], v["port"], v["tls"], v["user"], v["from"], v["to"], v["fingerprint"] = d.Host, d.Port, d.TLS, d.User, d.From, orList(d.To), d.Fingerprint
		}
		// Always the same fields: null and 0 while nothing was sent.
		v["last"], v["sent_last_hour"], v["held_back"] = nil, 0, 0
		if ds := n.dest[d.ID]; ds != nil {
			if ds.last != nil {
				v["last"] = ds.last
			}
			if ds.month != nil {
				v["month"] = ds.month
			}
			hour := 0
			for _, at := range ds.sent {
				if time.Since(at) < time.Hour {
					hour++
				}
			}
			v["sent_last_hour"], v["held_back"] = hour, ds.held
		}
		dests = append(dests, v)
	}
	return map[string]interface{}{
		"destinations": dests,
		"settings": map[string]interface{}{"gather_seconds": int(s.gather() / time.Second), "per_hour": s.perHour(), "offline_minutes": int(s.offlineAfter() / time.Minute),
			"defaults": map[string]int{"gather_seconds": notifyGatherDefault, "per_hour": notifyPerHourDefault, "offline_minutes": notifyOfflineDefault}},
		"categories":   notifyCategories,
		"signins_kept": m.keepSignins(),
	}
}

func orList(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func (m *Manager) hNotifications(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/notifications"), "/")
	parts := strings.Split(rest, "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
	case rest == "" && r.Method == http.MethodPost:
		var in struct {
			Settings *struct {
				GatherSeconds  *int `json:"gather_seconds"`
				PerHour        *int `json:"per_hour"`
				OfflineMinutes *int `json:"offline_minutes"`
			} `json:"settings"`
			Destination *notifyDestIn `json:"destination"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		m.mu.Lock()
		if m.Notify == nil {
			m.Notify = &NotifySettings{}
		}
		var newSettings *NotifySettings
		if s := in.Settings; s != nil {
			set := func(p *int, to *int, lo, hi int, what string) error {
				if p == nil {
					return nil
				}
				if *p != 0 && (*p < lo || *p > hi) {
					return fmt.Errorf("%s: %d to %d (0: the default)", what, lo, hi)
				}
				*to = *p
				return nil
			}
			ns := *m.Notify
			err := set(s.GatherSeconds, &ns.GatherSeconds, 5, 600, "gather_seconds")
			if err == nil {
				err = set(s.PerHour, &ns.PerHour, 1, 1000, "per_hour")
			}
			if err == nil {
				err = set(s.OfflineMinutes, &ns.OfflineMinutes, 1, 1440, "offline_minutes")
			}
			if err != nil {
				m.mu.Unlock()
				fail(w, 400, err)
				return
			}
			newSettings = &ns
		}
		// The settings are applied only once the destination too is
		// accepted (notifyDestSave changes nothing when it refuses): a
		// refused request changes nothing.
		if in.Destination != nil {
			d, created, err := m.notifyDestSave(in.Destination, actorOf(r), r.Header.Get("X-Hcimig-TZ"))
			if err != nil {
				m.mu.Unlock()
				fail(w, statusOf(err, 400), err) // 404 an id it does not have, 409 a name in use
				return
			}
			act := "notifications.change"
			if created {
				act = "notifications.add"
			}
			// Never the address, the secret or the password.
			m.auditAs(r, act, d.Name, trace.F{"id": d.ID, "kind": d.Kind, "off": d.Off, "events": d.Events, "where": d.Where, "host": d.Host, "to": d.To,
				"secret_changed": in.Destination.Secret != nil || in.Destination.Password != nil || in.Destination.Token != nil})
		}
		if ns := newSettings; ns != nil {
			m.Notify.GatherSeconds, m.Notify.PerHour, m.Notify.OfflineMinutes = ns.GatherSeconds, ns.PerHour, ns.OfflineMinutes
			if in.Destination == nil { // with a destination, its entry is the record
				m.auditAs(r, "notifications.settings", "", trace.F{"gather_seconds": ns.GatherSeconds, "per_hour": ns.PerHour, "offline_minutes": ns.OfflineMinutes})
			}
		}
		m.save()
		m.notifyEnsure()
		m.mu.Unlock()
	case len(parts) == 1 && r.Method == http.MethodDelete:
		m.mu.Lock()
		var gone *NotifyDest
		if m.Notify != nil {
			for i, d := range m.Notify.Destinations {
				if d.ID == parts[0] {
					gone = d
					m.Notify.Destinations = append(m.Notify.Destinations[:i:i], m.Notify.Destinations[i+1:]...)
					break
				}
			}
		}
		if gone == nil {
			m.mu.Unlock()
			fail(w, 404, errors.New("no such notification destination"))
			return
		}
		m.secretDrop("notify/" + gone.ID + "/")
		m.save()
		m.mu.Unlock()
		m.ntf.mu.Lock()
		delete(m.ntf.dest, gone.ID)
		m.ntf.mu.Unlock()
		m.auditAs(r, "notifications.remove", gone.Name, trace.F{"id": gone.ID, "kind": gone.Kind})
	case len(parts) == 2 && parts[1] == "test" && r.Method == http.MethodPost:
		m.mu.Lock()
		var t *notifyTarget
		if m.Notify != nil {
			for _, d := range m.Notify.Destinations {
				if d.ID == parts[0] {
					x := m.notifyTarget(d)
					t = &x
				}
			}
		}
		msg := &NotifyMessage{Version: 1, ID: proto.NewToken()[:16], Kind: "test", Category: "test", Time: time.Now().UTC(), Count: 0, Test: true,
			Text: "This is a test message from the hcimig manager. Nothing needs you.", Link: m.consoleURL()}
		msg.Manager.ID, msg.Manager.Name = m.ID, m.Name
		m.mu.Unlock()
		if t == nil {
			fail(w, 404, errors.New("no such notification destination"))
			return
		}
		err := m.notifyDeliver(*t, msg, false)
		res := &NotifyResult{At: time.Now().UTC(), OK: err == nil, Kind: "test"}
		if err != nil {
			res.Error = err.Error()
		}
		n := &m.ntf
		n.mu.Lock()
		if n.dest == nil {
			n.dest = map[string]*notifyDestState{}
		}
		ds := n.dest[t.ID]
		if ds == nil {
			ds = &notifyDestState{}
			n.dest[t.ID] = ds
		}
		ds.last = res
		n.mu.Unlock()
		m.notifyCount(*t, ds, err)
		m.auditAs(r, "notifications.test", t.Name, trace.F{"id": t.ID, "ok": res.OK, "error": res.Error})
		writeJSON(w, 200, res)
		return
	case rest == "":
		wrongMethod(w, "GET or POST")
		return
	case len(parts) > 2 || len(parts) == 2 && parts[1] != "test":
		noSuchCall(w, r, "a notification destination has DELETE /api/notifications/{id} and POST .../test")
		return
	default:
		// An id it does not have is 404 whatever the method, as DELETE.
		m.mu.Lock()
		known := false
		if m.Notify != nil {
			for _, d := range m.Notify.Destinations {
				known = known || d.ID == parts[0]
			}
		}
		m.mu.Unlock()
		switch {
		case !known:
			fail(w, 404, errors.New("no such notification destination"))
		case len(parts) == 1:
			wrongMethod(w, "DELETE")
		default:
			wrongMethod(w, "POST")
		}
		return
	}
	m.mu.Lock()
	out := m.notifyView()
	m.mu.Unlock()
	writeJSON(w, 200, out)
}

// actorOf: who made the request, for a record's "by".
func actorOf(r *http.Request) string {
	if ri := reqOf(r); ri != nil && ri.actor != "" {
		return ri.actor
	}
	return "admin"
}

// trimmedList: a typed list without what is empty in it.
func trimmedList(l []string) []string {
	var out []string
	for _, a := range l {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// notifyDestSave adds a destination or changes one. zone: of whoever does it ("" = not said).
// m.mu held.
func (m *Manager) notifyDestSave(in *notifyDestIn, by, zone string) (*NotifyDest, bool, error) {
	var d *NotifyDest
	created := in.ID == ""
	if created {
		if len(m.Notify.Destinations) >= notifyDestMax {
			return nil, false, fmt.Errorf("there are %d notification destinations already: remove one first", notifyDestMax)
		}
		if in.Kind != "webhook" && in.Kind != "email" && in.Kind != "line" {
			return nil, false, errors.New("kind: webhook, email or line")
		}
		d = &NotifyDest{ID: proto.NewToken()[:12], Kind: in.Kind, Created: time.Now().UTC(), By: by, Events: notifyCategories}
		if d.Kind == "line" {
			d.Events = lineFirst // when nothing is said about it
		}
	} else {
		for _, x := range m.Notify.Destinations {
			if x.ID == in.ID {
				c := *x
				d = &c
			}
		}
		if d == nil {
			return nil, false, notFoundErr{errors.New("no such notification destination")}
		}
		if in.Kind != "" && in.Kind != d.Kind {
			return nil, false, errors.New("the kind of a destination cannot be changed: add a new one")
		}
	}
	if in.Name != nil {
		d.Name = strings.TrimSpace(*in.Name)
	}
	if d.Name == "" || len(d.Name) > 64 || strings.ContainsAny(d.Name, "\r\n\"\\") {
		return nil, false, errors.New("a destination needs a name: 64 characters at most, one line, without quotes or backslashes")
	}
	for _, x := range m.Notify.Destinations {
		if x.ID != d.ID && x.Name == d.Name {
			return nil, false, existsErr{fmt.Errorf("there is already a notification destination called %q", d.Name)}
		}
	}
	if in.Off != nil {
		d.Off = *in.Off
	}
	if in.Events != nil {
		var ev []string
		for _, e := range *in.Events {
			if !listHas(notifyCategories, e) {
				return nil, false, fmt.Errorf("events: %q is not one of %s", e, strings.Join(notifyCategories, ", "))
			}
			if !listHas(ev, e) {
				ev = append(ev, e)
			}
		}
		if len(ev) == 0 {
			ev = notifyCategories
		}
		d.Events = ev
	}
	if zoneOf(zone) != nil {
		d.Zone = zone
	}
	if in.Fingerprint != nil {
		fp, err := checkFingerprint(*in.Fingerprint)
		if err != nil {
			return nil, false, err
		}
		d.Fingerprint = fp
	}
	url, secret := m.secretGet("notify/"+d.ID+"/url"), m.secretGet("notify/"+d.ID+"/secret")
	switch d.Kind {
	case "webhook":
		if in.URL != nil && strings.TrimSpace(*in.URL) != "" {
			u, err := checkOutURL(*in.URL)
			if err != nil {
				return nil, false, err
			}
			url, d.Where = u.String(), outWhere(u.String())
		}
		if url == "" {
			return nil, false, errors.New("a webhook needs its address (https://...)")
		}
		if in.Secret != nil {
			secret = strings.TrimSpace(*in.Secret)
			if len(secret) > 256 {
				return nil, false, errors.New("the shared secret is too long (256 characters at most)")
			}
		}
	case "line":
		if in.Token != nil && strings.TrimSpace(*in.Token) != "" {
			tok, err := lineToken(*in.Token)
			if err != nil {
				return nil, false, err
			}
			secret = tok
		}
		if secret == "" {
			return nil, false, errors.New(`LINE needs the channel access token of the account that sends (LINE Developers console, the channel, tab "Messaging API")`)
		}
		if in.To != nil {
			d.To = trimmedList(*in.To)
		}
		if err := lineTo(d.To); err != nil {
			return nil, false, err
		}
	case "email":
		if in.Host != nil {
			d.Host = strings.TrimSpace(*in.Host)
		}
		if in.Port != nil {
			d.Port = *in.Port
		}
		if in.TLS != nil {
			d.TLS = *in.TLS
		}
		if in.User != nil {
			d.User = strings.TrimSpace(*in.User)
		}
		if in.From != nil {
			d.From = strings.TrimSpace(*in.From)
		}
		if in.To != nil {
			d.To = trimmedList(*in.To)
		}
		if in.Password != nil {
			secret = *in.Password
		}
		if d.TLS == "" {
			d.TLS = "starttls"
		}
		if d.TLS != "starttls" && d.TLS != "tls" && d.TLS != "none" {
			return nil, false, errors.New("tls: starttls, tls or none")
		}
		if d.Port == 0 {
			d.Port = map[string]int{"starttls": 587, "tls": 465, "none": 25}[d.TLS]
		}
		if d.Host == "" || strings.ContainsAny(d.Host, " /\r\n:") || d.Port < 1 || d.Port > 65535 {
			return nil, false, errors.New("email needs the SMTP relay's host name (no port in it) and a port from 1 to 65535")
		}
		if _, err := mail.ParseAddress(d.From); err != nil || strings.ContainsAny(d.From, "\r\n") {
			return nil, false, errors.New("from: one email address")
		}
		if len(d.To) == 0 || len(d.To) > 20 {
			return nil, false, errors.New("to: 1 to 20 email addresses")
		}
		for _, a := range d.To {
			if _, err := mail.ParseAddress(a); err != nil || strings.ContainsAny(a, "\r\n,") {
				return nil, false, fmt.Errorf("to: %q is not an email address", a)
			}
		}
		if d.User == "" {
			secret = ""
		}
		if d.TLS == "none" && d.User != "" {
			return nil, false, errors.New("a user name and password are not sent over a connection without TLS: choose starttls or tls, or leave the user empty (a relay inside your network that takes mail without a sign-in)")
		}
	}
	trace.Secret(secret)
	if created {
		m.Notify.Destinations = append(m.Notify.Destinations, d)
	} else {
		for i, x := range m.Notify.Destinations {
			if x.ID == d.ID {
				m.Notify.Destinations[i] = d
			}
		}
	}
	if d.Kind == "webhook" {
		m.secretSet("notify/"+d.ID+"/url", url)
	}
	m.secretSet("notify/"+d.ID+"/secret", secret)
	return d, created, nil
}
