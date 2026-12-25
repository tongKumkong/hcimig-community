package manager

import (
	"errors"
	"net/http"
	"time"
)

// cutoverCheck is GET /api/jobs/{id}/cutover-check: what a cutover chosen
// now would do, from the source's record (trust.go) and the copies so far,
// for the Cut over dialog. Nothing is started.
type cutoverCheck struct {
	Job string `json:"job"`
	// Can: a cutover can be chosen now; NotNow: why not (in words).
	Can    bool   `json:"can"`
	NotNow string `json:"not_now,omitempty"`
	// SCPAsked: the machine goes into an SCP pool and SCP's side was looked
	// at (tenant, group, networks, quota); SCP: why SCP would refuse it now
	// ("" = it would take it, as far as the manager's copy of SCP tells).
	SCPAsked bool   `json:"scp_asked,omitempty"`
	SCP      string `json:"scp,omitempty"`
	// Steps: what runs, in order: compare (a compare-everything copy, the
	// source keeps running), catch-up (a copy of what was written since the
	// last one, the source keeps running), final (the source paused).
	Steps    []string         `json:"steps"`
	Forecast *CutoverForecast `json:"forecast,omitempty"`
	Short    *ShortCutover    `json:"short_cutover,omitempty"`
	// Record: the rule for this machine's record.
	Record      cutoverRecord `json:"record"`
	RecordWrong *RecordMiss   `json:"record_wrong,omitempty"`
	// Unreadable: source ranges a copy could not read. Unless accepted, the
	// final pass refuses the cutover when it meets them again.
	Unreadable *UnreadableNote `json:"unreadable,omitempty"`
	// Roles: what the machine is used for where that decides how it may be
	// cut over (a domain controller, a database server), each with what it
	// means for a cutover chosen now; [] when none was found. RoleHold: a
	// domain controller's cutover is refused as the machine is set up
	// (why, and the ways to go on), or was confirmed by a person.
	Roles    []cutoverRole `json:"roles"`
	RoleHold *roleHold     `json:"role_hold,omitempty"`
	// LiveHold: the last copy of a Windows machine read volumes without a
	// shadow copy (shadowlive.go): refused as it is, or confirmed.
	LiveHold *liveHoldView `json:"live_hold,omitempty"`
	// MomentHold: a final copy of this running Linux machine would not show
	// one moment, or the last one did not (onemoment.go).
	MomentHold *momentHoldView `json:"moment_hold,omitempty"`
	// NotAdapted: the system hcimig copies without being able to adapt it,
	// by its name, or "?" when none was recognised on the copied disks.
	NotAdapted string `json:"not_adapted,omitempty"`
	// StayHold: disks the machine uses and no copy has (staybehind.go):
	// refused until a person says that they stay behind on purpose.
	StayHold *stayHoldView `json:"stay_hold,omitempty"`
}

type cutoverRecord struct {
	Mode   string `json:"mode"`
	From   string `json:"from"`
	Proven bool   `json:"proven"`
	Kind   string `json:"kind,omitempty"`
	Note   string `json:"note,omitempty"`
}

// cutoverNotNow: why a cutover of j cannot start now ("" = it can), and
// what SCP was asked for it. The part of the check that the cutover of an
// application group asks for every machine (appgroupcut.go). m.mu held.
func (m *Manager) cutoverNotNow(j *Job) (notNow string, scpAsked bool, scp string) {
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	switch {
	case j.State == "done" || j.State == "cutover":
		notNow = "the cutover has started or is over"
	case j.State == "syncing":
		notNow = "a copy is running"
	case j.State != "synced" && j.State != "ready" && j.State != "failed":
		// "failed" can (cutoverCanStart): a cutover whose final copy failed is
		// ordered again. Refused here, the dialog blocked "Run cutover again"
		// (a site, 2026-12-23: a backup's snapshot was on the VMware VM).
		notNow = "the machine is not copied and ready (it is " + stateWords(j.State) + ")"
	case src == nil || !src.online():
		notNow = "the source is not reporting in"
	case rcv == nil || !rcv.online():
		notNow = "the new VM is not reporting in"
	case j.busy != "":
		notNow = errBusy(j.busy).Error()
	}
	// A machine going into an SCP pool: what the start of the cutover asks
	// SCP is asked here, so that a quota or a network refusal is known
	// before a person confirms, not after.
	if j.Target != nil && j.Target.Pool != "" && (j.SCP == nil || j.SCP.State != "done") {
		scpAsked = true
		if err := m.scpCheckBeforeCutover(j); err != nil {
			scp = scpText(err)
			if notNow == "" {
				notNow = "SCP would not take the new VM: " + scp
			}
		}
	}
	return notNow, scpAsked, scp
}

// cutoverCheckOf works it out. m.mu held.
func (m *Manager) cutoverCheckOf(j *Job) *cutoverCheck {
	c := &cutoverCheck{Job: j.ID, Steps: []string{}}
	src := m.Nodes[j.SourceNode]
	c.NotNow, c.SCPAsked, c.SCP = m.cutoverNotNow(j)
	c.Can = c.NotNow == ""
	t := m.recordTrust(j)
	c.Record = cutoverRecord{Mode: t.Mode, From: t.From, Proven: t.Proven, Kind: t.Kind, Note: t.Note}
	c.Forecast = m.forecastFor(j)
	c.Short = m.shortCutover(src, j)
	c.RecordWrong = j.RecordWrong
	c.Unreadable = j.Unreadable
	c.Roles, c.RoleHold = m.cutoverRoles(j)
	c.LiveHold = m.liveHoldOf(j)
	c.MomentHold = m.momentHoldOf(j)
	c.NotAdapted = m.notAdaptedAhead(j)
	c.StayHold = m.stayHoldOf(j)
	now := time.Now()
	if n := m.nextRound(j, now, time.Time{}, now); n.first {
		c.Steps = append(c.Steps, "first")
	} else if n.what != "" {
		c.Steps = append(c.Steps, n.what)
	}
	c.Steps = append(c.Steps, "final")
	return c
}

func (m *Manager) hCutoverCheck(w http.ResponseWriter, r *http.Request, id string) {
	m.mu.Lock()
	j := m.Jobs[id]
	if j == nil {
		m.mu.Unlock()
		fail(w, 404, errors.New("no such job"))
		return
	}
	c := m.cutoverCheckOf(j)
	m.mu.Unlock()
	writeJSON(w, 200, c)
}
