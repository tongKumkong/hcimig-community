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
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/receiver"
	"hcimig/internal/sockets"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/track"
	"hcimig/internal/transfer"
	"hcimig/internal/wintrack"
)

// mgrClient talks to the manager's node API. The manager URL carries the
// fingerprint of its certificate (https://host:8443#sha256=...), which is
// pinned: the enrollment secret is never sent to anything else.
type mgrClient struct {
	// base: the address in use (mgraddr.go: at). pin: the manager's key.
	base, enroll, pin string
	// pinned: base with that key (kept in the node file, so that
	// "agent --uninstall" can report over a pinned connection).
	pinned string
	// places: the addresses the manager is known at; heard: when it last
	// answered at the one in use; moved: is told of another one. The rest is
	// used by the goroutine of loop only: when the others were asked last; the
	// question at the address this node belongs to (homeward); the node file is
	// to be written when this machine's writes go on.
	places      mgrPlaces
	waits       addrWaits
	heard       time.Time
	moved       func(string)
	askedOthers time.Time
	homeSaid    chan string
	askingHome  bool
	homeNext    time.Time
	homeWait    time.Duration
	homeSince   time.Time
	laterPlaces bool
	// nodeFile: where the node's id and secret are kept (a service); after
	// the first enrolment afterEnrol runs once (installing the service).
	nodeFile, name string
	afterEnrol     func()
	hc             *http.Client
	logs           *http.Client // log shipping: no overall timeout, the context decides
	names          lastAddr     // the manager's address when its name is not found any more
	mu             sync.Mutex
	id, secret     string
	// accepted: the manager took this run of the program for the node it says
	// it is. Id and secret come from a file on the disks that a copy reads, and
	// the registration alone shows the machine: before that, nothing else is
	// said with them, no log line either (the copied lines go by the same
	// numbers as the source's own, and the manager keeps the first it gets).
	accepted atomic.Bool
	ship     *trace.Shipper
	shipOnce sync.Once
	clock    *nodeClock
	// inv: set for an agent that runs in the machine it migrates; its
	// inventory goes with a poll when it changed (invwatch.go).
	inv *invWatch
	// laterSecret: a new node secret that waits until this machine's writes
	// go on (takeSecret). Used by the goroutine of loop only.
	laterSecret string
	// leaving: the order to remove hcimig was taken, and not refused.
	leaving atomic.Bool
	// lastOrder: the mark of the order taken last; each poll says it, and
	// the manager gives again what it gave after it (manager/orders.go).
	// Used by the goroutine of loop only. runs: a source reader's word on
	// the copy it runs. record: set for an agent inside its machine, the
	// session of the record of writes it holds in its memory
	// (manager/agentrecord.go).
	lastOrder string
	runs      func() manager.NodeRuns
	record    func() string
	cards     func() []string // set for an agent inside its machine: cardsNow
	// people: set for an agent inside a Windows: who works with it.
	people *peopleHere
	// talks: set for an agent inside its machine: with whom that is connected.
	talks *talkWatch
	// over: set for a new VM: takes the manager's word on the copies that are
	// over, which every answer to a poll carries.
	over func(manager.CopiesOver)
}

func newMgrClient(url, enroll string) *mgrClient {
	pin := ""
	if i := strings.Index(url, "#sha256="); i >= 0 {
		pin, url = strings.ToLower(url[i+8:]), url[:i]
	} else {
		logf("WARNING: manager URL has no #sha256= fingerprint; the manager's identity is not verified")
	}
	if enroll == "" {
		fatal("managed mode needs the enrollment secret (--enroll or env HCIMIG_ENROLL)")
	}
	trace.Secret(enroll)
	// TCP keep-alive on every connection; a long-poll answers within 20 s
	// (pollSlack), so 60 s without an answer means the link is dead. The proxy comes
	// from --proxy or HTTPS_PROXY/NO_PROXY; TLS runs inside the tunnel, so
	// the fingerprint is still checked end to end.
	c := &mgrClient{base: strings.TrimRight(url, "/"), enroll: enroll, pin: pin, clock: newNodeClock(bootImage()), heard: time.Now(), waits: usualWaits, homeSaid: make(chan string, 1)}
	c.names.dial = (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 15 * time.Second}).DialContext
	dial := c.names.DialContext
	tr := &http.Transport{TLSClientConfig: proto.PinnedTLS(pin), Proxy: proxyForURL, DialContext: dial, TLSHandshakeTimeout: 20 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second, IdleConnTimeout: 60 * time.Second}
	ltr := &http.Transport{TLSClientConfig: proto.PinnedTLS(pin), Proxy: proxyForURL, DialContext: dial, TLSHandshakeTimeout: 20 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second, MaxIdleConnsPerHost: 2, IdleConnTimeout: 60 * time.Second}
	c.hc, c.logs = &http.Client{Transport: tr, Timeout: 60 * time.Second}, &http.Client{Transport: ltr}
	c.places.given = c.base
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
	if !c.accepted.Load() {
		return 0, errors.New("not enrolled yet")
	}
	c.mu.Lock()
	id, secret := c.id, c.secret
	c.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, "POST", c.at()+"/api/node/logs", bytes.NewReader(body))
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
	if !c.accepted.Load() {
		return errors.New("not enrolled with the manager")
	}
	return c.ship.Flush(d)
}

func (c *mgrClient) post(path string, in, out interface{}, enroll bool) error {
	return c.postCtx(context.Background(), path, in, out, enroll)
}

// pollSlack: how much longer than the manager holds a poll its answer is waited for.
// An answer that was lost on the way may have had an order in it, for example the one
// that takes a source off the network for its new VM: the manager gives it again with
// the next poll.
var pollSlack = 15 * time.Second

func (c *mgrClient) poll(in, out interface{}) error {
	most := manager.PollWait + pollSlack
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var late atomic.Bool
	t := time.AfterFunc(time.Hour, func() { late.Store(true); cancel() })
	defer t.Stop()
	// From when it was sent: an inventory in it may take its time on a slow line.
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { t.Reset(most) }})
	err := c.postCtx(ctx, "/api/node/poll", in, out, false)
	if err != nil && late.Load() {
		return fmt.Errorf("no answer from the manager within %s", most)
	}
	return err
}

func (c *mgrClient) postCtx(ctx context.Context, path string, in, out interface{}, enroll bool) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, "POST", c.at()+path, bytes.NewReader(b))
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
	c.heardIt()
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
	f := trace.F{"manager": c.at(), "kind": req.Kind, "name": req.Name, "version": req.Version, "join_code": proto.IsJoinCode(c.enroll)}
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
		if c.record != nil {
			s := c.record()
			req.Record = &s
		}
		if c.cards != nil {
			req.Cards = c.cards()
		}
		var out struct{ ID, Secret string }
		err := c.post("/api/node/register", req, &out, true)
		if err == nil {
			trace.Secret(out.Secret)
			ns := &nodeState{ID: out.ID, Secret: out.Secret, Name: req.Name}
			c.mu.Lock()
			c.id, c.secret = out.ID, out.Secret
			c.putPlaces(ns)
			c.mu.Unlock()
			c.accepted.Store(true)
			tl().SetNode(req.Name)
			if c.nodeFile != "" {
				ns.On = machineHere()
				if err := writeNodeState(c.nodeFile, ns); err != nil {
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
		c.homeward()
		if c.elsewhere() {
			continue
		}
		wait := pause(err, b)
		logf("enrolling with %s: %v (retrying in %s)", c.at(), err, wait.Round(time.Second))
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
		c.homeward()
		var out struct {
			Commands []manager.Command
			Over     *manager.CopiesOver
			Managers *manager.Addresses
			Talks    bool
			Awake    bool
			// LookEvery: how long, in seconds, a reader waits between two looks
			// that nobody asked for (0: an older manager; invwatch.go).
			LookEvery int `json:"look_every"`
		}
		in := map[string]interface{}{"order": c.lastOrder}
		if p := c.knownPlaces(); p != nil {
			in["managers"] = p
		}
		if c.runs != nil {
			in["runs"] = c.runs()
		}
		if c.record != nil {
			in["record"] = c.record()
		}
		if c.people != nil {
			if w := c.people.word(time.Now()); w != nil {
				in["signed_in"] = w
			}
			if w := c.people.files(time.Now()); w != nil {
				in["open_files"] = w
			}
		}
		var talksSaid func()
		if c.talks != nil {
			var t *sockets.Talks
			if t, talksSaid = c.talks.word(time.Now()); t != nil {
				in["talks"] = t
			}
		}
		if status != nil {
			in["status"] = status()
		}
		if off := c.clock.report(); off != nil {
			in["clock_off_ms"] = *off
		}
		if off := c.clock.hardware(); off != nil {
			in["hw_clock_off_ms"] = *off
		}
		if h := servicesHeld(); h != nil {
			in["services_held"] = h
		}
		var invSent []byte
		refusedSaid := false
		if c.inv != nil {
			if s := c.inv.signInRefused(); s != "" {
				in["sign_in_refused"], refusedSaid = s, true
			}
			if mc, b := c.inv.due(time.Now()); mc != nil {
				in["machine"], invSent = mc, b
			}
		}
		err := c.poll(in, &out)
		if err == nil && refusedSaid {
			c.inv.signInSaid()
		}
		if err == nil && invSent != nil {
			c.inv.delivered(invSent)
			tl().Event(trace.Info, "inventory", "the manager has this machine's inventory as seen now (changed since it was last sent, asked for, or looked at again after a copy refused for its disks)", nil)
		}
		if err != nil {
			var ua errUnauthorized
			if errors.As(err, &ua) {
				c.register(reg())
				continue
			}
			managerSilent()
			stayAwake.toCome(false, tl())
			fails++
			if c.elsewhere() {
				continue
			}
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
		if c.talks != nil {
			if talksSaid != nil {
				talksSaid()
			}
			c.talks.wanted(out.Talks)
		}
		managerAnswered()
		stayAwake.toCome(out.Awake, tl())
		if c.inv != nil {
			c.inv.pace(time.Duration(out.LookEvery) * time.Second)
		}
		c.takeSecret("")
		if out.Managers != nil {
			c.told(*out.Managers)
		} else if c.laterPlaces || c.names.news() {
			c.keepPlaces()
		}
		if out.Over != nil && c.over != nil {
			c.over(*out.Over) // before an order opens this machine to a source
		}
		for _, cmd := range out.Commands {
			c.lastOrder = cmd.Order
			if cmd.Cmd == manager.CmdRekey {
				if !c.leaving.Load() {
					c.takeSecret(cmd.Secret)
				}
				continue
			}
			if cmd.Cmd == "uninstall" {
				// The node file goes: a secret written now, or after it, would
				// be left behind. The manager ends the old one (cutoverDone).
				c.laterSecret = ""
				c.leaving.Store(true)
			}
			handle(cmd)
		}
	}
}

// cardsNow is the addresses of this machine's network cards at this moment. Its
// inventory may be from before the system had the card's driver (a new VM's first start).
func cardsNow() (l []string) {
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if len(i.HardwareAddr) == 6 {
			l = append(l, i.HardwareAddr.String())
		}
	}
	return l
}

// takeSecret takes a new node secret now, or, while this machine's writes
// are paused, as soon as they go on: the node file is on a paused disk, and
// an agent that waits for that write answers the manager no more. On the
// lab (2026-12-22) that ended a pause that was to be kept until the source
// was off the network: after two minutes without the manager the writes went
// on. "": only one that waits.
func (c *mgrClient) takeSecret(secret string) {
	if secret != "" {
		trace.Secret(secret)
		c.laterSecret = secret
	}
	if c.laterSecret == "" || (c.nodeFile != "" && writesArePaused()) {
		return
	}
	s := c.laterSecret
	c.laterSecret = ""
	c.rekey(s)
}

// rekey takes the new node secret the manager handed this node (after a
// copy of its machine: the old one is on the copied disks). It is written
// to the node file first: a node that cannot keep it goes on with the old
// one, which the manager accepts until the new one is used.
func (c *mgrClient) rekey(secret string) {
	if secret == "" {
		return
	}
	trace.Secret(secret)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodeFile != "" {
		ns := &nodeState{}
		c.putPlaces(ns)
		if old, err := readNodeState(c.nodeFile); err == nil {
			ns = old
		}
		ns.ID, ns.Secret = c.id, secret
		if err := writeNodeState(c.nodeFile, ns); err != nil {
			logf("keeping this machine's new node secret in %s: %v (the present one stays in use)", c.nodeFile, err)
			return
		}
	}
	c.secret = secret
	tl().Event(trace.Info, "enroll.rekeyed", "this machine's node secret was renewed after a copy: the one on the copied disks no longer works", nil)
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

// keptIdentity: who this machine is to the manager, when the install command
// is run again on it (an update, a repair, "let me run it once more"). With
// the command's code alone the manager, which still saw the earlier service
// seconds ago, took the machine for another one: it was listed a second
// time, or under an older record of it, and the migration set up for it lost
// its source (the lab, 2026-12-22). Only for the same manager, which gets
// back the secret it gave: the one at the same address, or with the same key
// (the pin that the connection is held to), which has another address for
// machines at other sites. And only for the same name: a clone of the machine
// under a name of its own is another machine, and so is the new VM, which has
// the name. An id the manager does not know, or whose secret it has replaced,
// is passed over there and the code decides.
func keptIdentity(nodeFile, mgr, name string) (id, secret string) {
	ns, err := readNodeState(nodeFile)
	if err != nil || ns.ID == "" || !strings.EqualFold(ns.Name, name) || ns.On.elsewhere() {
		return "", ""
	}
	was, key := proto.SplitPin(ns.Manager)
	now, pin := proto.SplitPin(mgr)
	if !strings.EqualFold(strings.TrimRight(was, "/"), strings.TrimRight(now, "/")) && (key == "" || key != pin) {
		return "", ""
	}
	return ns.ID, ns.Secret
}

func managedAgent(a *agentFlags, src *passSource) {
	if canShutNet(src) {
		netClear()
	}
	// What an agent before this one could not close (killed, or its update).
	if was, err := track.StopLeftover(track.Config{}); was && err == nil || !wintrack.Held() && wintrack.StopLeftover() {
		tl().Event(trace.Info, "track.left", "an earlier hcimig had left the kernel's record of this machine's writes running: it is stopped", nil)
	}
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
		if ok, err := serviceLock(); err != nil {
			fatal("%v", err)
		} else if !ok {
			logf("another hcimig agent already runs as this machine's service: this one ends")
			os.Exit(0)
		}
		logStateCheck()
		go agentTask.refresh()
	}
	c := newMgrClient(a.manager, enroll)
	c.startAt(os.Getenv("HCIMIG_MANAGER_AT"))
	c.besideManager(os.Getenv(manager.ManagerHereEnv))
	if ns != nil {
		c.id, c.secret, c.nodeFile = ns.ID, ns.Secret, a.nodeFile
		c.placesFrom(ns)
	}
	if a.wantService() {
		if !isAdmin() {
			logf("not run as root / Administrator: hcimig runs in this terminal only and leaves no service (run the command with sudo, or in an elevated PowerShell, to install it)")
			sayLog()
		} else {
			if l := notKept(a); len(l) > 0 {
				logf("%s: not kept by the service. Choose it for the migration in hcimig, or run this program with --foreground", strings.Join(l, ", "))
			}
			c.nodeFile = servicePaths().nodeFile
			c.id, c.secret = keptIdentity(c.nodeFile, a.manager, nodeName(a.name))
			c.afterEnrol = func() {
				// Installed only when the service reached the manager
				// (installreport.go).
				finishInstall(newInstallFlow(c, a).run(), installLog(&a.log))
			}
		}
	}
	dataDial = c.dialer().Dial
	src.report = func(r manager.Report) { c.post("/api/node/report", r, nil, false) }
	files := a.agentFiles(tl().SpoolDir())
	reg := func() *manager.RegisterReq {
		sp := tl().Step("inventory", nil)
		for attempt := 1; ; attempt++ {
			m, err := src.inventory()
			if err == nil {
				src.withSeen(m)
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
				if len(m.USBDisks) > 0 {
					sp.Set("usb_disks", transfer.DiskRefs(m.USBDisks))
				}
				sp.Set("nics", len(m.NICs))
				sp.Set("notes", m.Notes)
				sp.EndMsg(nil, fmt.Sprintf("inventory: %s, %s, %d disk(s)", m.OS, m.Firmware, len(m.Disks)))
				if c.inv != nil {
					c.inv.registered(m, time.Now())
				}
				req := &manager.RegisterReq{Kind: "agent", Name: nodeName(a.name), Version: Version, Machine: m, Via: a.via, AgentFiles: files,
					Service: a.nodeFile != "" && a.via == "" && a.vsphere == "" && a.nutanix == "" && a.scp == "" && !a.hyperv}
				if ownDisks(a) {
					req.Up = int64(source.UpFor() / time.Second)
				}
				if m.BootImage {
					req.Board = boardUUID()
				}
				if c.inv != nil {
					// It looks at its machine again when the manager asks
					// (before a job is made for it: freshinv.go).
					req.Knows = append(req.Knows, manager.KnowsInventoryNow)
				}
				// It keeps what a pass that did not end had compared, for
				// the job's next pass (unfinished.go). It goes faster or slower
				// while a copy runs (copyspeed.go).
				req.Knows = append(req.Knows, manager.KnowsGoOn, manager.KnowsEmptyDisks, manager.KnowsSpeed)
				if src.platform == "nutanix" || src.platform == "scp" {
					req.Knows = append(req.Knows, manager.KnowsEncryptedOnly)
				}
				if src.look != nil {
					// It says what the platform says of its VM now (before
					// a cutover that waited with the source off goes on).
					req.Knows = append(req.Knows, manager.KnowsSourceLook)
				} else if src.refuses != nil && runtime.GOOS == "windows" {
					// It says whether another program's shadow copy stands
					// in the way of a final copy (before the first source of
					// an application group goes off).
					req.Knows = append(req.Knows, manager.KnowsFinalLook)
				}
				if src.tidy != nil {
					// It takes away what a copy of its VM left there.
					req.Knows = append(req.Knows, manager.KnowsTidySource)
				}
				// It takes a new node secret after each copy of its
				// machine (Command rekey).
				req.Knows = append(req.Knows, manager.KnowsRekey)
				if src.pauses != nil {
					// A running Linux machine: its final copy can run ahead
					// of its tier's turn (settling.go).
					req.Knows = append(req.Knows, manager.KnowsMomentGo)
				}
				if canStopServices(src) {
					req.Knows = append(req.Knows, manager.KnowsServices, manager.KnowsServicesLook, manager.KnowsServicesStay, manager.KnowsServiceNames)
					if src.opensStop {
						// ... and it stops them at the end of its copy.
						req.Knows = append(req.Knows, manager.KnowsLateStop)
					}
				}
				if canShutNet(src) {
					req.Knows = append(req.Knows, manager.KnowsNetShut, manager.KnowsDirectoryLast)
				}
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
	c.runs = st.runs
	if ownDisks(a) {
		c.record, c.cards, c.talks = source.RecordSession, cardsNow, watchTalks()
		if runtime.GOOS == "windows" {
			c.people = watchPeople()
		}
	}
	if ownDisks(a) || platformReader(a) {
		// This machine's own disks, or a VM read through its platform: what
		// is on them can change while the agent waits (a RAID set degrades,
		// a disk is added to the VM).
		seen := func(m *inventory.Machine, err error) (*inventory.Machine, error) {
			if err == nil {
				src.withSeen(m)
				m.AgentInfo = "hcimig " + Version
			}
			return m, err
		}
		c.inv = &invWatch{
			take: func() (*inventory.Machine, error) { return seen(src.inventory()) },
			idle: func() bool {
				st.mu.Lock()
				defer st.mu.Unlock()
				return !st.running && !st.uninstalling && !st.updating && src.removing() == nil
			},
		}
		if src.lightLook != nil {
			c.inv.look = func() (*inventory.Machine, error) { return seen(src.lightLook()) }
		}
	}
	if canStopServices(src) {
		go servicesAtStart(c)
	}
	logf("waiting for instructions from the manager; leave this running")
	c.loop(reg, nil, func(cmd manager.Command) {
		switch cmd.Cmd {
		case "sync":
			st.mu.Lock()
			if why := st.notNow(src); why != "" {
				st.mu.Unlock()
				c.notTaken(cmd, why)
				return
			}
			st.running, st.since = true, time.Now()
			src.removal.Store(nil)
			if c.inv != nil {
				c.inv.copyStarts()
			}
			if cmd.NoAlloc {
				// The manager remembers, over restarts of this process, that
				// the platform's list was caught being wrong for this machine.
				atomic.StoreInt32(&allocDistrust, 1)
			}
			setReaderOwner(cmd.Owner, cmd.OwnerName, cmd.Adopt)
			ctl := newPassCtl(cmd.Job, cmd.Pass)
			ctl.holdPause = cmd.Final && cmd.HoldPause
			if cmd.Final && cmd.MomentWait {
				ctl.turn = make(chan struct{})
			}
			st.ctl = ctl
			st.mu.Unlock()
			// A pause kept for a cutover that did not go on ends before
			// anything else is read. It stays when this order repeats the
			// final copy of that very cutover (its report did not reach the
			// manager): nothing was written here since.
			kept := cmd.Final && cmd.Resume && cmd.HoldPause && pauseIsKept(cmd.Job)
			if !kept {
				releasePause(nil, "another copy was ordered", trace.Info)
			}
			if !(cmd.Final && cmd.ShutNet && netIsShut(cmd.Job)) {
				openNet(nil, "another copy was ordered", trace.Info)
			}
			go func() {
				defer close(ctl.done)
				if c.inv != nil {
					c.inv.settle()
				}
				over := func() {
					st.mu.Lock()
					if st.ctl == ctl {
						st.running, st.ctl = false, nil
					}
					st.mu.Unlock()
				}
				defer over()
				res, err := managedPass(c, a, src, cmd, ctl)
				if ctl.isDetached() {
					return // stopped, released and reported by abortPass already
				}
				if !kept && res != nil && res.AlreadyFinal {
					// The new VM holds the final copy of an earlier try, and
					// this machine wrote since: a pause made now would say
					// that it did not.
					releasePause(nil, "the new VM had finished this final copy in an earlier try, and this machine's writes had gone on after that", trace.Warn)
				}
				rep := manager.Report{Job: cmd.Job, Done: true, Result: res, Pass: cmd.Pass}
				if cmd.Final && (cmd.ShutdownFirst || cmd.DisconnectFirst) {
					// Once more, with the report that is tried until it is
					// answered; the manager takes it if it never heard it.
					rep.SourceDone = src.off.say(cmd.Job, cmd.Pass, &rep)
				}
				rep.Paused = err == nil && pauseIsKept(cmd.Job)
				rep.NetShutMS = netShutMS(cmd.Job)
				if err == nil && cmd.Final && len(cmd.StopServices) > 0 && canStopServices(src) {
					rep.Services = servicesStopped(cmd.Job) // once more, for a word that was lost
				}
				src.powerReport(&rep)
				rep.SourceWay = src.wayReport()
				later := src.removal.Load() // this copy did not wait for the end of it
				if later == nil {
					if rep.SourceLeft = src.left.Swap(nil); rep.SourceLeft == nil {
						rep.SourceLeft = leftOnSource(err) // it could not even begin because of it
					}
				}
				rep.Shadow, rep.Moment, rep.Stood = src.shadowSaid(), src.recordSaid(), src.stood.Swap(nil)
				rep.Versions = src.versions
				if err != nil {
					rep.TrackingReset = src.trackingReset // done although the copy failed: not a second time
				}
				if err != nil && ctl.stopped() {
					rep.Error, rep.Stopped = errStopped.Error(), true
					tl().With(cmd.Job, cmd.Pass).Event(trace.Info, "pass.stop", stopEndLine(ctl), trace.F{"paused": ctl.pausedStop()})
				} else if err != nil {
					rep.Error, rep.HostClock = err.Error(), src.hostClock
					if no := (*source.CannotBeEmpty)(nil); errors.As(err, &no) {
						rep.NotEmpty = &inventory.DiskNeed{Disk: no.Disk, Need: no.Need}
					}
					tl().With(cmd.Job, cmd.Pass).Errorf("pass failed: %v", err)
					if c.inv != nil && strings.Contains(rep.Error, transfer.DiskSetChanged) {
						// The manager learns the set that was refused now,
						// and every look after it: the job is told when the
						// disks fit again (invwatch.go).
						c.inv.diskSetRefused()
					}
				}
				// The copy is over before its report is answered: the manager
				// answers the report of a final copy only when the rest of
				// the cutover is through, and that includes this machine
				// removing hcimig and going off (an order that waits for a
				// running copy to end). Counted as running until the answer,
				// the order waited for the report and the report for the
				// order, until this side's 60 s limit for one request: the
				// source stayed on the network 40 s longer after every final
				// copy (seen on the lab 2026-12-10 and in the records of
				// earlier runs, Linux and Windows).
				// The manager reads the trail right after the report.
				c.flushLogs(5 * time.Second)
				if cmd.Final && err == nil && c.inv != nil {
					c.inv.finalOver()
				}
				// Only "running" ends here: a stop order still finds this
				// copy and is answered as before.
				st.mu.Lock()
				if st.ctl == ctl {
					st.running = false
				}
				st.mu.Unlock()
				if src.encNews.Swap(false) && c.inv != nil {
					// The copy found encrypted volumes the look at the VM
					// cannot see: the next poll carries the inventory with
					// them (sources.go, withSeen).
					c.inv.now()
				}
				// Keep trying for about an hour: over a WAN the manager may be
				// out of reach for a while, and the result must not be lost.
				b := &backoff{min: 2 * time.Second, max: time.Minute}
				for i := 0; i < 80; i++ {
					// As it is when the report goes out: a pause that ended
					// by itself while the manager was out of reach is not
					// reported as kept.
					rep.Paused = rep.Paused && pauseIsKept(cmd.Job)
					rep.NetShutMS = netShutMS(cmd.Job)
					rep.Services = servicesSince(rep.Services, cmd.Job)
					going := false
					if later != nil {
						rep.SourceLeft, going = later.word()
					}
					err := c.post("/api/node/report", rep, nil, false)
					if err == nil {
						if going {
							go c.tellRemoved(st, src, cmd, later)
						}
						renewIfIdle(c, st, src) // asked for while this copy ran
						return
					}
					var ua errUnauthorized
					if transfer.IsNotOrdered(rep.Error) && errors.As(err, &ua) {
						return // the copy is over, and this machine's identity has been renewed since
					}
					time.Sleep(pause(err, b))
				}
			}()
		case "update":
			// Between copies only: the manager asks when none runs, and a
			// copy that starts meanwhile wins.
			st.mu.Lock()
			if removing := src.removing() != nil; st.running || st.uninstalling || st.updating || removing {
				why, copying := manager.SourceBusy+busyWhat(st.since), st.running || removing
				st.mu.Unlock()
				logf("an update to %s was asked for while a copy runs: not now", cmd.Options["version"])
				if copying {
					// The manager takes it for busy and asks again when it is
					// free, not an hour later (manager/sourcewait.go).
					go reportUpdateFailed(c, cmd.Options["version"], errors.New(why))
				}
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
				endForUpdate(os.Exit)
			}()
		case manager.CmdHoldLooks:
			// Another reader of this connection, or the manager, was
			// refused the sign-in: none of the others tries it too.
			if c.inv != nil {
				c.inv.hold()
			}
		case manager.CmdRenewSignIn:
			// A person signed in to the connection again. This reader has
			// the sign-in it was started with; the one that started it (a
			// collector, the manager) has the new one and starts it again.
			// A copy that runs is not ended for it.
			if a.via == "" && os.Getenv(manager.ReaderEnv) == "" {
				logf("the connection of this VM was signed in to again in the console; this reader was started by hand and keeps its own sign-in: start it again if that one is no longer valid")
				return
			}
			st.mu.Lock()
			st.renew = true
			st.mu.Unlock()
			renewIfIdle(c, st, src)
		case manager.CmdInventoryNow:
			// The manager makes a job for this machine: look now, and
			// send what is seen with the next poll, changed or not.
			if c.inv != nil {
				c.inv.now()
			}
		case manager.CmdRecordOff:
			recordOff(c, st, source.EndRecord)
		case "abort":
			abortPass(c, st, cmd)
		case manager.CmdMomentGo:
			st.mu.Lock()
			ctl := st.ctl
			st.mu.Unlock()
			if ctl != nil && ctl.job == cmd.Job && ctl.pass == cmd.Pass {
				ctl.itsTurn(tl().With(cmd.Job, cmd.Pass))
			}
		case "release-source":
			// The cutover did not take this machine off the network: the
			// pause kept for that ends (hold.go), and a network that was
			// shut opens (netshut.go).
			const over = "the manager said so: the cutover did not take this machine off the network"
			if !openNet(nil, over, trace.Info) && !releasePause(nil, over, trace.Info) {
				tl().With(cmd.Job, cmd.Pass).Event(trace.Info, "source.thaw", "asked to let the writes go on: nothing is paused on this machine", nil)
			}
			go c.flushLogs(10 * time.Second)
		case "start-services":
			// The cutover did not happen: the services this program stopped
			// before its final copy are started again (services.go).
			svcStartFor.Store(cmd.Job) // the order to remove hcimig may be the next one
			go func() {
				lt := tl().With(cmd.Job, cmd.Pass)
				word := servicesBackHere(lt, cmd.Job, "the manager said that the cutover did not happen")
				if word == nil {
					lt.Event(trace.Info, "source.services", "asked to start again the services stopped for the final copy ("+strings.Join(cmd.Services, ", ")+"): this machine's record names none that hcimig stopped and has not started again, so nothing is started", nil)
					word = &manager.ServicesReport{Back: true}
				}
				tellServices(c, cmd.Job, cmd.Pass, word)
			}()
		case manager.CmdServicesLook:
			// The new VM is about to be started.
			go servicesAsked(c, cmd)
		case manager.CmdKeepServices:
			// The new VM took over. Not in a goroutine: the order to remove
			// hcimig may be the next one, and it reads this.
			svcMu.Lock()
			kept, err := keepServices(svcStoreHere(), cmd.Job)
			endServicesTimer()
			svcMu.Unlock()
			if err != nil {
				tl().With(cmd.Job, cmd.Pass).Event(trace.Warn, "source.services", "the new VM took over, and that could not be written down on this machine ("+err.Error()+")", nil)
			} else if len(kept) > 0 {
				tl().With(cmd.Job, cmd.Pass).Event(trace.Info, "source.services", "the new VM took over: the services stopped for the final copy stay stopped here ("+strings.Join(kept, ", ")+"). To start them all the same: "+startByHand(runtime.GOOS, kept), nil)
			}
		case "check-services":
			// A person chose services to stop for the final copy: said
			// now whether this machine has them. Nothing is changed.
			go func() {
				lt := tl().With(cmd.Job, cmd.Pass)
				if canStopServices(src) {
					checkServices(lt, servicesHere(lt), cmd.Services)
				} else {
					lt.Event(trace.Warn, "source.services", "services were chosen to be stopped before the final copy, and this machine is not read by an agent on its own system: nothing will be stopped", nil)
				}
				c.flushLogs(10 * time.Second)
			}()
		case "shutdown-source":
			logf("the manager asked this source to shut down (cutover complete)")
			netOrder(cmd)
			if pausedOffHere(c, st, files, src, cmd, false) {
				break
			}
			if src.shutdown == nil {
				shutdownSource(src, cmd)
				c.flushLogs(10 * time.Second)
				break
			}
			if w := src.wait.Load(); w != nil && w.cmd.Job == cmd.Job && w.cmd.Cmd == cmd.Cmd {
				break // it is at it, and answers when it is off
			}
			// Its system may take long: this program goes on hearing the manager.
			go func() {
				shutdownSource(src, cmd)
				c.flushLogs(10 * time.Second)
			}()
		case manager.CmdCutPower:
			go func() {
				cutPower(src, cmd)
				c.flushLogs(10 * time.Second)
			}()
		case manager.CmdTidySource:
			go c.tidySource(st, src, cmd)
		case manager.CmdSourceLook:
			// The manager asks what the platform says of the source now
			// (manager/srclook.go). Nothing is changed.
			go func() { c.sourceLook(src, cmd) }()
		case "start-source":
			// The cutover did not happen although the source had been shut
			// down before its final copy (manager/shutfirst.go).
			go func() {
				startSourceAgain(st, src, cmd)
				c.flushLogs(10 * time.Second)
			}()
		case "reconnect-source":
			// The cutover did not happen although the source had been taken
			// off the network before its final copy (manager/shutfirst.go).
			go func() {
				reconnectSource(st, src, cmd)
				c.flushLogs(10 * time.Second)
			}()
		case "disconnect-source":
			logf("the manager asked this source to go off the network (cutover complete)")
			netOrder(cmd)
			if pausedOffHere(c, st, files, src, cmd, false) {
				break
			}
			disconnectSource(src, cmd)
			c.flushLogs(agentOffDelay - 2*time.Second)
			// Windows: the cards are disabled here, now that the manager has
			// the word; cards that are still enabled are said while the
			// network is still there to say it.
			if do := takePendingOff(); do != nil {
				if err := do(); err != nil {
					tl().With(cmd.Job, cmd.Pass).Failed("power.source-off", "the source's network cards were not disabled", err, trace.F{"os": runtime.GOOS, "how": "disconnect"})
					c.flushLogs(10 * time.Second)
				} else {
					logf("this machine's network cards are disabled")
				}
			}
			openNet(nil, "its network cards were told to go off", trace.Info)
		case "uninstall":
			go func() {
				// A start of services that was ordered just before is let
				// finish: its record goes with hcimig's files.
				svcMu.Lock()
				svcMu.Unlock()
				if cmd.Shutdown || cmd.Disconnect {
					netOrder(cmd)
					if pausedOffHere(c, st, files, src, cmd, true) {
						logf("hcimig was removed from this machine; this program now exits")
						os.Exit(0)
					}
				} else {
					const stays = "hcimig is removed from this machine and nothing takes it off the network"
					releasePause(nil, stays, trace.Warn)
					openNet(nil, stays, trace.Warn)
				}
				then := func() (time.Duration, error) { return shutdownSource(src, cmd) }
				if cmd.Disconnect {
					then = func() (time.Duration, error) { return disconnectSource(src, cmd) }
				}
				if _, removed := agentUninstall(c, st, files, cmd, then, time.Minute); removed {
					netUntilOff()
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
	tidying                         bool      // removing what a copy left on the source (srcleft.go)
	renew                           bool      // start again with the connection's new sign-in once no copy runs
	ctl                             *passCtl  // the running pass
	since                           time.Time // when the running pass began
}

// notNow: why no copy can begin on this source ("": one can). st.mu held.
func (st *agentBusy) notNow(src *passSource) string {
	switch {
	case st.uninstalling:
		return "hcimig is being removed from this source"
	case st.running || src.removing() != nil:
		return manager.SourceBusy + busyWhat(st.since)
	case st.tidying:
		return manager.SourceBusy + ": what an earlier copy left on it is being removed"
	case st.updating:
		return manager.SourceBusy + ": hcimig on it is updating itself"
	}
	return ""
}

// runs is what each poll says of this reader: the copy it runs, until the
// manager has its report of the end.
func (st *agentBusy) runs() manager.NodeRuns {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.ctl == nil {
		return manager.NodeRuns{}
	}
	return manager.NodeRuns{Job: st.ctl.job, Pass: st.ctl.pass}
}

// recordOff ends the record of what is written on this machine, but not during a copy,
// which goes by it: the manager says it again after that one. (None can begin meanwhile:
// that is an order too.)
func recordOff(c *mgrClient, st *agentBusy, end func()) {
	if st.runs().Job != "" || c.record == nil || c.record() == "" {
		return
	}
	end()
	tl().Event(trace.Info, "track.off", "what is written on this machine is no longer recorded, as the manager says", nil)
	go c.flushLogs(10 * time.Second)
}

// renewIfIdle ends this reader so that it is started again with its
// connection's new sign-in, when that was asked for and no copy runs.
func renewIfIdle(c *mgrClient, st *agentBusy, src *passSource) {
	st.mu.Lock()
	go1 := st.renew && !st.running && !st.uninstalling && !st.updating && src.removing() == nil
	st.mu.Unlock()
	if !go1 {
		return
	}
	logf("the connection was signed in to again: starting again with the new sign-in")
	c.flushLogs(5 * time.Second)
	readerExit(0)
}

// readerExit is os.Exit (tests keep the process).
var readerExit = os.Exit

// reportUntilHeard posts r, and again until the manager answers.
func (c *mgrClient) reportUntilHeard(r manager.Report) {
	b := &backoff{min: 2 * time.Second, max: time.Minute}
	for i := 0; i < 40; i++ {
		if err := c.post("/api/node/report", r, nil, false); err == nil {
			return
		}
		time.Sleep(pause(errors.New("retry"), b))
	}
}

// notTaken answers the order of a copy that cannot begin here now. The
// answer is repeated until it is heard, or the job would count as copying:
// to a manager that marks its orders, and so knows an answer to one it has
// withdrawn already.
func (c *mgrClient) notTaken(cmd manager.Command, why string) {
	r := manager.Report{Job: cmd.Job, Done: true, Pass: cmd.Pass, Order: cmd.Order, Error: why}
	if c.post("/api/node/report", r, nil, false) != nil && cmd.Order != "" {
		go c.reportUntilHeard(r)
	}
}

// abortPass carries out the manager's "abort": the running pass of that job
// ends (connection closed, source released as at a normal end) and is
// reported as stopped. Polling goes on meanwhile: this returns at once.
func abortPass(c *mgrClient, st *agentBusy, cmd manager.Command) {
	lt := tl().With(cmd.Job, cmd.Pass)
	report := func(r manager.Report) { go c.reportUntilHeard(r) }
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
	ok, why := ctl.abortFor(cmd.Paused, cmd.PersonPause)
	if !ok {
		lt.Event(trace.Info, "pass.stop", "stop refused: "+why, nil)
		report(manager.Report{Job: cmd.Job, Pass: ctl.pass, StopRefused: why})
		return
	}
	// A person's pause is said as a pause here too (the lab, release 150:
	// these two lines still said "stop" beside "pass paused by the operator").
	verb, asked := "stop", "stop asked by the manager"
	switch {
	case cmd.PersonPause:
		verb, asked = "pause", "pause asked by the operator"
	case cmd.Paused:
		verb, asked = "pause", "pause asked by the manager"
	}
	logf("the manager asked to %s the running copy; ending it and releasing the source", verb)
	go openNet(nil, "the copy it was shut for is ended ("+asked+")", trace.Info) // not only when the copy has ended: a read may hang
	lt.Event(trace.Info, "pass.stop", asked+": closing the data connection; the source is released as at a normal end", trace.F{"pass": ctl.pass})
	go func() {
		how := stopOutcome(ctl, abortGrace, openGrace, func() {
			what := "the source is still being opened (a shadow copy, snapshot or checkpoint is being made, and that cannot be interrupted): the copy ends and releases it as soon as that returns"
			if ctl.servicesStopping() {
				what = "a service is just being stopped for the final copy, and that cannot be interrupted: as soon as it has ended the copy ends, and what was stopped is started again"
			}
			lt.Event(trace.Info, "pass.stop", what+"; nothing new starts on this source until then", trace.F{"wait_up_to_s": int(openGrace.Seconds())})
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
		c.leaving.Store(false)
		res := &manager.UninstallResult{State: "refused", Detail: errBusy.Error()}
		lt.Failed("cleanup.agent", "hcimig not removed", errBusy, nil)
		uninstallReport(c, cmd.Job, res)
		return res, false
	}
	st.mu.Unlock()
	logf("the manager asked to remove hcimig from this machine")
	u := &uninstaller{files: files, closeSpool: func() { tl().CloseSpool() }, removeProgram: removeRunningProgram, lt: lt, step: "cleanup.agent", sweep: hcimigFoldersHere(), goesOff: cmd.Shutdown || cmd.Disconnect}
	res := u.run()
	if (cmd.Shutdown || cmd.Disconnect) && res.State != "refused" && shutdown != nil {
		if cmd.Disconnect {
			res.Then = "disconnect"
		}
		if offIn, err := shutdown(); err != nil {
			res.Shutdown = "failed: " + err.Error()
		} else {
			res.Shutdown, res.ShutdownIn = "requested", int(offIn/time.Second)
			n := netNow()
			res.NetStays = n != nil && n.staysShut()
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
		c.leaving.Store(false)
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
		takePower()
		defer srcPower.Unlock()
		what, cut := "off", (*manager.PowerCut)(nil)
		w := newOffWait(src, cmd, nil)
		err = src.beside(sp, w.givesWay, func() (err error) {
			cut, err = w.shutDown(sp)
			return err
		})
		if errors.Is(err, errStopped) {
			src.off.stillAt(cmd.Job, cmd.Pass, w.since)
			sp.Skip("the source was still shutting down when another order about it came")
			return 0, err
		} else if err != nil {
			logf("shutting the source down failed: %v", err)
			what = "unsure" // its guest may be at it all the same (startSourceAgain)
			src.holdOff()
		}
		src.off.done(cmd.Job, cmd.Pass, what, nil, cut)
		if cut != nil && err == nil {
			sp.Set("cut", cut)
			return 0, sp.EndMsg(nil, "the source is off: "+cut.String())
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
			if netGoesOff() {
				sp.Set("net_stays", true)
			}
		} else {
			openNet(nil, "this machine did not take the order to shut down ("+err.Error()+")", trace.Warn)
		}
	}
	sp.EndMsg(err, "source shutdown requested")
	return offIn, err
}

// finalAskMost: the manager asks before the first source of a group goes off,
// and goes on without an answer after 20 s (manager.srcLookWait).
const finalAskMost = 10 * time.Second

// sourceLook answers the manager's CmdSourceLook: what the platform says of
// the source VM now and, where that is asked ("final"), whether a final copy
// could begin. Nothing is changed, nothing waits for the source's power lock
// (a look is not a power operation).
func (c *mgrClient) sourceLook(src *passSource, cmd manager.Command) {
	ans := &manager.SourceLook{ID: cmd.Options["id"]}
	final := cmd.Options["final"] != "" && src.refuses != nil
	if src.look == nil && final {
		ans.On, ans.State = true, "running" // this program runs in it
	} else if src.look == nil {
		ans.Err = "this reader cannot ask its platform"
	} else if l, err := src.look(); err != nil {
		ans.Err = err.Error()
	} else {
		l.ID = ans.ID
		ans = l
	}
	if final {
		// Asked for every machine of a group before the first of them goes
		// off (manager/groupready.go).
		if err := src.refuses(finalAsk{off: cmd.Options["off"] != "", need: cmd.NeedShadow, most: finalAskMost}); err != nil {
			ans.Refuses = err.Error()
		}
	}
	lt := tl().With(cmd.Job, cmd.Pass)
	f := trace.F{"on": ans.On, "state": ans.State, "cards_on": ans.CardsOn}
	if ans.Since != nil { // a source that is off has none
		f["since"] = *ans.Since
	}
	if ans.Refuses != "" {
		f["refuses"] = ans.Refuses
	}
	switch {
	case ans.Err != "":
		lt.Event(trace.Warn, "source.look", "the manager asked what the platform says of the source now; it could not be asked: "+ans.Err, f)
	case final:
		// Every minute while the group waits: the manager's own line says once
		// what for.
		said := "nothing is in its way"
		if ans.Refuses != "" {
			said = ans.Refuses
		}
		lt.Event(trace.Debug, "source.look", "the manager asked whether a final copy could begin now: "+said, f)
	default:
		lt.Event(trace.Info, "source.look", "the manager asked what the platform says of the source now: "+ans.State, f)
	}
	for i := 0; i < 3; i++ {
		if c.post("/api/node/report", manager.Report{Job: cmd.Job, Pass: cmd.Pass, SourceLook: ans}, nil, false) == nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

// goesOffFor: a source that was told to shut down, and nobody heard what became
// of that, is watched for so long before it counts as running, every goesOffLook
// (offwait.go: for longer while it works). Shorter than the manager waits before
// it gives the order to start it again.
var goesOffFor, goesOffLook = 4 * time.Minute, 5 * time.Second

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
	if why := endCopyStillRunning(st); why != "" {
		return sp.End(fmt.Errorf("the source is not started: a final copy of it is still running here and is past the point where it can be stopped (%s)", why))
	}
	// Not while a shutdown of it is still going on: started then, it would
	// be reported as running and go off after.
	takePower()
	defer srcPower.Unlock()
	// A source somebody started outside hcimig meanwhile is not started:
	// the record must not say it was (the lab, release 148: "started the
	// source VM again" of a VM that had run for 90 minutes). was_running
	// tells the manager; a reader that cannot tell starts it as before.
	if src.isOff != nil {
		off, err := src.isOff()
		if err == nil && !off && (src.off.mayGoOff(cmd.Job) || cmd.OffWait != 0) {
			sp.Infof("the source runs, and nothing said that it went off after the order to shut it down: its guest may still be at it, so the source is watched for %s, and for longer while its system works", goesOffFor)
			over := false
			if off, over = newOffWait(src, cmd, nil).goesOff(); !over {
				sp.Skip("the source runs, and another order about it came: it is not watched any more")
				return nil
			}
		}
		if err == nil && !off {
			said := "the source VM runs: there was nothing to start"
			if src.off.shutFor(cmd.Job) && !src.off.mayGoOff(cmd.Job) {
				said = "the source VM was running already (started outside hcimig): nothing was started" // it had been off
			}
			src.off.back()
			if src.worksAgain != nil {
				src.worksAgain()
			}
			sp.Set("was_running", true)
			return sp.EndMsg(nil, said)
		}
	}
	if src.start == nil {
		return sp.End(fmt.Errorf("hcimig cannot start a %s source: start the VM on its platform by hand", src.platform))
	}
	if err := src.beside(sp, never, src.start); err != nil {
		return sp.End(fmt.Errorf("%v: the source is still off, start it on its own platform", err))
	}
	src.off.back()
	return sp.EndMsg(nil, "the source is started again")
}

// cardsAlreadyOn: the reader's words for a reconnect that found every card
// hcimig had disconnected connected already (VMware, SCP: "every card hcimig
// had disconnected is connected already"; Hyper-V: "every adapter hcimig
// had disconnected is on a virtual switch already").
func cardsAlreadyOn(did string) bool {
	return strings.HasPrefix(did, "every ") && strings.Contains(did, " hcimig had disconnected is ") && strings.HasSuffix(did, " already")
}

// endCopyStillRunning ends a copy of this source that still runs here
// although the manager gave it up, before the source is put back as it
// was. why is not empty when that copy cannot be stopped any more: it is
// then the cutover happening, and the source is left as it is.
func endCopyStillRunning(st *agentBusy) (why string) {
	st.mu.Lock()
	running := st.ctl
	st.mu.Unlock()
	if running == nil {
		return ""
	}
	if ok, why := running.abort(); !ok {
		if why == "" {
			why = "it cannot be stopped"
		}
		return why
	}
	logf("a copy of this source was still running here: it is ended first, before the source is put back as it was")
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
	return ""
}

// reconnectSource carries out the manager's "reconnect-source": the source
// VM was taken off the network before a final copy and the cutover did not
// happen. Exactly the cards that were disconnected then are connected
// again. Never while a final copy that can no longer be stopped runs here:
// that is the cutover happening, and the new VM is about to take the
// source's place on the network.
func reconnectSource(st *agentBusy, src *passSource, cmd manager.Command) error {
	sp := tl().With(cmd.Job, cmd.Pass).Step("power.source-on", trace.F{"source": src.name, "how": "reconnect", "cards": len(cmd.Cards)})
	if why := endCopyStillRunning(st); why != "" {
		return sp.End(fmt.Errorf("the source's network cards are not connected again: a final copy of it is still running here and is past the point where it can be stopped (%s)", why))
	}
	takePower()
	defer srcPower.Unlock()
	if len(cmd.Cards) == 0 {
		sp.Skip("no network card was disconnected for the cutover: nothing to connect again")
		return nil
	}
	if src.reconnect == nil {
		return sp.End(fmt.Errorf("hcimig cannot connect the network cards of a %s source: connect them on its platform by hand", src.platform))
	}
	did := ""
	err := src.beside(sp, never, func() (err error) {
		did, err = src.reconnect(cmd.Cards)
		return err
	})
	if err != nil {
		if did != "" {
			sp.Infof("%s", did)
		}
		return sp.End(fmt.Errorf("%v: the source is still off the network, or partly: connect its network cards on its own platform", err))
	}
	src.off.back()
	if cardsAlreadyOn(did) {
		sp.Set("already_connected", true)
	}
	return sp.EndMsg(nil, "the source is on the network again: "+did)
}

// disconnectSourceFirst takes the source off the network before the final
// copy and tells the manager which cards it disconnected, so that exactly
// those can be connected again if the cutover does not happen. An error ends
// this copy (disconnectFirst).
func disconnectSourceFirst(c *mgrClient, lt *trace.Logger, src *passSource, cmd manager.Command) error {
	cards, ok, err := disconnectFirst(lt, src)
	if ok {
		c.tell(src, cmd, "net-off", cards, nil)
	} else if src.off.netOffFor(cmd.Job) {
		// The manager has the word of an earlier try, and would start the new
		// VM as if the source were off the network.
		err = errors.New("the final copy did not begin: an earlier try of this cutover disconnected network cards of the source, and this one could not disconnect them all")
	}
	return err
}

// disconnectFirst disconnects the source's network cards before the final
// copy and says whether this program did (ok). A failure is not the end of
// the cutover: the copy reads the source as it is, and the manager has it
// disconnected after the cutover, as before.
//
// An error: the platform did not say which of the cards are off. The manager
// hears of them all, to have them connected again, and this copy does not
// begin: the new VM could be started beside a source that is on the network.
// The next try finds out.
func disconnectFirst(lt *trace.Logger, src *passSource) (cards []manager.NetCard, ok bool, err error) {
	sp := lt.Step("power.source-off", trace.F{"before_final": true, "how": "disconnect"})
	sp.Infof("the source is taken off the network before the final copy, as chosen: nothing can then reach it that the copy would miss")
	takePower()
	did, cards, err := src.disconnect()
	srcPower.Unlock()
	if err != nil && len(cards) > 0 {
		var names []string
		for _, k := range cards {
			names = append(names, k.Name)
		}
		return cards, true, sp.End(fmt.Errorf("the final copy did not begin: not known whether the source is off the network (%w). Its cards %s are off, or may be; they are connected again if this cutover does not happen", err, strings.Join(names, ", ")))
	}
	if err != nil {
		sp.Warnf("the source could not be taken off the network before the final copy (%v): the copy reads it as it is, and it is disconnected after the cutover", err)
		sp.Skip("not disconnected before the final copy")
		return nil, false, nil
	}
	sp.Set("cards", did)
	sp.EndMsg(nil, "the source is off the network ("+did+"); the final copy reads it now. If this cutover does not happen, these cards are connected again")
	return cards, true, nil
}

// srcPower: one power operation on the source VM at a time.
var srcPower sync.Mutex

// shutSourceFirst shuts the source VM down through its platform before the
// final copy reads it (manager/shutfirst.go), and tells the manager that it
// is off. A source that cannot be shut down is read running, as before; the
// manager then has it shut down after the cutover. An error ends this copy
// (shutFirst).
func shutSourceFirst(c *mgrClient, lt *trace.Logger, src *passSource, cmd manager.Command, ctl *passCtl) error {
	w := newOffWait(src, cmd, ctl.stopped)
	did, wasOff, cut, err := shutFirst(lt, w)
	switch {
	case did:
		c.tell(src, cmd, "off", nil, cut)
	case wasOff:
		// A source that was off already is said too, as such: the final copy
		// is taken with it off, so the manager looks at it while the cutover
		// waits and before the new VM starts, and still never starts it (the
		// lab, release 144: started by hand during a held cutover, no word, and
		// the new VM was started beside it).
		c.tell(src, cmd, "was-off", nil, nil)
	case err != nil:
		// Said with this copy's end: the manager's order stands then, and it
		// has the source started again if it is off (manager.SrcOffOrder).
		src.off.stillAt(cmd.Job, cmd.Pass, w.since)
	default:
		// It runs, and may go off all the same: the answer was lost, or its
		// guest takes longer than its platform waits (updates). The manager
		// keeps its order then, and has it started again if the cutover does
		// not happen.
		src.off.done(cmd.Job, cmd.Pass, "unsure", nil, nil)
	}
	return err
}

// shutFirst shuts the source down before the final copy and says whether
// this program did it, or found it off already (wasOff). A source that was off already is left as it is and
// is NOT counted as shut down by this program: the manager then does not
// start it again when the cutover does not happen (the lab, 2026-12-05: a
// cutover of a VM that somebody had powered off before was stopped, and
// the VM was started).
//
// An error: the platform did not say whether the source went off. It may be in
// the middle of its shutdown, and a copy that reads it then lacks its last
// writes, so none begins. The next try finds out.
func shutFirst(lt *trace.Logger, w *offWait) (did, wasOff bool, cut *manager.PowerCut, err error) {
	src, job := w.src, w.cmd.Job
	sp := lt.Step("power.source-off", trace.F{"before_final": true})
	// Not while the source is just being started again for a cutover before
	// this one: "off already" would be read while it runs.
	takePower()
	defer srcPower.Unlock()
	if src.isOff != nil {
		if off, err := src.isOff(); err == nil && off {
			if src.off.shutFor(job) {
				src.holdOff()
				sp.EndMsg(nil, "the source is off already, by an earlier try of this cutover: the final copy reads its disks as they are")
				return true, false, nil, nil
			}
			sp.Set("was_off", true)
			sp.EndMsg(nil, "the source was off already: nothing is shut down, the final copy reads its disks as they are. If this cutover does not happen it stays off: it is started again only when it was shut down for the cutover")
			return false, true, nil, nil
		}
	}
	sp.Infof("the source is shut down before the final copy, as chosen: nothing it writes can then be missed")
	cut, err = w.shutDown(sp)
	switch {
	case errors.Is(err, errStopped):
		sp.Skip("the cutover was stopped while the source was shutting down: its power is not cut")
		return false, false, nil, err
	case errors.Is(err, errOffOver):
		return false, false, nil, sp.End(fmt.Errorf("the source was still shutting down %s after it was told to, when the time of this cutover was over: the final copy did not begin", minutes(time.Since(w.since))))
	case errors.Is(err, errOffSilent):
		return false, false, nil, sp.End(fmt.Errorf("the final copy did not begin: the source was told to shut down; %w", err))
	case err != nil:
		off := false
		if src.isOff != nil {
			// What the VM does counts: an order whose answer was lost may
			// have been carried out.
			var e error
			if off, e = src.isOff(); e != nil {
				return false, false, nil, sp.End(fmt.Errorf("the final copy did not begin: not known whether the source went off when it was told to shut down (%w), and its platform does not say (%v)", err, e))
			}
		}
		if !off {
			if src.off.shutFor(job) {
				src.off.back() // it runs: what an earlier try did is over
			}
			sp.Warnf("the source could not be shut down before the final copy (%v): the copy reads it while it runs, and it is shut down after the cutover", err)
			sp.Skip("not shut down before the final copy")
			return false, false, nil, nil
		}
		sp.Infof("the order to shut the source down ended with an error (%v), and the source is off", err)
		src.holdOff()
	}
	how := ""
	if cut != nil {
		sp.Set("cut", cut)
		how = ": " + cut.String()
	}
	sp.EndMsg(nil, "the source is off"+how+"; the final copy reads its disks as they are")
	return true, false, cut, nil
}

// tellProgress reports how far a copy is. The manager's answer says how many disks it may
// read at once from now on, as other copies use the same host and link: disks (atomic).
// And how fast it goes: speed.
func tellProgress(c *mgrClient, rep manager.Report, disks *int32, speed *copySpeed) {
	var a manager.ReportAnswer
	n := speed.says(&rep)
	if c.post("/api/node/report", rep, &a, false) != nil {
		return
	}
	if a.DisksAtOnce > 0 {
		atomic.StoreInt32(disks, int32(a.DisksAtOnce))
	}
	speed.hears(n, a.Speed)
}

func managedPass(c *mgrClient, a *agentFlags, src *passSource, cmd manager.Command, ctl *passCtl) (*transfer.SendResult, error) {
	trace.Secret(cmd.Token)
	var speed *copySpeed
	switch {
	case cmd.Final:
		// The applications wait for this pass: normal priority (prio.go).
		defer prioNormal("the final pass")()
	case cmd.Speed != nil:
		speed = newCopySpeed(cmd.Speed, a.onProduction())
		defer speed.end()
	case cmd.NormalPriority:
		// A manager from before Speed: chosen for this machine (its setting
		// copy_priority).
		defer prioNormal("this copy, as chosen for this machine")()
	}
	lt := tl().With(cmd.Job, cmd.Pass)
	var warm *netWarm
	if cmd.Final && cmd.ShutNet && canShutNet(src) {
		warm = warmNet(lt, ctl, cmd.Job)
		defer warm.drop()
	}
	cs := lt.Step("connect", trace.F{"targets": cmd.Targets, "relay": cmd.Relay})
	if ctl != nil {
		if ctl.ways, ctl.relay = append([]string(nil), cmd.Targets...), cmd.Relay; cmd.Relay != "" {
			ctl.ways = append(ctl.ways, cmd.Relay)
		}
	}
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
			return nil, cs.End(fmt.Errorf("cannot reach the destination VM at %s and no relay is allowed for this job: open that port from the source to the new VM, or set its data path to auto (then the copy may go through the manager)", strings.Join(cmd.Targets, ", ")))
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
	fl.normalPrio = cmd.NormalPriority
	last := time.Time{}
	var encSaid map[string]string
	disks := int32(1) // to be read at once, until the manager says more (an older one never does)
	o := fl.sendOptions(func(p transfer.Progress) {
		if p.Phase == "finalizing" {
			ctl.markFinalizing() // from here on the pass is not stopped
		}
		if time.Since(last) > 3*time.Second || p.Phase != "syncing" {
			last = time.Now()
			pp := p
			rep := manager.Report{Job: cmd.Job, Progress: &pp, Pass: cmd.Pass}
			// What the copy found encrypted goes with its progress, at the first
			// and when a disk that was opened later has something too: the
			// look at the VM that carries it is taken only between copies.
			if e := src.encFound(); !reflect.DeepEqual(e, encSaid) {
				rep.SourceEncrypted, encSaid = e, e
			}
			go tellProgress(c, rep, &disks, speed)
		}
	})
	o.DisksAtOnce = func() int { return int(atomic.LoadInt32(&disks)) }
	for k, v := range cmd.Options {
		o.FinalizeOptions[k] = v
	}
	o.Pass = cmd.Pass
	o.ResumeFinal = cmd.Final && cmd.Resume && cmd.FinalID != ""
	quiesce := cmd.Freeze
	if cmd.Final && cmd.HoldPause {
		var note string
		quiesce, o.ResumeFinal, note = heldFinalPlan(cmd.Freeze, o.ResumeFinal, pauseIsKept(cmd.Job))
		if note != "" {
			lvl := trace.Info
			if !o.ResumeFinal && cmd.Resume {
				lvl = trace.Warn
			}
			lt.Event(lvl, "source.freeze", note, trace.F{"resume_asked": cmd.Resume, "pause_kept": pauseIsKept(cmd.Job)})
		}
	}
	o.FinalID = cmd.FinalID
	o.AcceptUnreadable = cmd.Final && cmd.AcceptUnreadable
	o.Sample, o.Audit, o.NoRecord = cmd.Sample, cmd.Audit, cmd.NoRecord
	o.Last = cmd.Last // what the manager kept of the last good pass; this process's own memory of it wins
	o.Records = cmd.Records
	o.Earlier = cmd.Earlier
	o.Expect, o.ExpectNames = cmd.Expect, cmd.ExpectNames
	src.plain, src.plainIDs, src.places, src.leftPlaces = cmd.PlainDisks, cmd.PlainIDs, cmd.DiskPlaces, cmd.LeftPlaces
	src.empty = cmd.EmptyDisks
	src.readBefore = nil
	for _, d := range cmd.Expect {
		src.readBefore = append(src.readBefore, d.Name)
	}
	src.pd, src.encryptedOnly, src.way = cmd.ProtectionDomain, cmd.EncryptedOnly, nil
	if cmd.Space != nil {
		src.spaceCfg = *cmd.Space // the manager's floor, and what this VM is expected to write
	} else {
		src.spaceCfg = a.spaceDefault()
	}
	// "": a manager that takes the opening of the source for the moment of a
	// final copy, and knows no answer to one that did not come to a moment.
	// Nor does the pause wait for the end once the record it needs has failed
	// in this machine's last final copy: that one is paused as a whole.
	src.lateMoment = cmd.Moment != "" && !(quiesce && src.lostRecord == cmd.Job)
	src.liveRounds, src.needMoment = cmd.LiveRounds, cmd.NeedMoment
	o.RefuseMixed = cmd.Final && cmd.Moment == manager.MomentOne
	src.turn = ctl.turnFirst(lt)
	src.noShadowSet, src.readOnlySet, src.needShadow, src.perfEvents = cmd.NoShadowSet, cmd.ReadOnlySet, cmd.NeedShadow, cmd.PerfEvents
	src.readLive = cmd.ReadLive && !cmd.Final
	src.hostCopies, src.full = cmd.HostCopies, nil
	if speed != nil {
		src.full = speed.full
	}
	src.resetTracking, src.trackingReset = cmd.ResetTracking, ""
	src.askClock, src.hostClock = cmd.AskClock, nil
	if ctl.stopped() {
		cs.Skip("the pass was stopped by the operator before it connected")
		return nil, errStopped
	}
	if !cmd.Final {
		// An ordinary copy: a cutover whose final copy had services stopped
		// here is over without having happened (services.go). The manager
		// says so too ("start-services"); this is for an order that was lost.
		servicesBack(c, lt, cmd.Job, cmd.Pass, "another copy was ordered, so the cutover they were stopped for did not happen")
	}
	stops := cmd.Final && len(cmd.StopServices) > 0
	src.stopServices, src.stopLate, src.apart, src.stored = nil, false, nil, nil
	first, directory := cmd, (*runningDirectory)(nil) // first: what is stopped before the copy
	if stops && canStopServices(src) {
		first.StopServices = servicesNamed(servicesHere(lt), cmd.StopServices)
	}
	names := first.StopServices
	if stops {
		// Those of an earlier try may be being started again right now. Whether
		// they ran in between is known only after that.
		svcMu.Lock()
		servicesLook(lt, false)
		still, why := servicesStillStopped(cmd.Job), "the chosen services ran in between"
		if still && directoryInDoubt(names) {
			still, why = false, "it is not known that this domain controller's directory service has been stopped since that one ended well"
		}
		svcMu.Unlock()
		if warm != nil {
			if directory = takeDirectory(c, lt, src, ctl, &first, o.FinalizeOptions); directory != nil {
				src.apart, src.stored = directory.apart, directory.ahead
				still = false // it runs: no earlier copy has what it wrote since
			}
		}
		src.stopServices = func() error {
			if turn := ctl.turnFirst(lt); turn != nil {
				if err := turn(); err != nil {
					return err
				}
			}
			if len(first.StopServices) == 0 {
				return nil // the directory service alone (directory.go)
			}
			ctl.servicesStop(true)
			defer ctl.servicesStop(false)
			return stopForFinal(c, lt, src, first, o.FinalizeOptions, ctl.stopped, true)
		}
		// They run on until little is left to read (settling.go), unless the
		// record that needs has failed in this machine's last final copy, or
		// they are stopped already. A manager that knows no Moment does not
		// know this either.
		src.stopLate = src.opensStop && cmd.Moment != "" && src.lostRecord != cmd.Job && !still
		if src.opensStop && src.lostRecord == cmd.Job {
			lt.Event(trace.Info, "source.services", "the chosen services are stopped before this final copy reads: the record of this machine's writes failed in the one before it, and without it that cannot wait until little is left to read", nil)
		}
		if src.stopLate && canStopServices(src) {
			// Their stop comes when the copy has all but ended. What would
			// refuse it then for a reason that is there now ends it now.
			for _, n := range cmd.StopServices {
				if _, err := lookService(servicesHere(lt), n); err != nil {
					cs.Skip("the final copy did not start: a service chosen to be stopped for it cannot be")
					return nil, lt.Step("source.services", trace.F{"looked_at": cmd.StopServices}).End(fmt.Errorf("%v. The final copy is not made, and nothing was stopped or switched", err))
				}
			}
		}
		if o.ResumeFinal && !still {
			o.ResumeFinal = false
			lt.Event(trace.Warn, "source.services", "the final copy is made again from the start, although an earlier try of this cutover may have finished one: "+why+". What was written since is copied now, and the new VM is adapted again", nil)
		}
	}
	if cmd.Final && cmd.OwnServices != "" && canStopServices(src) {
		ranBefore(lt, cmd, o.FinalizeOptions)
	}
	src.netReady, src.shutNet = nil, nil
	if warm != nil {
		warm.tell = o.Progress
		src.netReady = warm.wait
		src.shutNet = func() error {
			shutNetwork(c, lt, cmd, target, warm)
			if directory == nil || ctl.stopped() {
				return nil
			}
			return directory.begin()
		}
		if o.ResumeFinal && !netSameSince(cmd.Job) {
			o.ResumeFinal = false
			lt.Event(trace.Warn, "source.net-shut", "the final copy is made again from the start, although an earlier try of this cutover may have finished one: this machine was on its network in between. What reached it is copied now, with its network shut, and the new VM is adapted again", nil)
		}
	}
	if cmd.Final && src.refuses != nil && (cmd.ShutdownFirst || cmd.DisconnectFirst || len(cmd.StopServices) > 0 || src.shutNet != nil) {
		// The source goes off, its services are stopped or its network is
		// shut, for a final copy that can begin, not for one that a backup's
		// snapshot, for one, refuses right after.
		if err := src.refuses(finalAsk{off: cmd.ShutdownFirst, need: cmd.NeedShadow}); err != nil {
			cs.Skip("the final copy did not start: the source cannot be read as it is now, so nothing was done to it")
			return nil, lt.Step("source.open", trace.F{"before_final": true}).End(err)
		}
	}
	src.disksSeen = false
	if cmd.Final && (cmd.ShutdownFirst || cmd.DisconnectFirst) {
		// Nor for one that is refused because a disk was added to the VM. And
		// the platform's answer is waited for while the source still serves.
		if err := diskSetFirst(lt, src, cmd.Disks, o); err != nil {
			cs.Skip("the final copy did not start: the source's disks are not the ones the earlier copies read, so nothing was done to it")
			return nil, err
		}
		src.disksSeen = true
	}
	if cmd.Final && cmd.ShutdownFirst && src.shutdown != nil {
		err := shutSourceFirst(c, lt, src, cmd, ctl)
		if ctl.stopped() {
			// Stopped while the guest shut down: the manager has the word
			// that the source is off and has it started again.
			cs.Skip("the pass was stopped by the operator while the source shut down")
			return nil, errStopped
		}
		if err != nil {
			cs.Skip("the final copy did not start: the source is not known to be off")
			return nil, err
		}
	}
	if cmd.Final && cmd.DisconnectFirst && src.disconnect != nil && src.spaceCheck != nil {
		// The final copy of a source that stays running takes a snapshot:
		// when its datastore has no room for one, the source is not taken
		// off the network for a cutover that cannot happen (space.go).
		if err := src.spaceCheck(); err != nil {
			if low := asSpaceLow(err); low != nil {
				cs.Skip("the final copy did not start: a datastore of the source is short of free space, so the source was not taken off the network")
				return nil, lt.Step("source.space", spaceFields(low)).End(err)
			}
		}
	}
	if cmd.Final && cmd.DisconnectFirst && src.disconnect != nil {
		err := disconnectSourceFirst(c, lt, src, cmd)
		if ctl.stopped() {
			// The manager has the word that the cards are disconnected and
			// has them connected again.
			cs.Skip("the pass was stopped by the operator while the source was taken off the network")
			return nil, errStopped
		}
		if err != nil {
			cs.Skip("the final copy did not start: not known whether the source is off the network")
			return nil, err
		}
	}
	src.freeLater = cmd.FreeLater && src.off.didFirst(cmd)
	o.Yield, o.Line = o.Yield && !quiesce, fl.shares(quiesce)
	if speed != nil {
		o.Speed = speed.now
	}
	if stops && !src.stopLate && canStopServices(src) {
		o.Watch = (&directoryWatch{lt: lt, d: directory, names: names, job: cmd.Job}).look
	}
	res, err := runPassCtl(lt, src, target, cmd.Job, cmd.Token, quiesce, cmd.Disks, o, a.retries, cs, ctl)
	good := err == nil
	switch {
	case directory != nil && directory.net != nil:
		err = directory.end(err)
	case stops && good:
		if err = directoryRanAgain(servicesHere(lt), append(names[:len(names):len(names)], servicesStopped(cmd.Job).Stopped...)); err != nil {
			err = lt.Step("source.services", nil).End(err)
		}
	}
	if good && err != nil {
		res = nil // nothing may be cut over from it
	}
	if src.shutNet != nil {
		netAfterFinal(err) // before the services: some need the network to start
	}
	if stops {
		servicesAfterFinal(c, lt, cmd, err)
	}
	if res != nil {
		res.TrackingReset = src.trackingReset
	}
	if cmd.Final {
		if src.lostRecord = ""; transfer.IsRecordLost(err) {
			src.lostRecord = cmd.Job
		}
	}
	return res, err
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

// localNets: the network that each network card of this machine is on.
func localNets() []manager.CardNet {
	var out []manager.CardNet
	routers := source.DefaultRouters()
	cards, _ := net.Interfaces()
	for _, i := range cards {
		if len(i.HardwareAddr) != 6 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
				out = append(out, manager.CardNet{MAC: i.HardwareAddr.String(), Addr: n.String(), GW: routers[i.Name]})
				break
			}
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
	tools := newToolsCourier(c)
	go tools.run(nil)
	reg := func() *manager.RegisterReq {
		// Wait for an address: the manager tells sources where to connect.
		for i := 0; i < 20 && len(localIPs()) == 0; i++ {
			time.Sleep(3 * time.Second)
		}
		_, macs, _ := receiver.LocalInfo()
		req := &manager.RegisterReq{Kind: "receiver", Name: nodeName(r.name), Version: Version, MACs: macs, IPs: localIPs(), Nets: localNets(), Knows: []string{manager.KnowsNewAddress, manager.KnowsOwnServices}}
		if len(receiver.NewDiskTools(exec.LookPath)) == 0 {
			req.Knows = append(req.Knows, manager.KnowsEmptyDisks)
		}
		if runtime.GOOS == "linux" {
			req.Hardware = inventory.ReadHardware("")
			req.Board = boardUUID()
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
		req.USBDisks = rc.OnUSB
		return req
	}
	c.over = func(o manager.CopiesOver) { rc.SetOver(o.Job, o.Pass) }
	c.loop(reg, func() interface{} { return rc.Status() }, func(cmd manager.Command) {
		switch cmd.Cmd {
		case "serve":
			trace.Secret(cmd.Token)
			rc.ForJob(cmd.Job)
			if j, _, _ := currentJob(srv); j != cmd.Job {
				tl().With(cmd.Job, cmd.Pass).Event(trace.Info, "bind", "assigned to job "+cmd.Job+" by the manager", trace.F{"relay": cmd.Relay})
			}
			if cmd.NewDisks {
				rc.NewDisks()
			}
			srv.SetPass(cmd.Pass)
			srv.SetJob(cmd.Job, cmd.Token, cmd.Relay)
			tools.ordered(cmd.Job, cmd.Tools)
		case "drop":
			// The operator stopped the copy, or the manager paused it (to go
			// on later): end its session (never while the guest is being
			// adapted). Blocks already written stay.
			n, err := srv.DropFor(cmd.Job, cmd.Paused, cmd.PersonPause)
			lt := tl().With(cmd.Job, cmd.Pass)
			who := "the operator stopped the copy"
			switch {
			case cmd.Paused:
				who = "the manager paused the copy (it goes on later)"
			case cmd.PersonPause:
				who = "the operator paused the copy (it goes on when it is resumed)"
			}
			if err != nil {
				lt.Event(trace.Info, "pass.stop", "the manager asked to drop the session; not done: "+err.Error(), nil)
			} else {
				lt.Event(trace.Info, "pass.stop", fmt.Sprintf("%s: %d connection(s) of this job closed; blocks already written are kept", who, n), trace.F{"closed": n, "paused": cmd.Paused, "person_pause": cmd.PersonPause})
			}
		case "adapt":
			// Adapt the copied system on this machine's disks, without a copy;
			// the manager reads the result from the status and then starts the
			// machine from them. A test start: it is a clone of a migration's
			// new VM. Final: it is the new VM itself, whose source is gone.
			lt, what, order := tl().With(cmd.Job, cmd.Pass), "the copied system", cmd.Pass
			if cmd.Final {
				lt.Event(trace.Info, "bind", "the manager starts this new VM from its last copy, because its source is gone: adapting the copied system, no copy is made", nil)
			} else {
				what, order = "the test copy", 0
				lt.Event(trace.Info, "bind", "this machine is a test copy of the new VM of job "+cmd.Job+": adapting the copied system, no copy is made", nil)
			}
			go func(cmd manager.Command) {
				tools.need(cmd.Job, cmd.Tools, 5*time.Minute)
				if _, _, err := rc.Adapt(lt, cmd.Machine, cmd.Options, order); err != nil {
					lt.Event(trace.Error, "finalize", what+" could not be adapted: "+err.Error(), nil)
				}
			}(cmd)
		case "addr-probe":
			// A cutover waits because an address of the source answered
			// on this machine's network: look again (only asking; nothing
			// is changed). Or the manager wants to know which network this
			// is ("for"). It reads the answer from the status.
			lt := tl().With(cmd.Job, cmd.Pass)
			go func(cmd manager.Command) {
				res := receiver.LookAgain(lt, addrlook.System(), cmd.Options, receiver.OwnIPs)
				rc.SetAddrLook(cmd.Options["id"], res)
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
