package manager

// Cutover hooks: calls to the customer's own automation at three fixed
// points of a cutover, so that what belongs around a cutover (a change
// ticket, a DNS record, a load balancer, monitoring) happens with it and
// not from a spreadsheet.
//
// A hook is an HTTPS POST of a JSON document (outcall.go: checked
// certificate, signed body, a time limit). The manager runs no scripts: a
// script on the manager would run as the manager, with every platform
// sign-in within reach (docs/security.md).
//
// The points:
//
//	before-cutover   a gate, asked when a cutover is asked for (by a person
//	                 or at its planned time), before anything is changed.
//	                 Any answer but 2xx within the time limit: the cutover
//	                 does not start.
//	before-start     a gate, asked after the final copy and the adaptation,
//	                 when the new VM is on its own disk and the source has
//	                 been dealt with as chosen (left alone, off, or off the
//	                 network), right before hcimig starts the new VM. This
//	                 is where a DNS or load-balancer change belongs. Any
//	                 answer but 2xx: the new VM is NOT started and the
//	                 machine is held (Job.HookHold, like SourceHold) until a
//	                 person asks the hook again or starts the VM on their
//	                 own word. Asked only when hcimig itself starts the VM.
//	after-cutover    not a gate: told when the cutover is recorded as done
//	                 (the new VM started, or left off as chosen), tried
//	                 hookAfterRetry times, the result in the record.
//
// Hooks are set for the whole manager, for a wave and for a machine; for
// each point the narrowest one that is set wins, and a wave or a machine
// can say "none here". Only admins set them: a hook sends machine names and
// addresses to an address somebody typed.
//
// What a hook does is the customer's own action, not hcimig's. hcimig
// records that it called, where (host only) and what came back, as steps
// hook.<point> in the machine's record. A hook may be called more than
// once for a machine (asked again by a person, a cutover tried again): it
// must give the same answer for the same question.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"hcimig/internal/trace"
)

const (
	hookBefore = "before-cutover"
	hookStart  = "before-start"
	hookAfter  = "after-cutover"
)

var hookPoints = []string{hookBefore, hookStart, hookAfter}

// The time limits: first values, none measured at a real site. A gate's
// limit is time added to the cutover in the worst case, so the default is
// a tenth of CutoverTarget and the most a person can set is under half of
// it.
const (
	hookGateDefault  = 30 // seconds
	hookAfterDefault = 10
	hookLimitMax     = 120
)

// hookPlanSlots: how many planned cutovers have their before-cutover hook
// asked at the same time. A wave of a thousand machines planned for one
// minute must not open a thousand calls to the customer's automation at
// once. 16 is a first value: the others wait their turn (their plan's hour
// of grace still holds).
var hookPlanSlots = make(chan struct{}, 16)

// hookAfterRetry: when the tries of an after-cutover hook are made.
var hookAfterRetry = []time.Duration{0, 30 * time.Second, 2 * time.Minute}

// Hook is one hook at one level. Its address and shared secret are kept
// with the sign-ins (secret names hook/<level>/<point>/url and /secret).
type Hook struct {
	// Off: at a wave or a machine: no hook at this point here, whatever a
	// wider level says.
	Off         bool   `json:"off,omitempty"`
	Where       string `json:"where,omitempty"` // the address as it is shown (outWhere)
	Fingerprint string `json:"fingerprint,omitempty"`
	// TimeoutSeconds: 0 = the default of its point.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// OnSilent: a gate that gets no answer at all: "stop" (the default) or
	// "go" (the cutover goes on, recorded). A refusal always stops.
	OnSilent string    `json:"on_silent,omitempty"`
	Set      time.Time `json:"set"`
	By       string    `json:"by,omitempty"`
}

// HookSet: the hooks of one level, by point.
type HookSet map[string]*Hook

// HookSettings is every hook of the manager.
type HookSettings struct {
	Global   HookSet            `json:"global,omitempty"`
	Waves    map[string]HookSet `json:"waves,omitempty"`
	Machines map[string]HookSet `json:"machines,omitempty"` // by job id
}

// HookHold: why the new VM of a cutover was not started (Job.HookHold).
type HookHold struct {
	At    time.Time `json:"at"`
	Point string    `json:"point"`
	// Why: "refused" (an answer that was not 2xx) or "silent" (no answer).
	Why    string `json:"why"`
	Status int    `json:"status,omitempty"`
	Answer string `json:"answer,omitempty"` // what the hook said, or why there was no answer
	Where  string `json:"where,omitempty"`
	From   string `json:"from,omitempty"` // global | wave | machine
	// Source: what the cutover's order had done to the source when the
	// hook held it (Job.CutSrc: off | net-off | was-off | "" nothing).
	Source string `json:"source,omitempty"`
}

// errHookHeld: the before-start hook did not agree; the new VM was not
// started (Job.HookHold).
var errHookHeld = errors.New("the cutover hook did not agree: the new VM was not started")

// errHook is a gate that did not let the cutover go on.
type errHook struct {
	point, why, where, from string
	res                     outResult
}

func (e *errHook) Error() string {
	s := "the cutover hook " + hookWhen(e.point) + " (" + e.where + ") "
	if e.why == "silent" {
		return s + "gave no answer: " + e.res.Err
	}
	s += fmt.Sprintf("did not agree: HTTP %d", e.res.Status)
	if e.res.Answer != "" {
		s += ": " + e.res.Answer
	}
	return s
}

func hookWhen(point string) string {
	switch point {
	case hookBefore:
		return "before the cutover"
	case hookStart:
		return "before the new VM is started"
	}
	return "after the cutover"
}

func hookLevelKey(scope, name string) string {
	if scope == "global" {
		return "global"
	}
	return scope + ":" + name
}

func hookSecretName(level, point, what string) string {
	return "hook/" + level + "/" + point + "/" + what
}

// hookFor: the hook that applies to j at point: the machine's own, else its
// wave's, else the manager's; nil when there is none (or "none here").
// m.mu held.
func (m *Manager) hookFor(j *Job, point string) (h *Hook, from, level string) {
	s := m.Hooks
	if s == nil {
		return nil, "", ""
	}
	if h := s.Machines[j.ID][point]; h != nil {
		if h.Off {
			return nil, "", ""
		}
		return h, "machine", hookLevelKey("machine", j.ID)
	}
	if j.Wave != "" {
		if h := s.Waves[j.Wave][point]; h != nil {
			if h.Off {
				return nil, "", ""
			}
			return h, "wave", hookLevelKey("wave", j.Wave)
		}
	}
	if h := s.Global[point]; h != nil && !h.Off {
		return h, "global", "global"
	}
	return nil, "", ""
}

// hookApplies: is there a hook for j at point? m.mu held.
func (m *Manager) hookApplies(j *Job, point string) bool {
	h, _, _ := m.hookFor(j, point)
	return h != nil
}

func (h *Hook) limit(point string) time.Duration {
	s := h.TimeoutSeconds
	if s <= 0 {
		s = hookGateDefault
		if point == hookAfter {
			s = hookAfterDefault
		}
	}
	if s > hookLimitMax {
		s = hookLimitMax
	}
	return time.Duration(s) * time.Second
}

// hookCall is one call to a hook, ready to be made without the lock.
type hookCall struct {
	point, from, where, onSilent string
	missing                      bool // its address is not kept any more
	out                          outCall
}

func (c *hookCall) do() outResult {
	if c.missing {
		return outResult{Err: "the hook's address is not kept on this manager any more (sign-ins are not kept, and it restarted): enter it again in Settings, Cutover hooks"}
	}
	return postOut(c.out)
}

// agreed: may the cutover go on after this answer of a gate?
func (c *hookCall) agreed(res outResult) bool {
	return res.ok() || res.Status == 0 && c.onSilent == "go"
}

// HookBody is the JSON document a hook gets (docs/api.md,
// "Hooks"). Fields are only ever added.
type HookBody struct {
	Version int       `json:"version"`
	Point   string    `json:"point"`
	Time    time.Time `json:"time"`
	Test    bool      `json:"test,omitempty"`
	Manager struct {
		ID   string `json:"id"`
		Name string `json:"name,omitempty"`
	} `json:"manager"`
	Machine struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		OS   string `json:"os,omitempty"`
		whose
	} `json:"machine"`
	Wave   string `json:"wave,omitempty"`
	Source struct {
		Name      string   `json:"name,omitempty"`
		Platform  string   `json:"platform,omitempty"`
		Addresses []string `json:"addresses"`
		MACs      []string `json:"macs"`
		// After: what the cutover does to the source: keep | disconnect |
		// shutdown.
		After string `json:"after"`
	} `json:"source"`
	NewVM struct {
		ID   string   `json:"id,omitempty"`
		Name string   `json:"name,omitempty"`
		MACs []string `json:"macs"`
		// Started: after-cutover only: hcimig started it (false: it was
		// switched to its own disk and left off, as chosen).
		Started *bool `json:"started,omitempty"`
		// KeepsMAC: the new VM's cards have the source's MAC addresses.
		KeepsMAC bool `json:"keeps_mac"`
		// KeepsHardwareID: it has the source's hardware id (BIOS UUID).
		KeepsHardwareID bool `json:"keeps_hardware_id"`
	} `json:"new_vm"`
	Destination struct {
		Name string `json:"name,omitempty"`
		Kind string `json:"kind,omitempty"`
	} `json:"destination"`
	Link string `json:"link,omitempty"`
}

// hookBody builds the document for j at point. m.mu held.
func (m *Manager) hookBody(j *Job, point string, started *bool, test bool) []byte {
	b := HookBody{Version: 1, Point: point, Time: time.Now().UTC(), Test: test, Wave: j.Wave}
	b.Manager.ID, b.Manager.Name = m.ID, m.Name
	b.Machine.ID, b.Machine.Name, b.Machine.whose = j.ID, j.Name, whoseJob(j)
	b.Source.Addresses, b.Source.MACs, b.NewVM.MACs = []string{}, []string{}, []string{}
	if src := m.Nodes[j.SourceNode]; src != nil {
		b.Source.Name = src.Name
		if src.Machine != nil {
			b.Source.Platform, b.Machine.OS = src.Machine.Platform, src.Machine.OS
			for _, nic := range src.Machine.NICs {
				if nic.MAC != "" {
					b.Source.MACs = append(b.Source.MACs, nic.MAC)
				}
			}
		}
		if ips := nodeIPs(src); ips != nil {
			b.Source.Addresses = ips
		}
	}
	b.Source.After = j.after()
	if b.Source.After == "" {
		b.Source.After = "keep"
	}
	if j.VM != nil {
		b.NewVM.ID, b.NewVM.Name = j.VM.ID, j.VM.Name
		if macs := j.cardMACs(); len(macs) > 0 {
			b.NewVM.MACs = macs
		}
	}
	b.NewVM.Started, b.NewVM.KeepsMAC, b.NewVM.KeepsHardwareID = started, j.KeepMAC, j.VM != nil && j.VM.GivenUUID != ""
	b.Destination.Name = j.Destination
	if d := m.Dests[j.Destination]; d != nil {
		b.Destination.Kind = d.Driver
	}
	if j.ID != "" && !test {
		b.Link = m.consoleURL() + "/#/machine/" + pathEscape(j.ID)
	}
	out, _ := json.Marshal(b)
	return out
}

// hookCall prepares the call of j's hook at point; nil when none applies.
// m.mu held.
func (m *Manager) hookCall(j *Job, point string, started *bool) *hookCall {
	h, from, level := m.hookFor(j, point)
	if h == nil {
		return nil
	}
	return m.hookCallOf(h, from, level, j, point, started, false)
}

func (m *Manager) hookCallOf(h *Hook, from, level string, j *Job, point string, started *bool, test bool) *hookCall {
	url := m.secretGet(hookSecretName(level, point, "url"))
	return &hookCall{point: point, from: from, where: h.Where, onSilent: h.OnSilent, missing: url == "",
		out: outCall{URL: url, Fingerprint: h.Fingerprint, Secret: m.secretGet(hookSecretName(level, point, "secret")), Event: "hook." + point,
			Body: m.hookBody(j, point, started, test), Timeout: h.limit(point)}}
}

// hookTaken records what a gate answered in j's record and returns nil
// when the cutover may go on, an *errHook otherwise. m.mu held.
func (m *Manager) hookTaken(j *Job, c *hookCall, res outResult) error {
	f := trace.F{"point": c.point, "where": c.where, "set_for": c.from, "status": res.Status, "ms": res.Took.Milliseconds(), "delivery": res.ID}
	who := "the cutover hook " + hookWhen(c.point) + " (" + c.where + ", set for " + hookLevelWords(c.from) + ")"
	switch {
	case res.ok():
		msg := who + " agreed: " + res.words()
		j.logStep(trace.Info, "hook."+c.point, trace.PhOK, msg, f)
		return nil
	case res.Status == 0 && c.onSilent == "go":
		j.logStep(trace.Warn, "hook."+c.point, trace.PhSkip, who+" gave no answer ("+res.Err+"). The cutover goes on, as this hook is set (on no answer: go on)", f)
		return nil
	}
	e := &errHook{point: c.point, why: "refused", where: c.where, from: c.from, res: res}
	if res.Status == 0 {
		e.why = "silent"
	}
	tail := ". The cutover was not started; nothing was changed"
	if c.point == hookStart {
		tail = ". The new VM was not started"
	}
	j.logStep(trace.Warn, "hook."+c.point, trace.PhFail, strings.ToUpper(e.Error()[:1])+e.Error()[1:]+tail, f)
	return e
}

func hookLevelWords(from string) string {
	switch from {
	case "machine":
		return "this machine"
	case "wave":
		return "its wave"
	}
	return "all machines"
}

// hookGate asks the gate hook of point for j, when one applies, with the
// lock released during the call (the job is busy meanwhile). nil: go on.
// m.mu held.
func (m *Manager) hookGate(j *Job, point string) error {
	c := m.hookCall(j, point, nil)
	if c == nil {
		return nil
	}
	var res outResult
	m.platform(j, "asking the cutover hook", func() error { res = c.do(); return nil })
	return m.hookTaken(j, c, res)
}

// hookHold keeps on the job why its new VM was not started. m.mu held.
func (m *Manager) hookHold(j *Job, err error) {
	var e *errHook
	if !errors.As(err, &e) {
		return
	}
	h := &HookHold{At: time.Now().UTC(), Point: e.point, Why: e.why, Status: e.res.Status, Answer: e.res.Answer, Where: e.where, From: e.from, Source: j.CutSrc}
	if e.why == "silent" {
		h.Answer = e.res.Err
	}
	j.HookHold = h
}

// hookHeldState: the job's state and line while its new VM is held by a
// hook. m.mu held.
func (m *Manager) hookHeldState(j *Job) {
	why := "did not agree"
	if h := j.HookHold; h != nil {
		if h.Why == "silent" {
			why = "gave no answer (" + h.Answer + ")"
		} else if h.Answer != "" {
			why = fmt.Sprintf("did not agree (HTTP %d: %s)", h.Status, h.Answer)
		} else {
			why = fmt.Sprintf("did not agree (HTTP %d)", h.Status)
		}
	}
	j.State = "failed"
	j.Detail = "the new VM is ready but was not started: the cutover hook before the start " + why + ". " + sentenceStart(m.heldSrcState(j)) + ". When that is put right, ask the hook again, or start the new VM without it"
	j.addLog(j.Detail)
	j.failStep("hook.before-start")
}

// hcimigStarts: does hcimig itself start j's new VM at the end of the
// cutover (a destination it operates, and "start the new VM" chosen)?
// m.mu held.
func (m *Manager) hcimigStarts(j *Job) bool {
	if !j.StartDest {
		return false
	}
	drv, err := m.driverFor(j)
	return err == nil && !drv.Manual()
}

// hookAfterDo ends the line of a hook that could not be told. The report has it as the title above that line.
const hookAfterDo = ". The cutover is finished all the same: do yourself what that hook does"

// hookAfterCutover tells the after-cutover hook, in the background: the
// cutover is over and nothing waits for the answer. m.mu held.
func (m *Manager) hookAfterCutover(j *Job, started bool) {
	c := m.hookCall(j, hookAfter, &started)
	if c == nil {
		return
	}
	id := j.ID
	m.hookWG.Add(1)
	go func() {
		defer m.hookWG.Done()
		var res outResult
		tries := 0
		for _, pause := range hookAfterRetry {
			if pause > 0 {
				time.Sleep(pause)
				if m.closedNow() {
					return
				}
			}
			tries++
			if res = c.do(); res.ok() {
				break
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		j := m.Jobs[id]
		if j == nil {
			return
		}
		f := trace.F{"point": c.point, "where": c.where, "set_for": c.from, "status": res.Status, "ms": res.Took.Milliseconds(), "tries": tries, "delivery": res.ID}
		who := "the cutover hook after the cutover (" + c.where + ", set for " + hookLevelWords(c.from) + ")"
		if res.ok() {
			j.logStep(trace.Info, "hook."+c.point, trace.PhOK, who+" was told: "+res.words(), f)
		} else {
			j.logStep(trace.Warn, "hook."+c.point, trace.PhFail, fmt.Sprintf("%s could not be told (%d tries): %s"+hookAfterDo, who, tries, res.words()), f)
			m.notify("problem", "hook.after-failed", j, "the hook after its cutover could not be told ("+res.words()+"). Do yourself what that hook does")
			if j.State == "done" && j.Check != nil {
				j.Check.Told = checkLook // told just above, not twice
				// One verdict for the console, the command line and the
				// report: the machine needs a look (lab, 2026-12-10).
				m.checkRow(j, rowHook, rowLook, fmt.Sprintf("%s could not be told that this machine is cut over (%d tries): %s. Do yourself what that hook does", who, tries, res.words()))
			}
		}
		m.save()
	}()
}

// plannedAfterHook starts a planned cutover whose before-cutover hook has
// to be asked first: the call must not be made inside the scheduler's
// round. Not under m.mu.
func (m *Manager) plannedAfterHook(id string, at time.Time) {
	hookPlanSlots <- struct{}{}
	defer func() { <-hookPlanSlots }()
	m.mu.Lock()
	defer func() {
		m.applyJobNotes()
		m.mu.Unlock()
	}()
	j := m.Jobs[id]
	if j == nil {
		return
	}
	defer func() { j.hookAsking = false }()
	same := func() bool {
		return j.CutoverPlan != nil && j.CutoverPlan.Equal(at) && j.busy == "" && !j.Paused && j.State == "synced" && !j.ThenCutover
	}
	if !same() {
		return
	}
	if m.planTooLate(j, at, time.Now()) {
		m.cutoverPlanTick() // waited for its turn too long: not asked, recorded as not started
		return
	}
	err := m.hookGate(j, hookBefore)
	if j.CutoverPlan == nil || !j.CutoverPlan.Equal(at) {
		return // planned again, or cancelled, while the hook was asked
	}
	if err != nil {
		words := j.planWords()
		j.CutoverPlan, j.PlanWait = nil, ""
		j.PlanMissed = &PlanMiss{At: at, Why: err.Error(), When: time.Now().UTC()}
		j.logStep(trace.Warn, "cutover.plan", trace.PhFail, fmt.Sprintf("%s was not started: %s. Nothing was changed. Plan it again, or cut over now",
			words, err.Error()), trace.F{"at": at, "why": err.Error()})
		m.save()
		return
	}
	// Agreed for this planned time: the scheduler's next round starts it
	// (and waits, within the grace time, when it cannot start yet).
	j.hookOKFor = at
	m.cutoverPlanTick()
	m.save()
}

// ---------------------------------------------------------------------------
// Settings and HTTP: /api/hooks (admins only).
//
//	GET    /api/hooks[?job=<id>]      every hook; with job: which one applies to that machine at each point
//	POST   /api/hooks                 set one: {"scope": "global"|"wave"|"machine", "name": "<wave or job id>", "point": "...", "url": ..., ...}
//	DELETE /api/hooks?scope=&name=&point=
//	POST   /api/hooks/test            call one now with "test": true and wait for the answer

type hookIn struct {
	Scope          string  `json:"scope"`
	Name           string  `json:"name"`
	Point          string  `json:"point"`
	URL            *string `json:"url"`
	Fingerprint    *string `json:"fingerprint"`
	Secret         *string `json:"secret"`
	TimeoutSeconds *int    `json:"timeout_seconds"`
	OnSilent       *string `json:"on_silent"`
	Off            *bool   `json:"off"`
}

// hookLevel finds (and with make, creates) the set of a level. m.mu held.
func (m *Manager) hookLevel(scope, name string, make_ bool) (HookSet, error) {
	s := m.Hooks
	if s == nil {
		s = &HookSettings{} // nothing is set yet: the level is still checked
		if make_ {
			m.Hooks = s
		}
	}
	switch scope {
	case "global":
		if s.Global == nil && make_ {
			s.Global = HookSet{}
		}
		return s.Global, nil
	case "wave":
		if m.Waves[name] == nil {
			return nil, fmt.Errorf("there is no wave called %q", name)
		}
		if s.Waves[name] == nil && make_ {
			if s.Waves == nil {
				s.Waves = map[string]HookSet{}
			}
			s.Waves[name] = HookSet{}
		}
		return s.Waves[name], nil
	case "machine":
		if m.Jobs[name] == nil {
			return nil, errNoSuchJob
		}
		if s.Machines[name] == nil && make_ {
			if s.Machines == nil {
				s.Machines = map[string]HookSet{}
			}
			s.Machines[name] = HookSet{}
		}
		return s.Machines[name], nil
	}
	return nil, errors.New("scope: global, wave or machine")
}

// hookSave sets one hook. m.mu held.
func (m *Manager) hookSave(in *hookIn, by string) (*Hook, error) {
	if !listHas(hookPoints, in.Point) {
		return nil, fmt.Errorf("point: one of %s", strings.Join(hookPoints, ", "))
	}
	if in.Scope == "global" {
		in.Name = ""
	}
	set, err := m.hookLevel(in.Scope, in.Name, false)
	if err != nil {
		return nil, err
	}
	level := hookLevelKey(in.Scope, in.Name)
	h := &Hook{}
	if old := set[in.Point]; old != nil {
		c := *old
		h = &c
	}
	h.Set, h.By = time.Now().UTC(), by
	if in.Off != nil {
		h.Off = *in.Off
	}
	if h.Off {
		if in.Scope == "global" {
			return nil, errors.New("\"none here\" is for a wave or a machine: remove the manager's own hook instead")
		}
		h = &Hook{Off: true, Set: h.Set, By: by}
		set, _ = m.hookLevel(in.Scope, in.Name, true)
		set[in.Point] = h
		m.secretDrop("hook/" + level + "/" + in.Point + "/")
		return h, nil
	}
	url := m.secretGet(hookSecretName(level, in.Point, "url"))
	if in.URL != nil && strings.TrimSpace(*in.URL) != "" {
		u, err := checkOutURL(*in.URL)
		if err != nil {
			return nil, err
		}
		url, h.Where = u.String(), outWhere(u.String())
	}
	if url == "" {
		return nil, errors.New("a hook needs its address (https://...)")
	}
	if in.Fingerprint != nil {
		fp, err := checkFingerprint(*in.Fingerprint)
		if err != nil {
			return nil, err
		}
		h.Fingerprint = fp
	}
	if in.TimeoutSeconds != nil {
		if *in.TimeoutSeconds < 0 || *in.TimeoutSeconds > hookLimitMax {
			return nil, fmt.Errorf("timeout_seconds: 1 to %d (0: the default, %d for a gate and %d after the cutover)", hookLimitMax, hookGateDefault, hookAfterDefault)
		}
		h.TimeoutSeconds = *in.TimeoutSeconds
	}
	if in.OnSilent != nil {
		switch *in.OnSilent {
		case "", "stop":
			h.OnSilent = ""
		case "go":
			if in.Point == hookAfter {
				return nil, errors.New("on_silent is for the two gates: nothing waits for the hook after the cutover")
			}
			h.OnSilent = "go"
		default:
			return nil, errors.New("on_silent: stop or go")
		}
	}
	secret := m.secretGet(hookSecretName(level, in.Point, "secret"))
	if in.Secret != nil {
		secret = strings.TrimSpace(*in.Secret)
		if len(secret) > 256 {
			return nil, errors.New("the shared secret is too long (256 characters at most)")
		}
		trace.Secret(secret)
	}
	set, _ = m.hookLevel(in.Scope, in.Name, true)
	set[in.Point] = h
	m.secretSet(hookSecretName(level, in.Point, "url"), url)
	m.secretSet(hookSecretName(level, in.Point, "secret"), secret)
	return h, nil
}

// hookRemove takes one hook away (the wider level applies again). m.mu
// held.
func (m *Manager) hookRemove(scope, name, point string) (bool, error) {
	if scope == "global" {
		name = ""
	}
	set, err := m.hookLevel(scope, name, false)
	if err != nil {
		return false, err
	}
	if set[point] == nil {
		return false, nil
	}
	delete(set, point)
	m.secretDrop("hook/" + hookLevelKey(scope, name) + "/" + point + "/")
	m.hookPrune()
	return true, nil
}

// hookPrune drops the levels of waves and machines that are gone, and
// empty levels. m.mu held.
func (m *Manager) hookPrune() {
	s := m.Hooks
	if s == nil {
		return
	}
	for w, set := range s.Waves {
		if m.Waves[w] == nil || len(set) == 0 {
			delete(s.Waves, w)
			m.secretDrop("hook/" + hookLevelKey("wave", w) + "/")
		}
	}
	for id, set := range s.Machines {
		if m.Jobs[id] == nil || len(set) == 0 {
			delete(s.Machines, id)
			m.secretDrop("hook/" + hookLevelKey("machine", id) + "/")
		}
	}
}

// hookWaveRenamed: a wave's hooks follow its new name. m.mu held.
func (m *Manager) hookWaveRenamed(from, to string) {
	if m.Hooks == nil || m.Hooks.Waves[from] == nil {
		return
	}
	m.Hooks.Waves[to] = m.Hooks.Waves[from]
	delete(m.Hooks.Waves, from)
	m.secretMove("hook/"+hookLevelKey("wave", from)+"/", "hook/"+hookLevelKey("wave", to)+"/")
}

// hookWaveRemoved: a removed wave's hooks go with it. m.mu held.
func (m *Manager) hookWaveRemoved(name string) {
	if m.Hooks == nil || m.Hooks.Waves[name] == nil {
		return
	}
	delete(m.Hooks.Waves, name)
	m.secretDrop("hook/" + hookLevelKey("wave", name) + "/")
}

// hookViewOf is one hook as the API gives it: never its address in full
// or its secret.
func (m *Manager) hookViewOf(h *Hook, level, point string) map[string]interface{} {
	if h.Off {
		return map[string]interface{}{"off": true, "set": h.Set, "by": h.By}
	}
	onSilent := h.OnSilent
	if onSilent == "" && point != hookAfter {
		onSilent = "stop"
	}
	return map[string]interface{}{"where": h.Where, "fingerprint": h.Fingerprint, "timeout_seconds": int(h.limit(point) / time.Second), "on_silent": onSilent,
		"has_secret": m.secretGet(hookSecretName(level, point, "secret")) != "", "address_kept": m.secretGet(hookSecretName(level, point, "url")) != "", "set": h.Set, "by": h.By}
}

// hookSetView: a level, always with its three points (null: not set here).
func (m *Manager) hookSetView(set HookSet, level string) map[string]interface{} {
	out := map[string]interface{}{}
	for _, p := range hookPoints {
		out[p] = nil
		if h := set[p]; h != nil {
			out[p] = m.hookViewOf(h, level, p)
		}
	}
	return out
}

// hooksView: every hook, and with a job which applies to it. m.mu held.
func (m *Manager) hooksView(job string) map[string]interface{} {
	s := m.Hooks
	if s == nil {
		s = &HookSettings{}
	}
	waves, machines := map[string]interface{}{}, map[string]interface{}{}
	for w, set := range s.Waves {
		waves[w] = m.hookSetView(set, hookLevelKey("wave", w))
	}
	for id, set := range s.Machines {
		v := m.hookSetView(set, hookLevelKey("machine", id))
		if j := m.Jobs[id]; j != nil {
			v["name"] = j.Name
		}
		machines[id] = v
	}
	out := map[string]interface{}{"global": m.hookSetView(s.Global, "global"), "waves": waves, "machines": machines, "points": hookPoints,
		"limits":       map[string]int{"gate_default_seconds": hookGateDefault, "after_default_seconds": hookAfterDefault, "max_seconds": hookLimitMax},
		"signins_kept": m.keepSignins()}
	if j := m.Jobs[job]; j != nil {
		eff := map[string]interface{}{}
		for _, p := range hookPoints {
			if h, from, level := m.hookFor(j, p); h != nil {
				v := m.hookViewOf(h, level, p)
				v["from"] = from
				eff[p] = v
			} else if h := s.Machines[j.ID][p]; h != nil && h.Off {
				eff[p] = map[string]interface{}{"off": true, "from": "machine"}
			} else if h := s.Waves[j.Wave][p]; j.Wave != "" && h != nil && h.Off {
				eff[p] = map[string]interface{}{"off": true, "from": "wave"}
			}
		}
		out["job"], out["wave"], out["effective"] = j.ID, j.Wave, eff
	}
	return out
}

// hookSample is a machine for a test call of a level that names none.
func hookSample() *Job {
	return &Job{ID: "test", Name: "test-machine"}
}

func (m *Manager) hHooks(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hooks"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
	case rest == "" && r.Method == http.MethodPost:
		var in hookIn
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		m.mu.Lock()
		h, err := m.hookSave(&in, actorOf(r))
		if err != nil {
			m.mu.Unlock()
			fail(w, 400, err)
			return
		}
		m.save()
		m.mu.Unlock()
		// Never the address or the secret.
		m.auditAs(r, "hooks.set", hookLevelKey(in.Scope, in.Name), trace.F{"point": in.Point, "where": h.Where, "off": h.Off, "timeout_seconds": h.TimeoutSeconds, "on_silent": h.OnSilent,
			"pinned": h.Fingerprint != "", "secret_changed": in.Secret != nil})
	case rest == "" && r.Method == http.MethodDelete:
		q := r.URL.Query()
		m.mu.Lock()
		ok, err := m.hookRemove(q.Get("scope"), q.Get("name"), q.Get("point"))
		if err == nil && ok {
			m.save()
		}
		m.mu.Unlock()
		if err != nil {
			fail(w, 400, err)
			return
		}
		if !ok {
			fail(w, 404, errors.New("there is no such hook"))
			return
		}
		m.auditAs(r, "hooks.remove", hookLevelKey(q.Get("scope"), q.Get("name")), trace.F{"point": q.Get("point")})
	case rest == "test" && r.Method == http.MethodPost:
		var in struct {
			Scope, Name, Point string
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		if in.Scope == "global" {
			in.Name = ""
		}
		m.mu.Lock()
		set, err := m.hookLevel(in.Scope, in.Name, false)
		var c *hookCall
		if h := set[in.Point]; err == nil && h != nil && !h.Off {
			j := hookSample()
			if in.Scope == "machine" {
				j = m.Jobs[in.Name]
			} else if in.Scope == "wave" {
				j.Wave = in.Name
			}
			c = m.hookCallOf(h, in.Scope, hookLevelKey(in.Scope, in.Name), j, in.Point, nil, true)
		}
		m.mu.Unlock()
		if err != nil {
			fail(w, 400, err)
			return
		}
		if c == nil {
			fail(w, 404, errors.New("there is no such hook"))
			return
		}
		res := c.do()
		m.auditAs(r, "hooks.test", hookLevelKey(in.Scope, in.Name), trace.F{"point": in.Point, "where": c.where, "status": res.Status, "error": res.Err})
		writeJSON(w, 200, map[string]interface{}{"ok": res.ok(), "status": res.Status, "answer": res.Answer, "error": res.Err, "took_ms": res.Took.Milliseconds(), "where": c.where, "delivery": res.ID})
		return
	case rest == "":
		wrongMethod(w, "GET, POST or DELETE")
		return
	case rest == "test":
		wrongMethod(w, "POST")
		return
	default:
		noSuchCall(w, r, "hooks have GET, POST and DELETE /api/hooks and POST /api/hooks/test")
		return
	}
	m.mu.Lock()
	m.hookPrune()
	out := m.hooksView(r.URL.Query().Get("job"))
	m.mu.Unlock()
	writeJSON(w, 200, out)
}
