package scpdest

import (
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/askonce"
	"hcimig/internal/dest"
)

// A hundred new VMs are made through one SCP. What every creation asks first is asked once for
// all, except how much room is left, and asked again when it may have been wrong.
func TestCreationsShareTheLists(t *testing.T) {
	first, f := newDriver(t, nil)
	n, network := 0, "copy-net"
	// create does for one machine what the manager does, with a driver of its own.
	create := func() (string, error) {
		d := *first
		d.p = map[string]string{"pool": first.pool(), "network": network}
		n++
		spec, vm := lostSpec("Debian GNU/Linux 12"), (*dest.VM)(nil)
		spec.Name = fmt.Sprint("web", n)
		spec.ImageUp = func(int) {}
		at := len(f.Calls(""))
		var err error
		for _, step := range []func() error{
			func() error { return d.Check(spec) },
			func() error { _, _, err := d.FreeSpace(); return err },
			func() (err error) { vm, err = d.Create(spec); return err },
			func() error { f.SetField(vm.ID, "host_name", "node-2"); return d.BootImage(vm, spec) },
			func() error {
				node, err := d.RunningNode(vm)
				if err == nil && node != "node-2" {
					t.Errorf("it runs on %q", node)
				}
				return err
			},
		} {
			if err = step(); err != nil {
				break
			}
		}
		var asked []string
		for _, c := range f.Calls("")[at:] {
			p := strings.SplitN(c, "?", 2)[0]
			if p = p[strings.LastIndex(p, "/")+1:]; vm != nil && p == vm.ID {
				p = "record"
			} else if strings.HasPrefix(p, "task-") || p == "classic-bvswitches" {
				continue // as long as the order takes; the stand-in has no edges, and says so each time
			}
			asked = append(asked, p)
		}
		return strings.Join(asked, " "), err
	}
	const lists, orders = "storages projects classic-dvswitches images ", "config record start record"
	expect := func(what, want string) {
		t.Helper()
		if got, err := create(); err != nil || got != want {
			t.Errorf("%s: %v\nasked  %s\nwanted %s", what, err, got, want)
		}
	}
	if _, err := create(); err != nil { // with the upload of the image
		t.Fatal(err)
	}
	expect("after the upload", lists+orders)
	expect("the next one", orders)
	was := askonce.RoomFor
	askonce.RoomFor = 0
	expect("a while later", "storages "+orders)
	askonce.RoomFor = was

	// What an old list does not have is looked for in a new one before a VM is refused.
	network = "no-such-net"
	if got, err := create(); err == nil || got != "storages projects classic-dvswitches" {
		t.Errorf("a network that is not there: %v, asked %s", err, got)
	}
	network = "copy-net"
	expect("the lists of that look", "images hosts "+orders)
}

// The check of a destination asks for each list once, also where two of its lines are about it,
// and the next check asks again.
func TestACheckAsksForEachListOnce(t *testing.T) {
	d, f := newDriver(t, map[string]string{"storage_policy": "2_replica"})
	for n := 1; n <= 2; n++ {
		at := len(f.Calls(""))
		d.Checkup()
		times := map[string]int{}
		for _, c := range f.Calls("")[at:] {
			times[strings.SplitN(c, "?", 2)[0]]++
		}
		if len(times) < 6 {
			t.Errorf("check %d asked only for %v", n, times)
		}
		for path, k := range times {
			if k != 1 {
				t.Errorf("check %d: %s was asked for %d times", n, path, k)
			}
		}
	}
}
