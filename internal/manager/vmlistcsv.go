package manager

// A connection's VMs as a list to fill in.
//
// Planning from a list needed a file the customer already had (an RVTools
// export, a CSV). Without one there was no way to get the list of a
// connection's VMs in hcimig's own columns to fill in: the lab built it
// by hand from the JSON of /api/connections/<c>/vms (lab r139, ops 8).
// GET /api/connections/<c>/vms?format=csv answers with hcimig's own list
// (planlist.Columns): what the connection's list says of each VM, hcimig's
// first look at it, and the plan columns empty, ready for "ctl list import".

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hcimig/internal/planlist"
)

// listPlatform: the platform word of hcimig's own list for an origin's.
func listPlatform(p string) string {
	switch p {
	case "vsphere", "vmware":
		return "vmware"
	case "hyperv", "nutanix", "scp":
		return p
	}
	return ""
}

// listPower: on | off | suspended | "" as the list writes it.
func listPower(p string) string {
	l := strings.ToLower(p)
	switch {
	case strings.Contains(l, "suspend") || strings.Contains(l, "pause"):
		return "suspended"
	case strings.Contains(l, "off") || l == "stopped" || l == "shutdown":
		return "off"
	case strings.Contains(l, "on") || l == "running" || l == "started":
		return "on"
	}
	return ""
}

// planRowOf is one VM of a connection's list as a row of hcimig's own list.
func planRowOf(v *vmRow) planlist.Row {
	r := planlist.Row{Name: v.Name, Ref: v.Ref, UUID: strings.ToLower(v.UUID), BIOSUUID: strings.ToLower(v.BIOSUUID), Power: listPower(v.Power),
		OS: v.Guest, CPUs: v.CPUs, MemoryMB: v.MemoryMB, Disks: v.Disks, ProvisionedMB: -1, UsedMB: -1, GuestUsedMB: -1}
	if v.NoSystem {
		r.OS = "" // not known, which is not "neither Linux nor Windows"
	}
	if v.DiskBytes > 0 {
		r.ProvisionedMB = v.DiskBytes >> 20
	}
	if o := v.Origin; o != nil {
		r.Datacenter, r.Cluster, r.Host, r.Folder = o.Datacenter, o.Cluster, o.Host, o.Folder
		r.Networks = append([]string(nil), o.Networks...)
		r.Platform = listPlatform(o.Platform)
	}
	planlist.Assess(&r)
	return r
}

func (m *Manager) connVMsCSV(w http.ResponseWriter, r *http.Request, c *Connection, l *listing, f vmFilter, added map[string]string) {
	// A machine already added is named by what its copied disks (or its
	// cutover's adaptation) said, as everywhere else; the platform's words
	// ("Windows Server 2016 or later") only until then (guestos.go).
	seen := map[string]string{}
	m.mu.Lock()
	for ref, id := range added {
		if j := m.Jobs[id]; j != nil {
			if n := m.Nodes[j.SourceNode]; n != nil && n.SeenOS != "" {
				seen[ref] = n.SeenOS
			} else if os := adaptedOS(j); os != "" {
				seen[ref] = os
			}
		} else if n := m.Nodes[id]; n != nil && n.SeenOS != "" {
			seen[ref] = n.SeenOS
		}
	}
	m.mu.Unlock()
	var rows []planlist.Row
	for i := range l.Rows {
		v := &l.Rows[i]
		if !f.match(v, added[v.Ref]) {
			continue
		}
		if os := seen[v.Ref]; os != "" {
			vv := *v
			vv.Guest, vv.NoSystem = os, false
			v = &vv
		}
		rows = append(rows, planRowOf(v))
	}
	zone := reqZone(r)
	if zone == nil {
		zone = time.UTC
	}
	var b bytes.Buffer
	if err := planlist.WriteCSV(&b, rows, zone); err != nil {
		fail(w, 500, err)
		return
	}
	name := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' && r < 'A' || r > 'Z' && r < 'a' && r != '_' || r > 'z' {
			return '-'
		}
		return r
	}, c.Name)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="hcimig-list-%s-%s.csv"`, name, time.Now().In(zone).Format("20060102-1504")))
	w.Write(b.Bytes())
}
