package manager

// Whose machine a message or a hook is about. At a provider one platform carries the
// machines of many customers, and its ticket system can only give a message to the right
// one when the message says so. hcimig knows it without being told anything new: the owner
// that an imported list names, the SCP tenant the machine goes to, the application group
// it is in.
type whose struct {
	Owner    string `json:"owner,omitempty"`
	Tenant   string `json:"tenant,omitempty"`
	TenantID string `json:"tenant_id,omitempty"` // several tenants may have one name
	AppGroup string `json:"app_group,omitempty"`
}

// whoseJob: whose machine j is. m.mu held.
func whoseJob(j *Job) whose {
	w := whose{AppGroup: j.AppGroup}
	if j.Plan != nil {
		w.Owner = j.Plan.Owner
	}
	if t := j.Target; t != nil && t.Pool != "" {
		w.Tenant, w.TenantID = orText(t.TenantName, t.Tenant), t.Tenant
	}
	return w
}

// words: for the text of a message, which has room for one of them.
func (w whose) words() string {
	switch {
	case w.Owner != "":
		return "owner " + truncRunes(w.Owner, 40)
	case w.Tenant != "":
		return "tenant " + truncRunes(w.Tenant, 40)
	}
	return ""
}
