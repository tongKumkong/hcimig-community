package scpdest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
)

// The source is off while a new VM is switched to its own disk. On SCP every order is a task
// of about 12 s, and showing the VM's record takes up to 13 s: nothing is ordered that the
// VM has already, and nothing is asked twice that no order changed.
func TestTheSwitchOrdersAndAsksOnlyWhatItMust(t *testing.T) {
	for _, c := range []struct {
		made, found string // the system as it was known at the creation, and as the adaptation found it
		macs        []string
		orders      string
		asks        int
		cores       int // of the source, where the VM copied with more
	}{
		{"Debian GNU/Linux 12", "Debian GNU/Linux 12", nil, "stop switch", 2, 0},
		{"Debian GNU/Linux 12", "Debian GNU/Linux 12", []string{"00:50:56:AA:BB:01"}, "stop switch", 2, 0}, // the address goes with the switch
		{"CentOS 7", "Ubuntu 22.04", nil, "stop switch config", 3, 0},
		{"CentOS 7", "CentOS 7", nil, "stop switch config", 3, 1},
		{"Microsoft Windows Server 2019 Standard", "Microsoft Windows Server 2019 Standard", nil, "stop switch", 2, 0}, // it has its type since before its first start
		{"Microsoft Windows Server 2016", "Microsoft Windows Server 2019 Standard", nil, "stop switch config", 3, 0},   // the source's platform had it wrong
		{"", "Microsoft Windows Server 2019 Standard", nil, "stop switch config", 3, 0},
		{"Microsoft Windows Server 2019 Standard", "Microsoft Windows Server 2019 Standard", nil, "stop switch config", 3, 1}, // both go in one
	} {
		d, f := driverAsking(t, nil, 50*time.Millisecond)
		spec := lostSpec(c.made)
		if c.cores == 0 {
			spec.CPUs = 2
		}
		vm := made(t, d, spec)
		before := len(f.Calls(""))
		if err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: c.found, Virtio: true, NICModel: "virtio", MACs: c.macs, CPUs: c.cores}); err != nil {
			t.Errorf("%s: %v", c.found, err)
			continue
		}
		if got := f.Record(vm.ID)["cores"]; c.cores > 0 && got != float64(c.cores) {
			t.Errorf("%s: %v cores, want %d", c.found, got, c.cores)
		}
		if orders, asks := ordersFor(vm, f.Calls("")[before:]); orders != c.orders || asks != c.asks {
			t.Errorf("%s: orders %q, want %q; the record was asked for %d times, want %d", c.found, orders, c.orders, asks, c.asks)
		}
		if f.Server("web01").Status != "stopped" || vm.GuestOS == "" || vm.NICModel != "virtio" {
			t.Errorf("%s: %s, %+v", c.found, f.Server("web01").Status, vm)
		}
		// The start that follows asks nothing before it: the switch has just shown the VM off.
		before = len(f.Calls(""))
		if err := d.Start(vm); err != nil {
			t.Errorf("%s: start: %v", c.found, err)
		}
		if calls := f.Calls("")[before:]; !strings.HasSuffix(calls[0], "/start?") || f.Server("web01").Status != "running" {
			t.Errorf("%s: the start: %v, and the VM is %s", c.found, calls, f.Server("web01").Status)
		}
		// Once more, as after a cutover that did not get through: nothing is changed again.
		if err := d.BootDisk(vm, dest.BootOptions{OS: c.found, Virtio: true, NICModel: "virtio", MACs: c.macs}); err != nil {
			t.Errorf("%s: again: %v", c.found, err)
		}
	}
}

// ordersFor names the orders among these calls, and counts the questions for the VM's record.
func ordersFor(vm *dest.VM, calls []string) (orders string, asks int) {
	var said []string
	for _, call := range calls {
		p := strings.SplitN(call, "?", 2)[0]
		switch {
		case p == "GET /janus/20220725/servers/"+vm.ID:
			asks++
		case strings.HasPrefix(p, "GET "):
		case strings.HasSuffix(p, "/stop"):
			said = append(said, "stop")
		case strings.HasSuffix(p, "/start"):
			said = append(said, "start")
		case strings.HasSuffix(p, "/config"):
			said = append(said, "config")
		case p == "PUT /janus/20210725/servers/"+vm.ID:
			said = append(said, "switch")
		case p == "PUT /janus/20180725/servers/"+vm.ID:
			said = append(said, "image")
		default:
			said = append(said, p)
		}
	}
	return strings.Join(said, " "), asks
}

// A Windows has its guest type since before the first start of its VM. An SCP that takes the
// switch only from a Linux VM says so once: the VMs made after that get the type at the switch.
func TestASwitchThatSCPTakesOnlyFromALinuxVM(t *testing.T) {
	const windows = "Microsoft Windows Server 2019 Standard"
	d, f := newDriver(t, nil)
	f.ToolsFirst = true
	n := 0
	vm := func() *dest.VM {
		n++
		spec := lostSpec(windows)
		spec.Name, spec.CPUs = fmt.Sprintf("web%02d", n), 2
		return made(t, d, spec)
	}
	first, second := vm(), vm()
	check := func(what string, vm *dest.VM, want string) {
		t.Helper()
		before := len(f.Calls(""))
		if err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: windows, Virtio: true, NICModel: "virtio", CPUs: 2}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got, _ := ordersFor(vm, f.Calls("")[before:]); got != want {
			t.Errorf("%s: orders %q, want %q", what, got, want)
		}
		rec := f.Record(vm.ID)
		if ap := rec["advance_param"].(map[string]interface{}); rec["_kernel"] != "windows" || !onVirtIO(rec) || ap["boot_order"] != "dc" {
			t.Errorf("%s: a %v VM, %v, disks %v", what, rec["_kernel"], ap, rec["disks"])
		}
	}
	check("the first one", first, "stop switch config switch config")
	check("one that was made before that", second, "stop config switch config")
	check("one that is made after it", vm(), "stop switch config")
}

// With more than four disks and CD drives SCP takes the switch of a Windows without its tools
// only while it is a Linux VM: such a VM has its type at the switch, and no order is refused.
func TestAWindowsWithManyDisksHasItsTypeAtTheSwitch(t *testing.T) {
	const windows = "Microsoft Windows Server 2019 Standard"
	for disks, want := range map[int]string{2: "stop switch", 3: "stop switch config", 6: "stop switch config"} {
		d, f := newDriver(t, nil)
		spec := lostSpec(windows)
		spec.CPUs = 2
		for len(spec.DiskMB) < disks {
			spec.DiskMB = append(spec.DiskMB, 2048)
		}
		vm := made(t, d, spec)
		if cds := f.Record(vm.ID)["cdroms"].([]interface{}); len(cds) != 2 { // the boot image, and the tools
			t.Fatalf("%d CD drives", len(cds))
		}
		before := len(f.Calls(""))
		if err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: windows, Virtio: true, NICModel: "virtio", CPUs: 2}); err != nil {
			t.Fatalf("%d disks: %v", disks, err)
		}
		if got, _ := ordersFor(vm, f.Calls("")[before:]); got != want {
			t.Errorf("%d disks: orders %q, want %q", disks, got, want)
		}
		if k := f.Record(vm.ID)["_kernel"]; k != "windows" {
			t.Errorf("%d disks: a %v VM at the end", disks, k)
		}
	}
}

// One that copies once more is a Linux VM again until its next switch. A VM that got its third
// disk only after it had its type is refused, and that says nothing of the next one.
func TestAWindowsWithManyDisksCopiesOnceMore(t *testing.T) {
	const windows = "Microsoft Windows Server 2019 Standard"
	d, f := newDriver(t, nil)
	vmWith := func(name string, disks ...int64) *dest.VM {
		spec := lostSpec(windows)
		spec.Name, spec.CPUs, spec.DiskMB = name, 2, disks
		return made(t, d, spec)
	}
	three, grown := vmWith("web01", 40960, 10240, 10240), vmWith("web02", 40960, 10240)
	f.SetField(grown.ID, "disks", f.Record(three.ID)["disks"])
	cut := func(vm *dest.VM) error {
		return d.BootDisk(vm, dest.BootOptions{Runs: true, OS: windows, Virtio: true, CPUs: 2})
	}
	for _, c := range []struct {
		what, want string
		vm         *dest.VM
		do         func(*dest.VM) error
	}{
		{"the first switch", "stop switch config", three, cut},
		{"back to the boot image", "config switch image start", three, d.Reimage},
		{"the second switch", "stop switch config", three, cut},
		{"a third disk since it was made", "stop switch config switch config", grown, cut},
	} {
		before := len(f.Calls(""))
		if err := c.do(c.vm); err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		rec := f.Record(c.vm.ID)
		if got, _ := ordersFor(c.vm, f.Calls("")[before:]); got != c.want || !onVirtIO(rec) || d.typeLate() {
			t.Errorf("%s: orders %q, want %q; disks %v, the type is given late from now on: %v", c.what, got, c.want, rec["disks"], d.typeLate())
		}
	}
}

// A Windows copies once more: neither the return to the boot image nor the second switch orders
// a guest type. One that was put on IDE disks gets VirtIO back from HCI only as a Linux VM.
func TestAWindowsThatCopiesOnceMoreKeepsItsType(t *testing.T) {
	const windows = "Microsoft Windows Server 2019 Standard"
	for _, c := range []struct {
		virtio        bool // of the first switch
		image, second string
	}{
		{true, "stop switch image start", "stop switch"},
		{false, "stop config switch image start", "stop switch config"},
	} {
		d, f := newDriver(t, nil)
		spec := lostSpec(windows)
		spec.CPUs = 2
		vm := made(t, d, spec)
		if err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: windows, Virtio: c.virtio, CPUs: 2, Start: true}); err != nil {
			t.Fatal(err)
		}
		f.ToolsFirst = !c.virtio
		before := len(f.Calls(""))
		if err := d.Reimage(vm); err != nil {
			t.Fatal(err)
		}
		f.ToolsFirst = false
		if got, _ := ordersFor(vm, f.Calls("")[before:]); got != c.image {
			t.Errorf("virtio=%v: back to the boot image: orders %q, want %q", c.virtio, got, c.image)
		}
		rec := f.Record(vm.ID)
		if ap := rec["advance_param"].(map[string]interface{}); !onVirtIO(rec) || ap["boot_order"] != "cd" || d.typeLate() {
			t.Errorf("virtio=%v: on the boot image: %v, disks %v, the type is given late from now on: %v", c.virtio, ap, rec["disks"], d.typeLate())
		}
		before = len(f.Calls(""))
		if err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: windows, Virtio: true, CPUs: 2}); err != nil {
			t.Fatal(err)
		}
		if got, _ := ordersFor(vm, f.Calls("")[before:]); got != c.second || f.Record(vm.ID)["_kernel"] != "windows" {
			t.Errorf("virtio=%v: the second switch: orders %q, want %q; a %v VM", c.virtio, got, c.second, f.Record(vm.ID)["_kernel"])
		}
	}
}

// SCP refuses the group of a new VM in the order that switches it to its own disk. Either it
// takes no group there, and the next VM is switched without; or that group is gone, which says
// nothing of the next one: its group goes with the switch again. An order for the group alone
// is 12 s more with the source off.
func TestAGroupThatSCPRefusesAtTheSwitch(t *testing.T) {
	for _, c := range []struct {
		what, group, next, in string
		alone                 bool // SCP takes no group there
	}{
		{"it takes none there", "grp-admin-mig", "grp-admin-default", "grp-admin-mig", true},
		{"the group is gone", "grp-gone", "grp-admin-mig", "grp-admin-mig", false},
	} {
		d, f, vm := lostRig(t, "Debian GNU/Linux 12")
		f.PlaceAlone = c.alone
		edits := func(group string) int {
			before := len(f.Calls("PUT "))
			d.AtSwitch(group, nil)
			if err := d.BootDisk(vm, dest.BootOptions{OS: "Debian GNU/Linux 12", Virtio: true}); err != nil {
				t.Errorf("%s: the switch: %v", c.what, err)
			}
			return len(f.Calls("PUT ")) - before
		}
		if n := edits(c.group); n != 2 {
			t.Errorf("%s: %d edits, want the refused one and one without the group", c.what, n)
		}
		if _, err := d.c.Place(context.Background(), vm.ID, c.group, nil); (err == nil) != c.alone {
			t.Errorf("%s: the group by itself: %v", c.what, err)
		}
		if n, in := edits(c.next), f.Server("web01").Group; n != 1 || in != c.in {
			t.Errorf("%s: the next switch took %d edits, and the VM is in %s, want 1 and %s", c.what, n, in, c.in)
		}
	}
}

// A person starts the new VM between hcimig's last look at it and its order to start it, which
// SCP refuses then: the VM runs, as it was to.
func TestAStartOfAVMThatSomebodyHasStarted(t *testing.T) {
	d, f, vm := lostRig(t, "Debian GNU/Linux 12")
	if err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: "Debian GNU/Linux 12", Virtio: true}); err != nil {
		t.Fatal(err)
	}
	f.Start("web01")
	if err := d.Start(vm); err != nil {
		t.Errorf("it runs: %v", err)
	}
	if err := d.stop(context.Background(), vm); err != nil || f.Server("web01").Status != "stopped" {
		t.Errorf("stopped again: %v %s", err, f.Server("web01").Status)
	}
}

// SCP takes an order and knows nothing of it from then on, while the source is off. The order
// is given once more soon, and then the driver says what is the matter.
func TestAnOrderThatSCPDoesNotBegin(t *testing.T) {
	for _, c := range []struct {
		what string
		lost int // so many of the orders are not begun
		done bool
	}{{"the second one is", 1, true}, {"none is", 99, false}} {
		d, f, vm := lostRig(t, "Debian GNU/Linux 12")
		f.OpenTasks = []map[string]string{{"status": "finish", "begin_time": "2026-12-26 20:54:06"}, {"status": "doing", "begin_time": "2026-12-26 20:21:46"},
			{"status": "doing", "begin_time": "2026-12-26 18:04:56"}, {"status": "failure", "begin_time": "2026-12-26 12:00:00"}}
		n := 0
		f.Lose = func(m, p string) string {
			if m == "PUT" && p == "/janus/20210725/servers/"+vm.ID {
				if n++; n <= c.lost {
					return "not-begun"
				}
			}
			return ""
		}
		start := time.Now()
		err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: "Debian GNU/Linux 12", Virtio: true})
		took := time.Since(start)
		if (err == nil) != c.done || n != 2 || errors.As(err, new(*dest.NotBegunError)) == c.done {
			t.Errorf("%s: %T %v after %d orders", c.what, err, err, n)
		}
		if !c.done && !strings.Contains(fmt.Sprint(err), "2 of its tasks have not ended, the oldest since 2026-12-26 18:04:56 by SCP's clock") {
			t.Errorf("%s: %v", c.what, err)
		}
		// 20 looks of 2 ms, then 40: not what any other lost task is waited for (5 s, twice).
		if took > 3*time.Second {
			t.Errorf("%s: %s", c.what, took)
		}
		// It is asked with an order that changes nothing whether it begins them again.
		if err := d.ProveOrders(vm); (err == nil) != c.done {
			t.Errorf("%s: asked whether it begins orders: %v", c.what, err)
		}
	}
}

// A hundred machines that are given up are a hundred new VMs to remove. Before the delete order
// SCP is always asked what stands under the id now; besides that, only what is not known.
func TestARemovalAsksOnlyWhatItMust(t *testing.T) {
	for _, off := range []bool{false, true} {
		d, f, vm := lostRig(t, "Debian GNU/Linux 12")
		want := "GET POST GET GET DELETE" // is it there, stop, is it off, what is it, delete
		if off {
			want = "GET GET DELETE"
			if err := d.Stop(vm); err != nil {
				t.Fatal(err)
			}
		}
		before := len(f.Calls(""))
		if err := d.Remove(vm); err != nil {
			t.Fatal(err)
		}
		var asked []string
		for _, c := range f.Calls("")[before:] {
			if !strings.Contains(c, "/tasks/") {
				asked = append(asked, strings.Fields(c)[0])
			}
		}
		if got := strings.Join(asked, " "); got != want {
			t.Errorf("off %v: %s, want %s", off, got, want)
		}
	}
}

// SCP's record is a moment behind the switch and still shows the boot image in the CD drive: it
// is asked for again, not switched again, which is another order of 12 s with the source off.
func TestARecordThatIsBehindIsAskedForAgain(t *testing.T) {
	d, f, vm := lostRig(t, "Debian GNU/Linux 12")
	shownWait = 2 * time.Second
	f.KeepCDs = 1
	switched, looks := 0, 0
	f.Under = func(m, p string) {
		switch {
		case m == "PUT" && p == "/janus/20210725/servers/"+vm.ID:
			switched++
		case m == "GET" && p == "/janus/20220725/servers/"+vm.ID && switched > 0:
			if looks++; looks == 2 {
				f.PutISO(vm.ID, "")
			}
		}
	}
	start := time.Now()
	err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: "Debian GNU/Linux 12", Virtio: true})
	if err != nil || switched != 1 || looks != 2 || time.Since(start) > time.Second {
		t.Errorf("%v, switched %d times, the record was asked for %d times after it, in %s", err, switched, looks, time.Since(start))
	}
}

// late has the stand-in for SCP show a VM as it was before the last order on it, to the first n
// looks after each order.
func late(f *scptest.Fake, id string, n int) {
	var was, is map[string]interface{} // before the last order; what an old answer hides
	left := 0
	show := func(rec map[string]interface{}) {
		for k, v := range rec {
			f.SetField(id, k, v)
		}
	}
	f.Under = func(m, p string) {
		if is != nil {
			show(is)
			is = nil
		}
		switch {
		case m != "GET" && strings.Contains(p, "/servers/"+id):
			was, left = copyOf(f.Record(id)).(map[string]interface{}), n
		case m == "GET" && p == "/janus/20220725/servers/"+id && left > 0:
			left--
			is = f.Record(id)
			show(was)
		}
	}
}

func copyOf(v interface{}) interface{} {
	switch v := v.(type) {
	case map[string]interface{}:
		out := map[string]interface{}{}
		for k, x := range v {
			out[k] = copyOf(x)
		}
		return out
	case []interface{}:
		var out []interface{}
		for _, x := range v {
			out = append(out, copyOf(x))
		}
		return out
	}
	return v
}

// SCP's record is a moment behind each order: the first look after the switch shows the network
// cards as they were before it. Sent back with one more change, they took away what the switch
// had brought: the source's addresses, the model, the networks of the new VM.
func TestARecordThatIsBehindDoesNotUndoTheCards(t *testing.T) {
	const mac = "00:50:56:aa:bb:01"
	for _, c := range []struct {
		model   string
		refused bool // SCP takes no cards with the switch: each change is an order of its own
		want    string
		orders  string
	}{
		{"virtio", false, mac + " virtio dvs-lan", "stop switch"},
		{"e1000", false, mac + " e1000 dvs-lan", "stop switch"},
		{"e1000", true, mac + " e1000 dvs-admin", "stop switch switch switch switch switch"}, // the networks are the hand-over's
	} {
		d, f, vm := lostRig(t, "Debian GNU/Linux 12")
		f.AddSwitch("dvs-lan", "lan", scptest.AdminID, scptest.PoolA)
		d.AtSwitch("", []scp.Network{{Kind: "classic", SwitchID: "dvs-lan", SwitchName: "lan"}})
		shownWait = 2 * time.Second
		late(f, vm.ID, 1)
		var orders []string
		f.Lose = func(m, p string) string {
			if m == "GET" {
				return ""
			}
			if !strings.HasSuffix(p, vm.ID) {
				orders = append(orders, p[strings.LastIndex(p, "/")+1:])
				return ""
			}
			orders = append(orders, "switch")
			if c.refused && len(orders) <= 3 { // with the networks, and without them
				return "403"
			}
			return ""
		}
		start := time.Now()
		err := d.BootDisk(vm, dest.BootOptions{Runs: true, OS: "Debian GNU/Linux 12", Virtio: true, NICModel: c.model, MACs: []string{mac}})
		f.Under("GET", "/") // the VM as it is
		card := f.Record(vm.ID)["networks"].([]interface{})[0].(map[string]interface{})
		got := fmt.Sprint(card["mac_address"], " ", card["model"], " ", card["device_id"])
		if o := strings.Join(orders, " "); err != nil || got != c.want || o != c.orders || vm.NICModel != c.model || vm.NICNote != "" || time.Since(start) > time.Second {
			t.Errorf("%s, refused %v: %v in %s; the card is %s, want %s; orders %q, want %q; %q %q", c.model, c.refused, err, time.Since(start), got, c.want, o, c.orders, vm.NICModel, vm.NICNote)
		}
	}
}
