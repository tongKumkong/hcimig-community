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
	// MomentHold: a final copy of this running machine would not show one
	// moment, or the last one did not (onemoment.go).
	MomentHold *momentHoldView `json:"moment_hold,omitempty"`
	// NotAdapted: the system hcimig copies without being able to adapt it,
	// by its name, or "?" when none was recognised on the copied disks.
	NotAdapted string `json:"not_adapted,omitempty"`
	// StayHold: disks the machine uses and no copy has (staybehind.go):
	// refused until a person says that they stay behind on purpose.
	StayHold *stayHoldView `json:"stay_hold,omitempty"`
	// DisksAdded: disks that the source got after the set-up. This migration copies the
	// disks chosen then, so what is on these is not on the new VM (disksleft.go).
	DisksAdded []HandoffDisk `json:"disks_added,omitempty"`
	// AddressTaken: another machine has an address that the new VM is to get
	// (addrahead.go): the cutover waits until it is off the network, unless a person
	// accepts that.
	AddressTaken *AddrAhead `json:"address_taken,omitempty"`
	// EmptyHold: disks that are to be new and empty on the new VM and are needed
	// (emptydisks.go): refused until they are copied.
	EmptyHold *emptyHoldView `json:"empty_hold,omitempty"`
	// RestartWaitSince: the source's Windows waits for a restart to finish what
	// was installed in it (restartwait.go). Told, nothing waits for it.
	RestartWaitSince *time.Time `json:"restart_wait_since,omitempty"`
	// ShutdownNeeds: the source is to be shut down, and its platform cannot ask
	// its system to, because this does not run in it.
	ShutdownNeeds string `json:"shutdown_needs,omitempty"`
	// KeepMACFor: why the new VM needs the source's MAC addresses, and whether it
	// gets them (licence.go).
	KeepMACFor *keepMACFor `json:"keep_mac_for,omitempty"`
	// KeepUUIDFor: a licence is bound to the source's hardware id. GetsUUID: the new VM
	// gets that id, or has it (hwid.go).
	KeepUUIDFor *keepUUIDFor `json:"keep_uuid_for,omitempty"`
	GetsUUID    *uuidView    `json:"gets_uuid,omitempty"`
	// Addresses: the cards of the new VM that get another address than the source's,
	// or need one (newaddr.go).
	Addresses []addressView `json:"addresses,omitempty"`
	// NewAddress: it gets none of the source's, so the cutover does not wait for the
	// source to leave the network (apartAhead).
	NewAddress bool `json:"new_address,omitempty"`
	// Pair: a machine that stands in for this one and is away now, or whose own
	// cutover is planned: the two are not off at the same time (pairs.go).
	Pair *pairView `json:"pair,omitempty"`
	// StartByHand: services that run on the source and are set to start by hand: the
	// new VM starts them (ownservices.go).
	StartByHand *startByHandView `json:"start_by_hand,omitempty"`
	// VMOlder, AgentOlder: the builds of the new VM's boot image, which adapts the copied
	// system, and of the program that reads the source, where they are older than this
	// manager. The cutover goes on with them.
	VMOlder    string `json:"vm_older,omitempty"`
	AgentOlder string `json:"agent_older,omitempty"`
	// Due: jobs that the source starts by itself and that a cutover now cuts into; Scheduled:
	// all that it starts by itself, which runs on both machines where the source stays on beside
	// its new VM; OwnTimes: programs whose jobs do not show (duejobs.go).
	Due       *DueJobs   `json:"due,omitempty"`
	Scheduled *SomeNames `json:"scheduled,omitempty"`
	OwnTimes  *OwnTimes  `json:"own_times,omitempty"`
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
	case m.srcPutBack(j):
		notNow = putBackSaid(src)
	case src == nil || !src.online():
		notNow = "the source is not reporting in"
	case rcv == nil || !rcv.online():
		notNow = "the new VM is not reporting in"
	case j.busy != "":
		notNow = errBusy(j.busy).Error()
	default:
		notNow = m.disksMisfit(j)
	}
	// A machine going into an SCP pool: what the start of the cutover asks
	// SCP is asked here, so that a quota or a network refusal is known
	// before a person confirms, not after.
	if j.Target != nil && j.Target.Pool != "" && (j.SCP == nil || j.SCP.State != "done") {
		scpAsked = true
		if err := m.scpCheckBeforeCutover(j, true); err != nil {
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
	defer m.keepPairs()()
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
	c.StayHold, c.DisksAdded = m.stayHoldOf(j), m.disksAddedTo(j)
	if len(m.takenAhead(j)) > 0 {
		a := *j.AddrAhead
		c.AddressTaken = &a
	}
	c.EmptyHold = j.emptyHoldOf()
	c.RestartWaitSince, c.ShutdownNeeds = m.restartWait(j), m.shutdownNeeds(j)
	c.KeepMACFor = m.keepMACOf(j)
	c.KeepUUIDFor, c.GetsUUID = m.keepUUIDOf(j), m.uuidViewOf(j)
	for _, v := range m.addressViews(j) {
		// One that comes from DHCP is another one in another network, as it is meant.
		if v.Address != "" || v.Other || len(v.Gone) > 1 || len(v.Gone) == 1 && !v.DHCP {
			c.Addresses = append(c.Addresses, v)
		}
	}
	c.NewAddress = m.apartAhead(j)
	c.Pair, c.StartByHand = m.pairViewOf(j), m.startByHandOf(j)
	if c.VMOlder = m.receiverOlder(j); m.agentOlder(src) {
		c.AgentOlder = src.Version
	}
	if d := m.dueOf(j); d != nil {
		at := m.now()
		c.Due, c.OwnTimes, c.Scheduled = dueWithin([]*dueOf{d}, at, at).at(at), ownTimes([]*dueOf{d}), startNames(m.scheduledOf(j))
	}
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
	t := m.talksOf(id)
	m.mu.Lock()
	j := m.Jobs[id]
	if j == nil {
		m.mu.Unlock()
		fail(w, 404, errors.New("no such job"))
		return
	}
	c := m.cutoverCheckOf(j)
	c.Roles = append(c.Roles, m.callsAhead(j, t)...)
	m.lookAhead(j)
	m.platLook(j)
	m.mu.Unlock()
	writeJSON(w, 200, c)
}
