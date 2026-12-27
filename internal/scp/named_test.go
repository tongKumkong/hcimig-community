package scp

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

// A new VM is looked for in SCP by its name, again and again until SCP lists it, for some with
// the source off. A page of 100 VMs takes SCP 1 to 2 s: in a pool of hundreds SCP is asked for
// the name, and for the whole list only when that is less.
func TestAVMIsLookedForByItsName(t *testing.T) {
	for _, c := range []struct {
		what    string
		others  int // VMs in the pool
		look    int // so many are looked for at the same time
		name    string
		noNames bool // SCP takes no name
		whole   bool // the list of the pool was read before
		most    int  // calls
	}{
		{"one in a pool of 450", 450, 1, "web", false, true, 1},
		{"one, and nothing is known of the pool", 450, 1, "web", false, false, 1},
		{"four in a pool of 450", 450, 4, "web", false, true, 4},
		{"thirty in a pool of 240", 150, 30, "web", false, true, 3 + 2*3}, // three by name before more came, and the list twice
		{"an SCP that takes no name", 150, 1, "web", true, true, 1 + 2},
		{"a name that is not ASCII", 150, 1, "เว็บ", false, true, 2},
	} {
		f := newFakeSCP(t)
		cl := f.client(t)
		f.noNames = c.noNames
		vm := func(id, name, mac string) {
			f.servers = append(f.servers, map[string]interface{}{"id": id, "name": name, "az_id": poolB, "project_id": adminID, "status": "stopped",
				"networks": []interface{}{map[string]interface{}{"vif_id": "net0", "mac_address": mac}}})
		}
		for i := 0; i < c.others; i++ {
			vm(fmt.Sprintf("other-%d", i), fmt.Sprintf("other-%d", i), "fe:fc:fe:00:00:01")
		}
		for i := 0; i < c.look; i++ {
			name := fmt.Sprintf("%s-%02d", c.name, i)
			vm("longer-"+name, name+"-old", "fe:fc:fe:00:00:01") // holds the name, too
			vm("case-"+name, strings.ToUpper(name)+"X", "fe:fc:fe:00:00:01")
			vm("new-"+name, name, "fe:fc:fe:00:00:02")
		}
		if c.whole {
			if _, err := cl.Servers(ctx(t), poolB, ""); err != nil {
				t.Fatal(err)
			}
		}
		before := len(f.callsMatching("GET /janus/20180725/servers?"))
		var all sync.WaitGroup
		for i := 0; i < c.look; i++ {
			all.Add(1)
			go func(name string) {
				defer all.Done()
				if s, err := cl.FindServer(ctx(t), poolB, name, []string{"FE-FC-FE-00-00-02"}, adminID); err != nil || s.ID != "new-"+name {
					t.Errorf("%s: %s: %q %v", c.what, name, s.ID, err)
				}
			}(fmt.Sprintf("%s-%02d", c.name, i))
		}
		all.Wait()
		if n := len(f.callsMatching("GET /janus/20180725/servers?")) - before; n > c.most || n == 0 {
			t.Errorf("%s: %d calls for lists of VMs, want at most %d", c.what, n, c.most)
		}
	}
	// Machines of one pool are looked for together while their sources serve.
	f := newFakeSCP(t)
	cl := f.client(t)
	got, err := cl.Named(ctx(t), poolA, "mig-web", "dup", "nobody")
	if len(got) != 3 || err != nil {
		t.Errorf("three names: %d VMs, %v", len(got), err)
	}
}
