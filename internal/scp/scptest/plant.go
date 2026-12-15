package scptest

// What other users of the platform may have made in SCP beside the
// manager: projects, images and VMs that are not the manager's own.

// AddProject adds a tenant project linked to PoolA and PoolB; first puts
// it ahead of the others in the list SCP returns.
func (f *Fake) AddProject(id, name string, first bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	az := func(id, name string) map[string]interface{} {
		return map[string]interface{}{"az_id": id, "az_name": name, "type": "hci", "arch_type": "hci_x86"}
	}
	p := map[string]interface{}{"id": id, "name": name, "user_name": name + "-admin", "enabled": 1, "role_type": "tenant",
		"azs": []interface{}{az(PoolA, "Pool-A"), az(PoolB, "Pool-B")}}
	if first {
		f.projects = append([]map[string]interface{}{p}, f.projects...)
	} else {
		f.projects = append(f.projects, p)
	}
	for _, cl := range f.clusters {
		cl["project_ids"] = append(cl["project_ids"].([]string), id)
	}
}

// SetImage gives an image another owner, recorded size and description,
// as an upload by another project would have.
func (f *Fake) SetImage(id, owner string, sizeMB float64, desc string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, im := range f.images {
		if im["id"] == id {
			im["owner_id"] = owner
			im["size_mb"] = sizeMB
			im["description"] = desc
		}
	}
}

// SetServerProject puts a VM into another project, as a VM that project
// made itself.
func (f *Fake) SetServerProject(id, project string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.server(id); s != nil {
		s["project_id"], s["project_name"] = project, ""
	}
}

// HideServerFor keeps the VM with this id (not every VM of its name) out of
// the next n server lists that would show it.
func (f *Fake) HideServerFor(id string, n int) {
	f.mu.Lock()
	f.hidden["id:"+id] = n
	f.mu.Unlock()
}
