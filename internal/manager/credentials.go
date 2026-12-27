package manager

// Credentials that create nodes (round 11).
//
// Before round 11 one permanent secret (Enroll) was in the install commands
// a person copies AND in the boot image of every new VM, so whoever had it
// could pose as a new VM. Now:
//
//   - Receiver keys (ReceiverKeys): a new VM's credential. One generation
//     is current; it is written only into the boot image the manager
//     uploads to a destination itself (never downloadable, never shown, not
//     in /api/enroll, the console or the CLI). A receiver is admitted only
//     when BOTH hold: the key of the image generation the manager booted
//     that very VM with (Job.ImageGen) AND the MAC addresses of a new VM the
//     manager created that is still waiting for its first report. A key
//     alone, or MACs alone, admit nothing. The test copy of a new VM
//     (teststart.go) is admitted by the same pair: a new VM key and the
//     MAC addresses of a test VM the manager made and still expects. The
//     key renews by itself every
//     receiverKeyLife (and on demand: POST /api/enroll/renew). An older
//     generation stays valid only for new VMs created with it that have not
//     reported yet; when none is left the key is dropped. Its images are not
//     removed with it: on an HCI datastore an older image is listed as
//     removable in GET /api/manager once no destination uses it and no
//     unfinished job's new VM boots from it (identity.go managerView; the
//     HCI driver has no call to delete one), and on SCP the driver deletes
//     this manager's older images in the pool after it uploads a new one,
//     except one still in a CD drive of a VM in the pool (scpdest
//     removeOldImages). Destinations get the new image lazily, at their
//     next new VM: the image's name carries a hash of its key.
//   - Agent install codes (JoinCode For "agent"): the install command a
//     person copies carries a code that expires (24 h by default, 7 or 30
//     days for a mass rollout), admits agents only, any number of machines,
//     scoped like the account that made it (Node.Account). An installed
//     agent keeps the node secret it was given, never the code.
//   - Source image codes (For "source-iso"): the downloadable image for
//     powered-off sources carries an agent code valid sourceISOLife.
//   - Job codes (For "receiver", Job): the image a person boots on the
//     hand-made VM of a "manual" destination admits one receiver, for that
//     job only, and that one again after a restart (ownimage.go).
//   - AgentKey: the manager's own local readers (agentless VMware VMs it
//     reads itself) enrol with it; agents only, never shown, not accepted
//     on the public listener.
//   - Enroll, the old permanent secret, after an upgrade: accepted for
//     agents for legacyGrace (LegacyUntil; a notice says when it stops),
//     and for receivers only as the key of generation 0: the new VMs
//     created before the upgrade that have not reported yet (rule above).

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

const (
	// receiverKeyLife: a receiver key renews by itself this long after it
	// was made.
	receiverKeyLife = 30 * 24 * time.Hour
	// legacyGrace: how long after the upgrade the old shared secret still
	// enrols agents (machines given an old install command).
	legacyGrace = 7 * 24 * time.Hour
	// sourceISOLife: the code in a downloaded source image. People burn it
	// or keep it on a stick and use it over a migration project.
	sourceISOLife = 30 * 24 * time.Hour
	// jobCodeLife: the code in the image of a manual destination's VM.
	jobCodeLife = 7 * 24 * time.Hour
)

// installLives: the choices next to the install command ("valid for").
var installLives = map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

// ReceiverKey is one generation of the new VMs' credential.
type ReceiverKey struct {
	Gen     int       `json:"gen"`
	Key     string    `json:"key"`
	Created time.Time `json:"created"`
	Why     string    `json:"why,omitempty"` // first | renewed | upgrade | admin
}

func eqSecret(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(a)), []byte(b)) == 1
}

// initCredentials makes the keys a manager needs; hadState: state was
// loaded (an upgrade when it has no receiver key yet). m.mu not needed
// (New).
func (m *Manager) initCredentials(hadState bool) {
	now := m.now()
	if m.AgentKey == "" {
		m.AgentKey = proto.NewToken()
	}
	if len(m.ReceiverKeys) == 0 {
		why := "first"
		if hadState && m.Enroll != "" {
			// An upgrade: the old shared secret goes on for agents for a
			// while; for receivers only as generation 0 (jobs' ImageGen is 0).
			why = "upgrade"
			m.LegacyUntil = now.Add(legacyGrace)
			m.tr.Event(trace.Info, "enroll.upgrade", fmt.Sprintf("the shared enrollment secret is replaced: new VMs get a key of their own, install commands carry codes that expire. Old install commands still work until %s",
				m.LegacyUntil.UTC().Format("2006-01-02 15:04 UTC")), trace.F{"legacy_until": m.LegacyUntil})
		}
		m.ReceiverKeys = []*ReceiverKey{{Gen: 1, Key: proto.NewToken(), Created: now, Why: why}}
	}
	if m.Enroll == "" {
		m.Enroll = proto.NewToken() // kept only as generation 0 of older states
	}
	for _, k := range m.ReceiverKeys {
		trace.Secret(k.Key)
	}
	trace.Secret(m.AgentKey)
}

// receiverKey: the current generation. m.mu held.
func (m *Manager) receiverKey() *ReceiverKey {
	return m.ReceiverKeys[len(m.ReceiverKeys)-1]
}

// keyOfGen: the key of generation g ("" when gone). Generation 0 is the
// old shared secret (new VMs created before the upgrade). m.mu held.
func (m *Manager) keyOfGen(g int) string {
	if g == 0 {
		return m.Enroll
	}
	for _, k := range m.ReceiverKeys {
		if k.Gen == g {
			return k.Key
		}
	}
	return ""
}

// waitingForFirstReport: a new VM the manager created whose receiver has
// not reported yet. m.mu held.
func waitingForFirstReport(j *Job) bool {
	return j.VM != nil && len(j.VM.MACs) > 0 && j.Receiver == "" && j.State != "done" && j.State != "cutover"
}

// receiverJob: the job whose new VM a receiver with these MACs and this
// credential is (rule: the key of the generation the VM was booted with
// AND the MACs of a new VM still waiting for its first report). nil when
// either is missing. m.mu held.
func (m *Manager) receiverJob(cred string, macs []string) *Job {
	for _, j := range m.Jobs {
		if !waitingForFirstReport(j) || !overlap(j.VM.MACs, lowerAll(macs)) {
			continue
		}
		if m.keyFitsJob(cred, j) {
			return j
		}
	}
	return nil
}

// restartedReceiverJob: a new VM restarted (it runs from RAM and lost its
// node secret): the same MACs as the job's bound receiver, the key of the
// image generation the manager booted it with, the bound receiver silent,
// AND one of three: the claim comes from the very address the bound receiver
// reported from (remote); it comes from the very VM, by its hardware UUID
// (itsBoard); or the new VM is expected back (Job.NewVMBack): hcimig restarted
// it itself, or a person said that the machine at this address is the new VM.
// The key is in every boot image and the MACs can be seen on the network, so
// neither tells a stranger from the new VM. One that something else restarted,
// that DHCP gave another address and whose boot image does not name its UUID is
// asked about: the job pauses until a person chooses (receiverScope,
// claimProblem). Never by name and address alone. m.mu held.
func (m *Manager) restartedReceiverJob(cred string, r *RegisterReq, remote string) *Job {
	for _, j := range m.Jobs {
		if j.VM == nil || j.Receiver == "" || j.State == "done" || !overlap(j.VM.MACs, lowerAll(r.MACs)) {
			continue
		}
		rcv := m.Nodes[j.Receiver]
		if !m.newVMSilent(j) || j.restarting() {
			continue // the bound one still reports: a second claim (claimedBound)
		}
		if rcv != nil && !j.backAt(remote) && !m.itsBoard(j, rcv, r, remote) && (rcv.Remote == "" || !sameHost(rcv.Remote, remote)) {
			continue // not where the bound new VM was: a person is asked
		}
		if m.keyFitsJob(cred, j) {
			return j
		}
	}
	return nil
}

// maybeRestarted: a claim on a new VM whose receiver still counts as
// reporting (it did within the last 90 seconds), from that receiver's own
// address and with the job's key: most likely the new VM itself, back from
// a quick restart. On the lab (2026-12-15) one was back after 43 seconds,
// was taken for a second machine, and its running copy was stopped until a
// person chose. The claim is refused and waits; nothing is stopped. It is
// a second machine after all (behind one NAT address, say) when the bound
// receiver asks for work again after the claim came. From any address while
// the new VM is expected back (Job.NewVMBack): hcimig is restarting it now,
// or was when the manager was stopped. m.mu held.
func (m *Manager) maybeRestarted(cred string, j *Job, r *RegisterReq, remote string) bool {
	rcv := m.Nodes[j.Receiver]
	if rcv == nil || !m.keyFitsJob(cred, j) {
		return false
	}
	if j.restarting() {
		return true
	}
	if !rcv.online() || !j.backAt(remote) && !m.itsBoard(j, rcv, r, remote) && (rcv.Remote == "" || !sameHost(rcv.Remote, remote)) {
		return false
	}
	if rcv.claimAt.IsZero() || time.Since(rcv.claimAt) > 10*time.Minute {
		rcv.claimAt = time.Now()
		j.logStep(trace.Info, "bind.restarting", trace.PhOK, "a machine at the new VM's address reports in anew: the new VM was probably restarted. It is taken back when its earlier report is 90 seconds old; the copy goes on then", trace.F{"remote": remote})
		return true
	}
	return !rcv.askedAt.After(rcv.claimAt)
}

// testReceiverJob: the job whose test VM (teststart.go) a receiver with
// these MACs and this credential is. The same rule as for a new VM: a
// new VM key (the test VM is restarted from the current image, so the
// current one, or the job's) AND the MAC addresses of a test VM the
// manager had made and still waits for or has adapting. m.mu held.
func (m *Manager) testReceiverJob(cred string, macs []string) *Job {
	for _, j := range m.Jobs {
		t := j.Test
		if t == nil || t.VM == nil || len(t.VM.MACs) == 0 || (t.State != "booting" && t.State != "adapting") || !overlap(lowerAll(t.VM.MACs), lowerAll(macs)) {
			continue
		}
		if eqSecret(cred, m.receiverKey().Key) || m.keyFitsJob(cred, j) {
			return j
		}
	}
	return nil
}

// keyFitsJob: cred is the key of the generation the job's new VM was
// created with, or of a later one (a renewal between the job's record and
// the driver reading the image). m.mu held.
func (m *Manager) keyFitsJob(cred string, j *Job) bool {
	if eqSecret(cred, m.keyOfGen(j.ImageGen)) {
		return true
	}
	for _, k := range m.ReceiverKeys {
		if k.Gen > j.ImageGen && eqSecret(cred, k.Key) {
			return true
		}
	}
	return false
}

func lowerAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = strings.ToLower(strings.TrimSpace(s))
	}
	return out
}

// isReceiverKey: cred is the key of a generation still in use (or the
// old secret while a generation-0 VM waits). m.mu held.
func (m *Manager) isReceiverKey(cred string) bool {
	for _, k := range m.ReceiverKeys {
		if eqSecret(cred, k.Key) {
			return true
		}
	}
	if eqSecret(cred, m.Enroll) {
		for _, j := range m.Jobs {
			if j.ImageGen == 0 && j.VM != nil && j.State != "done" {
				return true
			}
		}
	}
	return false
}

// legacyAgentOK: the old shared secret still enrols agents. m.mu held.
func (m *Manager) legacyAgentOK() bool {
	return !m.LegacyUntil.IsZero() && m.now().Before(m.LegacyUntil)
}

// renewReceiverKey makes a new generation current and drops the ones no
// new VM waits for. It reports the generation. m.mu held.
func (m *Manager) renewReceiverKey(why string) *ReceiverKey {
	cur := m.receiverKey()
	k := &ReceiverKey{Gen: cur.Gen + 1, Key: proto.NewToken(), Created: m.now(), Why: why}
	trace.Secret(k.Key)
	m.ReceiverKeys = append(m.ReceiverKeys, k)
	m.dropDeadKeys()
	m.tr.Event(trace.Info, "enroll.renew", fmt.Sprintf("the new VMs' key was renewed (generation %d, %s): destinations get the new boot image at their next new VM", k.Gen, why),
		trace.F{"gen": k.Gen, "why": why})
	m.save()
	return k
}

// dropDeadKeys: an older generation no new VM waits for is dead. m.mu held.
func (m *Manager) dropDeadKeys() {
	cur := m.receiverKey()
	waiting := map[int]bool{}
	for _, j := range m.Jobs {
		if waitingForFirstReport(j) || (j.VM != nil && j.State != "done") {
			waiting[j.ImageGen] = true // a restarted new VM may need it too
		}
		if j.nsOpen() {
			waiting[j.NoStart.Gen] = true // it asks what it is with it
		}
	}
	keep := m.ReceiverKeys[:0]
	for _, k := range m.ReceiverKeys {
		if k == cur || waiting[k.Gen] {
			keep = append(keep, k)
		} else {
			m.tr.Event(trace.Info, "enroll.renew", fmt.Sprintf("the new VMs' key of generation %d is no longer used by any new VM: dropped", k.Gen), trace.F{"gen": k.Gen})
		}
	}
	m.ReceiverKeys = keep
}

// credentialTick renews the receiver key when it is old and drops dead
// generations. m.mu held.
func (m *Manager) credentialTick() {
	if len(m.ReceiverKeys) == 0 {
		return
	}
	if m.now().Sub(m.receiverKey().Created) >= receiverKeyLife {
		m.renewReceiverKey("renewed")
		return
	}
	if len(m.ReceiverKeys) > 1 {
		n := len(m.ReceiverKeys)
		m.dropDeadKeys()
		if len(m.ReceiverKeys) != n {
			m.save()
		}
	}
}

// keyHash: a short, non-secret label of a key for an image's name.
func keyHash(key string) string {
	h := sha256.Sum256([]byte("hcimig-image|" + key))
	return hex.EncodeToString(h[:4])
}

// errClaimed: a valid new VM key with the MACs of a new VM whose receiver
// still reports: a second machine claims it (registerWith pauses the job).
type errClaimed struct {
	errEnrol
	job *Job
}

func (e errClaimed) Unwrap() error { return e.errEnrol }

// receiverScope admits a receiver that holds a new VM key: only as the new
// VM of a job (rule in receiverJob), or as its bound new VM started again
// (restartedReceiverJob). remote: the address the claim comes from. m.mu
// held.
func (m *Manager) receiverScope(cred string, r *RegisterReq, remote string) (*enrolScope, error) {
	if j := m.receiverJob(cred, r.MACs); j != nil {
		return &enrolScope{how: "receiver-key", job: j, match: func(*Node) bool { return false }}, nil
	}
	if j := m.restartedReceiverJob(cred, r, remote); j != nil {
		id := j.Receiver
		return &enrolScope{how: "receiver-key", job: j, match: func(e *Node) bool { return e.ID == id }}, nil
	}
	if j := m.testReceiverJob(cred, r.MACs); j != nil {
		// The test copy of a new VM (teststart.go): admitted as that, never
		// as a new VM (job stays nil: nothing is bound by this scope).
		id := j.Test.Node
		return &enrolScope{how: "receiver-key", match: func(e *Node) bool { return id != "" && e.ID == id }}, nil
	}
	for _, j := range m.Jobs {
		if j.VM != nil && j.Receiver != "" && j.State != "done" && overlap(j.VM.MACs, lowerAll(r.MACs)) {
			if m.maybeRestarted(cred, j, r, remote) {
				return nil, errEnrol{"vm-restarting", "the new VM of " + j.Name + " reported a moment ago, or is being restarted now: if this is that VM, it is taken back when its restart is done, or once that report is 90 seconds old. Trying again by itself"}
			}
			why := "another machine already reports as the new VM of " + j.Name
			if m.newVMSilent(j) {
				why = "the new VM of " + j.Name + " reported from another address before: a person is asked in hcimig whether this is the same VM. Trying again by itself"
			}
			return nil, errClaimed{errEnrol{"vm-claimed", why}, j}
		}
	}
	return nil, errEnrol{"receiver-not-expected", "no new VM the manager created is waiting for a machine with these network addresses and this boot image"}
}

// Notice is one line of the console's notices (English and Thai).
type Notice struct {
	ID     string     `json:"id"`
	Text   string     `json:"text"`
	TextTH string     `json:"text_th"`
	Until  *time.Time `json:"until,omitempty"`
	// dest: it is about this destination, and for those who may see it.
	dest string
}

// notices: what the console says on every page until it passes. Locks m.mu.
func (m *Manager) notices() []Notice {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Notice{}
	if m.legacyAgentOK() {
		u := m.LegacyUntil
		d := u.UTC().Format("2006-01-02 15:04 UTC")
		out = append(out, Notice{ID: "legacy-install", Until: &u,
			Text:   "Install commands copied before this update stop working on " + d + ". Machines already added are not affected. For a new one, copy the command again from Add a machine.",
			TextTH: "คำสั่งติดตั้งที่คัดลอกไว้ก่อนอัปเดตนี้จะใช้ไม่ได้ตั้งแต่ " + d + " เครื่องที่เพิ่มไว้แล้วไม่ได้รับผลกระทบ สำหรับเครื่องใหม่ ให้คัดลอกคำสั่งอีกครั้งจากหน้า เพิ่มเครื่อง"})
	}
	if n := nicNotice(m.slowNIC); n != nil {
		out = append(out, *n)
	}
	return append(append(m.stateNotices(), m.clocks.notes...), out...)
}

// RenewResult: what renewing the new VMs' key did for one destination.
type RenewResult struct {
	Destination string `json:"destination"`
	Before      string `json:"image_before,omitempty"` // the image it has now
	Image       string `json:"image"`                  // the image with the new key
	// Done: "next-vm" (the new image is uploaded at its next new VM),
	// "uploading" (asked now: upload=now), "manual" (a person's VMs get a
	// code per job, nothing to upload).
	Done string `json:"done"`
}

// RenewReceiverKey is the admin action: a new generation now; the images
// follow at each destination's next new VM, or at once with uploadNow
// (a few destinations at a time). In-flight jobs keep their generation.
func (m *Manager) RenewReceiverKey(uploadNow bool) (int, []RenewResult) {
	m.mu.Lock()
	k := m.renewReceiverKey("admin")
	m.mu.Unlock()
	img, _ := m.siteImageWith(k.Key)
	m.mu.Lock()
	var out []RenewResult
	var upload []string
	for name, d := range m.Dests {
		r := RenewResult{Destination: name, Done: "next-vm"}
		if img != nil {
			r.Image = img.For(d.Params).Name
		}
		if d.Image != nil {
			r.Before = d.Image.Name
		}
		switch {
		case d.Driver == "manual":
			r.Done = "manual"
		case uploadNow:
			r.Done = "uploading"
			upload = append(upload, name)
		}
		out = append(out, r)
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Destination < out[j].Destination })
	if len(upload) > 0 {
		go func() {
			sem := make(chan struct{}, 4) // never all clusters at once
			for _, name := range upload {
				sem <- struct{}{}
				go func(n string) { defer func() { <-sem }(); m.prepareImage(n) }(name)
			}
		}()
	}
	return k.Gen, out
}

// hEnrollRenew: POST /api/enroll/renew[?upload=now] (admin).
func (m *Manager) hEnrollRenew(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	gen, res := m.RenewReceiverKey(r.URL.Query().Get("upload") == "now")
	m.audit(r, "enroll.renew", fmt.Sprint(gen), trace.F{"destinations": len(res)})
	writeJSON(w, 200, map[string]interface{}{"gen": gen, "destinations": res})
}

// SourceISO is the image for powered-off sources that a person writes to
// a disc or a stick (hcimig manager --iso): source only, with an agent code
// valid sourceISOLife. It returns the image and when its code expires.
func (m *Manager) SourceISO() ([]byte, time.Time, error) {
	m.mu.Lock()
	code, jc, err := m.makeCodeLocked("source-iso", "source image (hcimig manager --iso)", int(sourceISOLife/time.Hour), 100000, true)
	m.mu.Unlock()
	if err != nil {
		return nil, time.Time{}, err
	}
	b, err := m.SiteISO(map[string]string{"mode": "source", "enroll": code})
	return b, jc.Expires, err
}

// migratedCopy: the job whose cut-over new VM an agent reports from: one
// of its network cards has a MAC address the manager gave that new VM (not
// one it shares with the source, which a job that keeps the source's
// addresses has, and which the source itself still has), or it says that it is the
// source and has another hardware UUID, or other hardware where the new VM was given that
// one (hwid.go). m.mu held.
//
// The lab, 2026-12-25: the agent on a new Windows had read its machine before the card
// had its driver. With no card that told, it was taken for the source, and took the
// source's new secret.
func (m *Manager) migratedCopy(r *RegisterReq) *Job {
	if r.Kind != "agent" || r.Machine == nil {
		return nil
	}
	mine, hw := map[string]bool{}, ""
	if r.VMRef == "" && r.Via == "" && !r.Machine.BootImage {
		hw = hardwareUUID(r.Machine)
	}
	for _, c := range r.Cards {
		mine[strings.ToLower(c)] = true
	}
	for _, n := range r.Machine.NICs {
		if n.MAC != "" {
			mine[strings.ToLower(n.MAC)] = true
		}
	}
	for _, j := range m.Jobs {
		var macs []string
		if j.VM != nil && (j.State == "done" || j.State == "cutover") {
			macs = append(macs, j.VM.MACs...)
		}
		if j.Test != nil && j.Test.VM != nil {
			// The test copy of the new VM (teststart.go) starts the system
			// of the copied disks, with whatever agent came over with them.
			macs = append(macs, j.Test.VM.MACs...)
		}
		if len(macs) == 0 {
			continue
		}
		src := map[string]bool{}
		if s := m.Nodes[j.SourceNode]; s != nil && s.Machine != nil {
			for _, n := range s.Machine.NICs {
				src[strings.ToLower(n.MAC)] = true
			}
			was, given := hardwareUUID(s.Machine), j.VM != nil && j.VM.GivenUUID != ""
			if hw != "" && was != "" && (r.ID == s.ID || given && hw == was) && whichAsks(s, j, r) != theSource {
				return j
			}
		}
		for _, mac := range macs {
			if mac = strings.ToLower(mac); mine[mac] && !src[mac] {
				return j
			}
		}
	}
	return nil
}

// hardwareUUID is the firmware's UUID in a machine's identity ("": not known).
func hardwareUUID(mc *inventory.Machine) string {
	return inventory.BoardUUID(mc.MachineID)
}

// hasCardOf: r, which is known not to be the source of j, shows a network card of j's
// new VM. Without one it is told by its other hardware alone, which a clone of the old
// machine has as well (the lab, 2026-12-26: a test copy of a source that had been
// migrated was called the new VM).
func hasCardOf(j *Job, r *RegisterReq) bool {
	if j.VM == nil || r == nil {
		return false
	}
	mine := map[string]bool{}
	for _, c := range r.Cards {
		mine[strings.ToLower(c)] = true
	}
	if r.Machine != nil {
		for _, c := range nicMACs(r.Machine) {
			mine[strings.ToLower(c)] = true
		}
	}
	for _, c := range j.VM.MACs {
		if c != "" && mine[strings.ToLower(c)] {
			return true
		}
	}
	return false
}

// copyWhy: why an agent on the new VM (or the test VM) of j is not taken. files: what
// it says it has there. byCard: hasCardOf.
func copyWhy(j *Job, files *inventory.AgentFiles, byCard bool) string {
	if j.State != "done" && j.State != "cutover" {
		return fmt.Sprintf("this is the migrated copy of %s (the test VM of job %s): the agent that came over with the disks is not taken as the source, nor as a second one. The migration goes on without it", j.Name, j.ID)
	}
	remove := ManualCommand(files) // with the program's place, quoted for its system
	if remove == "" {
		remove = "hcimig agent --uninstall"
	}
	is := fmt.Sprintf("this is the migrated copy of %s (the new VM of job %s)", j.Name, j.ID)
	if !byCard {
		is = fmt.Sprintf("this is a copy of %s and not the machine itself: the new VM of job %s, or a clone of the old machine", j.Name, j.ID)
	}
	return fmt.Sprintf("%s: an agent on it is not taken as a second source with what it showed (the agent that came over with the disks, or an install command from before that cutover). "+
		"If the agent came over with the disks, remove it there (%s). "+
		"To migrate this VM onward as a source of its own, open Add a machine in the console now and run the install command it shows on this VM: a command made after that cutover is accepted", is, remove)
}

// onwardSource: an agent on the new VM of the finished migration j may
// enrol as a source of its own (the VM is to be migrated onward, or again:
// seen on the lab, 2026-12-05, where two test sources that were themselves
// new VMs of earlier migrations could never be added) when it cannot be the
// copy of the agent that came over with the disks:
//   - it is no agent installed in the system at all: the VM is read from
//     outside by a reader of its platform, or was started from the source
//     boot image; or
//   - it enrols anew (no node identity proven) with an install command
//     made AFTER that cutover's last copy ended: such a code was on no disk
//     that was copied; or
//   - it proves the identity of a node that was admitted that way before.
//
// Everything else is the copied agent: the source's own node file, the
// manager's standing agent key, an install command from before the
// cutover. n: the node whose id and secret the request proved (nil: none).
// m.mu held.
func (m *Manager) onwardSource(j *Job, n *Node, r *RegisterReq, cred string) bool {
	if j.State != "done" {
		return false
	}
	if r.Via != "" || r.VMRef != "" || (r.Machine != nil && r.Machine.BootImage) {
		return n == nil || n.ID != j.SourceNode
	}
	if n != nil {
		return n.ID != j.SourceNode && n.MigratedFrom == j.ID
	}
	c := m.findCode(strings.TrimSpace(cred))
	return c != nil && !c.Revoked && c.For == "agent" && c.Created.After(doneAt(j))
}

// consoleURL: where people open the console (for the sentences below).
// m.mu held.
func (m *Manager) consoleURL() string {
	return fmt.Sprintf("https://%s:%d", m.advertise(), m.cfg.HTTPPort)
}

// expiredText: what an agent says when its install command no longer
// works (English, then Thai). m.mu held.
func (m *Manager) expiredText() string {
	u := m.consoleURL()
	return "This install command has expired. Copy a fresh one from the console (Add a machine) at " + u + " and run it again.\n" +
		"คำสั่งติดตั้งนี้หมดอายุแล้ว คัดลอกคำสั่งใหม่จาก console (หน้า เพิ่มเครื่อง) ที่ " + u + " แล้วรันอีกครั้ง"
}
