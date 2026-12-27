package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/dest/hci"
	"hcimig/internal/inventory"
)

// After the move the machine that was sold with 2,000 MHz takes all it can get, and the one
// that pays for 16,000 has none of them: the new VM has no such settings, and the provider
// has to know from hcimig which there were.
func TestLimitsOfTheOldPlatformAreNamed(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	m.Nodes[m.Jobs["sql"].SourceNode].Machine.Limits = []inventory.Limit{
		{Of: "cpu", Max: 2000, Min: 16000, Unit: "MHz", Shares: "high"}, {Of: "memory", Min: 512, Unit: "MB"},
		{Of: "disk", Name: "Hard disk 1", Max: 500, Unit: "IOPS", Shares: "1500"}, {Of: "card", Name: "Network adapter 1", Max: 100, Unit: "Mbit/s"}}
	all := m.reportData("")
	h := m.handoffOf(m.Jobs["sql"])
	m.mu.Unlock()
	if b, _ := json.Marshal(h.Source.Limits); !strings.Contains(string(b), `{"of":"cpu","max":2000,"min":16000,"unit":"MHz","shares":"high"}`) {
		t.Errorf("hand-off record: %s", b)
	}
	say := map[string][3]string{
		"en": {"Limits and guarantees, not carried over", "CPU at most 2,000 MHz · CPU 16,000 MHz reserved · CPU shares high · memory 512 MB reserved · Hard disk 1 at most 500 IOPS · Hard disk 1 shares 1500 · Network adapter 1 at most 100 Mbit/s",
			"1 machine had a limit or a guarantee on the old platform"},
		"th": {"ขีดจำกัดและทรัพยากรที่สงวนไว้ (ไม่ได้ย้ายมาด้วย)", "CPU ไม่เกิน 2,000 MHz · CPU สงวนไว้ 16,000 MHz · CPU shares สูง · หน่วยความจำ สงวนไว้ 512 MB · Hard disk 1 ไม่เกิน 500 IOPS · Hard disk 1 shares 1500 · Network adapter 1 ไม่เกิน 100 Mbit/s",
			"1 เครื่องมีขีดจำกัดหรือทรัพยากรที่สงวนไว้บนแพลตฟอร์มเดิม"},
	}
	for lang, w := range say {
		if s := reportPageOf(t, m, "job=sql&tz=420&lang="+lang); !strings.Contains(s, w[0]) || !strings.Contains(s, w[1]) {
			t.Errorf("%s: the page of the machine does not name them", lang)
		}
		if s := reportPageOf(t, m, "job=web&tz=420&lang="+lang); strings.Contains(s, w[0]) {
			t.Errorf("%s: a machine without any has the line", lang)
		}
		b, err := renderReport(all, lang, "v", time.Now(), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), w[2]) {
			t.Errorf("%s: the summary does not say how many", lang)
		}
	}
	_, book := bookOf(t, m, "lang=en&tz=420")
	seen := 0
	for _, r := range book["Machines"] {
		if v := r[say["en"][0]]; v != "" {
			if seen++; r["Machine"] != "fin-sql01" || v != say["en"][1] {
				t.Errorf("Excel: %s: %q", r["Machine"], v)
			}
		}
	}
	if seen != 1 {
		t.Errorf("Excel: %d machines with limits", seen)
	}
	c, _ := renderReportCSV(all)
	rows := csvRows(t, c)
	for _, r := range rows[1:] {
		if got := r[colIndex(rows[0], "source_limits")]; (r[0] == "fin-sql01") != (got == say["en"][1]) || r[0] != "fin-sql01" && got != "" {
			t.Errorf("CSV: %s: %q", r[0], got)
		}
	}
}

func TestThousands(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 16000: "16,000", 1234567: "1,234,567", -1500: "-1,500", -150: "-150"} {
		if got := thousands(n); got != want {
			t.Errorf("%d: %q", n, got)
		}
	}
}

// The record says it once, where the new VM is made without them.
func TestTheRecordNamesTheLimitsThatStayBehind(t *testing.T) {
	created := 0
	dest.Register("hci", func(map[string]string) (dest.Driver, error) { return autoDriver{created: &created}, nil })
	t.Cleanup(func() { dest.Register("hci", hci.New) })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["a"] = &Destination{Name: "a", Driver: "hci", Params: map[string]string{"network": "Edge/lan"}}
	for _, id := range []string{"s1", "s2"} {
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: id, Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024, Disks: []inventory.Disk{{Name: "sda", Size: 8 << 30, Boot: true, Bootable: true}}}}
	}
	m.Nodes["s1"].Machine.Limits = []inventory.Limit{{Of: "cpu", Max: 2000, Unit: "MHz"}}
	m.mu.Unlock()
	for id, want := range map[string]int{"s1": 1, "s2": 0} {
		j, err := m.CreateJob(&Job{SourceNode: id, Destination: "a"})
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		err = m.provision(j)
		log := strings.Join(j.Log, "\n")
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(log, "not carried over to the new VM: CPU at most 2,000 MHz"); got != want {
			t.Errorf("%s: %d lines, want %d", id, got, want)
		}
	}
}
