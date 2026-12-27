package manager

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp"
)

// A machine was cut over through SCP and copies once more. In SCP's own project its new VM runs
// the boot image on the network for the copies again, and the next cutover gives it the final
// one. A VM that is a tenant's by then stays on the tenant's: when it does not report in, the
// record says where it is and what to do.
func TestANewVMOnSCPCopiesOnceMore(t *testing.T) {
	const own, vpc = "prod-net (classic)", "one-vpc / one-subnet (192.168.77.0/24)"
	for _, c := range []struct {
		target             *Target
		final, again, says string
	}{
		{&Target{Pool: "Pool-A", Cards: []CardTarget{{Network: own}}}, "classic:dvs-prod", "classic:dvs-admin", ""},
		{&Target{Pool: "Pool-A", Tenant: "tenant-one", Cards: []CardTarget{{Network: vpc}}}, "vpc:sub-1", "vpc:sub-1",
			"The last cutover handed it to tenant tenant-one, on " + vpc + ". If it does not reach the manager from there, give its network card another network in SCP, then start it from the boot image again"},
	} {
		m, f, j := madeThroughSCP(t, c.target)
		if err := os.WriteFile(filepath.Join(m.cfg.DistDir, "hcimig-boot.iso"), []byte("xx"+slotMarker+strings.Repeat(" ", slotSize+8)), 0o600); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		tune := m.scpTune
		m.scpTune = func(c *scp.Config) { tune(c); c.PollEvery = 2 * time.Millisecond } // nothing here counts the looks
		m.scpc.entry("scp").client = nil
		m.mu.Unlock()
		on := func(want, when string) {
			t.Helper()
			if s := f.Server(j.VM.Name); s.CardNetwork != want || s.Status != "running" {
				t.Errorf("%s, %s: the new VM is on %s and %s, want %s\n%s", c.target.Cards[0].Network, when, s.CardNetwork, s.Status, want, jobLog(m, j))
			}
		}
		lastCopyEnds(m, j)
		on(c.final, "cut over")
		m.mu.Lock()
		j.State, j.Receiver = "failed", ""
		err := m.reimage(j, "a test")
		began := time.Now().Add(-time.Hour)
		j.ProvisionedAt = &began
		m.warnLateVMs()
		m.applyJobNotes()
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		on(c.again, "from the boot image")
		if l := jobLog(m, j); !strings.Contains(l, "has not reported in") || strings.Contains(l, "The last cutover handed it to tenant") != (c.says != "") || !strings.Contains(l, c.says) {
			t.Errorf("%s: it does not report in, and the record says\n%s", c.target.Cards[0].Network, l)
		}
		lastCopyEnds(m, j)
		on(c.final, "cut over again")

		// Made anew, it is in SCP's own project again.
		m.mu.Lock()
		j.State, j.VM = "new", nil
		err = m.provision(j)
		in := tenantNets(j)
		m.mu.Unlock()
		if err != nil || in != "" {
			t.Errorf("%s: made again: %v, %q", c.target.Cards[0].Network, err, in)
		}
	}
}
