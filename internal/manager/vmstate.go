package manager

import (
	"errors"
	"net/http"

	"hcimig/internal/dest"
)

// hVMState answers GET /api/jobs/<id>/vm-state: whether the job's new VM
// runs on its platform, asked there at this moment. "power" is "" when
// hcimig cannot ask (a destination a person operates, no VM yet).
func (m *Manager) hVMState(w http.ResponseWriter, id string) {
	m.mu.Lock()
	j := m.Jobs[id]
	if j == nil {
		m.mu.Unlock()
		fail(w, 404, errors.New("no such job"))
		return
	}
	var pr dest.PowerReporter
	canStart := false
	var vm dest.VM
	if j.VM != nil {
		vm = *j.VM
		if drv, err := m.driverFor(j); err == nil && !drv.Manual() {
			pr, _ = drv.(dest.PowerReporter)
			_, canStart = drv.(dest.Starter)
		}
	}
	m.mu.Unlock()
	out := map[string]interface{}{"power": "", "can_start": canStart}
	if pr != nil {
		s, err := pr.Power(&vm)
		if err != nil {
			out["error"] = err.Error()
		} else {
			out["power"] = s
		}
	}
	writeJSON(w, 200, out)
}
