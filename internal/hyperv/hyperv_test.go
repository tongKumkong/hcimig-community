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

	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// fakeHV imitates one Hyper-V host with one VM through the Runner: it keeps
// the VM's drives and checkpoints and changes them the way the cmdlets are
// documented to (Checkpoint-VM gives each disk a new .avhdx whose parent is
// the old file; Remove-VMSnapshot merges it back after a while).
type fakeHV struct {
	mu             sync.Mutex
	reconnects     []string               // the reconnect scripts, as sent
	reconnectFails string                 // one adapter the reconnect could not connect
	disconnect     map[string]interface{} // the answer for "disconnect"; nil: one adapter, disconnected
	t              *testing.T
	vm             map[string]interface{} // inventory fields other than disks/checkpoints
	state          string
	drives         []map[string]interface{}
	checkpoints    []map[string]interface{}
	ops            []string
	removed        []string
	mergePolls     int // status calls before a removed checkpoint is merged
	pending        map[string]int
	parentOf       map[string]string
	nextID         int
	fail           map[string]error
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
	// merged: differencing files Hyper-V merged away (not on the host).
	merged map[string]bool
	busy   []string      // what Hyper-V is doing with the VM (OperationalStatus)
	guests []interface{} // what the guests say of their systems (guest.go)
	// atRest: Hyper-V is not at the files that are still to be merged: that
	// merge failed.
	atRest bool
	// late: a shutdown fails so, after the guest was asked. load: the answer for
	// "load".
	late string
	load map[string]interface{}
}

// merging: Hyper-V merges a removed checkpoint's files. f.mu held.
func (f *fakeHV) merging() bool { return len(f.pending) > 0 && !f.atRest }

// doing is the VM's OperationalStatus. f.mu held.
func (f *fakeHV) doing() []string {
	if f.merging() {
		return append([]string{"2", "32772", "Ok", "MergingDisks"}, f.busy...)
	}
	return f.busy
}

// mergesEnd: every merge that goes on is over at the next look.
func (f *fakeHV) mergesEnd() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mergePolls = 2
	for id := range f.pending {
		f.pending[id] = 0
	}
}

const vmID = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"

func newFake(t *testing.T, gen int, state string) *fakeHV {
	f := &fakeHV{t: t, state: state, pending: map[string]int{}, parentOf: map[string]string{}, fail: map[string]error{}, mergePolls: 2,
		vm: map[string]interface{}{"id": vmID, "name": "erp-hv", "generation": gen, "cpus": 4, "memory": int64(8 << 30), "dynamic_memory": false,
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
	reFilesP   = regexp.MustCompile(`\$p = @\(([^)]*)\)`)
)

// ownCheckpoints is what ownCheckpointsPS lists. f.mu held.
func (f *fakeHV) ownCheckpoints() []interface{} {
	cps := []interface{}{}
	for _, c := range f.checkpoints {
		if c["type"] != "Recovery" && !strings.HasPrefix(c["name"].(string), "hcimig-") {
			continue
		}
		x := map[string]interface{}{"vm": strings.ToUpper(vmID), "vm_name": "erp-hv", "bytes": int64(12 << 30)}
		for k, v := range c {
			x[k] = v
		}
		cps = append(cps, x)
	}
	return cps
}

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
	one := reVMID.FindStringSubmatch(script)
	if one != nil && one[1] != vmID && op != "list" {
		return nil, fmt.Errorf("Hyper-V was unable to find a virtual machine with id %s", one[1])
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out interface{}
	switch op {
	case "list":
		if f.listRaw != "" {
			return []byte(f.listRaw), nil
		}
		vms := []interface{}{
			map[string]interface{}{"id": vmID, "name": "erp-hv", "state": f.state, "generation": f.vm["generation"], "cpus": 4, "memory": int64(8 << 30), "disks": len(f.drives), "disk_bytes": 6 << 20, "checkpoints": len(f.checkpoints)},
			map[string]interface{}{"id": "11111111-2222-3333-4444-555555555555", "name": "other", "state": "Off"},
		}
		if one != nil { // that VM alone: an empty list where this host has none with that id
			vms = vms[:1]
			if one[1] != vmID {
				vms = nil
			}
		}
		out = map[string]interface{}{"host": "HV01", "os": "Windows Server 2019", "vms": vms, "guests": f.guests}
	case "inventory":
		v := map[string]interface{}{}
		for k, x := range f.vm {
			v[k] = x
		}
		v["state"], v["disks"], v["checkpoints"], v["guests"], v["ops"] = f.state, f.drives, f.checkpoints, f.guests, f.doing()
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
		if f.merging() {
			status = "Merging disks (40%)"
		}
		out = map[string]interface{}{"state": f.state, "status": status, "ops": f.doing(), "drives": f.drives, "checkpoints": f.checkpoints}
	case "left-checkpoints":
		out = map[string]interface{}{"checkpoints": f.ownCheckpoints()}
	case "files-exist":
		var ex []string
		for _, q := range strings.Split(reFilesP.FindStringSubmatch(script)[1], ",") {
			if f.merged[strings.Trim(q, "'")] {
				ex = append(ex, "no")
			} else {
				ex = append(ex, "yes")
			}
		}
		out = map[string]interface{}{"exists": ex}
	case "shutdown":
		if f.late != "" {
			out = map[string]interface{}{"state": f.state, "late": f.late}
			break
		}
		f.state = "Off"
		out = map[string]interface{}{"state": "Off"}
	case "stays-off":
		out = map[string]interface{}{"state": f.state, "auto": "nothing"}
	case "works-again":
		out = map[string]interface{}{"state": f.state, "auto_error": "access denied"}
	case "turn-off":
		out = map[string]interface{}{"state": "Off", "cut": f.state != "Off"}
		f.state = "Off"
	case "load":
		out = f.load
	case "start":
		if f.state == "Off" {
			f.state = "Running"
		}
		out = map[string]interface{}{"state": f.state}
	case "disconnect":
		// One adapter: ConvertTo-Json gives the list of one as a list (@()).
		out = map[string]interface{}{"noted": true, "was": []map[string]string{{"id": `Microsoft:` + vmID + `\A1B2`, "name": "Network Adapter", "switch": "Prod vSwitch", "mac": "00155D010203", "vlan": "120"}}, "failed": ""}
		if f.disconnect != nil {
			out = f.disconnect
		}
	case "reconnect":
		f.reconnects = append(f.reconnects, script)
		if f.reconnectFails != "" {
			out = map[string]interface{}{"done": []string{}, "failed": []string{f.reconnectFails}, "noted": false}
		} else {
			out = map[string]interface{}{"done": []string{`Network Adapter on virtual switch "Prod vSwitch"`}, "failed": []string{}, "noted": true}
		}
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
	files  []string // the chain it is read from; nil: path alone
}

func (m *memDisk) Chain() []string { return m.files }

func (m *memDisk) Size() int64  { return m.Reader.Size() }
func (m *memDisk) Close() error { m.closed = true; return nil }

// All adapters of a VM come off its network, or none: what Hyper-V refused is an
// error with the adapter's name, and only those that could not be connected
// again are returned, for whoever connects them later.
func TestAdapterThatCannotBeDisconnected(t *testing.T) {
	f := newFake(t, 2, "Running")
	c, _ := client(f, &opener{})
	off := []map[string]string{{"id": `Microsoft:` + vmID + `\A1B2`, "name": "LAN", "switch": "Prod vSwitch", "mac": "00155D010203", "vlan": "120"}}
	for _, k := range []struct {
		was   []map[string]string
		noted bool
		now   string
	}{
		{nil, false, "Every adapter is as it was before"},
		{nil, true, "Every adapter is as it was before; only hcimig's line in the VM's notes, which calls them disconnected, could not be taken out"},
		{off, true, "Look at the VM's adapters in Hyper-V Manager"},
	} {
		f.disconnect = map[string]interface{}{"was": k.was, "noted": k.noted, "failed": "DMZ (00155D010204): Access denied.\r\n"}
		was, noted, err := c.DisconnectNICs(context.Background(), vmID)
		if err == nil || err.Error() != "hyperv: a network adapter could not be disconnected: DMZ (00155D010204): Access denied. "+k.now || noted != k.noted || len(was) != len(k.was) {
			t.Errorf("%v %v %v, want %q", was, noted, err, k.now)
		}
		if len(was) > 0 && (was[0].ID != off[0]["id"] || was[0].Switch != "Prod vSwitch") {
			t.Errorf("not enough to connect it again: %+v", was[0])
		}
	}
	// The script: after a refusal what came off is connected again, and only
	// then the line goes out of the notes, or names those that are still off.
	s, at := scriptDisconnect(vmID), 0
	for _, w := range []string{"Set-VM -VM $vm -Notes ($old + $line)", "try { Disconnect-VMNetworkAdapter -VMNetworkAdapter $n; $came += $id } catch {", "$failed = [string]$n.Name", "-not $x.SwitchName){ $came += $id }", "break", "$came -notcontains $w.id", "Connect-VMNetworkAdapter -VMNetworkAdapter $n -SwitchName $w.switch", "$off += $w", "$now = @(Get-Line $off)", "if($_ -eq $line){ $now } else { $_ }", "$noted = $off.Count -gt 0", "failed=$failed"} {
		i := strings.Index(s[at:], w)
		if i < 0 {
			t.Fatalf("%q is missing, or in the wrong place:\n%s", w, s)
		}
		at += i
	}
	if strings.Count(s, "{") != strings.Count(s, "}") || strings.Count(s, "(") != strings.Count(s, ")") {
		t.Fatalf("unbalanced:\n%s", s)
	}
}

// probedDisk is one whose file can be read past the host's cache.
type probedDisk struct {
	memDisk
	probed int
}

func (d *probedDisk) ProbeRead(int64) (time.Duration, error) {
	d.probed++
	return time.Millisecond, nil
}

// The pace of a copy asks the disk how long a VM beside it waits before it
// reads anything, begins with one small read, and takes the VMs to be at work.
func TestACopyBeginsGentlyBesideTheVMs(t *testing.T) {
	const size = 1 << 20
	vd := &probedDisk{memDisk: memDisk{Reader: bytes.NewReader(make([]byte, size))}}
	d := &Disk{vd: vd}
	if l, ok := d.DiskLoad(); ok {
		t.Errorf("the host's count is taken for that of the storage: %+v", l)
	}
	p := transfer.NewReadPace(transfer.PaceConfig{Disk: d, Size: size, Yield: true})
	n := p.Begin(0)
	p.End(n, time.Millisecond)
	p.Close()
	if n != 128<<10 || vd.probed < 5 {
		t.Errorf("the first read asks for %d bytes, after %d small ones", n, vd.probed)
	}
	// A file without such reads is copied all the same.
	p = transfer.NewReadPace(transfer.PaceConfig{Disk: &Disk{vd: &vd.memDisk}, Size: size, Yield: true})
	p.End(p.Begin(0), time.Millisecond)
	p.Close()
}

type opener struct {
	mu     sync.Mutex
	opened []string
	disks  []*memDisk
	fail   error
	// system: "windows" or "linux" puts one partition with an NTFS or an
	// ext4 file system on each disk (what ProbeSystem looks at).
	system string
	chain  func(path string) []string // the files a disk is read from
}

// withSystem writes an MBR with one partition at sector 64 and the start
// of the file system of system there.
func withSystem(b []byte, system string) {
	const at = 64 * 512
	if system == "" || len(b) < at+2048 {
		return
	}
	for i := range b[:at+2048] {
		b[i] = 0
	}
	e := b[446:]
	e[4] = 0x83
	if system == "windows" {
		e[4] = 0x07
		copy(b[at+3:], "NTFS    ")
	} else {
		b[at+1024+56], b[at+1024+57] = 0x53, 0xef
	}
	e[8] = 64
	e[12] = 0xff
	b[510], b[511] = 0x55, 0xaa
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
	withSystem(b, o.system)
	d := &memDisk{Reader: bytes.NewReader(b), path: p}
	if o.chain != nil {
		d.files = o.chain(p)
	}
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
	if m.NICs[0].Seat != "" || m.NICs[0].Seen != nil {
		t.Fatalf("a host that says no id of the card: %+v", m.NICs)
	}
	// Its id on the bus inside, and what the integration services saw on it.
	n := f.vm["nics"].([]interface{})[0].(map[string]interface{})
	n["bus"], n["ips"] = "{FE622D97-E3D1-4006-B626-F15D7BECCD7A}", []interface{}{"192.0.2.10", "fe80::215:5dff:fe0a:b0c"}
	if m, _ = c.Inventory(context.Background(), vmID); m.NICs[0].Seat != "vmbus:{fe622d97-e3d1-4006-b626-f15d7beccd7a}" || strings.Join(m.NICs[0].Seen, " ") != "192.0.2.10" {
		t.Fatalf("seat and addresses: %+v", m.NICs)
	}
	n["bus"] = "no id"
	if m, _ = c.Inventory(context.Background(), vmID); m.NICs[0].Seat != "" {
		t.Fatalf("a word that is no id: %+v", m.NICs)
	}
}

// The VM's virtual TPM (Get-VMSecurity): 2.0 when on, none when off or for
// generation 1, not known when the host could not say.
func TestInventoryTPM(t *testing.T) {
	for _, c := range []struct {
		gen  int
		tpm  interface{}
		want string
	}{{2, "on", "2.0"}, {2, "off", "none"}, {2, "", ""}, {2, nil, ""}, {1, "", "none"}} {
		f := newFake(t, c.gen, "Off")
		if c.tpm != nil {
			f.vm["tpm"] = c.tpm
		}
		cl, _ := client(f, &opener{})
		m, err := cl.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		if m.TPM != c.want {
			t.Errorf("generation %d, tpm %v: %q, want %q", c.gen, c.tpm, m.TPM, c.want)
		}
	}
	if s := scriptInventory(vmID); !strings.Contains(s, "Get-VMSecurity -VM $vm -ErrorAction Stop") || !strings.Contains(s, "tpm=$tpm") {
		t.Fatalf("the inventory script does not ask for the TPM:\n%s", s)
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

// A database server that boots from a VHDX and has its data on a SAN behind a
// virtual Fibre Channel adapter: Hyper-V does not list those disks, so nothing
// said that they are not copied, and drive D: was missing after the cutover.
func TestDisksBehindAVirtualFibreChannelAdapterAreSaid(t *testing.T) {
	f := newFake(t, 2, "Off")
	c, _ := client(f, &opener{})
	notes := func() string {
		m, err := c.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(m.Notes, "\n")
	}
	if n := notes(); strings.Contains(n, "Fibre Channel") {
		t.Fatal(n)
	}
	f.vm["fc"] = true
	if n := notes(); !strings.Contains(n, "virtual Fibre Channel adapter") || !strings.Contains(n, "are not copied") || !strings.Contains(n, "agent inside it") {
		t.Fatal(n)
	}
	f.listRaw = `{"host":"HV01","vms":[{"id":"` + vmID + `","name":"erp-hv","state":"Off","notes":["fc"]}]}`
	_, vms, err := c.ListVMs(context.Background())
	if err != nil || len(vms) != 1 || len(vms[0].Notes) != 1 || !strings.Contains(vms[0].Notes[0], "virtual Fibre Channel adapter") {
		t.Fatalf("%v %+v", err, vms)
	}
	for _, s := range []string{scriptList(), scriptInventory(vmID)} {
		if !strings.Contains(s, "Get-VMFibreChannelHba -VM $vm") {
			t.Fatalf("not asked:\n%s", s)
		}
	}
}

// A VM set to "always start" starts with its host also when it was off, so the
// old server came back beside the new one at the host's next restart. A
// shutdown takes that away, never without the line in the VM's notes that says
// what it was, and a start gives it back.
func TestAutomaticStartGoesWithTheShutdown(t *testing.T) {
	sd, st := scriptShutdown(vmID), scriptStart(vmID)
	if strings.Count(sd, "Set-VM ") != 1 || !strings.Contains(sd, "Set-VM -VM $vm -AutomaticStartAction Nothing -Notes ($old + $line)") ||
		!strings.Contains(sd, "[string]$vm.State -eq 'Off' -and [string]$vm.AutomaticStartAction -eq 'Start'") || strings.Index(sd, "Stop-VM") > strings.Index(sd, "Set-VM") {
		t.Fatalf("shutdown script:\n%s", sd)
	}
	if strings.Index(st, "-AutomaticStartAction Start") > strings.Index(st, "Start-VM -VM") || !strings.Contains(st, "-notlike 'hcimig *"+autoStartMark+"*'") || !strings.Contains(sd, autoStartMark) {
		t.Fatalf("start script:\n%s", st)
	}
	// The same alone, for a VM that went off later, and for one that somebody else
	// started: neither touches its power.
	so, wa := scriptStaysOff(vmID), scriptWorksAgain(vmID)
	if !strings.Contains(so, psAutoOff) || !strings.Contains(sd, psAutoOff) || !strings.Contains(wa, "-ne 'Off'){\n"+psAutoBack) || !strings.Contains(st, "-eq 'Off'){\n"+psAutoBack) ||
		strings.Contains(so+wa, "Stop-VM") || strings.Contains(so+wa, "Start-VM") {
		t.Fatalf("scripts:\n%s\n%s", so, wa)
	}
	f := newFake(t, 2, "Off")
	c, _ := client(f, &opener{})
	for _, x := range []struct {
		do   func(context.Context, string) (AutoStart, error)
		want AutoStart
	}{{c.StaysOff, AutoStart{Changed: true}}, {c.WorksAgain, AutoStart{Err: "access denied"}}} {
		if got, err := x.do(context.Background(), vmID); err != nil || got != x.want {
			t.Errorf("%+v, %v; want %+v", got, err, x.want)
		}
		if _, err := x.do(context.Background(), "no id"); err == nil {
			t.Error("not a VM id")
		}
	}
	notes := func() string {
		m, err := c.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(m.Notes, "\n")
	}
	f.vm["auto_start"] = "StartIfRunning"
	if n := notes(); strings.Contains(n, "starts with its host") || strings.Contains(n, "ShutdownAction") {
		t.Fatal(n)
	}
	f.vm["auto_start"], f.vm["clustered"], f.vm["cluster_restarts"] = "Start", true, true
	if n := notes(); !strings.Contains(n, "starts with its host also when it was off") || !strings.Contains(n, "ShutdownAction is 1") {
		t.Fatal(n)
	}
}

// A VM that Hyper-V Replica copies to another host has a second copy, and its new VM will
// not. The one that is that copy has none.
func TestAVMWithAReplicaHasASecondCopy(t *testing.T) {
	f := newFake(t, 2, "Running")
	c, _ := client(f, &opener{})
	for _, x := range [][3]string{{"Disabled", "None", ""}, {"Replicating", "Primary", "Hyper-V Replica"}, {"Replicating", "", "Hyper-V Replica"}, {"Replicating", "Replica", ""}} {
		f.vm["replication"], f.vm["replica_mode"] = x[0], x[1]
		m, err := c.Inventory(context.Background(), vmID)
		if err != nil || m.SecondCopy != x[2] || strings.Contains(strings.Join(m.Notes, "\n"), replicaCopy) != (x[1] == "Replica") {
			t.Errorf("%v: %+v %v", x, m, err)
		}
		f.listRaw = `{"host":"HV01","os":"","vms":[{"id":"` + vmID + `","name":"erp-hv","state":"Off","replication":"` + x[0] + `","replica_mode":"` + x[1] + `"}]}`
		if _, vms, err := c.ListVMs(context.Background()); err != nil || len(vms) != 1 || strings.Contains(strings.Join(vms[0].Notes, "\n"), replicaCopy) != (x[1] == "Replica") {
			t.Errorf("%v in the list: %+v %v", x, vms, err)
		}
	}
}

// The guest is asked through one integration service. Where that is off, or nobody
// answers it, a person is told before the cutover; an answer it gives in another
// way ("" of a VM that is off, a state nobody knows) says nothing.
func TestWhetherAGuestCanBeAskedToShutDown(t *testing.T) {
	f := newFake(t, 2, "Running")
	c, _ := client(f, &opener{})
	for says, want := range map[string]bool{"Ok": false, "off": true, "NoContact": true, "LostCommunication": true, "": false, "Degraded": false} {
		f.vm["shutdown_service"] = says
		m, err := c.Inventory(context.Background(), vmID)
		if err != nil || (m.ShutdownNeeds != "") != want || want && m.ShutdownNeeds != `integration service "Operating system shutdown"` {
			t.Errorf("%q: %q, %v", says, m.ShutdownNeeds, err)
		}
	}
}

// Hyper-V says in seconds that it cannot ask a guest: that one runs on, and may be
// copied. A shutdown that fails later was given to it.
func TestWhetherAGuestWasAskedToShutDown(t *testing.T) {
	f := newFake(t, 2, "Running")
	c, _ := client(f, &opener{})
	f.fail["shutdown"] = errors.New("the integration service is not running")
	if _, err := c.Shutdown(context.Background(), vmID); !errors.As(err, new(platform.NotAsked)) || !strings.Contains(err.Error(), "integration service") {
		t.Fatalf("it was not asked: %v", err)
	}
	delete(f.fail, "shutdown")
	f.late = "the VM did not shut down"
	if _, err := c.Shutdown(context.Background(), vmID); err == nil || errors.As(err, new(platform.NotAsked)) || !strings.Contains(err.Error(), "still Running after the shutdown request (the VM did not shut down)") {
		t.Fatalf("it was asked: %v", err)
	}
	if s := scriptShutdown(vmID); !strings.Contains(s, "catch { if($t.Elapsed.TotalSeconds -lt 60){ throw }; $late") {
		t.Fatalf("shutdown script:\n%s", s)
	}
	// Its power is cut on a person's order only, and one that went off by itself in
	// that moment was not cut.
	for _, was := range []bool{true, false} {
		if cut, err := c.CutPower(context.Background(), vmID); cut != was || err != nil {
			t.Fatalf("cut %v, %v", cut, err)
		}
	}
	if s := scriptShutdown(vmID); strings.Contains(s, "-TurnOff") {
		t.Fatalf("shutdown script:\n%s", s)
	}
}

// The count of writes only goes up: the second look says how many there are in a
// second. A host without that counter shows the processors alone.
func TestLoadOfAVM(t *testing.T) {
	f := newFake(t, 2, "Running")
	c, _ := client(f, &opener{})
	look := func(answer map[string]interface{}) platform.Load {
		f.load = answer
		l, err := c.Load(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if l := look(map[string]interface{}{"cpus": 4, "usage": 25.0, "wrote": 1000.0}); l != (platform.Load{CPUs: 1, Of: 4, Writes: -1}) {
		t.Fatalf("%+v", l)
	}
	time.Sleep(20 * time.Millisecond)
	if l := look(map[string]interface{}{"cpus": 4, "usage": 0.0, "wrote": 1100.0}); l.CPUs != 0 || l.Writes <= 0 || l.Writes > 5000 {
		t.Fatalf("%+v", l)
	}
	if l := look(map[string]interface{}{"cpus": 4, "usage": 0.0, "wrote": 10.0}); l.Writes != -1 { // counted anew
		t.Fatalf("%+v", l)
	}
	if l := look(map[string]interface{}{"cpus": 4, "usage": 0.0, "wrote": nil}); l != (platform.Load{CPUs: 0, Of: 4, Writes: -1}) {
		t.Fatalf("%+v", l)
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

// The host lost its power in the middle of a copy and came back without the
// volume of the VM's disks: the checkpoint of that copy cannot be removed, and
// Hyper-V speaks of a "VHD tree" (a real host, 2026-12-26). The person has to
// read which file is missing and what to do.
func TestLeftoverWhenTheDiskFileIsNotThere(t *testing.T) {
	f := newFake(t, 2, "Off")
	f.checkpoints = []map[string]interface{}{{"id": "cccccccc-0000-0000-0000-000000000001", "name": "hcimig-job7-20261130T010203Z"}}
	f.drives[1]["exists"] = false
	hv := "Cannot delete checkpoint: The system cannot find the path specified. (0x80070003)."
	f.fail["remove-checkpoint"] = errors.New(hv)
	c, _ := client(f, &opener{})
	_, err := c.Open(context.Background(), vmID, Options{Job: "job7"})
	if err == nil {
		t.Fatal("no error")
	}
	for _, w := range []string{`cannot open D:\VMs\erp-hv\data-boot.vhdx`, `VM "erp-hv"`, "nothing was copied", "copy again", hv} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("lacks %q: %v", w, err)
		}
	}
	// All files are there: another reason, in Hyper-V's own words.
	f.drives[1]["exists"] = true
	if _, err = c.Open(context.Background(), vmID, Options{Job: "job7"}); err == nil || strings.Contains(err.Error(), "cannot open") || !strings.Contains(err.Error(), hv) {
		t.Fatalf("err %v", err)
	}
}

func TestCheckpointsDisabledAndFallbackWarning(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.vm["checkpoint_type"] = "Disabled"
	c, _ := client(f, &opener{})
	if _, err := c.Open(context.Background(), vmID, Options{}); err == nil || !strings.Contains(err.Error(), "checkpoints are turned off for VM \"erp-hv\", perhaps on purpose. Copy it while it is shut down, or turn them on") {
		t.Fatalf("err %v", err)
	}
	// As it says: switched off, it is copied without one.
	f.state = "Off"
	if s, err := c.Open(context.Background(), vmID, Options{}); err != nil {
		t.Fatalf("switched off: %v", err)
	} else {
		s.Close()
	}
	f.state, f.vm["checkpoint_type"] = "Running", "Production"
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

// A cluster moved the VM: said with the node that has it, and in words the
// manager goes on by. And the list says which of two VMs with one id is the
// copy that Hyper-V Replica keeps.
func TestVMOnAnotherNodeIsNamed(t *testing.T) {
	const gone = "22222222-2222-3333-4444-555555555555"
	f := newFake(t, 2, "Running")
	owner := "HV02"
	c := New(Config{Trace: trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: io.Discard}), Runner: RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		if op == "owner" {
			if !strings.Contains(script, "Get-Owner '"+gone+"'") {
				t.Errorf("asked for another VM:\n%s", script)
			}
			return []byte(`{"owner":"` + owner + `"}`), nil
		}
		return f.Run(ctx, op, script)
	})})
	var no platform.NoVM
	_, err := c.Find(context.Background(), gone)
	if !errors.As(err, &no) || !transfer.IsMoved(err.Error()) || !strings.Contains(err.Error(), "its cluster runs it on HV02 now") {
		t.Fatalf("a VM on another node: %v", err)
	}
	owner = "" // no cluster, or no such VM in it
	if _, err := c.Find(context.Background(), gone); !errors.As(err, &no) || transfer.IsMoved(err.Error()) || !strings.Contains(err.Error(), "no VM named") {
		t.Fatalf("a VM nobody has: %v", err)
	}
	f.listRaw = `{"host":"DR01","os":"","vms":[{"id":"` + vmID + `","name":"erp-hv","state":"Off","replication":"Replicating","replica_mode":"Replica"},{"id":"` + gone + `","name":"app","state":"Off","replication":"Disabled","replica_mode":"None"}]}`
	_, vms, err := c.ListVMs(context.Background())
	if err != nil || len(vms) != 2 || vms[0].Name != "app" || vms[0].ReplicaMode != "" || vms[1].ReplicaMode != "Replica" {
		t.Fatalf("%+v %v", vms, err)
	}
}

// A reader knows its VM by the id and asks for that one alone. All readers of a
// host start together, and each had the list of every VM made, with all their
// disks, to find its own: on a real host with 16 VMs that took 40 s for each of
// seven readers (2026-12-25), and it grows with the square of their number.
func TestAReaderAsksForItsVMAlone(t *testing.T) {
	f := newFake(t, 2, "Running")
	asked := ""
	c := New(Config{Trace: trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: io.Discard}), Runner: RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		asked += op + " "
		if whole := strings.Contains(script, "@(Get-VM)"); whole != (asked == "list list ") {
			t.Errorf("%s: every VM of the host is asked for: %v\n%s", asked, whole, script)
		}
		return f.Run(ctx, op, script)
	})})
	if v, err := c.Find(context.Background(), strings.ToUpper(vmID)); err != nil || v.ID != vmID || v.Name != "erp-hv" || v.State != "Running" || v.Generation != 2 {
		t.Fatalf("by its id: %+v %v", v, err)
	}
	// By its name, the list is what says it, and that two have the same one.
	if v, err := c.Find(context.Background(), "erp-hv"); err != nil || v.ID != vmID {
		t.Fatalf("by its name: %+v %v", v, err)
	}
	if asked != "list list " {
		t.Fatalf("asked: %s", asked)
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
	for _, s := range []string{scriptList(), scriptFind(vmID), scriptInventory(vmID), scriptCheckpoint(vmID, "hcimig-x-1"), scriptRemove(vmID, vmID), scriptStatus(vmID), scriptShutdown(vmID), scriptStaysOff(vmID), scriptWorksAgain(vmID), scriptTurnOff(vmID), scriptLoad(vmID), scriptStart(vmID), scriptDisconnect(vmID), scriptOwner(vmID)} {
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
	if _, err := c.Shutdown(context.Background(), vmID); err != nil {
		t.Fatal(err)
	}
	// The way back for a source that was shut down before a final copy
	// whose cutover did not happen: off is seen, the VM is started, and
	// the start script touches nothing but a VM that is off.
	if off, err := c.IsOff(context.Background(), vmID); err != nil || !off {
		t.Fatalf("off after the shutdown: %v %v", off, err)
	}
	if _, err := c.Start(context.Background(), vmID); err != nil {
		t.Fatal(err)
	}
	if off, err := c.IsOff(context.Background(), vmID); err != nil || off {
		t.Fatalf("off after the start: %v %v", off, err)
	}
	if _, err := c.Start(context.Background(), vmID); err != nil {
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
	// The way back when the cutover did not happen: only the adapters the
	// disconnect named, each found by its own id, to the switch it was on;
	// an adapter that is on a switch again is left alone; nothing but
	// adapters and the notes line is touched. Names go in quoted.
	if was[0].ID == "" {
		t.Fatalf("the disconnect does not name the adapter's id: %+v", was[0])
	}
	odd := append([]WasConnected{}, was...)
	odd = append(odd, WasConnected{ID: "x", Name: "n", Switch: "it's; odd"}, WasConnected{Name: "no id", Switch: "s"}, WasConnected{ID: "y", Name: "no switch"})
	done, err := c.ReconnectNICs(context.Background(), vmID, odd)
	if err != nil || len(done) != 1 || len(f.reconnects) != 1 {
		t.Fatalf("reconnect: %v %v, %d call(s)", done, err, len(f.reconnects))
	}
	rs := f.reconnects[0]
	if !strings.Contains(rs, `sw='Prod vSwitch'`) || !strings.Contains(rs, `sw='it''s; odd'`) || strings.Contains(rs, "no id") || strings.Contains(rs, "no switch") ||
		!strings.Contains(rs, "if($n.SwitchName){ continue }") || strings.Contains(rs, "Remove-") {
		t.Fatalf("reconnect script:\n%s", rs)
	}
	// Connected, disconnected and connected again: the first connect after a
	// checkpoint taken with the adapter off its switch does not always reach
	// the guest (lab, 2026-12-10).
	first, off, last := strings.Index(rs, "Connect-VMNetworkAdapter -VMNetworkAdapter $n"), strings.Index(rs, "Disconnect-VMNetworkAdapter -VMNetworkAdapter $n"), strings.LastIndex(rs, "Connect-VMNetworkAdapter -VMNetworkAdapter $n -SwitchName")
	if first < 0 || !(first < off && off < last) || strings.Count(rs, "Disconnect-VMNetworkAdapter") != 1 {
		t.Fatalf("the reconnect must connect, disconnect and connect again:\n%s", rs)
	}
	if strings.Count(rs, "{") != strings.Count(rs, "}") || strings.Count(rs, "(") != strings.Count(rs, ")") || !strings.Contains(rs, "Out-Json") {
		t.Fatalf("unbalanced reconnect script:\n%s", rs)
	}
	if got := strings.Join(cmdletsOf(rs), ","); !strings.Contains(got, "Connect-VMNetworkAdapter") || strings.Contains(got, "Stop-VM") || strings.Contains(got, "Start-VM") {
		t.Fatalf("cmdlets %s", got)
	}
	// Nothing to connect: Hyper-V is not asked. A failure names the adapter.
	if done, err := c.ReconnectNICs(context.Background(), vmID, nil); err != nil || done != nil || len(f.reconnects) != 1 {
		t.Fatalf("nothing to reconnect: %v %v, %d call(s)", done, err, len(f.reconnects))
	}
	f.reconnectFails = `Network Adapter to virtual switch "Prod vSwitch": the switch was not found`
	if _, err := c.ReconnectNICs(context.Background(), vmID, was); err == nil || !strings.Contains(err.Error(), "not connected again") || !strings.Contains(err.Error(), "the switch was not found") {
		t.Fatalf("a failed reconnect: %v", err)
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

// H3: each disk carries its identity: the disk identifier of the base VHDX
// of its chain (it moves with the file), else that file's path.
func TestDiskIdentity(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.drives[0]["base"], f.drives[0]["base_id"] = `D:\VMs\erp-hv\data.vhdx`, "{6F1D2A3B-0000-4000-8000-00AABBCCDDEE}"
	f.drives[1]["base"], f.drives[1]["base_id"] = `D:\VMs\erp-hv\data-boot.vhdx`, "00000000-0000-0000-0000-000000000000"
	c, _ := client(f, &opener{})
	m, err := c.Inventory(context.Background(), vmID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range m.Disks {
		got[d.Name] = d.Ident
	}
	if got["Hard disk SCSI 0:0"] != "disk id 6f1d2a3b-0000-4000-8000-00aabbccddee" || got["Hard disk SCSI 0:1"] != `file d:\vms\erp-hv\data-boot.vhdx` {
		t.Fatalf("identities %v", got)
	}
	if !strings.Contains(drivesPS, "$h.base_id=[string]$b.DiskIdentifier") || !strings.Contains(drivesPS, "while($b.ParentPath -and $n -lt 64)") {
		t.Fatalf("the script does not follow the chain to its base:\n%s", drivesPS)
	}
}
