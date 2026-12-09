package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/receiver"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// mgrClient talks to the manager's node API. The manager URL carries the
// fingerprint of its certificate (https://host:8443#sha256=...), which is
// pinned: the enrollment secret is never sent to anything else.
type mgrClient struct {
	base, enroll string
	// pinned: the manager URL with its fingerprint (kept in the node file,
	// so that "agent --uninstall" can report over a pinned connection).
	pinned string
	// nodeFile: where the node's id and secret are kept (a service); after
	// the first enrolment afterEnrol runs once (installing the service).
	nodeFile, name string
	afterEnrol     func()
	hc             *http.Client
	logs           *http.Client // log shipping: no overall timeout, the context decides
	mu             sync.Mutex
	id, secret     string
	ship           *trace.Shipper
	shipOnce       sync.Once
	clock          *nodeClock
	// inv: set for an agent that runs in the machine it migrates; its
	// inventory goes with a poll when it changed (invwatch.go).
	inv *invWatch
}

func newMgrClient(url, enroll string) *mgrClient {
	pin := ""
	if i := strings.Index(url, "#sha256="); i >= 0 {
		pin, url = url[i+8:], url[:i]
	} else {
		logf("WARNING: manager URL has no #sha256= fingerprint; the manager's identity is not verified")
	}
	if enroll == "" {
		fatal("managed mode needs the enrollment secret (--enroll or env HCIMIG_ENROLL)")
	}
	trace.Secret(enroll)
	// TCP keep-alive on every connection; a long-poll answers within 20 s,
	// so 60 s without an answer means the link is dead. The proxy comes
	// from --proxy or HTTPS_PROXY/NO_PROXY; TLS runs inside the tunnel, so
	// the fingerprint is still checked end to end.
	dial := (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 15 * time.Second}).DialContext
	tr := &http.Transport{TLSClientConfig: proto.PinnedTLS(pin), Proxy: proxyForURL, DialContext: dial, TLSHandshakeTimeout: 20 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second, IdleConnTimeout: 60 * time.Second}
	ltr := &http.Transport{TLSClientConfig: proto.PinnedTLS(pin), Proxy: proxyForURL, DialContext: dial, TLSHandshakeTimeout: 20 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second, MaxIdleConnsPerHost: 2, IdleConnTimeout: 60 * time.Second}
	c := &mgrClient{base: strings.TrimRight(url, "/"), enroll: enroll, hc: &http.Client{Transport: tr, Timeout: 60 * time.Second}, logs: &http.Client{Transport: ltr},
		clock: newNodeClock(bootImage())}
	if pin != "" {
		c.pinned = c.base + "#sha256=" + pin
	}
	c.ship = trace.NewShipper(tl(), c.sendLogs)
	// A stopped node (Ctrl-C, SIGTERM, service stop) ships what it still has.
	onStopFlush(func() { c.flushLogs(10 * time.Second) })
	return c
}

// sendLogs posts one batch of events to POST /api/node/logs.
func (c *mgrClient) sendLogs(ctx context.Context, body []byte) (uint64, error) {
	c.mu.Lock()
	id, secret := c.id, c.secret
	c.mu.Unlock()
	if id == "" {
		return 0, errors.New("not enrolled yet")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/api/node/logs", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hcimig-Node", id+":"+secret)
	t0 := time.Now()
	resp, err := c.logs.Do(req)
	if err != nil {
		return 0, err
	}
	c.clock.sample(t0, time.Now(), resp.Header)
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("manager answered %d to the log batch: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var r trace.BatchReply
	if err := json.Unmarshal(b, &r); err != nil {
		return 0, err
	}
	return r.Acked, nil
}

// flushLogs sends everything logged so far, waiting at most d.
func (c *mgrClient) flushLogs(d time.Duration) error {
	c.mu.Lock()
	enrolled := c.id != ""
	c.mu.Unlock()
	if !enrolled {
		return errors.New("not enrolled with the manager")
	}
	return c.ship.Flush(d)
}

func (c *mgrClient) post(path string, in, out interface{}, enroll bool) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequest("POST", c.base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.mu.Lock()
	if c.id != "" {
		req.Header.Set("X-Hcimig-Node", c.id+":"+c.secret)
	}
	c.mu.Unlock()
	if enroll {
		req.Header.Set("X-Hcimig-Enroll", c.enroll)
	}
	t0 := time.Now()
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	c.clock.sample(t0, time.Now(), resp.Header)
	if resp.StatusCode != 200 {
		var e struct{ Error string }
		json.Unmarshal(body, &e)
		if resp.StatusCode == http.StatusUnauthorized {
			return errUnauthorized{e.Error}
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			return errSlow{e.Error, retryAfter(resp.Header)}
		}
		return fmt.Errorf("manager: %s (%d)", e.Error, resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

type errUnauthorized struct{ msg string }

// errSlow is a 429: the manager wants this node to wait.
type errSlow struct {
	msg  string
	wait time.Duration
}

func (e errSlow) Error() string { return "manager: " + e.msg }

// pause is how long to wait after err: Retry-After of a 429, else b.
func pause(err error, b *backoff) time.Duration {
	var s errSlow
	if errors.As(err, &s) && s.wait > 0 {
		return jitter(s.wait)
	}
	return b.next()
}

func (e errUnauthorized) Error() string { return "manager refused: " + e.msg }

func (c *mgrClient) register(req *manager.RegisterReq) {
	f := trace.F{"manager": c.base, "kind": req.Kind, "name": req.Name, "version": req.Version, "join_code": proto.IsJoinCode(c.enroll)}
	if p := proxyNow(); p != "" {
		u, _ := url.Parse(p)
		f["proxy"] = proto.ProxyLabel(u)
	}
	sp := tl().Step("enroll", f)
	b := &backoff{min: 2 * time.Second, max: 2 * time.Minute}
	for attempt := 1; ; attempt++ {
		c.mu.Lock()
		req.ID, req.Secret = c.id, c.secret
		c.mu.Unlock()
		var out struct{ ID, Secret string }
		err := c.post("/api/node/register", req, &out, true)
		if err == nil {
			trace.Secret(out.Secret)
			c.mu.Lock()
			c.id, c.secret = out.ID, out.Secret
			c.mu.Unlock()
			tl().SetNode(req.Name)
			if c.nodeFile != "" {
				if err := writeNodeState(c.nodeFile, &nodeState{Manager: firstNonEmpty(c.pinned, c.base), ID: out.ID, Secret: out.Secret, Name: req.Name}); err != nil {
					logf("keeping this agent's identity in %s: %v", c.nodeFile, err)
				}
			}
			sp.Set("node_id", out.ID)
			sp.Set("attempts", attempt)
			sp.EndMsg(nil, fmt.Sprintf("enrolled with the manager as %q (%s)", req.Name, out.ID))
			c.shipOnce.Do(func() { go c.ship.Run(make(chan struct{})) })
			if f := c.afterEnrol; f != nil {
				c.afterEnrol = nil
				f()
			}
			return
		}
		var ua errUnauthorized
		if errors.As(err, &ua) && strings.Contains(ua.msg, "has expired") {
			// The install command's code expired or was revoked: retrying
			// cannot help. The manager's sentence says what to do.
			sp.EndMsg(err, "the install command has expired")
			fmt.Fprintln(os.Stderr, ua.msg)
			tl().SyncFiles(3 * time.Second)
			os.Exit(exitExpired)
		}
		if c.id == "" && errors.As(err, &ua) && strings.Contains(ua.msg, "this is the migrated copy of") {
			// A new install on the new VM of a finished migration, with a
			// command from before its cutover: no retry changes that (on
			// the lab the command went on trying for minutes and said
			// nothing on the screen). An agent that has an identity (the
			// one that came over with the disks) keeps asking as before.
			sp.EndMsg(err, "this machine is the new VM of a finished migration")
			fmt.Fprintln(os.Stderr, ua.msg)
			tl().SyncFiles(3 * time.Second)
			os.Exit(exitExpired)
		}
		wait := pause(err, b)
		logf("enrolling with %s: %v (retrying in %s)", c.base, err, wait.Round(time.Second))
		if attempt == 1 || attempt%30 == 0 {
			sp.Event(trace.Warn, fmt.Sprintf("enrolling failed (attempt %d), retrying in %s", attempt, wait.Round(time.Second)), trace.F{"error": err.Error(), "attempt": attempt})
		}
		time.Sleep(wait)
	}
}

// loop polls for commands forever, enrolling again when the manager no
// longer knows this node.
func (c *mgrClient) loop(reg func() *manager.RegisterReq, status func() interface{}, handle func(manager.Command)) {
	c.register(reg())
	b := &backoff{min: time.Second, max: time.Minute}
	fails := 0
	for {
		var out struct{ Commands []manager.Command }
		in := map[string]interface{}{}
		if status != nil {
			in["status"] = status()
		}
		if off := c.clock.report(); off != nil {
			in["clock_off_ms"] = *off
		}
		var invSent []byte
		if c.inv != nil {
			if mc, b := c.inv.due(time.Now()); mc != nil {
				in["machine"], invSent = mc, b
			}
		}
		err := c.post("/api/node/poll", in, &out, false)
		if err == nil && invSent != nil {
			c.inv.delivered(invSent)
			tl().Event(trace.Info, "inventory", "this machine's inventory changed since it was last sent: the manager has the new one", nil)
		}
		if err != nil {
			var ua errUnauthorized
			if errors.As(err, &ua) {
				c.register(reg())
				continue
			}
			fails++
			wait := pause(err, b)
			if fails == 1 || fails%20 == 0 {
				tl().Event(trace.Warn, "connection", fmt.Sprintf("cannot reach the manager (%d failure(s)); trying again in %s", fails, wait.Round(time.Second)),
					trace.F{"error": err.Error(), "failures": fails})
			}
			time.Sleep(wait)
			continue
		}
		if fails > 0 {
			tl().Event(trace.Info, "connection", fmt.Sprintf("the manager answers again after %d failure(s)", fails), trace.F{"failures": fails})
			fails = 0
		}
		b.reset()
		for _, cmd := range out.Commands {
			handle(cmd)
		}
	}
}

func nodeName(name string) string {
	if name != "" {
		return name
	}
	h, _ := os.Hostname()
	return h
}

// ---------------------------------------------------------------------------
// Managed agent

func managedAgent(a *agentFlags, src *passSource) {
	enroll := a.enroll
	var ns *nodeState
	if a.nodeFile != "" {
		s, err := readNodeState(a.nodeFile)
		if err != nil {
			fatal("%v", err)
		}
		ns = s
		// The node's own secret proves who it is, and nothing else does:
		// an install code that reached the service through its
		// environment is not used. Seen on the lab (CentOS 6, no systemd,
		// 2026-12-05): the service had inherited the code from the
		// install command; at a second install the old service, its
		// secret just replaced by the new installer's enrolment, enrolled
		// again with that code and took the node back, and the installer
		// waited 10 minutes for a service the manager no longer let it
		// ask about.
		enroll = nodeFileEnroll
		// One service agent on a machine (Windows; see serviceLock).
		if !serviceLock() {
			logf("another hcimig agent already runs as this machine's service: this one ends")
			os.Exit(0)
		}
		go refreshTask()
	}
	c := newMgrClient(a.manager, enroll)
	if ns != nil {
		c.id, c.secret, c.nodeFile = ns.ID, ns.Secret, a.nodeFile
	}
	if a.wantService() {
		if !isAdmin() {
			logf("not run as root / Administrator: hcimig runs in this terminal only and leaves no service (run the command with sudo, or in an elevated PowerShell, to install it)")
		} else {
			c.nodeFile = servicePaths().nodeFile
			c.afterEnrol = func() {
				// Installed only when the service reached the manager
				// (installreport.go).
				finishInstall(newInstallFlow(c, a).run())
			}
		}
	}
	dataDial = c.dialer().Dial
	files := a.agentFiles(tl().SpoolDir())
	reg := func() *manager.RegisterReq {
		sp := tl().Step("inventory", nil)
		for attempt := 1; ; attempt++ {
			m, err := src.inventory()
			if err == nil {
				m.AgentInfo = "hcimig " + Version
				agentKernel = m.Kernel
				var disks []string
				for _, d := range m.Disks {
					disks = append(disks, fmt.Sprintf("%s %s %s boot=%v", d.Name, transfer.Human(d.Size), d.Table, d.Boot))
				}
				sp.Set("os", m.OS)
				sp.Set("kernel", m.Kernel)
				sp.Set("firmware", m.Firmware)
				sp.Set("cpus", m.CPUs)
				sp.Set("memory_mb", m.MemoryMB)
				sp.Set("disks", disks)
				sp.Set("nics", len(m.NICs))
				sp.Set("notes", m.Notes)
				sp.EndMsg(nil, fmt.Sprintf("inventory: %s, %s, %d disk(s)", m.OS, m.Firmware, len(m.Disks)))
				if c.inv != nil {
					c.inv.registered(m, time.Now())
				}
				req := &manager.RegisterReq{Kind: "agent", Name: nodeName(a.name), Version: Version, Machine: m, Via: a.via, AgentFiles: files,
					Service: a.nodeFile != "" && a.via == "" && a.vsphere == "" && a.nutanix == "" && a.scp == "" && !a.hyperv}
				// A reader of a VM says which, so the manager knows the
				// VM's place on its platform.
				switch {
				case a.vsphere != "":
					req.SourceURL, req.VMRef = a.vsphere, a.vm
				case a.nutanix != "":
					req.SourceURL, req.VMRef = a.nutanix, a.vm
				case a.scp != "":
					req.SourceURL, req.VMRef = a.scp, a.vm
				case a.hyperv:
					req.VMRef = a.vm
				}
				return req
			}
			logf("inventory: %v (retrying)", err)
			if attempt == 1 {
				sp.Event(trace.Warn, "inventory failed, retrying every 15 s", trace.F{"error": err.Error()})
			}
			time.Sleep(15 * time.Second)
		}
	}
	st := &agentBusy{}
	if ownDisks(a) {
		// This machine's own disks: what is on them can change while the
		// agent waits (a RAID set degrades, a disk is added).
		c.inv = &invWatch{
			take: func() (*inventory.Machine, error) {
				m, err := src.inventory()
				if err == nil {
					m.AgentInfo = "hcimig " + Version
				}
				return m, err
			},
			idle: func() bool {
				st.mu.Lock()
				defer st.mu.Unlock()
				return !st.running && !st.uninstalling && !st.updating
			},
		}
	}
	logf("waiting for instructions from the manager; leave this running")
	c.loop(reg, nil, func(cmd manager.Command) {
		switch cmd.Cmd {
		case "sync":
			st.mu.Lock()
			if st.running || st.uninstalling || st.updating {
				st.mu.Unlock()
				why := manager.SourceBusy
				if st.uninstalling {
					why = "hcimig is being removed from this source"
				}
				c.post("/api/node/report", manager.Report{Job: cmd.Job, Done: true, Pass: cmd.Pass, Error: why}, nil, false)
				return
			}
			st.running = true
			if cmd.NoAlloc {
				// The manager remembers, over restarts of this process, that
				// the platform's list was caught being wrong for this machine.
				atomic.StoreInt32(&allocDistrust, 1)
			}
			setReaderOwner(cmd.Owner, cmd.OwnerName, cmd.Adopt)
			ctl := newPassCtl(cmd.Job, cmd.Pass)
			st.ctl = ctl
			st.mu.Unlock()
			go func() {
				defer close(ctl.done)
				defer func() {
					st.mu.Lock()
					if st.ctl == ctl {
						st.running, st.ctl = false, nil
					}
					st.mu.Unlock()
				}()
				res, err := managedPass(c, a, src, cmd, ctl)
				if ctl.isDetached() {
					return // stopped, released and reported by abortPass already
				}
				rep := manager.Report{Job: cmd.Job, Done: true, Result: res, Pass: cmd.Pass}
				if err != nil && ctl.stopped() {
					rep.Error, rep.Stopped = errStopped.Error(), true
					tl().With(cmd.Job, cmd.Pass).Event(trace.Info, "pass.stop", "pass stopped by the operator; the source was released", nil)
				} else if err != nil {
					rep.Error = err.Error()
					tl().With(cmd.Job, cmd.Pass).Errorf("pass failed: %v", err)
				}
				// The manager reads the trail right after the report.
				c.flushLogs(5 * time.Second)
				// Keep trying for about an hour: over a WAN the manager may be
				// out of reach for a while, and the result must not be lost.
				b := &backoff{min: 2 * time.Second, max: time.Minute}
				for i := 0; i < 80; i++ {
					err := c.post("/api/node/report", rep, nil, false)
					if err == nil {
						return
					}
					time.Sleep(pause(err, b))
				}
			}()
		case "update":
			// Between copies only: the manager asks when none runs, and a
			// copy that starts meanwhile wins.
			st.mu.Lock()
			if st.running || st.uninstalling || st.updating {
				st.mu.Unlock()
				logf("an update to %s was asked for while a copy runs: not now", cmd.Options["version"])
				return
			}
			st.updating = true
			st.mu.Unlock()
			go func() {
				logf("updating hcimig from %s to %s (asked by the manager)", Version, cmd.Options["version"])
				err := selfUpdate(c, cmd.Options["version"])
				st.mu.Lock()
				if err == nil && st.running {
					err = fmt.Errorf("a copy started meanwhile; the new program is in place and runs at the next start")
				}
				st.updating = false
				st.mu.Unlock()
				if err != nil {
					tl().Errorf("the update to %s failed: %v; this agent goes on with %s", cmd.Options["version"], err, Version)
					reportUpdateFailed(c, cmd.Options["version"], err)
					c.flushLogs(5 * time.Second)
					return
				}
				logf("updated to %s: starting again", cmd.Options["version"])
				c.flushLogs(5 * time.Second)
				restartLater()
				os.Exit(exitUpdated)
			}()
		case "abort":
			abortPass(c, st, cmd)
		case "shutdown-source":
			logf("the manager asked this source to shut down (cutover complete)")
			shutdownSource(src, cmd)
			c.flushLogs(10 * time.Second)
		case "start-source":
			// The cutover did not happen although the source had been shut
			// down before its final copy (manager/shutfirst.go).
			go func() {
				startSourceAgain(st, src, cmd)
				c.flushLogs(10 * time.Second)
			}()
		case "disconnect-source":
			logf("the manager asked this source to go off the network (cutover complete)")
			disconnectSource(src, cmd)
			c.flushLogs(agentOffDelay - 2*time.Second)
			// Windows: the cards are disabled here, now that the manager has
			// the word; cards that are still enabled are said while the
			// network is still there to say it.
			if do := takePendingOff(); do != nil {
				if err := do(); err != nil {
					tl().With(cmd.Job, cmd.Pass).Failed("power.source-off", "source network cards NOT disabled", err, trace.F{"os": runtime.GOOS, "how": "disconnect"})
					c.flushLogs(10 * time.Second)
				} else {
					logf("this machine's network cards are disabled")
				}
			}
		case "uninstall":
			go func() {
				then := func() (time.Duration, error) { return shutdownSource(src, cmd) }
				if cmd.Disconnect {
					then = func() (time.Duration, error) { return disconnectSource(src, cmd) }
				}
				if _, removed := agentUninstall(c, st, files, cmd, then, time.Minute); removed {
					logf("hcimig was removed from this machine; this program now exits")
					os.Exit(0)
				}
			}()
		}
	})
}

// agentBusy guards a managed agent's passes and its removal.
type agentBusy struct {
	mu                              sync.Mutex
	running, uninstalling, updating bool
	ctl                             *passCtl // the running pass
}

// abortPass carries out the manager's "abort": the running pass of that job
// ends (connection closed, source released as at a normal end) and is
// reported as stopped. Polling goes on meanwhile: this returns at once.
func abortPass(c *mgrClient, st *agentBusy, cmd manager.Command) {
	lt := tl().With(cmd.Job, cmd.Pass)
	report := func(r manager.Report) {
		go func() {
			b := &backoff{min: 2 * time.Second, max: time.Minute}
			for i := 0; i < 40; i++ {
				if err := c.post("/api/node/report", r, nil, false); err == nil {
					return
				}
				time.Sleep(pause(errors.New("retry"), b))
			}
		}()
	}
	st.mu.Lock()
	ctl := st.ctl
	st.mu.Unlock()
	if ctl == nil || ctl.job != cmd.Job {
		// Nothing runs here for that job (it ended, or never started): say so,
		// so the manager closes its side at once.
		lt.Event(trace.Info, "pass.stop", "stop asked, but no copy of this job is running here", nil)
		report(manager.Report{Job: cmd.Job, Pass: cmd.Pass, Done: true, Stopped: true, Error: errStopped.Error() + " (no copy was running on the source)"})
		return
	}
	ok, why := ctl.abort()
	if !ok {
		lt.Event(trace.Info, "pass.stop", "stop refused: "+why, nil)
		report(manager.Report{Job: cmd.Job, Pass: ctl.pass, StopRefused: why})
		return
	}
	logf("the manager asked to stop the running copy; ending it and releasing the source")
	lt.Event(trace.Info, "pass.stop", "stop asked by the manager: closing the data connection; the source is released as at a normal end", trace.F{"pass": ctl.pass})
	go func() {
		how := stopOutcome(ctl, abortGrace, openGrace, func() {
			lt.Event(trace.Info, "pass.stop", "the source is still being opened (a shadow copy, snapshot or checkpoint is being made, and that cannot be interrupted): the copy ends and releases it as soon as that returns; "+
				"nothing new starts on this source until then", trace.F{"wait_up_to_s": int(openGrace.Seconds())})
		})
		note := " (the pass did not end by itself; the source was released)"
		switch how {
		case "ended":
			return // the pass ended and reported itself
		case "released":
			// A read that hangs did not notice the closed connection: the
			// source was released (snapshot removed, thawed); report, and
			// free the agent.
			lt.Event(trace.Warn, "pass.stop", fmt.Sprintf("the pass did not end within %s after the stop; the source was released anyway", abortGrace), trace.F{"released": true})
		default:
			lt.Event(trace.Warn, "pass.stop", fmt.Sprintf("the source was still being opened %s after the stop: nothing was there to release. What its opening still makes is released when it returns; "+
				"look for a shadow copy, snapshot or checkpoint left on the source if it never does", abortGrace+openGrace), trace.F{"released": false})
			note = " (the source was still being opened; nothing was there to release)"
		}
		st.mu.Lock()
		if st.ctl == ctl {
			st.running, st.ctl = false, nil
		}
		st.mu.Unlock()
		report(manager.Report{Job: cmd.Job, Pass: ctl.pass, Done: true, Stopped: true, Error: errStopped.Error() + note})
	}()
}

// agentUninstall carries out the manager's "uninstall": it never aborts a
// copy (a pass that is just ending gets passWait to finish, else the removal
// is refused), removes what this agent created, shuts the source down when
// asked (after the removal), reports to the manager and says whether the
// process should now exit.
func agentUninstall(c *mgrClient, st *agentBusy, files *inventory.AgentFiles, cmd manager.Command, shutdown func() (time.Duration, error), passWait time.Duration) (*manager.UninstallResult, bool) {
	st.mu.Lock()
	st.uninstalling = true // no new pass starts from here on
	st.mu.Unlock()
	for deadline := time.Now().Add(passWait); ; time.Sleep(100 * time.Millisecond) {
		st.mu.Lock()
		r := st.running
		st.mu.Unlock()
		if !r || time.Now().After(deadline) {
			break
		}
	}
	lt := tl().With(cmd.Job, cmd.Pass)
	st.mu.Lock()
	if st.running {
		st.uninstalling = false
		st.mu.Unlock()
		res := &manager.UninstallResult{State: "refused", Detail: errBusy.Error()}
		lt.Failed("cleanup.agent", "hcimig not removed", errBusy, nil)
		uninstallReport(c, cmd.Job, res)
		return res, false
	}
	st.mu.Unlock()
	logf("the manager asked to remove hcimig from this machine")
	u := &uninstaller{files: files, closeSpool: func() { tl().CloseSpool() }, removeProgram: removeRunningProgram, lt: lt, step: "cleanup.agent"}
	res := u.run()
	if (cmd.Shutdown || cmd.Disconnect) && res.State != "refused" && shutdown != nil {
		if cmd.Disconnect {
			res.Then = "disconnect"
		}
		if offIn, err := shutdown(); err != nil {
			res.Shutdown = "failed: " + err.Error()
		} else {
			res.Shutdown, res.ShutdownIn = "requested", int(offIn/time.Second)
		}
	}
	if err := uninstallReport(c, cmd.Job, res); err != nil {
		logf("could not tell the manager that hcimig was removed: %v", err)
	}
	// Windows, told to go off the network: the cards are disabled here, by
	// this process, now that the manager has the word (pendingOff). Cards
	// that are still enabled are said: the network is still there to say it.
	if do := takePendingOff(); do != nil {
		if err := do(); err != nil {
			logf("this machine could not take itself off the network: %v", err)
			res.Shutdown, res.ShutdownIn = "failed: "+err.Error(), 0
			if err := uninstallReport(c, cmd.Job, res); err != nil {
				logf("could not tell the manager that the network cards are still enabled: %v", err)
			}
		} else {
			logf("this machine's network cards are disabled")
		}
	}
	printUninstall(res)
	if res.State == "refused" {
		st.mu.Lock()
		st.uninstalling = false
		st.mu.Unlock()
		return res, false
	}
	return res, true
}

// shutsDownThisMachine: the source is this computer's own disks (an agent
// on the machine, or a machine started from the boot image), so switching
// this computer off is switching the source off. For a VM read through its
// platform it is not: that takes the platform's own call (src.shutdown).
func shutsDownThisMachine(src *passSource) bool { return src.shutdown == nil && src.platform == "" }

// agentOffDelay is how long after the request an agent's own computer
// starts to shut down: long enough to tell the manager, short because the
// new VM is not started before the source is off the network, and that
// wait is part of the outage.
const agentOffDelay = 10 * time.Second

// shutThisComputerDown asks the operating system to shut this computer
// down and says in how long it will. run and haveSystemd are replaced in
// tests.
//
// Linux: a one-off systemd timer, which is not part of the agent's own
// service and so outlives the agent's removal. Where that is not possible
// (no systemd, or one too old for the timer's accuracy setting) the
// system's own "shutdown", whose shortest delay is one minute.
func shutThisComputerDown(goos string, haveSystemd bool, run func(name string, args ...string) error) (time.Duration, error) {
	const why = "hcimig: migrated to Sangfor HCI"
	secs := strconv.Itoa(int(agentOffDelay / time.Second))
	if goos == "windows" {
		return agentOffDelay, run("shutdown", "/s", "/t", secs, "/c", why)
	}
	if haveSystemd {
		if err := run("systemd-run", "--on-active="+secs, "--timer-property=AccuracySec=1s", "--description="+why, "systemctl", "poweroff"); err == nil {
			return agentOffDelay, nil
		}
	}
	return time.Minute, run("shutdown", "-h", "+1", why)
}

// shutdownSource powers the source off at the end of a cutover. offIn is
// in how long the source will be off when that is only requested here (an
// agent's own computer); 0 when the source is off already as this returns
// (a VM switched off through its platform).
func shutdownSource(src *passSource, cmd manager.Command) (offIn time.Duration, err error) {
	sp := tl().With(cmd.Job, cmd.Pass).Step("power.source-off", trace.F{"os": runtime.GOOS})
	if src.shutdown != nil {
		if err = src.shutdown(); err != nil {
			logf("shutting the source down failed: %v", err)
		}
	} else if !shutsDownThisMachine(src) {
		// The source is a VM read through its platform and this build has no
		// way to power it off there. "shutdown" here would switch off the
		// computer that runs the reader, not the source.
		err = fmt.Errorf("hcimig cannot shut a %s source down: shut the VM down on its platform by hand", src.platform)
		logf("%v", err)
	} else {
		_, statErr := os.Stat("/run/systemd/system")
		offIn, err = shutThisComputerDown(runtime.GOOS, statErr == nil, func(name string, args ...string) error { return exec.Command(name, args...).Run() })
		if err == nil {
			// The manager starts the new VM when this time has passed.
			sp.Set("off_in_s", int(offIn/time.Second))
		}
	}
	sp.EndMsg(err, "source shutdown requested")
	return offIn, err
}

// startSourceAgain carries out the manager's "start-source": the source VM
// was shut down before a final copy and the cutover did not happen.
//
// Never while a copy still reads its disks: a VM that is off is read without
// a snapshot, and one that starts meanwhile writes into what is being read.
// A copy the manager gave up may still be running here (it reaches the new
// VM again by itself): it is ended first. One that is past the point of no
// return is the cutover happening: the source stays off.
func startSourceAgain(st *agentBusy, src *passSource, cmd manager.Command) error {
	sp := tl().With(cmd.Job, cmd.Pass).Step("power.source-on", trace.F{"source": src.name})
	st.mu.Lock()
	running := st.ctl
	st.mu.Unlock()
	if running != nil {
		if ok, why := running.abort(); !ok {
			return sp.End(fmt.Errorf("the source is NOT started: a final copy of it is still running here and is past the point where it can be stopped (%s)", why))
		}
		sp.Infof("a copy of this source was still running here: it is ended first (a VM must not start while its disks are read without a snapshot)")
		select {
		case <-running.done:
		case <-time.After(abortGrace):
			running.forceRelease()
			st.mu.Lock()
			if st.ctl == running {
				st.running, st.ctl = false, nil
			}
			st.mu.Unlock()
		}
	}
	// Not while a shutdown of it is still going on: started then, it would
	// be reported as running and go off after.
	srcPower.Lock()
	defer srcPower.Unlock()
	if src.start == nil {
		return sp.End(fmt.Errorf("hcimig cannot start a %s source: start the VM on its platform by hand", src.platform))
	}
	if err := src.start(); err != nil {
		return sp.End(fmt.Errorf("%v: THE SOURCE IS STILL OFF, start it on its platform by hand", err))
	}
	return sp.EndMsg(nil, "the source is started again")
}

// srcPower: one power operation on the source VM at a time.
var srcPower sync.Mutex

// shutSourceFirst shuts the source VM down through its platform before the
// final copy reads it (manager/shutfirst.go), and tells the manager that it
// is off. A source that cannot be shut down is read running, as before; the
// manager then has it shut down after the cutover.
func shutSourceFirst(c *mgrClient, lt *trace.Logger, src *passSource, cmd manager.Command) {
	if !shutFirst(lt, src) {
		return
	}
	for i := 0; i < 5; i++ {
		if c.post("/api/node/report", manager.Report{Job: cmd.Job, Pass: cmd.Pass, SourceOff: true}, nil, false) == nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

// shutFirst shuts the source down before the final copy and says whether
// this program did it. A source that was off already is left as it is and
// is NOT counted as shut down by this program: the manager then does not
// start it again when the cutover does not happen (the lab, 2026-12-05: a
// cutover of a VM that somebody had powered off before was stopped, and
// the VM was started).
func shutFirst(lt *trace.Logger, src *passSource) bool {
	sp := lt.Step("power.source-off", trace.F{"before_final": true})
	if src.isOff != nil {
		if off, err := src.isOff(); err == nil && off {
			sp.Set("was_off", true)
			sp.EndMsg(nil, "the source was off already: nothing is shut down, the final copy reads its disks as they are. If this cutover does not happen it stays off: it is started again only when it was shut down for the cutover")
			return false
		}
	}
	sp.Infof("the source is shut down before the final copy, as chosen: nothing it writes can then be missed")
	srcPower.Lock()
	err := src.shutdown()
	srcPower.Unlock()
	if err != nil {
		sp.Warnf("the source could not be shut down before the final copy (%v): the copy reads it while it runs, and it is shut down after the cutover", err)
		sp.Skip("not shut down before the final copy")
		return false
	}
	sp.EndMsg(nil, "the source is off; the final copy reads its disks as they are")
	return true
}

func managedPass(c *mgrClient, a *agentFlags, src *passSource, cmd manager.Command, ctl *passCtl) (*transfer.SendResult, error) {
	trace.Secret(cmd.Token)
	lt := tl().With(cmd.Job, cmd.Pass)
	cs := lt.Step("connect", trace.F{"targets": cmd.Targets, "relay": cmd.Relay})
	target := ""
	var tried []string
	for _, t := range cmd.Targets {
		start := time.Now()
		conn, err := (&net.Dialer{Timeout: 4 * time.Second}).Dial("tcp", t)
		if err == nil {
			conn.Close()
			target = t
			break
		}
		tried = append(tried, fmt.Sprintf("%s: %v (%dms)", t, err, time.Since(start).Milliseconds()))
	}
	if len(tried) > 0 {
		cs.Set("direct_failures", tried)
	}
	if target == "" {
		if cmd.Relay == "" {
			return nil, cs.End(fmt.Errorf("cannot reach the destination VM at %s and no relay is allowed for this job", strings.Join(cmd.Targets, ", ")))
		}
		target = cmd.Relay
		reason := "the job is set to always use the relay"
		if len(cmd.Targets) > 0 {
			reason = "direct connection failed: " + strings.Join(tried, "; ")
		}
		cs.Set("mode", "relay")
		cs.Set("reason", reason)
		cs.Infof("destination VM not reachable directly; sending through the manager relay %s (%s)", target, reason)
	} else {
		cs.Set("mode", "direct")
		cs.Infof("sending directly to the destination VM at %s", target)
	}
	cs.Set("target", target)
	fl := *a
	fl.final, fl.rehash, fl.noComp, fl.limitMbps = cmd.Final, cmd.Rehash, !cmd.Compress, cmd.LimitMbps
	last := time.Time{}
	o := fl.sendOptions(func(p transfer.Progress) {
		if p.Phase == "finalizing" {
			ctl.markFinalizing() // from here on the pass is not stopped
		}
		if time.Since(last) > 3*time.Second || p.Phase != "syncing" {
			last = time.Now()
			pp := p
			go c.post("/api/node/report", manager.Report{Job: cmd.Job, Progress: &pp, Pass: cmd.Pass}, nil, false)
		}
	})
	for k, v := range cmd.Options {
		o.FinalizeOptions[k] = v
	}
	o.Pass = cmd.Pass
	o.ResumeFinal = cmd.Final && cmd.Resume && cmd.FinalID != ""
	o.FinalID = cmd.FinalID
	o.AcceptUnreadable = cmd.Final && cmd.AcceptUnreadable
	o.Sample, o.Audit, o.NoRecord = cmd.Sample, cmd.Audit, cmd.NoRecord
	o.Last = cmd.Last // what the manager kept of the last good pass; this process's own memory of it wins
	src.plain, src.plainIDs = cmd.PlainDisks, cmd.PlainIDs
	src.pd = cmd.ProtectionDomain
	if ctl.stopped() {
		cs.Skip("the pass was stopped by the operator before it connected")
		return nil, errStopped
	}
	if cmd.Final && cmd.ShutdownFirst && src.shutdown != nil {
		shutSourceFirst(c, lt, src, cmd)
		if ctl.stopped() {
			// Stopped while the guest shut down: the manager has the word
			// that the source is off and has it started again.
			cs.Skip("the pass was stopped by the operator while the source shut down")
			return nil, errStopped
		}
	}
	return runPassCtl(lt, src, target, cmd.Job, cmd.Token, cmd.Freeze, cmd.Disks, o, a.retries, cs, ctl)
}

// ---------------------------------------------------------------------------
// Managed receiver

func localIPs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			out = append(out, n.IP.String())
		}
	}
	return out
}

func managedReceiver(r *receiverFlags, rc *transfer.Receiver) {
	c := newMgrClient(r.manager, r.enroll)
	// This machine's memory is lost when the manager switches the VM to its
	// own disk after the final pass: ship everything before reporting it.
	rc.BeforeDone = func(lt *trace.Logger) {
		sp := lt.Step("log.flush", trace.F{"buffered": tl().LastSeq() - tl().AckedSeq()})
		sp.End(c.flushLogs(10 * time.Second))
		c.flushLogs(3 * time.Second) // the log.flush event itself
	}
	srv := &receiver.Server{R: rc, Logf: logf, Trace: tl(), Dial: c.dialer().Dial}
	go func() {
		if err := srv.Listen(r.listen); err != nil {
			fatal("%v", err)
		}
	}()
	go srv.Relay("")
	reg := func() *manager.RegisterReq {
		// Wait for an address: the manager tells sources where to connect.
		for i := 0; i < 20 && len(localIPs()) == 0; i++ {
			time.Sleep(3 * time.Second)
		}
		_, macs, _ := receiver.LocalInfo()
		req := &manager.RegisterReq{Kind: "receiver", Name: nodeName(r.name), Version: Version, MACs: macs, IPs: localIPs()}
		if runtime.GOOS == "linux" {
			req.Hardware = inventory.ReadHardware("")
		}
		if req.Name == "hcimig" && len(req.IPs) > 0 {
			req.Name = "vm-" + req.IPs[0]
		}
		for _, d := range rc.Disks {
			req.DiskMB = append(req.DiskMB, d.Size()>>20)
			// Said to the manager so that a machine whose disks already
			// hold something is never taken as a new VM without a person
			// choosing it.
			req.DiskData = append(req.DiskData, transfer.HoldsData(d, d.Size()))
		}
		return req
	}
	c.loop(reg, func() interface{} { return rc.Status() }, func(cmd manager.Command) {
		switch cmd.Cmd {
		case "serve":
			trace.Secret(cmd.Token)
			if j, _, _ := currentJob(srv); j != cmd.Job {
				tl().With(cmd.Job, cmd.Pass).Event(trace.Info, "bind", "assigned to job "+cmd.Job+" by the manager", trace.F{"relay": cmd.Relay})
			}
			srv.SetPass(cmd.Pass)
			srv.SetJob(cmd.Job, cmd.Token, cmd.Relay)
		case "drop":
			// The operator stopped the copy: end its session (never while the
			// guest is being adapted). Blocks already written stay.
			n, err := srv.Drop(cmd.Job)
			lt := tl().With(cmd.Job, cmd.Pass)
			if err != nil {
				lt.Event(trace.Info, "pass.stop", "the manager asked to drop the session; not done: "+err.Error(), nil)
			} else {
				lt.Event(trace.Info, "pass.stop", fmt.Sprintf("the operator stopped the copy: %d connection(s) of this job closed; blocks already written are kept", n), trace.F{"closed": n})
			}
		case "adapt":
			// A test start: this machine is a clone of a migration's new VM.
			// Adapt the copied system on its disks; the manager reads the
			// result from the status and then starts the clone from them.
			lt := tl().With(cmd.Job, 0)
			lt.Event(trace.Info, "bind", "this machine is a test copy of the new VM of job "+cmd.Job+": adapting the copied system, no copy is made", nil)
			go func(cmd manager.Command) {
				if _, _, err := rc.Adapt(lt, cmd.Machine, cmd.Options); err != nil {
					lt.Event(trace.Error, "finalize", "the test copy could not be adapted: "+err.Error(), nil)
				}
			}(cmd)
		case "finished":
			// The console menu reads this line.
			logf("this VM's migration is finished and it started from the hcimig image again: set the boot order to disk first (or detach the image) and restart it")
		case "poweroff", "reboot":
			c.flushLogs(10 * time.Second)
			afterFinal(cmd.Cmd)
		}
	})
}

func currentJob(s *receiver.Server) (string, string, string) { return s.Job, s.Token, "" }
