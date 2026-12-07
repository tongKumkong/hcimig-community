package manager

import (
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// recDriver records how the manager asks for the switch to disk.
type recDriver struct{ got *dest.BootOptions }

func (recDriver) Check(*dest.VMSpec) error                        { return nil }
func (recDriver) Create(*dest.VMSpec) (*dest.VM, error)           { return &dest.VM{ID: "1"}, nil }
func (recDriver) BootImage(*dest.VM, *dest.VMSpec) error          { return nil }
func (recDriver) Manual() bool                                    { return false }
func (d recDriver) BootDisk(_ *dest.VM, o dest.BootOptions) error { *d.got = o; return nil }

// The disk goes to VirtIO only when the guest adaptation said the guest can
// start from one, and never when the job asks for IDE.
func TestVirtioAfterCutover(t *testing.T) {
	var got dest.BootOptions
	dest.Register("rec-test", func(map[string]string) (dest.Driver, error) { return recDriver{&got}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["rec"] = &Destination{Name: "rec", Driver: "rec-test"}
	cases := []struct {
		name   string
		log    string
		ok     bool
		params map[string]string
		want   bool
	}{
		{"linux with the driver", "[finalize] RESULT virtio=yes (the guest can start from a VirtIO disk)", true, nil, true},
		{"linux without the driver", "[finalize] RESULT virtio=no (the disk stays on IDE)", true, nil, false},
		{"windows: no such line", "[finalize] Windows: boot-start enabled", true, nil, false},
		{"adaptation failed", "[finalize] RESULT virtio=yes", false, nil, false},
		{"operator keeps IDE", "[finalize] RESULT virtio=yes", true, map[string]string{"virtio": "off"}, false},
	}
	for _, c := range cases {
		j := &Job{ID: "j-" + c.name, Name: "vm", Destination: "rec", State: "cutover", StartDest: true, Params: c.params,
			VM: &dest.VM{ID: "1", Name: "vm"}, Spec: &dest.VMSpec{Name: "vm"}, Passes: []Pass{{Final: true}}}
		m.passDone(j, &transfer.SendResult{FinalizeOK: c.ok, FinalizeLog: c.log}, "")
		if j.Passes[0].Virtio != (c.want || (c.ok && c.log == "[finalize] RESULT virtio=yes" && c.params != nil)) {
			t.Errorf("%s: pass.Virtio = %v", c.name, j.Passes[0].Virtio)
		}
		if !c.ok {
			continue // the manager does not switch to disk after a failed adaptation
		}
		got = dest.BootOptions{}
		j.State = "cutover"
		if err := m.bootDestination(j); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Virtio != c.want || !got.Start {
			t.Errorf("%s: BootDisk got %+v, want virtio=%v start=true", c.name, got, c.want)
		}
	}
}

// A job that keeps the source's MAC addresses asks for them at the switch
// to the new VM's own disk; any other job asks for none.
func TestSourceMACsAreAskedForAtTheSwitch(t *testing.T) {
	var got dest.BootOptions
	dest.Register("rec-mac-test", func(map[string]string) (dest.Driver, error) { return recDriver{&got}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["rec"] = &Destination{Name: "rec", Driver: "rec-mac-test"}
	for _, keep := range []bool{true, false} {
		spec := &dest.VMSpec{Name: "vm", NICs: []dest.NICSpec{{MAC: "00:50:56:aa:bb:01"}, {MAC: "00:50:56:aa:bb:02"}}}
		if !keep {
			spec.NICs = []dest.NICSpec{{}, {}}
		}
		j := &Job{ID: "j", Name: "vm", Destination: "rec", State: "cutover", StartDest: true, KeepMAC: keep,
			VM: &dest.VM{ID: "1", Name: "vm"}, Spec: spec, Passes: []Pass{{Final: true, OK: true}}}
		got = dest.BootOptions{}
		if err := m.bootDestination(j); err != nil {
			t.Fatal(err)
		}
		if keep && (len(got.MACs) != 2 || got.MACs[0] != "00:50:56:aa:bb:01" || got.MACs[1] != "00:50:56:aa:bb:02") {
			t.Fatalf("keep: %+v", got)
		}
		if !keep && len(got.MACs) != 0 {
			t.Fatalf("no keep: %+v", got)
		}
	}
}
