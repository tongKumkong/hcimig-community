package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/compat"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// hcimig collector: runs at a VMware site (the boot image in COLLECTOR
// mode). It reads none of its own disks and writes nothing; the manager
// tells it which VMs to read, and it runs one agentless VMware source per VM
// next to vSphere so only the changed blocks cross to the HCI site.
func collectorMain(args []string) {
	fs := newFlags("collector")
	mgr := fs.String("manager", envOr("HCIMIG_MANAGER", ""), "manager URL with its fingerprint (https://host:8443#sha256=...)")
	enroll := fs.String("enroll", "", "enrollment secret of the manager (better: env HCIMIG_ENROLL)")
	name := fs.String("name", "", "name shown in the manager (default: from --config, else the host name)")
	cfgFile := fs.String("config", "", "JSON file with manager/enroll/name (the boot image passes /run/hcimig/config.json)")
	nodeFile := fs.String("node-file", "", "file that keeps this collector's id and secret while its machine runs (the boot image passes one in memory)")
	proxy := proxyFlag(fs)
	var lo logOptions
	lo.flags(fs, false)
	fs.Parse(args)
	if *enroll == "" {
		*enroll = os.Getenv("HCIMIG_ENROLL")
	}
	if *cfgFile != "" {
		if b, err := os.ReadFile(*cfgFile); err == nil {
			var c bootConfig
			if json.Unmarshal(b, &c) == nil {
				if *mgr == "" {
					*mgr = c.Manager
				}
				if *enroll == "" {
					*enroll = c.Enroll
				}
				if *name == "" {
					*name = c.Name
				}
			}
		}
	}
	if *mgr == "" {
		fatal("collector needs --manager (or the manager address in --config)")
	}
	trace.Secret(*enroll, proto.NormJoinCode(*enroll))
	setProxy(*proxy)
	startTrace("collector", nodeName(*name), &lo, "")
	self, err := os.Executable()
	if err != nil {
		fatal("%v", err)
	}
	c := newMgrClient(*mgr, *enroll)
	if *nodeFile != "" {
		// The program started again on the same machine (it ended, or was
		// restarted) proves itself with the secret it was given: once
		// enrolled, the manager takes the collector back by its join code
		// alone only when it was silent (its VM restarted from its image,
		// which also empties this file).
		if ns, err := readNodeState(*nodeFile); err == nil && ns.Name == nodeName(*name) {
			c.id, c.secret = ns.ID, ns.Secret
			c.placesFrom(ns)
			trace.Secret(ns.Secret)
		}
		c.nodeFile = *nodeFile
	}
	sup := &collector.Supervisor{Exe: self, Manager: *mgr, Enroll: *enroll, Self: nodeName(*name), Trace: tl()}
	readerCodes(c, sup, *enroll)
	c.moved = sup.ManagerAt
	if at := c.pinnedAt(); at != *mgr {
		sup.ManagerAt(at) // the node file knew of another one
	}
	// Stopping the collector stops its readers first: each removes its
	// snapshot before it ends.
	onSignal(func() {
		sup.Detach("", "")
		waitReaders(sup, signalStopWait)
	})
	runCollector(c, sup, nodeName(*name))
}

// signalStopWait: how long a collector or host agent that was interrupted
// (Ctrl-C, a service stop) waits for its readers to end. Each gives back
// its snapshot or checkpoint first; whoever stops the program may end it
// sooner, and the readers then go on by themselves where the system lets
// them.
var signalStopWait = 2 * time.Minute

// waitReaders waits until every reader process has ended, at most max. It
// was a fixed pause of a few seconds, however long a reader needed.
func waitReaders(sup *collector.Supervisor, max time.Duration) {
	n := sup.Running()
	if n == 0 {
		return
	}
	logf("waiting for %d reader(s) to give back what they hold on the source and end (at most %s)", n, max)
	deadline := time.Now().Add(max)
	for sup.Running() > 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
}

// readerCodes: a collector or Hyper-V host that enrolled with a join code
// (another site, and every Hyper-V host) gets a one-time code from the
// manager for each reader. So does the Hyper-V host agent's service
// (hosttask.go): it proves itself with its node file and keeps no
// credential a reader could enrol with. The manager gives a code to any
// collector or Hyper-V host that proves its own id and secret, however it
// enrolled (hChildCode, internal/manager/wan.go).
func readerCodes(c *mgrClient, sup *collector.Supervisor, enroll string) {
	if proto.IsJoinCode(enroll) || enroll == nodeFileEnroll {
		sup.Enroll = ""
		sup.EnrollFor = func(a collector.Attach) (string, error) { return c.childCode(a.VM) }
	}
}

func runCollector(c *mgrClient, sup *collector.Supervisor, name string) {
	reg := func() *manager.RegisterReq {
		for i := 0; i < 20 && len(localIPs()) == 0; i++ {
			time.Sleep(3 * time.Second)
		}
		return &manager.RegisterReq{Kind: "collector", Name: name, Version: Version, IPs: localIPs(), ConsoleNet: consoleNet(), Board: boardUUID()}
	}
	logf("collector %s: waiting for the manager to assign VMs", name)
	reach := &reachSet{}
	c.loop(reg, func() interface{} {
		st := sup.Status()
		st.Reach = reach.list()
		return st
	}, func(cmd manager.Command) {
		switch cmd.Cmd {
		case "check":
			if cmd.CheckURL != "" {
				go reach.try(cmd.CheckURL, cmd.CheckThumbprint)
			}
			if len(cmd.CheckHosts) > 0 {
				go reach.hosts(cmd.CheckURL, cmd.CheckHosts)
			}
		case "attach":
			if cmd.Attach == nil {
				return
			}
			if err := sup.Attach(*cmd.Attach); err != nil {
				tl().Failed("collector.attach", fmt.Sprintf("cannot read VM %s", cmd.Attach.VM), err, trace.F{"vm": cmd.Attach.VM})
			}
		case "detach":
			sup.Detach(cmd.Connection, cmd.VM)
		}
	})
}

// reachSet keeps the collector's answers to "can you reach this vSphere
// server" (the connection check of the manager asks it).
type reachSet struct {
	mu  sync.Mutex
	got map[string]collector.Reach
}

// try asks the server what it is, without signing in (RetrieveServiceContent
// only), from this collector.
func (rs *reachSet) try(u, thumb string) {
	start := time.Now()
	ck := compat.Check{ID: "collector-reach", Title: "The collector reaches the vSphere server", Status: compat.OK,
		Needs: []string{compat.NeedCollector}}
	a, err := vmware.RetrieveAbout(vmware.Config{URL: u, Thumbprint: thumb})
	if err != nil {
		ck.Status, ck.Detail = compat.Fail, trace.Redact(err.Error())
		ck.Blocks = "VMs read through this collector cannot be copied"
		ck.Fix = "the collector VM must reach the server's port 443: check its address, gateway and DNS in its console, and the firewall between them"
	} else {
		ck.Detail = "from the collector: " + a.FullName
	}
	ck.DurMS = time.Since(start).Milliseconds()
	tl().Event(trace.Info, "check.collector-reach", "reach "+u+": "+ck.Status+" "+ck.Detail, trace.F{"url": u, "status": ck.Status})
	rs.keep(u, ck)
}

// hosts looks whether the ESXi hosts of that server answer on their NFC
// port: this machine reads their VMs, so its answer replaces the manager's.
func (rs *reachSet) hosts(u string, l []vmware.NFCHost) {
	ck := vmware.CheckNFCHosts(l, "the collector")
	tl().Event(trace.Info, "check.nfc-port", "the hosts of "+u+": "+ck.Status+" "+ck.Detail, trace.F{"url": u, "status": ck.Status})
	rs.keep(u, ck)
}

func (rs *reachSet) keep(u string, ck compat.Check) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.got == nil {
		rs.got = map[string]collector.Reach{}
	}
	rs.got[u+" "+ck.ID] = collector.Reach{URL: u, At: time.Now().UTC(), Check: ck}
}

func (rs *reachSet) list() []collector.Reach {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	var out []collector.Reach
	for _, r := range rs.got {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URL+out[i].Check.ID < out[j].URL+out[j].Check.ID })
	return out
}

// consoleNetFile is written by the boot image's console menu when somebody
// types a fixed address there.
var consoleNetFile = "/run/hcimig/console-net.json"

// consoleNet reports an address typed on this machine's console (nil: none).
func consoleNet() *manager.ConsoleNet {
	b, err := os.ReadFile(consoleNetFile)
	if err != nil {
		return nil
	}
	var cn manager.ConsoleNet
	if json.Unmarshal(b, &cn) != nil || cn.IP == "" {
		return nil
	}
	return &cn
}
