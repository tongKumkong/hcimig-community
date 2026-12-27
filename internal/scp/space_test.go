package scp_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/scp"
	"hcimig/internal/spaceguard"
)

// A running VM is read from a snapshot that grows on the datastore of its disks.
// The datastore is looked at before the snapshot and while it is held; under the
// floor no snapshot is made. A VM that is off writes nothing.
func TestSourceKeepsTheDatastoreFree(t *testing.T) {
	ctx := context.Background()
	r := newDisks(t, 2)
	cfg := &spaceguard.Config{}
	r.f.SetDatastore(r.vm, "vs-prod", 1000<<10, 400<<10) // MB: 1000 GiB, 400 GiB used
	s, err := r.open(scp.SourceOptions{Space: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if b := s.SpaceBefore(); len(b) != 1 || b[0].Name != "vs-prod" || b[0].Capacity != 1000<<30 || b[0].Free != 600<<30 {
		t.Errorf("the look before the snapshot: %+v", b)
	}
	r.f.SetDatastore(r.vm, "vs-prod", 1000<<10, 980<<10)
	if now, err := s.Space(); err != nil || len(now) != 1 || now[0].Free != 20<<30 {
		t.Errorf("the look during the copy: %+v %v", now, err)
	}
	s.Close()
	if now, err := s.Space(); now != nil || err != nil {
		t.Errorf("after the copy: %+v %v", now, err)
	}

	posts := len(r.f.Calls("POST "))
	var low *spaceguard.LowError
	if _, err = r.open(scp.SourceOptions{Space: cfg, Final: true}); !errors.As(err, &low) || low.Store.Name != "vs-prod" || !low.Final {
		t.Fatalf("20 GiB free of 1000: %v", err)
	}
	if n := len(r.f.Calls("POST ")); n != posts {
		t.Errorf("%d calls that make something, for a copy that did not begin", n-posts)
	}
	if err := r.c.CheckSpace(ctx, r.vm, *cfg, true); !errors.As(err, &low) {
		t.Errorf("asked before a cutover: %v", err)
	}
	r.f.SetDatastore(r.vm, "vs-prod", 1000<<10, 400<<10)
	r.f.SetDatastore(r.vm, "vs-old", 1000<<10, 990<<10, "ide1")
	if err := r.c.CheckSpace(ctx, r.vm, *cfg, true); !errors.As(err, &low) || low.Store.Name != "vs-old" {
		t.Errorf("a disk whose record names its datastore and gives no id: %v", err)
	}
	r.f.SetDatastore(r.vm, "vs-prod", 1000<<10, 980<<10)
	r.c.SetSpace(cfg)
	if m, err := r.c.SourceInventory(ctx, r.vm); err != nil || !strings.Contains(strings.Join(m.Notes, "\n"), "vs-prod") {
		t.Errorf("the machine's description says nothing: %+v %v", m, err)
	}

	if err := r.c.Stop(ctx, r.vm, true); err != nil {
		t.Fatal(err)
	}
	if err := r.c.CheckSpace(ctx, r.vm, *cfg, true); err != nil {
		t.Errorf("a VM that is off: %v", err)
	}
	if s, err = r.open(scp.SourceOptions{Space: cfg}); err != nil {
		t.Fatalf("a VM that is off: %v", err)
	}
	if now, err := s.Space(); now != nil || err != nil {
		t.Errorf("a VM that is off: %+v %v", now, err)
	}
	s.Close()
}

// Every VM kept in sync has a reader that looks at it while it waits. One look is
// one request: with a second one for the firmware and the pool's datastores each
// time, a few hundred readers took a good part of SCP's time (the lab, 2026-12-27).
func TestALookAsksSCPOnce(t *testing.T) {
	ctx := context.Background()
	r := newDisks(t, 2)
	r.f.SetDatastore(r.vm, "vs-prod", 1000<<10, 980<<10)
	r.f.SetField(r.vm, "advance_param", map[string]interface{}{"bios": map[string]interface{}{"bios_type": "UEFI"}})
	r.c.SetSpace(&spaceguard.Config{})
	asked := func(f func(context.Context, string) (*inventory.Machine, error)) (*inventory.Machine, string) {
		t.Helper()
		n := len(r.f.Calls(""))
		m, err := f(ctx, r.vm)
		if err != nil {
			t.Fatal(err)
		}
		var l []string
		for _, c := range r.f.Calls("")[n:] {
			l = append(l, strings.TrimPrefix(strings.SplitN(c, "?", 2)[0], "GET /janus/"))
		}
		return m, strings.Join(l, " ")
	}
	one, stores := "20220725/servers/"+r.vm, "20180725/storages"
	was, got := asked(r.c.SourceInventory)
	if got != one+" "+stores || was.Firmware != "uefi" || len(was.Disks) != 2 || !strings.Contains(strings.Join(was.Notes, "\n"), "vs-prod") {
		t.Errorf("the whole description asked %q: %+v", got, was)
	}
	for i := 0; i < 3; i++ {
		if now, got := asked(r.c.SourceLook); got != one || !reflect.DeepEqual(now, was) {
			t.Errorf("a look asked %q: %+v", got, now)
		}
	}
	r.f.AddDisk(r.vm, 1)
	r.f.SetDatastore(r.vm, "vs-prod", 1000<<10, 400<<10)
	if now, got := asked(r.c.SourceLook); got != one || len(now.Disks) != 3 {
		t.Errorf("a look after a disk was added asked %q: %+v", got, now)
	}
	if now, got := asked(r.c.SourceInventory); got != one+" "+stores || strings.Contains(strings.Join(now.Notes, "\n"), "vs-prod") {
		t.Errorf("a look that somebody asked for takes the free space as it was: %q, %+v", got, now)
	}
}

// SCP does not say where the disks are, or only by a name, without the pool, and
// the datastores of several clusters have the same one: said once, and the copy
// goes on.
func TestSourceWithoutALookAtTheDatastore(t *testing.T) {
	for _, named := range []bool{false, true} {
		r := newDisks(t, 1)
		if named {
			r.f.SetDatastore(r.vm, "VirtualDatastore1", 1000<<10, 990<<10, "ide0")
			r.f.LeaveOut(r.vm, "az_id")
		}
		s, err := r.open(scp.SourceOptions{Space: &spaceguard.Config{}, PortWait: time.Second})
		if err != nil {
			t.Fatalf("named %v: %v", named, err)
		}
		s.Close()
		if r.said("free space") != 1 || s.SpaceBefore() != nil {
			t.Errorf("named %v: said %q, look %+v", named, r.lines, s.SpaceBefore())
		}
	}
}
