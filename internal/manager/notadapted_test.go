package manager

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// A cutover whose adaptation could change nothing (the system is on an
// encrypted volume, or no system was recognized) ends with the copy
// complete, but the job says so: in a field the console and the report
// read, in the timeline and in the log.
func TestCutoverThatAdaptedNothingSaysSo(t *testing.T) {
	for log, want := range map[string]string{
		"[finalize] RESULT virtio=yes\n[finalize] finished: guest adapted, no warnings":                                   "",
		"[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker":                                           "bitlocker",
		"[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker,luks":                                      "bitlocker,luks",
		"[finalize] RESULT adapted=none\n[finalize] no Linux or Windows installation recognized":                          "unknown",
		"[finalize] the system is on an encrypted volume; data copied, nothing adapted\n[finalize] RESULT encrypted=luks": "luks", // an image older than the adapted line
		"[finalize] no Linux or Windows installation recognized on the destination disks; data copied, nothing adapted":   "unknown",
	} {
		if got := notAdapted(log); got != want {
			t.Errorf("notAdapted(%q) = %q, want %q", log, got, want)
		}
	}
	var got dest.BootOptions
	dest.Register("na-test", func(map[string]string) (dest.Driver, error) { return recDriver{&got}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["n"] = &Destination{Name: "n", Driver: "na-test"}
	cut := func(id, log string) *Job {
		j := &Job{ID: id, Name: id, Destination: "n", State: "cutover", StartDest: true,
			VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true}}}
		m.Jobs[id] = j
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: log}, "")
		if j.State != "done" {
			t.Fatalf("%s: state %q (%s)", id, j.State, j.Detail)
		}
		return j
	}
	j := cut("enc", "[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker")
	if j.NotAdapted != "bitlocker" {
		t.Fatalf("field: %q", j.NotAdapted)
	}
	if l := strings.Join(j.Log, "\n"); !strings.Contains(l, "not adapted: the system is on an encrypted volume (BitLocker)") {
		t.Fatalf("log: %s", l)
	}
	if got.Virtio {
		t.Fatal("a system that was not adapted must stay on IDE")
	}
	// The report names it first among what is left to do.
	rs := m.reportData("enc")
	if len(rs) != 1 || rs[0].NotAdapted != "bitlocker" {
		t.Fatalf("report data: %+v", rs)
	}
	todo := rs[0].todo(reportWords["en"])
	if len(todo) == 0 || !strings.HasPrefix(todo[0], "Not adapted: the system is on an encrypted volume") {
		t.Fatalf("report to-do: %q", todo)
	}
	if j = cut("ok", "[finalize] RESULT virtio=yes"); j.NotAdapted != "" || strings.Contains(strings.Join(j.Log, "\n"), "not adapted: ") {
		t.Fatalf("an adapted system: %q %v", j.NotAdapted, j.Log)
	}
	// A repeated cutover that adapts the system clears the mark.
	j = cut("enc", "[finalize] RESULT virtio=yes")
	if j.NotAdapted != "" {
		t.Fatalf("after a second cutover: %q", j.NotAdapted)
	}
}

// A router is copied as it is and mostly knows its ports by the MAC addresses. The
// same ones are proposed, by name where its settings were seen to name a card.
func TestARouterKnowsItsPortsByTheMACAddresses(t *testing.T) {
	look := func(l ...inventory.NamedMAC) *inventory.GuestLook {
		return &inventory.GuestLook{Facts: &inventory.GuestFacts{NamedMACs: l}}
	}
	const (
		ports  = "Routers and firewalls often know their ports by the MAC address"
		names  = "the settings of this system name the MAC address of its network card eth1 (config.boot). The new VM needs the same address, or its ports can come up without their settings. The setting \"Keep the same MAC addresses\" of this machine does that"
		unseen = "no Linux or Windows was recognised on the copied disks (the source's platform calls it Other 5.x Linux (64-bit))"
	)
	at := time.Now().UTC()
	router := func(t *testing.T) (*Manager, *Job) {
		m, _ := testManager(t)
		j, n := restartWaitRig(t, m, "src", "gw07")
		n.Machine.OS = "Other 5.x Linux (64-bit)"
		return m, j
	}
	t.Run("its settings name a card", func(t *testing.T) {
		m, j := router(t)
		m.mu.Lock()
		for i := 0; i < 2; i++ { // the first address is a neighbour's
			looked(m, j, at.Add(time.Duration(i)*time.Minute), look(inventory.NamedMAC{MAC: "00:50:56:00:09:09", File: "hosts"}, inventory.NamedMAC{MAC: "00:50:56:00:00:02", File: "config.boot"}))
		}
		if preflightLines(j, names) != 1 || preflightLines(j, unseen) != 1 || preflightLines(j, ports) != 0 {
			t.Errorf("the check before starting:\n%s", strings.Join(j.Log, "\n"))
		}
		want := &keepMACFor{Why: "system", What: "config.boot", Card: "eth1", MAC: "00:50:56:00:00:02", By: "settings"}
		if got := m.cutoverCheckOf(j).KeepMACFor; !reflect.DeepEqual(got, want) || !reflect.DeepEqual(m.jobKinds(j), []string{"mac"}) {
			t.Errorf("%+v, in the list %v", got, m.jobKinds(j))
		}
		if points, _ := openKeys(m, j); !contains(points, "mac") {
			t.Errorf("left to do: %v", points)
		}
		// A look that could not mount its disk says nothing.
		looked(m, j, at.Add(time.Hour), &inventory.GuestLook{})
		if m.keepMACOf(j).What != "config.boot" {
			t.Error("forgotten")
		}
		m.mu.Unlock()
		if err := m.Action(j.ID, "settings", `{"keep_mac": true}`); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if points, _ := openKeys(m, j); !m.keepMACOf(j).On || m.jobKinds(j) != nil || contains(points, "mac") {
			t.Errorf("with the same addresses: %+v %v %v", m.keepMACOf(j), m.jobKinds(j), points)
		}
	})
	t.Run("nothing seen in its settings", func(t *testing.T) {
		m, j := router(t)
		m.mu.Lock()
		defer m.mu.Unlock()
		looked(m, j, at, look(inventory.NamedMAC{MAC: "00:50:56:00:09:09", File: "hosts"}))
		if preflightLines(j, unseen) != 1 || preflightLines(j, ports) != 1 || preflightLines(j, "the settings of this system") != 0 {
			t.Errorf("the check before starting:\n%s", strings.Join(j.Log, "\n"))
		}
		points, _ := openKeys(m, j)
		if got := m.keepMACOf(j); !reflect.DeepEqual(got, &keepMACFor{Why: "system", By: "settings"}) || m.jobKinds(j) != nil || contains(points, "mac") {
			t.Errorf("%+v, in the list %v, in the report %v", got, m.jobKinds(j), points)
		}
	})
	t.Run("a Linux", func(t *testing.T) {
		m, j := router(t)
		m.mu.Lock()
		defer m.mu.Unlock()
		g := look(inventory.NamedMAC{MAC: "00:50:56:00:00:02", File: "config.boot"})
		g.Platform, g.OS = "linux", "Debian GNU/Linux 12"
		looked(m, j, at, g)
		if m.keepMACOf(j) != nil || preflightLines(j, "MAC address") != 0 {
			t.Errorf("%+v\n%s", m.keepMACOf(j), strings.Join(j.Log, "\n"))
		}
	})
	// A disk image has no cards.
	if s := unadaptedAheadText("FreeBSD", &inventory.Machine{Platform: "image"}); strings.Contains(s, ports) {
		t.Error(s)
	}
}
