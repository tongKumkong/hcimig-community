package manager

// Lists of machines (docs/api-reference.md, "Plans from a list"): the list a
// customer already has (an RVTools export, a CSV) is read into rows
// (internal/planlist), kept on the data disk, and
//
//   - assessed: what the list alone says about migrating its machines,
//     before any platform is connected;
//   - matched: once the platform connection exists, each row is matched to
//     a VM of its list (by the VM's UUIDs, then its id and name, then its
//     name and place; a row that could be two VMs is listed, never guessed);
//   - applied: a preview says what would be added, changed and made, and
//     the apply does exactly that through the batch path (batch.go), with
//     the role and scope checks of any other batch.
//
// The file is never kept: only the cleaned rows are. A list is seen by
// admins and by the account that imported it.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/planlist"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// JobPlan is what an imported list says about one machine beyond its wave
// and where it goes: the application group it belongs to and its place in
// the group's start order, who to ask about it, and a note. List and Key
// name the list and the row they came from.
type JobPlan struct {
	List  string `json:"list,omitempty"`
	Key   string `json:"key,omitempty"`
	Group string `json:"group,omitempty"`
	Order int    `json:"order,omitempty"`
	Owner string `json:"owner,omitempty"`
	Note  string `json:"note,omitempty"`
}

func (p *JobPlan) clone() *JobPlan {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// PlanList is one imported list: what it is and what it says in all. Its
// rows are in a file of their own (planStore).
type PlanList struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"` // the file's name, cleaned
	Kind    string     `json:"kind"`
	Created time.Time  `json:"created"`
	Updated *time.Time `json:"updated,omitempty"` // a newer list was imported over it
	Version int        `json:"version"`
	Account string     `json:"account,omitempty"` // who imported it ("" = admin)
	Bytes   int64      `json:"bytes"`
	SHA256  string     `json:"sha256"`
	Rows    int        `json:"rows"`
	Sheets  []string   `json:"sheets"`
	Unknown []string   `json:"unknown_columns"`
	Missing []string   `json:"missing_columns"`
	Notes   []string   `json:"notes"`
	// Assessment: what the list says in all (in the list of lists, left
	// out).
	Assessment *planlist.Assessment `json:"assessment,omitempty"`
	// Changes: what a newer import changed against the list before it.
	Changes *planChanges `json:"changes,omitempty"`
}

// planChanges is the difference between two imports of a list, by row.
type planChanges struct {
	Added   int `json:"added"`
	Removed int `json:"removed"`
	Changed int `json:"changed"`
	Same    int `json:"same"`
	// The first planNamesMax names of each.
	AddedNames   []string `json:"added_names"`
	RemovedNames []string `json:"removed_names"`
	ChangedNames []string `json:"changed_names"`
}

const (
	planListsMax = 20  // lists kept
	planNamesMax = 20  // names in a difference
	planRowsHot  = 2   // lists whose rows stay in memory
	planPageMax  = 500 // rows or items in one answer
)

// planStore keeps the lists: the index in memory and in plans/index.json,
// each list's rows in plans/<id>.json, read when asked for.
type planStore struct {
	mu     sync.Mutex
	loaded bool
	lists  map[string]*PlanList
	rows   map[string][]planlist.Row // the last few used; never changed once stored
	hot    []string
}

func (m *Manager) planDir() string { return filepath.Join(m.cfg.DataDir, "plans") }

// planLoad reads the index once. m.plans.mu held.
func (m *Manager) planLoad() {
	ps := &m.plans
	if ps.loaded {
		return
	}
	ps.loaded, ps.lists, ps.rows = true, map[string]*PlanList{}, map[string][]planlist.Row{}
	b, err := os.ReadFile(filepath.Join(m.planDir(), "index.json"))
	if err != nil {
		return
	}
	var in []*PlanList
	if json.Unmarshal(b, &in) != nil {
		return
	}
	for _, p := range in {
		if p != nil && planID(p.ID) {
			ps.lists[p.ID] = p
		}
	}
}

func planID(id string) bool {
	if len(id) < 6 || len(id) > 32 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// planSaveIndex writes the index. m.plans.mu held.
func (m *Manager) planSaveIndex() error {
	ps := &m.plans
	out := make([]*PlanList, 0, len(ps.lists))
	for _, p := range ps.lists {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.planDir(), 0o700); err != nil {
		return err
	}
	return writeSynced(filepath.Join(m.planDir(), "index.json"), b)
}

// planRows gives a list's rows (not to be changed). m.plans.mu held.
func (m *Manager) planRows(id string) ([]planlist.Row, error) {
	ps := &m.plans
	if r, ok := ps.rows[id]; ok {
		return r, nil
	}
	b, err := os.ReadFile(filepath.Join(m.planDir(), id+".json"))
	if err != nil {
		return nil, fmt.Errorf("the rows of this list cannot be read from the data disk: %v. Import the list again", err)
	}
	var rows []planlist.Row
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, fmt.Errorf("the rows of this list on the data disk are damaged: %v. Import the list again", err)
	}
	m.planKeep(id, rows)
	return rows, nil
}

// planKeep keeps a list's rows in memory, dropping the least recently used
// past planRowsHot. m.plans.mu held.
func (m *Manager) planKeep(id string, rows []planlist.Row) {
	ps := &m.plans
	ps.rows[id] = rows
	hot := []string{id}
	for _, h := range ps.hot {
		if h != id {
			hot = append(hot, h)
		}
	}
	for len(hot) > planRowsHot {
		delete(ps.rows, hot[len(hot)-1])
		hot = hot[:len(hot)-1]
	}
	ps.hot = hot
}

// planSees: an admin sees every list, another account the lists it
// imported.
func planSees(a *Account, p *PlanList) bool {
	return a == nil || a.Role == RoleAdmin || (p.Account != "" && p.Account == a.Name)
}

// planGet finds a list the account sees and its rows.
func (m *Manager) planGet(a *Account, id string, withRows bool) (*PlanList, []planlist.Row, error) {
	ps := &m.plans
	ps.mu.Lock()
	defer ps.mu.Unlock()
	m.planLoad()
	p := ps.lists[id]
	if p == nil || !planSees(a, p) {
		return nil, nil, errNotFound
	}
	c := *p
	if !withRows {
		return &c, nil, nil
	}
	rows, err := m.planRows(id)
	return &c, rows, err
}

// planImport reads a file into a list and keeps it. replace: the id of the
// list this is a newer export of ("" a new list).
func (m *Manager) planImport(a *Account, zone *time.Location, name string, data []byte, replace string) (*PlanList, error) {
	if a != nil && a.Role != RoleAdmin && a.Role != RoleOperator {
		return nil, fmt.Errorf("your account %s (%s) may not import a list", a.Name, a.Role)
	}
	l, err := planlist.Parse(data, name, zone, planlist.DefaultLimits)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	now := time.Now().UTC()
	p := &PlanList{ID: proto.NewToken()[:10], Name: planlist.Clean(filepath.Base(strings.ReplaceAll(name, "\\", "/")), 120), Kind: l.Kind, Created: now, Version: 1,
		Account: accountName(a), Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Rows: len(l.Rows),
		Sheets: orEmpty(l.Sheets), Unknown: orEmpty(l.Unknown), Missing: orEmpty(l.Missing), Notes: orEmpty(l.Notes), Assessment: planlist.Summarize(l.Rows)}
	if p.Name == "" || p.Name == "." {
		p.Name = "list"
	}
	rb, err := json.Marshal(l.Rows)
	if err != nil {
		return nil, err
	}
	ps := &m.plans
	ps.mu.Lock()
	defer ps.mu.Unlock()
	m.planLoad()
	if replace != "" {
		old := ps.lists[replace]
		if old == nil || !planSees(a, old) {
			return nil, fmt.Errorf("there is no list %q to import a newer one over", replace)
		}
		was, err := m.planRows(replace)
		if err != nil {
			was = nil // the old rows are gone: the new list simply takes its place
		}
		p.ID, p.Created, p.Version, p.Updated, p.Account = old.ID, old.Created, old.Version+1, &now, old.Account
		p.Changes = planDiff(was, l.Rows)
	} else if len(ps.lists) >= planListsMax {
		return nil, fmt.Errorf("%d lists are kept already: remove one that is no longer needed first", planListsMax)
	}
	if err := os.MkdirAll(m.planDir(), 0o700); err != nil {
		return nil, fmt.Errorf("the list cannot be kept on the data disk: %v", err)
	}
	if err := writeSynced(filepath.Join(m.planDir(), p.ID+".json"), rb); err != nil {
		return nil, fmt.Errorf("the list cannot be kept on the data disk: %v", err)
	}
	ps.lists[p.ID] = p
	m.planKeep(p.ID, l.Rows)
	if err := m.planSaveIndex(); err != nil {
		return nil, fmt.Errorf("the list cannot be kept on the data disk: %v", err)
	}
	c := *p
	return &c, nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// planRowSame: two imports say the same about a machine (what the list
// reports and what a person planned).
func planRowSame(a, b *planlist.Row) bool {
	ta := func(t *time.Time) int64 {
		if t == nil {
			return 0
		}
		return t.Unix()
	}
	if a.Name != b.Name || a.Wave != b.Wave || a.Group != b.Group || a.Order != b.Order || a.Destination != b.Destination || a.Datastore != b.Datastore ||
		a.Owner != b.Owner || a.Note != b.Note || a.NewAddress != b.NewAddress || a.NewGateway != b.NewGateway || a.NewDNS != b.NewDNS || ta(a.WindowStart) != ta(b.WindowStart) || ta(a.WindowEnd) != ta(b.WindowEnd) || len(a.NetworkMap) != len(b.NetworkMap) ||
		a.OS != b.OS || a.Power != b.Power || a.Disks != b.Disks || a.ProvisionedMB != b.ProvisionedMB || a.Cluster != b.Cluster || a.Folder != b.Folder ||
		strings.Join(a.Flags, ",") != strings.Join(b.Flags, ",") {
		return false
	}
	for k, v := range a.NetworkMap {
		if b.NetworkMap[k] != v {
			return false
		}
	}
	return true
}

func planDiff(was, now []planlist.Row) *planChanges {
	d := &planChanges{AddedNames: []string{}, RemovedNames: []string{}, ChangedNames: []string{}}
	old := make(map[string]*planlist.Row, len(was))
	for i := range was {
		old[was[i].Key] = &was[i]
	}
	seen := make(map[string]bool, len(now))
	for i := range now {
		r := &now[i]
		seen[r.Key] = true
		o := old[r.Key]
		switch {
		case o == nil:
			d.Added++
			if len(d.AddedNames) < planNamesMax {
				d.AddedNames = append(d.AddedNames, r.Name)
			}
		case planRowSame(o, r):
			d.Same++
		default:
			d.Changed++
			if len(d.ChangedNames) < planNamesMax {
				d.ChangedNames = append(d.ChangedNames, r.Name)
			}
		}
	}
	for i := range was {
		if !seen[was[i].Key] {
			d.Removed++
			if len(d.RemovedNames) < planNamesMax {
				d.RemovedNames = append(d.RemovedNames, was[i].Name)
			}
		}
	}
	return d
}

func (m *Manager) planRemove(a *Account, id string) error {
	ps := &m.plans
	ps.mu.Lock()
	defer ps.mu.Unlock()
	m.planLoad()
	p := ps.lists[id]
	if p == nil || !planSees(a, p) {
		return errNotFound
	}
	if a != nil && a.Role != RoleAdmin && a.Role != RoleOperator {
		return fmt.Errorf("your account %s (%s) may not remove a list", a.Name, a.Role)
	}
	delete(ps.lists, id)
	delete(ps.rows, id)
	os.Remove(filepath.Join(m.planDir(), id+".json"))
	return m.planSaveIndex()
}

// ---------------------------------------------------------------------------
// Matching a list's rows to the VMs of a connection

// planIndex is a connection's VM list by what a row can name a VM by.
type planIndex struct {
	l      *listing
	uuid   map[string][]int
	bios   map[string][]int
	ref    map[string]int
	name   map[string][]int
	hasIDs bool // the list of VMs carries UUIDs (vSphere)
}

func newPlanIndex(l *listing) *planIndex {
	x := &planIndex{l: l, uuid: map[string][]int{}, bios: map[string][]int{}, ref: map[string]int{}, name: map[string][]int{}}
	for i := range l.Rows {
		v := &l.Rows[i]
		if v.UUID != "" {
			x.uuid[v.UUID] = append(x.uuid[v.UUID], i)
			x.hasIDs = true
		}
		if v.BIOSUUID != "" {
			x.bios[v.BIOSUUID] = append(x.bios[v.BIOSUUID], i)
			x.hasIDs = true
		}
		x.ref[strings.ToLower(v.Ref)] = i
		n := strings.ToLower(v.Name)
		x.name[n] = append(x.name[n], i)
	}
	return x
}

// folderSame: a list's folder and a listed VM's folder name the same place.
// Lists write the path in several ways ("/DC/vm/Finance/Web", "Finance/Web",
// "Web"): one is the end of the other, by whole folder names.
func folderSame(a, b string) bool {
	a, b = strings.ToLower(strings.Trim(a, "/")), strings.ToLower(strings.Trim(b, "/"))
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	return strings.HasSuffix(a, "/"+b) || strings.HasSuffix(b, "/"+a)
}

// placeFits: the place the row gives does not contradict the VM's.
func placeFits(r *planlist.Row, v *vmRow) bool {
	o := v.Origin
	if o == nil {
		return true
	}
	if r.Datacenter != "" && o.Datacenter != "" && !strings.EqualFold(r.Datacenter, o.Datacenter) {
		return false
	}
	if r.Cluster != "" && o.Cluster != "" && !strings.EqualFold(r.Cluster, o.Cluster) {
		return false
	}
	if r.Folder != "" && o.Folder != "" && !folderSame(r.Folder, o.Folder) {
		return false
	}
	return true
}

func vmWhere(v *vmRow) string {
	s := v.Name + " (" + v.Ref
	if o := v.Origin; o != nil {
		for _, p := range []string{o.Datacenter, o.Cluster, o.Folder} {
			if p != "" {
				s += ", " + p
			}
		}
	}
	return s + ")"
}

// match finds the VM a row names: its index in the list, how it was found,
// or why it was not ("" index -1). Never a guess: two candidates are named
// and none is taken.
func (x *planIndex) match(r *planlist.Row) (idx int, by, why string) {
	several := func(say string, c []int) (int, string, string) {
		var names []string
		for i, k := range c {
			if i == 5 {
				names = append(names, fmt.Sprintf("and %d more", len(c)-5))
				break
			}
			names = append(names, vmWhere(&x.l.Rows[k]))
		}
		return -1, "", fmt.Sprintf(say, len(c), strings.Join(names, ", "))
	}
	narrow := func(c []int) []int {
		var out []int
		for _, k := range c {
			if strings.EqualFold(x.l.Rows[k].Name, r.Name) {
				out = append(out, k)
			}
		}
		return out
	}
	// 1. The VM's instance UUID (some lists write the BIOS UUID in that
	// column: looked for there too).
	if r.UUID != "" {
		if c := x.uuid[r.UUID]; len(c) == 1 {
			return c[0], "uuid", ""
		} else if len(c) > 1 {
			return several("%d VMs have this instance UUID: %s. Leave the UUID out of the row and give the VM's datacenter, cluster and folder", c)
		}
		if c := x.bios[r.UUID]; len(c) == 1 {
			return c[0], "bios-uuid", ""
		} else if len(c) > 1 {
			if n := narrow(c); len(n) == 1 {
				return n[0], "bios-uuid", ""
			}
			return several("%d VMs have this BIOS UUID (clones of one machine): %s. Give the VM's instance UUID in the list", c)
		}
		// A platform whose VM id is a UUID (Nutanix, Hyper-V).
		if i, ok := x.ref[r.UUID]; ok {
			return i, "id", ""
		}
	}
	// 2. The BIOS UUID.
	if r.BIOSUUID != "" {
		if c := x.bios[r.BIOSUUID]; len(c) == 1 {
			return c[0], "bios-uuid", ""
		} else if len(c) > 1 {
			if n := narrow(c); len(n) == 1 {
				return n[0], "bios-uuid", ""
			}
			return several("%d VMs have this BIOS UUID (clones of one machine): %s. Give the VM's instance UUID in the list", c)
		}
	}
	// A VM of this name with other UUIDs is another machine (a list of
	// another vCenter, a VM that was made again): not taken for it.
	differs := func(k int) bool {
		v := &x.l.Rows[k]
		if r.UUID == "" && r.BIOSUUID == "" || v.UUID == "" && v.BIOSUUID == "" {
			return false
		}
		return true // the row's UUIDs matched nothing above, and this VM has UUIDs
	}
	// 3. Its id on the platform together with its name.
	if r.Ref != "" {
		if i, ok := x.ref[strings.ToLower(r.Ref)]; ok && strings.EqualFold(x.l.Rows[i].Name, r.Name) && !differs(i) {
			return i, "id+name", ""
		}
	}
	// 4. Its name, within the place the row gives.
	all := x.name[strings.ToLower(r.Name)]
	if len(all) == 0 {
		return -1, "", "no VM of this name (or UUID) in the connection's list: list them again if the VM is new, or choose the connection that has it"
	}
	var c []int
	other := 0
	for _, k := range all {
		if differs(k) {
			other++
			continue
		}
		if placeFits(r, &x.l.Rows[k]) {
			c = append(c, k)
		}
	}
	switch {
	case len(c) == 1:
		if r.Datacenter != "" || r.Cluster != "" || r.Folder != "" {
			return c[0], "name+place", ""
		}
		return c[0], "name", ""
	case len(c) > 1:
		return several("%d VMs have this name: %s. Give the VM's UUID, or its datacenter, cluster and folder, in the list", c)
	case other > 0:
		return -1, "", "a VM of this name is there with another UUID than the list gives, so it is not taken for the same machine"
	}
	return -1, "", "a VM of this name is there, in another datacenter, cluster or folder than the list gives"
}

// ---------------------------------------------------------------------------
// The outcome: what applying a list to a connection would do

// planItem is one row of a list against a connection.
type planItem struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	// State: add (a machine would be added) | update (it is added; its
	// wave or plan would change) | same (added, nothing to change) |
	// not-planned (matched; the list gives it no wave and no destination) |
	// skip (a template, a placeholder, nothing to copy) | ambiguous |
	// unmatched | refused (matched, and it cannot be added as the list says)
	State string `json:"state"`
	By    string `json:"by,omitempty"`  // how the VM was found
	Ref   string `json:"ref,omitempty"` // the VM on the connection
	VM    string `json:"vm,omitempty"`  // its name there, when it differs
	Job   string `json:"job,omitempty"` // the machine it already is
	Wave  string `json:"wave,omitempty"`
	// Destination: where it would go; Decided: what says so (the list, a
	// rule, the wave's target, the only destination).
	Destination string            `json:"destination,omitempty"`
	Decided     string            `json:"decided,omitempty"`
	Datastore   string            `json:"datastore,omitempty"`
	Networks    map[string]string `json:"networks,omitempty"`
	Addresses   []CardChoice      `json:"addresses,omitempty"` // of the new VM of a machine to be added
	Group       string            `json:"group,omitempty"`
	Order       int               `json:"order,omitempty"`
	Verdict     string            `json:"verdict,omitempty"`
	Off         bool              `json:"off,omitempty"` // to be added, and switched off now
	Changes     []string          `json:"changes,omitempty"`
	Reason      string            `json:"reason,omitempty"`
	Notes       []string          `json:"notes,omitempty"`
	own         *batchOwn
	jobPlan     *JobPlan
	addrs       []CardChoice // the addresses of its new VM, where the list changes them
	addrsErr    error
}

// planWave is a wave the list names.
type planWave struct {
	Name        string     `json:"name"`
	Exists      bool       `json:"exists"`
	Make        bool       `json:"make"` // the apply makes it
	Machines    int        `json:"machines"`
	WindowStart *time.Time `json:"window_start,omitempty"`
	WindowEnd   *time.Time `json:"window_end,omitempty"`
	Note        string     `json:"note,omitempty"`
}

// planWaveAcc: a planWave while the rows are walked (the windows its rows
// give).
type planWaveAcc struct {
	planWave
	windows map[string]bool
}

// planDest is what would be added to one destination.
type planDest struct {
	Destination string `json:"destination"`
	Machines    int    `json:"machines"`
	CPUs        int    `json:"cpus"`
	MemoryMB    int64  `json:"memory_mb"`
	DiskMB      int64  `json:"disk_mb"`
}

// planOutcome is the preview, and what an apply then did.
type planOutcome struct {
	List       string         `json:"list"`
	Version    int            `json:"version"`
	Connection string         `json:"connection"`
	ListedAt   time.Time      `json:"listed_at"` // when the connection's VMs were last listed
	Counts     map[string]int `json:"counts"`
	Waves      []planWave     `json:"waves"`
	Adds       []planDest     `json:"destinations"`
	Off        int            `json:"off"`   // of those to be added: switched off now
	Total      int            `json:"total"` // items after the filter
	Page       int            `json:"page"`
	PageSize   int            `json:"page_size"`
	Items      []planItem     `json:"items"`
	// Set by an apply.
	Applied   bool     `json:"applied"`
	Batch     string   `json:"batch,omitempty"`
	WavesMade []string `json:"waves_made,omitempty"`
	Updated   int      `json:"updated,omitempty"`
	all       []planItem
}

// planReq is the body of POST /api/plans/<id>/apply, and what the query of
// GET /api/plans/<id>/preview says (connection, wave=a&wave=b, state, q,
// page, page_size, refresh=1).
type planReq struct {
	Connection string `json:"connection"`
	// Waves: only the rows of these waves ("" in the list: rows without a
	// wave). Empty: every row.
	Waves []string `json:"waves,omitempty"`
	// Key: an apply with the same key again starts nothing twice.
	Key string `json:"key,omitempty"`
	// Setup: the set-up of the machines an apply adds, as setup of POST
	// /api/jobs/batch. Its destination and target are not read: the list,
	// the rules and the waves say where each machine goes. Without it:
	// planSetup.
	Setup *BatchSetup `json:"setup,omitempty"`
	// Preview only: the items of one state, a search in their names, a page.
	State    string `json:"state,omitempty"`
	Q        string `json:"q,omitempty"`
	Page     int    `json:"page,omitempty"`
	PageSize int    `json:"page_size,omitempty"`
	// age: how old the connection's list of VMs may be (0: listMaxAge;
	// below 0: list them again now, ?refresh=1 of a preview).
	age time.Duration
}

// planRank: the order of the states in a list of every state.
var planRank = map[string]int{"refused": 0, "ambiguous": 1, "unmatched": 2, "add": 3, "update": 4, "not-planned": 5, "same": 6, "skip": 7}

var planStates = []string{"add", "update", "same", "not-planned", "skip", "ambiguous", "unmatched", "refused"}

// planOutcomeOf works out what applying rows to a connection would do, for
// this account. Nothing is changed.
func (m *Manager) planOutcomeOf(p *PlanList, rows []planlist.Row, req planReq, a *Account) (*planOutcome, error) {
	limited := a != nil && a.Role != RoleAdmin
	m.mu.Lock()
	c := m.Conns[req.Connection]
	if c != nil && limited && !m.connIn(a, c.Name) {
		c = nil
	}
	m.mu.Unlock()
	if c == nil {
		return nil, fmt.Errorf("no connection called %q", req.Connection)
	}
	if connKinds[c.Kind] == nil {
		return nil, fmt.Errorf("a %s connection has no VMs to match a list with", c.Kind)
	}
	age := req.age
	if age == 0 {
		age = listMaxAge
	}
	l, err := m.listConn(c, age)
	if err != nil {
		return nil, err
	}
	x := newPlanIndex(l)
	only := map[string]bool{}
	for _, w := range req.Waves {
		only[w] = true
	}
	out := &planOutcome{List: p.ID, Version: p.Version, Connection: c.Name, ListedAt: l.At, Counts: map[string]int{}, Waves: []planWave{}, Adds: []planDest{}}
	for _, s := range planStates {
		out.Counts[s] = 0
	}
	waves := map[string]*planWaveAcc{}
	dests := map[string]*planDest{}
	taken := map[int]string{}    // VM -> the row that names it
	gives := map[string]string{} // a new address at a destination -> the row that gives it

	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.keepGiven()()
	added := m.addedOf(c.Name)
	rulesAny := m.Mappings.any()
	moves := map[*Job]bool{} // their new address changes with this list, so another may get it
	for i := range rows {
		if given, _ := listAddresses(&rows[i]); len(given) > 0 && (len(only) == 0 || only[rows[i].Wave]) {
			if idx, _, _ := x.match(&rows[i]); idx >= 0 {
				if j := m.Jobs[added[l.Rows[idx].Ref]]; j != nil {
					left, _ := m.listChanges(j, given)
					moves[j] = len(left) > 0
				}
			}
		}
	}
	for i := range rows {
		r := &rows[i]
		if len(only) > 0 && !only[r.Wave] {
			continue
		}
		it := planItem{Key: r.Key, Name: r.Name, Wave: r.Wave, Group: r.Group, Order: r.Order, Verdict: r.Verdict}
		set := func(state, reason string) {
			it.State, it.Reason = state, reason
			out.Counts[state]++
			out.all = append(out.all, it)
		}
		if r.Route == planlist.RouteSkip {
			why := "not a machine to migrate"
			for _, f := range r.Flags {
				if f == planlist.FlagTemplate || f == planlist.FlagPlaceholder || f == planlist.FlagNoDisks {
					why = planlist.FlagText(f)
				}
			}
			set("skip", why)
			continue
		}
		idx, by, why := x.match(r)
		if idx < 0 {
			if strings.Contains(why, " VMs ") {
				set("ambiguous", why)
			} else {
				set("unmatched", why)
			}
			continue
		}
		if first, dup := taken[idx]; dup {
			set("ambiguous", fmt.Sprintf("the row %q of the list already names this VM (%s)", first, vmWhere(&l.Rows[idx])))
			continue
		}
		taken[idx] = r.Name
		v := &l.Rows[idx]
		it.By, it.Ref = by, v.Ref
		if v.Name != r.Name {
			it.VM = v.Name
		}
		if len(r.Problems) > 0 {
			it.Notes = append(it.Notes, "not read from the list: "+strings.Join(r.Problems, "; "))
		}
		given, err := listAddresses(r)
		if err != nil {
			it.Notes = append(it.Notes, listAddressNo+err.Error())
		}
		for _, g := range given {
			ip, _, _ := strings.Cut(g.Address, "/")
			if at := r.Destination + " " + ip; ip != "" && gives[at] != "" {
				it.Notes = append(it.Notes, fmt.Sprintf("the row %q of the list has the same new address, %s", gives[at], ip))
			} else {
				gives[at] = r.Name
			}
		}
		wantPlan := &JobPlan{List: p.ID, Key: r.Key, Group: r.Group, Order: r.Order, Owner: r.Owner, Note: r.Note}
		if g := strings.TrimSpace(r.Group); limited && g != "" {
			if err := m.groupMayJoin(a, g); err != nil {
				it.Notes = append(it.Notes, fmt.Sprintf("the list says application group %s, but %v: the machine is not put into it", g, err))
			}
		}
		planSays := r.Group != "" || r.Order != 0 || r.Owner != "" || r.Note != ""

		// Already a machine here: only its wave and its plan can change.
		if id := added[v.Ref]; id != "" && m.Jobs[id] != nil {
			j := m.Jobs[id]
			it.Job, it.Destination = j.ID, j.Destination
			if limited && !m.seesJob(a, j) {
				set("refused", "this VM is already added as a machine outside your account's scope")
				continue
			}
			over := j.State == "done" || j.State == "cutover"
			if r.Wave != "" && r.Wave != j.Wave {
				switch {
				case over:
					it.Notes = append(it.Notes, fmt.Sprintf("the list says wave %s; its cutover has started or is over, so it stays where it is", r.Wave))
				case m.Waves[r.Wave] == nil && limited:
					it.Notes = append(it.Notes, fmt.Sprintf("the list says wave %s, which does not exist yet: an admin makes waves", r.Wave))
				case limited && !listHas(a.Scope.Waves, r.Wave):
					it.Notes = append(it.Notes, fmt.Sprintf("the list says wave %s, which your account may not use", r.Wave))
				default:
					it.Changes = append(it.Changes, fmt.Sprintf("wave: %s -> %s", orText(j.Wave, "none"), r.Wave))
					if j.Wave != "" && j.CutoverPlan != nil {
						// joinWave: the night it is moved away from is over for it.
						it.Changes = append(it.Changes, fmt.Sprintf("its cutover planned for %s is cancelled: plan it again in wave %s", j.CutoverPlan.Format("2006-01-02 15:04 MST"), r.Wave))
					}
					it.own = &batchOwn{wave: r.Wave}
				}
			}
			if r.Destination != "" && r.Destination != j.Destination {
				it.Notes = append(it.Notes, fmt.Sprintf("the list says destination %s; the machine goes to %s. Where a machine goes is changed on its own page, not from a list", r.Destination, j.Destination))
			}
			cur := j.Plan
			if planSays || cur != nil && cur.List == p.ID {
				if cur == nil {
					cur = &JobPlan{}
				}
				for _, d := range []struct{ what, was, now string }{{"group", cur.Group, r.Group}, {"order", ordText(cur.Order), ordText(r.Order)}, {"owner", cur.Owner, r.Owner}, {"note", cur.Note, r.Note}} {
					if d.was != d.now {
						it.Changes = append(it.Changes, fmt.Sprintf("%s: %s -> %s", d.what, orText(d.was, "none"), orText(d.now, "none")))
						it.jobPlan = wantPlan
					}
				}
			}
			if left, words := m.listChanges(j, given); len(left) > 0 {
				var ns *needSCP // asked when it is applied
				var twice *givenTwice
				if _, _, err := m.checkAddresses(j, left); err != nil && !errors.As(err, &ns) && !(errors.As(err, &twice) && moves[twice.by]) {
					it.Notes = append(it.Notes, listAddressNo+m.givenFor(a, err).Error())
				} else {
					it.Changes, it.addrs = append(it.Changes, words...), left
				}
			}
			if it.own != nil {
				m.planWaveCount(waves, r, limited)
			}
			if len(it.Changes) > 0 {
				set("update", "")
			} else {
				set("same", "")
			}
			continue
		}

		// Not added yet.
		if r.Wave == "" && r.Destination == "" {
			set("not-planned", "the list gives it no wave and no destination: fill one in to add it from the list")
			continue
		}
		if v.Blocked != "" {
			set("refused", "cannot be read: "+orText(v.Error, v.Blocked))
			continue
		}
		var waveT *Target
		if r.Wave != "" {
			w := m.Waves[r.Wave]
			switch {
			case w == nil && limited:
				set("refused", fmt.Sprintf("wave %s does not exist yet: an admin makes waves", r.Wave))
				continue
			case limited && !listHas(a.Scope.Waves, r.Wave):
				set("refused", fmt.Sprintf("your account %s may not use wave %s", a.Name, r.Wave))
				continue
			}
			if w != nil {
				waveT = w.Target
			}
		}
		own := &batchOwn{wave: r.Wave, plan: wantPlan, addrs: given}
		if !planSays {
			own.plan = &JobPlan{List: p.ID, Key: r.Key}
		}
		// Where it goes, in the order a job's creation decides it.
		var t *Target
		switch {
		case r.Destination != "":
			if m.Dests[r.Destination] == nil {
				set("refused", fmt.Sprintf("destination %q is not configured", r.Destination))
				continue
			}
			it.Destination, it.Decided = r.Destination, "the list"
			own.destination = r.Destination
			if r.Datastore != "" || len(r.NetworkMap) > 0 {
				own.target = &Target{Destination: r.Destination, Datastore: r.Datastore, Networks: r.NetworkMap}
				own.destination = ""
				it.Datastore, it.Networks = r.Datastore, r.NetworkMap
			}
		default:
			rule := ""
			// The origin a new machine of this VM gets (origin.go), as the
			// dry run of the rules reads it (mapping.go, hResolve).
			org := v.Origin
			if org == nil {
				org = &Origin{Connection: c.Name}
			}
			if t, rule = m.Mappings.pickRule(org, v.Name); t != nil {
				it.Decided = rule
			} else if !waveT.empty() {
				t, it.Decided = waveT, "the target of wave "+r.Wave
			} else if t, rule = m.Mappings.pickDefault(org); t != nil {
				it.Decided = rule
			}
			if t != nil {
				it.Destination = t.Destination
				if t.Pool != "" {
					it.Destination = orText(t.PoolName, t.Pool)
				}
			} else {
				d, err := m.defaultDestination()
				if err != nil {
					msg := err.Error()
					if rulesAny {
						msg = "no rule matches and " + msg
					}
					set("refused", msg+" (the destination column of the list, a mapping rule or the wave's target)")
					continue
				}
				it.Destination, it.Decided = d, "the only destination"
			}
			if r.Datastore != "" || len(r.NetworkMap) > 0 {
				it.Notes = append(it.Notes, "the list gives a datastore or networks without a destination: they are used only together with the destination column")
			}
		}
		if limited {
			if t != nil && t.Pool != "" {
				if !m.tenantIn(a, t) {
					set("refused", fmt.Sprintf("your account %s may not migrate into SCP tenant %s", a.Name, orText(t.TenantName, "admin")))
					continue
				}
			} else if !listHas(a.Scope.Destinations, it.Destination) {
				set("refused", fmt.Sprintf("your account %s may not migrate to destination %s", a.Name, it.Destination))
				continue
			}
		}
		if v.Dynamic.Unknown() {
			it.Notes = append(it.Notes, memoryUnseen(v.Dynamic))
		}
		if v.ManagedBy != "" {
			it.Notes = append(it.Notes, managedNote(v.ManagedBy))
		}
		it.own, it.Addresses = own, given
		if it.Off = c.Kind != "hci" && powerSays(v.Power) == "off"; it.Off {
			out.Off++
		}
		m.planWaveCount(waves, r, limited)
		d := dests[it.Destination]
		if d == nil {
			d = &planDest{Destination: it.Destination}
			dests[it.Destination] = d
		}
		d.Machines++
		d.CPUs += v.CPUs
		d.MemoryMB += v.MemoryMB
		d.DiskMB += v.DiskBytes >> 20
		set("add", "")
	}
	for _, w := range waves {
		out.Waves = append(out.Waves, w.planWave)
	}
	sort.Slice(out.Waves, func(i, j int) bool { return out.Waves[i].Name < out.Waves[j].Name })
	for _, d := range dests {
		out.Adds = append(out.Adds, *d)
	}
	sort.Slice(out.Adds, func(i, j int) bool { return out.Adds[i].Destination < out.Adds[j].Destination })
	return out, nil
}

// listAddresses: what a row of a list says of the new VM's addresses, checked as far as
// that is possible without the machine.
func listAddresses(r *planlist.Row) (out []CardChoice, err error) {
	l, err := r.NewAddrs()
	for _, a := range l {
		c := CardChoice{Card: a.Card, CardAddress: CardAddress{Address: a.Address, Gateway: a.Gateway, DNS: a.DNS}}
		if _, err := cleanAddress(c.CardAddress); err != nil {
			return nil, fmt.Errorf("card %d: %v", a.Card, err)
		}
		out = append(out, c)
	}
	return out, err
}

// listChanges: the cards for which a list says something else than the new VM of j gets
// now, and the changes in the words of its columns. A gateway or DNS servers that the
// list leaves out stay. m.mu held.
func (m *Manager) listChanges(j *Job, given []CardChoice) (left []CardChoice, words []string) {
	all := m.chosenAddrs(j)
	over := j.State == "cutover" || j.State == "done"
	for _, g := range given {
		of := ""
		if m.newCards(j) > 1 {
			of = fmt.Sprintf(" (card %d)", g.Card)
		}
		say := func(col, was, now string) {
			words = append(words, fmt.Sprintf("%s%s: %s -> %s", col, of, orText(was, "none"), now))
		}
		var c chosen
		had := g.Card >= 1 && g.Card <= len(all) && all[g.Card-1] != nil
		if had {
			c = *all[g.Card-1]
		}
		was := ""
		if had {
			was = c.text()
		} else if j.NewAddrs != nil {
			was = planlist.AsSource
		}
		if g.Address == "" {
			if had || was == "" && !over {
				say("new_address", was, planlist.AsSource)
				left = append(left, g)
			}
			continue
		}
		want, err := cleanAddress(g.CardAddress)
		if err != nil {
			continue // listAddresses has said it
		}
		n := len(words)
		if want.Address != was {
			say("new_address", was, want.Address)
		} else {
			want.Gateway = orText(want.Gateway, c.gw)
			if len(want.DNS) == 0 {
				want.DNS = c.dns
			}
		}
		if want.Gateway != "" && want.Gateway != c.gw {
			say("new_gateway", c.gw, want.Gateway)
		}
		if d := strings.Join(want.DNS, " "); d != "" && d != strings.Join(c.dns, " ") {
			say("new_dns", strings.Join(c.dns, " "), d)
		}
		if len(words) > n {
			left = append(left, CardChoice{Card: g.Card, CardAddress: want})
		}
	}
	return left, words
}

// listAddressNo begins the note on a new address that cannot be taken as the list has it.
const listAddressNo = "the new address in the list is not used: "

// planWords: what a list says about a machine, for its record.
func planWords(p *JobPlan, wave string) string {
	var w []string
	for _, d := range []struct{ what, v string }{{"wave", wave}, {"group", p.Group}, {"order", ordText(p.Order)}, {"owner", p.Owner}, {"note", p.Note}} {
		if d.v != "" {
			w = append(w, d.what+" "+d.v)
		}
	}
	if len(w) == 0 {
		return "the list says no more than where it goes"
	}
	return strings.Join(w, "; ")
}

func ordText(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// planWaveCount notes a wave a row to add or move names: whether it is
// there, whether the apply makes it, and the window its rows give. m.mu
// held.
func (m *Manager) planWaveCount(ws map[string]*planWaveAcc, r *planlist.Row, limited bool) {
	if r.Wave == "" {
		return
	}
	w := ws[r.Wave]
	if w == nil {
		old := m.Waves[r.Wave]
		w = &planWaveAcc{planWave: planWave{Name: r.Wave, Exists: old != nil, Make: old == nil && !limited}, windows: map[string]bool{}}
		if old != nil {
			w.WindowStart, w.WindowEnd = old.WindowStart, old.WindowEnd
		}
		ws[r.Wave] = w
	}
	w.Machines++
	if r.WindowStart == nil && r.WindowEnd == nil {
		return
	}
	k := ""
	if r.WindowStart != nil {
		k = r.WindowStart.UTC().Format(time.RFC3339)
	}
	k += "/"
	if r.WindowEnd != nil {
		k += r.WindowEnd.UTC().Format(time.RFC3339)
	}
	if w.windows[k] {
		return
	}
	w.windows[k] = true
	switch {
	case w.Exists:
		same := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
		if !same(w.WindowStart, r.WindowStart) || !same(w.WindowEnd, r.WindowEnd) {
			w.Note = "the list gives a cutover window that is not this wave's: a wave's window is changed on the wave's page, not from a list"
		}
	case len(w.windows) > 1:
		w.WindowStart, w.WindowEnd = nil, nil
		w.Note = "the rows of this wave give different cutover windows: the wave is made without a window. Set it on the wave's page"
	case r.WindowStart == nil || r.WindowEnd == nil:
		w.Note = "the list gives only one end of the cutover window: the wave is made without a window. Set it on the wave's page"
	default:
		w.WindowStart, w.WindowEnd = r.WindowStart, r.WindowEnd
	}
}

// page puts the items of one state (or all), searched and paged, into
// Items.
func (o *planOutcome) page(req planReq) {
	q := strings.ToLower(strings.TrimSpace(req.Q))
	var sel []planItem
	for i := range o.all {
		it := &o.all[i]
		if req.State != "" && it.State != req.State {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(it.Name), q) && !strings.Contains(strings.ToLower(it.VM), q) {
			continue
		}
		sel = append(sel, *it)
	}
	if req.State == "" {
		// Every state together: what needs a person first, then what would
		// be done, then what is already as the list says.
		sort.SliceStable(sel, func(i, j int) bool { return planRank[sel[i].State] < planRank[sel[j].State] })
	}
	o.Total = len(sel)
	size, page := req.PageSize, req.Page
	if size <= 0 || size > planPageMax {
		size = 100
	}
	if page < 1 {
		page = 1
	}
	o.Page, o.PageSize = page, size
	from := (page - 1) * size
	if from > len(sel) {
		from = len(sel)
	}
	to := from + size
	if to > len(sel) {
		to = len(sel)
	}
	o.Items = append([]planItem{}, sel[from:to]...)
}

// planSetup is the set-up of a machine added from a list when the apply
// names none: added and not started (a person, or its wave, starts it),
// no schedule, the source left as it is at cutover, the system quiesced for
// a copy, the new VM started at cutover unless the machine is switched off.
var planSetup = BatchSetup{Freeze: true, StartDest: true, OffStaysOff: true, Path: "auto"}

// planApply does what the preview said: makes the waves the list names
// that are not there (an admin only), moves and updates the machines
// already added, and starts one batch for the machines to add.
func (m *Manager) planApply(r *http.Request, p *PlanList, rows []planlist.Row, req planReq) (*planOutcome, error) {
	a := acctOf(r)
	if a != nil && a.Role != RoleAdmin && a.Role != RoleOperator {
		return nil, fmt.Errorf("your account %s (%s) may not add machines", a.Name, a.Role)
	}
	out, err := m.planOutcomeOf(p, rows, req, a)
	if err != nil {
		return nil, err
	}
	if out.Counts["add"]+out.Counts["update"] == 0 {
		return nil, errors.New("nothing to do: the list adds no machine to this connection and changes none (see the preview for why)")
	}
	// 1. The waves.
	m.mu.Lock()
	for _, w := range out.Waves {
		if !w.Make || m.Waves[w.Name] != nil {
			continue
		}
		if m.Waves == nil {
			m.Waves = map[string]*Wave{}
		}
		nw := &Wave{Name: w.Name, Note: "from the list " + p.Name, WindowStart: w.WindowStart, WindowEnd: w.WindowEnd, Created: time.Now().UTC()}
		m.Waves[w.Name] = nw
		out.WavesMade = append(out.WavesMade, w.Name)
	}
	// 2. The machines already added.
	var refs []string
	own := map[string]*batchOwn{}
	for i := range out.all {
		it := &out.all[i]
		switch it.State {
		case "add":
			refs = append(refs, it.Ref)
			own[it.Ref] = it.own
		case "update":
			j := m.Jobs[it.Job]
			if j == nil {
				continue
			}
			if it.own != nil && it.own.wave != "" && it.own.wave != j.Wave {
				if err := m.joinWave(j, it.own.wave); err != nil {
					it.Notes = append(it.Notes, "not moved to wave "+it.own.wave+": "+err.Error())
					continue
				}
			}
			if it.jobPlan != nil {
				j.Plan = it.jobPlan.clone()
				if note := m.planGroup(j, a); note != "" {
					it.Notes = append(it.Notes, note)
				}
			}
			j.logStep(trace.Info, "plan.apply", trace.PhOK, fmt.Sprintf("the list %s (import %d) was applied to this machine: %s", p.Name, p.Version, strings.Join(it.Changes, "; ")),
				trace.F{"list": p.ID, "version": p.Version, "changes": it.Changes, "by": accountName(a)})
			out.Updated++
		}
	}
	if len(out.WavesMade) > 0 || out.Updated > 0 {
		m.save()
	}
	m.mu.Unlock()
	// 3. Their new addresses: one that another machine of the list gives up is free
	// after that one's turn.
	for again := true; again; {
		again = false
		for i := range out.all {
			it := &out.all[i]
			if it.addrs == nil {
				continue
			}
			if _, it.addrsErr = m.SetAddresses(it.Job, it.addrs, a); it.addrsErr == nil {
				it.addrs, again = nil, true
			}
		}
	}
	for i := range out.all {
		if it := &out.all[i]; it.addrsErr != nil {
			it.Notes = append(it.Notes, listAddressNo+it.addrsErr.Error())
		}
	}
	for _, w := range out.WavesMade {
		m.audit(r, "wave.create", w, trace.F{"from_list": p.ID})
	}
	// 4. The machines to add: one batch, each VM with what the list says
	// for it.
	if len(refs) > 0 {
		setup := planSetup
		if req.Setup != nil {
			setup = *req.Setup
			setup.Destination, setup.Target = "", nil
		}
		b, _, err := m.startBatch(BatchReq{acct: a, zone: reqZone(r), Key: req.Key, Connection: out.Connection, Refs: refs, Setup: &setup, own: own})
		if err != nil {
			return out, fmt.Errorf("the machines could not be added: %v", err)
		}
		out.Batch = b.ID
	}
	out.Applied = true
	return out, nil
}

// ---------------------------------------------------------------------------
// HTTP

// planUploadMax: the body of an import (the file itself).
var planUploadMax = planlist.DefaultLimits.MaxBytes

// planImports: imports read at once. Each holds its file and what is kept
// of its rows (bounded by planlist.Limits); a further import waits for its
// turn, so many at once cannot take the memory the copies run in.
var planImports = make(chan struct{}, 2)

// hPlans: /api/plans and below.
func (m *Manager) hPlans(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/plans"), "/")
	a := acctOf(r)
	if rest == "" {
		switch r.Method {
		case http.MethodGet:
			ps := &m.plans
			ps.mu.Lock()
			m.planLoad()
			out := []PlanList{}
			for _, p := range ps.lists {
				if planSees(a, p) {
					c := *p
					c.Assessment, c.Changes = nil, nil
					out = append(out, c)
				}
			}
			ps.mu.Unlock()
			sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
			writeJSON(w, 200, map[string]interface{}{"plans": out, "max": planListsMax, "max_bytes": planUploadMax})
		case http.MethodPost:
			name, replace := r.URL.Query().Get("name"), r.URL.Query().Get("replace")
			select {
			case planImports <- struct{}{}:
				defer func() { <-planImports }()
			case <-r.Context().Done():
				return
			}
			data, err := io.ReadAll(io.LimitReader(r.Body, planUploadMax+1))
			if err == nil && int64(len(data)) > planUploadMax {
				err = fmt.Errorf("the file is larger than %d MiB: a list may be %d MiB at most. Split it by datacenter or cluster, or save only the vInfo, vDisk, vNetwork and vPartition sheets", planUploadMax>>20, planUploadMax>>20)
			}
			var p *PlanList
			if err == nil {
				p, err = m.planImport(a, reqZone(r), name, data, replace)
			}
			res := ""
			if err != nil {
				res = err.Error()
			}
			f := trace.F{"file": planlist.Clean(name, 120), "bytes": len(data), "replace": replace}
			if p != nil {
				f["rows"], f["kind"], f["sha256"], f["version"] = p.Rows, p.Kind, p.SHA256, p.Version
				m.auditResult(r, "plan.import", p.ID, res, f)
			} else {
				m.auditResult(r, "plan.import", replace, res, f)
			}
			if err != nil {
				fail(w, 400, err)
				return
			}
			writeJSON(w, 200, p)
		default:
			wrongMethod(w, "GET or POST")
		}
		return
	}
	id, action := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		id, action = rest[:i], rest[i+1:]
	}
	switch {
	case action == "" && r.Method == http.MethodGet:
		q := r.URL.Query()
		withRows := q.Get("rows") == "1"
		p, rows, err := m.planGet(a, id, withRows)
		if err != nil {
			planFail(w, err)
			return
		}
		if !withRows {
			writeJSON(w, 200, p)
			return
		}
		page, size, err := pageOf(r, planPageMax)
		if err != nil {
			fail(w, 400, err)
			return
		}
		if size == 0 {
			size = 100
		}
		sel := planFilter(rows, q.Get("q"), q.Get("verdict"), q.Get("route"), q.Get("flag"), q.Get("wave"), q.Get("planned"))
		from := (page - 1) * size
		if from > len(sel) {
			from = len(sel)
		}
		to := from + size
		if to > len(sel) {
			to = len(sel)
		}
		out := make([]planlist.Row, 0, to-from)
		for _, i := range sel[from:to] {
			out = append(out, rows[i])
		}
		writeJSON(w, 200, struct {
			*PlanList
			Total    int            `json:"total"`
			Page     int            `json:"page"`
			PageSize int            `json:"page_size"`
			List     []planlist.Row `json:"list"`
		}{p, len(sel), page, size, out})
	case action == "" && r.Method == http.MethodDelete:
		err := m.planRemove(a, id)
		res := ""
		if err != nil {
			res = err.Error()
		}
		m.auditResult(r, "plan.remove", id, res, nil)
		if err != nil {
			planFail(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case action == "csv" && r.Method == http.MethodGet:
		p, rows, err := m.planGet(a, id, true)
		if err != nil {
			planFail(w, err)
			return
		}
		var b bytes.Buffer
		if err := planlist.WriteCSV(&b, rows, reqZone(r)); err != nil {
			fail(w, 500, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="hcimig-list-%s-v%d.csv"`, p.ID, p.Version))
		w.Write(b.Bytes())
	case action == "preview" && r.Method == http.MethodGet, action == "apply" && r.Method == http.MethodPost:
		var req planReq
		if action == "preview" {
			// A question: nothing changes, so it is a GET and leaves no
			// line in the audit record.
			q := r.URL.Query()
			req = planReq{Connection: q.Get("connection"), State: q.Get("state"), Q: q.Get("q"), age: listAge(r)}
			req.Waves = q["wave"] // wave=a&wave=b; wave= alone: the rows without a wave
			var err error
			if req.Page, req.PageSize, err = pageOf(r, planPageMax); err != nil {
				fail(w, 400, err)
				return
			}
		} else if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			fail(w, 400, err)
			return
		}
		p, rows, err := m.planGet(a, id, true)
		if err != nil {
			planFail(w, err)
			return
		}
		if req.State != "" {
			ok := false
			for _, s := range planStates {
				ok = ok || s == req.State
			}
			if !ok {
				fail(w, 400, fmt.Errorf("state is one of %s", strings.Join(planStates, ", ")))
				return
			}
		}
		if action == "preview" {
			out, err := m.planOutcomeOf(p, rows, req, a)
			if err != nil {
				failKind(w, err)
				return
			}
			out.page(req)
			writeJSON(w, 200, out)
			return
		}
		out, err := m.planApply(r, p, rows, req)
		res := ""
		if err != nil {
			res = err.Error()
		}
		f := trace.F{"connection": req.Connection, "waves": req.Waves, "key": req.Key, "version": p.Version}
		if out != nil {
			f["add"], f["update"], f["waves_made"], f["batch"] = out.Counts["add"], out.Updated, out.WavesMade, out.Batch
		}
		m.auditResult(r, "plan.apply", id, res, f)
		if err != nil {
			failKind(w, err)
			return
		}
		m.Flush() // a person's order (and what it changed) is on disk before the answer
		// What was done, and the rows that were not: the first page of each.
		req.State, req.Page, req.Q = "", 1, ""
		out.page(req)
		writeJSON(w, 200, out)
	case action == "":
		wrongMethod(w, "GET or DELETE")
	case action == "csv" || action == "preview":
		wrongMethod(w, "GET")
	case action == "apply":
		wrongMethod(w, "POST")
	default:
		noSuchCall(w, r, "a list has GET or DELETE /api/plans/{id}, GET .../csv, GET .../preview and POST .../apply")
	}
}

func planFail(w http.ResponseWriter, err error) {
	if err == errNotFound {
		fail(w, 404, errors.New("no such list"))
		return
	}
	fail(w, 400, err)
}

// planFilter: the rows that pass, by index.
func planFilter(rows []planlist.Row, q, verdict, route, flag, wave, planned string) []int {
	q = strings.ToLower(strings.TrimSpace(q))
	var out []int
	for i := range rows {
		r := &rows[i]
		switch {
		case verdict != "" && r.Verdict != verdict,
			route != "" && r.Route != route,
			wave != "" && r.Wave != wave,
			planned == "yes" && !r.HasPlan(),
			planned == "no" && r.HasPlan():
			continue
		}
		if flag != "" {
			has := false
			for _, f := range r.Flags {
				has = has || f == flag
			}
			if !has {
				continue
			}
		}
		if q != "" && !strings.Contains(strings.ToLower(r.Name), q) && !strings.Contains(strings.ToLower(r.OS), q) && !strings.Contains(strings.ToLower(r.Cluster), q) {
			continue
		}
		out = append(out, i)
	}
	return out
}
