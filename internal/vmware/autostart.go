package vmware

// The start list of an ESXi host.
//
// A host can start VMs by itself when it starts ("Autostart", "VM Startup and
// Shutdown"). It starts every VM on that list, also one that was off: weeks after
// the cutover, at an update of the host or after a power cut, the old server would
// be back beside the new one, with its name, its address and the data of the night
// it was shut down. Hyper-V has the same with "always start"
// (hyperv.scriptShutdown). In a cluster with high availability the hosts do not use
// their lists.
//
// So a VM that is shut down for a cutover comes off the list, with a line in its
// notes that says how it stood there: people look at the notes before they start a
// VM, and the way back reads the line. Measured on ESXi 6.5 (2026-12-26): when an
// entry is set to "none" the later ones move up, when it is set back to its number
// they move down again, and a number that would leave a gap is refused.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// AutoStart is what a shutdown or a start did with a VM's place on the start list
// of its host.
type AutoStart struct {
	Changed bool   // a shutdown: it came off the list; a start: it is on it again
	Host    string // whose list
	Place   string // how it stood there, in words
	Err     string // what could not be done
	Unseen  string // a shutdown: why the list could not be read; "" when it was
}

// anyOrder: a VM on the list without a number: started in any order.
const anyOrder = "-1"

// startPlace is how a VM stands on the start list of its host.
type startPlace struct {
	mgr   moRef
	host  string
	entry *node // nil: it has none
	on    bool  // the host starts it
}

// startPlaceOn reads it. A host that vSphere names no list for has none.
func (c *Client) startPlaceOn(ctx context.Context, host moRef, vm string) (*startPlace, error) {
	const mgr = "configManager.autoStartManager"
	p, err := c.props(ctx, host, "name", mgr)
	if err != nil {
		return nil, err
	}
	sp := &startPlace{mgr: p[mgr].ref(), host: orStr(p["name"].str(), host.Value)}
	if sp.mgr.Value == "" {
		return sp, nil
	}
	if p, err = c.props(ctx, sp.mgr, "config"); err != nil {
		return nil, err
	}
	for _, e := range p["config"].children("powerInfo") {
		if e.child("key").ref().Value == vm {
			sp.entry = e
		}
	}
	sp.on = p["config"].bool("defaults", "enabled") && sp.starts()
	return sp, nil
}

func (sp *startPlace) starts() bool {
	return sp.entry != nil && strings.EqualFold(sp.entry.str("startAction"), "powerOn")
}

// startsWithHost: the host of v starts it when it starts itself, also when it was
// off; "" when it does not, or vSphere does not say.
func (c *Client) startsWithHost(ctx context.Context, v *vmInfo) string {
	if v.HostRef.Value == "" {
		return ""
	}
	sp, err := c.startPlaceOn(ctx, v.HostRef, v.Ref.Value)
	if err != nil || !sp.on {
		return ""
	}
	return sp.host
}

// startAs is an entry of the list, as far as the notes keep it.
type startAs struct{ order, delay, beat string }

func (sp *startPlace) as() startAs {
	return startAs{orStr(sp.entry.str("startOrder"), anyOrder), orStr(sp.entry.str("startDelay"), "-1"), orStr(sp.entry.str("waitForHeartbeat"), "systemDefault")}
}

// String: "order 3, delay 90 s, heartbeat yes"; what is the host's default is left
// out. parseStart reads it.
func (a startAs) String() string {
	s := "any order"
	if a.order != anyOrder {
		s = "order " + a.order
	}
	if a.delay != "-1" {
		s += ", delay " + a.delay + " s"
	}
	if a.beat != "systemDefault" {
		s += ", heartbeat " + a.beat
	}
	return s
}

// startMark stands in the line in a VM's notes; the way back finds the line by it.
const startMark = "on the start list of host "

var startRE = regexp.MustCompile(startMark + `.*? \((?:any order|order (\d+))(?:, delay (\d+) s)?(?:, heartbeat (\w+))?\)`)

func parseStart(line string) startAs {
	a := startAs{anyOrder, "-1", "systemDefault"}
	if m := startRE.FindStringSubmatch(line); m != nil {
		a = startAs{orStr(m[1], a.order), orStr(m[2], a.delay), orStr(m[3], a.beat)}
	}
	return a
}

// writeStart sets a VM's entry: on the list at its place, or off it.
func (c *Client) writeStart(ctx context.Context, sp *startPlace, vm string, a startAs, on bool) error {
	action, stopDelay, stop := "powerOn", "-1", "systemDefault"
	if !on {
		a.order, action = anyOrder, "none"
	}
	if sp.entry != nil { // how the host stops it stays as it is
		stopDelay, stop = orStr(sp.entry.str("stopDelay"), stopDelay), orStr(sp.entry.str("stopAction"), stop)
	}
	_, err := c.call(ctx, "ReconfigureAutostart", sp.mgr.xml("_this")+"<spec><powerInfo>"+vmRef(vm).xml("key")+tag("startOrder", a.order)+tag("startDelay", a.delay)+
		tag("waitForHeartbeat", a.beat)+tag("startAction", action)+tag("stopDelay", stopDelay)+tag("stopAction", stop)+"</powerInfo></spec>")
	return err
}

func (c *Client) writeNotes(ctx context.Context, vm, notes string) error {
	_, err := c.runTask("ReconfigVM_Task", vmRef(vm).xml("_this")+"<spec>"+tag("annotation", notes)+"</spec>", "writing the notes of "+vm, time.Minute)
	return err
}

// OffStartList takes a VM that was shut down for a cutover off the start list of its
// host, and writes into its notes how it stood there. Both or neither: nothing is
// changed that the notes do not say.
func (c *Client) OffStartList(vm string) (a AutoStart) {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	p, err := c.props(ctx, vmRef(vm), "runtime.host", "config.annotation")
	if err != nil {
		a.Unseen = err.Error()
		return a
	}
	host := p["runtime.host"].ref()
	sp, err := c.startPlaceOn(ctx, host, vm)
	if err != nil {
		a.Unseen = err.Error()
		return a
	}
	if !sp.on {
		return a
	}
	was := sp.as()
	a.Host, a.Place = sp.host, was.String()
	if err = c.writeStart(ctx, sp, vm, was, false); err != nil {
		// What the host shows counts: an order without an answer may have been
		// carried out.
		now, rerr := c.startPlaceOn(ctx, host, vm)
		if rerr != nil || now.starts() || !unanswered(err) {
			a.Err = err.Error()
			return a
		}
	}
	line := fmt.Sprintf("hcimig %s: migrated to Sangfor HCI and shut down. It was %s%s (%s) and is off it now, so that it does not come back beside the new machine when that host restarts. To go back, start it and put it on the list again.",
		c.now().UTC().Format("2006-01-02 15:04 MST"), startMark, sp.host, was)
	notes := p["config.annotation"].str()
	if notes != "" {
		notes = strings.TrimRight(notes, "\r\n") + "\n"
	}
	if err = c.writeNotes(ctx, vm, notes+line); err != nil {
		a.Err = "its notes could not be written: " + err.Error()
		if berr := c.writeStart(ctx, sp, vm, was, true); berr != nil {
			a.Changed = true
			a.Err += "; and it could not be put back on the list: " + berr.Error()
		}
		return a
	}
	a.Changed = true
	return a
}

// BackOnStartList puts a VM that OffStartList took off back on the list of its host,
// where it stood, and takes the line out of its notes. A VM without that line is
// left as it is.
func (c *Client) BackOnStartList(vm string) (a AutoStart) {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	p, err := c.props(ctx, vmRef(vm), "runtime.host", "config.annotation")
	if err != nil {
		return a
	}
	var keep []string
	mark := ""
	for _, l := range strings.Split(p["config.annotation"].str(), "\n") {
		if strings.HasPrefix(l, "hcimig ") && strings.Contains(l, startMark) {
			mark = l
			continue
		}
		keep = append(keep, l)
	}
	if mark == "" {
		return a
	}
	was := parseStart(mark)
	a.Place = was.String()
	sp, err := c.startPlaceOn(ctx, p["runtime.host"].ref(), vm)
	if err == nil && sp.mgr.Value == "" {
		err = errors.New("vSphere names no such list")
	}
	if err != nil {
		a.Err = err.Error()
		return a
	}
	a.Host = sp.host
	if !sp.starts() {
		err = c.writeStart(ctx, sp, vm, was, true)
		if IsFault(err, "InvalidArgument") && was.order != anyOrder { // the list is shorter now
			was.order = anyOrder
			err = c.writeStart(ctx, sp, vm, was, true)
		}
		if err != nil {
			a.Err = err.Error()
			return a
		}
		a.Changed, a.Place = true, was.String()
	}
	if err = c.writeNotes(ctx, vm, strings.Join(keep, "\n")); err != nil {
		a.Err = "the line about it could not be taken out of the VM's notes: " + err.Error()
	}
	return a
}
