package scp

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestLive reads from a real SCP. It runs only when HCIMIG_SCP_LIVE=1 and
// SCP_URL, SCP_AK and SCP_SK are in the environment; it changes nothing
// there and prints counts, never names or keys.
func TestLive(t *testing.T) {
	if os.Getenv("HCIMIG_SCP_LIVE") != "1" {
		t.Skip("set HCIMIG_SCP_LIVE=1 with SCP_URL, SCP_AK, SCP_SK to read from a real SCP")
	}
	c, err := New(Config{URL: os.Getenv("SCP_URL"), AccessKey: os.Getenv("SCP_AK"), SecretKey: os.Getenv("SCP_SK"),
		Fingerprint: os.Getenv("SCP_FINGERPRINT"), Insecure: os.Getenv("SCP_INSECURE") == "1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	v, err := c.Version(ctx)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	t.Logf("version %+v", v)
	pools, err := c.Pools(ctx)
	if err != nil {
		t.Fatalf("pools: %v", err)
	}
	clusters, err := c.Clusters(ctx)
	if err != nil {
		t.Fatalf("clusters: %v", err)
	}
	hosts, err := c.Hosts(ctx)
	if err != nil {
		t.Fatalf("hosts: %v", err)
	}
	tenants, err := c.Tenants(ctx)
	if err != nil {
		t.Fatalf("tenants: %v", err)
	}
	admin, err := c.AdminTenant(ctx)
	if err != nil {
		t.Fatalf("admin tenant: %v", err)
	}
	t.Logf("pools %d, clusters %d, hosts %d, tenants %d, admin project found %v", len(pools), len(clusters), len(hosts), len(tenants), admin.ID != "")
	for _, p := range pools {
		t.Logf("pool type %s status %s version %s", p.Type, p.Status, p.Version)
	}
	for _, cl := range clusters {
		ok, why := Room(cl, Need{Count: 10, Cores: 2, MemoryMB: 4096})
		t.Logf("cluster room for 10 small VMs: %v %s", ok, why)
	}
	images, err := c.Images(ctx, "")
	if err != nil {
		t.Fatalf("images: %v", err)
	}
	active, isos := 0, 0
	for _, im := range images {
		if im.Status == "active" {
			active++
		}
		if im.DiskFormat == "ISO" {
			isos++
		}
	}
	t.Logf("images %d (active %d, ISO %d)", len(images), active, isos)
	for _, p := range pools {
		if p.Type != "hci" {
			continue
		}
		nets, err := c.Networks(ctx, "", p.ID)
		if err != nil {
			t.Fatalf("admin networks: %v", err)
		}
		kinds := map[string]int{}
		for _, n := range nets {
			kinds[n.Kind]++
		}
		t.Logf("admin project networks in an hci pool: %v", kinds)
	}
	// The test tenant, when it exists: quotas, networks, groups, and the fit question.
	var tid string
	for _, tn := range tenants {
		if tn.Name == "hcimig-test" {
			tid = tn.ID
		}
	}
	if tid == "" {
		t.Log("no tenant named hcimig-test: quota and network reads skipped")
		return
	}
	q, err := c.Quotas(ctx, tid)
	if err != nil {
		t.Fatalf("quotas: %v", err)
	}
	for _, p := range pools {
		if p.Type != "hci" {
			continue
		}
		pq := q.Pool(p.ID)
		t.Logf("tenant quota in a pool: %+v", pq)
		ok, why := Fit(q, p.ID, Need{Count: 3, Cores: 2, MemoryMB: 4096})
		t.Logf("3 small VMs fit: %v %s", ok, why)
		ok, why = Fit(q, p.ID, Need{Count: 30, Cores: 2, MemoryMB: 4096})
		t.Logf("30 small VMs fit: %v %s", ok, why)
		vpcs, err := c.VPCs(ctx, tid, p.ID)
		if err != nil {
			t.Fatalf("vpcs: %v", err)
		}
		groups, err := c.Groups(ctx, tid, p.ID)
		if err != nil {
			t.Fatalf("groups: %v", err)
		}
		sw, err := c.ClassicSwitches(ctx, tid, p.ID)
		if err != nil {
			t.Fatalf("classic switches: %v", err)
		}
		srv, err := c.Servers(ctx, p.ID, tid)
		if err != nil {
			t.Fatalf("servers: %v", err)
		}
		t.Logf("in this pool: vpcs %d, groups %d, classic switches %d, VMs %d", len(vpcs), len(groups), len(sw), len(srv))
		nets, err := c.Networks(ctx, tid, p.ID)
		if err != nil {
			t.Fatalf("networks: %v", err)
		}
		for _, n := range nets {
			t.Logf("  network for a card: kind %s, dhcp %v, ranges %d", n.Kind, n.DHCP, len(n.Ranges))
		}
		if len(nets) == 0 {
			t.Log("  " + NoNetworkText("hcimig-test", "this pool"))
		}
		timgs, err := c.Images(ctx, tid)
		if err != nil {
			t.Fatalf("tenant images: %v", err)
		}
		t.Logf("  tenant images %d", len(timgs))
		for _, vp := range vpcs {
			subs, err := c.Subnets(ctx, tid, vp.ID)
			if err != nil {
				t.Fatalf("subnets: %v", err)
			}
			t.Logf("  subnets in a vpc: %d", len(subs))
		}
		for _, s := range srv {
			var macs []string
			for _, cd := range s.Cards {
				macs = append(macs, cd.MAC)
			}
			found, err := c.FindServer(ctx, p.ID, s.Name, macs)
			t.Logf("  find a VM by name and MAC: same id %v, err %v", found.ID == s.ID, err)
		}
	}
}
