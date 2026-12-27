package vmware

import (
	"context"
	"sort"
	"strings"
	"time"
)

// Where each VM lives: datacenter, cluster, host, folder path, the network
// of each card and its datastores. The VM listing asks for the references
// (runtime.host, parent, datastore, the cards' backings it reads anyway);
// one more listing of the inventory's other objects (folders, datacenters,
// clusters, hosts, datastores, networks: a few thousand at most, however
// many VMs) gives their names and parents. That listing failing only
// leaves the names empty.

type entity struct {
	typ, name string
	parent    moRef
}

// entities lists the inventory objects other than VMs.
func (c *Client) entities(ctx context.Context) (map[string]entity, error) {
	view := "CreateContainerView"
	types := ""
	for _, t := range []string{"Folder", "Datacenter", "ComputeResource", "HostSystem", "Datastore", "Network"} {
		types += tag("type", t)
	}
	r, err := c.call(ctx, view, c.sc.ViewManager.xml("_this")+c.sc.RootFolder.xml("container")+types+tag("recursive", "true"))
	if err != nil {
		return nil, err
	}
	v := r.child("returnval").ref()
	defer func() {
		dctx, dcancel := ctxTimeout(time.Minute)
		c.call(dctx, "DestroyView", v.xml("_this"))
		dcancel()
	}()
	trav := `<selectSet xsi:type="TraversalSpec">` + tag("name", "traverseView") + tag("type", "ContainerView") +
		tag("path", "view") + tag("skip", "false") + `</selectSet>`
	out := map[string]entity{}
	err = c.retrieveEach(ctx, propSpec("ManagedEntity", "name", "parent")+objSpec(v, true, trav), func(oc objContent) error {
		out[oc.Ref.Value] = entity{typ: oc.Ref.Type, name: oc.Props["name"].str(), parent: oc.Props["parent"].ref()}
		return nil
	})
	return out, err
}

// place fills the origin fields of s from the VM's references.
func place(s *VMSummary, ents map[string]entity, parent, host moRef, datastores []*node, nics []nicDev) {
	if ents == nil {
		return
	}
	at := host.Value
	if h, ok := ents[host.Value]; ok {
		s.Host = h.name
		if p, ok := ents[h.parent.Value]; ok && p.typ == "ClusterComputeResource" {
			s.Cluster, at = p.name, h.parent.Value
		}
	}
	var folders []string
	for ref, n := parent, 0; ref.Value != "" && n < 64; n++ {
		e, ok := ents[ref.Value]
		if !ok {
			break
		}
		if e.typ == "Datacenter" {
			s.Datacenter = e.name
			if len(folders) > 0 {
				folders = folders[:len(folders)-1] // the datacenter's own "vm" folder
			}
			break
		}
		folders = append(folders, e.name)
		ref = e.parent
	}
	for a, b := 0, len(folders)-1; a < b; a, b = a+1, b-1 {
		folders[a], folders[b] = folders[b], folders[a]
	}
	s.Folder = strings.Join(folders, "/")
	for _, d := range datastores {
		if e, ok := ents[d.ref().Value]; ok {
			s.Datastores = append(s.Datastores, e.name)
		}
	}
	sort.SliceStable(nics, func(a, b int) bool { return nics[a].Key < nics[b].Key }) // card order
	for _, nic := range nics {
		name := nic.Network
		if e, ok := ents[nic.NetworkMo.Value]; ok && e.name != "" {
			name = e.name
		} else if e, ok := ents[nic.PGKey]; ok && e.name != "" {
			name = e.name
		}
		s.Networks = append(s.Networks, name)
		s.on = append(s.on, cardOn{group: nic.PGKey, name: nic.Network, host: host, at: at})
	}
}
