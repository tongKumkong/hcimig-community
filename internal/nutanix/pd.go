package nutanix

// Change tracking through a protection domain (Options.ProtectionDomain:
// auto, the default the manager sends; existing; off).
//
// Prism Element answers changed regions (POST v3/data/changed_regions) only
// between snapshots of a protection domain, not between the plain v2.0 VM
// snapshots read otherwise. With the setting auto, a pass of a VM that is in
// no protection domain:
//
//  1. makes sure the protection domain hcimig-<vm>-m<owner>-pd exists and
//     holds this VM and nothing else (POST v2.0/protection_domains, then
//     .../protect_vms). A domain of that name that holds another VM is never
//     used or removed.
//  2. removes the domain's snapshots beyond the ones later passes may still
//     compare with (the keep rules of changes.go, maxKept), then asks for an
//     out-of-band snapshot (.../oob_schedules, local only, retention
//     pdRetention) and waits for it to appear in .../dr_snapshots (matched
//     by its schedule id; seen to take 25-35 s) or for the cluster to say
//     that it cannot make it (pdwait.go).
//  3. clones each disk's file in that snapshot into a temporary volume group
//     (clone_config.disk_address.ndfs_filepath, the path relative to the
//     disk's container) and reads it over iSCSI as the plain route does
//     (vg.go). There is no image-download fallback on this route.
//  4. asks changed regions between this snapshot's file of each disk and
//     the kept snapshot's (Disk.ChangedSince), and, when there is no usable
//     token, the regions that hold data at all (reference "": Allocated), so
//     never-written parts of a first copy are not read.
//
// A VM that is already in a protection domain hcimig did not make is read
// as with the setting off under auto, and the note says so. With the setting
// existing, a snapshot of the VM alone is tried first (vmsnap.go; also for a
// VM that the cluster does not put into hcimig's domain); else steps 2-4 run
// in that domain instead, and nothing else of it is touched: no VM is
// protected or unprotected, no schedule changed, the domain never deleted.
// Its snapshots cover every VM of the domain; only the ids this reader asked
// for itself (Client.pdMade) or that a change token names are ever deleted,
// the others are left to their own retention. A Metro Availability or
// synchronously replicated domain, or one that is not active, is not used
// (pdUnusable).
//
// Anything that fails at Open makes the pass read a plain snapshot (one log
// line, a machine note) after removing what it made for it; the domain and
// the kept snapshots stay for a later pass. hcimig's own domain, its
// snapshots and the VM's membership go when the VM is no longer read
// (Client.RemoveKept), and a pass with the setting off removes this
// manager's domain left from an earlier run.
//
// Seen on a real Prism Element (AOS 7.3.0.6, 2026-12-09): every call below
// with the shapes used here, the snapshot file path rule, volume groups
// cloned from two such files read over iSCSI (login at the Data Services IP,
// redirected to a controller VM on port 3205, LUN 0 the disk's size), the
// changed regions between them checked against the data (every region read
// from both, nothing differing outside them), the 204 of a snapshot delete,
// the domain delete answering 500/422 although the domain was gone, a GET
// of a deleted volume group answering 422 (error code 2900). Not seen: a
// whole migration on this route, a VM already in a domain (existing), disks
// in several containers, an expired snapshot, a VM under a Prism Central
// protection policy.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// pdRetention: how long the cluster keeps a snapshot of the domain by
// itself. Long enough for the usual time between two copies of a machine
// (minutes to a day, a weekend at most); hcimig removes the snapshots it no
// longer needs long before. A copy more than a week after the last one
// finds the snapshot expired and compares the whole disk once.
//
// The odd 20 minutes and 34 seconds are hcimig's mark. A domain's snapshots
// have no name, and a backup product keeps its own of a VM in the domain that
// the VM is in, so in hcimig's too: the time between a snapshot's creation and
// its end tells whose it is, also to a process that did not ask for it.
const (
	pdDays      = 7
	pdRetention = pdDays*24*time.Hour + 20*time.Minute + 34*time.Second
)

// HeldText is in the error of RemoveKept when a domain stays for now because of
// somebody else's snapshots (or those of a hcimig that did not mark its own yet).
const HeldText = "holds snapshots that hcimig does not know as its own"

// tokenPrefixPD starts the change tokens of the protection-domain route.
const tokenPrefixPD = "nutanix-crt3"

// PDTrackingHow names the mechanism of the protection-domain route.
const PDTrackingHow = "protection-domain snapshots (changed regions)"

// pdKind is the object kind of a snapshot of the domain.
const pdKind = "pd snapshot"

// PDMode is the setting for reading through a protection domain.
type PDMode string

const (
	// PDOff: no protection-domain call; plain snapshots, whole-disk compare.
	PDOff PDMode = "off"
	// PDAuto: hcimig's own domain for a VM in none; a VM already in one is
	// read as with PDOff.
	PDAuto PDMode = "auto"
	// PDExisting: as PDAuto, and a VM already in a domain is read through
	// hcimig's own local snapshots in that domain.
	PDExisting PDMode = "existing"
)

// On: the mode reads through a protection domain when it can. Anything
// but auto and existing ("" included) is off.
func (m PDMode) On() bool { return m == PDAuto || m == PDExisting }

// ExistingPDWords says what reading through a VM's existing domain does.
func ExistingPDWords(name string, vms int) string {
	all := fmt.Sprintf("all %d VMs of it", vms)
	if vms == 1 {
		all = "its only VM"
	}
	return fmt.Sprintf("the VM's existing protection domain %s: hcimig adds snapshots there (they cover %s, stay local, are deleted by hcimig or expire after %d days)", name, all, pdDays)
}

// OwnPDWords says what reading through hcimig's own domain does.
func OwnPDWords(name string) string {
	return fmt.Sprintf("its own protection domain %s, which hcimig made for this VM alone and removes when the migration ends", name)
}

// pdWords: the domain this session reads through, in words.
func (s *Session) pdWords() string {
	if s.vmAlone {
		return fmt.Sprintf("this VM alone (hcimig keeps at most two and removes them when the migration ends; each expires after %d days)", pdDays)
	}
	if s.pdForeign {
		return ExistingPDWords(s.pd, s.pdVMs)
	}
	return OwnPDWords(s.pd)
}

// pdName is the name of the domain hcimig makes for vm and owner.
func pdName(vm, owner string) string {
	own := ""
	if owner != "" {
		own = "m" + owner + "-"
	}
	return NamePrefix(vm) + own + "pd"
}

// isPDName: name is a domain name hcimig gives for vm (any owner).
func isPDName(name, vm string) bool {
	p := NamePrefix(vm)
	if !strings.HasPrefix(name, p) || !strings.HasSuffix(name, "pd") {
		return false
	}
	rest := strings.TrimPrefix(name, p)
	return rest == "pd" || (nameOwner(name, p) != "" && len(rest) == len("m01234567-pd"))
}

// pdDirName: "<cluster id>-<incarnation id>" from GET v2.0/cluster: the part
// of "id" after its last "::", and the incarnation id as an integer (never
// with an exponent). "" when either is missing.
func pdDirName(id string, inc json.Number) string {
	if i := strings.LastIndex(id, "::"); i >= 0 {
		id = id[i+2:]
	}
	id = strings.TrimSpace(id)
	n := strings.TrimSpace(string(inc))
	if id == "" || n == "" || !allDigits(id) {
		return ""
	}
	if !allDigits(n) {
		f, _, err := big.ParseFloat(n, 10, 256, big.ToNearestEven)
		if err != nil {
			return ""
		}
		bi, acc := f.Int(nil)
		if acc != big.Exact || bi.Sign() <= 0 {
			return ""
		}
		n = bi.String()
	}
	return id + "-" + n
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// pdSnapFile: the file of a disk in a snapshot of a domain. live is the
// disk's live path as the snapshot lists it (vm_files:
// "/<container>/.acropolis/vmdisk/<vmdisk uuid>"), id the snapshot_id, dir
// pdDirName. abs is what changed regions take; rel (from inside the
// container) what a volume group is cloned from.
func pdSnapFile(live, id, dir string) (abs, rel string, err error) {
	if dir == "" {
		return "", "", errors.New("the cluster did not report its id and incarnation id (GET v2.0/cluster id, cluster_incarnation_id), which name the snapshot's directory")
	}
	if !allDigits(id) || len(id) < 2 {
		return "", "", fmt.Errorf("snapshot id %q is not a number of at least two digits (the only shape seen)", id)
	}
	parts := strings.SplitN(strings.TrimPrefix(live, "/"), "/", 2)
	if !strings.HasPrefix(live, "/") || len(parts) != 2 || parts[0] == "" || !strings.HasPrefix(parts[1], ".acropolis/vmdisk/") ||
		strings.Count(parts[1], "/") != 2 || strings.HasSuffix(parts[1], "/") {
		return "", "", fmt.Errorf("the disk file %q is not of the form /<container>/.acropolis/vmdisk/<uuid>", live)
	}
	rel = ".snapshot/" + id[len(id)-2:] + "/" + dir + "-" + id + "/" + parts[1]
	return "/" + parts[0] + "/" + rel, rel, nil
}

// pdRelative: the path of abs inside its container.
func pdRelative(abs string) string {
	parts := strings.SplitN(strings.TrimPrefix(abs, "/"), "/", 2)
	if len(parts) != 2 {
		return ""
	}
	return parts[1]
}

// idStr accepts a JSON string or number and keeps its digits as written.
type idStr string

func (s *idStr) UnmarshalJSON(b []byte) error {
	t := strings.TrimSpace(string(b))
	if t == "null" {
		*s = ""
		return nil
	}
	if strings.HasPrefix(t, `"`) {
		var x string
		if err := json.Unmarshal(b, &x); err != nil {
			return err
		}
		*s = idStr(x)
		return nil
	}
	*s = idStr(t)
	return nil
}

type pdVM struct {
	ID   string `json:"vm_id"`
	Name string `json:"vm_name"`
}

// pdDTO is the part of a v2.0 protection domain used here.
type pdDTO struct {
	Name   string `json:"name"`
	Active bool   `json:"active"`
	VMs    []pdVM `json:"vms"`
	// Marked: Prism took the delete and is removing the domain; it stays
	// listed for a while.
	Marked bool `json:"marked_for_removal"`
	// Metro Availability and synchronous replication: null or empty when
	// the domain has neither.
	Metro json.RawMessage `json:"metro_avail"`
	Sync  json.RawMessage `json:"sync_replications"`
	// Cron: its schedules, read by remote() alone.
	Cron json.RawMessage `json:"cron_schedules"`
}

// remote: the other sites that have a copy of its VMs: by Metro Availability, by
// synchronous replication, or because a schedule keeps snapshots there.
func (p *pdDTO) remote() []string {
	type site struct {
		Name string `json:"remote_site"`
	}
	var metro site
	var sync []site
	var cron []struct {
		Keep struct {
			// By the site's name: how many it keeps, or how long.
			Max    map[string]json.RawMessage `json:"remote_max_snapshots"`
			Period map[string]json.RawMessage `json:"remote_retention_period"`
		} `json:"retention_policy"`
	}
	// What has another form than that says nothing.
	json.Unmarshal(p.Metro, &metro)
	json.Unmarshal(p.Sync, &sync)
	json.Unmarshal(p.Cron, &cron)
	names := map[string]bool{metro.Name: true}
	for _, s := range sync {
		names[s.Name] = true
	}
	for _, s := range cron {
		for _, keep := range []map[string]json.RawMessage{s.Keep.Max, s.Keep.Period} {
			for n, v := range keep {
				names[n] = names[n] || rawSet(v)
			}
		}
	}
	var out []string
	for n, is := range names {
		if n != "" && is {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// How long a deleted protection domain may stay listed, and how often it
// is asked for (variables for tests).
var (
	pdGoneWait  = 30 * time.Second
	pdGoneEvery = time.Second
)

// rawSet: a JSON value that is not null, empty, false or zero.
func rawSet(b json.RawMessage) bool {
	switch strings.TrimSpace(string(b)) {
	case "", "null", "[]", "{}", `""`, "false", "0":
		return false
	}
	return true
}

// pdUnusable: why hcimig does not add its snapshots to the domain p it did
// not make; "" when it can.
func pdUnusable(p *pdDTO) string {
	switch {
	case rawSet(p.Metro):
		return "it is a Metro Availability domain"
	case rawSet(p.Sync):
		return "it replicates synchronously"
	case !p.Active:
		return "it is not active on this cluster"
	}
	return ""
}

// foreignPD: the domain hcimig did not make that holds vm, or nil.
func foreignPD(pds []pdDTO, vm string) *pdDTO {
	for i := range pds {
		if pds[i].holds(vm) && !isPDName(pds[i].Name, vm) {
			return &pds[i]
		}
	}
	return nil
}

// vmIs: id (a domain's vm_id) names vm. vm_id's format is not documented;
// the uuid itself or an id ending with it is accepted.
func vmIs(id, vm string) bool {
	return id != "" && vm != "" && (strings.EqualFold(id, vm) || strings.HasSuffix(strings.ToLower(id), strings.ToLower(vm)))
}

func (p *pdDTO) holds(vm string) bool {
	for _, v := range p.VMs {
		if vmIs(v.ID, vm) {
			return true
		}
	}
	return false
}

// others names the VMs of the domain that are not vm.
func (p *pdDTO) others(vm string) []string {
	var l []string
	for _, v := range p.VMs {
		if !vmIs(v.ID, vm) {
			n := v.Name
			if n == "" {
				n = v.ID
			}
			l = append(l, n)
		}
	}
	return l
}

// drSnapDTO is one entry of v2.0 protection_domains/{name}/dr_snapshots.
type drSnapDTO struct {
	ID      idStr   `json:"snapshot_id"`
	UUID    string  `json:"snapshot_uuid"`
	State   string  `json:"state"`
	Sched   []idStr `json:"oob_schedule_ids"`
	Created num     `json:"snapshot_create_time_usecs"`
	Expiry  num     `json:"snapshot_expiry_time_usecs"`
	PD      string  `json:"protection_domain_name"`
	VMs     []struct {
		ID    string   `json:"vm_id"`
		Name  string   `json:"vm_name"`
		Files []string `json:"vm_files"`
	} `json:"vms"`
}

// marked: hcimig asked for it (pdRetention).
func (d *drSnapDTO) marked() bool {
	off := time.Duration(d.Expiry-d.Created)*time.Microsecond - pdRetention
	return d.Created > 0 && off > -10*time.Minute && off < 10*time.Minute
}

func (d *drSnapDTO) hasSched(id string) bool {
	for _, s := range d.Sched {
		if string(s) == id {
			return true
		}
	}
	return false
}

// files: the live paths the snapshot lists for vm, by vmdisk uuid.
func (d *drSnapDTO) files(vm string) map[string]string {
	out := map[string]string{}
	for _, v := range d.VMs {
		if !vmIs(v.ID, vm) {
			continue
		}
		for _, f := range v.Files {
			if i := strings.LastIndex(f, "/.acropolis/vmdisk/"); i >= 0 {
				out[f[i+len("/.acropolis/vmdisk/"):]] = f
			}
		}
	}
	return out
}

// stamp: the snapshot's creation time as it goes into object names.
func (d *drSnapDTO) stamp() string {
	if d.Created <= 0 {
		return "00000000T000000Z"
	}
	return time.UnixMicro(int64(d.Created)).UTC().Format("20060102T150405Z")
}

func (c *Client) listPDs(ctx context.Context) ([]pdDTO, error) {
	var l struct {
		Entities []pdDTO `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/protection_domains", nil, nil, &l); err != nil {
		return nil, fmt.Errorf("listing protection domains: %w", err)
	}
	return l.Entities, nil
}

// pdGone: the error says the protection domain does not exist (404, or
// error code 1103 with another status, as seen right after a delete).
func pdGone(err error) bool {
	if err == nil {
		return false
	}
	if IsStatus(err, 404) {
		return true
	}
	return IsStatus(err, 400, 422, 500) && strings.Contains(err.Error(), "1103")
}

func (c *Client) getPD(ctx context.Context, name string) (*pdDTO, error) {
	var p pdDTO
	if _, err := c.call(ctx, "GET", v2Base, "/protection_domains/"+url0(name), nil, nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (c *Client) listDRSnaps(ctx context.Context, pd string) ([]drSnapDTO, error) {
	var l struct {
		Entities []drSnapDTO `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/protection_domains/"+url0(pd)+"/dr_snapshots", nil, nil, &l); err != nil {
		return nil, err
	}
	return l.Entities, nil
}

// deleteDRSnap deletes one snapshot of a domain (204, no body). Gone
// already, or its domain gone, counts as done.
func (c *Client) deleteDRSnap(ctx context.Context, pd, id string) error {
	if _, err := c.call(ctx, "DELETE", v2Base, "/protection_domains/"+url0(pd)+"/dr_snapshots/"+url0(id), nil, nil, nil); err != nil {
		if pdGone(err) {
			return nil
		}
		return err
	}
	return nil
}

// dropPD removes a domain of hcimig: the VM from it (a policy can protect it
// from then on), hcimig's snapshots, the domain itself, and checks it is gone.
// p must be a domain isPDName names for vm that holds no VM but vm. With
// somebody else's snapshots in it the domain stays, and so do they.
func (c *Client) dropPD(ctx context.Context, p pdDTO, vm string, logf func(string, ...interface{})) error {
	if !isPDName(p.Name, vm) || len(p.others(vm)) > 0 {
		return fmt.Errorf("protection domain %q is not one hcimig made for this VM alone; left alone", p.Name)
	}
	for _, v := range p.VMs {
		// The body is a list of VM names (seen on AOS 7.3).
		if _, err := c.call(ctx, "POST", v2Base, "/protection_domains/"+url0(p.Name)+"/unprotect_vms", nil, []string{v.Name}, nil); err != nil && !pdGone(err) {
			return fmt.Errorf("taking VM %q out of protection domain %q: %w", v.Name, p.Name, err)
		}
	}
	snaps, err := c.listDRSnaps(ctx, p.Name)
	if err != nil && !pdGone(err) {
		return fmt.Errorf("listing the snapshots of protection domain %q: %w", p.Name, err)
	}
	others, until := 0, int64(0)
	for i := range snaps {
		sn := &snaps[i]
		if !sn.marked() && !c.isPDMade(vm, nameOwner(p.Name, NamePrefix(vm)), string(sn.ID)) {
			others++
			if int64(sn.Expiry) > until {
				until = int64(sn.Expiry)
			}
			continue
		}
		if err := c.deleteDRSnap(ctx, p.Name, string(sn.ID)); err != nil {
			return fmt.Errorf("deleting snapshot %s of protection domain %q: %w", sn.ID, p.Name, err)
		}
	}
	if others > 0 {
		end := ""
		if until > 0 {
			end = ", the last one until " + time.UnixMicro(until).UTC().Format("2006-01-02 15:04 UTC")
		}
		return fmt.Errorf("protection domain %q %s (%d%s; a backup product keeps its own in the domain a VM is in): the VM is out of it, and it is removed when they are gone", p.Name, HeldText, others, end)
	}
	// Seen: the DELETE answered 500 "Entity does not exist" (error 1202)
	// although the domain went, then 422 (1103) on a retry. It is sent once
	// and what is left is asked afterwards.
	_, derr := c.callOnce(ctx, "DELETE", v2Base, "/protection_domains/"+url0(p.Name), nil, nil, nil)
	// Seen at a site (AOS 7.3.0.6, 2026-12-09): the DELETE answered 204 and
	// the domain was still listed 160 ms later. Prism removes it in the
	// background: it is asked again for a while, and a domain Prism marks
	// as being removed counts as gone.
	for end := time.Now().Add(pdGoneWait); ; {
		asked := time.Now()
		q, err := c.getPD(ctx, p.Name)
		took := time.Since(asked)
		if err != nil {
			if !pdGone(err) {
				return fmt.Errorf("checking that protection domain %q is gone: %w", p.Name, err)
			}
			break
		}
		if derr == nil && q.Marked {
			logf("nutanix: protection domain %q is deleted; Prism still lists it while it removes it", p.Name)
			return nil
		}
		if time.Now().After(end) {
			if derr != nil {
				return fmt.Errorf("deleting protection domain %q: %w", p.Name, derr)
			}
			return fmt.Errorf("protection domain %q is still listed %s after it was deleted", p.Name, pdGoneWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(askonce.Pause(pdGoneEvery, took)):
		}
	}
	if derr != nil {
		logf("nutanix: deleting protection domain %q answered %v; it is gone", p.Name, derr)
	}
	logf("nutanix: removed protection domain %q and hcimig's %d snapshot(s) in it", p.Name, len(snaps))
	return nil
}

// pdLeftovers removes the domains of hcimig for vm that belong to mine
// (an earlier run's, or one of a manager taken over) except keep (the name
// in use, "" for none). Another manager's domain holding vm stops it
// (OtherManagerError). A domain with this VM's prefix holding another VM is
// left alone. It returns what could not be removed.
func (c *Client) pdLeftovers(ctx context.Context, pds []pdDTO, vm, keep string, mine map[string]bool, logf func(string, ...interface{})) ([]string, *OtherManagerError) {
	prefix := NamePrefix(vm)
	var drop []pdDTO
	for _, p := range pds {
		if p.Name == keep || !isPDName(p.Name, vm) {
			continue
		}
		if o := p.others(vm); len(o) > 0 {
			logf("nutanix: protection domain %q has this VM's name prefix but holds %s; left alone", p.Name, strings.Join(o, ", "))
			continue
		}
		if id := nameOwner(p.Name, prefix); !mine[id] {
			if p.holds(vm) {
				return nil, &OtherManagerError{Object: fmt.Sprintf("protection domain %q", p.Name), Owner: id}
			}
			continue
		}
		drop = append(drop, p)
	}
	var probs []string
	for _, p := range drop {
		logf("nutanix: removing leftover protection domain %q from an earlier run", p.Name)
		if err := c.dropPD(ctx, p, vm, logf); err != nil {
			probs = append(probs, err.Error())
		}
	}
	return probs, nil
}

// removePDs is the domain part of RemoveKept.
func (c *Client) removePDs(ctx context.Context, vm string, mine map[string]bool) ([]string, *OtherManagerError) {
	pds, err := c.listPDs(ctx)
	if err != nil {
		return []string{err.Error()}, nil
	}
	return c.pdLeftovers(ctx, pds, vm, "", mine, c.logf)
}

// pdErr: why the protection-domain route is not used for this pass.
type pdErr struct{ msg string }

func (e *pdErr) Error() string { return e.msg }

// openPD reads the pass through a snapshot of the domain: on success the
// disks (in v.disks order), the files of each disk in the snapshot by
// bus.index, and the snapshots kept to compare with. On failure what it
// made for this pass is removed (the domain and the kept snapshots stay).
func (s *Session) openPD(ctx context.Context, o Options, v *vmInfo, infos []inventory.Disk, keepN int, logf func(string, ...interface{})) (disks []*Disk, kept []*object, err error) {
	c := s.c
	if o.NoISCSI {
		return nil, nil, &pdErr{"it reads over iSCSI only, and iSCSI is turned off for this reader"}
	}
	if len(c.about.iscsiAddresses()) == 0 {
		return nil, nil, &pdErr{"it reads over iSCSI only, and the cluster has no iSCSI Data Services IP set (Prism: Settings > Cluster Details)"}
	}
	if v.pdErr != nil {
		return nil, nil, &pdErr{"the protection domains could not be listed: " + v.pdErr.Error()}
	}
	if f := v.inPD; f != nil {
		if o.ProtectionDomain != PDExisting {
			return nil, nil, &pdErr{fmt.Sprintf("the VM is already in protection domain %q, and with the setting \"auto\" hcimig adds no snapshots to a domain it did not make; choose \"existing\" to track changes with hcimig's own local snapshots in that domain", f.Name)}
		}
		s.pd, s.pdForeign, s.pdVMs = f.Name, true, len(f.VMs)
		why := pdUnusable(f)
		if why != "" || len(f.VMs) > 1 {
			// A snapshot of the domain covers all its VMs, at every copy of
			// each of them.
			disks, kept, err := s.openVMSnap(ctx, o, v, infos, keepN, logf)
			if err == nil || ctx.Err() != nil {
				return disks, kept, err
			}
			logf("nutanix: no snapshot of VM %q alone: %v", s.vmName, err)
		}
		if why != "" {
			return nil, nil, &pdErr{fmt.Sprintf("the VM is in protection domain %q, which hcimig does not use: %s", f.Name, why)}
		}
		logf("nutanix: VM %q is in protection domain %q (%d VM(s)); hcimig adds its own local snapshots there and changes nothing else of it", s.vmName, f.Name, len(f.VMs))
		return s.openPDSnap(ctx, o, v, infos, keepN, logf)
	}
	name := pdName(s.vm, s.owner)
	var mine *pdDTO
	for i := range v.pds {
		if v.pds[i].Name == name {
			mine = &v.pds[i]
		}
	}
	if mine != nil {
		if o := mine.others(s.vm); len(o) > 0 {
			return nil, nil, &pdErr{fmt.Sprintf("protection domain %q also holds %s; it is not used and left alone", name, strings.Join(o, ", "))}
		}
	}
	if mine == nil {
		if _, err := c.call(ctx, "POST", v2Base, "/protection_domains", nil, map[string]string{"value": name}, nil); err != nil {
			// Made by a lost answer of the same call: it is there now.
			p, gerr := c.getPD(ctx, name)
			if gerr != nil {
				return nil, nil, &pdErr{fmt.Sprintf("making protection domain %q: %v", name, err)}
			}
			mine = p
		} else {
			mine = &pdDTO{Name: name}
			logf("nutanix: made protection domain %q for VM %q", name, s.vmName)
		}
	}
	if !mine.holds(s.vm) {
		var got pdDTO
		if _, err := c.call(ctx, "POST", v2Base, "/protection_domains/"+url0(name)+"/protect_vms", nil, map[string][]string{"uuids": {s.vm}}, &got); err != nil {
			perr := &pdErr{fmt.Sprintf("adding the VM to protection domain %q: %v", name, err)}
			if ctx.Err() != nil {
				return nil, nil, perr
			}
			// A policy of Prism Central protects it already, as a rule.
			s.pd = name
			disks, kept, err := s.openVMSnap(ctx, o, v, infos, keepN, logf)
			if err != nil {
				return nil, nil, &pdErr{perr.msg + "; " + err.Error()}
			}
			return disks, kept, nil
		}
		if !got.holds(s.vm) {
			return nil, nil, &pdErr{fmt.Sprintf("protection domain %q does not list the VM after it was added", name)}
		}
		if o := got.others(s.vm); len(o) > 0 {
			return nil, nil, &pdErr{fmt.Sprintf("protection domain %q also holds %s; it is not used", name, strings.Join(o, ", "))}
		}
		logf("nutanix: VM %q is in protection domain %q (it is taken out again when the VM is no longer copied)", s.vmName, name)
	}
	s.pd = name
	return s.openPDSnap(ctx, o, v, infos, keepN, logf)
}

// openPDSnap is openPD in the domain s.pd: the kept snapshots, this pass's
// snapshot, its volume groups.
func (s *Session) openPDSnap(ctx context.Context, o Options, v *vmInfo, infos []inventory.Disk, keepN int, logf func(string, ...interface{})) (disks []*Disk, kept []*object, err error) {
	c := s.c
	name := s.pd
	// Its alerts before this pass's snapshot, side by side with its snapshots.
	watched := make(chan *pdWatch, 1)
	go func() { watched <- s.watchPD(ctx, name) }()
	// The domain's snapshots: those a later pass may compare with stay,
	// the rest go. Only hcimig's own count, in its own domain too; in one it
	// did not make a marked one may be another VM's reader's.
	snaps, err := c.listDRSnaps(ctx, name)
	if err != nil {
		return nil, nil, &pdErr{fmt.Sprintf("listing the snapshots of protection domain %q: %v", name, err)}
	}
	var cand []*object
	for i := range snaps {
		sn := &snaps[i]
		if !c.isPDMade(s.vm, s.owner, string(sn.ID)) && (s.pdForeign || !sn.marked()) {
			continue
		}
		ob := s.pdObject(sn)
		if !strings.EqualFold(sn.State, "AVAILABLE") || len(ob.files) == 0 {
			cand = append(cand, &object{kind: pdKind, name: ob.name, uuid: ob.uuid, pd: name, found: true, sent: true})
			continue
		}
		cand = append(cand, ob)
	}
	sort.SliceStable(cand, func(i, j int) bool { return cand[i].name > cand[j].name })
	var usable []*object
	for _, ob := range cand {
		if ob.files != nil {
			usable = append(usable, ob)
		}
	}
	in := map[*object]bool{}
	if keepN > 0 {
		kept = pickKept(usable, keepN, c.confirmed(s.vm, s.owner))
		for _, k := range kept {
			in[k] = true
		}
	}
	for _, ob := range cand {
		if in[ob] {
			continue
		}
		logf("nutanix: removing snapshot %s of protection domain %q (no later copy compares with it)", ob.uuid, name)
		if err := c.deleteDRSnap(ctx, name, ob.uuid); err != nil {
			logf("nutanix: removing snapshot %s of protection domain %q: %v (it expires by itself)", ob.uuid, name, err)
		}
	}

	// This pass's snapshot.
	defer func() {
		if err != nil {
			s.dropPDSnap(logf)
		}
	}()
	var sched struct {
		ID idStr `json:"schedule_id"`
	}
	body := map[string]interface{}{"app_consistent": false, "snapshot_retention_time_secs": int64(pdRetention / time.Second)}
	s.objMu.Lock()
	s.snap = object{kind: pdKind, name: s.snap.name, pd: name, sent: true}
	s.objMu.Unlock()
	watch := <-watched
	// Not repeated on a lost answer: a second request would be a second
	// snapshot.
	if _, err := c.callOnce(ctx, "POST", v2Base, "/protection_domains/"+url0(name)+"/oob_schedules", nil, mustJSON(body), &sched); err != nil {
		return nil, nil, &pdErr{fmt.Sprintf("asking protection domain %q for a snapshot: %v", name, err)}
	}
	if sched.ID == "" {
		return nil, nil, &pdErr{fmt.Sprintf("protection domain %q answered the snapshot request without a schedule_id", name)}
	}
	s.objMu.Lock()
	s.snap.sched = string(sched.ID)
	s.objMu.Unlock()
	sn, err := s.waitPDSnap(ctx, name, string(sched.ID), watch)
	s.objMu.Lock()
	id := s.snap.uuid
	s.objMu.Unlock()
	// Ours, wherever it is: a later pass may delete it.
	c.pdMadeAdd(s.vm, s.owner, id)
	if err != nil {
		if v.cfg.CBRNot != "" {
			err = fmt.Errorf("%w; of the VM it says: %s", err, v.cfg.CBRNot)
		}
		return nil, nil, &pdErr{err.Error()}
	}
	files := sn.files(s.vm)
	snapDisks := map[string]vmDiskInfo{}
	abs := map[string]string{}
	for _, d := range v.disks {
		live := files[d.VMDiskUUID]
		if live == "" || d.VMDiskUUID == "" {
			return nil, nil, &pdErr{fmt.Sprintf("snapshot %s of protection domain %q lists no file for disk %s (vmdisk %s)", sn.ID, name, d.Label, d.VMDiskUUID)}
		}
		a, _, perr := pdSnapFile(live, string(sn.ID), c.pdDir)
		if perr != nil {
			return nil, nil, &pdErr{fmt.Sprintf("disk %s: %v", d.Label, perr)}
		}
		if d.Container == "" {
			return nil, nil, &pdErr{fmt.Sprintf("the VM does not name the storage container of disk %s, which the volume group is made in", d.Label)}
		}
		abs[d.VMDiskUUID] = a
		snapDisks[diskKey(d.Bus, d.Index)] = vmDiskInfo{DiskAddress: &diskAddress{DeviceBus: d.Bus, NDFSFilepath: a}, StorageContainerUUID: d.Container}
	}
	s.objMu.Lock()
	s.snap.uuid, s.snap.found, s.snap.files = string(sn.ID), true, abs
	s.pdRoute = true
	s.objMu.Unlock()
	if s.pdForeign {
		logf("nutanix: snapshot %s of protection domain %q taken for %q (it also covers the other %d VM(s) of the domain)", sn.ID, name, s.vmName, s.pdVMs-1)
	} else {
		logf("nutanix: snapshot %s of protection domain %q taken for %q", sn.ID, name, s.vmName)
	}

	disks, err = s.openVGs(ctx, o, v, &snapshotDTO{}, snapDisks, infos)
	if err != nil {
		s.objMu.Lock()
		s.pdRoute = false
		s.objMu.Unlock()
		return nil, nil, &pdErr{"reading the snapshot over iSCSI: " + err.Error()}
	}
	for i, d := range v.disks {
		disks[i].snapUUID, disks[i].snapPath = string(sn.ID), abs[d.VMDiskUUID]
		disks[i].key, disks[i].liveVMDisk = diskKey(d.Bus, d.Index), d.VMDiskUUID
	}
	return disks, kept, nil
}

// pdObject: a snapshot of the domain as a kept object: named like the
// other objects of this owner (with its creation time), the files of
// this VM's disks in it.
func (s *Session) pdObject(sn *drSnapDTO) *object {
	own := ""
	if s.owner != "" {
		own = "m" + s.owner + "-"
	}
	ob := &object{kind: pdKind, name: NamePrefix(s.vm) + own + sn.stamp() + "-" + string(sn.ID), uuid: string(sn.ID), pd: s.pd, found: true, sent: true}
	for vd, live := range sn.files(s.vm) {
		if a, _, err := pdSnapFile(live, string(sn.ID), s.c.pdDir); err == nil {
			if ob.files == nil {
				ob.files = map[string]string{}
			}
			ob.files[vd] = a
		}
	}
	return ob
}

// pdMadeAdd records that this process asked for snapshot id of vm.
func (c *Client) pdMadeAdd(vm, owner, id string) {
	if id == "" {
		return
	}
	c.kmu.Lock()
	defer c.kmu.Unlock()
	if c.pdMade == nil {
		c.pdMade = map[string][]string{}
	}
	k := confirmKey(vm, owner)
	for _, x := range c.pdMade[k] {
		if x == id {
			return
		}
	}
	c.pdMade[k] = append(c.pdMade[k], id)
}

// isPDMade: snapshot id of vm was asked for by this process (or named by
// one of its change tokens).
func (c *Client) isPDMade(vm, owner, id string) bool {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	for _, x := range c.pdMade[confirmKey(vm, owner)] {
		if x == id {
			return true
		}
	}
	return false
}

// keptPD: the kept snapshot id names. One that a change token names and this
// process does not know as hcimig's (its reader was restarted in a domain hcimig
// did not make, or an older build took it, without the mark) is looked up in the
// domain and kept from now on: the token says hcimig made it.
func (s *Session) keptPD(id string) *object {
	s.adoptMu.Lock()
	defer s.adoptMu.Unlock()
	k := s.keptByUUID(id)
	if k == nil && !allDigits(id) {
		return s.adoptVMSnap(id)
	}
	if k != nil {
		return k
	}
	l, err := s.c.listDRSnaps(s.sessionCtx(), s.pd)
	if err != nil {
		s.logf("nutanix: looking for snapshot %s in protection domain %q: %v", id, s.pd, err)
		return nil
	}
	for i := range l {
		if string(l[i].ID) != id || !strings.EqualFold(l[i].State, "AVAILABLE") {
			continue
		}
		ob := s.pdObject(&l[i])
		if len(ob.files) == 0 {
			return nil
		}
		s.c.pdMadeAdd(s.vm, s.owner, id)
		s.objMu.Lock()
		s.kept = append(s.kept, ob)
		s.objMu.Unlock()
		return ob
	}
	return nil
}

func (s *Session) sessionCtx() context.Context {
	if s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

// dropPDSnap removes this pass's snapshot of the domain when it was asked
// for (used when the route is given up during Open).
func (s *Session) dropPDSnap(logf func(string, ...interface{})) {
	s.objMu.Lock()
	o := &s.snap
	todo := o.kind == pdKind && o.sent && !o.gone
	s.objMu.Unlock()
	if !todo {
		return
	}
	if err := s.c.removeObject(o, s.timeout, logf); err != nil {
		logf("nutanix: %v (it expires by itself after %d days)", err, pdDays)
	}
}

// of: what a snapshot of this route covers, in words.
func (o *object) of() string {
	if o.pd == "" {
		return "of this VM alone"
	}
	return fmt.Sprintf("of protection domain %q", o.pd)
}

// removePDSnap deletes a snapshot of a domain (removeObject): by its id,
// else found by its schedule id; or one of the VM alone (vmsnap.go).
func (c *Client) removePDSnap(ctx context.Context, o *object) error {
	if o.pd == "" {
		return c.deleteVMSnap(ctx, o.uuid)
	}
	ids := []string{o.uuid}
	if o.uuid == "" && o.sched != "" {
		l, err := c.listDRSnaps(ctx, o.pd)
		if err != nil {
			if pdGone(err) {
				return nil
			}
			return err
		}
		ids = nil
		for i := range l {
			if l[i].hasSched(o.sched) {
				ids = append(ids, string(l[i].ID))
			}
		}
	}
	for _, id := range uniq(ids) {
		if err := c.deleteDRSnap(ctx, o.pd, id); err != nil {
			return err
		}
	}
	return nil
}

func mustJSON(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// regionsSincePD asks what changed between the kept snapshot k and this
// pass's snapshot for this disk.
func (d *Disk) regionsSincePD(k *object) ([]transfer.Extent, crtSaid, error) {
	ref := k.files[d.liveVMDisk]
	if ref == "" {
		return nil, crtSaid{}, fmt.Errorf("snapshot %s of the last pass lists no file for this disk (vmdisk %s)", k.uuid, d.liveVMDisk)
	}
	if d.snapPath == "" {
		return nil, crtSaid{}, errors.New("this pass's snapshot gives no file for this disk")
	}
	if ref == d.snapPath {
		return nil, crtSaid{}, fmt.Errorf("the snapshot of the last pass and this one give the same file %q", ref)
	}
	return d.c.changedRegions(d.sessionCtx(), d.snapPath, ref, d.size)
}

var _ transfer.AllocHinter = (*Disk)(nil)

// Allocated (transfer.AllocHinter): on the protection-domain route, the
// regions of this pass's snapshot that hold data (changed regions against
// no reference); the rest of the disk was never written and is not read.
// Not asked when the pass already knows what changed since the last one
// (ChangedSince), nor with Options.IgnoreAllocated. An error means "not
// known": the whole disk is read.
func (d *Disk) Allocated() ([]transfer.Extent, bool) {
	if d.delta.Load() {
		return nil, false
	}
	return d.AllocatedForFull()
}

var _ transfer.FullAllocHinter = (*Disk)(nil)

// AllocatedForFull (transfer.FullAllocHinter): the same list for a pass
// that knows what changed and reads the whole disk all the same, the
// compare before a cutover. Seen at a site (2026-12-09): that compare read
// all 200 GiB of a disk of which 46 held data, 31 minutes instead of 11.
func (d *Disk) AllocatedForFull() ([]transfer.Extent, bool) {
	d.allocOnce.Do(func() {
		s := d.s
		if s == nil || !s.pdRoute || s.ignoreAlloc || d.snapPath == "" || d.closed() {
			return
		}
		t0 := time.Now()
		ext, how, err := d.c.changedRegions(d.sessionCtx(), d.snapPath, "", d.size)
		if err != nil {
			if !d.closed() {
				d.c.logf("nutanix: disk %s: the regions that hold data are not known (%v); the whole disk is read", d.info.Name, err)
			}
			return
		}
		var sum int64
		for _, e := range ext {
			sum += e.Length
		}
		d.c.logf("nutanix: disk %s: %d of %d bytes in %d region(s) hold data in the snapshot, says Prism (%s, %s in all); the rest is not read",
			d.info.Name, sum, d.size, len(ext), how, time.Since(t0).Round(time.Millisecond))
		d.alloc, d.allocOK = ext, true
	})
	return d.alloc, d.allocOK
}
