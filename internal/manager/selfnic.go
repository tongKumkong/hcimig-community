package manager

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The manager's own network cards. Every byte read agentlessly comes in
// through them, and an emulated card holds that back: a site manager on an
// RTL8139 card (8139cp, "link up, 100Mbps") read Nutanix at 112 MiB/s and
// then, with the host busier, at 12 MiB/s (2026-12-09). The console says
// so on every page until the card is a VirtIO one.

// slowNICDrivers: Linux drivers of emulated cards, and what they are.
var slowNICDrivers = map[string]string{
	"8139cp": "RTL8139 (emulated, 100 Mbit)", "8139too": "RTL8139 (emulated, 100 Mbit)",
	"e1000": "Intel e1000 (emulated, 1 Gbit)", "e1000e": "Intel e1000e (emulated, 1 Gbit)",
	"pcnet32": "AMD PCnet (emulated, 100 Mbit)", "ne2k-pci": "NE2000 (emulated, 10 Mbit)", "tulip": "DEC Tulip (emulated, 100 Mbit)",
}

// slowNICs lists the manager's network cards with a slow emulated driver,
// as "ens18: RTL8139 (emulated, 100 Mbit)". root is "/" (tests: a fake
// /sys tree). Only physical (PCI) cards count.
func slowNICs(root string) []string {
	dir := filepath.Join(root, "sys", "class", "net")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		drv, err := os.Readlink(filepath.Join(dir, e.Name(), "device", "driver"))
		if err != nil {
			continue
		}
		if what, ok := slowNICDrivers[filepath.Base(drv)]; ok {
			out = append(out, fmt.Sprintf("%s: %s", e.Name(), what))
		}
	}
	sort.Strings(out)
	return out
}

// nicNotice: the console notice for slow cards, nil when there are none.
func nicNotice(slow []string) *Notice {
	if len(slow) == 0 {
		return nil
	}
	list := strings.Join(slow, ", ")
	return &Notice{ID: "manager-nic",
		Text: "This manager's network card is " + list + ". An emulated card is slow and costs CPU, and every copy that the manager reads itself comes in through it. " +
			"Shut the manager down from its console menu, change its network card to VirtIO on the platform, and start it. The migrations are kept.",
		TextTH: "การ์ดเครือข่ายของ manager นี้คือ " + list + " การ์ดแบบจำลองช้าและใช้ CPU มาก และทุกการคัดลอกที่ manager อ่านเองต้องผ่านการ์ดนี้ " +
			"ให้ปิด manager จากเมนูใน console ของ VM นั้น เปลี่ยนการ์ดเครือข่ายเป็น VirtIO บนแพลตฟอร์ม แล้วเปิดใหม่ การย้ายทั้งหมดยังอยู่"}
}
