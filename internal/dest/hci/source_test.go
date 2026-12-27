package hci

import (
	"reflect"
	"testing"
)

// The shape a real HCI 6.12.0 answered with (2026-12-03), cut to the
// fields that are read and a few that must not confuse the reader (the
// per-CPU and per-disk figures carry a vmid and an id of their own).
func TestParseVMListAsHCIAnswers(t *testing.T) {
	raw := `{"success":1,"errcode_tracing":"","data":[
	 {"vmid":3329463147086,"name":"web01","status":"running","actual_status":"running","vmtype":"vm","ostype":"l2664","cpus":2,
	  "mem_total":4294967296,"disk_total":21474836480,"cfgstorage":"store_rep2","hostname":"192.0.2.14","groupname":"Default Group",
	  "uuid":"00c17fd5-4bef-4dd2-a827-b76a12dadb28","nets":[],
	  "each_cpu":{"cpu0":{"id":"3329463147086_cpu0","vmid":"3329463147086"},"total":{"vmid":"3329463147086"}},
	  "each_disk":{"ide0":{"read_bytes":1},"ide1":{"read_bytes":2},"total":{"read_bytes":3}}},
	 {"vmid":397669080468,"name":"gold-image","status":"stopped","vmtype":"tpl","ostype":"ws1964","cpus":4,"mem_total":8589934592,"disk_total":0,"each_disk":{"total":{}}},
	 {"vmid":8330698446370,"name":"dns01","status":"stopped","vmtype":"vm","ostype":"l2664","cpus":2,"mem_total":4294967296,"disk_total":85899345920,"each_disk":{"total":{}}}]}`
	got := parseVMList([]byte(raw))
	want := []VMBrief{
		{ID: "3329463147086", Name: "web01", Status: "running", Type: "vm", OSType: "l2664", UUID: "00c17fd5-4bef-4dd2-a827-b76a12dadb28",
			CPUs: 2, MemBytes: 4 << 30, DiskBytes: 20 << 30, Disks: 2, Storage: "store_rep2", Host: "192.0.2.14", Group: "Default Group"},
		{ID: "397669080468", Name: "gold-image", Status: "stopped", Type: "tpl", OSType: "ws1964", CPUs: 4, MemBytes: 8 << 30, Disks: 0},
		// stopped, with a size and no disk slots: the count is unknown, not zero
		{ID: "8330698446370", Name: "dns01", Status: "stopped", Type: "vm", OSType: "l2664", CPUs: 2, MemBytes: 4 << 30, DiskBytes: 80 << 30, Disks: -1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestParseVMList(t *testing.T) {
	// The assumed shape and a grouped shape both read.
	for _, raw := range []string{
		`[{"vmid":"101","name":"web01","status":"stopped"},{"vmid":102,"name":"db01","status":"running"}]`,
		`{"groups":[{"name":"default","vms":[{"vmid":"101","name":"web01","status":"stopped"}]},{"name":"g2","children":[{"id":102,"name":"db01","status":"running"}]}]}`,
	} {
		got := parseVMList([]byte(raw))
		want := []VMBrief{{ID: "101", Name: "web01", Status: "stopped", Disks: -1}, {ID: "102", Name: "db01", Status: "running", Disks: -1}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v", raw, got)
		}
	}
	if got := parseVMList([]byte(`[]`)); got == nil || len(got) != 0 {
		t.Errorf("empty list: %#v", got)
	}
	// Storages with ids but no status are not VMs; nothing VM-like: nil.
	if got := parseVMList([]byte(`{"storages":[{"id":"store-1","name":"DS1"}]}`)); got != nil {
		t.Errorf("%+v", got)
	}
	if got := parseVMList([]byte(`not json`)); got != nil {
		t.Errorf("%+v", got)
	}
}

// HCI shows "Support VirtIO: no" for a Windows without its tools whatever the
// disks are on. Everywhere else its answer is what they are on.
func TestSourceVMWhetherHCITellsWhatTheDisksAreOn(t *testing.T) {
	for _, c := range []struct {
		os      string
		cfg     Config
		unknown bool
	}{
		{"ws2264", Config{"use_vblk": "no", "vtool_installed": 0.0}, true},
		{"wxp", Config{"use_vblk": "no"}, true},
		{"ws2264", Config{"use_vblk": "no", "vtool_installed": 1.0}, false},
		{"ws2264", Config{"use_vblk": "yes", "vtool_installed": 0.0}, false},
		{"ws2264", Config{}, false},
		{"l2664", Config{"use_vblk": "no", "vtool_installed": 0.0}, false},
	} {
		c.cfg["ostype"] = c.os
		if got := sourceVMFrom("101", c.cfg).BusUnknown; got != c.unknown {
			t.Errorf("%v: %v, want %v", c.cfg, got, c.unknown)
		}
	}
}

// HCI also lists the disks on VirtIO, and that is true of such a Windows, too. An edit
// then says "yes" where HCI shows "no": with the "no" it moves them to IDE.
func TestSourceVMWhoseDisksOnVirtIOAreListed(t *testing.T) {
	for _, c := range []struct {
		os, shown, tools string
		list             interface{} // nil: this HCI has no list
		on, sent         string
		asks             bool
	}{
		{"ws1964", "no", "0", "ide0,ide1", "virtio", "yes", false},
		{"ws1964", "no", "0", []interface{}{"ide1", "ide0"}, "virtio", "yes", false},
		{"ws1964", "no", "0", map[string]interface{}{"ide0": 1.0, "ide1": 1.0}, "virtio", "yes", false},
		{"ws1964", "no", "0", "", "ide", "no", false},
		{"ws1964", "no", "0", []interface{}{}, "ide", "no", false},
		{"ws1964", "no", "0", "ide1", "both", "no", true},
		{"ws1964", "no", "0", nil, "", "no", true},
		{"ws1964", "no", "1", "ide1", "both", "no", false},
		{"ws1964", "no", "1", nil, "ide", "no", false},
		{"l2664", "no", "0", "ide0,ide1", "virtio", "yes", false},
		{"l2664", "yes", "0", "ide1", "both", "yes", false},
		{"l2664", "yes", "0", nil, "virtio", "yes", false},
	} {
		cfg := Config{"name": "web01", "ostype": c.os, "use_vblk": c.shown, "vtool_installed": c.tools, "ide0": diskWas, "ide1": diskWas,
			"ide2": "none,media=cdrom", "digest": "d1"}
		if c.list != nil {
			cfg["high_performance_disks"] = c.list
		}
		v := sourceVMFrom("101", cfg)
		if on := cfg.disksOn(); on != c.on || DisksOn(v.Settings) != c.on || v.BusUnknown != c.asks || v.BusBoth != (c.asks && c.on == onBoth) {
			t.Errorf("%+v: on %q, by the snapshot %q, asks %v, both %v", c, on, DisksOn(v.Settings), v.BusUnknown, v.BusBoth)
		}
		f, cl, _ := lineSite(t)
		delete(f.vms["101"], "ide4") // a third disk
		for k, x := range cfg {
			f.vms["101"][k] = x
		}
		if err := cl.SetCDAndBoot("101", "ide2", "none,media=cdrom", "dc"); err != nil || len(f.edits) != 1 {
			t.Errorf("%+v: %v, %d edits", c, err, len(f.edits))
		} else if got := f.edits[0].Get("use_vblk"); got != c.sent {
			t.Errorf("%+v: the edit sent %q", c, got)
		}
	}
}

func TestSourceVMFromConfig(t *testing.T) {
	cfg := Config{"name": "web01", "ostype": "ws2264", "cfgstorage": "store-1", "boot": "cd", "bootdisk": "ide0", "sockets": 2.0, "cores": 2.0,
		"memory": 4096.0, "uefi_bios": 1.0, "digest": "d1", "keyboard": "en-us",
		"ide0":  "store-1:101/vm-disk-1.qcow2,cache=directsync,format=qcow2,size=40G,hci_detail=x",
		"ide1":  "store-1:101/vm-disk-2.qcow2,format=qcow2,size=512M",
		"ide2":  "store-1:iso/x.iso,media=cdrom,size=300M,hci_detail=y",
		"net0":  "e1000=FE:FC:FE:01:02:03,bridgename=edge-1",
		"net1":  "virtio=FE:FC:FE:01:02:04,bridgename=edge-1",
		"other": map[string]interface{}{"x": 1}}
	v := sourceVMFrom("101", cfg)
	if v.Name != "web01" || v.CDSlot != "ide2" || v.CD != "store-1:iso/x.iso,media=cdrom,size=300M" || v.Boot != "cd" || !v.UEFI || v.CPUs != 4 ||
		!reflect.DeepEqual(v.MACs, []string{"fe:fc:fe:01:02:03", "fe:fc:fe:01:02:04"}) || !reflect.DeepEqual(v.Disks, []string{"ide0", "ide1"}) ||
		v.DiskBytes != 40<<30+512<<20 {
		t.Fatalf("%+v", v)
	}
	if _, ok := v.Settings["digest"]; ok || v.Settings["keyboard"] != "en-us" || v.Settings["ide0"] == "" {
		t.Fatalf("%v", v.Settings)
	}
	after := map[string]string{}
	for k, x := range v.Settings {
		after[k] = x
	}
	after["ide2"], after["boot"], after["keyboard"] = "none,media=cdrom", "dc", "global"
	if d := Differences(v.Settings, after, "ide2", "boot"); !reflect.DeepEqual(d, []string{"keyboard: en-us -> global"}) {
		t.Fatalf("%v", d)
	}
}
