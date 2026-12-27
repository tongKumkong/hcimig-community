// Package compat is the shared model of a compatibility check: what hcimig
// found when it tried, read-only, every call it will need later on one
// platform connection (a vCenter, an ESXi host, a Nutanix cluster, a
// Hyper-V host, a Sangfor HCI and its destination settings).
//
// A probe of each platform fills a Report through a Runner; the manager
// stores the last report with the connection, the console draws it, and a
// job that needs something a failed check blocks is refused with that
// check's sentence. Reports never contain secrets: only what a person may
// read (names, versions, counts, messages from the platform).
package compat

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// Status of one check.
const (
	OK      = "ok"
	Warn    = "warn"
	Fail    = "fail"
	Skip    = "skip"
	Running = "running" // only while a long step (the boot image upload) is under way
)

// Verdict of a report.
const (
	Ready   = "ok"      // everything needed works (warnings may remain)
	Limited = "limited" // something failed that only some migrations need
	Blocked = "blocked" // nothing can be done with this connection
)

// What a migration needs from a connection; a check lists the ones its
// failure takes away (Check.Needs).
const (
	NeedList      = "list"       // see the VMs to pick
	NeedRead      = "read"       // read the disks of a VM
	NeedLive      = "live"       // read a running VM (snapshot / checkpoint)
	NeedCollector = "collector"  // deploy a collector VM at the site
	NeedShutdown  = "shutdown"   // shut the source down at cutover
	NeedCreate    = "create"     // create the new VM on the destination
	NeedBootImage = "boot-image" // put the hcimig boot image where new VMs can use it
)

// Check is one thing that was tried.
type Check struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	// Detail: what was found ("3 datastores, 2.1 TB free").
	Detail string `json:"detail,omitempty"`
	// Blocks: in plain words, what does not work while this fails.
	Blocks string `json:"blocks,omitempty"`
	// Fix: what to do about it.
	Fix string `json:"fix,omitempty"`
	// Needs: the capabilities a failure of this check takes away.
	Needs []string `json:"needs,omitempty"`
	// Core: without it the connection cannot be used at all.
	Core  bool  `json:"core,omitempty"`
	DurMS int64 `json:"dur_ms"`
	// Progress of a running step, 0-100.
	Progress int `json:"progress,omitempty"`
}

// Report is the result of checking one connection or destination.
type Report struct {
	Kind    string `json:"kind"`   // vsphere | hci | nutanix | hyperv | hci-destination
	Target  string `json:"target"` // the connection's or destination's name
	About   string `json:"about,omitempty"`
	Product string `json:"product,omitempty"` // "Sangfor HCI", "VMware ESXi", ...
	Version string `json:"version,omitempty"`
	// Tested: this product version was run for real (platform.TestedVersions).
	Tested bool      `json:"tested"`
	When   time.Time `json:"when"`
	// Got: when the manager took in a report that somebody else made (a
	// Hyper-V host's own check), by the manager's clock. When is then the
	// host's clock, and the two are not compared with each other.
	Got     *time.Time `json:"got,omitempty"`
	Deep    bool       `json:"deep,omitempty"`
	Checks  []Check    `json:"checks"`
	Verdict string     `json:"verdict"`
	// Leftover names an object the deep check created and could not remove.
	Leftover string `json:"leftover,omitempty"`
}

// Finish computes the verdict and orders the checks worst first (the
// order of the probe is kept among equals).
func (r *Report) Finish() {
	r.Verdict = Ready
	for _, c := range r.Checks {
		if c.Status != Fail {
			continue
		}
		if c.Core {
			r.Verdict = Blocked
			break
		}
		r.Verdict = Limited
	}
	sort.SliceStable(r.Checks, func(i, j int) bool { return rank(r.Checks[i].Status) < rank(r.Checks[j].Status) })
}

func rank(s string) int {
	switch s {
	case Fail:
		return 0
	case Warn:
		return 1
	case Running:
		return 2
	case Skip:
		return 4
	}
	return 3
}

// Counts returns how many checks passed (ok) out of those that ran (not
// skipped).
func (r *Report) Counts() (ok, ran int) {
	for _, c := range r.Checks {
		if c.Status == Skip {
			continue
		}
		ran++
		if c.Status == OK {
			ok++
		}
	}
	return
}

// Get returns the check with this id (nil if none).
func (r *Report) Get(id string) *Check {
	if r == nil {
		return nil
	}
	for i := range r.Checks {
		if r.Checks[i].ID == id {
			return &r.Checks[i]
		}
	}
	return nil
}

// Set replaces the check with the same id, or adds it, and computes the
// verdict again.
func (r *Report) Set(c Check) {
	if old := r.Get(c.ID); old != nil {
		*old = c
	} else {
		r.Checks = append(r.Checks, c)
	}
	r.Finish()
}

// Blocking returns the first failed check that takes away one of the
// needs (nil: nothing blocks).
func (r *Report) Blocking(needs ...string) *Check {
	if r == nil {
		return nil
	}
	for i := range r.Checks {
		c := &r.Checks[i]
		if c.Status != Fail {
			continue
		}
		if c.Core {
			return c
		}
		for _, n := range c.Needs {
			for _, w := range needs {
				if n == w {
					return c
				}
			}
		}
	}
	return nil
}

// Sentence is the refusal of a job that needs what c blocks.
func (r *Report) Sentence(c *Check) string {
	s := fmt.Sprintf("the check of %s found a problem: %s", r.Target, c.Title)
	if c.Detail != "" {
		s += " (" + strings.TrimSuffix(c.Detail, ".") + ")"
	}
	if c.Blocks != "" {
		s += ". " + strings.TrimSuffix(c.Blocks, ".")
	}
	if c.Fix != "" {
		s += ". " + strings.TrimSuffix(c.Fix, ".")
	}
	return s + fmt.Sprintf(". Checked %s; run the check again after fixing it (Check again, or hcimig ctl check %s).", r.When.UTC().Format("2006-01-02 15:04 UTC"), r.Target)
}

// VersionCheck tells whether the report's product version was really run
// (platform.TestedVersions) and sets Tested. An untested version is a
// warning, never a failure.
func (r *Report) VersionCheck(platformID string) Check {
	c := Check{ID: "version", Title: "Product and version", Status: OK}
	if r.Version == "" {
		c.Status, c.Detail = Warn, "the platform did not tell its version"
		c.Fix = "nothing to do; if a step fails later, send the diagnostics file"
		return c
	}
	c.Detail = strings.TrimSpace(r.Product + " " + r.Version)
	r.Tested = platform.IsTestedVersion(platformID, r.Product, r.Version)
	if !r.Tested {
		c.Status = Warn
		c.Detail += ": not tested with this version"
		if tv := platform.TestedWith(platformID); tv != "" {
			c.Detail += " (tested: " + tv + ")"
		}
		c.Fix = "it will probably work; the checks below show what this version answered. If a step fails later, send the diagnostics file"
	}
	return c
}

// ---------------------------------------------------------------------------
// Runner

// Timeout is the default time one check may take.
var Timeout = 45 * time.Second

// Runner runs the checks of one report, each on its own with a timeout,
// and records a trail step for each (check.<kind>.<id>).
type Runner struct {
	R       *Report
	Trace   *trace.Logger
	Timeout time.Duration
	mu      sync.Mutex
}

// NewRunner starts a report.
func NewRunner(kind, target string, deep bool, tl *trace.Logger) *Runner {
	return &Runner{R: &Report{Kind: kind, Target: target, When: time.Now().UTC(), Deep: deep}, Trace: tl, Timeout: Timeout}
}

// Spec describes a check before it runs.
type Spec struct {
	ID, Title string
	Needs     []string
	Core      bool
	Blocks    string // default sentence for a failure
	Fix       string // default advice for a failure
	Late      string // the advice when it gives no answer in time ("": Fix)
	Timeout   time.Duration
}

// Run runs fn as one check. fn fills Detail and may set Status (default
// OK), Blocks and Fix; an error it returns fails the check with the
// error's text as detail. A check that does not answer in time fails.
// Check ids must be unique in a report.
func (r *Runner) Run(s Spec, fn func(c *Check) error) Check {
	to := s.Timeout
	if to <= 0 {
		to = r.Timeout
	}
	step := "check." + r.R.Kind + "." + s.ID
	sp := r.Trace.Step(step, trace.F{"target": r.R.Target, "title": s.Title})
	start := time.Now()
	type res struct {
		c   Check
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c := Check{ID: s.ID, Title: s.Title}
		var err error
		func() {
			defer func() {
				if p := recover(); p != nil {
					err = fmt.Errorf("internal error: %v", p)
				}
			}()
			err = fn(&c)
		}()
		ch <- res{c, err}
	}()
	var c Check
	select {
	case x := <-ch:
		c = x.c
		if x.err != nil {
			c.Status = Fail
			if c.Detail == "" {
				c.Detail = x.err.Error()
			} else {
				c.Detail += ": " + x.err.Error()
			}
		}
	case <-time.After(to):
		c = Check{ID: s.ID, Title: s.Title, Status: Fail, Detail: fmt.Sprintf("no answer within %s", to.Round(time.Second)), Fix: s.Late}
	}
	c.ID, c.Title = s.ID, s.Title
	if c.Status == "" {
		c.Status = OK
	}
	if c.Status == Fail {
		if c.Blocks == "" {
			c.Blocks = s.Blocks
		}
		if c.Fix == "" {
			c.Fix = s.Fix
		}
		if c.Needs == nil {
			c.Needs = s.Needs
		}
		if s.Core {
			c.Core = true
		}
	}
	c.Detail = trace.Redact(c.Detail)
	c.DurMS = time.Since(start).Milliseconds()
	f := trace.F{"status": c.Status, "detail": c.Detail}
	switch c.Status {
	case Fail:
		sp.End(fmt.Errorf("%s", c.Detail))
	case Skip:
		sp.EndMsg(nil, s.Title+": skipped - "+c.Detail)
	case Warn:
		sp.Event(trace.Warn, s.Title+": "+c.Detail, f)
		sp.EndMsg(nil, s.Title+": warning - "+c.Detail)
	default:
		sp.EndMsg(nil, s.Title+": ok - "+c.Detail)
	}
	r.mu.Lock()
	r.R.Checks = append(r.R.Checks, c)
	r.mu.Unlock()
	return c
}

// Skip records a check that could not run, and why.
func (r *Runner) Skip(s Spec, why string) Check {
	return r.Run(s, func(c *Check) error { c.Status, c.Detail = Skip, why; return nil })
}

// Add records a check computed elsewhere.
func (r *Runner) Add(c Check) {
	r.mu.Lock()
	r.R.Checks = append(r.R.Checks, c)
	r.mu.Unlock()
}

// Done finishes the report and records its outcome in the trail.
func (r *Runner) Done() *Report {
	r.R.Finish()
	ok, ran := r.R.Counts()
	lvl := trace.Info
	if r.R.Verdict != Ready {
		lvl = trace.Warn
	}
	msg := fmt.Sprintf("checked %s: %d of %d passed, %s", r.R.Target, ok, ran, r.R.Verdict)
	if r.R.Version != "" && !r.R.Tested {
		msg += " (not tested with " + r.R.Product + " " + r.R.Version + ")"
	}
	r.Trace.Event(lvl, "check", msg, trace.F{"kind": r.R.Kind, "target": r.R.Target, "verdict": r.R.Verdict, "ok": ok, "ran": ran,
		"deep": r.R.Deep, "version": r.R.Version, "tested": r.R.Tested})
	return r.R
}

// Summary is one line for a person: "11 of 11 passed: ready".
func (r *Report) Summary() string {
	if r == nil {
		return "not checked"
	}
	ok, ran := r.Counts()
	s := fmt.Sprintf("%d of %d passed: %s", ok, ran, map[string]string{Ready: "ready", Limited: "limited", Blocked: "blocked"}[r.Verdict])
	if r.Version != "" && !r.Tested {
		s += " (not tested with this version)"
	}
	return s
}
