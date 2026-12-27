package manager

import (
	"strings"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
)

// The SCP list for picking sources: a running VM of an HCI pool can be
// picked; a VM of a VMware pool SCP only manages cannot, and says where to
// go; the reader's arguments carry no secret; an SCP without the backup
// interface says so instead of listing VMs that cannot be read.
func TestSCPSourceList(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	c := m.Conns["scp"]
	web := f.AddServer("web01", scptest.PoolA, "fe:fc:fe:00:00:11", 2, 4096, 20480)
	f.Start("web01")
	f.AddServer("off01", scptest.PoolA, "fe:fc:fe:00:00:12", 2, 4096, 20480)
	onVMware := f.AddServer("vc-app01", scptest.PoolV, "00:50:56:00:00:13", 2, 4096, 20480)
	enc := f.AddServer("hr-db", scptest.PoolA, "fe:fc:fe:00:00:14", 2, 4096, 20480)
	f.SetEncrypted(enc)

	rows, _, err := scpKind{}.listVMs(m, c)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]vmRow{}
	for _, r := range rows {
		by[r.Ref] = r
	}
	if r := by[web]; r.Name != "web01" || r.Power != "poweredOn" || r.Blocked != "" || r.Origin == nil || r.DiskBytes != 20480<<20 {
		t.Fatalf("a running VM of an HCI pool: %+v", r)
	}
	if r := by[onVMware]; r.Blocked != "ss.blk.vmware" || !strings.Contains(r.Error, "VMware") {
		t.Fatalf("a VM of the VMware pool must not be offered: %+v", r)
	}
	if r := by[enc]; r.Blocked != "ss.blk.enc" || !strings.Contains(r.Error, "agent inside the VM") {
		t.Fatalf("a VM that the platform encrypts must not be offered: %+v", r)
	}
	for _, r := range rows {
		if r.Name == "off01" && (r.Power != "poweredOff" || r.Blocked != "") {
			t.Fatalf("a powered-off VM is read from a snapshot as well: %+v", r)
		}
		if r.Name == "off01" && r.Origin.Host != "" { // "<自动选择>" is no host: all that are off would wait for each other
			t.Errorf("a VM that is off runs on no node, not on %q", r.Origin.Host)
		}
	}

	// An order for one VM is refused with the same words, as an order for many is.
	for ref, why := range map[string]string{onVMware: by[onVMware].Error, enc: by[enc].Error, web: "", "not-listed": ""} {
		if err := m.cannotRead(c, ref); (err == nil) != (why == "") || err != nil && err.Error() != why {
			t.Errorf("the order for %s: %v, want %q", ref, err, why)
		}
	}

	args, stdin, err := scpKind{}.agentArgs(m, c, web, "web01-src")
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ")
	if !strings.Contains(line, "--scp "+f.URL()) || !strings.Contains(line, "--vm "+web) || !strings.Contains(line, "--scp-cred-stdin") {
		t.Fatalf("reader arguments: %s", line)
	}
	if strings.Contains(line, scptest.SecretKey) || strings.Contains(line, scptest.AccessKey) {
		t.Fatalf("a key is on the command line: %s", line)
	}
	if !strings.Contains(stdin, scptest.SecretKey) {
		t.Fatal("the sign-in is not handed over on standard input")
	}

	// An SCP from before the interface: said, not a list.
	f.NoBackupAPI()
	if _, _, err := (scpKind{}).listVMs(m, c); err == nil || !strings.Contains(err.Error(), scp.MinSourceVersion) {
		t.Fatalf("an SCP without the backup interface: %v", err)
	}
}

// The check of an SCP asks about a VM that can be read from outside: not
// about the first of its list, which on the lab was VMware's (the answer,
// 404, was told as "this SCP is older than 6.11.3" on a 6.12.0, 2026-12-14).
func TestSCPLiveReadCheckAsksAnHCIVM(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	c := m.Conns["scp"]
	first := f.AddServer("aa-first", scptest.PoolV, "00:50:56:00:00:21", 2, 4096, 20480)
	if ck := m.scpLiveReadCheck(c); ck.Status == compat.OK || strings.Contains(ck.Detail, "older") {
		t.Fatalf("only a VM on VMware: %+v", ck)
	}
	f.AddServer("web01", scptest.PoolA, "fe:fc:fe:00:00:22", 2, 4096, 20480)
	ck := m.scpLiveReadCheck(c)
	if ck.Status != compat.OK {
		t.Fatalf("first VM %s is VMware's, the second can be read: %+v", first, ck)
	}
	if !strings.Contains(ck.Detail, "Agentless backup data transfer service") {
		t.Errorf("the switch without which no disk is handed out is not named: %s", ck.Detail)
	}
	if !strings.Contains(ck.Detail, "offers them only without encryption") {
		t.Errorf("that the disks come in the clear is not said: %s", ck.Detail)
	}
	// Encrypted only: said before a machine is picked, and nothing once SCP offers it.
	c.EncryptedOnly = true
	if ck = m.scpLiveReadCheck(c); ck.Status != compat.Warn || !strings.Contains(ck.Detail, "read encrypted only") {
		t.Errorf("encrypted only, and SCP offers no such way: %+v", ck)
	}
	if _, _, err := (scpKind{}).listVMs(m, c); err == nil || !strings.Contains(err.Error(), "read encrypted only") {
		t.Errorf("its machines are offered all the same: %v", err)
	}
	f.SetCA(nil, "nbd", "nbd_ssl")
	if ck = m.scpLiveReadCheck(c); ck.Status != compat.OK || strings.Contains(ck.Detail, "encrypt") {
		t.Errorf("encrypted only, and SCP offers it: %+v", ck)
	}
	c.EncryptedOnly = false
	f.NoBackupAPI()
	if ck = m.scpLiveReadCheck(c); ck.Status != compat.Warn || !strings.Contains(ck.Detail, "older than "+scp.MinSourceVersion) {
		t.Fatalf("an SCP without the interface: %+v", ck)
	}
}
