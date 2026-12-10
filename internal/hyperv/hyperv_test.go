package hyperv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// fakeHV imitates one Hyper-V host with one VM through the Runner: it keeps
// the VM's drives and checkpoints and changes them the way the cmdlets are
// documented to (Checkpoint-VM gives each disk a new .avhdx whose parent is
// the old file; Remove-VMSnapshot merges it back after a while).
type fakeHV struct {
	mu          sync.Mutex
	t           *testing.T
	vm          map[string]interface{} // inventory fields other than disks/checkpoints
	state       string
	drives      []map[string]interface{}
	checkpoints []map[string]interface{}
	ops         []string
	removed     []string
	mergePolls  int // status calls before a removed checkpoint is merged
	pending     map[string]int
	parentOf    map[string]string
	nextID      int
	fail        map[string]error
	// leftover: a differencing file a failed merge left (file -> its
	// parent). The next checkpoint makes Hyper-V merge it, so the new
	// file's parent is the parent. staleCP: for so many more answers the
	// checkpoint's own list still names the leftover file.
	leftover    map[string]string
	staleCP     int
	onOp        func(op string)
	cpWarnings  []string
	listRaw     string // answer for "list" (raw)
	staleDrives []interface{}
}

const vmID = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"

func newFake(t *testing.T, gen int, state string) *fakeHV {
	f := &fakeHV{t: t, state: state, pending: map[string]int{}, parentOf: map[string]string{}, fail: map[string]error{}, mergePolls: 2,
		vm: map[string]interface{}{"id": vmID, "name": "erp-hv", "generation": gen, "cpus": 4, "memory": 8 << 30, "dynamic_memory": false,
			"clustered": false, "replication": "Disabled", "checkpoint_type": "Production", "host": "HV01", "host_os": "Windows Server 2019 Datacenter",
			"nics": []interface{}{map[string]interface{}{"name": "Network Adapter", "mac": "00155D0A0B0C", "switch": "vSwitch-LAN", "vlan_mode": "Access", "vlan": 20}}}}
	if gen == 2 {
		f.vm["firmware"] = map[string]interface{}{"secure_boot": "On", "boot": []interface{}{
			map[string]interface{}{"type": "Network"},
			map[string]interface{}{"type": "Drive", "ct": "SCSI", "cn": 0, "cl": 1, "path": `D:\VMs\erp-hv\data-boot.vhdx`},
		}}
		f.drives = []map[string]interface{}{
			f.drive("SCSI", 0, 0, `D:\VMs\erp-hv\data.vhdx`, 3<<20),
			f.drive("SCSI", 0, 1, `D:\VMs\erp-hv\data-boot.vhdx`, 2<<20),
		}
	} else {
		f.drives = []map[string]interface{}{
			f.drive("SCSI", 0, 0, `D:\VMs\erp-hv\data.vhdx`, 3<<20),
			f.drive("IDE", 0, 1, `D:\VMs\erp-hv\second.vhdx`, 1<<20),
			f.drive("IDE", 0, 0, `D:\VMs\erp-hv\boot.vhdx`, 2<<20),
		}
	}
	return f
}

func (f *fakeHV) drive(ct string, cn, cl int, path string, size int64) map[string]interface{} {
	return map[string]interface{}{"ct": ct, "cn": cn, "cl": cl, "path": path, "disknum": nil, "shared": false, "exists": true, "size": size, "format": "VHDX", "type": "Dynamic", "lss": 512}
}

var (
	reSnapName = regexp.MustCompile(`-SnapshotName '([^']+)'`)
	reCpID     = regexp.MustCompile(`\[string\]\$_\.Id -eq '([0-9a-f-]+)'`)
	reVMID     = regexp.MustCompile(`Get-VM -Id '([0-9a-f-]+)'`)
)

func (f *fakeHV) Run(ctx context.Context, op, script string) ([]byte, error) {
	f.mu.Lock()
	f.ops = append(f.ops, op)
	hook := f.onOp
	err := f.fail[op]
	f.mu.Unlock()
	if hook != nil {
		hook(op)
	}
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(script, prelude) {
		f.t.Errorf("%s: script without the prelude", op)
	}
	if m := reVMID.FindStringSubmatch(script); m != nil && m[1] != vmID {
		return nil, fmt.Errorf("Hyper-V was unable to find a virtual machine with id %s", m[1])
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out interface{}
	switch op {
	case "list":
		if f.listRaw != "" {
			return []byte(f.listRaw), nil
		}
		out = map[string]interface{}{"host": "HV01", "os": "Windows Server 2019", "vms": []interface{}{
			map[string]interface{}{"id": vmID, "name": "erp-hv", "state": f.state, "generation": f.vm["generation"], "cpus": 4, "memory": 8 << 30, "disks": len(f.drives), "disk_bytes": 6 << 20, "checkpoints": len(f.checkpoints)},
			map[string]interface{}{"id": "11111111-2222-3333-4444-555555555555", "name": "other", "state": "Off"},
		}}
	case "inventory":
		v := map[string]interface{}{}
		for k, x := range f.vm {
			v[k] = x
		}
		v["state"], v["disks"], v["checkpoints"] = f.state, f.drives, f.checkpoints
		out = v
	case "checkpoint":
		name := reSnapName.FindStringSubmatch(script)[1]
		f.nextID++
		id := fmt.Sprintf("aaaaaaaa-0000-0000-0000-%012d", f.nextID)
		var at, stale []interface{}
		for _, d := range f.drives {
			old := d["path"].(string)
			stale = append(stale, map[string]interface{}{"ct": d["ct"], "cn": d["cn"], "cl": d["cl"], "path": old})
			if base := f.leftover[old]; base != "" {
				old = base // merged in the same moment
			}
			at = append(at, map[string]interface{}{"ct": d["ct"], "cn": d["cn"], "cl": d["cl"], "path": old})
			nw := strings.TrimSuffix(old, ".vhdx") + "_" + id[len(id)-4:] + ".avhdx"
			f.parentOf[nw] = old
			d["path"], d["parent"] = nw, old
		}
		cp := map[string]interface{}{"id": id, "name": name, "type": "Recovery", "drives": at}
		f.checkpoints = append(f.checkpoints, cp)
		said := cp
		if f.staleCP > 0 {
			said = map[string]interface{}{"id": id, "name": name, "type": "Recovery", "drives": stale}
			f.staleDrives = stale
		}
		out = map[string]interface{}{"checkpoint_id": id, "checkpoint_type": f.vm["checkpoint_type"], "warnings": f.cpWarnings, "found": []interface{}{said}, "drives": f.drives}
	case "status-disks":
		cps := f.checkpoints
		if f.staleCP > 0 {
			f.staleCP--
		}
		if f.staleCP > 0 && len(cps) > 0 {
			last := cps[len(cps)-1]
			cps = append(append([]map[string]interface{}{}, cps[:len(cps)-1]...), map[string]interface{}{"id": last["id"], "name": last["name"], "type": last["type"], "drives": f.staleDrives})
		}
		out = map[string]interface{}{"state": f.state, "status": "Operating normally", "drives": f.drives, "checkpoints": cps}
	case "remove-checkpoint":
		id := reCpID.FindStringSubmatch(script)[1]
		idx := -1
		for i, c := range f.checkpoints {
			if c["id"] == id {
				idx = i
			}
		}
		if idx < 0 {
			out = map[string]interface{}{"removed": false, "missing": true}
			break
		}
		f.checkpoints = append(f.checkpoints[:idx], f.checkpoints[idx+1:]...)
		f.removed = append(f.removed, id)
		f.pending[id] = f.mergePolls
		out = map[string]interface{}{"removed": true, "missing": false}
	case "status":
		for id, n := range f.pending {
			if n > 0 {
				f.pending[id] = n - 1
				continue
			}
			delete(f.pending, id)
			for _, d := range f.drives {
				if strings.HasSuffix(d["path"].(string), id[len(id)-4:]+".avhdx") {
					d["path"] = f.parentOf[d["path"].(string)]
					delete(d, "parent")
				}
			}
		}
		status := "Operating normally"
		if len(f.pending) > 0 {
			status = "Merging disks (40%)"
		}
		out = map[string]interface{}{"state": f.state, "status": status, "drives": f.drives, "checkpoints": f.checkpoints}
	case "shutdown":
		f.state = "Off"
		out = map[string]interface{}{"state": "Off"}
	case "start":
		if f.state == "Off" {
			f.state = "Running"
		}
		out = map[string]interface{}{"state": f.state}
	case "disconnect":
		// One adapter: ConvertTo-Json gives the list of one as a list (@()).
		out = map[string]interface{}{"noted": true, "was": []map[string]string{{"name": "Network Adapter", "switch": "Prod vSwitch", "mac": "00155D010203", "vlan": "120"}}}
	default:
		return nil, fmt.Errorf("fake: unknown op %q", op)
	}
	b, _ := json.Marshal(out)
	return b, nil
}

func (f *fakeHV) opList() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.ops, " ")
}

// memDisk is a virtual disk in memory.
type memDisk struct {
	*bytes.Reader
	path   string
	closed bool
}

func (m *memDisk) Size() int64  { return m.Reader.Size() }
func (m *memDisk) Close() error { m.closed = true; return nil }

type opener struct {
	mu     sync.Mutex
	opened []string
	disks  []*memDisk
	fail   error
}

func (o *opener) open(p string) (VirtualDisk, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.opened = append(o.opened, p)
	if o.fail != nil {
		return nil, o.fail
	}
	size := int64(1 << 20)
	switch {
	case strings.Contains(p, "data-boot"), strings.Contains(p, `\boot`):
		size = 2 << 20
	case strings.Contains(p, `\data`):
		size = 3 << 20
	}
	b := make([]byte, size)
	copy(b, p)
	d := &memDisk{Reader: bytes.NewReader(b), path: p}
	o.disks = append(o.disks, d)
	return d, nil
}

func client(f *fakeHV, o *opener) (*Client, *trace.Logger) {
	tl := trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: io.Discard})
	return New(Config{Runner: f, Trace: tl, OpenDisk: o.open, PollEvery: time.Millisecond, MergeTimeout: 2 * time.Second}), tl
}

func TestInventoryGeneration1(t *testing.T) {
	f := newFake(t, 1, "Running")
	c, _ := client(f, &opener{})
	m, err := c.Inventory(context.Background(), vmID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Platform != "hyperv" || m.Firmware != "bios" || m.CPUs != 4 || m.MemoryMB != 8192 {
		t.Fatalf("machine %+v", m)
	}
	var names []string
	for _, d := range m.Disks {
		names = append(names, fmt.Sprintf("%s/%v", d.Name, d.Boot))
	}
	if got := strings.Join(names, " "); got != "Hard disk IDE 0:0/true Hard disk IDE 0:1/false Hard disk SCSI 0:0/false" {
		t.Fatalf("disks %s", got)
	}
	if len(m.NICs) != 1 || m.NICs[0].MAC != "00:15:5d:0a:0b:0c" || m.NICs[0].Network != "vSwitch-LAN (VLAN 20)" {
		t.Fatalf("nics %+v", m.NICs)
	}
	if f.opList() != "inventory" {
		t.Fatalf("inventory ran %s", f.opList())
	}
}

func TestInventoryGeneration2PassThroughShared(t *testing.T) {
	f := newFake(t, 2, "Off")
	pt := f.drive("SCSI", 0, 2, "", 0)
	pt["disknum"] = 3
	sh := f.drive("SCSI", 0, 3, `C:\ClusterStorage\Volume1\shared.vhds`, 1<<20)
	f.drives = append(f.drives, pt, sh)
	o := &opener{}
	c, _ := client(f, o)
	m, err := c.Inventory(context.Background(), vmID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Firmware != "uefi" || len(m.Disks) != 2 || m.Disks[0].Name != "Hard disk SCSI 0:1" || !m.Disks[0].Boot {
		t.Fatalf("machine %+v", m)
	}
	notes := strings.Join(m.Notes, "\n")
	for _, want := range []string{"Secure Boot is on", "pass-through physical disk 3", "shared virtual disk", "SCSI 0:3"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	// A session reads neither of them.
	s, err := c.Open(context.Background(), vmID, Options{Job: "j1"})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	for _, p := range o.opened {
		if strings.Contains(p, "shared") || p == "" {
			t.Fatalf("opened %q", p)
		}
	}
	if len(o.opened) != 2 {
		t.Fatalf("opened %v", o.opened)
	}
}

func TestRunningVMReadsParentAndRemovesOnlyItsCheckpoint(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.checkpoints = []map[string]interface{}{{"id": "bbbbbbbb-0000-0000-0000-000000000001", "name": "before patch", "type": "Standard"}}
	o := &opener{}
	c, tl := client(f, o)
	s, err := c.Open(context.Background(), vmID, Options{Job: "job7", Trace: tl.With("job7", 3)})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Running || !strings.HasPrefix(s.CheckpointName, "hcimig-job7-") || s.CheckpointID == "" {
		t.Fatalf("session %+v", s)
	}
	// The files read are the ones from before the checkpoint (the parents).
	want := []string{`D:\VMs\erp-hv\data-boot.vhdx`, `D:\VMs\erp-hv\data.vhdx`}
	if strings.Join(o.opened, " ") != strings.Join(want, " ") {
		t.Fatalf("opened %v, want %v", o.opened, want)
	}
	if s.Disks[0].Info().Name != "Hard disk SCSI 0:1" || !s.Disks[0].Info().Boot {
		t.Fatalf("boot disk first: %+v", s.Disks[0].Info())
	}
	buf := make([]byte, 64)
	if _, err := s.Disks[0].ReadAt(buf, 0); err != nil || !bytes.HasPrefix(buf, []byte(want[0])) {
		t.Fatalf("read %q %v", buf, err)
	}
	if !strings.Contains(strings.Join(s.Machine.Notes, "\n"), "production checkpoint") {
		t.Errorf("notes %v", s.Machine.Notes)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 1 || f.removed[0] != s.CheckpointID {
		t.Fatalf("removed %v, want only %s", f.removed, s.CheckpointID)
	}
	if len(f.checkpoints) != 1 || f.checkpoints[0]["name"] != "before patch" {
		t.Fatalf("the user's checkpoint was touched: %v", f.checkpoints)
	}
	for _, d := range f.drives {
		if strings.HasSuffix(d["path"].(string), ".avhdx") {
			t.Fatalf("not merged: %v", d["path"])
		}
	}
	if _, err := s.Disks[0].ReadAt(buf, 0); err != ErrClosed {
		t.Fatalf("read after close: %v", err)
	}
	for _, d := range o.disks {
		if !d.closed {
			t.Fatalf("%s left open", d.path)
		}
	}
	// The trail has the PowerShell calls (names, no scripts) and the read statistics.
	var calls, stats int
	for _, e := range tl.Recent(200) {
		if e.Step == "api.hyperv" {
			calls++
			if strings.Contains(e.Msg, "ConvertTo-Json") || strings.Contains(e.Msg, "$vm") {
				t.Errorf("script in the trail: %s", e.Msg)
			}
		}
		if e.Step == "hyperv.read" {
			stats++
		}
	}
	if calls < 4 || stats != 1 {
		t.Fatalf("%d PowerShell events, %d read statistics", calls, stats)
	}
	if s.Close() != nil || len(f.removed) != 1 {
		t.Fatal("second Close did something")
	}
}

func TestCheckpointRemovedAfterError(t *testing.T) {
	f := newFake(t, 1, "Running")
	o := &opener{fail: errors.New("the file is locked")}
	c, _ := client(f, o)
	if _, err := c.Open(context.Background(), vmID, Options{Job: "j"}); err == nil || !strings.Contains(err.Error(), "the file is locked") {
		t.Fatalf("err %v", err)
	}
	if len(f.removed) != 1 || len(f.checkpoints) != 0 {
		t.Fatalf("removed %v, left %v", f.removed, f.checkpoints)
	}
}

func TestCheckpointRemovedAfterCancellation(t *testing.T) {
	// The pass is cancelled while Checkpoint-VM runs: its answer is lost,
	// but the checkpoint exists. Close finds it by its unique name.
	f := newFake(t, 2, "Running")
	ctx, cancel := context.WithCancel(context.Background())
	var lost bool
	f.onOp = func(op string) {
		if op == "checkpoint" {
			cancel()
		}
	}
	c, _ := client(f, &opener{})
	c.cfg.Runner = RunnerFunc(func(cx context.Context, op, script string) ([]byte, error) {
		out, err := f.Run(cx, op, script)
		if op == "checkpoint" {
			lost = true
			return nil, cx.Err()
		}
		return out, err
	})
	if _, err := c.Open(ctx, vmID, Options{Job: "j"}); err == nil {
		t.Fatal("open succeeded")
	}
	if !lost || len(f.removed) != 1 || len(f.checkpoints) != 0 {
		t.Fatalf("removed %v, left %v (ops %s)", f.removed, f.checkpoints, f.opList())
	}
}

func TestStoppedVMNoCheckpoint(t *testing.T) {
	f := newFake(t, 1, "Off")
	o := &opener{}
	c, _ := client(f, o)
	s, err := c.Open(context.Background(), vmID, Options{Job: "j"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Running || s.CheckpointName != "" || o.opened[0] != `D:\VMs\erp-hv\boot.vhdx` {
		t.Fatalf("session %+v, opened %v", s, o.opened)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.opList(), "checkpoint") {
		t.Fatalf("ops %s", f.opList())
	}

	// Started while it was read: the pass is not consistent.
	s, err = c.Open(context.Background(), vmID, Options{Job: "j"})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.state = "Running"
	f.mu.Unlock()
	if err := s.Close(); !errors.Is(err, ErrStartedDuringRead) {
		t.Fatalf("close: %v", err)
	}
}

func TestLeftoverCleanupOnlyThisJob(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.checkpoints = []map[string]interface{}{
		{"id": "cccccccc-0000-0000-0000-000000000001", "name": "hcimig-job7-20261130T010203Z"},
		{"id": "cccccccc-0000-0000-0000-000000000002", "name": "hcimig-job8-20261130T010203Z"},
		{"id": "cccccccc-0000-0000-0000-000000000003", "name": "hcimig"},
		{"id": "cccccccc-0000-0000-0000-000000000004", "name": "nightly backup"},
	}
	c, _ := client(f, &opener{})
	s, err := c.Open(context.Background(), vmID, Options{Job: "job7"})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if strings.Join(f.removed, " ") != "cccccccc-0000-0000-0000-000000000001 "+s.CheckpointID {
		t.Fatalf("removed %v", f.removed)
	}
	if len(f.checkpoints) != 3 {
		t.Fatalf("left %v", f.checkpoints)
	}
	if !strings.Contains(strings.Join(s.Machine.Notes, "\n"), "hcimig-job8-") {
		t.Fatalf("other job's leftover not mentioned: %v", s.Machine.Notes)
	}
}

func TestCheckpointsDisabledAndFallbackWarning(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.vm["checkpoint_type"] = "Disabled"
	c, _ := client(f, &opener{})
	if _, err := c.Open(context.Background(), vmID, Options{}); err == nil || !strings.Contains(err.Error(), "checkpoints are turned off") {
		t.Fatalf("err %v", err)
	}
	f.vm["checkpoint_type"] = "Production"
	f.cpWarnings = []string{"Production checkpoint failed; a standard checkpoint was created instead."}
	s, err := c.Open(context.Background(), vmID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !strings.Contains(strings.Join(s.Notes, "\n"), "fell back to a standard checkpoint") {
		t.Fatalf("notes %v", s.Notes)
	}
}

func TestMalformedAndPartialAnswers(t *testing.T) {
	f := newFake(t, 1, "Off")
	c, _ := client(f, &opener{})
	// One VM as an object instead of a list, numbers as strings, fields missing,
	// a warning line before the JSON.
	f.listRaw = "WARNING: something\r\n" + `{"host":"HV01","vms":{"id":"` + vmID + `","name":"solo","state":"Off","cpus":"2","memory":null,"notes":"passthrough"}}`
	_, vms, err := c.ListVMs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 1 || vms[0].Name != "solo" || vms[0].CPUs != 2 || vms[0].MemoryMB != 0 || len(vms[0].Notes) != 1 {
		t.Fatalf("vms %+v", vms)
	}
	for _, bad := range []string{"", "not json", `{"vms":[{"id":`} {
		f.listRaw = bad
		if bad == "" {
			f.listRaw = " "
		}
		if _, _, err := c.ListVMs(context.Background()); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// An inventory with almost nothing in it still gives a machine.
	c.cfg.Runner = RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		return []byte(`{"id":"` + vmID + `","name":"bare","disks":{"ct":"IDE","cn":0,"cl":0,"path":"D:\\b.vhdx","disknum":null,"size":"1048576"},"nics":null,"checkpoints":null}`), nil
	})
	m, err := c.Inventory(context.Background(), vmID)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Disks) != 1 || m.Disks[0].Size != 1<<20 || !m.Disks[0].Boot || m.Firmware != "bios" {
		t.Fatalf("machine %+v", m)
	}
	// Ids are checked before they go into a script.
	if _, err := c.Inventory(context.Background(), "x'; Remove-VM *"); err == nil {
		t.Fatal("non-id accepted")
	}
}

func TestFindAndScripts(t *testing.T) {
	f := newFake(t, 1, "Off")
	c, _ := client(f, &opener{})
	v, err := c.Find(context.Background(), "ERP-HV")
	if err != nil || v.ID != vmID {
		t.Fatalf("%+v %v", v, err)
	}
	if _, err := c.Find(context.Background(), "nope"); err == nil {
		t.Fatal("unknown VM found")
	}
	for _, s := range []string{scriptList(), scriptInventory(vmID), scriptCheckpoint(vmID, "hcimig-x-1"), scriptRemove(vmID, vmID), scriptStatus(vmID), scriptShutdown(vmID), scriptStart(vmID), scriptDisconnect(vmID)} {
		if strings.Count(s, "{") != strings.Count(s, "}") || strings.Count(s, "(") != strings.Count(s, ")") {
			t.Errorf("unbalanced script:\n%s", s)
		}
		if !strings.Contains(s, "Out-Json") {
			t.Errorf("script without JSON output")
		}
	}
	if got := strings.Join(cmdletsOf(scriptCheckpoint(vmID, "n")), ","); !strings.Contains(got, "Checkpoint-VM") || !strings.Contains(got, "Get-VHD") {
		t.Fatalf("cmdlets %s", got)
	}
	if EncodeCommand("ab") != "YQBiAA==" {
		t.Fatal(EncodeCommand("ab"))
	}
	if err := c.Shutdown(context.Background(), vmID); err != nil {
		t.Fatal(err)
	}
	// The way back for a source that was shut down before a final copy
	// whose cutover did not happen: off is seen, the VM is started, and
	// the start script touches nothing but a VM that is off.
	if off, err := c.IsOff(context.Background(), vmID); err != nil || !off {
		t.Fatalf("off after the shutdown: %v %v", off, err)
	}
	if err := c.Start(context.Background(), vmID); err != nil {
		t.Fatal(err)
	}
	if off, err := c.IsOff(context.Background(), vmID); err != nil || off {
		t.Fatalf("off after the start: %v %v", off, err)
	}
	if err := c.Start(context.Background(), vmID); err != nil {
		t.Fatalf("starting a VM that runs: %v", err)
	}
	ss := scriptStart(vmID)
	if !strings.Contains(ss, "-eq 'Off'){ Start-VM -VM $vm }") || strings.Contains(ss, "Stop-VM") || strings.Contains(ss, "Remove-") {
		t.Fatalf("start script:\n%s", ss)
	}
	if got := strings.Join(cmdletsOf(ss), ","); !strings.Contains(got, "Start-VM") {
		t.Fatalf("cmdlets %s", got)
	}
	if got := strings.Join(cmdletsOf(scriptShutdown(vmID)), ","); !strings.Contains(got, "Stop-VM") {
		t.Fatalf("cmdlets %s", got)
	}
	// Taking a VM off the network: where each adapter was is read and
	// written into the notes before anything is disconnected, and only
	// adapters, never the VM's power, are touched.
	ds := scriptDisconnect(vmID)
	if strings.Index(ds, "Set-VM -VM $vm -Notes") > strings.Index(ds, "Disconnect-VMNetworkAdapter -VMNetworkAdapter") || strings.Contains(ds, "Stop-VM") || strings.Contains(ds, "Remove-") {
		t.Fatalf("disconnect script:\n%s", ds)
	}
	if got := strings.Join(cmdletsOf(ds), ","); !strings.Contains(got, "Disconnect-VMNetworkAdapter") || !strings.Contains(got, "Set-VM") {
		t.Fatalf("cmdlets %s", got)
	}
	was, noted, err := c.DisconnectNICs(context.Background(), vmID)
	if err != nil || !noted || len(was) != 1 || was[0].String() != `Network Adapter was on virtual switch "Prod vSwitch" VLAN 120` {
		t.Fatalf("%v %v %v", was, noted, err)
	}
}

// The pass after a merge that failed (the lab, 2026-12-07): the disk is on
// the differencing file the failed merge left. The checkpoint makes Hyper-V
// merge that file, so the new file's parent is the disk's own file while
// the checkpoint's list, read in the same moment, still names the leftover.
// The list is read again and the disk's own file is read; the pass does not
// fail. At the end the disk is on its own file, not on the leftover it was
// on before: that is merged, not "still merging".
func TestCheckpointDuringAMergeOfALeftoverFile(t *testing.T) {
	const left, base = `D:\VMs\erp-hv\data_left.avhdx`, `D:\VMs\erp-hv\data.vhdx`
	f := newFake(t, 2, "Running")
	f.drives[0]["path"], f.drives[0]["parent"] = left, base
	f.leftover = map[string]string{left: base}
	f.staleCP = 2
	o := &opener{}
	c, tl := client(f, o)
	t0 := time.Now()
	s, err := c.Open(context.Background(), vmID, Options{Job: "job7", Trace: tl.With("job7", 4)})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(o.opened, " "); !strings.Contains(got, base) || strings.Contains(got, left) {
		t.Fatalf("opened %v", o.opened)
	}
	if ops := f.opList(); !strings.Contains(ops, "status-disks") {
		t.Fatalf("the list was not read again: %s", ops)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 10*time.Second {
		t.Fatalf("waited %s for a file that was merged away", d)
	}
	if p := f.drives[0]["path"].(string); p != base {
		t.Fatalf("the disk ends on %s", p)
	}

	// Hyper-V's two accounts never agree: the pass stops and reads neither.
	f2 := newFake(t, 2, "Running")
	f2.drives[0]["path"], f2.drives[0]["parent"] = left, base
	f2.leftover = map[string]string{left: base}
	f2.staleCP = 1 << 30
	old := chainWait
	chainWait = 50 * time.Millisecond
	defer func() { chainWait = old }()
	o2 := &opener{}
	c2, _ := client(f2, o2)
	if _, err := c2.Open(context.Background(), vmID, Options{Job: "job8"}); err == nil || !strings.Contains(err.Error(), "not reading either") || len(o2.opened) != 0 {
		t.Fatalf("err %v, opened %v", err, o2.opened)
	}
}
