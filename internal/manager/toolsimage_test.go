package manager

import (
	"strings"
	"testing"

	"hcimig/internal/dest"
)

// The lab, release 146: the record of a Linux guest's cutover said that the
// adaptation takes "the VirtIO disk driver for Windows" from the tools
// image. What is taken from it is said for the system at hand.
func TestToolsImageLineNamesWhatTheSystemTakes(t *testing.T) {
	drv := &toolsBackDriver{cloneDriver: cloneDriver{boot: map[string]dest.BootOptions{}}, back: true}
	dest.Register("tools-line-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := testManager(t)
	line := func(os string, params map[string]string) string {
		m.mu.Lock()
		m.Dests["tl"] = &Destination{Name: "tl", Driver: "tools-line-test"}
		j := &Job{ID: "tl-" + os, Name: "tl-" + os, Destination: "tl", State: "synced", VM: &dest.VM{ID: "7", Name: "mig_x"}, Spec: &dest.VMSpec{OS: os}, Params: params}
		m.Jobs[j.ID] = j
		m.loadTools(j)
		m.mu.Unlock()
		for _, e := range m.tr.Recent(200) {
			if e.Job == j.ID && e.Step == "tools.load" && strings.Contains(e.Msg, "CD drive") {
				return e.Msg
			}
		}
		return ""
	}
	if l := line("Ubuntu 22.04", nil); strings.Contains(l, "for Windows") || !strings.Contains(l, "schedules the platform's tools") {
		t.Errorf("Linux: %q", l)
	}
	if l := line("Windows Server 2019", nil); !strings.Contains(l, "VirtIO disk driver for Windows") || !strings.Contains(l, "schedules the tools") {
		t.Errorf("Windows: %q", l)
	}
	if l := line("Windows Server 2022", map[string]string{"guest_tools": "off"}); !strings.Contains(l, "VirtIO disk driver for Windows") || strings.Contains(l, "schedules the tools") {
		t.Errorf("Windows, tools off: %q", l)
	}
}
