package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// B2, the lab 2026-12-11: through the agent inside Windows, BitLocker
// volumes arrive on HCI decrypted. At the cutover's end the record says so
// once, the report's "what needs you" and the machine's Clean up carry
// it. Not through a platform or the boot image (copied encrypted), not for
// LUKS (the Linux agent reads the raw device: copied encrypted).
func TestBitLockerThroughTheAgentIsSaidAtTheEnd(t *testing.T) {
	m, _ := testManager(t)
	mk := func(name, mac, plat string, img bool, enc string) *Node {
		n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Version: "test", AgentFiles: linuxFiles(), Machine: &inventory.Machine{
			Hostname: name, OS: "Windows Server 2019", Platform: plat, BootImage: img, Firmware: "bios", CPUs: 2, MemoryMB: 2048,
			Disks: []inventory.Disk{{Name: "PhysicalDrive0", Size: 1 << 30, Boot: true, Bootable: true, Encrypted: enc}},
			NICs:  []inventory.NIC{{Name: "eth0", MAC: mac}}}}, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	cases := []struct {
		name, plat string
		img        bool
		enc        string
		want       bool
	}{
		{"win01", "windows", false, "BitLocker, partition 2", true},
		{"img02", "windows", true, "BitLocker, partition 2", false},
		{"lux03", "linux", false, "LUKS, partition 3", false},
		{"win04", "windows", false, "", false},
	}
	for i, c := range cases {
		src := mk(c.name, "00:50:56:00:01:0"+string(rune('1'+i)), c.plat, c.img, c.enc)
		j, _ := readyJob(t, m, src, &Job{})
		cutover(t, m, src, j, finalizeLogWithCleanup)
		m.mu.Lock()
		state, log := j.State, strings.Join(j.Log, "\n")
		r := m.reportOf(j)
		m.mu.Unlock()
		n := strings.Count(log, "BitLocker: the new VM's volumes")
		if state != "done" {
			t.Fatalf("%s: %s", c.name, state)
		}
		if c.want && (n != 1 || !strings.Contains(log, "PhysicalDrive0 (BitLocker, partition 2) are not encrypted on HCI")) {
			t.Errorf("%s: the record says it %d times:\n%s", c.name, n, log)
		}
		if !c.want && n != 0 {
			t.Errorf("%s: said where it does not belong:\n%s", c.name, log)
		}
		for _, lang := range []string{"en", "th"} {
			w := reportWords[lang]
			has := false
			for _, l := range reportViewOf(r, w).Todo {
				if strings.HasPrefix(l, "BitLocker: ") && strings.Contains(l, "PhysicalDrive0") {
					has = true
				}
			}
			if has != c.want {
				t.Errorf("%s %s: in the report's list %v", c.name, lang, has)
			}
		}
	}
}
