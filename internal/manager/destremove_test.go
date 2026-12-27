package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// A destination can be removed once nothing sends machines to it: the
// refusal names the machines, the rules and the waves; a finished machine
// does not hold it. An SCP connection is not removed under its
// destinations or under what still goes into its pools.
func TestRemoveADestination(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	m.Dests["scp-pool-a"] = &Destination{Name: "scp-pool-a", Driver: "scp", Params: map[string]string{"connection": "scp-one", "pool": "az-1"}}
	m.Conns["scp-one"] = &Connection{Name: "scp-one", Kind: "scp", URL: "https://scp.example.invalid", User: "ak", password: "sk"}
	mapNode(m, "d1", "erp-d1", &Origin{Site: "local"})
	mapNode(m, "d2", "erp-d2", &Origin{Site: "local"})
	m.Mappings = &Mappings{Version: 1, Rules: []*MappingRule{{Name: "erp", Match: MappingMatch{Name: "erp-*"}, Target: Target{Destination: "hci-a"}}}}
	if m.Waves == nil {
		m.Waves = map[string]*Wave{}
	}
	m.Waves["w-erp"] = &Wave{Name: "w-erp", Target: &Target{Destination: "hci-a"}}
	m.mu.Unlock()
	j1, err := m.CreateJob(&Job{SourceNode: "d1", Destination: "hci-a"})
	if err != nil {
		t.Fatal(err)
	}
	del := func(path string) (int, string) {
		code, b := apiDo(t, m, "DELETE", srv.URL+path, "")
		return code, string(b)
	}
	code, b := del("/api/destinations/hci-a")
	if code != 409 || !strings.Contains(b, "1 machine(s) not cut over go there ("+j1.Name+")") || !strings.Contains(b, "rule erp") || !strings.Contains(b, "wave w-erp") {
		t.Fatalf("in use: %d %s", code, b)
	}
	// The machine is finished, the rule and the wave point elsewhere.
	m.mu.Lock()
	j1.State = "done"
	m.Mappings.Rules[0].Target.Destination = "hci-b"
	m.Waves["w-erp"].Target.Destination = "hci-b"
	m.mu.Unlock()
	if code, b := del("/api/destinations/hci-a"); code != 200 {
		t.Fatalf("free to go: %d %s", code, b)
	}
	m.mu.Lock()
	gone, kept := m.Dests["hci-a"] == nil, j1.Destination == "hci-a"
	m.mu.Unlock()
	if !gone || !kept {
		t.Fatalf("removed %v, the finished machine keeps its record %v", gone, kept)
	}
	if code, _ := del("/api/destinations/hci-a"); code != 404 {
		t.Fatalf("twice: %d", code)
	}
	// The SCP: its destination first.
	code, b = del("/api/connections/scp-one")
	if code != 409 || !strings.Contains(b, "destination scp-pool-a makes its VMs through this SCP") {
		t.Fatalf("SCP with a destination: %d %s", code, b)
	}
	if code, b := del("/api/destinations/scp-pool-a"); code != 200 {
		t.Fatalf("the SCP destination: %d %s", code, b)
	}
	// A rule that still sends machines into one of its pools holds it too.
	m.mu.Lock()
	m.Mappings.Rules = append(m.Mappings.Rules, &MappingRule{Name: "fin", Match: MappingMatch{Name: "fin-*"}, Target: Target{SCP: "scp-one", Pool: "az-1", Tenant: "t1"}})
	m.mu.Unlock()
	if code, b := del("/api/connections/scp-one"); code != 409 || !strings.Contains(b, "rule fin") {
		t.Fatalf("SCP with a rule: %d %s", code, b)
	}
	m.mu.Lock()
	m.Mappings.Rules = m.Mappings.Rules[:1]
	m.mu.Unlock()
	if code, b := del("/api/connections/scp-one"); code != 200 {
		t.Fatalf("the SCP: %d %s", code, b)
	}
}

// A machine going into an SCP pool: its row names the pool and the tenant,
// and the search finds it by them.
func TestRowNamesThePoolAndTenant(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := &Job{ID: "j1", Name: "erp-01", State: "synced", Destination: "hci-a",
		Target: &Target{SCP: "scp-one", Pool: "az-1", PoolName: "Pool-A", Tenant: "t1", TenantName: "finance"}}
	r := m.jobRow(j, m.rowContext())
	r.index()
	if r.Into != "Pool-A · finance" || !strings.Contains(r.search, "pool-a · finance") {
		t.Fatalf("into %q, search %q", r.Into, r.search)
	}
	j.Target = nil
	if r := m.jobRow(j, m.rowContext()); r.Into != "" {
		t.Fatalf("an HCI machine: into %q", r.Into)
	}
}

type removeDriver struct {
	removed *[]string
	err     *error
}

func (d removeDriver) Manual() bool                          { return false }
func (d removeDriver) Check(*dest.VMSpec) error              { return nil }
func (d removeDriver) Create(*dest.VMSpec) (*dest.VM, error) { return &dest.VM{ID: "1"}, nil }
func (d removeDriver) BootDisk(*dest.VM, dest.BootOptions) error {
	return nil
}
func (d removeDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }

// removeMu: machines are removed several at a time.
var removeMu sync.Mutex

func (d removeDriver) Remove(vm *dest.VM) error {
	removeMu.Lock()
	defer removeMu.Unlock()
	if *d.err == nil {
		*d.removed = append(*d.removed, vm.Name)
	}
	return *d.err
}

// binDriver is a destination whose platform keeps a deleted VM for a time.
type binDriver struct{ removeDriver }

func (binDriver) RemovedNote() string {
	return "the platform keeps it in its bin until the bin is emptied"
}

// Where the platform keeps a deleted VM is in the record of the removal:
// in the manager's log when the machine goes with it, and in the machine's
// own record when its VM is made again.
func TestARemovalSaysWhereThePlatformKeepsTheVM(t *testing.T) {
	var removed []string
	var drvErr error
	dest.Register("bin-test", func(map[string]string) (dest.Driver, error) {
		return binDriver{removeDriver{removed: &removed, err: &drvErr}}, nil
	})
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "bin-test", Params: map[string]string{"storage": "ds-1"}}
	mapNode(m, "s1", "erp-01", &Origin{})
	mapNode(m, "s2", "erp-02", &Origin{})
	a := &Job{ID: "a", Name: "a", SourceNode: "s1", Destination: "h", State: "synced", Spec: &dest.VMSpec{Name: "a"}, VM: &dest.VM{ID: "7", Name: "a"}, Made: &MadeWith{Storage: "ds-1"}}
	b := &Job{ID: "b", Name: "b", SourceNode: "s2", Destination: "h", State: "synced", Spec: &dest.VMSpec{Name: "b"}, VM: &dest.VM{ID: "8", Name: "b"}}
	m.Jobs["a"], m.Jobs["b"] = a, b
	m.mu.Unlock()
	if _, err := m.SetTargetRemake("a", &Target{Destination: "h", Datastore: "DS2"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.Action("b", "delete", "with-vm"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	own := strings.Join(a.Log, "\n")
	m.mu.Unlock()
	if !strings.Contains(own, "The source was not touched. the platform keeps it in its bin until the bin is emptied") {
		t.Fatalf("the machine's record: %s", own)
	}
	n := 0
	for _, e := range m.tr.Recent(200) {
		if strings.Contains(e.Msg, "deleted with its disks") && strings.Contains(e.Msg, "the platform keeps it in its bin") {
			n++
		}
	}
	if n != 2 || len(removed) != 2 {
		t.Fatalf("%d line(s) of the manager's log name the bin, %d VM(s) removed", n, len(removed))
	}
}

// Removing a machine leaves its new VM unless a person says "with-vm": then
// the VM hcimig made is deleted first, and a VM that cannot be deleted
// leaves the machine in the list. Never for a finished migration.
func TestRemoveAMachineWithItsNewVM(t *testing.T) {
	var removed []string
	var drvErr error
	drv := removeDriver{removed: &removed, err: &drvErr}
	dest.Register("remove-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["r"] = &Destination{Name: "r", Driver: "remove-test"}
	add := func(id, state string) *Job {
		rcv := &Node{ID: "rcv-" + id, Name: "vm-" + id, Kind: "receiver", JobID: id, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
		m.Nodes[rcv.ID] = rcv
		j := &Job{ID: id, Name: id, Destination: "r", State: state, Receiver: rcv.ID, VM: &dest.VM{ID: "7", Name: "hcimig-" + id}, Spec: &dest.VMSpec{Name: id}}
		m.Jobs[id] = j
		return j
	}
	add("plain", "synced")
	add("withvm", "synced")
	add("stuck", "failed")
	add("finished", "done")
	m.mu.Unlock()

	// Without the word: the VM stays, and what reported in as it is free.
	if err := m.Action("plain", "delete", ""); err != nil || len(removed) != 0 {
		t.Fatalf("plain: %v %v", err, removed)
	}
	m.mu.Lock()
	if m.Jobs["plain"] != nil || m.Nodes["rcv-plain"] == nil || m.Nodes["rcv-plain"].JobID != "" {
		t.Fatal("plain: the job goes, the VM's node stays, unbound")
	}
	m.mu.Unlock()
	// With it: deleted on the destination, its node forgotten.
	if err := m.Action("withvm", "delete", "with-vm"); err != nil || len(removed) != 1 || removed[0] != "hcimig-withvm" {
		t.Fatalf("with-vm: %v %v", err, removed)
	}
	m.mu.Lock()
	if m.Jobs["withvm"] != nil || m.Nodes["rcv-withvm"] != nil {
		t.Fatal("with-vm: the job and the VM's node go")
	}
	m.mu.Unlock()
	// The platform refuses: nothing is removed, and the reason is said.
	drvErr = errors.New("HCI said the VM is locked")
	err := m.Action("stuck", "delete", "with-vm")
	m.mu.Lock()
	if err == nil || !strings.Contains(err.Error(), "could not be deleted, so the machine was not removed") || m.Jobs["stuck"] == nil || m.Jobs["stuck"].VM == nil {
		t.Fatalf("stuck: %v", err)
	}
	m.mu.Unlock()
	drvErr = nil
	// A finished migration's VM is the machine in use: never deleted here.
	if err := m.Action("finished", "delete", "with-vm"); err == nil || !strings.Contains(err.Error(), "the machine in use now") || len(removed) != 1 {
		t.Fatalf("finished: %v %v", err, removed)
	}
	if err := m.Action("finished", "delete", "everything"); err == nil {
		t.Fatal("an unknown argument was taken")
	}
	if err := m.Action("finished", "delete", ""); err != nil {
		t.Fatal(err)
	}
}

// What a new VM was made with is kept with the machine, and its datastore
// cannot be changed afterwards (nothing would move): also not from "as the
// destination". A change that names no datastore keeps the VM's own.
func TestMadeWithAndTheDatastoreOfAMadeVM(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "manual-test-none", Params: map[string]string{"storage": "ds-7", "storage_name": "VirtualDatastore1", "network": "Edge1"}}
	spec := &dest.VMSpec{Name: "a", NICs: []dest.NICSpec{{}, {}}}
	plain := &Job{ID: "a", Name: "a", Destination: "h", State: "synced", Spec: spec}
	own := &Job{ID: "b", Name: "b", Destination: "h", State: "synced", Spec: spec, Target: &Target{Destination: "h", Datastore: "DS2", Cards: []CardTarget{{}, {Network: "Edge2/vlan10"}}}}
	mp, mo := m.madeWith(plain), m.madeWith(own)
	if mp.Storage != "VirtualDatastore1" || strings.Join(mp.Networks, ",") != "Edge1,Edge1" {
		t.Fatalf("the destination's settings: %+v", mp)
	}
	if mo.Storage != "DS2" || strings.Join(mo.Networks, ",") != "Edge1,Edge2/vlan10" {
		t.Fatalf("the machine's own: %+v", mo)
	}
	// The destination is edited later: what the VM was made with stays.
	plain.Made, plain.VM = mp, &dest.VM{ID: "9", Name: "a"}
	m.Jobs["a"] = plain
	m.Dests["h"].Params["storage_name"] = "Other"
	m.mu.Unlock()
	_, err := m.SetTarget("a", &Target{Destination: "h", Datastore: "DS2"}, nil)
	if err == nil || !strings.Contains(err.Error(), "already exists on datastore VirtualDatastore1, and hcimig does not move it") {
		t.Fatalf("a datastore for a made VM: %v", err)
	}
	m.mu.Lock()
	if plain.Target != nil && plain.Target.Datastore != "" {
		t.Fatalf("the refused datastore was kept: %+v", plain.Target)
	}
	m.mu.Unlock()
}

// A machine's settings can change after its set-up, until the cutover
// starts: only what is given, everything checked before anything changes,
// and said in the record.
func TestSettingsAfterSetUp(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "hci-none"}
	m.Dests["manual"] = &Destination{Name: "manual", Driver: "manual"}
	src := mapNode(m, "s1", "erp-01", &Origin{})
	src.Machine.NICs = []inventory.NIC{{Name: "eth0", MAC: "00:50:56:aa:bb:01"}}
	j := &Job{ID: "a", Name: "a", SourceNode: "s1", Destination: "h", State: "synced", Path: "auto", StartDest: true, Freeze: true,
		Spec: &dest.VMSpec{Name: "a", NICs: []dest.NICSpec{{Model: "e1000"}}}, VM: &dest.VM{ID: "1", Name: "a"}}
	m.Jobs["a"] = j
	hand := &Job{ID: "b", Name: "b", SourceNode: "s1", Destination: "manual", State: "synced", Path: "auto",
		Spec: &dest.VMSpec{Name: "b", NICs: []dest.NICSpec{{Model: "e1000"}}}, VM: &dest.VM{ID: "", Name: "b"}}
	m.Jobs["b"] = hand
	m.mu.Unlock()

	if err := m.Action("a", "settings", `{"limit_mbps": 200, "path": "relay", "start_destination": false, "keep_agent": true, "freeze": false, "keep_mac": true}`); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.LimitMbps != 200 || j.Path != "relay" || j.StartDest || !j.KeepAgent || j.Freeze || !j.KeepMAC || j.Spec.NICs[0].MAC != "00:50:56:aa:bb:01" {
		t.Fatalf("not applied: %+v nic %+v", j, j.Spec.NICs[0])
	}
	log := strings.Join(j.Log, "\n")
	for _, want := range []string{"settings changed, from the next copy", "speed limit 200 Mbit/s", "data path relay", "the new VM is left off at the end of the cutover", "the new VM gets the source's MAC addresses"} {
		if !strings.Contains(log, want) {
			t.Fatalf("the record lacks %q: %s", want, log)
		}
	}
	m.mu.Unlock()
	// Back off: the cards lose the source's addresses again. Compression can
	// be switched off, and on again, on a job that exists.
	for _, off := range []bool{true, false} {
		if err := m.Action("a", "settings", fmt.Sprintf(`{"keep_mac": false, "no_compress": %v}`, off)); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		now, said := j.NoCompress, j.Log[len(j.Log)-1]
		m.mu.Unlock()
		if now != off || off != strings.Contains(said, "blocks are sent without compression") {
			t.Fatalf("no_compress %v: %v, %s", off, now, said)
		}
	}
	// One wrong value: nothing of the request is applied.
	for arg, want := range map[string]string{
		`{"limit_mbps": 50, "path": "fastest"}`: "path: auto, direct or relay",
		`{"limit_mbps": -1}`:                    "limit_mbps",
		`{"disks": ["sda"]}`:                    `"disks" cannot be changed here`,
		`nonsense`:                              "give a JSON object",
	} {
		if err := m.Action("a", "settings", arg); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", arg, err)
		}
	}
	m.mu.Lock()
	if j.LimitMbps != 200 || j.KeepMAC || j.Spec.NICs[0].MAC != "" {
		t.Fatalf("a refused request changed something: limit %d mac %v %q", j.LimitMbps, j.KeepMAC, j.Spec.NICs[0].MAC)
	}
	m.mu.Unlock()
	// A VM made by hand has the cards it was made with.
	if err := m.Action("b", "settings", `{"keep_mac": true}`); err == nil || !strings.Contains(err.Error(), "made by hand") {
		t.Fatalf("manual: %v", err)
	}
	// A VM on HCI and its new VM are told apart by these addresses: refused here as when
	// the migration is set up. Whoever has them on can switch them off.
	m.mu.Lock()
	m.HCISources = map[string]*HCISource{"h1": {ID: "h1", Name: "erp-01", MACs: []string{"00:50:56:aa:bb:01"}, State: hsRestored}}
	m.mu.Unlock()
	if err := m.Action("a", "settings", `{"keep_mac": true}`); err == nil || !strings.Contains(err.Error(), "set the addresses in HCI after the cutover") || j.KeepMAC {
		t.Fatalf("a source on HCI: %v", err)
	}
	j.KeepMAC, j.Spec.NICs[0].MAC = true, "00:50:56:aa:bb:01"
	if err := m.Action("a", "settings", `{"keep_mac": false}`); err != nil || j.KeepMAC || j.Spec.NICs[0].MAC != "" {
		t.Fatalf("a source on HCI, switched off: %v %+v", err, j.Spec.NICs[0])
	}
	// Once the cutover has started: no more.
	m.mu.Lock()
	j.State = "cutover"
	m.mu.Unlock()
	if err := m.Action("a", "settings", `{"limit_mbps": 10}`); err == nil || !strings.Contains(err.Error(), "cutover has started or is over") {
		t.Fatalf("during the cutover: %v", err)
	}
}

// A machine whose new VM exists and must be elsewhere: when a person says
// so, the target is checked first, the VM hcimig made is deleted, and the
// machine is as before its VM was made, with the new target. A VM that
// cannot be deleted changes nothing; a VM made by hand is not hcimig's.
func TestMakeTheNewVMAgainWithAnotherTarget(t *testing.T) {
	var removed []string
	var drvErr error
	dest.Register("remake-test", func(map[string]string) (dest.Driver, error) {
		return removeDriver{removed: &removed, err: &drvErr}, nil
	})
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "remake-test", Params: map[string]string{"storage": "ds-1"}}
	m.Dests["manual"] = &Destination{Name: "manual", Driver: "manual"}
	mapNode(m, "s1", "erp-01", &Origin{})
	mapNode(m, "s2", "erp-02", &Origin{})
	plan := time.Now().Add(time.Hour)
	rcv := &Node{ID: "rcv-a", Name: "vm-a", Kind: "receiver", JobID: "a", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[rcv.ID] = rcv
	j := &Job{ID: "a", Name: "a", SourceNode: "s1", Destination: "h", State: "synced", Receiver: "rcv-a", CutoverPlan: &plan,
		Spec: &dest.VMSpec{Name: "a", NICs: []dest.NICSpec{{}, {}}}, VM: &dest.VM{ID: "7", Name: "a"}, Made: &MadeWith{Storage: "ds-1"},
		Passes: []Pass{{OK: true, Start: time.Now()}}, PassNo: 1}
	m.Jobs["a"] = j
	hand := &Job{ID: "b", Name: "b", SourceNode: "s2", Destination: "manual", State: "synced", Spec: &dest.VMSpec{Name: "b"}, VM: &dest.VM{Name: "b"}}
	m.Jobs["b"] = hand
	m.mu.Unlock()

	// Without the word it is refused, and the refusal names the way.
	_, err := m.SetTarget("a", &Target{Destination: "h", Datastore: "DS2"}, nil)
	if err == nil || !strings.Contains(err.Error(), "make the new VM again with these settings") {
		t.Fatalf("plain: %v", err)
	}
	// A wrong target deletes nothing.
	if _, err := m.SetTargetRemake("a", &Target{Destination: "nowhere"}, nil); err == nil || len(removed) != 0 {
		t.Fatalf("a wrong target: %v removed %v", err, removed)
	}
	// The platform refuses the deletion: nothing is changed.
	drvErr = errors.New("HCI said the VM is locked")
	if _, err := m.SetTargetRemake("a", &Target{Destination: "h", Datastore: "DS2"}, nil); err == nil || !strings.Contains(err.Error(), "so nothing was changed") {
		t.Fatalf("a refused deletion: %v", err)
	}
	m.mu.Lock()
	if j.VM == nil || j.State != "synced" || len(j.Passes) != 1 || (j.Target != nil && j.Target.Datastore == "DS2") {
		t.Fatalf("a refused deletion changed the machine: %+v", j)
	}
	m.mu.Unlock()
	drvErr = nil
	// With the word: deleted, as before its VM was made, with the new target.
	if _, err := m.SetTargetRemake("a", &Target{Destination: "h", Datastore: "DS2"}, nil); err != nil || len(removed) != 1 || removed[0] != "a" {
		t.Fatalf("remake: %v removed %v", err, removed)
	}
	m.mu.Lock()
	log := strings.Join(j.Log, "\n")
	if j.VM != nil || j.Made != nil || j.Memo != nil || j.Receiver != "" || j.State != "new" || len(j.Passes) != 0 || j.CutoverPlan != nil || j.Target == nil || j.Target.Datastore != "DS2" || m.Nodes["rcv-a"] != nil {
		t.Fatalf("not as before its VM was made: %+v", j)
	}
	for _, want := range []string{"was deleted with its disks, as chosen", "1 copy(ies) so far are lost", "The source was not touched", "the planned cutover was dropped"} {
		if !strings.Contains(log, want) {
			t.Fatalf("the record lacks %q: %s", want, log)
		}
	}
	m.mu.Unlock()
	// A VM a person made by hand is not hcimig's to delete.
	if _, err := m.SetTargetRemake("b", &Target{Destination: "h"}, nil); err == nil || !strings.Contains(err.Error(), "does not operate this machine's destination") {
		t.Fatalf("manual: %v", err)
	}
}

// The size of the new VM can be chosen until the VM is made.
func TestNewVMSizeUntilItIsMade(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "hci-none"}
	j := &Job{ID: "a", Name: "a", Destination: "h", State: "new", Path: "auto", Spec: &dest.VMSpec{Name: "a", CPUs: 2, MemoryMB: 3584}}
	m.Jobs["a"] = j
	m.mu.Unlock()
	if err := m.Action("a", "settings", `{"cpus": 4, "memory_mb": 6000}`); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.Spec.CPUs != 4 || j.Spec.MemoryMB != 6144 || !strings.Contains(strings.Join(j.Log, "\n"), "the new VM is made with 6144 MB of memory (was 3584)") {
		t.Fatalf("size: %d CPU %d MB, log %v", j.Spec.CPUs, j.Spec.MemoryMB, j.Log)
	}
	j.VM = &dest.VM{ID: "1", Name: "a"}
	m.mu.Unlock()
	if err := m.Action("a", "settings", `{"cpus": 8}`); err == nil || !strings.Contains(err.Error(), "already made with 4 CPU") {
		t.Fatalf("after it is made: %v", err)
	}
	// As it is: no refusal for the same value.
	if err := m.Action("a", "settings", `{"cpus": 4, "limit_mbps": 5}`); err != nil {
		t.Fatal(err)
	}
	if err := m.Action("a", "settings", `{"memory_mb": 100}`); err == nil {
		t.Fatal("too little memory was taken")
	}
}

// All machines can be filtered and grouped by SCP pool and tenant, and the
// report says where a machine goes in SCP and how its hand-over stands.
func TestPoolAndTenantInTheListAndTheReport(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "hci-none", Params: map[string]string{"network": "Edge1", "storage": "ds-1"}}
	at := time.Now().UTC().Truncate(time.Second)
	m.Jobs["a"] = &Job{ID: "a", Name: "a", Destination: "h", State: "done", Spec: &dest.VMSpec{Name: "a"}, VM: &dest.VM{ID: "1", Name: "a"},
		Target: &Target{Pool: "p-1", PoolName: "Pool-A", Tenant: "t-1", TenantName: "finance", Group: "g", GroupName: "erp"},
		SCP:    &Handover{State: "done", At: &at}, Made: &MadeWith{Storage: "VirtualDatastore1", Networks: []string{"Edge9", "Edge9"}}}
	m.Jobs["b"] = &Job{ID: "b", Name: "b", Destination: "h", State: "synced", Spec: &dest.VMSpec{Name: "b"}}
	rep := m.reportData("")
	m.mu.Unlock()
	set := m.machines() // takes the lock itself
	var ra *machineRow
	for _, r := range set.rows {
		if r.ID == "a" {
			ra = r
		}
	}
	if ra == nil || ra.dim("pool") != "Pool-A" || ra.dim("tenant") != "finance" || ra.Into != "Pool-A · finance" {
		t.Fatalf("row: %+v", ra)
	}
	mq := machineQuery{filter: map[string]map[string]bool{"tenant": {"finance": true}}}
	got, facets := selectMachines(set, mq, true)
	if len(got) != 1 || got[0].ID != "a" || len(facets["pool"]) == 0 {
		t.Fatalf("the tenant filter: %d rows, facets %v", len(got), facets["pool"])
	}
	var a *reportMachine
	for _, r := range rep {
		if r.Name == "a" {
			a = r
		}
	}
	if a == nil || a.Pool != "Pool-A" || a.Tenant != "finance" || a.VMGroup != "erp" || a.Handover != "done" || !a.HandoverAt.Equal(at) || a.Network != "Edge9" || a.Storage != "VirtualDatastore1" {
		t.Fatalf("report: %+v", a)
	}
	csv, err := renderReportCSV(rep)
	if err != nil || !strings.Contains(string(csv), "scp_pool,scp_tenant,scp_group,scp_handover,scp_handover_at,network,datastore") || !strings.Contains(string(csv), "Pool-A,finance,erp,done,") {
		t.Fatalf("csv: %v %s", err, csv)
	}
}

// Removing many machines with their new VMs is an operation: each VM is
// deleted on its destination, a finished migration is refused with the
// reason and stays, and a machine without a VM just goes.
func TestBulkRemoveWithTheNewVMs(t *testing.T) {
	var removed []string
	var drvErr error
	drv := removeDriver{removed: &removed, err: &drvErr}
	dest.Register("remove-bulk-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["r"] = &Destination{Name: "r", Driver: "remove-bulk-test"}
	for _, x := range [][2]string{{"a", "synced"}, {"b", "failed"}, {"fin", "done"}} {
		m.Jobs[x[0]] = &Job{ID: x[0], Name: x[0], Destination: "r", State: x[1], VM: &dest.VM{ID: "7", Name: "hcimig-" + x[0]}, Spec: &dest.VMSpec{Name: x[0]}}
	}
	m.Jobs["novm"] = &Job{ID: "novm", Name: "novm", Destination: "r", State: "new"}
	// A person went back from this one: what was written after its cutover is on its new VM only.
	m.Jobs["back"] = &Job{ID: "back", Name: "back", Destination: "r", State: "failed", FailedStep: stepGoBack, Back: &WentBack{}, VM: &dest.VM{ID: "8", Name: "hcimig-back"}, Spec: &dest.VMSpec{Name: "back"}}
	m.mu.Unlock()
	code, body := apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"remove","arg":"with-vm","ids":["a","b","fin","novm","nope","back"]}`)
	var op ActOp
	json.Unmarshal(body, &op)
	if code != 202 || op.ID == "" || op.Matched != 6 {
		t.Fatalf("start: %d %s", code, body)
	}
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	for deadline := time.Now().Add(20 * time.Second); op.State == "running" && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		_, s := get(t, srv.URL+"/api/machines/act/"+op.ID, hdr)
		json.Unmarshal([]byte(s), &op)
	}
	if op.State != "done" || len(op.Done) != 3 || len(op.Refused) != 3 {
		t.Fatalf("end: %+v", op)
	}
	why := map[string]string{}
	for _, it := range op.Refused {
		why[it.ID] = it.Reason
	}
	if !strings.Contains(why["fin"], "the machine in use now") || why["nope"] != "no such machine" || why["back"] != onlyThere {
		t.Fatalf("reasons: %v", why)
	}
	sort.Strings(removed)
	if strings.Join(removed, ",") != "hcimig-a,hcimig-b" {
		t.Fatalf("deleted on the destination: %v", removed)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Jobs["fin"] == nil || m.Jobs["back"] == nil || m.Jobs["a"] != nil || m.Jobs["b"] != nil || m.Jobs["novm"] != nil {
		t.Fatalf("jobs left: %d", len(m.Jobs))
	}
	// Without the word it stays one request, and no VM is touched.
	m.Jobs["c"] = &Job{ID: "c", Name: "c", Destination: "r", State: "synced", VM: &dest.VM{ID: "8", Name: "hcimig-c"}, Spec: &dest.VMSpec{Name: "c"}}
	m.mu.Unlock()
	code, body = apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"remove","ids":["c"]}`)
	m.mu.Lock()
	if code != 200 || !strings.Contains(string(body), `"done":[{"id":"c"`) || len(removed) != 2 {
		t.Fatalf("plain remove: %d %s %v", code, body, removed)
	}
}

// Forgetting a VM that is read through its platform stops its reader: it
// leaves the collector's list (which is sent again after restarts), so it
// does not report in again. An HCI source is not "put back" by it.
func TestForgetStopsTheReaderOfAnAgentlessVM(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	col := &Node{ID: "col1", Name: "hcimig-collector-x", Kind: "collector", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[col.ID] = col
	m.Conns["vc"] = &Connection{Name: "vc", Kind: "vsphere", URL: "https://vc.example", Collector: &Collector{Name: col.Name, NodeID: col.ID, State: "ready",
		VMs: []CollectorVM{{VM: "vm-101", Name: "web01"}, {VM: "vm-102", Name: "web02"}}}}
	m.Nodes["n101"] = &Node{ID: "n101", Name: "web01", Kind: "source", Conn: "vc", VMRef: "vm-101", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes["agent"] = &Node{ID: "agent", Name: "db01", Kind: "source", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.mu.Unlock()
	code, body := apiDo(t, m, "DELETE", srv.URL+"/api/nodes/n101", "")
	if code != 200 || !strings.Contains(string(body), `"reader_stopped":true`) {
		t.Fatalf("forget: %d %s", code, body)
	}
	m.mu.Lock()
	vms := m.Conns["vc"].Collector.VMs
	gone := m.Nodes["n101"] == nil
	var told bool
	for _, q := range col.queue {
		told = told || (q.Cmd == "detach" && q.VM == "vm-101")
	}
	m.mu.Unlock()
	if !gone || len(vms) != 1 || vms[0].VM != "vm-102" || !told {
		t.Fatalf("after forget: gone=%v vms=%v told=%v", gone, vms, told)
	}
	// A machine with an agent inside: forgotten as before, nothing to stop.
	if code, body := apiDo(t, m, "DELETE", srv.URL+"/api/nodes/agent", ""); code != 200 || strings.Contains(string(body), "reader_stopped") {
		t.Fatalf("an agent's node: %d %s", code, body)
	}
}

// Renaming a destination moves everything that names it and changes
// nothing else; a name in use, a bad name and a running check are refused.
func TestRenameADestination(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["10.0.0.5"] = &Destination{Name: "10.0.0.5", Driver: "manual", Params: map[string]string{"k": "v"}}
	m.Dests["other"] = &Destination{Name: "other", Driver: "manual"}
	m.Jobs["open"] = &Job{ID: "open", Name: "open", Destination: "10.0.0.5", State: "synced", Target: &Target{Destination: "10.0.0.5"}}
	m.Jobs["fin"] = &Job{ID: "fin", Name: "fin", Destination: "10.0.0.5", State: "done"}
	m.Jobs["else"] = &Job{ID: "else", Name: "else", Destination: "other", State: "synced"}
	m.Mappings = &Mappings{Rules: []*MappingRule{{Name: "web", Target: Target{Destination: "10.0.0.5"}}, {Name: "db", Target: Target{Destination: "other"}}},
		Defaults: map[string]*Target{"*": {Destination: "10.0.0.5"}}}
	m.Waves = map[string]*Wave{"w1": {Name: "w1", Target: &Target{Destination: "10.0.0.5"}}}
	m.Accounts = map[string]*Account{"op": {Name: "op", Role: RoleOperator, Scope: Scope{Destinations: []string{"10.0.0.5", "other"}}}}
	m.Images = []UploadedImage{{Name: "hcimig-site-1.iso", Destination: "10.0.0.5"}}
	m.mu.Unlock()

	for body, want := range map[string]string{
		`{"to":"other"}`: "there is already a destination",
		`{"to":"OTHER"}`: "there is already a destination",
		`{"to":"a/b"}`:   "has no / ?",
		`{"to":"  "}`:    "needs a name",
		`{"to":"` + strings.Repeat("x", 65) + `"}`: "at most 64",
	} {
		if code, b := apiPost(t, m, srv.URL+"/api/destinations/10.0.0.5/rename", body); code < 400 || !strings.Contains(string(b), want) {
			t.Fatalf("%s: %d %s", body, code, b)
		}
	}
	if code, _ := apiPost(t, m, srv.URL+"/api/destinations/nope/rename", `{"to":"x"}`); code != 404 {
		t.Fatalf("no such destination: %d", code)
	}
	m.mu.Lock()
	m.Dests["10.0.0.5"].checking = true
	m.mu.Unlock()
	if code, b := apiPost(t, m, srv.URL+"/api/destinations/10.0.0.5/rename", `{"to":"bkk-prod"}`); code != 409 || !strings.Contains(string(b), "being checked") {
		t.Fatalf("while it is checked: %d %s", code, b)
	}
	m.mu.Lock()
	m.Dests["10.0.0.5"].checking = false
	m.mu.Unlock()
	code, b := apiPost(t, m, srv.URL+"/api/destinations/10.0.0.5/rename", `{"to":" bkk-prod "}`)
	if code != 200 || !strings.Contains(string(b), `"name":"bkk-prod"`) || !strings.Contains(string(b), `"machines":2`) {
		t.Fatalf("rename: %d %s", code, b)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.Dests["bkk-prod"]
	switch {
	case d == nil || d.Name != "bkk-prod" || d.Params["k"] != "v" || m.Dests["10.0.0.5"] != nil:
		t.Fatalf("the destination itself: %+v", m.Dests)
	case m.Jobs["open"].Destination != "bkk-prod" || m.Jobs["open"].Target.Destination != "bkk-prod" || m.Jobs["fin"].Destination != "bkk-prod" || m.Jobs["else"].Destination != "other":
		t.Fatal("its machines move with it, cut over or not; others stay")
	case m.Mappings.Rules[0].Target.Destination != "bkk-prod" || m.Mappings.Rules[1].Target.Destination != "other" || m.Mappings.Defaults["*"].Destination != "bkk-prod":
		t.Fatal("the mapping rules and the default")
	case m.Waves["w1"].Target.Destination != "bkk-prod":
		t.Fatal("the wave")
	case strings.Join(m.Accounts["op"].Scope.Destinations, ",") != "bkk-prod,other":
		t.Fatalf("the limited account: %v", m.Accounts["op"].Scope.Destinations)
	case m.Images[0].Destination != "bkk-prod":
		t.Fatal("the record of uploaded images")
	}
	if l := strings.Join(m.Jobs["open"].Log, "\n"); !strings.Contains(l, "its destination 10.0.0.5 is called bkk-prod now") {
		t.Fatalf("the machine's record: %s", l)
	}
}

// The disk type after the cutover is one of the settings: changed for one
// machine or many, said in the machine's record, refused once the cutover
// has started.
func TestSettingsDiskTypeOneAndMany(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	for _, id := range []string{"a", "b"} {
		m.Jobs[id] = &Job{ID: id, Name: id, State: "synced", Path: "auto"}
	}
	m.Jobs["over"] = &Job{ID: "over", Name: "over", State: "done"}
	m.mu.Unlock()
	if err := m.Action("a", "settings", `{"virtio": false}`); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if m.Jobs["a"].Params["virtio"] != "off" || !strings.Contains(strings.Join(m.Jobs["a"].Log, "\n"), "stays on an IDE disk after the cutover") {
		t.Fatalf("a: %v %v", m.Jobs["a"].Params, m.Jobs["a"].Log)
	}
	m.mu.Unlock()
	if err := m.Action("a", "settings", `{"virtio": "no"}`); err == nil || !strings.Contains(err.Error(), "virtio: true or false") {
		t.Fatalf("a wrong value: %v", err)
	}
	// Many at once, as an object: only what is given changes.
	code, body := apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"settings","arg":{"virtio":true,"limit_mbps":150},"ids":["a","b","over"]}`)
	if code != 200 || !strings.Contains(string(body), `"refused":[{"id":"over"`) || !strings.Contains(string(body), "cannot change any more") {
		t.Fatalf("many: %d %s", code, body)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range []string{"a", "b"} {
		if j := m.Jobs[id]; j.Params["virtio"] == "off" || j.LimitMbps != 150 || j.Path != "auto" {
			t.Fatalf("%s: params %v limit %d path %s", id, j.Params, j.LimitMbps, j.Path)
		}
	}
}
