package manager

// Sangfor HCI as a source (HCI -> HCI with no hand work).
//
// A person signs in to an HCI (the same "hci" connection a destination
// uses), picks a powered-off VM and presses Add. The manager then does what
// was done by hand on the lab: it makes sure its boot image is on the VM's
// datastore, writes down the VM's CD drive, boot order and power state,
// puts the image in the CD drive, sets the boot order to CD first and
// starts the VM. The image asks the manager what it is (POST
// /api/node/role) before it touches any disk; the manager answers "source"
// only for the MAC addresses of a VM it started this way, so the VM reports
// in as a SOURCE (its disks opened read-only) and is copied like any
// powered-off machine. When the migration is finished or deleted, or the
// source is removed, the VM is put back exactly as it was.
//
// Every change to a source VM is written to the state (HCISource.Changes)
// before the call that makes it, so that after a failure or a restart of
// the manager it is known what may still be changed, and putting it back
// can be repeated until it has worked.
//
// A VM that must keep running is not handled: the driver has no call that
// clones a VM or makes a VM from a snapshot, and such calls are not invented
// here. The console says that the VM must be shut down first.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/dest/hci"
	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// HCISource is one VM of an HCI that the manager started from its boot image
// to read it (Manager.HCISources, kept in state.json).
type HCISource struct {
	ID   string `json:"id"`
	Conn string `json:"connection"`
	URL  string `json:"url"` // the HCI's address, also when the connection is renamed
	VMID string `json:"vmid"`
	Name string `json:"name"`
	// MACs of the VM's network cards (lower case): how the VM is known when
	// it starts from the image and asks what it is.
	MACs []string `json:"macs"`
	// Orig is the VM as it was before hcimig changed anything.
	Orig HCIVMState `json:"orig"`
	// Settings: every setting of the VM as HCI reported it before the change
	// (no secrets: names, sizes, slots). Compared after each change.
	Settings map[string]string `json:"settings,omitempty"`
	// The boot image: its file, the datastore it is on, and what the manager
	// found or did there (listed, present, uploaded).
	Image       string `json:"image,omitempty"`
	Datastore   string `json:"datastore,omitempty"`
	ImageResult string `json:"image_result,omitempty"`
	imageRef    string
	// Changes made to the VM, each written down before the call that makes it.
	Changes []HCIChange `json:"changes,omitempty"`
	// State: preparing (the image and the changes are being made), starting
	// (the VM was started from the image; waiting for it to report in),
	// reported (it reports in as a source), restoring (being put back),
	// restored (put back; nothing of hcimig is left on the VM), failed
	// (putting it back did not work: Changes say what is still changed).
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// Error: what went wrong while starting it (kept after it was put back).
	Error string `json:"error,omitempty"`
	// Why: why it is (or was) put back.
	Why string `json:"why,omitempty"`
	// Notes: the settings that are different now from before the first
	// change, in words, other than the CD drive and the boot order (none is
	// expected).
	Notes []string `json:"notes,omitempty"`
	// DiskWord: whose word started this VM although HCI does not tell
	// whether its disks are on VirtIO (diskMayMove); nil: HCI tells.
	DiskWord *DiskWord `json:"disk_word,omitempty"`
	// RanOn, DiskNow: what its disks were on before hcimig changed the VM and
	// what they are on now, "virtio" or "ide"; "" = not known (hsDisks).
	RanOn   string `json:"ran_on,omitempty"`
	DiskNow string `json:"disk_now,omitempty"`
	NodeID  string `json:"node_id,omitempty"`
	JobID   string `json:"job_id,omitempty"`
	// CodeAt: when /api/node/role gave this VM its source code. Given once
	// per record: the MACs it is asked with are no secret.
	CodeAt *time.Time `json:"code_at,omitempty"`
	// CodeID: the id of that code. Only the node enrolled with it is bound
	// to this record (hciSourceEnrolled); MAC addresses are a machine's own
	// word.
	CodeID  string    `json:"code_id,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	// Late: the VM did not report in within hciSourceLate (said once).
	Late bool `json:"late,omitempty"`
	busy bool
	// refusedSaid: a receiver with this VM's MACs was refused (said once).
	refusedSaid bool
}

// DiskWord is a person's word to start a VM from the boot image although HCI
// may move its disks to IDE with that.
type DiskWord struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// HCIVMState is what hcimig changes on a source VM.
type HCIVMState struct {
	Power  string `json:"power"`   // running | stopped | ...
	CDSlot string `json:"cd_slot"` // the CD drive used (ide2 on HCI's own VMs)
	CD     string `json:"cd"`      // what was in it ("none,media=cdrom": empty)
	Boot   string `json:"boot"`    // boot order: "cd" disk first, "dc" CD first
	// MemoryMB: 0 in a record from before 2026-12-15, when memory was never changed.
	MemoryMB int64 `json:"memory_mb,omitempty"`
}

// The boot image runs from memory and stops on the VM's own screen below
// about 1170 MB that it can use (bootimg/stage1/init). A VM of the age of
// Windows XP has less: the lab's, set to 1024 MB of which HCI gave it 795,
// stood at that screen while the manager only said "starting" (2026-12-15). Below imageMemoryLeast the VM is given
// imageMemoryGiven while the image runs in it, and its own size again with
// everything else that is put back.
const (
	imageMemoryLeast = dest.ImageMemoryLeast
	imageMemoryGiven = dest.ImageMemoryGiven
)

// HCIChange is one change to a source VM.
type HCIChange struct {
	What string `json:"what"` // cd | boot | memory | power
	From string `json:"from"`
	To   string `json:"to"`
	// State: asked (written down before the call: it may or may not have
	// happened), done, restored (put back), failed (putting it back failed),
	// left (not put back: the VM runs its own system again, a person started
	// it).
	State string    `json:"state"`
	At    time.Time `json:"at"`
	Error string    `json:"error,omitempty"`
}

const (
	hsPreparing = "preparing"
	hsStarting  = "starting"
	hsReported  = "reported"
	hsRestoring = "restoring"
	hsRestored  = "restored"
	hsFailed    = "failed"
)

// hciSourceLate: a VM that has not reported in after this long is said to
// be late (the console then says where to look). Nothing is done to it.
var hciSourceLate = 15 * time.Minute

// hciPowerWait: how long a start or stop of a source VM may take.
var hciPowerWait = 3 * time.Minute

// localMACs are the MAC addresses of the manager's own machine: its VM is
// never listed or touched. A variable for the tests.
var localMACs = func() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if len(i.HardwareAddr) > 0 {
			out = append(out, strings.ToLower(i.HardwareAddr.String()))
		}
	}
	return out
}

// active: the record still may have changed the VM (not put back).
func (s *HCISource) active() bool { return s.State != hsRestored }

// started: the manager asked HCI to start the VM from the image.
func (s *HCISource) started() bool {
	for _, c := range s.Changes {
		if c.What == "power" && (c.State == "asked" || c.State == "done") {
			return true
		}
	}
	return false
}

func overlap(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x != "" && strings.EqualFold(x, y) {
				return true
			}
		}
	}
	return false
}

func nodeMACs(n *Node) []string {
	out := append([]string{}, n.MACs...)
	if n.Machine != nil {
		for _, c := range n.Machine.NICs {
			out = append(out, c.MAC)
		}
	}
	return out
}

// hciSourceOf is the newest record of a VM. m.mu held.
func (m *Manager) hciSourceOf(url, vmid string) *HCISource {
	var best *HCISource
	for _, s := range m.HCISources {
		if s.URL == url && s.VMID == vmid && (best == nil || s.Created.After(best.Created)) {
			best = s
		}
	}
	return best
}

// hciSourceByMAC is the newest record (any state) of a VM with one of these
// MAC addresses. m.mu held.
func (m *Manager) hciSourceByMAC(macs []string) *HCISource {
	var best *HCISource
	for _, s := range m.HCISources {
		if overlap(s.MACs, macs) && (best == nil || s.Created.After(best.Created)) {
			best = s
		}
	}
	return best
}

// hsClient is a client on the session that everything shares that asks this HCI: a sign-in is
// four calls. A caller tells hsRefused what came of its first question.
func (m *Manager) hsClient(c *Connection) (*hci.Client, error) { return m.hsSignIn(c, false) }

// hsSignIn is hsClient. anew: whether HCI takes the sign-in is what is asked, as it is for one
// that a person has just entered and for one that was refused.
func (m *Manager) hsSignIn(c *Connection, anew bool) (*hci.Client, error) {
	if c.password == "" {
		return nil, errors.New(noPasswordText)
	}
	if err := m.signInHeld(c); err != nil {
		return nil, err
	}
	m.mu.Lock()
	cur := m.Conns[c.Name]
	anew = anew || c.fresh || cur != nil && cur.Refused != nil
	m.mu.Unlock()
	pw, sign := c.password, hci.Shared
	if anew {
		sign = hci.SignIn
	}
	cl, signedIn, err := sign(c.URL, c.User, pw, c.Thumbprint, m.tr)
	if signedIn {
		m.signInResult(c.Name, pw, err)
	}
	return cl, err
}

// hsRefused notes that HCI, which had ended the session, does not take the sign-in any more.
func (m *Manager) hsRefused(c *Connection, err error) {
	if errors.As(err, new(*hci.SignInRefused)) {
		m.signInResult(c.Name, c.password, err)
	}
}

// hsConnFor is the connection a record uses: by name, else any HCI
// connection to the same address. m.mu held.
func (m *Manager) hsConnFor(s *HCISource) *Connection {
	if c := m.Conns[s.Conn]; c != nil && c.Kind == "hci" && c.URL == s.URL {
		return c
	}
	for _, c := range m.Conns {
		if c.Kind == "hci" && c.URL == s.URL {
			return c
		}
	}
	return nil
}

// hsSave stores a change of a record and tells the consoles. Takes m.mu.
func (m *Manager) hsSave(s *HCISource, f func()) {
	m.mu.Lock()
	f()
	s.Updated = time.Now().UTC()
	m.save()
	m.mu.Unlock()
	m.nudge()
}

// hsChange writes a change down before it is made; returns its index.
// Takes m.mu.
func (m *Manager) hsChange(s *HCISource, what, from, to string) int {
	i := -1
	m.hsSave(s, func() {
		s.Changes = append(s.Changes, HCIChange{What: what, From: from, To: to, State: "asked", At: time.Now().UTC()})
		i = len(s.Changes) - 1
	})
	return i
}

// ---------------------------------------------------------------------------
// What is offered and what is refused

// osLabel names HCI's guest types in words people know.
var osLabels = map[string]string{"ws2564": "Windows Server 2025", "ws2264": "Windows Server 2022", "ws1964": "Windows Server 2019",
	"ws1664": "Windows Server 2016", "ws1264": "Windows Server 2012", "ws0864": "Windows Server 2008", "ws0364": "Windows Server 2003",
	"win1164": "Windows 11", "win1064": "Windows 10", "win864": "Windows 8", "win764": "Windows 7", "wxp": "Windows XP", "l2664": "Linux (64-bit)"}

func osLabel(t string) string {
	if l := osLabels[t]; l != "" {
		return l
	}
	if strings.HasPrefix(t, "l") {
		return "Linux"
	}
	return t
}

// hsRefusal says why a VM cannot be added: a key for the console's list,
// and the sentence the API answers with. "" = it can be added. hidden: the
// VM is not listed at all (the manager's own VM, VMs hcimig created). m.mu
// held.
func (m *Manager) hsRefusal(c *Connection, v *hci.SourceVM, own []string) (key, sentence string, hidden bool) {
	if overlap(v.MACs, own) {
		return "hs.blk.manager", fmt.Sprintf("VM %s is the VM this manager runs in: it is never changed by the manager", v.Name), true
	}
	for _, j := range m.Jobs {
		if j.VM == nil {
			continue
		}
		d := m.Dests[j.Destination]
		sameHCI := d != nil && d.Driver == "hci" && m.Conns[d.Params["connection"]] != nil && m.Conns[d.Params["connection"]].URL == c.URL
		if (sameHCI && j.VM.ID == v.ID) || overlap(j.VM.MACs, v.MACs) {
			return "hs.blk.dest", fmt.Sprintf("VM %s is the new VM of the migration %s: hcimig does not use it as a source", v.Name, j.Name), true
		}
	}
	for _, n := range m.Nodes {
		if n.Kind == "receiver" && overlap(n.MACs, v.MACs) {
			return "hs.blk.dest", fmt.Sprintf("VM %s reports in as a new VM (destination) of this manager: hcimig does not use it as a source", v.Name), true
		}
		if n.Kind == "collector" && overlap(nodeMACs(n), v.MACs) {
			return "hs.blk.manager", fmt.Sprintf("VM %s is a collector of this manager", v.Name), true
		}
	}
	if s := m.hciSourceOf(c.URL, v.ID); s != nil && s.active() {
		return "hs.blk.added", fmt.Sprintf("VM %s is already added (%s)", v.Name, s.State), false
	}
	switch {
	case v.Power == "running":
		return "hs.blk.running", fmt.Sprintf("VM %s is running. Shut it down first (from inside its system), then add it: "+
			"hcimig starts it from the boot image and reads its disks. To copy it while it runs, add it through SCP or install the agent in it", v.Name), false
	case v.Power != "stopped":
		return "hs.blk.state", fmt.Sprintf("VM %s is %q in HCI, not powered off. Shut it down in HCI first, then add it", v.Name, v.Power), false
	case v.CDSlot == "":
		return "hs.blk.nocd", fmt.Sprintf("VM %s has no CD/DVD drive. Add one in HCI (Edit, Add hardware, CD/DVD), then add the VM again: hcimig starts it from the boot image in that drive", v.Name), false
	case len(v.MACs) == 0:
		return "hs.blk.nonic", fmt.Sprintf("VM %s has no network card. Add one in HCI on a network that reaches this manager, then add the VM again", v.Name), false
	case len(v.Disks) == 0:
		return "hs.blk.nodisk", fmt.Sprintf("VM %s has no disk to copy", v.Name), false
	}
	return "", "", false
}

// hciSourceList is GET /api/connections/<hci>/vms: the VMs that can be
// picked, from ONE call to the HCI (its list of VMs).
//
// It used to read every VM's configuration as well, a call per VM: 66 s
// for 150 VMs on the lab, while the page showed grey bars, and many
// minutes of load on a customer's HCI with thousands. What only the
// configuration knows (a missing CD drive or network card, the MAC
// addresses that tell the manager's own VM and its collectors apart) is
// asked when a VM is added (hciSourceAdd), and refused there in words.
//
// Not listed: templates and placeholders, the new VMs of this manager's
// migrations on this HCI, and the VM this manager runs in when the HCI
// gives it the hardware UUID the list names.
func (m *Manager) hciSourceList(c *Connection) ([]vmRow, map[string]interface{}, error) {
	cl, err := m.hsClient(c)
	if err != nil {
		return nil, nil, err
	}
	brief, err := cl.ListVMs()
	if m.hsRefused(c, err); err != nil {
		return nil, nil, err
	}
	own := ownHardwareUUIDs()
	out := []vmRow{}
	m.mu.Lock()
	defer m.mu.Unlock()
	newVM := map[string]bool{} // the new VMs of migrations to this HCI
	for _, j := range m.Jobs {
		if j.VM == nil {
			continue
		}
		d := m.Dests[j.Destination]
		if d != nil && d.Driver == "hci" && m.Conns[d.Params["connection"]] != nil && m.Conns[d.Params["connection"]].URL == c.URL {
			newVM[j.VM.ID] = true
		}
	}
	for _, b := range brief {
		if b.Type == "tpl" || b.Type == "placeholder" || newVM[b.ID] || (b.UUID != "" && own[strings.ToLower(b.UUID)]) {
			continue
		}
		power := b.Status
		switch b.Status {
		case "running":
			power = "poweredOn"
		case "stopped":
			power = "poweredOff"
		}
		o := &Origin{Host: b.Host, Folder: b.Group}
		if b.Storage != "" {
			o.Datastores = []string{b.Storage}
		}
		row := vmRow{Ref: b.ID, Name: b.Name, Power: power, Guest: osLabel(b.OSType), CPUs: b.CPUs, MemoryMB: b.MemBytes >> 20,
			DiskBytes: b.DiskBytes, Origin: o}
		if b.Disks > 0 {
			row.Disks = b.Disks
		}
		s := m.hciSourceOf(c.URL, b.ID)
		switch {
		case s != nil && s.active():
			// already added: shown as added, not as blocked
		case b.Status == "running":
			row.Blocked = "hs.blk.running"
		case b.Status != "" && b.Status != "stopped":
			row.Blocked = "hs.blk.state"
		case b.Disks == 0 && b.DiskBytes == 0:
			row.Blocked = "hs.blk.nodisk"
		}
		out = append(out, row)
	}
	return out, nil, nil
}

// ownHardwareUUIDs: the hardware UUID of the machine this manager runs in,
// lower case, as the firmware tells it and with the first three groups
// byte-swapped (the two ways an SMBIOS UUID is written). Empty when it
// cannot be read (not Linux, not root).
func ownHardwareUUIDs() map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile("/sys/class/dmi/id/product_uuid")
	u := strings.ToLower(strings.TrimSpace(string(b)))
	if err != nil || len(u) != 36 || strings.Trim(u, "0-") == "" {
		return out
	}
	out[u] = true
	sw := func(s string) string {
		r := ""
		for i := len(s); i >= 2; i -= 2 {
			r += s[i-2 : i]
		}
		return r
	}
	out[sw(u[0:8])+"-"+sw(u[9:13])+"-"+sw(u[14:18])+u[18:]] = true
	return out
}

// ---------------------------------------------------------------------------
// Adding a VM: image, changes, start

// hciSourceAdd is "Add" on a VM of an HCI connection. It checks the VM,
// writes the record and starts the work in the background; the console
// follows the record's state.
//
// word: who said that the VM is started although its disks may be moved to
// IDE by it ("" = nobody was asked; diskMayMove is the question).
func (m *Manager) hciSourceAdd(c *Connection, vmid, name, word string) error {
	if !isDigits(vmid) {
		return errors.New("an HCI VM is added by its ID (the number in the address of its page in HCI)")
	}
	cl, err := m.hsClient(c)
	if err != nil {
		return err
	}
	v, err := cl.VMInfo(vmid)
	if m.hsRefused(c, err); err != nil {
		return err
	}
	if v.Name == "" {
		v.Name = name
	}
	own := localMACs()
	m.mu.Lock()
	if _, sentence, _ := m.hsRefusal(c, v, own); sentence != "" {
		m.mu.Unlock()
		return errors.New(sentence)
	}
	if v.BusUnknown && word == "" {
		m.mu.Unlock()
		return &diskMayMove{v.Name, v.BusBoth}
	}
	if m.HCISources == nil {
		m.HCISources = map[string]*HCISource{}
	}
	now := time.Now().UTC()
	s := &HCISource{ID: proto.NewToken()[:10], Conn: c.Name, URL: c.URL, VMID: v.ID, Name: v.Name, MACs: v.MACs,
		Orig:     HCIVMState{Power: v.Power, CDSlot: v.CDSlot, CD: v.CD, Boot: v.Boot, MemoryMB: v.MemoryMB},
		Settings: v.Settings, State: hsPreparing, Detail: "putting hcimig's boot image on the VM's datastore", Created: now, Updated: now, busy: true}
	said := ""
	if v.BusUnknown {
		s.DiskWord = &DiskWord{By: word, At: now}
		said = ". HCI does not tell whether its disks are on VirtIO, and may move them to IDE: started all the same on the word of " + word
		if v.BusBoth {
			said = ". Some of its disks are on VirtIO and some on IDE, and HCI may move all of them to IDE: started all the same on the word of " + word
		}
	}
	m.HCISources[s.ID] = s
	m.save()
	m.mu.Unlock()
	m.tr.Event(trace.Info, "hci-source.add", fmt.Sprintf("HCI VM %s (id %s) on %s added as a source: it is powered off; CD drive %s holds %q, boot order %q%s",
		v.Name, v.ID, c.Name, v.CDSlot, v.CD, v.Boot, said), trace.F{"vmid": v.ID, "vm": v.Name, "connection": c.Name, "macs": v.MACs, "orig": s.Orig, "record": s.ID})
	m.nudge()
	go m.hsPrepare(s, cl)
	return nil
}

// diskMayMove is the answer to "add this VM" when nobody has said yet that it
// is to be started although HCI may move its disks from VirtIO to IDE
// (hci.SourceVM.BusUnknown). Nothing was changed. The console asks it as a
// question; POST .../attach?disk_may_move=yes and "hcimig ctl batch
// --disk-may-move" are the word for it.
type diskMayMove struct {
	vm   string
	both bool // some of its disks are on VirtIO, some on IDE
}

func (e *diskMayMove) Error() string {
	why := "HCI does not say whether its disk is on VirtIO or on IDE"
	if e.both {
		why = "some of its disks are on VirtIO and some on IDE"
	}
	return fmt.Sprintf("VM %s is a Windows without the guest tools, and "+why+". Nothing was changed. "+
		"To read the VM, hcimig puts the boot image in its CD drive. With that change HCI can move the disk from VirtIO to IDE, and it refuses to move it back until the guest tools are in the system: a Windows that ran on VirtIO may then not start. "+
		"Safer: install the agent in the running Windows (Windows 7, Server 2008 R2 or newer), add the VM through Sangfor SCP, or install the guest tools in it first. "+
		"To start it all the same, press Add on this VM in the console and confirm there, or give --disk-may-move to hcimig ctl batch; who said so is recorded", e.vm)
}

// diskBack: how a disk that HCI has moved to IDE gets back to VirtIO. HCI
// offers "Support VirtIO" for a Linux guest type also without its tools.
const diskBack = "If its system does not start from IDE: turn on \"Support VirtIO\" for the VM in HCI. Where HCI does not offer that (a Windows without the guest tools), set the guest type to a Linux first. It then runs on VirtIO again. Install the guest tools in it, then set the guest type back"

// hsDisks notes for a VM of which HCI did not tell what its disks are on what
// the boot image sees now that it runs in it, after the change: the disks
// themselves, and what the Windows on them last ran on. m.mu held.
func (m *Manager) hsDisks(s *HCISource, mc *inventory.Machine) {
	if s.DiskWord == nil || s.DiskNow != "" || len(mc.Disks) == 0 {
		return
	}
	s.RanOn, s.DiskNow = mc.LastDisk, "ide"
	for _, d := range mc.Disks {
		if d.Bus == "virtio" {
			s.DiskNow = "virtio"
		}
	}
	level, text := trace.Info, "the disks of VM %s are on VirtIO: HCI has not moved them"
	switch s.disks() {
	case "ide":
		text = "the disks of VM %s are on IDE, and its Windows last ran on IDE: HCI has not moved them"
	case "moved":
		level, text = trace.Warn, "HCI moved the disks of VM %s from VirtIO to IDE when hcimig put its boot image into the CD drive: its Windows last ran on VirtIO. "+diskBack
	case "maybe":
		level, text = trace.Warn, "the disks of VM %s are on IDE now. Whether they were on VirtIO before hcimig changed the VM cannot be told. "+diskBack
	}
	m.tr.Event(level, "hci-source.disks", fmt.Sprintf(text, s.Name), trace.F{"vmid": s.VMID, "record": s.ID, "ran_on": s.RanOn, "disk_now": s.DiskNow})
}

// disks says for the console what became of the disks: "virtio" (still
// there), "ide" (as before), "moved" (from VirtIO to IDE), "maybe" (on IDE
// now, and not known before), "" (nothing to say).
func (s *HCISource) disks() string {
	switch {
	case s.DiskNow != "ide":
		return s.DiskNow
	case s.RanOn == "virtio":
		return "moved"
	case s.RanOn == "ide":
		return "ide"
	}
	return "maybe"
}

func isDigits(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// hsPrepare puts the image on the datastore, changes the VM and starts it.
// A failure puts back whatever was changed.
func (m *Manager) hsPrepare(s *HCISource, cl *hci.Client) {
	cl = cl.Remembering(s.VMID) // off until it is started here
	dest.SetSiteImage(m.siteImage)
	sp := m.tr.Step("hci-source.start", trace.F{"vmid": s.VMID, "vm": s.Name, "record": s.ID})
	err := func() error {
		storage := s.Settings["cfgstorage"]
		last := time.Now()
		ref, res, err := cl.BootImageOn(storage, func(sent, total int64) {
			if total <= 0 || time.Since(last) < time.Second {
				return
			}
			last = time.Now()
			pct := int(sent * 100 / total)
			m.hsSave(s, func() { s.Detail = fmt.Sprintf("uploading hcimig's boot image to the VM's datastore: %d%%", pct) })
		})
		if err != nil {
			return fmt.Errorf("putting the boot image on the VM's datastore: %v", err)
		}
		m.hsSave(s, func() {
			s.imageRef = ref
			if res != nil {
				s.Image, s.Datastore, s.ImageResult = res.Name, res.Datastore, res.State
			}
			s.Detail = "putting the boot image in the VM's CD drive and setting the boot order to CD first"
		})
		// Written down before the call: after a crash it is known that the
		// CD drive and the boot order may have been changed.
		ci := m.hsChange(s, "cd", s.Orig.CD, ref)
		bi := m.hsChange(s, "boot", s.Orig.Boot, "dc")
		mi := -1
		set := func() error { return cl.SetCDAndBoot(s.VMID, s.Orig.CDSlot, ref, "dc") }
		if mb := s.Orig.MemoryMB; mb > 0 && mb < imageMemoryLeast {
			mi = m.hsChange(s, "memory", memWords(mb), memWords(imageMemoryGiven))
			set = func() error { return cl.SetCDBootMemory(s.VMID, s.Orig.CDSlot, ref, "dc", imageMemoryGiven) }
		}
		if err := set(); err != nil {
			return fmt.Errorf("putting the boot image in the CD drive: %v", err)
		}
		m.hsSave(s, func() {
			s.Changes[ci].State, s.Changes[bi].State = "done", "done"
			if mi >= 0 {
				s.Changes[mi].State = "done"
			}
		})
		m.hsNotes(s, cl, "after the CD drive and the boot order were changed")
		pi := m.hsChange(s, "power", s.Orig.Power, "running")
		m.hsSave(s, func() { s.Detail = "starting the VM from the boot image" })
		if err := cl.PowerOn(s.VMID, hciPowerWait); err != nil {
			return fmt.Errorf("starting the VM: %v", err)
		}
		m.hsSave(s, func() {
			s.Changes[pi].State = "done"
			if s.State == hsPreparing {
				s.State = hsStarting
				s.Detail = "started from the boot image; it reports in as a source by itself (about a minute on HCI)"
			}
		})
		return nil
	}()
	if err == nil {
		sp.EndMsg(nil, fmt.Sprintf("HCI VM %s started from hcimig's boot image (%s on %s); it reports in as a source by itself", s.Name, s.Image, s.Datastore))
		m.hsSave(s, func() { s.busy = false })
		return
	}
	sp.End(err)
	m.hsSave(s, func() { s.Error = trace.Redact(err.Error()) })
	m.hsRestore(s, cl, "starting it failed: "+trace.Redact(err.Error()))
}

// hsNotes compares the VM's settings with those before the first change and
// keeps what is different now, other than what hcimig changed on purpose.
func (m *Manager) hsNotes(s *HCISource, cl *hci.Client, when string) {
	v, err := cl.VMSettings(s.VMID)
	if err != nil {
		return
	}
	known := []string{s.Orig.CDSlot, "boot"}
	if s.gaveMemory() {
		known = append(known, "memory")
	}
	// HCI tells of this VM what its disks are on, and they were on VirtIO.
	if hci.DisksOn(s.Settings) == "virtio" {
		known = append(known, "use_vblk", "high_performance_disks")
		ran, now := "", "" // on VirtIO as before: nothing to say
		if hci.DisksOn(v.Settings) != "virtio" {
			ran, now = "virtio", "ide"
		}
		m.hsSave(s, func() { s.RanOn, s.DiskNow = ran, now })
		if now != "" {
			m.tr.Event(trace.Warn, "hci-source.disks", fmt.Sprintf("HCI moved the disks of VM %s from VirtIO to IDE, %s. %s", s.Name, when, diskBack), trace.F{"vmid": s.VMID, "record": s.ID})
		}
	}
	diff := hci.Differences(s.Settings, v.Settings, known...)
	m.hsSave(s, func() { s.Notes = diff })
	if len(diff) == 0 {
		m.tr.Event(trace.Debug, "hci-source.settings", fmt.Sprintf("HCI kept every other setting of VM %s %s", s.Name, when), trace.F{"vmid": s.VMID})
		return
	}
	m.tr.Event(trace.Warn, "hci-source.settings", fmt.Sprintf("HCI reports other settings of VM %s changed %s: %s", s.Name, when, strings.Join(diff, "; ")),
		trace.F{"vmid": s.VMID, "differences": diff})
}

// ---------------------------------------------------------------------------
// Putting it back

// imageRuns: what runs in the VM is hcimig's boot image, as far as HCI's
// settings say: the image is still in the CD drive and the boot order is
// still CD first, as hcimig left them when it started the VM. A person who
// needs the VM back takes the image out and starts it again; then its own
// system runs, in production, and it must not be switched off (found by the
// accuracy review, 2026-12-24: deleting the migration days later stopped the
// VM at once, without a shutdown).
func (s *HCISource) imageRuns(v *hci.SourceVM) bool {
	file := func(cd string) string { return strings.SplitN(cd, ",", 2)[0] }
	for _, c := range s.Changes {
		if c.What == "cd" && file(c.To) != file(v.CD) || c.What == "boot" && c.To != v.Boot {
			return false
		}
	}
	return true
}

// ownAgain: the VM runs its own system again: a person started it. Nothing
// is done to it; what hcimig had changed and is still not as it was is said.
func (m *Manager) ownAgain(s *HCISource, v *hci.SourceVM) string {
	var left []string
	look := func(what string, same bool, words string) {
		state := "restored"
		if !same {
			state = "left"
			left = append(left, words)
		}
		m.hsMark(s, what, state, nil)
	}
	look("cd", v.CD == s.Orig.CD, fmt.Sprintf("CD drive %s holds %s (it was %s)", s.Orig.CDSlot, cdWords(v.CD), cdWords(s.Orig.CD)))
	look("boot", v.Boot == s.Orig.Boot, fmt.Sprintf("the boot order is %s (it was %s)", bootWords(v.Boot), bootWords(s.Orig.Boot)))
	look("memory", !s.gaveMemory() || v.MemoryMB == s.Orig.MemoryMB, fmt.Sprintf("the memory is %s (it was %s)", memWords(v.MemoryMB), memWords(s.Orig.MemoryMB)))
	m.hsMark(s, "power", "left", nil)
	msg := "a person started this VM again in HCI and it runs its own system: it was not powered off"
	if len(left) == 0 {
		return msg + ", and its CD drive and boot order are as they were"
	}
	return msg + ". Still different from before, change it in HCI when it suits: " + strings.Join(left, "; ")
}

// hsRestore puts the VM back as it was: powered off again (only when hcimig
// started it and its boot image still runs), the CD drive and the boot order
// as they were. It can be run again after a failure; each step looks at the
// VM first. cl nil: signs in.
func (m *Manager) hsRestore(s *HCISource, cl *hci.Client, why string) {
	m.hsSave(s, func() {
		s.busy, s.State, s.Why = true, hsRestoring, why
		s.Detail = "putting the VM back as it was"
		m.hsRest(s, true)
	})
	sp := m.tr.Step("hci-source.restore", trace.F{"vmid": s.VMID, "vm": s.Name, "record": s.ID, "why": why})
	var back []string
	own := ""
	err := func() error {
		if cl == nil {
			m.mu.Lock()
			c := m.hsConnFor(s)
			m.mu.Unlock()
			if c == nil {
				return fmt.Errorf("there is no sign-in to the HCI %s any more: sign in to it again (Destinations or Add a machine), then put the VM back", s.URL)
			}
			var err error
			if cl, err = m.hsClient(c); err != nil {
				return err
			}
		}
		v, err := cl.VMInfo(s.VMID)
		if hci.VMGone(err) {
			own = "the VM was deleted in HCI: nothing to put back"
			for _, what := range []string{"cd", "boot", "memory", "power"} {
				m.hsMark(s, what, "left", nil)
			}
			return nil
		}
		if err != nil {
			return err
		}
		// 1. Power: off again, but only when hcimig started it, it was off,
		// and what runs in it is the boot image.
		if s.started() && v.Power != "stopped" && !s.imageRuns(v) {
			own = m.ownAgain(s, v)
			return nil
		}
		if s.started() && s.Orig.Power == "stopped" && v.Power != "stopped" {
			if err := cl.PowerOff(s.VMID, hciPowerWait); err != nil {
				m.hsMark(s, "power", "failed", err)
				return fmt.Errorf("powering the VM off again: %v", err)
			}
			back = append(back, "powered off again")
		} else if v.Power != "stopped" && !s.started() {
			return fmt.Errorf("the VM is %s and hcimig did not start it: shut it down in HCI, then put it back again", v.Power)
		}
		m.hsMark(s, "power", "restored", nil)
		cl = cl.Remembering(s.VMID) // it is off, and each change is looked at when it is made
		// 2. CD drive and boot order, when they are not as they were.
		changed := false
		for _, c := range s.Changes {
			if (c.What == "cd" || c.What == "boot" || c.What == "memory") && c.State != "restored" {
				changed = true
			}
		}
		// Its memory is put back only when hcimig changed it.
		memOff := func(v *hci.SourceVM) bool { return s.gaveMemory() && v.MemoryMB != s.Orig.MemoryMB }
		if changed || v.CD != s.Orig.CD || v.Boot != s.Orig.Boot {
			if v.CD != s.Orig.CD || v.Boot != s.Orig.Boot || memOff(v) {
				set, what := func() error { return cl.SetCDAndBoot(s.VMID, s.Orig.CDSlot, s.Orig.CD, s.Orig.Boot) }, "the CD drive and the boot order"
				if memOff(v) {
					set, what = func() error {
						return cl.SetCDBootMemory(s.VMID, s.Orig.CDSlot, s.Orig.CD, s.Orig.Boot, s.Orig.MemoryMB)
					}, "the CD drive, the boot order and the memory"
				}
				if err := set(); err != nil {
					m.hsMark(s, "cd", "failed", err)
					m.hsMark(s, "boot", "failed", err)
					m.hsMark(s, "memory", "failed", err)
					return fmt.Errorf("putting %s back: %v", what, err)
				}
				back = append(back, fmt.Sprintf("CD drive %s back to %s", s.Orig.CDSlot, cdWords(s.Orig.CD)), "boot order back to "+bootWords(s.Orig.Boot))
				if memOff(v) {
					back = append(back, "memory back to "+memWords(s.Orig.MemoryMB))
				}
			}
			v2, err := cl.VMSettings(s.VMID)
			if err != nil {
				return err
			}
			if v2.CD != s.Orig.CD || v2.Boot != s.Orig.Boot {
				err := fmt.Errorf("HCI still reports CD drive %q and boot order %q after the change", v2.CD, v2.Boot)
				m.hsMark(s, "cd", "failed", err)
				m.hsMark(s, "boot", "failed", err)
				return err
			}
			if memOff(v2) {
				err := fmt.Errorf("HCI still reports %s of memory after the change to %s", memWords(v2.MemoryMB), memWords(s.Orig.MemoryMB))
				m.hsMark(s, "memory", "failed", err)
				return err
			}
			m.hsMark(s, "memory", "restored", nil)
			m.hsMark(s, "cd", "restored", nil)
			m.hsMark(s, "boot", "restored", nil)
		}
		m.hsNotes(s, cl, "after it was put back")
		return nil
	}()
	if err != nil {
		sp.End(err)
		m.hsSave(s, func() {
			s.busy, s.State = false, hsFailed
			s.Detail = "putting the VM back did not work: " + trace.Redact(err.Error())
			m.hsRest(s, false)
		})
		return
	}
	if own != "" {
		sp.EndMsg(nil, fmt.Sprintf("HCI VM %s left as it is (%s): %s", s.Name, why, own))
		m.hsSave(s, func() {
			s.busy, s.State, s.Detail = false, hsRestored, own
			m.hsLeaves(s)
		})
		return
	}
	msg := "nothing had to be changed back"
	if len(back) > 0 {
		msg = strings.Join(back, ", ")
	}
	// "As it was" is said only where nothing is known to be different.
	how := "put back as it was"
	m.mu.Lock()
	if d := s.disks(); len(s.Notes) > 0 || d == "moved" || d == "maybe" {
		how = "put back"
	}
	m.mu.Unlock()
	sp.EndMsg(nil, fmt.Sprintf("HCI VM %s %s (%s): %s", s.Name, how, why, msg))
	m.hsSave(s, func() {
		s.busy, s.State = false, hsRestored
		s.Detail = how + ": " + msg
		m.hsLeaves(s)
	})
}

// hsMark sets the state of every change of a kind that is not put back yet.
func (m *Manager) hsMark(s *HCISource, what, state string, err error) {
	m.hsSave(s, func() {
		for i := range s.Changes {
			c := &s.Changes[i]
			if c.What != what || c.State == "restored" {
				continue
			}
			c.State, c.Error = state, ""
			if err != nil {
				c.Error = trace.Redact(err.Error())
			}
		}
	})
}

// gaveMemory: hcimig asked for more memory for this VM.
func (s *HCISource) gaveMemory() bool {
	for _, c := range s.Changes {
		if c.What == "memory" {
			return true
		}
	}
	return false
}

func memWords(mb int64) string { return fmt.Sprintf("%d MB", mb) }

func cdWords(cd string) string {
	if cd == "" || strings.HasPrefix(cd, "none") {
		return "empty"
	}
	return strings.SplitN(cd, ",", 2)[0]
}

func bootWords(b string) string {
	switch b {
	case "cd":
		return "disk first"
	case "dc":
		return "CD first"
	}
	return fmt.Sprintf("%q", b)
}

// hciSourceRemove is "Put back" (POST /api/connections/<hci>/detach?vm=).
// Between two copies the VM of a migration that is not finished is put back
// too: the migration stands until the VM is added again (hciSourceAgain).
func (m *Manager) hciSourceRemove(c *Connection, vmid string) error {
	m.mu.Lock()
	s := m.hciSourceOf(c.URL, vmid)
	if s == nil {
		m.mu.Unlock()
		return errors.New("hcimig has not changed this VM")
	}
	if s.busy {
		m.mu.Unlock()
		return errors.New("hcimig is changing this VM right now; wait a moment")
	}
	if s.State == hsRestored {
		m.mu.Unlock()
		return errors.New("this VM is already put back as it was")
	}
	if j := m.hsJob(s); j != nil && j.State != "done" {
		if why := m.hsInUse(j); why != "" {
			m.mu.Unlock()
			return errors.New(why)
		}
		m.hsStands(j, s)
	}
	s.busy = true
	m.hsRest(s, true)
	m.mu.Unlock()
	go m.hsRestore(s, nil, "put back on request")
	return nil
}

// hsInUse: what of the unfinished migration j needs its source VM as it is, and
// what to do. "" for nothing. m.mu held.
func (m *Manager) hsInUse(j *Job) string {
	const then = ". Between two copies the VM can be put back, and added again later"
	switch {
	case svcWaits(j) || j.ThenCutover || j.RetryAt != nil && j.RetryFinal || m.planDue(j) || m.groupKeepsCopies(j):
		return fmt.Sprintf("the cutover of %s is not over and needs this VM as it is: let it end, or stop it", j.Name) + then
	case j.State == "syncing":
		return fmt.Sprintf("a copy of %s runs and needs this VM as it is: let it end, or stop it", j.Name) + then
	case j.busy != "":
		return errBusy(j.busy).Error()
	}
	return ""
}

// hsStands: the VM that j is read from is put back between two copies. A copy
// that waits for something does not begin now, and goes on by itself when the VM
// is added again, as after a pause (Job.PausedCopy). m.mu held.
func (m *Manager) hsStands(j *Job, s *HCISource) {
	j.PausedCopy = j.PausedCopy || j.RetryAt != nil || copyStands(j)
	m.cancelRetry(j, "to put its source VM back")
	m.lostOver(j, "stop")
	if j.noCopyStands() {
		j.Detail = ""
	}
	j.logStep(trace.Info, "hci-source.restore", trace.PhStart, fmt.Sprintf("a person has the source VM %s put back as it was: this migration waits until the VM is added again (Add a machine, Sangfor HCI VM)", s.Name),
		trace.F{"vmid": s.VMID, "record": s.ID})
}

// hsRest: from the moment its VM is put back nothing reads a source any more
// (Node.Rest): no copy starts on a VM that is being switched off, and its
// silence is no news. One that could not be put back is a source still. m.mu
// held.
func (m *Manager) hsRest(s *HCISource, on bool) {
	n := m.Nodes[s.NodeID]
	if n == nil || m.Jobs[n.JobID] == nil {
		return
	}
	n.Rest = nil
	if on {
		at := m.now().UTC()
		n.Rest = &at
	}
}

// hsLeaves: the VM of s was put back. Where no migration knows it, it leaves the
// list of sources too: nothing reports under it any more. A migration that was
// made of it meanwhile says so (hsRest). m.mu held.
func (m *Manager) hsLeaves(s *HCISource) {
	if n := m.Nodes[s.NodeID]; n != nil && m.Jobs[n.JobID] == nil {
		delete(m.Nodes, n.ID)
	}
	m.hsRest(s, true)
}

// putBack: n is a VM of an HCI that was started from the boot image to be read,
// and was put back since.
func (n *Node) putBack() bool { return n.Rest != nil && n.Machine != nil && n.Machine.BootImage }

// srcPutBack: the VM that j is read from was put back and has not been added
// again: nothing of j starts by itself. m.mu held.
func (m *Manager) srcPutBack(j *Job) bool {
	n := m.Nodes[j.SourceNode]
	return n != nil && n.putBack()
}

// putBackSaid: why nothing is read from the put-back VM n, and what goes on with it.
func putBackSaid(n *Node) string {
	return fmt.Sprintf("the source VM %s was put back and is not read any more: shut it down in HCI if it runs, and add it again (Add a machine, Sangfor HCI VM)", n.Name)
}

// hsJob is the migration that reads this VM. m.mu held.
func (m *Manager) hsJob(s *HCISource) *Job {
	if s.NodeID == "" {
		return nil
	}
	for _, j := range m.Jobs {
		if j.SourceNode == s.NodeID {
			return j
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// The boot image asks what it is

// RoleReq is what the boot image sends before it touches any disk.
type RoleReq struct {
	MACs []string `json:"macs"`
	// Knows: the answers this image understands beside those that every one does
	// (KnowsLook).
	Knows []string `json:"knows,omitempty"`
}

// RoleAnswer: role is "receiver" (a new VM: it may receive a copy),
// "source" (a VM the manager started from the image to read it: its disks
// are only read), "look" (a new VM that does not start: its disks are only looked at,
// nostart.go) or "hold" (do nothing; Reason says why, for the screen).
type RoleAnswer struct {
	Role   string `json:"role"`
	Reason string `json:"reason,omitempty"`
	Name   string `json:"name,omitempty"`
	// Enroll: for role source, the one-use agent code this machine enrols
	// with (the image's own credential admits new VMs only; round 11).
	Enroll string `json:"enroll,omitempty"`
	// Look: for role look.
	Look *LookTask `json:"look,omitempty"`
	// CopyMAC: the network card that this new VM has for the copy alone.
	CopyMAC string `json:"copy_mac,omitempty"`
}

// roleFor decides. Unknown MAC addresses are a new VM, as before this
// question existed (hand-made VMs started from the site image). A VM the
// manager started as a source is a source; one that is both, or that was a
// source and has been put back, is held: it never receives. m.mu held.
func (m *Manager) roleFor(macs []string) RoleAnswer {
	var dst *Job
	for _, j := range m.Jobs {
		if j.VM != nil && overlap(j.VM.MACs, macs) && (dst == nil || dst.State == "done") {
			dst = j
		}
	}
	s := m.hciSourceByMAC(macs)
	if len(macs) == 0 {
		// An image that asked before its network card was there (images
		// before 2026-12-15 read the list once, too early on a real HCI).
		// While a VM is waited for as a source this may be that VM: it is
		// never called a new VM.
		for _, w := range m.HCISources {
			if w.NodeID == "" && (w.State == hsPreparing || w.State == hsStarting) {
				return RoleAnswer{Role: "hold", Name: w.Name, Reason: fmt.Sprintf("this machine named no network card, and the manager is waiting for the source VM %s: "+
					"it cannot tell whether this is that VM. Nothing is done here. If this stays, restart this VM", w.Name)}
			}
		}
	}
	switch {
	case s == nil && dst != nil && dst.State == "done" && !dst.KeepMAC && !m.vmByHand(dst):
		return finishedHere(dst) // (an address that is the old machine's too, or that a person set, says nothing)
	case s == nil:
		return RoleAnswer{Role: "receiver"}
	case dst != nil:
		return RoleAnswer{Role: "hold", Name: s.Name, Reason: fmt.Sprintf("this VM's network card has the MAC address of the source VM %s and of the new VM of migration %s. "+
			"The manager cannot tell which this is, so nothing is done here. Give one of the two VMs another MAC address in HCI", s.Name, dst.Name)}
	case s.State == hsRestoring || s.State == hsRestored || s.State == hsFailed:
		return RoleAnswer{Role: "hold", Name: s.Name, Reason: fmt.Sprintf("this is the VM %s, which was the source of a migration and is being put back as it was. "+
			"Nothing is done here and nothing is written to its disks. Power it off in HCI and take the hcimig image out of its CD drive", s.Name)}
	case !s.started():
		return RoleAnswer{Role: "hold", Name: s.Name, Reason: "the manager is still preparing this VM; it asks again in a moment"}
	}
	return RoleAnswer{Role: "source", Name: s.Name}
}

// finishedHere answers the new VM of a finished migration that came up from the boot image
// again: it is in use, and no place for another copy.
func finishedHere(j *Job) RoleAnswer {
	return RoleAnswer{Role: "hold", Name: j.Name, Reason: fmt.Sprintf("the migration of %s is finished, and this VM was started from its boot image again. "+
		"Nothing is done here. Take the image out of the CD drive and start the VM from its own disk", j.Name)}
}

// hRoleOn is POST /api/node/role on the admin listener (the new VMs' key or
// a join code) and on the public listener (a join code; the new VMs' key
// only when the operator lets new VMs in there, WANSettings.NewVMs).
func (m *Manager) hRoleOn(public bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := hostOf(r.RemoteAddr)
		shown := r.Header.Get("X-Hcimig-Enroll")
		if d := m.guard.blocked(failEnroll, ip); d > 0 {
			tooManyWhy(w, d, m.guard.whyFor(failEnroll, ip, shown))
			return
		}
		if r.Method != http.MethodPost {
			wrongMethod(w, "POST")
			return
		}
		cred := strings.TrimSpace(shown)
		m.mu.Lock()
		// The new VMs' key (an image the manager uploaded) or the code of
		// the image of one migration's new VM. Only those boot the image
		// that asks: an install code or any other join code is no image's
		// credential, and the answer can carry an HCI source's code. A code
		// that was used is good for the question too, or that new VM could
		// not be started again (ownimage.go), but not for a source's code.
		var own *Job
		live := false
		if c := m.findCode(cred); c != nil && c.For == "receiver" && !c.Revoked {
			own, live = m.Jobs[c.Job], c.state(m.now()) == "active"
		}
		ok := live || own != nil
		keyOff := false
		if m.isReceiverKey(cred) {
			ok = !public || m.WAN.NewVMs
			keyOff, live = !ok, ok
		}
		m.mu.Unlock()
		if keyOff {
			// A true key at the wrong door: not a guess, so it does not
			// count toward the address's lockout, and the machine's screen
			// and the manager's record say what to switch on.
			m.refuse(r.RemoteAddr, "new-vm-on-public", "a new VM asked through the public address, which is not switched on for new VMs (Settings > Other sites and closed networks)", nil)
			fail(w, http.StatusForbidden, errors.New(errNewVMsOff))
			return
		}
		if !ok {
			const why = "wrong enrollment secret or join code"
			if d := m.guard.failWhy(failEnroll, ip, shown, why); d > 0 {
				tooManyWhy(w, d, why)
				return
			}
			fail(w, http.StatusUnauthorized, errors.New(why))
			return
		}
		if live {
			m.guard.ok(failEnroll, ip)
		}
		if public {
			markAuthed(r)
		}
		var req RoleReq
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			fail(w, 400, errors.New("bad request"))
			return
		}
		macs := []string{}
		for _, x := range req.MACs {
			if x = strings.ToLower(strings.TrimSpace(x)); x != "" && len(macs) < 32 {
				macs = append(macs, x)
			}
		}
		m.mu.Lock()
		a, looked := m.nsRole(macs, req.Knows, own)
		if !looked {
			a = m.roleFor(macs)
		}
		switch {
		case looked:
		case own != nil && own.State == "done":
			a = finishedHere(own)
		case a.Role == "source" && !live:
			a = RoleAnswer{Role: "hold", Name: a.Name, Reason: fmt.Sprintf("this is the source VM %s, started from a boot image that was made for the new VM of a migration and was used there. Nothing is done here. Take the image out of the CD drive", a.Name)}
		}
		if a.Role == "source" {
			a = m.sourceCode(m.hciSourceByMAC(macs), a, ip, macs)
		} else if a.Role != "hold" {
			a.CopyMAC = m.copyCardOf(macs)
		}
		m.mu.Unlock()
		lvl := trace.Debug
		if a.Role != "receiver" {
			lvl = trace.Info
		}
		m.tr.Event(lvl, "hci-source.role", fmt.Sprintf("a machine started from the boot image (%s) asked what it is: %s", ip, a.Role),
			trace.F{"macs": macs, "role": a.Role, "reason": a.Reason, "vm": a.Name})
		writeJSON(w, 200, a)
	}
}

// sourceCode gives a VM of an HCI the manager started from its image to
// read it a code of its own to enrol with (one machine, a day). Who asks
// proves only the new VMs' key (in every boot image) and MACs (no secret),
// so the code is given once per record, only while the manager waits for
// that VM and no node reads it yet; any other ask is held and traced.
// m.mu held.
func (m *Manager) sourceCode(s *HCISource, a RoleAnswer, ip string, macs []string) RoleAnswer {
	why := ""
	switch {
	case s == nil:
		return RoleAnswer{Role: "hold", Reason: "the manager is still preparing this VM; it asks again in a moment"}
	case s.NodeID != "":
		why = "a source already reads it (node " + s.NodeID + ")"
	case s.CodeAt != nil:
		why = "its code was given at " + s.CodeAt.Format(time.RFC3339)
	case s.State != hsStarting && s.State != hsPreparing:
		why = "the manager is not waiting for it to start (" + s.State + ")"
	}
	if why != "" {
		m.tr.Event(trace.Warn, "hci-source.role-refused", fmt.Sprintf("a machine (%s) with the MAC addresses of the source VM %s asked for its code again: %s. Nothing is given", ip, s.Name, why),
			trace.F{"record": s.ID, "vmid": s.VMID, "node_id": s.NodeID, "macs": macs, "remote": ip})
		return RoleAnswer{Role: "hold", Name: s.Name, Reason: fmt.Sprintf("the manager gives the VM %s its code once, and %s. Nothing is done here. "+
			"If this VM was restarted, put it back on its card in the console and add it again", s.Name, why)}
	}
	code, jc, err := m.makeCodeLocked("hci-source", "HCI source "+a.Name, 24, 1, true)
	if err != nil {
		return RoleAnswer{Role: "hold", Name: s.Name, Reason: "the manager could not make this VM's code (" + err.Error() + "); it asks again in a moment"}
	}
	now := time.Now().UTC()
	s.CodeAt, s.CodeID, s.Updated = &now, jc.ID, now
	m.save()
	a.Enroll = code
	return a
}

// ---------------------------------------------------------------------------
// Hooks called from the rest of the manager

// hciSourceEnrolled binds a source that reports in from the boot image to
// the record of the VM it runs in: only the node that enrolled with the code
// the manager gave that VM (sourceCode); its MAC addresses only find the
// record. A record from an older version that gave its code without
// keeping its id takes a node enrolled with any HCI source code. m.mu held.
func (m *Manager) hciSourceEnrolled(n *Node) {
	if n.Kind != "agent" || n.Machine == nil || !n.Machine.BootImage {
		return
	}
	s := m.hciSourceByMAC(nodeMACs(n))
	if s == nil || !s.active() || (s.State != hsStarting && s.State != hsPreparing && s.State != hsReported) {
		return
	}
	if !m.hciSourceCodeOf(s, n) {
		if s.NodeID != n.ID {
			m.tr.Event(trace.Warn, "hci-source.not-its-code", fmt.Sprintf("a machine %q started from the boot image has the MAC addresses of the HCI source VM %s but did not enrol with the code the manager gave that VM: it is not bound to it", n.Name, s.Name),
				trace.F{"record": s.ID, "vmid": s.VMID, "node_id": n.ID, "remote": n.Remote})
		}
		return
	}
	if s.NodeID != "" && s.NodeID != n.ID && m.Nodes[s.NodeID] != nil {
		return // hciSourceTaken refused it before; never re-pointed here
	}
	first := s.NodeID != n.ID
	// Whether the VM has a TPM: its own setting says it, also when the
	// boot image could not see one.
	switch s.Settings["tpm_enabled"] {
	case "1":
		n.Machine.TPM = "2.0"
	case "0":
		if n.Machine.TPM == "" {
			n.Machine.TPM = "none"
		}
	}
	s.NodeID, s.State, s.Late = n.ID, hsReported, false
	n.Conn, n.VMRef = s.Conn, s.VMID
	m.nodeOrigin(n)
	m.hsDisks(s, n.Machine)
	s.Detail = "reports in as a source; its disks are only read. Set up its migration on its card"
	s.Updated = time.Now().UTC()
	if first {
		m.tr.Event(trace.Info, "hci-source.reported", fmt.Sprintf("HCI VM %s reported in as the source %q", s.Name, n.Name),
			trace.F{"vmid": s.VMID, "node_id": n.ID, "record": s.ID})
		m.hciSourceAgain(s, n)
	}
}

// hciSourceAgain gives the unfinished migration of an HCI VM to the source n
// that reads the VM now. Each time the VM is added it is started from the
// image with a new code, and is a new source: a migration that went back
// after its cutover stayed with the one of before, which never reports in
// again, and could only be made anew with a whole first copy (the lab,
// 2026-12-25). That both are one VM is the manager's own record, not a guess:
// the same HCI, the same VM id, and each source came with the code that was
// made for that VM. Where it is not clear, a person is told. m.mu held.
func (m *Manager) hciSourceAgain(s *HCISource, n *Node) {
	var jobs []*Job
	for _, e := range m.HCISources {
		if e.NodeID == "" || e.NodeID == n.ID || e.URL != s.URL || e.VMID != s.VMID {
			continue
		}
		if j := m.jobOfSource(e.NodeID); j != nil && !hasJob(jobs, j) {
			jobs = append(jobs, j)
		}
	}
	if len(jobs) == 0 || n.JobID != "" {
		return
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].Name < jobs[b].Name })
	j := jobs[0]
	old, why := m.Nodes[j.SourceNode], ""
	switch {
	case len(jobs) > 1:
		why = fmt.Sprintf("%d migrations of it are not finished (%s and %s). Delete the one that is not wanted, put the VM back and add it again", len(jobs), j.Name, jobs[1].Name)
	case old != nil && old.LastSeen.After(s.Created):
		why = "the source it had before still reports in. Look at what runs under that name, put the VM back and add it again"
	case j.busy != "" || j.State == "syncing" || j.State == "cutover":
		why = "that migration is at work. When it has ended, put the VM back and add it again"
	}
	if why != "" {
		for _, j := range jobs {
			j.logStep(trace.Warn, "enroll", trace.PhSkip, fmt.Sprintf("the HCI VM %s was added again and is read by a new source (%s), which this migration does not get: %s", s.Name, n.ID, why), trace.F{"node_id": n.ID, "vmid": s.VMID})
		}
		return
	}
	was := j.SourceNode
	if old != nil && old.JobID == j.ID {
		delete(m.Nodes, was) // the same VM, and nothing reports under it any more
	}
	j.SourceNode, n.JobID, s.JobID = n.ID, j.ID, j.ID
	j.Memo = nil // what was written since the last copy is not known: the VM's own system may have run
	s.Detail = "reports in as the source of the migration " + j.Name + " again; its disks are only read. The next copy compares everything"
	j.logStep(trace.Info, "enroll", trace.PhOK, fmt.Sprintf("the HCI VM %s was added again: the source that reads it now is this migration's source (it was node %s, which ended when the VM was put back). The next copy compares everything and sends only what differs", s.Name, was),
		trace.F{"node_id": n.ID, "was": was, "vmid": s.VMID})
}

func hasJob(jobs []*Job, j *Job) bool {
	for _, x := range jobs {
		if x == j {
			return true
		}
	}
	return false
}

// hciSourceOff says how the HCI VM that source n was read from comes back
// after a cutover: hcimig puts it back as it was, off. "" when n is no such
// source. m.mu held.
func (m *Manager) hciSourceOff(n *Node) string {
	const again = ". For another copy later, shut it down and add it again (Add a machine, Sangfor HCI VM): this migration goes on with it"
	for _, s := range m.HCISources {
		if s.NodeID != n.ID {
			continue
		}
		for _, c := range s.Changes {
			if c.State == "left" {
				return "The source VM " + s.Name + " was started again during the migration, not by hcimig, and is left as it is. Check in HCI that it runs its own system" + again
			}
		}
		if s.State != hsRestored {
			return "The source VM " + s.Name + " is not put back yet: it was started from the boot image for the copy. Its card (Add a machine, Sangfor HCI VM) shows how far that is. When it is back, power it on in HCI yourself" + again
		}
		said := "The source VM " + s.Name + " was put back as it was before the migration and is off: power it on in HCI yourself"
		if d := s.disks(); d == "moved" || d == "maybe" {
			said += ". Its disk is on IDE now: if it does not start, its card (Add a machine, Sangfor HCI VM) says what to do"
		}
		return said + again
	}
	return ""
}

// hciSourceCodeOf: node n enrolled with the code the manager gave the VM of
// record s. m.mu held.
func (m *Manager) hciSourceCodeOf(s *HCISource, n *Node) bool {
	if n.JoinCode == "" {
		return false
	}
	if s.CodeID != "" {
		return n.JoinCode == s.CodeID
	}
	c := m.Codes[n.JoinCode]
	return s.CodeAt != nil && c != nil && c.For == "hci-source"
}

// hciSourceTaken refuses a second machine that enrols from the boot image
// with the MACs of an HCI source VM another node already reads (n: the
// existing node the enrolment is for, nil for a new one). Re-pointing the
// record would feed that machine's disks into the new VM: a person
// decides, by putting the VM back and adding it again. m.mu held.
func (m *Manager) hciSourceTaken(r *RegisterReq, n *Node, remote string) error {
	if r.Kind != "agent" || r.Machine == nil || !r.Machine.BootImage {
		return nil
	}
	macs := append([]string{}, r.MACs...)
	for _, c := range r.Machine.NICs {
		macs = append(macs, c.MAC)
	}
	s := m.hciSourceByMAC(macs)
	if s == nil || !s.active() || s.NodeID == "" || (n != nil && n.ID == s.NodeID) {
		return nil
	}
	old := m.Nodes[s.NodeID]
	if old == nil {
		return nil // the node that read it was removed: the record is free
	}
	newID := ""
	if n != nil {
		newID = n.ID
	}
	why := fmt.Sprintf("the HCI VM %s is already read by the source %q (id %s): a second machine with its MAC addresses is not bound to it. "+
		"If that VM was restarted, put it back on its card in the console and add it again", s.Name, old.Name, old.ID)
	m.tr.Event(trace.Warn, "hci-source.second-node", fmt.Sprintf("a second machine %q from %s enrolled with the MAC addresses of the HCI source VM %s, which node %q (id %s) reads: refused, the record keeps its node",
		r.Name, remote, s.Name, old.Name, old.ID), trace.F{"record": s.ID, "vmid": s.VMID, "node_id": old.ID, "node": old.Name, "new_node": r.Name, "new_node_id": newID, "remote": remote, "macs": macs})
	m.identityRefused(r, remote, newID, why)
	return errEnrol{"hci-source-taken", why}
}

// hciSourceRefuses: a node that reports in as a new VM (receiver) but has
// the MAC addresses of a VM the manager started (or once started) as a
// source is never used as a destination. m.mu held.
func (m *Manager) hciSourceRefuses(n *Node) bool {
	if n.Kind != "receiver" {
		return false
	}
	s := m.hciSourceByMAC(nodeMACs(n))
	if s == nil {
		return false
	}
	if !s.refusedSaid {
		s.refusedSaid = true
		m.tr.Event(trace.Warn, "hci-source.refused", fmt.Sprintf("the new VM %q has the MAC addresses of the source VM %s: it is not used as a destination, nothing is written to it", n.Name, s.Name),
			trace.F{"node_id": n.ID, "vmid": s.VMID, "macs": n.MACs})
	}
	return true
}

// hciSourceJobCheck refuses a migration that cannot work with an HCI source
// VM. m.mu held.
func (m *Manager) hciSourceJobCheck(j *Job, n *Node) error {
	s := m.hciSourceByMAC(nodeMACs(n))
	if s == nil {
		return nil
	}
	// Put back, the VM can be read another way: by an agent in it, through
	// SCP, or from the source ISO. Only the reader that ran in it is gone (on
	// the lab, 2026-12-25, such a VM could not be migrated through SCP).
	switch {
	case s.State == hsRestoring:
		return fmt.Errorf("the HCI VM %s is being put back as it was: set up its migration when that is done", s.Name)
	case !s.active() && n.ID == s.NodeID:
		return fmt.Errorf("the HCI VM %s was put back as it was: add it again (Add a machine, Sangfor HCI VM), then set up its migration", s.Name)
	case j.KeepMAC:
		return hciKeepsMAC(s)
	}
	return nil
}

// hciKeepsMAC: why the new VM of an HCI source cannot get its MAC addresses.
func hciKeepsMAC(s *HCISource) error {
	return fmt.Errorf("the new VM cannot keep the MAC addresses of %s: hcimig started that VM from the boot image to read it, and tells the two apart by them. Switch \"Keep the same MAC addresses\" off, and set the addresses in HCI after the cutover", s.Name)
}

// hciReadBy: the VM on HCI that j copies, nil for any other source. hcimig tells it from
// the new VM by the MAC addresses. m.mu held.
func (m *Manager) hciReadBy(j *Job) *HCISource {
	if n := m.Nodes[j.SourceNode]; n != nil {
		return m.hciSourceByMAC(nodeMACs(n))
	}
	return nil
}

// hciSourceBlocksDelete refuses to forget an HCI sign-in while a VM it
// changed is not put back. m.mu held.
func (m *Manager) hciSourceBlocksDelete(c *Connection) error {
	if c.Kind != "hci" {
		return nil
	}
	for _, s := range m.HCISources {
		if s.URL == c.URL && s.active() {
			return fmt.Errorf("hcimig started the VM %s on this HCI from the boot image and has not put it back yet: put it back first (Add a machine, Sangfor HCI VM)", s.Name)
		}
	}
	return nil
}

// hciSourceTick puts VMs back whose migration is over, deleted or whose
// source was removed, finishes what a restart interrupted, and says when a
// VM is late. Called by the scheduler. m.mu held.
func (m *Manager) hciSourceTick() {
	for _, s := range m.HCISources {
		if s.busy || s.State == hsRestored || s.State == hsFailed {
			continue
		}
		why := ""
		switch s.State {
		case hsPreparing:
			// Only after a restart (busy is false): the work stopped half-way.
			why = "the manager restarted while it was preparing the VM"
		case hsRestoring:
			why = s.Why
			if why == "" {
				why = "the manager restarted while it was putting the VM back"
			}
		}
		if why == "" {
			if j := m.hsJob(s); j != nil {
				if s.JobID != j.ID {
					s.JobID = j.ID
					m.save()
				}
				if j.State == "done" {
					why = "its migration " + j.Name + " is finished"
				}
			} else if s.JobID != "" {
				why = "its migration was deleted"
			}
			if s.NodeID != "" && m.Nodes[s.NodeID] == nil {
				why = "the source was removed from the manager"
			}
		}
		if why == "" {
			if s.State == hsStarting && !s.Late && time.Since(s.Updated) > hciSourceLate {
				s.Late = true
				s.Detail = fmt.Sprintf("started from the boot image %s ago and has not reported in. Open the VM's console in HCI: its first lines say what is missing", roundMin(hciSourceLate))
				m.tr.Event(trace.Warn, "hci-source.late", fmt.Sprintf("HCI VM %s has not reported in %s after it was started from the boot image", s.Name, roundMin(hciSourceLate)), trace.F{"vmid": s.VMID})
				m.save()
				go m.nudge()
			}
			continue
		}
		if c := m.hsConnFor(s); c == nil || c.password == "" {
			if s.Detail != "waiting for the sign-in to "+s.URL+" to put the VM back ("+why+")" {
				s.Detail = "waiting for the sign-in to " + s.URL + " to put the VM back (" + why + ")"
				s.Why = why
				m.save()
				go m.nudge()
			}
			continue
		}
		s.busy = true
		go m.hsRestore(s, nil, why)
	}
}

// ---------------------------------------------------------------------------
// What the console shows

// hciSourceRows are the VMs of an HCI connection hcimig has changed, for the
// connection's card ("added"). m.mu held.
func (m *Manager) hciSourceRows(c *Connection) []map[string]interface{} {
	var out []map[string]interface{}
	seen := map[string]bool{}
	list := make([]*HCISource, 0, len(m.HCISources))
	for _, s := range m.HCISources {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Created.After(list[j].Created) })
	for _, s := range list {
		if s.URL != c.URL || seen[s.VMID] {
			continue
		}
		seen[s.VMID] = true
		if s.active() {
			out = append(out, map[string]interface{}{"vm": s.VMID, "name": s.Name, "added": true, "running": false, "hci_source": s.ID})
		}
	}
	return out
}

// hciSourcesView is every record, newest first, for the console.
func (m *Manager) hciSourcesView() []map[string]interface{} {
	list := make([]*HCISource, 0, len(m.HCISources))
	for _, s := range m.HCISources {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Created.After(list[j].Created) })
	out := []map[string]interface{}{}
	for _, s := range list {
		ch := []map[string]string{}
		for _, c := range s.Changes {
			x := map[string]string{"what": c.What, "from": c.From, "to": c.To, "state": c.State}
			if c.What == "cd" {
				x["from"], x["to"] = cdWords(c.From), cdWords(c.To)
			}
			if c.What == "boot" {
				x["from"], x["to"] = bootWords(c.From), bootWords(c.To)
			}
			if c.Error != "" {
				x["error"] = c.Error
			}
			ch = append(ch, x)
		}
		jobName := ""
		if j := m.hsJob(s); j != nil {
			jobName = j.Name
		}
		out = append(out, map[string]interface{}{"id": s.ID, "connection": s.Conn, "url": s.URL, "vmid": s.VMID, "name": s.Name, "macs": s.MACs,
			"state": s.State, "detail": s.Detail, "error": s.Error, "why": s.Why, "notes": s.Notes, "disks": s.disks(), "disk_word": s.DiskWord, "node_id": s.NodeID, "job": jobName,
			"image": s.Image, "datastore": s.Datastore, "image_result": s.ImageResult, "changes": ch, "busy": s.busy, "late": s.Late,
			"orig":    map[string]string{"power": s.Orig.Power, "cd": cdWords(s.Orig.CD), "boot": bootWords(s.Orig.Boot), "cd_slot": s.Orig.CDSlot},
			"created": s.Created, "updated": s.Updated})
	}
	return out
}
