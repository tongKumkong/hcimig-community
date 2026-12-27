package hci

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// What HCI does not answer.
//
// HCI's web service restarts, its address moves to another node, the line
// to it drops for ten seconds: an answer is then missing. That is not HCI's
// no, and it used to be taken for one. The switch of a Windows VM read it as
// "HCI refuses VirtIO" and put the disks on IDE, a creation left a VM nobody
// knew of, and a cutover failed with its new VM switched and powered off.
//
// A call now ends in one of three ways: done, refused in HCI's own words
// (Refused), or unanswered. A question that is unanswered is asked again
// (Client.wait). An order that is unanswered is looked for first in what HCI
// shows: the VM's settings, its power state, the list of VMs. It is given
// again only when HCI shows that it was not carried out, and the creation of
// a VM is never given again here: two VMs would be worse than none.

// The waits (tests shorten them).
var (
	// outageWait: how long one question is asked again. The web service of
	// a node restarts in seconds; its address moves to another node within
	// a minute or two.
	outageWait = 3 * time.Minute
	// askPauses: between the tries of a question; the last one repeats.
	askPauses = []time.Duration{1500 * time.Millisecond, 3 * time.Second, 5 * time.Second, 10 * time.Second}
	// orderSettles: how long an order whose answer was lost is watched for
	// in what HCI shows before it counts as not carried out.
	orderSettles = 20 * time.Second
	// refusedAgain: the pause before an edit is asked once more that HCI
	// refused for a reason that may be one of the moment.
	refusedAgain = 10 * time.Second
	taskPoll     = 1500 * time.Millisecond
	statusPoll   = 2 * time.Second
	// taskTells: how long a task stays at one point before the record says so;
	// after twice that again, and so on.
	taskTells = 2 * time.Minute
)

// Refused is HCI's own no, in its words: a call it did not do, or a task it
// says failed.
type Refused struct{ Msg string }

func (e *Refused) Error() string { return e.Msg }

func refused(err error) bool {
	var r *Refused
	return errors.As(err, &r)
}

// unanswered: HCI gave no answer, or something came back that is not one of
// HCI's (a proxy's page). Whether it did what was asked is not known.
type unanswered struct {
	err error
	// sent: the call may have reached HCI. false: there was no connection.
	sent bool
	// odd: HCI's web server answers, only not in the form this version
	// knows: asking again brings the same.
	odd bool
}

func (e *unanswered) Error() string { return e.err.Error() }
func (e *unanswered) Unwrap() error { return e.err }

// Is: worth asking again later, which an answer in another form is not: it
// would come again, for ever, and nobody would be told.
func (e *unanswered) Is(target error) bool { return target == dest.ErrNoAnswer && !e.odd }

// overdue: HCI's task still runs, and was waited for without progress for as
// long as it is waited for.
type overdue struct{ error }

// stillMaking is an overdue creation of a VM, which may yet be made.
type stillMaking struct{ error }

func (e *stillMaking) Is(target error) bool { return target == dest.ErrStillMaking }

// notMade is HCI's word that a creation, asked about later, has failed.
type notMade struct{ error }

func (e *notMade) Is(target error) bool { return target == dest.ErrNotMade }
func (e *notMade) Unwrap() error        { return e.error }

// silent: err says that HCI is not answering now (worth asking again).
func silent(err error) bool {
	var u *unanswered
	return errors.As(err, &u) && !u.odd
}

// lost: whether the order that ended in err was carried out is not known.
func lost(err error) bool {
	var u *unanswered
	return errors.As(err, &u) && u.sent
}

// noConnection: the call ended before anything was sent.
func noConnection(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// proxied: an HTTP status that a server in front of HCI's own service gives
// for it, or that one node of HCI gives for another it cannot reach (595 to
// 599).
func proxied(status int) bool {
	return status >= 502 && status <= 504 || status >= 595 && status <= 599
}

// patiently is this client for an operation on a VM: what HCI does not
// answer is asked again for up to outageWait.
func (c *Client) patiently() *Client {
	p := *c
	p.wait = outageWait
	return &p
}

// once is this client for a caller that asks again itself.
func (c *Client) once() *Client {
	p := *c
	p.wait = 0
	return &p
}

// patient is the driver's client for an operation on a VM. The sign-in, too,
// is tried again while HCI does not answer; never one that HCI refused.
func (d *driver) patient() (*Client, error) {
	c, err := d.client()
	for start, i := time.Now(), 0; silent(err) && time.Since(start) < outageWait; i++ {
		time.Sleep(askPause(i))
		c, err = d.client()
	}
	if err != nil {
		return nil, err
	}
	return c.patiently(), nil
}

func askPause(i int) time.Duration {
	if i >= len(askPauses) {
		i = len(askPauses) - 1
	}
	return askPauses[i]
}

// ask puts a question, again and again while HCI does not answer it, for as
// long as this client waits.
func (c *Client) ask(once func() (int, string, error)) (int, string, error) {
	start := time.Now()
	status, msg, err := once()
	if c.wait <= 0 || !silent(err) {
		return status, msg, err
	}
	c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI does not answer (%v): asked again for up to %s", err, c.wait), nil)
	for i := 0; silent(err) && time.Since(start) < c.wait; i++ {
		time.Sleep(askPause(i))
		status, msg, err = once()
	}
	if silent(err) {
		return status, msg, fmt.Errorf("HCI did not answer for %s: %w", time.Since(start).Round(time.Second), err)
	}
	c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI answers again after %s", time.Since(start).Round(time.Second)), nil)
	return status, msg, err
}

// settles looks whether what an order asked for is there: every statusPoll,
// for up to orderSettles from the first answer on. A look that fails ends it
// (a patient client has asked for outageWait then).
func settles(there func() (bool, error)) (bool, error) {
	var end time.Time
	for {
		asked := time.Now()
		yes, err := there()
		took := time.Since(asked)
		if yes || err != nil {
			return yes, err
		}
		if end.IsZero() {
			end = time.Now().Add(orderSettles)
		} else if time.Now().After(end) {
			return false, nil
		}
		time.Sleep(askonce.Pause(statusPoll, took))
	}
}

// happened says whether an order that ended in err was carried out all the
// same. One that never reached HCI is not watched for: only until HCI
// answers again.
func happened(err error, look func() (bool, error)) (bool, error) {
	if silent(err) && !lost(err) {
		return look()
	}
	return settles(look)
}

// orderTries: how often an order without an answer is given, each time only
// after HCI showed that it was not carried out.
const orderTries = 4

// ended is the error of an order that is not given again: HCI's own no; or,
// when HCI did not answer it, that, and never something that reads like a no
// (look: why HCI could not say what became of it; nil: it says it was not
// carried out).
func ended(err, look error, tries int) error {
	switch {
	case look != nil:
		return &unanswered{err: fmt.Errorf("%v (whether the order before was carried out is not known)", look), sent: true}
	case refused(err):
		return err
	}
	return &unanswered{err: fmt.Errorf("HCI did not answer the order, %d times: %v", tries, err), sent: true}
}

// foundDone is the quiet line of an order whose answer was lost and that
// HCI shows as carried out.
func (c *Client) foundDone(what string, err error) {
	c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI's answer to %s was lost (%v); HCI shows that it was done", what, err), nil)
}

// powerTo orders "start" or "stop" and waits until HCI shows the VM so. An
// order without an answer is given again only while the VM is as it was.
func (c *Client) powerTo(vmid, action, want string, timeout time.Duration) error {
	c = c.patiently()
	c.sawPower(vmid, "", "")
	order := func() error {
		return c.call("POST", "/vapi/extjs/cluster/vm/"+vmid+"/status/"+action, map[string][]string{"vmid": {vmid}}, nil)
	}
	err := order()
	for try := 1; err != nil; try++ {
		if refused(err) && try == 1 || errors.As(err, new(*SignInRefused)) {
			return err
		}
		there, e := happened(err, func() (bool, error) { s, e := c.Status(vmid); return powerIs(s, want), e })
		if there {
			c.foundDone(fmt.Sprintf("the order to %s VM %s", action, vmid), err)
			break
		}
		if e != nil || refused(err) || try == orderTries {
			return ended(err, e, try)
		}
		err = order()
	}
	return c.waitStatus(vmid, want, timeout)
}

// turn has the VM started or stopped, unless it is as wanted already. HCI is not asked first
// when it has just said that it is not (power); its refusal is then followed by the look.
func (c *Client) turn(vmid, action, want, not string, timeout time.Duration) error {
	c = c.patiently()
	if now, _ := c.power(vmid); now != not && c.isNow(vmid, want) {
		return nil
	}
	// HCI moves a VM that works to another node by itself (its status is "running/migrate"
	// then), and an order to power it off at that moment comes to nothing: SCP said of a VM
	// that was just arriving "is not running" (the lab, 2026-12-27, with the source off). So
	// the order is given again as soon as HCI is through with the VM. One to start is given
	// again only when HCI was busy with it: a refusal has a reason there.
	stop, began := action == "stop", time.Now()
	for refusals := 0; ; {
		left := timeout - time.Since(began)
		wait := left
		if stop && wait > stopAgain {
			wait = stopAgain
		}
		err := c.powerTo(vmid, action, want, wait)
		late := errors.As(err, new(*notYet))
		if !refused(err) && !(stop && late) {
			return err
		}
		s, busy := c.through(vmid, began.Add(timeout))
		if powerIs(s, want) {
			return nil // somebody else was quicker
		}
		if refused(err) {
			refusals++
		}
		switch {
		case time.Since(began) >= timeout:
			if late {
				return &notYet{s, want, timeout}
			}
			return err
		case refusals == orderTries || !stop && !busy:
			return err
		}
		c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("the order to %s VM %s came to nothing (%v): it is given again", action, vmid, err), nil)
		if !busy && !late {
			time.Sleep(time.Duration(refusals) * statusPoll)
		}
	}
}

// stopAgain: an order to power off that HCI took and that the VM does not follow is given again
// after so long.
var stopAgain = 30 * time.Second

// notYet: the VM is not as an order wants it, in the time given.
type notYet struct {
	is, want string
	after    time.Duration
}

func (e *notYet) Error() string {
	return fmt.Sprintf("VM is %q after %s, expected %q", e.is, e.after, e.want)
}

// through waits until HCI is through with what it does to the VM by itself ("running/migrate"),
// until end at most. busy: it was at it.
func (c *Client) through(vmid string, end time.Time) (status string, busy bool) {
	for {
		asked := time.Now()
		s, err := c.Status(vmid)
		if err != nil || !strings.Contains(s, "/") || asked.After(end) {
			return s, busy
		}
		busy = true
		time.Sleep(askonce.Pause(statusPoll, time.Since(asked)))
	}
}

// isNow asks HCI whether the VM is as want says.
func (c *Client) isNow(vmid, want string) bool {
	s, err := c.Status(vmid)
	return err == nil && powerIs(s, want)
}

// powerIs: the status HCI shows is want, or on its way there ("running/..."
// while HCI is busy with a VM that runs).
func powerIs(shown, want string) bool { return shown == want || strings.HasPrefix(shown, want+"/") }

// shows: the VM's settings hold what changes asked for. sure false: HCI
// does not show some of it as it is (see BootDisk: "Support VirtIO" of a
// Windows guest type without tools), so that alone it proves nothing.
func shows(cfg Config, changes map[string]string) (yes, sure bool) {
	gt, _ := scalar(cfg["ostype"])
	tools, _ := scalar(cfg["vtool_installed"])
	for k, want := range changes {
		switch {
		case strings.HasPrefix(k, "ip_") || strings.HasPrefix(k, "ip6_"):
			continue // goes with the card, and is not shown
		case k == "use_uuid" && cfg[k] == nil:
			continue // goes with "uuid"
		case k == "use_vblk" && strings.HasPrefix(gt, "w") && tools != "1":
			continue
		case k == "uefi_bios":
			if cfg.UEFI() != (want == "1") {
				return false, true
			}
		case isSlot(k, "net") || isSlot(k, "ide") || isSlot(k, "scsi") || isSlot(k, "virtio") || isSlot(k, "sata"):
			got, _ := cfg[k].(string)
			if want == "" && got != "" { // it was to be taken out
				return false, true
			}
			has := map[string]bool{}
			for _, p := range strings.Split(got, ",") {
				has[strings.ToLower(p)] = true
			}
			for _, p := range strings.Split(want, ",") {
				if p != "" && !has[strings.ToLower(p)] {
					return false, true
				}
			}
		default:
			if got, _ := scalar(cfg[k]); got != want {
				return false, true
			}
		}
		sure = true
	}
	return true, sure
}

// vmMade looks for the VM that a creation asked for: by its id when HCI
// said one, else by its name and its network addresses, which HCI gave for
// this VM alone. nil: HCI does not have it. whole: it has every disk it was
// asked with and nothing is being done to it.
func (c *Client) vmMade(asked *dest.VM, disks int) (vm *dest.VM, whole bool, err error) {
	ids := []string{asked.ID}
	if asked.ID == "" {
		list, err := c.vmsNow()
		if err != nil {
			return nil, false, err
		}
		ids = nil
		for _, b := range list {
			if b.Name == asked.Name {
				if len(asked.AllMACs()) == 0 {
					return nil, false, fmt.Errorf("HCI has a VM called %q (id %s), and one asked for without a network card cannot be told from another: if it is the new VM, delete it, else give one of the two another name", b.Name, b.ID)
				}
				ids = append(ids, b.ID)
			}
		}
	}
	for _, id := range ids {
		cfg, err := c.config(id)
		if err != nil {
			if no, e := c.gone(id); no {
				continue
			} else if e != nil {
				err = e
			}
			return nil, false, err
		}
		if asked.ID == "" && !sameMACs(cardMACs(cfg), asked.AllMACs()) {
			continue
		}
		vm := &dest.VM{ID: id, Name: asked.Name, MACs: asked.MACs, CopyMAC: asked.CopyMAC, Cores: asked.Cores, Sockets: asked.Sockets}
		st, err := c.Status(id)
		if err != nil {
			return vm, false, err
		}
		return vm, diskCount(cfg) >= disks && !strings.Contains(st, "/"), nil
	}
	return nil, false, nil
}

// lostCreation follows the creation of asked whose answer (err), or whose
// task, was lost: nil when HCI shows the VM complete, whose id asked then
// has. A VM that HCI shows and that stays incomplete is left for a person
// (asked has its id); one that it does not show may still come, so no second
// one is asked for: the error is dest.ErrNoAnswer, and the caller looks for
// it later (FindAsked).
func (c *Client) lostCreation(asked *dest.VM, diskMB []int64, noted func(), err error) error {
	c = c.patiently()
	var since time.Time
	for {
		looked := time.Now()
		vm, whole, e := c.vmMade(asked, len(diskMB))
		took := time.Since(looked)
		if e != nil {
			// Also when HCI refuses to say (a password changed meanwhile):
			// the VM may be there.
			return &unanswered{err: fmt.Errorf("HCI did not answer the order to create the VM, nor whether it exists: %w", e), sent: true}
		}
		if vm != nil && asked.ID == "" {
			asked.ID = vm.ID
			noted()
		}
		if whole {
			c.foundDone(fmt.Sprintf("the creation of VM %q (%s)", asked.Name, asked.ID), err)
			return nil
		}
		if since.IsZero() {
			since = time.Now()
		}
		limit := 3 * orderSettles
		if vm != nil {
			limit = 30*orderSettles + dest.DiskTime(diskMB) // it is being made
		}
		if silent(err) && !lost(err) && vm == nil {
			limit = 0 // the order never reached HCI
		}
		if time.Since(since) >= limit {
			if vm != nil {
				return fmt.Errorf("HCI did not answer while it created the VM (%v), and the VM is not complete", err)
			}
			return fmt.Errorf("HCI did not answer the order to create the VM, and does not show it: %w", err)
		}
		time.Sleep(askonce.Pause(statusPoll, took))
	}
}

// gone: HCI no longer has the VM (or not yet): it says so, or it refuses
// the question in other words and its list of VMs does not have it.
func (c *Client) gone(vmid string) (bool, error) {
	_, err := c.config(vmid)
	if err == nil {
		return false, nil
	}
	if VMGone(err) {
		return true, nil
	}
	if !refused(err) {
		return false, err
	}
	list, e := c.ListVMs()
	if e != nil {
		return false, e
	}
	for _, b := range list {
		if b.ID == vmid {
			return false, err
		}
	}
	return true, nil
}

// diskCount: the disks among a VM's settings (its CD drives left out).
func diskCount(cfg Config) int {
	n := 0
	for k, v := range cfg {
		if s, ok := v.(string); ok && (isSlot(k, "ide") || isSlot(k, "scsi") || isSlot(k, "virtio") || isSlot(k, "sata")) && !strings.Contains(s, "media=cdrom") {
			n++
		}
	}
	return n
}

func sameMACs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	low := func(l []string) []string {
		out := make([]string, len(l))
		for i, m := range l {
			out[i] = strings.ToLower(m)
		}
		sort.Strings(out)
		return out
	}
	x, y := low(a), low(b)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// FindAsked looks for a new VM whose creation was asked for and whose
// answer never came, or whose manager ended meanwhile (dest.AskedFinder).
// Where HCI's task is known, it says whether HCI is still at it, or why not.
func (d *driver) FindAsked(asked *dest.VM, disks int) (*dest.VM, bool, error) {
	c, err := d.client()
	if err != nil {
		return nil, false, err
	}
	vm, whole, err := c.vmMade(asked, disks)
	if err != nil || asked.Task == "" {
		return vm, whole, err
	}
	at, said, err := c.taskNow(asked.Task)
	failed := err == nil && taskFailed(at)
	switch {
	case silent(err):
		return vm, false, err
	case err == nil && at < 100 && !failed:
		return vm, whole, &stillMaking{fmt.Errorf("its task is at %d %%", at)}
	}
	// HCI does not know the task any more, or it has ended: perhaps after that look.
	if !whole {
		if vm, whole, err = c.vmMade(asked, disks); err != nil {
			return vm, false, err
		}
	}
	if failed {
		text, _ := whatToDo(strings.TrimSpace(said))
		if text == "" {
			text = "HCI's task failed, and HCI does not say why"
		}
		return vm, false, &notMade{&Refused{Msg: text}}
	}
	return vm, whole, nil
}
