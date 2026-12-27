package main

// hcimig look: what the boot image does in a new VM that does not start (the manager's
// answer "look" to hcimig role; internal/manager/nostart.go). It has the disks read
// (probe-guest, guest-why), tells the manager what was found, and goes on asking what this
// VM is: the manager knows by that that the image still runs in it, and one that was
// restarted before it had the report asks for it again. Whatever the answer is, this start
// of the image never does anything else: the disks belong to a system that is in use.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

const (
	lookTakes = 4 * time.Minute  // for the disks; the manager waits ten
	lookAsks  = 10 * time.Second // between two questions
)

func lookMain(args []string) {
	fs := newFlags("look")
	cfgFile := fs.String("config", "", "the boot image's configuration (manager, enroll)")
	file := fs.String("task", "", "the manager's answer, as hcimig role kept it")
	probe := fs.String("probe", "", "the program that reads the disks")
	proxy := proxyFlag(fs)
	fs.Parse(args)
	setProxy(*proxy)
	task, err := readLookTask(*file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "look: %v\n", err)
		os.Exit(1)
	}
	var c bootConfig
	if b, err := os.ReadFile(*cfgFile); err == nil {
		json.Unmarshal(b, &c)
	}
	trace.Secret(c.Enroll, task.Code)
	found := make(chan manager.LookReport, 1)
	go func() { found <- readDisks(*probe, *file, task.Job, lookTakes) }()
	ask := roleAsker(c.Manager, c.Enroll)
	(&looker{
		found: found,
		ask:   func() (*manager.RoleAnswer, error) { return ask(cardMACs()) },
		send:  lookSender(c.Manager),
		say:   func(s string) { fmt.Println(s) },
		tick:  func() <-chan time.Time { return time.After(lookAsks) },
	}).run(task.Code)
}

// looker has what lookMain works with (tests replace it).
type looker struct {
	found chan manager.LookReport
	ask   func() (*manager.RoleAnswer, error)
	send  func(code string, r manager.LookReport) error
	say   func(string)
	tick  func() <-chan time.Time // the next question; a closed one ends run (tests)
}

func (l *looker) run(code string) {
	last := ""
	say := func(s string) {
		if s != last {
			l.say("look: " + s)
			last = s
		}
	}
	say("reading the disks of this VM. Nothing is written to them")
	var report *manager.LookReport
	for {
		select {
		case r := <-l.found:
			report = &r
		case _, more := <-l.tick():
			if !more {
				return
			}
			switch a, err := l.ask(); {
			case err != nil: // the code it has may still be good
			case a.Role == "look" && a.Look != nil:
				code = a.Look.Code
			case a.Role == "hold":
				code = ""
				say("waiting: " + a.Reason)
			default:
				code = ""
				say("waiting: the manager needs nothing more from this VM. Nothing is done here")
			}
		}
		if report == nil || code == "" {
			continue
		}
		var st errRoleStatus
		switch err := l.send(code, *report); {
		case err == nil:
			code = ""
			say("done: the manager has what was found")
		case errors.As(err, &st) && st.status < 500: // a code is good once
			code = ""
		default:
			say(fmt.Sprintf("the disks are read, and the manager cannot be reached yet (%v); trying again", err))
		}
	}
}

// readDisks runs probe, which reads the disks of this VM and says what it found.
func readDisks(probe, task, job string, takes time.Duration) manager.LookReport {
	r := manager.LookReport{Job: job}
	if h := inventory.ReadHardware(""); h != nil {
		r.Firmware = h.Firmware
	}
	ctx, cancel := context.WithTimeout(context.Background(), takes)
	defer cancel()
	c := exec.CommandContext(ctx, probe)
	c.Env = append(os.Environ(), "HCIMIG_PROBE_WHY="+task)
	c.WaitDelay = time.Second // what it started may live on
	out, err := c.Output()
	var p struct{ Why *whyFacts }
	switch {
	case ctx.Err() != nil:
		r.Error = "reading them took longer than " + minutes(takes)
	case err != nil:
		r.Error = "the program that reads them failed: " + err.Error()
	case json.Unmarshal(out, &p) != nil || p.Why == nil:
		r.Error = "what was read cannot be understood"
	default:
		r.Found, r.Log, r.LogFrom, r.Bus = p.Why.Found, p.Why.Log, p.Why.LogFrom, p.Why.Bus
	}
	return r
}

// lookSender sends the report to the manager at mgrURL (with its pinned certificate).
func lookSender(mgrURL string) func(code string, r manager.LookReport) error {
	pin := ""
	if i := strings.Index(mgrURL, "#sha256="); i >= 0 {
		pin, mgrURL = mgrURL[i+8:], mgrURL[:i]
	}
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(pin), Proxy: proxyForURL}}
	return func(code string, r manager.LookReport) error {
		b, _ := json.Marshal(r)
		req, err := http.NewRequest("POST", strings.TrimRight(mgrURL, "/")+"/api/node/look", bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "HcimigLook "+code)
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if resp.StatusCode != http.StatusOK {
			var e struct{ Error string }
			json.Unmarshal(body, &e)
			return errRoleStatus{resp.StatusCode, e.Error}
		}
		return nil
	}
}
