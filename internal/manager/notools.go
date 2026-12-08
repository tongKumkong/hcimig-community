package manager

import (
	"fmt"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// A new VM that lost the platform's tools image (a restart from the current
// boot image through SCP keeps only the boot image's drive) says so on its
// page. A person may then put the image back by hand in the platform's
// console: the cutover would find it (tools.load asks again), but the page
// went on saying it is missing (a site, 2026-12-08). So the manager asks the
// platform again, every noToolsEvery, until the cutover, and the note goes
// when the image is there. Read only; one stream of questions per
// destination, as for the tools reports.
var noToolsEvery = 2 * time.Minute

// noToolsTick: m.mu held; the questions are asked without it.
func (m *Manager) noToolsTick() {
	now := time.Now()
	batch := map[string][]string{}
	loaders := map[string]dest.ToolsLoader{}
	for _, j := range m.Jobs {
		if j.VM == nil || !j.VM.NoTools || j.State == "done" || j.noToolsAsking || now.Sub(j.noToolsAsked) < noToolsEvery {
			continue
		}
		tl := loaders[j.Destination]
		if tl == nil {
			drv, err := m.driverFor(j)
			if err != nil {
				continue
			}
			var ok bool
			if tl, ok = drv.(dest.ToolsLoader); !ok {
				continue
			}
			loaders[j.Destination] = tl
		}
		j.noToolsAsking, j.noToolsAsked = true, now
		batch[j.Destination] = append(batch[j.Destination], j.ID)
	}
	for d, ids := range batch {
		go func(tl dest.ToolsLoader, ids []string) {
			for _, id := range ids {
				m.mu.Lock()
				j := m.Jobs[id]
				var vm dest.VM
				if j != nil && j.VM != nil {
					vm = *j.VM
				}
				m.mu.Unlock()
				if vm.ID == "" {
					continue
				}
				err := tl.LoadTools(&vm)
				m.mu.Lock()
				if j := m.Jobs[id]; j != nil {
					j.noToolsAsking = false
					if err == nil && j.VM != nil && j.VM.NoTools && j.VM.ID == vm.ID {
						j.VM.NoTools = false
						msg := fmt.Sprintf("the platform's tools image is in the new VM %q again (put there by hand): at the cutover a Windows system gets its VirtIO disk driver from it and the tools install at the first start", vm.Name)
						m.jt(j).Event(trace.Info, "tools.image-back", msg, trace.F{"vmid": vm.ID})
						j.addLog(msg)
						m.save()
					}
				}
				m.mu.Unlock()
			}
		}(loaders[d], ids)
	}
}
