package scp_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
)

// An SCP that carries out its orders and leaves their tasks on "waiting", cannot
// show them, or ends them as failed (all seen on 6.12): what it shows of the
// thing itself ends each of them, given once. A task that fails for a reason
// still counts.
func TestOrdersWhoseTasksStay(t *testing.T) {
	for _, k := range [][3]string{{"waiting", "", `still says "waiting"`}, {"500", "", "could not show the record of its own task"},
		{"failure", scptest.LogLost, "ended as failed (" + scptest.LogLost}, {"failure", "", "ended as failed (without a reason)"}} {
		k := k
		t.Run(k[0]+k[1], func(t *testing.T) {
			ordersWithoutTasks(t, k[2], func() (string, string) { return k[0], k[1] })
		})
	}
}

func ordersWithoutTasks(t *testing.T, though string, says func() (string, string)) {
	f := scptest.New(t)
	f.TaskSays = says
	c := tagClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // far less than a task is followed for
	defer cancel()
	var said []string
	ctx = scp.Telling(ctx, func(m string) { said = append(said, m) })
	step := func(what, order string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if n := len(f.Calls(order)); n != 1 {
			t.Errorf("%s: ordered %d times", what, n)
		}
		if len(said) != 1 || !strings.Contains(said[0], "SCP carried out the order (") || !strings.Contains(said[0], though) {
			t.Errorf("%s: said %q", what, said)
		}
		said = nil
	}
	file := bytes.Repeat([]byte("boot"), 1000)
	im, err := c.EnsureImage(ctx, scp.ImageSpec{Name: "hcimig-test.iso", PoolIDs: []string{scptest.PoolA}, Description: "test"}, bytes.NewReader(file), int64(len(file)))
	step("the upload of an image", "POST /janus/20180725/images", err)

	spec := scp.ConfigSpec{Name: "web01", PoolID: scptest.PoolA, DatastoreID: scptest.DatastoreA, Cores: 1, MemoryMB: 1024, DiskMB: []int64{10240}, VirtIO: true, OS: scp.LinuxOS,
		Cards: []scp.ConfigCard{{SwitchID: "dvs-admin", Connected: true}}}
	vm, err := c.CreateFromConfig(ctx, spec)
	step("a creation", "POST /janus/20180725/servers/config", err)
	if vm.ID == "" || len(vm.Disks) != 1 || len(vm.Cards) != 1 || vm.Cards[0].MAC == "" {
		t.Fatalf("the VM as it was read: %+v", vm)
	}
	var no *scp.TaskError
	f.FailCreate = "no room"
	if _, err := c.CreateFromConfig(ctx, spec); !errors.As(err, &no) || said != nil {
		t.Errorf("a creation that fails: %v, said %q", err, said)
	}

	step("a start", "POST /janus/20180725/servers/"+vm.ID+"/start", c.Start(ctx, vm.ID))
	// Where the task cannot be read, the VM is looked at next.
	if calls := f.Calls(""); says2(says) == "500" {
		for i, call := range calls {
			if strings.HasSuffix(strings.SplitN(call, "?", 2)[0], "/start") && !strings.HasPrefix(calls[i+2], "GET /janus/20220725/servers/"+vm.ID) {
				t.Errorf("after the order to start: %v", calls[i:])
			}
		}
	}
	step("a power-off", "POST /janus/20180725/servers/"+vm.ID+"/stop", c.Stop(ctx, vm.ID, true))
	_, _, err = c.AddTags(ctx, vm.ID, []string{"env=prod"})
	step("a tag", "PUT /janus/20210725/servers/"+vm.ID, err)
	step("the hand-over to a tenant", "POST /janus/20190725/servers/"+vm.ID+"/allocation", c.Allocate(ctx, vm.ID, scptest.Tenant1))
	if s := f.Server("web01"); s.Project != scptest.Tenant1 {
		t.Errorf("handed over: %+v", s)
	}
	step("a deletion", "DELETE /janus/20180725/servers/"+vm.ID, c.DeleteServer(ctx, vm.ID, "web01", false))
	step("the deletion of an image", "DELETE /janus/20180725/images/"+im.ID, c.DeleteImage(ctx, im.ID))
	if left := f.Images()["hcimig-test.iso"]; left != "" {
		t.Errorf("the image is still there: %s", left)
	}
}

func says2(f func() (string, string)) string { s, _ := f(); return s }

// An order that SCP answers with HTTP 500 is not refused by that: SCP 6.12 had
// begun three of them before it said so. Only a text that names why SCP will not
// do it is its no. An edit is looked for, and given again when it does not show.
func TestAnErrorOfSCPsOwnMakingIsNotItsNo(t *testing.T) {
	f := scptest.New(t)
	c := tagClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	vm, err := c.CreateFromConfig(ctx, scp.ConfigSpec{Name: "web01", PoolID: scptest.PoolA, DatastoreID: scptest.DatastoreA, Cores: 1, MemoryMB: 1024,
		DiskMB: []int64{10240}, VirtIO: true, OS: scp.LinuxOS, Cards: []scp.ConfigCard{{SwitchID: "dvs-admin", Connected: true}}})
	if err != nil {
		t.Fatal(err)
	}
	how := ""
	f.Lose = func(m, p string) string {
		h := how
		if m == "GET" {
			return ""
		}
		how = ""
		return h
	}
	how = "500"
	if err := c.Start(ctx, vm.ID); !scp.Unanswered(err) || !strings.Contains(err.Error(), "SCP did not answer POST") || !strings.Contains(err.Error(), "HTTP 500 "+scptest.Busy500) {
		t.Errorf("a start answered with HTTP 500: %v", err)
	}
	how = "late"
	if err := c.Start(ctx, vm.ID); !scp.Unanswered(err) || scp.OwnError(err) || strings.Contains(err.Error(), "permission") || !strings.Contains(err.Error(), "HTTP 403 Request timed out (SCP may be overloaded") {
		t.Errorf("a start answered with HTTP 403 and that the time was over: %v", err)
	}
	edits := func() int { return len(f.Calls("PUT /janus/20180725/servers/" + vm.ID + "/config")) }
	for _, k := range []struct {
		how   string
		cores int
		calls int // that reached SCP
	}{{"done-500", 2, 1}, {"500", 12, 1}, {"done-502", 4, 1}, {"done-late", 6, 1}, {"late", 10, 1}} {
		before := edits()
		how = k.how
		if err := c.SetCores(ctx, vm.ID, k.cores, 1); err != nil || edits()-before != k.calls {
			t.Errorf("an edit, %s: %v, %d reached SCP", k.how, err, edits()-before)
		}
	}
	var no *scp.Error
	f.FailCores = "The number of cores is not supported on this node."
	if err := c.SetCores(ctx, vm.ID, 8, 1); err == nil || scp.Unanswered(err) {
		t.Errorf("a refusal: %v", err)
	}
	how = "403"
	if err := c.Start(ctx, vm.ID); !errors.As(err, &no) || scp.Unanswered(err) {
		t.Errorf("a no: %v", err)
	}
}
