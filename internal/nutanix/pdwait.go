package nutanix

// How long a snapshot of a protection domain is waited for.
//
// The cluster takes the request for one also when it can make none of this VM
// (a virtual TPM before AOS 7.3, a passed-through card, a disk in a container
// that keeps one copy of the data) and says so only in an alert of the
// domain. So the domain's alerts are read while waiting, and a new one about this
// VM ends it, once a snapshot that is on its way would have been there
// (alertGrace): an alert may be about something else, that the domain has no
// schedule, for one. No alert: the waiting ends after pdSnapWait, or three
// times as long as the slowest snapshot of this cluster so far. A final copy
// does not wait at all when the copy before it got no snapshot this way: its
// source is off, and there is nothing to compare with in the domain anyway.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// pdSnapWait: seen to take 25 to 37 s.
const pdSnapWait = 3 * time.Minute

// pdRoute is what a client remembers of the way through protection domains.
type pdRoute struct {
	slowest time.Duration     // the longest a snapshot took
	failed  map[string]string // per VM and owner: why the last copy could not use it
	// Snapshots of one VM (vmsnap.go): why this cluster is not asked for
	// them, and those kept, per VM and owner.
	noVMSnap string
	vmSnaps  map[string][]*object
}

func (c *Client) pdSnapLimit(timeout time.Duration) time.Duration {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	limit := pdSnapWait
	if l := 3 * c.pdr.slowest; l > limit {
		limit = l
	}
	if limit > timeout {
		limit = timeout
	}
	return limit
}

func (c *Client) pdSnapTook(d time.Duration) {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	if d > c.pdr.slowest {
		c.pdr.slowest = d
	}
}

// pdNote keeps how the last copy of vm got on with its protection domain (nil:
// it was read through it).
func (c *Client) pdNote(vm, owner string, err error) {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	if err == nil {
		delete(c.pdr.failed, confirmKey(vm, owner))
		return
	}
	if c.pdr.failed == nil {
		c.pdr.failed = map[string]string{}
	}
	c.pdr.failed[confirmKey(vm, owner)] = err.Error()
}

func (c *Client) pdFailed(vm, owner string) string {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	return c.pdr.failed[confirmKey(vm, owner)]
}

// pdAlert is the part of an alert (GET protection_domains/{name}/alerts) used
// here.
type pdAlert struct {
	ID       string   `json:"id"`
	Severity string   `json:"severity"`
	Title    string   `json:"alert_title"`
	Message  string   `json:"message"`
	Types    []string `json:"context_types"`
	Values   []string `json:"context_values"`
}

// words: the alert as Prism shows it. Its text has places for values
// ("{vm_name}"), which come in two lists beside it.
func (a *pdAlert) words() string {
	kv := []string{}
	for i, k := range a.Types {
		if i < len(a.Values) {
			kv = append(kv, "{"+k+"}", a.Values[i])
		}
	}
	msg := strings.TrimSpace(strings.NewReplacer(kv...).Replace(a.Message))
	if t := strings.TrimSpace(a.Title); t != "" && msg != "" {
		msg = t + ": " + msg
	} else if t != "" {
		msg = t
	}
	return trace.Redact(msg)
}

// pdAlerts reads the alerts of a domain that concern vm. only: the domain
// holds no other VM, so all of them do.
func (c *Client) pdAlerts(ctx context.Context, pd, vm, vmName string, only bool) ([]pdAlert, error) {
	var l struct {
		Entities []json.RawMessage `json:"entities"`
	}
	if _, err := c.callOnce(ctx, "GET", v2Base, "/protection_domains/"+url0(pd)+"/alerts", nil, nil, &l); err != nil {
		return nil, err
	}
	name, _ := json.Marshal(vmName)
	var out []pdAlert
	for _, raw := range l.Entities {
		var a pdAlert
		if json.Unmarshal(raw, &a) != nil || strings.EqualFold(a.Severity, "kInfo") {
			continue
		}
		if only || strings.Contains(string(raw), vm) || strings.Contains(string(raw), string(name)) {
			out = append(out, a)
		}
	}
	return out, nil
}

// pdWatch finds the alerts that came after it was made: by their ids, since
// the clocks of the cluster and of this machine may differ.
type pdWatch struct {
	old  map[string]bool
	read func() ([]pdAlert, error)
}

func (s *Session) watchPD(ctx context.Context, pd string) *pdWatch {
	w := &pdWatch{read: func() ([]pdAlert, error) { return s.c.pdAlerts(ctx, pd, s.vm, s.vmName, !s.pdForeign) }}
	l, err := w.read()
	if err != nil {
		s.logf("nutanix: the alerts of protection domain %q cannot be read (%v); a snapshot that the cluster cannot make is waited for until the time is up", pd, err)
		return nil
	}
	w.old = map[string]bool{}
	for _, a := range l {
		w.old[a.ID] = true
	}
	return w
}

// fresh returns what the first new alert says ("": there is none).
func (w *pdWatch) fresh() string {
	if w == nil {
		return ""
	}
	l, err := w.read()
	if err != nil {
		return ""
	}
	for _, a := range l {
		if !w.old[a.ID] {
			return a.words()
		}
	}
	return ""
}

// waitPDSnap waits until the snapshot asked for with schedule id sched is
// listed and AVAILABLE.
func (s *Session) waitPDSnap(ctx context.Context, pd, sched string, watch *pdWatch) (*drSnapDTO, error) {
	c := s.c
	start, limit := time.Now(), c.pdSnapLimit(s.timeout)
	delay := c.pollMin
	last := ""
	for n := 1; ; n++ {
		l, err := c.listDRSnaps(ctx, pd)
		if err != nil {
			last = err.Error()
		} else {
			last = "not listed yet"
			for i := range l {
				if !l[i].hasSched(sched) {
					continue
				}
				s.objMu.Lock()
				s.snap.uuid = string(l[i].ID) // known: Close removes it
				s.objMu.Unlock()
				if strings.EqualFold(l[i].State, "AVAILABLE") {
					c.pdSnapTook(time.Since(start))
					return &l[i], nil
				}
				last = "state " + l[i].State
			}
		}
		over := time.Since(start) > limit
		if n%3 == 0 && time.Since(start) > c.alertGrace || over {
			if why := watch.fresh(); why != "" {
				return nil, fmt.Errorf("the cluster made no snapshot of protection domain %q and raised an alert: %s", pd, why)
			}
		}
		if over {
			return nil, fmt.Errorf("the snapshot of protection domain %q (schedule %s) was not available after %s (%s)", pd, sched, time.Since(start).Round(time.Second), last)
		}
		if !sleepCtx(ctx, delay) {
			return nil, ctx.Err()
		}
		if delay *= 2; delay > c.pollMax {
			delay = c.pollMax
		}
	}
}
