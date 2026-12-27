package hci

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/compat"
	"hcimig/internal/dest"
)

// A hundred new VMs are made on one HCI. What every creation asks first is asked once for all,
// except how much room is left, and asked again when it may have been wrong.
func TestCreationsShareTheLists(t *testing.T) {
	quick(t)
	s := newLostSite(t, "")
	s.f.hosts = hostList()
	iso := []byte("boot image")
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-shared.iso", Size: int64(len(iso)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(iso)), nil }}, nil
	})
	t.Cleanup(func() {
		dest.SetSiteImage(nil)
		dropIdle(time.Now().Add(time.Minute))
	})
	n, store := 0, "DS1"
	// create does for one machine what the manager does, with a driver of its own.
	create := func() (string, error) {
		c, err := sharedClient(s.c.base, "admin", probePass, "", s.c.tr)
		if err != nil {
			t.Fatal(err)
		}
		d := &driver{p: map[string]string{"storage": store, "network": "DefaultEdge"}, c: c, tl: s.c.tr}
		n++
		spec, vm := lostSpec("CentOS 7"), (*dest.VM)(nil)
		spec.Name = fmt.Sprint("web", n)
		s.f.calls = nil
		for _, step := range []func() error{
			func() error { return d.Check(spec) },
			func() error { _, err := d.Cluster(); return err },
			func() error { _, _, err := d.FreeSpace(); return err },
			func() (err error) { vm, err = d.Create(spec); return err },
			func() error { return d.BootImage(vm, spec) },
			func() error {
				node, err := d.RunningNode(vm)
				if node != "host-2" {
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
		for _, c := range s.f.calls {
			asked = append(asked, c[strings.LastIndex(c, "/")+1:])
		}
		return strings.Join(asked, " "), err
	}
	const lists, orders = "storagetree policy_list evswitches vlan-groups isolist host_list ", "gen_mac_addr create process start vm_status"
	expect := func(what, want string) {
		t.Helper()
		if got, err := create(); err != nil || got != want {
			t.Errorf("%s: %v\nasked  %s\nwanted %s", what, err, got, want)
		}
	}
	if _, err := create(); err != nil { // with the upload of the image
		t.Fatal(err)
	}
	expect("the next one", "host_list "+orders) // the one before took its share of a node
	was := askonce.RoomFor
	askonce.RoomFor = 0
	expect("a while later", "host_list storagetree "+orders)
	askonce.RoomFor = was

	// What an old list does not have is looked for in a new one before a VM is refused.
	name := func(name string) {
		for _, st := range s.f.stores {
			if st["id"] == "store-1" {
				st["name"], store = name, name
			}
		}
	}
	name("DS-new")
	if got, err := create(); err != nil || !strings.HasPrefix(got, "storagetree policy_list ") {
		t.Errorf("a datastore that has a new name: %v, asked %s", err, got)
	}
	store = "DS-none"
	if got, err := create(); err == nil || got != "storagetree" {
		t.Errorf("a datastore that is not there: %v, asked %s", err, got)
	}

	// HCI refuses a creation: what it was planned from may be the reason.
	name("DS1")
	s.f.failCreate = "The network does not exist"
	if _, err := create(); err == nil {
		t.Error("no error")
	}
	s.f.failCreate = ""
	expect("after a refusal", lists+orders)
}

// A person waits for the check of a destination. It asks for each list once, also where two of
// its lines are about it, and the preparation of the boot image that follows goes on with its
// sign-in and its lists.
func TestACheckAsksForEachListOnce(t *testing.T) {
	quick(t)
	f, u := newProbeFake(t)
	iso := []byte("boot image")
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-check.iso", Size: int64(len(iso)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(iso)), nil }}, nil
	})
	t.Cleanup(func() {
		dest.SetSiteImage(nil)
		dropIdle(time.Now().Add(time.Minute))
	})
	params := map[string]string{"storage": "DS1", "network": "DefaultEdge"}
	for n := 1; n <= 2; n++ { // the second check is a new one: it signs in and asks anew
		f.calls = nil
		if r := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Params: params}); r.Get("networks").Status != compat.OK {
			t.Fatalf("%+v", r)
		}
		d, err := New(map[string]string{"url": u, "_user": "admin", "_pass": probePass, "storage": "DS1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.(*driver).PrepareImage(nil); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{pathStorages, pathPolicies, pathEdges, pathGroups, pathSwitches, pathImages} {
			times := 0
			for _, c := range f.calls {
				if c == "GET "+path {
					times++
				}
			}
			if times != 1 {
				t.Errorf("check %d: %s was asked for %d times", n, path, times)
			}
		}
		if f.tickets != n {
			t.Errorf("%d sign-ins after %d checks", f.tickets, n)
		}
	}
}

// The answers to many creations are lost at the same time, as when HCI's web service starts
// anew. All who look for their VM then share a list, one that was asked for after they came.
func TestCreationsThatLostTheirAnswerLookTogether(t *testing.T) {
	quick(t)
	const many = 10
	s := newLostSite(t, "")
	t.Cleanup(func() { dropIdle(time.Now().Add(time.Minute)) })
	lists := 0
	first, others := make(chan struct{}), make(chan struct{})
	s.f.lose = func(_, path string) string {
		if path == vmListPath {
			if lists++; lists == 1 {
				close(first)
				<-others
			}
		}
		return ""
	}
	var came, over sync.WaitGroup
	look := func(i int) {
		defer over.Done()
		c, err := sharedClient(s.c.base, "admin", probePass, "", s.c.tr)
		came.Done()
		if err != nil {
			t.Error(err)
			return
		}
		if vm, _, err := c.vmMade(&dest.VM{Name: fmt.Sprintf("web%02d", i)}, 1); vm != nil || err != nil {
			t.Errorf("VM %d: %+v, %v", i, vm, err)
		}
	}
	if _, err := sharedClient(s.c.base, "admin", probePass, "", s.c.tr); err != nil { // the sign-in
		t.Fatal(err)
	}
	over.Add(many)
	came.Add(many)
	go look(0)
	<-first
	for i := 1; i < many; i++ {
		go look(i)
	}
	came.Wait()
	time.Sleep(20 * time.Millisecond) // until they wait
	close(others)
	over.Wait()
	// The second serves all that came during the first; a third for one that was slow.
	if lists > 3 {
		t.Fatalf("%d lists of all VMs for %d creations", lists, many)
	}
}
