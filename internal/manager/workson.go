package manager

// WorksOn: the migration whose source a person works on who is about to order its cutover
// from there (GET /api/me). Their connection ends with that source's.
type WorksOn struct {
	Job   string `json:"job"`
	Name  string `json:"name"`
	Group string `json:"group,omitempty"`
	Wave  string `json:"wave,omitempty"`
	After string `json:"after"` // what its cutover does to the source (Job.after)
}

// worksOn finds it by the address that a request comes from. That says so only where it is
// one machine's own: behind a site's address translation or a proxy every computer looks
// the same. So an agent has to call from this address as well, and no other source may
// have it. nil: none, or not sure. m.mu held.
func (m *Manager) worksOn(remote string) *WorksOn {
	at := addrsOf([]string{hostOf(remote)})
	if len(at) != 1 {
		return nil
	}
	var on *Job
	for _, j := range m.Jobs {
		n := m.Nodes[j.SourceNode]
		if n == nil || !n.online() || !hasAddr(addrsOf(nodeIPs(n)), at[0]) || m.srcOffNow(j) {
			continue
		}
		if n.AgentFiles != nil && n.AgentFiles.InGuest && !hasAddr(addrsOf([]string{hostOf(n.Remote)}), at[0]) || n.WAN {
			continue
		}
		if on != nil {
			return nil
		}
		on = j
	}
	if on == nil || on.State == "cutover" || on.State == "done" {
		return nil
	}
	return &WorksOn{Job: on.ID, Name: on.Name, Group: on.AppGroup, Wave: on.Wave, After: on.after()}
}
