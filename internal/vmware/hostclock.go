package vmware

// The clock of a running VM and the snapshot of a copy.
//
// VMware Tools can set the guest's clock to the time of its ESXi host at a few
// events, also when the periodic synchronisation is off. A snapshot that is
// taken is one of them and its removal another, and every copy of a running VM
// does both: a clock that is put right during the copy is moved once more at
// its end (measured on ESXi 6.5). A host that is ahead moves the guest's clock;
// one that is behind does when its word to the Tools allows a step back
// (open-vm-tools, timeSync.c), which cannot be seen from here: so both are
// asked about. The guest's own time service may bring the clock back in seconds
// or, as chronyd, not before it is started again. The machines of a domain take
// their time from its domain controllers.
//
// So the host's clock is compared with this machine's before anything is done
// to a running VM. Whoever orders the copy says what follows: a person is
// asked first (Options.AskClock, *ClockError), or the copy says it in its
// record and goes on. hcimig changes neither clock nor setting.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// clockApart: clocks further apart than this are asked about. A first value: a
// guest's time service takes less without a step. From clockJump on the copy has
// a line about it: whoever looks later for a jump in a machine's logs finds it.
const (
	clockApart = time.Minute
	clockJump  = 5 * time.Second
)

// HostClock is what the clock of a VM's ESXi host says, and what this
// machine's says at the same moment, both to the second.
type HostClock struct {
	Host      string
	Says, Own time.Time
}

// Ahead is how far the host's clock is ahead of this machine's; negative: it
// is behind.
func (h HostClock) Ahead() time.Duration { return h.Says.Sub(h.Own) }

func (h HostClock) String() string {
	const at = "2006-01-02 15:04:05"
	off, way := h.Ahead(), "ahead of"
	if off < 0 {
		off, way = -off, "behind"
	}
	return fmt.Sprintf("the clock of its host %s is %s %s this computer's (the host says %s UTC, this computer %s UTC)", h.Host, spanWords(off), way, h.Says.UTC().Format(at), h.Own.UTC().Format(at))
}

// spanWords: "2 h 20 min".
func spanWords(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", d/time.Second)
	}
	big, small, b, s := time.Minute, time.Second, "min", "s"
	switch {
	case d >= 24*time.Hour:
		big, small, b, s = 24*time.Hour, time.Hour, "d", "h"
	case d >= time.Hour:
		big, small, b, s = time.Hour, time.Minute, "h", "min"
	}
	w := fmt.Sprintf("%d %s", d/big, b)
	if n := d % big / small; n > 0 {
		w += fmt.Sprintf(" %d %s", n, s)
	}
	return w
}

// ClockError: a person decides before the first snapshot of this VM
// (Options.AskClock). Nothing was done to it.
type ClockError struct {
	VM    string
	Clock HostClock
}

func (e *ClockError) Error() string {
	return fmt.Sprintf("the first copy of %q waits for a person: %s. VMware Tools can set the clock of a running VM to its host's time when a snapshot is taken and again when it is removed, and a copy does both. Nothing was done to the VM. "+
		"%s. Then copy again; or say that it is copied as it is (accept-clock)", e.VM, e.Clock, clockCure)
}

// hostClock: the clock of the host that v runs on, when it is wrong (or this
// machine's is) and a copy can set the guest's clock to it; nil otherwise, and
// when it cannot be read.
func (c *Client) hostClock(ctx context.Context, v *vmInfo) *HostClock {
	if v == nil || v.Power != "poweredOn" || v.Tools != "guestToolsRunning" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	h, give, err := c.askHostClock(ctx, v)
	if err != nil {
		c.cfg.Trace.Event(trace.Debug, "source.clock", fmt.Sprintf("the clock of host %s is not known, so nothing is said about it: %v", v.Host, err), nil)
		return nil
	}
	off := h.Ahead()
	if off < 0 {
		off = -off
	}
	if off-give <= clockApart {
		if off-give >= clockJump && c.keepsItsTime(ctx, v) == "" {
			c.logf("vmware: %s. VMware Tools can set the clock of %q to it at the start and at the end of a copy", h, v.Name)
		}
		return nil
	}
	if why := c.keepsItsTime(ctx, v); why != "" {
		c.logf("vmware: %s; nobody is asked about the clock of %q: %s", h, v.Name, why)
		return nil
	}
	return h
}

// askHostClock reads the clock of the host that v runs on. give: the answer is
// from some moment while the call ran, so it may be off by this much.
func (c *Client) askHostClock(ctx context.Context, v *vmInfo) (h *HostClock, give time.Duration, err error) {
	method, body := "CurrentTime", `<_this type="ServiceInstance">ServiceInstance</_this>`
	if c.sc.About.IsVCenter() {
		// Its CurrentTime is vCenter's own clock.
		const sys = "configManager.dateTimeSystem"
		p, err := c.props(ctx, v.HostRef, sys)
		if err != nil {
			return nil, 0, err
		}
		if p[sys].ref().Value == "" {
			return nil, 0, errors.New("vCenter does not name the host's clock")
		}
		method, body = "QueryDateTime", p[sys].ref().xml("_this")
	}
	from := c.now()
	r, err := c.call(ctx, method, body)
	if err != nil {
		return nil, 0, err
	}
	give = c.now().Sub(from) / 2
	says, err := time.Parse(time.RFC3339, r.str("returnval"))
	if err != nil {
		return nil, 0, err
	}
	// People compare the two: whole seconds, and their difference stays.
	mid := from.Add(give)
	own := mid.Round(time.Second)
	return &HostClock{Host: v.Host, Says: own.Add(says.Sub(mid).Round(time.Second)), Own: own}, give, nil
}

// ownTime are the settings time.synchronize.… of a VM whose clock its host
// never sets, each 0 (VMware KB 1189). Measured on ESXi 6.5: with all of them a
// snapshot and its removal leave the clock alone, from the moment they are
// written, also in a VM that runs. continue alone was enough in the one guest
// it was tried in; people are told all of them, so all of them count.
var ownTime = []string{"continue", "restore", "resume.disk", "resume.host", "shrink", "tools.startup", "tools.enable"}

// clockCure is what a person can do; hcimig itself does neither.
var clockCure = "Best: set the clock that is wrong (a host: its time server; that cures all VMs of the host). Or put these settings into the VM in vSphere, each = 0: time.synchronize." + strings.Join(ownTime, ", .")

// keepsItsTime: why a copy does not move the clock of v although its host's is
// wrong; "" when it can, or when its settings cannot be read.
func (c *Client) keepsItsTime(ctx context.Context, v *vmInfo) string {
	p, err := c.props(ctx, v.Ref, "config.tools", "config.extraConfig")
	if err != nil {
		return ""
	}
	switch t := p["config.tools"]; {
	case t.str("syncTimeWithHostAllowed") == "false":
		return "it is never set to the host's"
	case t.bool("syncTimeWithHost"):
		return "it follows the host's all the time"
	}
	off := map[string]bool{}
	for _, o := range p["config.extraConfig"].children("OptionValue") {
		v := strings.ToLower(o.str("value"))
		off[strings.ToLower(o.str("key"))] = v == "0" || v == "false"
	}
	for _, k := range ownTime {
		if !off["time.synchronize."+k] {
			return ""
		}
	}
	return "all its settings time.synchronize.* are off"
}
