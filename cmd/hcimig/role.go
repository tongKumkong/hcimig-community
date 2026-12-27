package main

// hcimig role: the boot image's first question, asked before anything
// touches a disk. The same image starts new VMs (DESTINATION: every disk is
// overwritten) and the VMs of an HCI that the manager starts from it to read
// them (SOURCE: the disks are only read). The image cannot tell the two
// apart; the manager can, by the MAC addresses it read from HCI. So the
// image asks, and only "receiver" lets the receiving program open the disks.
// While the manager cannot be reached, or answers "hold", nothing happens
// and the screen says why.
//
// A third answer is "look": a new VM that was cut over already and does not
// start. Its disks are only read, to say why (whylook.go).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/receiver"
	"hcimig/internal/trace"
)

// roleWait is the pause between two questions (tests shorten it).
var roleWait = []time.Duration{5 * time.Second, 15 * time.Second}

// errRoleStatus is an answer other than 200.
type errRoleStatus struct {
	status int
	msg    string
}

func (e errRoleStatus) Error() string {
	return fmt.Sprintf("the manager answered %d: %s", e.status, e.msg)
}

func roleMain(args []string) {
	fs := newFlags("role")
	cfgFile := fs.String("config", "", "the boot image's configuration (manager, enroll)")
	out := fs.String("out", "/run/hcimig/role", "file that receives the answer: receiver, source or look (then look.json beside it says what to look for)")
	reach := fs.Bool("reach", false, "only find which of the manager's addresses answers from here (a source started from the image)")
	proxy := proxyFlag(fs)
	fs.Parse(args)
	setProxy(*proxy)
	var c bootConfig
	if b, err := os.ReadFile(*cfgFile); err == nil {
		json.Unmarshal(b, &c)
	}
	// An image of a manager with a public address names both, and one of a
	// manager with a name its IP too. This machine may sit where only one of
	// them leads (a tenant's network at a provider, another site, a network
	// without DNS): the first to answer is used from here on.
	urls, say := managerURLs(c), func(s string) { fmt.Println(s) }
	w := newWay(c, urls, say)
	wait := func(d time.Duration, answered bool) {
		if answered || !w.look() {
			time.Sleep(d)
		}
	}
	if len(urls) > 1 {
		got := pickManager(urls, managerAnswers, say, func(d time.Duration) { wait(d, false) })
		if got != c.Manager {
			err := setConfigKey(*cfgFile, "manager_local", urls[0])
			if err == nil {
				err = setConfigKey(*cfgFile, "manager", got)
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "role: %v\n", err)
			}
			c.Manager = got
		}
	}
	if *reach {
		w.settle(c.Manager, "")
		return
	}
	role := "receiver"
	if c.Manager == "" {
		fmt.Println("role: no manager is set: this VM waits for a copy on its own (stand-alone)")
	} else {
		trace.Secret(c.Enroll)
		ask := roleAsker(c.Manager, c.Enroll)
		code, last := "", &manager.RoleAnswer{}
		role = decideRole(func(m []string) (*manager.RoleAnswer, error) {
			a, err := ask(m)
			if err == nil && a != nil {
				last = a
				if a.Enroll != "" {
					code = a.Enroll
				}
			}
			return a, err
		}, cardMACs, say, wait)
		w.settle(c.Manager, last.CopyMAC)
		if role == "source" && code != "" {
			// A source enrols with the code the manager gave it for this
			// machine: the image's own credential admits new VMs only.
			trace.Secret(code)
			if err := setConfigKey(*cfgFile, "enroll", code); err != nil {
				fmt.Fprintf(os.Stderr, "role: %v\n", err)
			}
		}
		if role == "look" {
			b, _ := json.Marshal(last)
			if err := os.WriteFile(filepath.Join(filepath.Dir(*out), "look.json"), b, 0o600); err != nil {
				fmt.Fprintf(os.Stderr, "role: %v\n", err)
				os.Exit(1)
			}
		}
	}
	if err := os.WriteFile(*out, []byte(role+"\n"), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "role: %v\n", err)
		os.Exit(1)
	}
}

// managerURLs lists the addresses this machine may reach its manager at:
// the manager's own first, then its IP where that is a name, then its public one.
func managerURLs(c bootConfig) []string {
	own := c.ManagerLocal
	if own == "" {
		own = c.Manager
	}
	if own == "" {
		return nil
	}
	l := []string{own}
	for _, u := range []string{c.ManagerIP, c.ManagerPublic} {
		if u != "" && u != own {
			l = append(l, u)
		}
	}
	return l
}

// managerHost is the address without the certificate fingerprint, for the
// screen.
func managerHost(u string) string {
	if i := strings.Index(u, "#"); i >= 0 {
		u = u[:i]
	}
	return u
}

// managerAnswers: the manager with the pinned certificate answers at u. Any
// answer counts (the question is asked without a credential, so it is a
// refusal); another machine that happens to hold the same private address
// fails the certificate check and does not count.
func managerAnswers(u string) error { return managerOver(u, "") }

// managerOver is managerAnswers over one network card alone, "" for the way this machine
// goes by itself.
func managerOver(u, card string) error {
	pin := ""
	if i := strings.Index(u, "#sha256="); i >= 0 {
		pin, u = u[i+8:], u[:i]
	}
	hc := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(pin), Proxy: proxyForURL,
		DialContext: (&net.Dialer{Timeout: 8 * time.Second, Control: overCard(card)}).DialContext, TLSHandshakeTimeout: 8 * time.Second}}
	defer hc.CloseIdleConnections()
	resp, err := hc.Get(strings.TrimRight(u, "/") + "/api/node/role")
	if err != nil {
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	return nil
}

// pickManager asks the addresses in order until one answers, and says
// which it took when that is not the first.
func pickManager(urls []string, answers func(string) error, say func(string), sleep func(time.Duration)) string {
	last := ""
	for try := 0; ; try++ {
		var why []string
		for i, u := range urls {
			err := answers(u)
			if err == nil {
				if i > 0 {
					say(fmt.Sprintf("role: the manager does not answer at %s from this network; using its address %s", managerHost(urls[0]), managerHost(u)))
				}
				return u
			}
			why = append(why, fmt.Sprintf("%s: %v", managerHost(u), err))
		}
		msg := "role: waiting: the manager answers at none of its addresses yet (" + strings.Join(why, "; ") + "); asking again"
		if msg != last {
			say(msg)
			last = msg
		}
		w := roleWait[len(roleWait)-1]
		if try < len(roleWait)-1 {
			w = roleWait[try]
		}
		sleep(w)
	}
}

// setConfigKey sets one key of the boot image's JSON configuration.
func setConfigKey(path, key, value string) error {
	return setConfigKeys(path, map[string]string{key: value})
}

// setConfigKeys sets some of them at once. The machine's screen reads the file at any
// moment: it is never half written.
func setConfigKeys(path string, set map[string]string) error {
	m := map[string]interface{}{}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &m)
	}
	for k, v := range set {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// roleAsker asks the manager at mgrURL (with its pinned certificate).
func roleAsker(mgrURL, enroll string) func(macs []string) (*manager.RoleAnswer, error) {
	pin := ""
	if i := strings.Index(mgrURL, "#sha256="); i >= 0 {
		pin, mgrURL = mgrURL[i+8:], mgrURL[:i]
	}
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(pin), Proxy: proxyForURL}}
	base := strings.TrimRight(mgrURL, "/")
	return func(macs []string) (*manager.RoleAnswer, error) {
		b, _ := json.Marshal(manager.RoleReq{MACs: macs, Knows: []string{manager.KnowsLook}})
		req, err := http.NewRequest("POST", base+"/api/node/role", bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hcimig-Enroll", enroll)
		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if resp.StatusCode != 200 {
			var e struct{ Error string }
			json.Unmarshal(body, &e)
			return nil, errRoleStatus{resp.StatusCode, e.Error}
		}
		var a manager.RoleAnswer
		if err := json.Unmarshal(body, &a); err != nil {
			return nil, err
		}
		if a.Look != nil {
			trace.Secret(a.Look.Code)
			if mgr, err := time.Parse(time.RFC3339Nano, resp.Header.Get(manager.NowHeader)); err == nil {
				a.Look.Since = vmTime(a.Look.Since, mgr, time.Now())
			}
		}
		return &a, nil
	}
}

// vmTime is the manager's time t by the clock of this VM: the system on its disks goes by the
// same clock. here is what that shows while the manager's shows mgr. A difference of whole
// quarters of an hour is a time zone (some platforms run the clock of a Windows VM in local
// time, and Windows knows that) and is left out.
func vmTime(t, mgr, here time.Time) time.Time {
	off := here.Sub(mgr)
	return t.Add(off - off.Round(15*time.Minute))
}

// cardMACs: the MAC addresses of this machine's network cards as they are now.
func cardMACs() []string {
	_, macs, _ := receiver.LocalInfo()
	return macs
}

// decideRole asks until the manager says receiver, source or look. The MAC
// addresses are read again for every question: this program starts with the
// machine, and the cards' driver may be loaded a moment later (seen on a
// real HCI, 2026-12-15: the only list ever read was empty, and the manager
// took a source VM for a new one). Without any card nothing is asked: the
// answer would not be about this machine. Every other
// outcome (no answer, a refusal, "hold", an answer this program does not
// know) means: do nothing, say why, ask again. wait is told whether the
// manager answered at all.
func decideRole(ask func([]string) (*manager.RoleAnswer, error), macs func() []string, say func(string), wait func(d time.Duration, answered bool)) string {
	say("role: asking the manager what this machine is. Nothing is written to its disks before it answers")
	last := ""
	for try := 0; ; try++ {
		var a *manager.RoleAnswer
		var err error
		cards := macs()
		if len(cards) > 0 {
			a, err = ask(cards)
		}
		msg := ""
		var st errRoleStatus
		switch {
		case len(cards) == 0:
			msg = "role: waiting: no network card was found in this machine yet; nothing is done here"
		case err == nil && a.Role == "receiver":
			say("role: the manager says this is a new VM (DESTINATION): it receives the copy of a machine")
			return "receiver"
		case err == nil && a.Role == "source":
			say(fmt.Sprintf("role: the manager says this is the SOURCE VM %s: its disks are only read, never written", a.Name))
			return "source"
		case err == nil && a.Role == "look" && a.Look != nil:
			say(fmt.Sprintf("role: the manager says this is the new VM of %s, which does not start: its disks are only read, to say why", a.Name))
			return "look"
		case err == nil && a.Role == "hold":
			msg = "role: waiting: " + a.Reason
		case err == nil:
			msg = fmt.Sprintf("role: waiting: the manager answered %q, which this image does not know; nothing is done here", a.Role)
		case errors.As(err, &st) && st.status == http.StatusNotFound:
			msg = "role: waiting: the manager is older than this image and cannot say what this machine is; nothing is done here. Update the manager"
		case errors.As(err, &st) && st.status == http.StatusUnauthorized:
			msg = "role: waiting: the manager refused the question (" + st.msg + "); nothing is done here. Is this image from this manager?"
		default:
			msg = fmt.Sprintf("role: waiting: the manager cannot be reached yet (%v); asking again", err)
		}
		if msg != last {
			say(msg)
			last = msg
		}
		w := roleWait[len(roleWait)-1]
		if try < len(roleWait)-1 {
			w = roleWait[try]
		}
		wait(w, err == nil || errors.As(err, &st))
	}
}
