package manager

import (
	"sync"
	"testing"
)

// isoEnrol: a test collector boots from the ISO at iso (path in the fake
// datastore) and enrolls with the join code built into it.
func isoEnrol(t *testing.T, m *Manager, f *esxFake, iso string, r *RegisterReq, remote string) (*Node, error) {
	t.Helper()
	f.mu.Lock()
	b := f.puts["/folder/"+iso+"?dcPath=ha-datacenter&dsName=big"]
	f.mu.Unlock()
	return m.registerWith(r, remote, isoSlot(t, b)["enroll"], false)
}

// imageCodes: the join code baked into the image of each collector or
// Hyper-V host a test starts (per data directory, so that a restarted
// manager knows it; per name), as the deployment would bake it.
var imageCodes sync.Map // data dir -> *sync.Map (kind/name -> code)

// register enrolls a node the way it would: an agent or a new VM with the
// enrollment secret, a collector or a Hyper-V host with the join code made
// for it (the same code again after a restart).
func (m *Manager) register(r *RegisterReq, remote string) (*Node, error) {
	cred := m.AgentKey
	if r.Kind == "receiver" {
		// The tests' new VMs: admitted as before round 11 (by MACs alone);
		// the rule of credentials.go is tested in credentials_test.go.
		return m.registerScoped(r, remote, "", false, &enrolScope{how: "test"})
	}
	if enrolOnlyByCode(r.Kind) {
		v, _ := imageCodes.LoadOrStore(m.cfg.DataDir, &sync.Map{})
		codes := v.(*sync.Map)
		key := r.Kind + "/" + r.Name
		if c, ok := codes.Load(key); ok {
			cred = c.(string)
		} else {
			m.mu.Lock()
			var code string
			var err error
			if r.Kind == "hyperv-host" {
				code, _, err = m.makeCodeLocked("hyperv", r.Name, 24, 1, true)
			} else {
				code, _, err = m.collectorCodeLocked(r.Name, false)
			}
			m.mu.Unlock()
			if err != nil {
				return nil, err
			}
			codes.Store(key, code)
			cred = code
		}
	}
	return m.registerWith(r, remote, cred, false)
}
