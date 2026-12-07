package manager

import (
	"errors"
	"net/http"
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
}

type cutoverRecord struct {
	Mode   string `json:"mode"`
	From   string `json:"from"`
	Proven bool   `json:"proven"`
	Kind   string `json:"kind,omitempty"`
	Note   string `json:"note,omitempty"`
}

// cutoverCheckOf works it out. m.mu held.
func (m *Manager) cutoverCheckOf(j *Job) *cutoverCheck {
	c := &cutoverCheck{Job: j.ID, Steps: []string{}}
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	switch {
	case j.State == "done" || j.State == "cutover":
		c.NotNow = "the cutover has started or is over"
	case j.State == "syncing":
		c.NotNow = "a copy is running"
	case j.State != "synced" && j.State != "ready":
		c.NotNow = "the machine is not copied and ready (" + j.State + ")"
	case src == nil || !src.online():
		c.NotNow = "the source is not reporting in"
	case rcv == nil || !rcv.online():
		c.NotNow = "the new VM is not reporting in"
	case j.busy != "":
		c.NotNow = "busy: " + j.busy
	}
	// A machine going into an SCP pool: what the start of the cutover asks
	// SCP is asked here, so that a quota or a network refusal is known
	// before a person confirms, not after.
	if j.Target != nil && j.Target.Pool != "" && (j.SCP == nil || j.SCP.State != "done") {
		c.SCPAsked = true
		if err := m.scpCheckBeforeCutover(j); err != nil {
			c.SCP = scpText(err)
			if c.NotNow == "" {
				c.NotNow = "SCP would not take the new VM: " + c.SCP
			}
		}
	}
	c.Can = c.NotNow == ""
	t := m.recordTrust(j)
	c.Record = cutoverRecord{Mode: t.Mode, From: t.From, Proven: t.Proven, Kind: t.Kind, Note: t.Note}
	c.Forecast = m.forecastFor(j)
	c.Short = m.shortCutover(src, j)
	c.RecordWrong = j.RecordWrong
	c.Unreadable = j.Unreadable
	if need, _ := m.compareFirst(j); need {
		c.Steps = append(c.Steps, "compare")
	} else if _, ok := m.catchUpFirst(j); ok {
		c.Steps = append(c.Steps, "catch-up")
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
