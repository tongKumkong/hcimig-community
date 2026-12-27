// Package hci drives Sangfor HCI directly (no SCP needed) through the same
// web API its own console uses. The calls and their parameters were recorded
// from the HCI 6.12.0 console and each one was run against a real cluster:
// create, read config, edit, start, stop, status, task progress, delete,
// and the storage / network / ISO listings.
//
// Not yet run against a real cluster: the sign-in itself (it was implemented
// from the console's code).
//
// UEFI (lab, HCI 6.12.0, 2026-12-03): a VM created with uefi_bios 1 is a
// UEFI VM, but HCI then reports it with "biosfile" (the firmware image,
// e.g. SANGFOR_LINUX_UEFI, for Windows guests too) and WITHOUT uefi_bios;
// a BIOS VM is reported with uefi_bios 0 and no biosfile. An edit that does
// not carry uefi_bios 1 makes the VM a BIOS VM again: see Config.UEFI and
// edit.
package hci

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hcimig/internal/tlscompat"
	"io"
	"math/big"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

func init() { dest.Register("hci", New) }

// Client is a signed-in session.
type Client struct {
	base string
	hc   *http.Client
	csrf string
	logf func(string, ...interface{})
	tr   *trace.Logger // optional: one debug event per API call
	// sess: the shared session this client is a copy of (session.go); its
	// connections and token are used, and it signs in again on 401.
	sess *session
	// cpus: what the cluster said about its CPU models (vcpu.go); shared
	// by every copy of this client.
	cpus *clusterCPU
	// wait: how long a question that HCI does not answer is asked again
	// (lost.go); 0 for one a person waits for in the console.
	wait time.Duration
	// known: the settings of the VM that one run of orders works on (known.go).
	known *known
	// share: which of the lists that creations share serve this client (shared.go); nil: HCI
	// is asked.
	share askonce.Rule
}

// SetTrace sets the logger that receives one debug event per API call.
func (c *Client) SetTrace(l *trace.Logger) { c.tr = l }

type reply struct {
	Success json.Number     `json:"success"`
	Data    json.RawMessage `json:"data"`
	Message string          `json:"message"`
	// Status: the HTTP status where the answer itself carries it.
	Status interface{} `json:"status"`
}

func (r *reply) ok() bool { return r.Success.String() == "1" || r.Success.String() == "true" }

// errPin: the certificate is not the one the connection was set up with.
var errPin = errors.New("the HCI certificate does not match the configured fingerprint")

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func pinned(thumb string) *tls.Config {
	thumb = strings.ToLower(strings.ReplaceAll(thumb, ":", ""))
	return &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
		if thumb == "" {
			return nil // HCI ships with a self-signed certificate
		}
		if len(raw) == 0 {
			return errors.New("no certificate")
		}
		sum := sha256.Sum256(raw[0])
		if hex.EncodeToString(sum[:]) != thumb {
			return errPin
		}
		return nil
	}}
}

// Login signs in the way the console does: the password is encrypted with
// the cluster's RSA public key together with a one-time secret.
func Login(base, user, pass, thumb string) (*Client, error) {
	return LoginTraced(base, user, pass, thumb, nil)
}

// LoginTraced is Login with a logger for the API calls (nil: none). The
// password, the one-time secret and the session tokens are registered as
// secrets so they are masked in every log.
func LoginTraced(base, user, pass, thumb string, tl *trace.Logger) (*Client, error) {
	trace.Secret(pass)
	base = strings.TrimRight(base, "/")
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	jar, _ := cookiejar.New(nil)
	c := &Client{base: base, tr: tl, cpus: &clusterCPU{}, hc: &http.Client{Jar: jar, Timeout: 120 * time.Second, Transport: tlscompat.Transport(&http.Transport{Proxy: nil}, pinned(thumb))}}
	var modulus string
	if err := c.call("GET", "/vapi/json/public_key", nil, &modulus); err != nil {
		return nil, fmt.Errorf("reading the HCI public key: %w", err)
	}
	n, ok := new(big.Int).SetString(strings.TrimSpace(modulus), 16)
	if !ok {
		return nil, errors.New("HCI returned an unusable public key")
	}
	pub := &rsa.PublicKey{N: n, E: 0x10001}
	enc := func(s string) (string, error) {
		b, err := rsa.EncryptPKCS1v15(rand.Reader, pub, []byte(s))
		return hex.EncodeToString(b), err
	}
	eu, err := enc(user)
	if err != nil {
		return nil, err
	}
	// HCI 6.12 takes the user name encrypted like the password. Older
	// releases take it as typed and check its length (at most 90
	// characters), so an encrypted name is refused with "username supports
	// up to 90 characters": sign in again with the name as typed.
	t, err := c.ticket(eu, pass, enc)
	if err != nil && usernameTooLong(err) {
		c.tr.Event(trace.Info, "api.hci", "HCI "+base+" refused the encrypted user name; signing in with the name as typed (older HCI release)", nil)
		t, err = c.ticket(user, pass, enc)
	}
	if err != nil {
		return nil, err
	}
	trace.Secret(t.CSRF, t.Ticket)
	if t.CSRF == "" {
		return nil, errors.New("sign-in did not return a session token (is two-factor sign-in enabled for this account?)")
	}
	c.csrf = t.CSRF
	c.tr.Event(trace.Debug, "api.hci", "signed in to HCI "+base+" as "+user, trace.F{"user": user})
	if u, _ := url.Parse(base); u != nil && t.Ticket != "" {
		has := false
		for _, ck := range jar.Cookies(u) {
			if ck.Name == "LoginAuthCookie" {
				has = true
			}
		}
		if !has {
			jar.SetCookies(u, []*http.Cookie{{Name: "LoginAuthCookie", Value: t.Ticket, Path: "/"}})
		}
	}
	return c, nil
}

// usernameTooLong: the refusal of an older HCI for an encrypted user name
// ("username supports up to 90 characters"). Only that: a wrong password must
// not cost a second attempt against the account's lockout count.
func usernameTooLong(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "username") && strings.Contains(m, "characters")
}

type ticketReply struct {
	CSRF   string `json:"CSRFPreventionToken"`
	Ticket string `json:"ticket"`
}

// ticket runs the one-time secret exchange and the sign-in itself with the
// user name as given (encrypted or as typed).
func (c *Client) ticket(name, pass string, enc func(string) (string, error)) (ticketReply, error) {
	var t ticketReply
	c.call("POST", "/vapi/json/access/srand", url.Values{"username": {name}, "mode": {"basic"}}, nil)
	// HCI 6.12 answers {"secret": "..."}; accept a bare string too in case
	// another release differs.
	var raw json.RawMessage
	if err := c.call("GET", "/vapi/json/access/secret", nil, &raw); err != nil {
		return t, fmt.Errorf("sign-in preparation failed: %w", err)
	}
	var secret string
	var so struct {
		Secret string `json:"secret"`
	}
	if json.Unmarshal(raw, &so) == nil && so.Secret != "" {
		secret = so.Secret
	} else if json.Unmarshal(raw, &secret) != nil || secret == "" {
		return t, errors.New("sign-in preparation failed: HCI did not return a one-time secret in a form this version understands")
	}
	trace.Secret(secret)
	ep, err := enc(pass + secret)
	if err != nil {
		return t, fmt.Errorf("the password is too long to encrypt: %v", err)
	}
	if status, hciMsg, err := c.callS("POST", "/vapi/extjs/access/ticket", url.Values{"username": {name}, "password": {ep}, "hardware": {""}, "certinfo": {""},
		"secret": {secret}, "mode": {"basic"}}, &t); err != nil {
		if hciMsg != "" && status < 500 {
			return t, &SignInRefused{Msg: err.Error()} // HCI's own answer
		}
		return t, fmt.Errorf("sign-in refused: %w", err)
	}
	return t, nil
}

// call performs one API request. form is sent url-encoded for POST and PUT
// and as the query string for GET. out receives the "data" member.
func (c *Client) call(method, path string, form url.Values, out interface{}) error {
	_, _, err := c.callS(method, path, form, out)
	return err
}

// SignInRefused: HCI answered the sign-in and said no, in its own words (a
// wrong password, a locked or disabled account), as opposed to not
// answering. A caller that holds the password stops trying it.
type SignInRefused struct{ Msg string }

func (e *SignInRefused) Error() string { return "sign-in refused: " + e.Msg }

// callS is call that also gives the HTTP status and HCI's own message. A
// question is asked again while HCI does not answer (lost.go).
func (c *Client) callS(method, path string, form url.Values, out interface{}) (int, string, error) {
	one := func() (int, string, error) {
		return c.recorded(method, path, func() (int, string, error) { return c.do(method, path, form, out) })
	}
	if method != "GET" {
		return one()
	}
	if c.share != nil && shareable[path] {
		return c.shareList(path, form, out, func(raw *json.RawMessage) error { out = raw; _, _, err := c.ask(one); return err })
	}
	return c.ask(one)
}

// recorded makes one call, with a new sign-in when HCI ended the session,
// and records it.
func (c *Client) recorded(method, path string, do func() (int, string, error)) (int, string, error) {
	start := time.Now()
	status, hciMsg, err := do()
	if status == http.StatusUnauthorized && c.sess != nil {
		// The session ended on HCI (its timeout): sign in again, once.
		_, stale := c.sess.current()
		if e := c.sess.renew(stale, c.tr); e == nil {
			status, hciMsg, err = do()
		} else if errors.As(e, new(*SignInRefused)) {
			err = e // the password is no longer taken: not tried again
		} else {
			err = &unanswered{err: e} // the call itself was turned away: not done
		}
	}
	if c.tr != nil {
		// Path only: query values and request bodies are never logged.
		f := trace.F{"method": method, "path": path, "status": status, "dur_ms": time.Since(start).Milliseconds()}
		if hciMsg != "" {
			f["hci_message"] = hciMsg
		}
		lvl, msg := trace.Debug, fmt.Sprintf("HCI %s %s -> %d (%dms)", method, path, status, time.Since(start).Milliseconds())
		if err != nil {
			lvl, msg = trace.Warn, msg+": "+err.Error()
			if f["error"] = err.Error(); method == "GET" && VMGone(err) {
				lvl = trace.Debug // whether the VM is there is what was asked
			}
		}
		c.tr.Event(lvl, "api.hci", msg, f)
	}
	return status, hciMsg, err
}

// paramNames are the create/edit parameters whose values may be logged.
var paramNames = map[string]bool{"name": true, "ostype": true, "cores": true, "sockets": true, "memory": true, "boot": true, "bootdisk": true,
	"uefi_bios": true, "cfgstorage": true, "use_vblk": true, "cpu": true, "storage_policy": true}

// describeParams lists the parameters of a create or edit call for the
// trail: names always, values only for the allow-list above, disk sizes and
// the networks the NICs connect to.
func describeParams(f url.Values) trace.F {
	out := trace.F{}
	var names, disks, nets []string
	for k := range f {
		names = append(names, k)
		v := f.Get(k)
		switch {
		case paramNames[k]:
			out[k] = v
		case isSlot(k, "ide") || isSlot(k, "scsi") || isSlot(k, "virtio") || isSlot(k, "sata"):
			if strings.Contains(v, "media=cdrom") {
				iso := strings.SplitN(v, ",", 2)[0]
				out["cdrom_"+k] = iso
			} else {
				disks = append(disks, k+"="+strings.SplitN(v, ",", 2)[0])
			}
		case isSlot(k, "net"):
			for _, p := range strings.Split(v, ",") {
				if strings.HasPrefix(p, "bridgename=") {
					nets = append(nets, k+"="+strings.TrimPrefix(p, "bridgename="))
				}
			}
		}
	}
	sort.Strings(names)
	sort.Strings(disks)
	sort.Strings(nets)
	out["param_names"] = names
	if len(disks) > 0 {
		out["disks"] = disks
	}
	if len(nets) > 0 {
		out["networks"] = nets
	}
	return out
}

func (c *Client) do(method, path string, form url.Values, out interface{}) (status int, hciMsg string, err error) {
	return c.doBody(method, path, form, nil, out)
}

// callJSON is call with a JSON body (the clone call takes nothing else).
func (c *Client) callJSON(method, path string, in, out interface{}) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	_, _, err = c.recorded(method, path, func() (int, string, error) { return c.doBody(method, path, nil, raw, out) })
	return err
}

// doBody: raw, when set, is sent as the JSON body instead of form.
func (c *Client) doBody(method, path string, form url.Values, raw []byte, out interface{}) (status int, hciMsg string, err error) {
	var body io.Reader
	u := c.base + path
	if raw != nil {
		body = bytes.NewReader(raw)
	} else if form != nil {
		if method == "GET" {
			u += "?" + form.Encode()
		} else {
			body = strings.NewReader(form.Encode())
		}
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return 0, "", err
	}
	if raw != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	} else if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	}
	hc, csrf := c.hc, c.csrf
	if c.sess != nil {
		if h, t := c.sess.current(); h != nil {
			hc, csrf = h, t
		}
	}
	if csrf != "" {
		req.Header.Set("CSRFPreventionToken", csrf)
	}
	req.Header.Set("Accept-Language", "en-US,en;q=0.9") // messages a person may read
	resp, err := hc.Do(req)
	if err != nil {
		if errors.Is(err, errPin) {
			return 0, "", err // not an outage: another machine, or a new certificate
		}
		return 0, "", &unanswered{err: err, sent: !noConnection(err)}
	}
	defer resp.Body.Close()
	b, cut := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	var r reply
	if json.Unmarshal(b, &r) != nil {
		return resp.StatusCode, "", &unanswered{err: fmt.Errorf("HCI answered %s with something unexpected (HTTP %d)", path, resp.StatusCode),
			sent: true, odd: cut == nil && resp.StatusCode < 500}
	}
	if !r.ok() {
		msg := plainMessage(r.Message)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		if n, _ := scalar(r.Status); proxied(resp.StatusCode) || proxied(atoi(n)) || resp.StatusCode >= 500 && r.Message == "" {
			return resp.StatusCode, "", &unanswered{err: errors.New(msg), sent: true}
		}
		return resp.StatusCode, plainMessage(r.Message), &Refused{Msg: msg}
	}
	if out != nil && len(r.Data) > 0 {
		return resp.StatusCode, "", json.Unmarshal(r.Data, out)
	}
	return resp.StatusCode, "", nil
}

// upidParts reads the action and the VM id of a task id
// ("UPID:<host>:<n>:<n>:<n>:<action>:<vmid>:<user>:").
func upidParts(upid string) (action, vmid string) {
	parts := strings.Split(upid, ":")
	if len(parts) >= 8 {
		return parts[5], parts[6]
	}
	return "", ""
}

// taskNames: HCI's task actions in plain English. HCI names some of them
// in Chinese whatever the language of its pages.
var taskNames = map[string]string{
	"qmcreate": "create VM", "qmstart": "start VM", "qmstop": "power off VM", "qmshutdown": "shut down VM",
	"qmreboot": "restart VM", "qmreset": "reset VM", "qmdestroy": "delete VM", "qmedit": "change VM settings",
	"qmconfig": "change VM settings", "qmclone": "clone VM", "qmmigrate": "move VM", "move": "move disk",
	"新建虚拟机": "create VM", "创建虚拟机": "create VM", "删除虚拟机": "delete VM", "编辑虚拟机": "change VM settings",
	"开机": "start VM", "启动虚拟机": "start VM", "关机": "shut down VM", "关闭电源": "power off VM", "强制关机": "power off VM",
	"重启": "restart VM", "克隆虚拟机": "clone VM", "迁移虚拟机": "move VM", "上传镜像": "upload image",
}

// taskName: the action of a task in plain English; an action this list
// does not know is quoted as HCI names it.
func taskName(action string) string {
	if n := taskNames[action]; n != "" {
		return `"` + n + `"`
	}
	if action == "" {
		return "(unnamed)"
	}
	return fmt.Sprintf("%q (HCI's name)", action)
}

// platformHints: what to do about errors HCI is known to answer with
// (matched in lower case; HCI answers in English or Chinese).
var platformHints = []struct{ match, hint string }{
	{"permission denied", "the HCI account hcimig signs in with may not do this: use an account with the administrator role"},
	{"no permission", "the HCI account hcimig signs in with may not do this: use an account with the administrator role"},
	{"权限", "the HCI account hcimig signs in with may not do this: use an account with the administrator role"},
	{"integral multiple of 512", "HCI takes a VM's memory only in steps of 512 MB: give the new VM a memory size that is a multiple of 512 MB and create it again"},
	{"insufficient", "the HCI cluster has not enough free storage or memory for this VM: free some, or choose another datastore or node, then create it again"},
	{"not enough", "the HCI cluster has not enough free storage or memory for this VM: free some, or choose another datastore or node, then create it again"},
	{"空间不足", "the HCI datastore is full: free some space or choose another datastore, then try again"},
	{"no space", "the HCI datastore is full: free some space or choose another datastore, then try again"},
	{"already exists", "a VM or file with this name exists on HCI already: remove it or give the new VM another name"},
	{"已存在", "a VM or file with this name exists on HCI already: remove it or give the new VM another name"},
	{"license", "the HCI licence does not allow this (count of VMs or CPUs): check the licence page of HCI"},
	{"still running after", "HCI is slow or busy: look at the task list in HCI; when it has finished, try again"},
}

// platformHint: what to do about an HCI error, "" when it is not known.
func platformHint(msg string) string {
	m := strings.ToLower(msg)
	for _, h := range platformHints {
		if strings.Contains(m, h.match) {
			return h.hint
		}
	}
	return ""
}

// task waits for an asynchronous HCI task ("UPID:...") to finish. It fails
// when HCI says so, or when the task got no further for timeout. A question
// about it that HCI does not answer says nothing about the task: it is asked
// again, for up to outageWait; what the task did is not known after that.
func (c *Client) task(upid string, timeout time.Duration) error {
	if !strings.HasPrefix(upid, "UPID:") {
		return nil
	}
	c = c.once()
	start := time.Now()
	moved, at := start, 0 // when it last got further, and how far
	tellAt := taskTells   // how long it stays there before a person is told
	var mute time.Time    // since when HCI does not say how it stands
	lastProg := start
	done := func(state string, p int, msg string, err error) error {
		lvl := trace.Debug
		if err != nil {
			lvl = trace.Warn
		}
		action, vmid := upidParts(upid)
		what := taskName(action)
		if vmid != "" {
			what += " (VM " + vmid + ")"
		}
		line := fmt.Sprintf("HCI task %s: %s after %s", what, state, time.Since(start).Round(time.Second))
		if err != nil && strings.TrimSpace(msg) != "" {
			line += ": " + strings.TrimSpace(msg)
		}
		f := trace.F{"upid": upid, "action": action, "state": state, "process": p, "hci_message": msg, "dur_ms": time.Since(start).Milliseconds()}
		if err != nil {
			if text, h := whatToDo(err.Error()); h != "" {
				f["hint"] = h
				switch {
				case refused(err):
					err = &Refused{Msg: text}
				case errors.As(err, new(*overdue)):
					err = &overdue{errors.New(text)}
				default:
					err = errors.New(text)
				}
			}
		}
		c.tr.Event(lvl, "api.hci", line, f)
		return err
	}
	for {
		asked := time.Now()
		at100, said, err := c.taskNow(upid)
		pause := askonce.Pause(taskPoll, time.Since(asked))
		if err != nil {
			if errors.As(err, new(*SignInRefused)) {
				return done("unknown", 0, "", err)
			}
			// HCI that answers and does not know the task (its service has
			// just restarted) is not asked for as long.
			limit := outageWait
			if !silent(err) && limit > 3*orderSettles {
				limit = 3 * orderSettles
			}
			if mute.IsZero() {
				mute = time.Now()
				c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI does not answer how its task stands (%v): asked again for up to %s", err, limit), nil)
			}
			if time.Since(mute) < limit {
				time.Sleep(pause)
				continue
			}
			return done("unknown", 0, "", &unanswered{err: fmt.Errorf("HCI does not say how its task stands: %w", err), sent: true})
		}
		if !mute.IsZero() {
			c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI answers again after %s", time.Since(mute).Round(time.Second)), nil)
			mute, moved = time.Time{}, time.Now()
		}
		p := struct {
			Process int
			Message string
		}{at100, said}
		switch {
		case p.Process >= 100:
			return done("finished", p.Process, p.Message, nil)
		case taskFailed(p.Process):
			return done("failed", p.Process, p.Message, &Refused{Msg: strings.TrimSpace(p.Message)})
		}
		if p.Process != at {
			moved, at, tellAt = time.Now(), p.Process, taskTells
		}
		if time.Since(moved) > timeout {
			return done("timed out", p.Process, p.Message, &overdue{errors.New(strings.TrimSuffix(fmt.Sprintf("HCI task still running after %s, at %d %%, and no further for %s: %s", time.Since(start).Round(time.Second), p.Process, timeout, strings.TrimSpace(p.Message)), ": "))})
		}
		if still := time.Since(moved); still >= tellAt {
			tellAt *= 2
			action, _ := upidParts(upid)
			c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI's task %s has been at %d %% for %s. HCI says that it runs, so it is waited for, up to %s without progress", taskName(action), p.Process, still.Round(time.Second), timeout),
				trace.F{"upid": upid, "process": p.Process, "hci_message": p.Message})
		}
		if time.Since(lastProg) >= trace.ProgressEvery {
			lastProg = time.Now()
			c.tr.Log(trace.Event{Level: trace.Debug, Step: "api.hci", Ph: trace.PhProgress, Msg: fmt.Sprintf("HCI task %s at %d%%", upid, p.Process),
				F: trace.F{"upid": upid, "process": p.Process, "hci_message": p.Message}})
		}
		time.Sleep(pause)
	}
}

// taskNow asks HCI once how far a task is: 100 when it has ended, less while it
// runs (taskFailed: it has not done it), and what HCI says of it.
func (c *Client) taskNow(upid string) (process int, said string, err error) {
	var raw struct {
		Process looseInt `json:"process"`
		Message string   `json:"message"`
	}
	err = c.call("GET", "/vapi/json/log/process", url.Values{"upid": {upid}}, &raw)
	return int(raw.Process), raw.Message, err
}

func taskFailed(process int) bool { return process == -1 || process < -2 }

// whatToDo is what HCI said with what to do about it (h), where that is known.
func whatToDo(said string) (text, h string) {
	if h = platformHint(said); h == "" {
		return said, ""
	}
	return fmt.Sprintf("%s. What to do: %s", strings.TrimRight(strings.TrimSpace(said), "."), h), h
}

// looseInt is a number HCI sends sometimes as a number and sometimes as
// text: the progress of a VM task comes as 100, that of an image upload as
// "100" (seen on HCI 6.12). Fractions are cut off; empty text or null is 0.
type looseInt int

func (n *looseInt) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(string(b)), `"`))
	s = strings.TrimSuffix(s, "%")
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("HCI sent %s where a number was expected", string(b))
	}
	*n = looseInt(int(f))
	return nil
}

// looseFloat is a number HCI sends as a number or as text.
type looseFloat float64

func (n *looseFloat) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(string(b)), `"`))
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("HCI sent %s where a number was expected", string(b))
	}
	*n = looseFloat(f)
	return nil
}

// dsStatus is the status of a datastore. HCI 6.12 sends it as the number 1
// on one site and as text on another (field report 2026-12-08, "cannot
// unmarshal string into .0.status"). A number or numeric text is kept as a
// number; a word is kept as it came, and never fails the whole list: a
// datastore whose status hcimig cannot read is only not chosen by default.
type dsStatus struct {
	n    int
	text string
}

func (d *dsStatus) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(string(b)), `"`))
	*d = dsStatus{}
	if s == "" || s == "null" {
		return nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		d.n = int(f)
		return nil
	}
	d.n, d.text = -1, s
	return nil
}

// online: status 1, or a word that says the same.
func (d dsStatus) online() bool {
	if d.text == "" {
		return d.n == 1
	}
	switch strings.ToLower(d.text) {
	case "online", "normal", "ok", "active", "running", "true":
		return true
	}
	return false
}

func (d dsStatus) String() string {
	if d.text != "" {
		return strconv.Quote(d.text)
	}
	return strconv.Itoa(d.n)
}

// ---------------------------------------------------------------------------
// Lookups

type storage struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	Shared looseInt   `json:"shared"`
	Free   looseFloat `json:"free"`
	Status dsStatus   `json:"status"`
	// NFSType "vsnfs" and an id with "_vs_vol_" mark HCI's virtual
	// datastore (aSAN); LVType says what the others are: "local", "iscsi",
	// "fc", "nfs" (seen on HCI 6.12).
	NFSType string `json:"nfstype"`
	LVType  string `json:"lvtype"`
}

// virtual: HCI's own virtual datastore (aSAN). Only these are chosen
// without being named: an iSCSI, FC, NFS or local datastore must be chosen
// in the destination on purpose.
func (s storage) virtual() bool {
	return strings.EqualFold(s.NFSType, "vsnfs") || strings.Contains(s.ID, "_vs_vol_")
}

// kind: "virtual", or what the datastore is ("local", "iscsi", ...).
func (s storage) kind() string {
	if s.virtual() {
		return "virtual"
	}
	if s.LVType != "" {
		return strings.ToLower(s.LVType)
	}
	return "other"
}

// oneNode says why no VM can be made on s ("": it can). HCI 6.12 took the order
// for a VM on the own disk of one node and refused it after 42 seconds, because
// hcimig leaves the choice of the node to HCI (Run Location <Auto>; the lab, four
// nodes, 2026-12-25). An HCI of one node has nothing to choose: tried there, and
// where HCI does not say its nodes.
func (c *Client) oneNode(s *storage) string {
	if s.Shared == 1 || s.kind() != "local" {
		return ""
	}
	if cl, err := c.cluster(); err != nil || cl.Nodes < 2 {
		return ""
	}
	return fmt.Sprintf("datastore %s is the own disk of one node: HCI makes no VM there while it chooses the node itself, and that is how hcimig has a new VM made", s.Name)
}

func (c *Client) storages() ([]storage, error) {
	var s []storage
	err := c.call("GET", pathStorages, url.Values{"lt256g_not_display": {"1"}}, &s)
	return s, err
}

func (c *Client) pickStorage(want string) (*storage, error) {
	all, err := c.storages()
	if err != nil {
		return nil, fmt.Errorf("listing datastores: %w", err)
	}
	var names []string
	var best *storage
	for i := range all {
		s := &all[i]
		names = append(names, s.Name+" ("+s.kind()+")")
		if want != "" && (strings.EqualFold(s.Name, want) || s.ID == want) {
			return s, nil
		}
		// Default: the virtual datastore (aSAN) with the most free space.
		// Never an iSCSI, FC, NFS or local one unless it is named.
		if want == "" && s.virtual() && s.Status.online() && (best == nil || s.Free > best.Free) {
			best = s
		}
	}
	if want != "" {
		return nil, fmt.Errorf("datastore %q not found (available: %s)", want, strings.Join(names, ", "))
	}
	if best == nil {
		return nil, fmt.Errorf("no virtual datastore (aSAN) is ready, and another kind is used only when the destination names it (available: %s)", strings.Join(names, ", "))
	}
	return best, nil
}

type storagePolicy struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// policies lists the storage policies of a datastore.
func (c *Client) policies(storageID string) (ps []storagePolicy, err error) {
	err = c.call("GET", pathPolicies, url.Values{"storage_id": {storageID}}, &ps)
	return ps, err
}

// policy picks the storage policy for new VMs on st from its list (policies):
// the one named in the destination; without a name "2_replica" (two copies,
// what most sites use) when the datastore has it, else the datastore's first,
// "" (HCI's own choice) when there is no list. A named one that is not there
// is an error: another one may keep fewer copies of each block.
func (st *storage) policy(ps []storagePolicy, err error, want string) (string, error) {
	want = strings.TrimSpace(want)
	id := pickPolicy(ps, want)
	if want == "" || id != "" {
		return id, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the storage policies of datastore %s, to find %q: %w. Without the list, clear the destination's storage policy", st.Name, want, err)
	}
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.Name
	}
	if len(ps) == 0 {
		names = []string{"none"}
	}
	return "", fmt.Errorf("datastore %s has no storage policy %q (it has: %s): choose one of them in the destination, or none", st.Name, want, strings.Join(names, ", "))
}

func pickPolicy(ps []storagePolicy, want string) string {
	for _, p := range ps {
		if want != "" && (strings.EqualFold(p.Name, want) || p.ID == want) || want == "" && p.Name == "2_replica" {
			return p.ID
		}
	}
	if want != "" || len(ps) == 0 {
		return ""
	}
	return ps[0].ID
}

// network is what a VM's network card is connected to: an edge (kind "evs",
// with one of its port groups) or a virtual switch (kind "dvs").
type network struct{ kind, evsID, evsName, groupID string }

// netLink is one entry of HCI's own "Connected To" picker.
type netLink struct {
	Name string `json:"name"`
	ID   string `json:"id"`
	Type string `json:"type"` // evs = edge, dvs = virtual switch
}

// switchSuffix is what HCI appends to a virtual switch's name internally
// ("copy-net__c1f3bc62e0"); people know the switch by the part before.
var switchSuffix = regexp.MustCompile(`__[0-9a-f]{8,12}$`)

func switchLabel(name string) string { return switchSuffix.ReplaceAllString(name, "") }

// switches lists the virtual switches a VM can be connected to.
func (c *Client) switches() ([]netLink, error) {
	var out struct {
		Links []netLink `json:"vm_links"`
	}
	if err := c.call("GET", pathSwitches, url.Values{"node_id": {"cluster"}}, &out); err != nil {
		return nil, err
	}
	var sw []netLink
	for _, l := range out.Links {
		if l.Type == "dvs" {
			sw = append(sw, l)
		}
	}
	return sw, nil
}

// pickSwitch finds a virtual switch by the name people see, by HCI's full
// internal name, or by id.
func (c *Client) pickSwitch(want string) (*network, []string, error) {
	sw, err := c.switches()
	if err != nil {
		return nil, nil, fmt.Errorf("listing virtual switches: %w", err)
	}
	var hit []netLink
	var labels []string
	for _, s := range sw {
		labels = append(labels, switchLabel(s.Name))
		if s.ID == want || strings.EqualFold(s.Name, want) || strings.EqualFold(switchLabel(s.Name), want) {
			hit = append(hit, s)
		}
	}
	switch len(hit) {
	case 0:
		return nil, labels, nil
	case 1:
		return &network{kind: "dvs", evsID: hit[0].ID, evsName: hit[0].Name}, labels, nil
	}
	var full []string
	for _, h := range hit {
		full = append(full, h.Name)
	}
	return nil, labels, fmt.Errorf("%d virtual switches are called %q; use the full name: %s", len(hit), want, strings.Join(full, ", "))
}

// nicValue is the value of a netN parameter for one network card.
func (n *network) nicValue(model, mac, connect string) string {
	if n.kind == "dvs" {
		return fmt.Sprintf("%s=%s,peer_device_type=dvs,peer_device_id=%s,bridgename=%s,connect=%s,dhcp_reply_flag=0,dhcp6_reply_flag=0,qos_enable=0",
			model, mac, n.evsID, n.evsName, connect)
	}
	return fmt.Sprintf("%s=%s,peer_device_id=%s,bridgename=%s,peer_vlan_group_id=%s,peer_device_type=evs,connect=%s,dhcp_reply_flag=0,dhcp6_reply_flag=0,qos_enable=0",
		model, mac, n.evsID, n.evsName, n.groupID, connect)
}

// pickNetwork resolves "Edge" or "Edge/VLAN group" to the ids HCI wants.
func (c *Client) pickNetwork(want string) (*network, error) {
	var ev struct {
		List []struct{ ID, Name string } `json:"evswitches"`
	}
	if err := c.call("GET", pathEdges, nil, &ev); err != nil {
		return nil, fmt.Errorf("listing virtual switches: %w", err)
	}
	var vg struct {
		List []struct {
			ID      string   `json:"id"`
			Name    string   `json:"name"`
			EvsID   string   `json:"evs_id"`
			Default looseInt `json:"default"`
		} `json:"vlan_groups"`
	}
	if err := c.call("GET", pathGroups, nil, &vg); err != nil {
		return nil, fmt.Errorf("listing port groups: %w", err)
	}
	edge, group := want, ""
	if i := strings.Index(want, "/"); i >= 0 {
		edge, group = want[:i], want[i+1:]
	}
	var names []string
	for _, e := range ev.List {
		names = append(names, e.Name)
		if !strings.EqualFold(e.Name, edge) && e.ID != edge {
			continue
		}
		n := &network{kind: "evs", evsID: e.ID, evsName: e.Name}
		var groups []string
		for _, g := range vg.List {
			if g.EvsID != e.ID {
				continue
			}
			groups = append(groups, g.Name)
			if (group == "" && g.Default == 1) || (group != "" && strings.EqualFold(g.Name, group)) {
				n.groupID = g.ID
			}
		}
		if n.groupID == "" {
			return nil, fmt.Errorf("port group %q not found on switch %s (available: %s)", group, e.Name, strings.Join(groups, ", "))
		}
		return n, nil
	}
	// Not an edge: a virtual switch.
	if group == "" {
		n, labels, err := c.pickSwitch(want)
		if err != nil {
			return nil, err
		}
		if n != nil {
			return n, nil
		}
		if len(labels) > 12 {
			labels = append(labels[:12], fmt.Sprintf("and %d more", len(labels)-12))
		}
		sort.Strings(names)
		return nil, fmt.Errorf("network %q not found. Edges: %s. Virtual switches: %s", want, strings.Join(names, ", "), strings.Join(labels, ", "))
	}
	sort.Strings(names)
	return nil, fmt.Errorf("edge %q not found (available: %s). Use \"Edge\", \"Edge/port group\" or the name of a virtual switch", edge, strings.Join(names, ", "))
}

// findISO returns the CD drive value for an ISO in the library that the VM's
// datastore may use. A name a person typed (an image named in the
// destination) is matched in any letter case. The manager's own boot
// image (own) only by the exact file name it is uploaded under, and, when
// HCI's list gives a size for that file, only with the image's size: a
// file of that name and another size is someone else's, and no new VM
// boots from it (errNotOwnISO).
func (c *Client) findISO(storageID, name string, own bool, size int64) (string, error) {
	var stores []struct {
		Access looseInt `json:"access"`
		Store  string   `json:"store_name"`
		ISOs   []struct {
			Name string          `json:"name"`
			Path string          `json:"path"`
			Size json.RawMessage `json:"size"`
		} `json:"isos"`
	}
	if err := c.call("GET", pathImages, url.Values{"vm_storeid": {storageID}}, &stores); err != nil {
		return "", fmt.Errorf("listing ISO images: %w", err)
	}
	elsewhere := ""
	for _, s := range stores {
		for _, iso := range s.ISOs {
			if own && iso.Name != name || !own && !strings.EqualFold(iso.Name, name) {
				continue
			}
			if own {
				if listed, ok := listedSize(iso.Size); ok && !sameSize(listed, size) {
					return "", &errNotOwnISO{name: iso.Name, store: s.Store, listed: listed, size: size}
				}
			}
			if i := strings.Index(iso.Path, "/"); i > 0 && s.Access == 1 {
				return iso.Path[:i] + ":" + iso.Path[i+1:] + ",media=cdrom", nil
			}
			elsewhere = s.Store
		}
	}
	if elsewhere != "" {
		return "", fmt.Errorf("the ISO %q is on %s, which VMs on the chosen datastore cannot use; upload it to the VM's datastore", name, elsewhere)
	}
	return "", errNoISO
}

// errNotOwnISO: a file with the boot image's name and another size.
type errNotOwnISO struct {
	name, store  string
	listed, size int64
}

func (e *errNotOwnISO) Error() string {
	where := "the new VM's datastore"
	if e.store != "" {
		where = "datastore " + e.store
	}
	return fmt.Sprintf("the iso folder of %s holds a file named %s whose size HCI lists as %d, which is not the manager's boot image (%d bytes): no new VM boots from it. Delete or rename that file in HCI, then try again: the manager uploads its own",
		where, e.name, e.listed, e.size)
}

// listedSize reads the size HCI's image list gives for a file, a number or
// a number in a string; ok is false when it gives none that can be read.
func listedSize(raw json.RawMessage) (int64, bool) {
	t := strings.TrimSpace(strings.Trim(strings.TrimSpace(string(raw)), `"`))
	if t == "" || t == "null" {
		return 0, false
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	return int64(f), true
}

// sameSize: a size HCI lists is size in bytes, or in whole KB or MB
// (rounded either way): the units its pages give files in.
func sameSize(listed, size int64) bool {
	if listed == size {
		return true
	}
	for _, unit := range []int64{1 << 10, 1 << 20} {
		if listed == size/unit || listed == (size+unit-1)/unit {
			return true
		}
	}
	return false
}

var errNoISO = errors.New("not in the HCI image list")

// alreadyThere recognises HCI's answer for a file that exists at the
// destination ("file already exists at destination location. Please rename").
func alreadyThere(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "already exist") || strings.Contains(m, "已存在")
}

// hciWrapped matches the envelope HCI puts around some messages:
// "\x011151msg1120<the text>domain04perlproduct03HCI".
var hciWrapped = regexp.MustCompile(`^[\x00-\x1f]?\d*msg\d*?(\D.*?)domain\d+\w*product\d+\w*$`)

// plainMessage strips that envelope and any control characters, so an error
// shown to a person is the sentence HCI meant.
func plainMessage(s string) string {
	s = strings.TrimSpace(s)
	if m := hciWrapped.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 {
			return -1
		}
		return r
	}, s))
}

// UploadISO puts an image into the iso folder of a datastore, the way the
// HCI console's own "Upload Image File" page does: announce it, send it as
// one multipart form, wait for HCI to move it into place, tidy up.
func (c *Client) UploadISO(st *storage, name string, data []byte) error {
	_, err := c.uploadImage(st, &dest.Image{Name: name, Size: int64(len(data)),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }}, nil)
	return err
}

// uploadImage uploads img unless HCI already has a file of that name on
// the datastore (already=true; the image is then never opened: it is about
// 200 MB). progress, if set, is called with the bytes sent so far.
func (c *Client) uploadImage(st *storage, img *dest.Image, progress func(sent, total int64)) (already bool, err error) {
	// HCI addresses the folder by the datastore's ID; its console only
	// shows the name. (With the name HCI answers "no node can access the
	// target location".)
	dir := "/" + st.ID + "/iso/"
	name := img.Name
	sp := c.tr.Step("provision.upload-image", trace.F{"datastore": st.Name, "image": name, "bytes": img.Size})
	err = func() error {
		if err := c.call("POST", "/vapi/extjs/cluster/restore/upload_init", url.Values{
			"storage": {st.ID}, "fpath": {dir + name}, "fsize": {strconv.FormatInt(img.Size, 10)}}, nil); err != nil {
			if alreadyThere(err) {
				// The name carries a hash of the content, so a file of that
				// name is this very image: nothing to send.
				sp.Set("already_there", true)
				already = true
				return nil
			}
			return fmt.Errorf("HCI refused the upload of %s to %s: %v", name, st.Name, err)
		}
		defer c.call("POST", "/vapi/json/cluster/restore/upload_finish", nil, nil)
		data, err := img.Open()
		if err != nil {
			return fmt.Errorf("the manager's boot image is not available: %v", err)
		}
		defer data.Close()
		// One multipart part named "filename", streamed with a known length.
		var head bytes.Buffer
		mw := multipart.NewWriter(&head)
		if _, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="filename"; filename="` + strings.NewReplacer(`"`, "", "\\", "").Replace(name) + `"`},
			"Content-Type":        {"application/octet-stream"}}); err != nil {
			return err
		}
		tail := "\r\n--" + mw.Boundary() + "--\r\n"
		q := url.Values{"value": {strconv.FormatInt(time.Now().UnixNano()/1e6, 10)}, "path": {dir}, "bSkip": {"1"}}
		var body io.Reader = io.LimitReader(data, img.Size)
		if progress != nil {
			body = &countReader{r: body, total: img.Size, fn: progress}
		}
		req, err := http.NewRequest("POST", c.base+"/vapi/htmljs/cluster/restore/upload?"+q.Encode(),
			io.MultiReader(bytes.NewReader(head.Bytes()), body, strings.NewReader(tail)))
		if err != nil {
			return err
		}
		req.ContentLength = int64(head.Len()) + img.Size + int64(len(tail))
		req.Header.Set("Content-Type", mw.FormDataContentType())
		if c.csrf != "" {
			req.Header.Set("CSRFPreventionToken", c.csrf)
		}
		hc := *c.hc
		hc.Timeout = 2 * time.Hour // the client's usual timeout is for API calls, not for a 200 MB body
		resp, err := hc.Do(req)
		if err != nil {
			return fmt.Errorf("uploading %s: %v", name, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		// The answer is JSON, sometimes wrapped in HTML for the console's
		// hidden frame: take what is between the first { and the last }.
		js := string(b)
		if i, j := strings.Index(js, "{"), strings.LastIndex(js, "}"); i >= 0 && j > i {
			js = js[i : j+1]
		}
		var rp reply
		if json.Unmarshal([]byte(js), &rp) != nil {
			return fmt.Errorf("uploading %s: HCI answered with something unexpected (HTTP %d)", name, resp.StatusCode)
		}
		if !rp.ok() {
			return fmt.Errorf("HCI rejected the upload of %s: %s", name, plainMessage(rp.Message))
		}
		// HCI may answer with a task that moves the file into the datastore.
		var upid string
		if json.Unmarshal(rp.Data, &upid) == nil && strings.HasPrefix(upid, "UPID") {
			sp.Set("upid", upid)
			if err := c.task(upid, 30*time.Minute); err != nil {
				return fmt.Errorf("HCI could not store %s: %v", name, err)
			}
		}
		return nil
	}()
	return already, sp.End(err)
}

// countReader reports how much of an upload body was read.
type countReader struct {
	r     io.Reader
	n     int64
	total int64
	fn    func(sent, total int64)
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	c.fn(c.n, c.total)
	return n, err
}

// ImageResult says what preparing the boot image on a datastore found.
type ImageResult struct {
	Name      string `json:"name"`
	Datastore string `json:"datastore"`
	// State: listed (in HCI's image list), present (HCI has the file, its
	// list has not caught up yet), uploaded (sent now), named (an image
	// named in the destination's settings, which hcimig never uploads).
	State string `json:"state"`
}

// siteImage returns the image new VMs boot from: the manager's own (auto)
// or one named in the destination's settings.
func (d *driver) siteImage() (img *dest.Image, auto bool, err error) {
	name := d.p["iso"]
	if site := dest.SiteImage(); name == "" && site != nil {
		img, err := site()
		if err != nil {
			return nil, true, fmt.Errorf("the manager's boot image is not available: %v", err)
		}
		return img.For(d.p), true, nil
	}
	if name == "" {
		name = "hcimig-site.iso"
	}
	return &dest.Image{Name: name}, false, nil
}

// isoRef returns the CD drive value for the boot image. An image that was
// copied into the datastore's iso folder from the HCI backend is not in the
// console's list until it is refreshed there, but HCI accepts it by path;
// iso_unlisted=1 allows that.
//
// With no image named in the destination's settings (the normal case) the
// manager's own boot image is used and uploaded when HCI does not have it:
// nobody has to copy an ISO anywhere. upload=false only looks.
func (d *driver) isoRef(c *Client, st *storage, upload bool) (string, error) {
	ref, _, err := d.ensureImage(c, st, upload, nil)
	return ref, err
}

// newVMsISO is isoRef for a new VM, which says when it has to wait for an
// upload (dest.VMSpec.ImageUp).
func (d *driver) newVMsISO(c *Client, st *storage, upload bool, up func(percent int)) (string, error) {
	if up == nil {
		return d.isoRef(c, st, upload)
	}
	last := -1
	ref, _, err := d.ensureImage(c, st, upload, func(sent, total int64) {
		p := 0
		if total > 0 {
			p = int(sent * 100 / total)
		}
		if p != last {
			last = p
			up(p)
		}
	})
	if last >= 0 {
		up(-1)
	}
	return ref, err
}

// ensureImage is isoRef that also says what it found or did. Uploads of
// the same image to the same datastore are done one at a time: a VM
// created while the image is being prepared waits for that upload instead
// of starting a second one.
func (d *driver) ensureImage(c *Client, st *storage, upload bool, progress func(sent, total int64)) (string, *ImageResult, error) {
	img, auto, err := d.siteImage()
	if err != nil {
		return "", nil, err
	}
	name := img.Name
	res := &ImageResult{Name: name, Datastore: st.Name}
	byPath := st.ID + ":iso/" + name + ",media=cdrom"
	var size int64
	if auto {
		size = img.Size
	}
	ref, err := c.findISO(st.ID, name, auto, size)
	if _, other := err.(*errNotOwnISO); other {
		return "", res, err
	}
	if err != errNoISO {
		res.State = "listed"
		if !auto {
			res.State = "named"
		}
		return ref, res, err
	}
	if d.p["iso_unlisted"] == "1" || uploaded.has(c.base, st.ID, name) {
		res.State = "present"
		return byPath, res, nil
	}
	if !auto {
		return "", res, fmt.Errorf("the ISO %q is not in the HCI image library. Remove the image name from this destination and hcimig uploads its own, or upload that file in HCI: Compute > New > Create VM > CD/DVD > Browse > Upload ISO Image", name)
	}
	if !upload {
		res.State = "missing"
		return byPath, res, nil // it is uploaded when the destination is checked or the first VM is created
	}
	if progress != nil {
		progress(0, size) // also of another caller's upload, which is waited for
	}
	unlock := uploadLock(c.base, st.ID, name)
	defer unlock()
	if uploaded.has(c.base, st.ID, name) { // another caller uploaded it meanwhile
		res.State = "present"
		return byPath, res, nil
	}
	already, err := c.uploadImage(st, img, progress)
	if err != nil {
		return "", res, err
	}
	res.State = "uploaded"
	if already {
		res.State = "present"
	}
	uploaded.add(c.base, st.ID, name)
	// HCI's image list is refreshed lazily; the path works at once.
	return byPath, res, nil
}

// PrepareImage makes sure the boot image of new VMs is on the destination's
// datastore, uploading it if HCI does not have it. The manager calls it in
// the background when a destination is saved or checked, so creating the
// first VM does not wait minutes for the upload.
func (d *driver) PrepareImage(progress func(sent, total int64)) (*ImageResult, error) {
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	c = c.sharing(askonce.Room) // the check has often just read the lists
	st, err := c.pickStorage(d.p["storage"])
	if err != nil {
		return nil, err
	}
	_, res, err := d.ensureImage(c, st, true, progress)
	return res, err
}

var uploadLocks sync.Map // key -> *sync.Mutex

func uploadLock(k ...string) func() {
	mu, _ := uploadLocks.LoadOrStore(strings.Join(k, "|"), &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// uploaded remembers, for this process, which images this driver put on
// which datastore: HCI lists a new image only after a while, and a driver
// object lives for one operation.
type uploadSet struct {
	mu sync.Mutex
	m  map[string]bool
}

func (u *uploadSet) has(k ...string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.m[strings.Join(k, "|")]
}

func (u *uploadSet) add(k ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.m == nil {
		u.m = map[string]bool{}
	}
	u.m[strings.Join(k, "|")] = true
}

var uploaded uploadSet

func (c *Client) macs(n int) ([]string, error) {
	var s string
	if err := c.call("GET", "/vapi/extjs/cluster/gen_mac_addr", url.Values{"mac_count": {fmt.Sprint(n)}}, &s); err != nil {
		return nil, err
	}
	m := strings.Split(s, ",")
	if len(m) < n {
		return nil, errors.New("HCI did not return enough MAC addresses")
	}
	return m, nil
}

// ---------------------------------------------------------------------------
// VM operations

// Config is a VM configuration as HCI returns it.
type Config map[string]interface{}

// The display adapter of a VM ("graphic_type"). A UEFI VM gets Standard VGA:
// with the Cirrus adapter HCI's UEFI firmware leaves no usable memory below
// 1 MB (lab, HCI 6.12.0, 2026-12-06, the owner's hint). Seen with Cirrus:
// the boot image's kernel does not start on one core ("No sub-1M memory is
// available for the trampoline"), and a migrated Debian 12 never starts
// (its GRUB 2.06: "cannot allocate real mode pages", with one core and with
// two). The same VM with Standard VGA and nothing else changed: the system
// reached its login with two cores and with one, and the boot image started
// on one core. A BIOS VM keeps Cirrus: every old system has a driver for it
// and every BIOS run on the lab was made with it.
const (
	displayBIOS = "cirrus"
	displayUEFI = "std"
)

func displayFor(uefi bool) string {
	if uefi {
		return displayUEFI
	}
	return displayBIOS
}

// uefiDisplay: the edit that gives a UEFI VM made with Cirrus (by hcimig
// before 2026-12-06, or by hand) the Standard VGA adapter, or nil. A display
// type somebody chose that is neither is left alone.
func uefiDisplay(cfg Config) map[string]string {
	if cfg == nil || !cfg.UEFI() {
		return nil
	}
	if s, _ := scalar(cfg["graphic_type"]); s == displayBIOS {
		return map[string]string{"graphic_type": displayUEFI}
	}
	return nil
}

// UEFI says whether the VM has UEFI firmware. HCI reports that as a firmware
// image ("biosfile"), not as the uefi_bios it takes when a VM is created or
// edited.
func (cfg Config) UEFI() bool {
	if s, _ := scalar(cfg["uefi_bios"]); s == "1" {
		return true
	}
	s, _ := cfg["biosfile"].(string)
	return s != ""
}

// Status returns stopped, running, ...
func (c *Client) Status(vmid string) (string, error) {
	var s struct {
		Status string `json:"status"`
		Tmp    string `json:"tmp_status"`
		Node   string `json:"running_node"`
	}
	err := c.call("GET", "/vapi/json/cluster/vm/"+vmid+"/vm_status", nil, &s)
	if s.Tmp != "" {
		return s.Status + "/" + s.Tmp, err
	}
	if err == nil {
		c.sawPower(vmid, s.Status, s.Node)
	}
	return s.Status, err
}

// waitStatus waits until HCI shows the VM as want. The time in which HCI
// does not answer is not the VM's: it is not counted, for up to outageWait.
func (c *Client) waitStatus(vmid, want string, timeout time.Duration) error {
	c = c.once()
	deadline, away, back := time.Now().Add(timeout), time.Duration(0), false
	for {
		asked := time.Now()
		s, err := c.Status(vmid)
		if away > 0 && !silent(err) && !back {
			back = true
			c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI answers again after %s", away.Round(time.Second)), nil)
		}
		if err == nil && s == want {
			return nil
		}
		if time.Now().After(deadline) || errors.As(err, new(*SignInRefused)) {
			if err != nil {
				return fmt.Errorf("HCI does not say whether the VM is %s: %w", want, err)
			}
			return &notYet{s, want, timeout}
		}
		time.Sleep(askonce.Pause(statusPoll, time.Since(asked)))
		if silent(err) && away < outageWait {
			if away == 0 || back {
				back = false
				c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI does not answer (%v): asked again for up to %s", err, outageWait), nil)
			}
			d := time.Since(asked)
			away, deadline = away+d, deadline.Add(d)
		}
	}
}

// The fields the console sends when it saves a VM. HCI rejects an edit that
// does not carry the complete set together with the current version and
// digest, so an edit is always: read, change, send everything back.
var editKeys = strings.Fields(`invtsc balloon_memory schedopt ostype host_gpu onboot use_uuid name timing_sync_vm_clock_enable
 boot use_vnet real_use_vchannel enable_network_affinity real_use_vnet abnormal_recovery numa version cores encrypted logo uefi_bios
 cpu_exclusive mouse_type cfgstorage real_use_vblk lifespan vmtype use_vblk os_installed cpu no_kvm_clock bootdisk memory disable_ple
 cpuunits graphic_type create_time kvm ha_enable file_filter vtool_installed hugepage sockets is_poly sandbox use_vhost_user_block
 hotplug l3_cache_enable cpu_reserve host shutdown_time tpm_enabled uuid digest`)

var diskSubKeys = map[string]bool{"format": true, "cache": true, "preallocate": true, "size": true, "forecast": true, "cache_size": true,
	"storagename": true, "unmap": true, "permanent": true, "application_type": true, "media": true}

// diskBack is a disk's line as an edit sends it back: its file and its
// settings, without what HCI only tells about the disk.
//
// all: with the settings that HCI's own console does not send, which more
// names. SCP writes "aio=native" (its "Async IO Mode") with every edit of a
// VM, and an edit that left it out took it away from a customer's VM without
// a word (the lab, 2026-12-25). HCI writes a disk's settings first and, from
// "id=" on, what its record of the disk says; of a line without "id=" only
// the settings known here are taken.
func diskBack(s string, all bool) (line string, more []string) {
	parts := strings.Split(s, ",")
	keep := parts[:1:1]
	settings := strings.Contains(s, ",id=")
	for _, p := range parts[1:] {
		k := strings.SplitN(p, "=", 2)[0]
		settings = settings && k != "id"
		switch {
		case diskSubKeys[k]:
			keep = append(keep, p)
		case all && (k == "aio" || settings && !lineOwn[k]):
			keep, more = append(keep, p), append(more, p)
		}
	}
	return strings.Join(keep, ","), more
}

func isSlot(k, prefix string) bool {
	if !strings.HasPrefix(k, prefix) || len(k) == len(prefix) {
		return false
	}
	for _, r := range k[len(prefix):] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func scalar(v interface{}) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x)), true
		}
		return fmt.Sprint(x), true
	case bool:
		if x {
			return "1", true
		}
		return "0", true
	}
	return "", false
}

// edit applies changes to a VM configuration. An edit whose answer is lost
// is looked for in the VM's settings, and sent again only when they do not
// show it (the same edit twice does no harm: it carries the digest of the
// settings it was made from, and HCI refuses one that is out of date).
func (c *Client) edit(vmid string, changes map[string]string) error {
	c = c.patiently()
	before := c.recalls(vmid)
	cfg, err := c.config(vmid)
	if err != nil {
		return err
	}
	wasUEFI := cfg.UEFI()
	for try := 1; ; try++ {
		c.learn(vmid, nil)
		err := c.editOnce(vmid, cfg, wasUEFI, changes)
		if err == nil {
			break
		}
		if before && refused(err) {
			before = false
			if now, other := c.changedSince(vmid, cfg); other {
				cfg, wasUEFI, try = now, now.UEFI(), 0
				continue
			}
		}
		if refused(err) && try == 1 || errors.As(err, new(*SignInRefused)) {
			return err
		}
		look := func() (bool, error) {
			now, e := c.configNow(vmid)
			if e != nil {
				return false, e
			}
			cfg = now
			yes, sure := shows(now, changes)
			return yes && sure, nil
		}
		there, e := happened(err, look)
		if there {
			c.foundDone("the change of VM "+vmid, err)
			break
		}
		if e != nil || refused(err) || try == orderTries {
			return ended(err, e, try)
		}
	}
	// The firmware must be what it was (or what was asked for): a guest
	// installed for UEFI does not start under BIOS, and the other way round.
	// Looked at again because another HCI version may take it differently.
	want := wasUEFI
	if v, ok := changes["uefi_bios"]; ok {
		want = v == "1"
	}
	after, err := c.configNow(vmid)
	if err != nil {
		return fmt.Errorf("the change was made, but the VM's settings could not be read back to check its firmware: %w", err)
	}
	if yes, sure := shows(after, changes); sure && !yes {
		c.learn(vmid, nil) // whoever looks for the change asks HCI again
	}
	if after.UEFI() != want {
		name := func(u bool) string {
			if u {
				return "UEFI"
			}
			return "BIOS"
		}
		return fmt.Errorf("after the change HCI reports the VM's firmware as %s, but it must be %s: the guest will not start this way. Set BIOS Type to %s in the VM's settings on HCI (Other Hardware), then start the VM", name(after.UEFI()), name(want), name(want))
	}
	return nil
}

// editOnce makes one edit from cfg and waits for its task. HCI may refuse to
// take a setting back that its console never sends: then the edit is made as
// the console makes it, and the record names what was left out.
func (c *Client) editOnce(vmid string, cfg Config, wasUEFI bool, changes map[string]string) error {
	more, err := c.sendEdit(vmid, cfg, wasUEFI, changes, true)
	if len(more) == 0 || !refused(err) {
		return err
	}
	now, e := c.configNow(vmid)
	if e != nil || fmt.Sprint(now["digest"]) != fmt.Sprint(cfg["digest"]) {
		return err // somebody else changed the VM meanwhile, which HCI refuses too
	}
	if _, e := c.sendEdit(vmid, now, wasUEFI, changes, false); e != nil {
		return e
	}
	c.tr.Event(trace.Info, "api.hci", fmt.Sprintf("HCI did not take back %s (%v): VM %s was changed without", strings.Join(more, ", "), err, vmid), trace.F{"vmid": vmid, "left_out": more})
	return nil
}

// sendEdit sends the edit; more are the settings of disks in it that HCI's
// console does not send (all: see diskBack).
func (c *Client) sendEdit(vmid string, cfg Config, wasUEFI bool, changes map[string]string, all bool) (more []string, err error) {
	f := url.Values{}
	for _, k := range editKeys {
		if s, ok := scalar(cfg[k]); ok {
			f.Set(k, s)
		}
	}
	if cfg.disksOn() == onVirtIO && f.Get("use_vblk") == "no" {
		f.Set("use_vblk", "yes") // the "no" that HCI shows would move them to IDE
	}
	// A UEFI VM is reported without uefi_bios, and an edit without it turned
	// the VM into a BIOS one: the first UEFI guest cut over on the lab came
	// up in SeaBIOS and could not start (2026-12-03).
	if wasUEFI {
		f.Set("uefi_bios", "1")
	}
	policyID := ""
	if sp, ok := cfg["storage_policy"].(map[string]interface{}); ok {
		policyID, _ = sp["id"].(string)
		f.Set("storage_policy", policyID)
	}
	dp, files := map[string]string{}, map[string]interface{}{}
	if df, ok := cfg["disks_filename"].(map[string]interface{}); ok {
		files = df
	}
	for k, v := range cfg {
		s, ok := v.(string)
		if !ok {
			continue
		}
		switch {
		case isSlot(k, "ide") || isSlot(k, "scsi") || isSlot(k, "virtio") || isSlot(k, "sata"):
			line, extra := diskBack(s, all)
			f.Set(k, line)
			if _, set := changes[k]; !set {
				for _, p := range extra {
					more = append(more, p+" of disk "+k)
				}
			}
			if !strings.Contains(s, "media=cdrom") && policyID != "" {
				// The disk's own policy: it need not be the VM's.
				dp[k] = policyID
				if _, _, own := lineParts(s); own["storage_policy_id"] != "" {
					dp[k] = own["storage_policy_id"]
				}
			}
		case isSlot(k, "net"):
			f.Set(k, s)
			mac := ""
			if i := strings.Index(s, "="); i >= 0 {
				mac = strings.SplitN(s[i+1:], ",", 2)[0]
			}
			f.Set("ip_"+k, k+"="+mac+",ip=,mask=,gateway=,dns1=,dns2=")
			f.Set("ip6_"+k, k+"="+mac+",ipv6=,prefixlen=,gateway=,dns1=,dns2=")
		}
	}
	if len(dp) > 0 {
		b, _ := json.Marshal(dp)
		f.Set("disk_policies", string(b))
	}
	if len(files) > 0 {
		b, _ := json.Marshal(files)
		f.Set("disks_filename", string(b))
	}
	for k, v := range map[string]string{"set_net": "0", "splash_time": "0", "keyboard": "global", "osname": "", "set_hostname": "0"} {
		f.Set(k, v)
	}
	for k, v := range changes {
		if f.Set(k, v); v == "" && isSlot(k, "net") { // the card goes: it is left out
			f.Del(k)
			f.Del("ip_" + k)
			f.Del("ip6_" + k)
		}
	}
	sort.Strings(more)
	pf := describeParams(f)
	pf["vmid"], pf["changed"] = vmid, describeParams(func() url.Values {
		v := url.Values{}
		for k, x := range changes {
			v.Set(k, x)
		}
		return v
	}())
	c.tr.Event(trace.Debug, "api.hci", "editing VM "+vmid, pf)
	var upid string
	if err := c.call("PUT", "/vapi/extjs/cluster/vm/"+vmid+"/edit", f, &upid); err != nil {
		return more, err
	}
	return more, c.task(upid, 5*time.Minute)
}

// Delete removes a VM and its disks for good: HCI keeps nothing of it. For
// a VM that never held a copy (a half-made VM, the deep check's test VM).
func (c *Client) Delete(vmid string) error { return c.remove(vmid, "0") }

// Recycle deletes a VM the way HCI's own Delete button does: the VM and
// its disks go to HCI's Recycle Bin, where a person can restore them until
// the bin is emptied (HCI's dialog for that button: "can be restored
// within 30 days"). Its disk space is free only when it leaves the bin.
// For a VM that may hold a copy.
func (c *Client) Recycle(vmid string) error { return c.remove(vmid, "1") }

// remove: HCI's delete call. Its "diskremain" is 1 for the Recycle Bin and
// 0 for good (seen in the console's own request and tried by hand on HCI
// 6.x: 0 left nothing to restore).
func (c *Client) remove(vmid, diskremain string) error {
	c = c.patiently()
	for try := 1; ; try++ {
		var upid string
		err := c.call("POST", "/vapi/json/cluster/vm/"+vmid+"/delete", url.Values{"diskremain": {diskremain}}, &upid)
		if err == nil {
			err = c.task(upid, 5*time.Minute)
		}
		if err == nil || refused(err) && try == 1 || errors.As(err, new(*SignInRefused)) {
			return err
		}
		// Its answer was lost: a VM that HCI no longer has is deleted.
		gone, e := happened(err, func() (bool, error) { return c.gone(vmid) })
		if gone {
			c.foundDone("the order to delete VM "+vmid, err)
			return nil
		}
		if e != nil || refused(err) || try == orderTries {
			return ended(err, e, try)
		}
	}
}

// copyOSType is the guest type of a VM while the hcimig boot image runs in
// it (HCI's "Linux 3.X/2.6 Kernel (64-bit)", the type HCI gives VirtIO to).
const copyOSType = "l2664"

func ostype(os string) string {
	o := strings.ToLower(os)
	has := func(s ...string) bool {
		for _, x := range s {
			if !strings.Contains(o, x) {
				return false
			}
		}
		return true
	}
	switch {
	case has("server", "2025"):
		return "ws2564"
	case has("server", "2022"):
		return "ws2264"
	case has("server", "2019"):
		return "ws1964"
	case has("server", "2016"):
		return "ws1664"
	case has("server", "2012"):
		return "ws1264"
	case has("server", "2008"):
		return "ws0864"
	case has("server", "2003"):
		return "ws0364"
	case has("windows", "11"):
		return "win1164"
	case has("windows", "10"):
		return "win1064"
	case has("windows", "8"):
		return "win864"
	case has("windows", "7"):
		return "win764"
	case has("windows", "xp"):
		return "wxp"
	case has("vista"):
		// HCI has no type of that name: the one of the same Windows (6.0).
		return "ws0864"
	case has("windows"):
		return "ws1964"
	}
	return "l2664"
}

// ---------------------------------------------------------------------------
// dest.Driver

type driver struct {
	p  map[string]string
	c  *Client
	tl *trace.Logger
}

// SetTrace makes the driver record its steps and API calls in l.
func (d *driver) SetTrace(l *trace.Logger) {
	d.tl = l
	if d.c != nil {
		d.c.tr = l
	}
}

// New builds the driver. Parameters: url, storage, storage_policy, network
// ("Switch" or "Switch/port group"), copy_network, copy_range, copy_gateway
// (dest.CopyNet), iso (file name in the HCI image library), thumbprint. The
// login comes from the manager connection (_user/_pass, memory only) or from
// the environment variables named in user_env / pass_env.
func New(p map[string]string) (dest.Driver, error) {
	if p["url"] == "" {
		return nil, errors.New("the HCI destination needs its address (url)")
	}
	return &driver{p: p}, nil
}

func (d *driver) Manual() bool { return false }

// DisconnectsCards: BootDisk disconnects every card when asked to
// (BootOptions.Disconnect) and reads it back before it starts the VM.
func (d *driver) DisconnectsCards() bool { return true }

func (d *driver) client() (*Client, error) {
	if d.c != nil {
		return d.c, nil
	}
	user, pass := d.p["_user"], d.p["_pass"]
	if user == "" && d.p["user_env"] != "" {
		user, pass = os.Getenv(d.p["user_env"]), os.Getenv(d.p["pass_env"])
	}
	if user == "" || pass == "" {
		return nil, errors.New("no HCI login available: sign in to this HCI in the console (Destinations) first")
	}
	c, err := sharedClient(d.p["url"], user, pass, d.p["thumbprint"], d.tl)
	if err != nil {
		return nil, err
	}
	d.c = c
	return c, nil
}

type plan struct {
	st     *storage
	policy string
	net    *network
	// cards: a network of its own per card (the "networks" parameter, one
	// line per card; an empty line or a missing one: net).
	cards []*network
	// copy: the network of one more card while the VM copies (copycard.go), or nil.
	copy *network
	iso  string
}

func (d *driver) plan(spec *dest.VMSpec, upload bool) (*Client, *plan, error) {
	c, err := d.patient()
	if err != nil {
		return nil, nil, err
	}
	c, began := c.sharing(askonce.Lists), time.Now()
	p, err := d.planOn(c, spec)
	if err != nil && !silent(err) && c.oldLists("", began) {
		p, err = d.planOn(c, spec) // what was missing may be there since
	}
	if err != nil {
		return nil, nil, err
	}
	if p.iso, err = d.newVMsISO(c, p.st, upload, spec.ImageUp); err != nil {
		c.oldLists(pathImages, time.Now())
		return nil, nil, err
	}
	return c, p, nil
}

func (d *driver) planOn(c *Client, spec *dest.VMSpec) (p *plan, err error) {
	p = &plan{}
	if p.st, err = c.pickStorage(d.p["storage"]); err != nil {
		return nil, err
	}
	if why := c.oneNode(p.st); why != "" {
		return nil, errors.New(why + ". Choose a datastore that every node uses, for this machine or in its destination")
	}
	if spec.DiskBus == "ide" && len(spec.DiskMB) > ideDisks {
		return nil, fmt.Errorf("this machine has %d disks and its new VM is asked for with IDE disks (disk_bus=ide): on HCI a VM with IDE disks shows its system only %d of them (IDE has four places and the CD drive takes one). Leave disk_bus out: the disks are then VirtIO while they are copied", len(spec.DiskMB), ideDisks)
	}
	need := int64(0)
	for _, mb := range spec.DiskMB {
		need += mb << 20
	}
	if p.st.Free > 0 && float64(need) > float64(p.st.Free) {
		return nil, fmt.Errorf("datastore %s has %.0f GB free but the disks need up to %d GB", p.st.Name, float64(p.st.Free)/(1<<30), need>>30)
	}
	ps, err := c.policies(p.st.ID)
	if p.policy, err = p.st.policy(ps, err, d.p["storage_policy"]); err != nil {
		return nil, err
	}
	// Before anything is made: a system whose programs do not run on any
	// CPU model of this cluster would be copied for nothing. A model set in
	// the destination is the operator's word: the VM is made, and it is said.
	if cpu := c.cpuFor(d.p["cpu"], spec.CPULevel); cpu.From != "destination" && cpu.lacks(spec.CPULevel) {
		has := dest.CPULevelText(spec.CPULevel)
		return nil, fmt.Errorf("this system does not start on this cluster: it needs a processor with %s, and no CPU model that has it runs on every node (new VMs get %s; every node runs: %s). Choose a destination whose nodes all run a newer model. To make the VM here all the same, name a CPU model in the destination's settings (parameter cpu)",
			has, cpu.Model, strings.Join(cpu.Supported, ", "))
	}
	want := d.p["network"]
	perCard := strings.Split(d.p["networks"], "\n")
	picked := map[string]*network{}
	pick := func(name string) (*network, error) {
		if n := picked[name]; n != nil {
			return n, nil
		}
		n, err := c.pickNetwork(name)
		if err != nil {
			return nil, err
		}
		picked[name] = n
		return n, nil
	}
	needDefault := len(spec.NICs) == 0
	for i := range spec.NICs {
		name := ""
		if i < len(perCard) {
			name = strings.TrimSpace(perCard[i])
		}
		if name == "" {
			needDefault = true
			p.cards = append(p.cards, nil)
			continue
		}
		n, err := pick(name)
		if err != nil {
			return nil, fmt.Errorf("card %d: %w", i+1, err)
		}
		p.cards = append(p.cards, n)
	}
	if needDefault {
		if want == "" {
			return nil, errors.New("choose the virtual switch the new VM connects to (network: \"Switch\" or \"Switch/port group\")")
		}
		if p.net, err = pick(want); err != nil {
			return nil, err
		}
	}
	if p.copy, err = d.copyNet(c); err != nil {
		return nil, err
	}
	if len(spec.DiskMB) > 3 && spec.DiskBus == "ide" {
		return nil, fmt.Errorf("%d disks: more than 3 disks on the IDE bus has not been tested on HCI; migrate the boot disk first and add the others afterwards, or set disk_bus", len(spec.DiskMB))
	}
	return p, nil
}

// Check verifies everything Create needs, without creating anything.
func (d *driver) Check(spec *dest.VMSpec) error {
	_, _, err := d.plan(spec, false)
	return err
}

// IDEDisks: with "Support VirtIO" off a VM's system sees the disks on
// ide0, ide1 and ide3 (ide2 is the CD drive); a disk on ide4 or later is
// not shown to it (dest.IDELimiter).
func (d *driver) IDEDisks() int { return ideDisks }

const ideDisks = 3

// diskSlots returns HCI slot names: ide2 is the CD drive.
func diskSlots(n int) []string {
	var s []string
	for i := 0; len(s) < n; i++ {
		if i != 2 {
			s = append(s, fmt.Sprintf("ide%d", i))
		}
	}
	return s
}

func (d *driver) Create(spec *dest.VMSpec) (*dest.VM, error) {
	c, p, err := d.plan(spec, true)
	if err != nil {
		return nil, err
	}
	vm, err := d.createVM(c, p, spec)
	if err != nil {
		c.oldLists("", time.Now())
	} else {
		c.sawPower(vm.ID, "stopped", "") // as HCI makes it
	}
	return vm, err
}

// createVM makes the VM of spec as planned (also the test VM of the deep
// check, with p.iso an empty CD drive and p.net nil for no network card).
func (d *driver) createVM(c *Client, p *plan, spec *dest.VMSpec) (*dest.VM, error) {
	spec = dest.WithEvenCores(spec)
	netOf := func(i int) *network {
		if i < len(p.cards) && p.cards[i] != nil {
			return p.cards[i]
		}
		return p.net
	}
	cards, own := len(spec.NICs), p.copy == nil
	for i, n := range spec.NICs { // a card of its own on the network for the copies is enough
		own = own || n.Connect && *netOf(i) == *p.copy
	}
	if !own {
		cards++
	}
	var gen []string
	if cards > 0 {
		var err error
		if gen, err = c.macs(cards); err != nil {
			return nil, fmt.Errorf("generating MAC addresses: %w", err)
		}
	}
	// With UEFI at least two cores while the boot image runs
	// (dest.MinCopyCoresUEFI says why), and up to four where the cluster has
	// them to spare; BootDisk gives the system its own.
	cores, sockets := c.processors(spec)
	if cores != spec.CPUs {
		d.tl.Event(trace.Info, "provision.create", fmt.Sprintf("the new VM gets %d cores while it copies instead of the source's %d, which copies faster (with UEFI firmware and one core the boot image does not start at all). It gets %d at the switch to its own disk",
			cores, spec.CPUs, spec.CPUs), trace.F{"copy_cores": cores, "cores": spec.CPUs, "firmware": spec.Firmware})
	}
	if sockets > 1 {
		d.tl.Event(trace.Info, "provision.create", fmt.Sprintf("the new VM gets %s: they do not fit into one processor of the smallest node", dest.CoresText(cores, sockets)), trace.F{"cores": cores, "sockets": sockets})
	}
	uefi := "0"
	if spec.Firmware == "uefi" {
		uefi = "1"
	}
	// The CPU model: the cluster's own, never an assumed one (vcpu.go).
	cpu := c.cpuFor(d.p["cpu"], spec.CPULevel)
	if silent(cpu.Err) {
		return nil, fmt.Errorf("asking which CPU models the cluster runs: %w", cpu.Err)
	}
	if cpu.From == "newer" {
		c.tr.Event(trace.Info, "provision.create", fmt.Sprintf("CPU model of the new VM: %s, %s", cpu.Model, cpu.why()), trace.F{"cpu": cpu.Model, "cluster_cpu": cpu.Cluster})
	} else if cpu.lacks(spec.CPULevel) {
		c.tr.Event(trace.Warn, "provision.create", fmt.Sprintf("CPU model of the new VM: %s, %s. This system needs %s, which it does not have: it will not start on it. Set a newer model in the destination's settings (parameter cpu) and make the new VM again", cpu.Model, cpu.why(), dest.CPULevelText(spec.CPULevel)), trace.F{"cpu": cpu.Model})
	}
	f := url.Values{}
	for k, v := range map[string]string{
		"name": spec.Name, "ostype": ostype(spec.OS), "cores": fmt.Sprint(cores / sockets), "sockets": fmt.Sprint(sockets), "memory": fmt.Sprint(spec.MemoryMB),
		"boot": "dc", "bootdisk": "ide0", "uefi_bios": uefi, "cfgstorage": p.st.ID, "cpu": cpu.Model, "graphic_type": displayFor(uefi == "1"),
		// use_vblk ("Support VirtIO") is set below from the spec: on while
		// the boot image copies, decided again for the migrated system at
		// cutover (BootDisk), as the network cards' model is.
		"use_vblk": "no", "use_vhost_user_block": "0",
		"schedopt": "0", "host_gpu": "0", "abnormal_recovery": "1", "onboot": "0", "logo": "0", "invtsc": "0", "numa": "1", "cpu_exclusive": "0",
		"cpu_reserve": "0", "hugepage": "0", "hotplug": "3", "set_net": "0", "mouse_type": "usb", "splash_time": "0", "ha_enable": "1",
		"lifespan": "-1", "use_uuid": "1", "encrypted": "0", "sandbox": "0", "enable_network_affinity": "0", "timing_sync_vm_clock_enable": "0",
		"tpm_enabled": "0", "balloon_memory": "1", "file_filter": "0", "disable_ple": "0", "no_kvm_clock": "0", "l3_cache_enable": "0",
		"ide2": p.iso,
		// Run Location <Auto>: HCI chooses the node (the owner's decision;
		// the value HCI itself stores for a VM created without a node).
		"host": "cluster",
	} {
		f.Set(k, v)
	}
	if spec.TPM {
		// "Enable TPM 2.0": the source has a TPM (or the job asks for
		// one). The lab HCI took it on a UEFI and on a BIOS VM. Every edit
		// sends it back as read (editKeys), so it stays.
		f.Set("tpm_enabled", "1")
	}
	if spec.DiskBus != "ide" {
		// HCI keeps the slot names (ide0, ...) and presents the disks as
		// VirtIO. An emulated IDE disk manages 15-20 MB/s on HCI.
		// HCI offers VirtIO to a Windows guest type only once vmTools is
		// installed in it (seen on 6.12: the switch is greyed out). What
		// runs in the VM during the copy is the Linux boot image, so the VM
		// is created as a Linux VM; BootDisk gives it its real guest type.
		f.Set("use_vblk", "yes")
		f.Set("ostype", copyOSType)
	}
	// How each disk's space is given out: dynamic (metadata preallocated, the
	// console's default) up to the size where only thin is left (dest.DynamicEndsGB),
	// unless the destination says one for all.
	setDisks := func(above int64) (thin []string) {
		for i, slot := range diskSlots(len(spec.DiskMB)) {
			gb, prealloc := (spec.DiskMB[i]+1023)/1024, d.p["preallocate"]
			if prealloc == "" {
				if prealloc = "metadata"; gb > above {
					prealloc = "off"
					thin = append(thin, fmt.Sprintf("disk %d (%s)", i+1, dest.SizeText(gb)))
				}
			}
			f.Set(slot, fmt.Sprintf("%s:%d,format=qcow2,cache=directsync,preallocate=%s,forecast=disable,cache_size=256,unmap=off", p.st.ID, gb, prealloc))
		}
		return thin
	}
	thin := setDisks(dest.DynamicEndsGB)
	if len(thin) > 0 {
		d.tl.Event(trace.Info, "provision.create", fmt.Sprintf("%s: thin, because the platform's dynamic allocation ends below that size", strings.Join(thin, ", ")), trace.F{"thin": len(thin)})
	}
	dp := map[string]string{}
	if p.policy != "" {
		for _, slot := range diskSlots(len(spec.DiskMB)) {
			dp[slot] = p.policy
		}
	}
	if p.policy != "" {
		b, _ := json.Marshal(dp)
		f.Set("disk_policies", string(b))
		f.Set("storage_policy", p.policy)
	}
	vm := &dest.VM{Name: spec.Name, Cores: cores / sockets, Sockets: sockets}
	for i, n := range spec.NICs {
		// Always an address of its own while the boot image copies: a
		// source's address (NICSpec.MAC) is given at the switch to the VM's
		// own disk (BootDisk), when this VM is powered off, so the source
		// and the new VM are never on a network with one address.
		mac := gen[i]
		model := n.Model
		if model == "" {
			model = dest.CopyNICModel
		}
		connect := "on"
		if !n.Connect {
			connect = "off"
		}
		for k, v := range newCard(fmt.Sprintf("net%d", i), netOf(i), model, mac, connect) {
			f.Set(k, v)
		}
		vm.MACs = append(vm.MACs, strings.ToLower(mac))
	}
	if !own {
		mac := gen[cards-1]
		for k, v := range newCard(fmt.Sprintf("net%d", cards-1), p.copy, dest.CopyNICModel, mac, "on") {
			f.Set(k, v)
		}
		vm.CopyMAC = strings.ToLower(mac)
	}
	pf := describeParams(f)
	pf["cpu_from"] = cpu.From // destination | cluster | nodes | fallback (vcpu.go)
	c.tr.Event(trace.Debug, "api.hci", "creating VM "+spec.Name, pf)
	asked := func() {
		if spec.Asked != nil {
			spec.Asked(*vm)
		}
	}
	asked() // by its addresses it is found again when the answer is lost
	upid, err := c.orderVM(vm, f, spec.DiskMB, asked)
	// again: HCI said no and has nothing of the VM: it is asked for once
	// more, without what its no may be about.
	again := func(why string) {
		d.tl.Event(trace.Info, "provision.create", fmt.Sprintf("HCI did not take the new VM (%v): asked once more, %s", err, why), trace.F{"error": err.Error()})
		vm.ID, vm.Task = "", ""
		asked()
		upid, err = c.orderVM(vm, f, spec.DiskMB, asked)
	}
	// nothing: HCI said no and has nothing of the VM. Not when the answer to the
	// order was lost and its no is to the question what became of it.
	nothing := func() bool {
		if !refused(err) || errors.Is(err, dest.ErrNoAnswer) {
			return false
		}
		gone := vm.ID == ""
		if !gone {
			gone, _ = c.gone(vm.ID)
		}
		return gone
	}
	if nothing() {
		if more := setDisks(dest.DynamicSureGB); len(more) > len(thin) {
			again("with " + strings.Join(more, ", ") + " thin instead of dynamic: the platform's manual ends dynamic allocation at 8 TB")
		}
	}
	if own := dest.CopyCores(spec); nothing() && cores > own {
		// A limit of the platform, or its licence.
		f.Set("cores", fmt.Sprint(own))
		f.Set("sockets", "1")
		vm.Cores, vm.Sockets = own, 1
		again(fmt.Sprintf("with %d cores instead of %d", own, cores))
	}
	switch {
	case vm.ID == "" && spec.TPM && nothing():
		// An HCI without a virtual TPM may refuse the field: say so.
		return nil, fmt.Errorf("%w (the VM was asked with a TPM 2.0, because the source has one or the machine's setting asks for it: an HCI version without a virtual TPM refuses that. Set \"TPM 2.0 on the new VM\" to off for this machine and try again)", err)
	case err != nil && vm.ID == "" && !errors.Is(err, dest.ErrNoAnswer), nothing():
		return nil, err
	case err != nil:
		// Said once: the caller (the manager) says that this was the
		// creation of the VM; this is HCI's reason and what to do.
		return vm, err
	}
	// What was chosen for it, in the record with its values (a lab lane
	// could see only the names of the parameters, 2026-12-06).
	disp := "Cirrus"
	if uefi == "1" {
		disp = "Standard VGA (a UEFI VM does not start its system with Cirrus on HCI)"
	}
	made := trace.F{"vmid": vm.ID, "uefi_bios": uefi, "graphic_type": displayFor(uefi == "1")}
	tpm := ""
	if spec.TPM {
		tpm, made["tpm_enabled"] = ", TPM 2.0", "1"
	}
	c.tr.Event(trace.Info, "provision.create", fmt.Sprintf("VM %s made: firmware %s, display adapter %s%s", vm.ID, map[bool]string{true: "UEFI", false: "BIOS"}[uefi == "1"], disp, tpm), made)
	// The boot image is attached as the CD drive when the VM is created.
	if strings.HasPrefix(p.iso, "none") {
		return vm, nil
	}
	c.tr.Done("provision.attach-iso", "boot image attached as the CD drive (CD first in the boot order)",
		trace.F{"vmid": vm.ID, "iso": strings.SplitN(p.iso, ",", 2)[0], "boot": "dc", "upid": upid})
	return vm, nil
}

// coresOf: the cores of each of a VM's processors, and how many processors.
// 0 cores: its settings do not say.
func coresOf(cfg Config) (cores, sockets int) {
	num := func(k string) int { s, _ := scalar(cfg[k]); n, _ := strconv.Atoi(s); return n }
	if cores, sockets = num("cores"), num("sockets"); sockets < 1 {
		sockets = 1
	}
	return cores, sockets
}

// makeStill: how long the creation of a VM may stay at one point, with
// dest.DiskTime for its disks on top. Var for tests.
var makeStill = 10 * time.Minute

// orderVM asks HCI for the VM of the form f and follows its creation. An
// error with vm.ID set: HCI may have kept a part of it, or is still at work on
// it (dest.ErrStillMaking).
func (c *Client) orderVM(vm *dest.VM, f url.Values, diskMB []int64, asked func()) (upid string, err error) {
	defer func() {
		if err == nil {
			vm.Task = "" // it is made
		}
	}()
	err = c.call("POST", "/vapi/extjs/cluster/qemu/create", f, &upid)
	if refused(err) || errors.As(err, new(*SignInRefused)) {
		return "", err
	}
	if err != nil {
		return "", c.lostCreation(vm, diskMB, asked, err)
	}
	// "UPID:<host>:<n>:<n>:<n>:<action>:<vmid>:<user>:"
	if parts := strings.Split(upid, ":"); len(parts) >= 8 {
		vm.ID = parts[6]
	}
	if vm.ID == "" {
		return "", fmt.Errorf("HCI accepted the request but did not say which VM it created (%s)", upid)
	}
	vm.Task = upid
	asked()
	err = c.task(upid, makeStill+dest.DiskTime(diskMB))
	if lost(err) {
		err = c.lostCreation(vm, diskMB, asked, err)
	} else if errors.As(err, new(*overdue)) {
		if _, whole, e := c.vmMade(vm, len(diskMB)); e == nil && whole {
			c.foundDone(fmt.Sprintf("the creation of VM %q (%s)", vm.Name, vm.ID), err)
			return upid, nil
		}
		err = &stillMaking{fmt.Errorf("HCI has not finished the new VM: %v. Look at that task in HCI, and create the VM again when it has ended: what HCI has made by then is used when it is complete", err)}
	}
	return upid, err
}

// BootImage starts the new VM from the hcimig ISO.
func (d *driver) BootImage(vm *dest.VM, spec *dest.VMSpec) error {
	c, err := d.patient()
	if err != nil {
		return err
	}
	defer func() { c.oldLists(pathNodes, time.Now()) }() // it takes its share of a node
	return c.PowerOn(vm.ID, 3*time.Minute)
}

// How long LoadTools waits for a running VM that HCI is busy with.
var toolsBusyWait, toolsBusyStep = 90 * time.Second, 2 * time.Second

// LoadTools asks HCI to load its vmTools image into the VM (what "Install
// Now" does in HCI's console): it appears as a second CD drive of the
// running VM and is gone when the VM is powered off.
func (d *driver) LoadTools(vm *dest.VM) error {
	c, err := d.patient()
	if err != nil {
		return err
	}
	s, _ := c.Status(vm.ID)
	// A running VM that HCI is busy with for a moment (status "running" with
	// a passing one beside it: "running/migrate" while HCI moves the VM to
	// another node, seen on the lab at the start of a cutover, where the
	// load was then given up and the system got no tools) is waited for.
	for end := time.Now().Add(toolsBusyWait); strings.HasPrefix(s, "running/") && time.Now().Before(end); {
		time.Sleep(toolsBusyStep)
		s, _ = c.Status(vm.ID)
	}
	if s != "running" {
		return fmt.Errorf("the VM is %s; the tools image can only be loaded into a running VM", s)
	}
	load := func() error { return c.call("PUT", "/vapi/json/cluster/vm/"+vm.ID+"/mnt_vtool", nil, nil) }
	if err = load(); !silent(err) {
		return err
	}
	// Its answer was lost. The image loaded twice is the image loaded; the
	// adaptation looks for it in the VM's drives itself.
	if _, e := c.Status(vm.ID); e != nil {
		return err
	}
	return load()
}

// ToolsRunning reports whether HCI sees its guest tools (vmTools) in the VM:
// the field behind "vmTools: Running" on the VM's summary page. Seen on HCI
// 6.12: "1" a few minutes after the tools were installed in a migrated
// Linux, "0" for a Windows where the installer had not finished.
func (d *driver) ToolsRunning(vm *dest.VM) (bool, error) {
	c, err := d.client()
	if err != nil {
		return false, err
	}
	var info struct {
		Tools interface{} `json:"vtool_installed"`
	}
	if err := c.call("GET", "/vapi/json/cluster/vm/"+vm.ID+"/info_brief", nil, &info); err != nil {
		// HCI 6.x, for a VM that was deleted and for one in its Recycle
		// Bin alike: "VM (<id>) does not exist." (read on the lab HCI).
		if VMGone(err) {
			return false, fmt.Errorf("%w (HCI: %v; it was deleted there or is in HCI's Recycle Bin)", dest.ErrVMGone, strings.TrimSpace(err.Error()))
		}
		return false, err
	}
	if info.Tools == nil {
		return false, errors.New("HCI's answer has no vtool_installed field")
	}
	return fmt.Sprint(info.Tools) == "1", nil
}

// BootDisk powers the VM off, empties the CD drive, makes disk 1 the first
// boot device and optionally starts it.
func (d *driver) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	o.CPUs = dest.EvenCores(o.CPUs)
	start := o.Start
	c, err := d.patient()
	if err != nil {
		return err
	}
	if o.Runs {
		c.sawPower(vm.ID, "running", "") // its boot image has just reported in
	}
	if err := c.PowerOff(vm.ID, 3*time.Minute); err != nil {
		return fmt.Errorf("powering off: %w", err)
	}
	c = c.Remembering(vm.ID)
	// The disk type of the migrated system is set here whatever it was
	// during the copy. HCI keeps the disk's name (ide0) and presents it as
	// VirtIO: the boot loader then reads it at full speed; on emulated IDE
	// it reads a few hundred KB/s, which is minutes of black screen at each
	// boot. A system without the VirtIO driver gets emulated IDE: it would
	// not find a VirtIO disk at all.
	change := map[string]string{"ide2": "none,media=cdrom", "boot": "cd", "bootdisk": "ide0", "use_vblk": "no"}
	if o.Virtio {
		change["use_vblk"] = "yes"
	}
	if o.OS != "" {
		// The VM was a Linux VM while the boot image copied (see createVM).
		change["ostype"] = ostype(o.OS)
	}
	if o.Disconnect {
		// A test copy starts beside the running source: no card of it is
		// on a network.
		if cfg, cerr := c.config(vm.ID); cerr != nil {
			return fmt.Errorf("reading the VM's network cards to disconnect them: %w (nothing was changed)", cerr)
		} else {
			for k, v := range cfg {
				if s, ok := v.(string); ok && isSlot(k, "net") {
					change[k] = cardConnect(s, false)
				}
			}
		}
	}
	// A UEFI VM that still has the Cirrus display gets Standard VGA: with
	// Cirrus its system may not start (uefiDisplay). In the same edit.
	displayWas, displayNow := "", ""
	// instWas: whether HCI counted the system as installed before this
	// edit ("?" = not read). Only for the record: it is what decides
	// whether HCI gives a Windows guest type VirtIO (see the read-back).
	instWas := "?"
	if cfg, cerr := c.config(vm.ID); cerr == nil {
		for k, v := range uefiDisplay(cfg) {
			change[k], displayWas = v, displayBIOS
		}
		if g, _ := scalar(cfg["graphic_type"]); o.Display != "" && g != o.Display && (o.DisplaySet || g == displayBIOS || g == displayUEFI) {
			change["graphic_type"], displayWas, displayNow = o.Display, "", o.Display+" (it was "+g+")"
		}
		if v, ok := scalar(cfg["os_installed"]); ok {
			instWas = v
		}
	}
	// The system's own number of cores, when the VM copied with more
	// (dest.CopyCores). In the same edit: the VM is powered off here.
	coresWas, own := 0, 1
	if o.CPUs > 0 {
		cores, sockets := 0, 1
		if cfg, cerr := c.config(vm.ID); cerr == nil {
			cores, sockets = coresOf(cfg)
		}
		switch {
		case cores == 0 || cores*sockets == o.CPUs:
		case vm.GaveCores(cores, sockets):
			coresWas = cores * sockets
			if cl, cerr := c.once().cluster(); cerr == nil {
				own = cl.SocketsFor(o.CPUs, o.OS)
			}
			change["cores"], change["sockets"] = fmt.Sprint(o.CPUs/own), fmt.Sprint(own)
		default:
			// Not the number hcimig gave it: a person changed it on HCI.
			d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("VM %s has %d cores, which is neither the source's %d nor what hcimig gave it for the copy: somebody set it on HCI, so it is left as it is", vm.ID, cores*sockets, o.CPUs),
				trace.F{"vmid": vm.ID, "cores": cores * sockets, "source_cores": o.CPUs})
		}
	}
	vm.IDEKept, vm.DiskNote, vm.DiskHint, vm.NICModel, vm.NICNote = false, "", "", "", ""
	var all map[string]string
	var what []string
	var was Config // the settings before all of it was done in one
	if cfg, cerr := c.config(vm.ID); cerr == nil {
		if all, what = atOnce(cfg, vm, o, change); all != nil {
			was = cfg
		}
	}
	if all != nil {
		if err = c.edit(vm.ID, all); err != nil {
			was = nil
		}
		if refused(err) && !aboutVirtio(err) {
			d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("HCI did not take the switch of VM %s to its own disk in one with the rest (%s): %v. Each is ordered by itself", vm.ID, strings.Join(what, ", "), err), trace.F{"vmid": vm.ID, "error": err.Error()})
			all = nil
		}
	}
	if all == nil {
		err = c.edit(vm.ID, change)
	}
	if refused(err) && !aboutVirtio(err) {
		// Refused for something else, which may be of the moment (the VM is
		// locked by another task): asked once more.
		d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("HCI did not take the switch of VM %s to its own disk (%v): asked once more", vm.ID, err), trace.F{"vmid": vm.ID, "error": err.Error()})
		time.Sleep(refusedAgain)
		err = c.edit(vm.ID, change)
	}
	if err != nil {
		// HCI refuses to move a disk from IDE to VirtIO for a Windows guest
		// type whose tools are not installed ("VirtIO disks can be used on
		// Windows VMs only after vmTools is installed", lab, HCI 6.12): a
		// VM whose disk was on IDE before this edit. The system still has
		// to start. Only HCI's own no means that; an answer that is missing
		// does not.
		if !o.Virtio || o.OS == "" || ostype(o.OS) == copyOSType || !refused(err) {
			return fmt.Errorf("switching to disk boot: %w", err)
		}
		held := false
		if o.MustVirtio {
			// More disks than IDE shows: the system would start without
			// some of them. With the copy's guest type HCI takes VirtIO.
			alt := map[string]string{}
			for k, v := range change {
				alt[k] = v
			}
			alt["ostype"] = copyOSType
			if eerr := c.edit(vm.ID, alt); eerr == nil {
				held, change = true, alt
				vm.DiskNote = "HCI does not give a Windows guest type VirtIO disks before its tools are installed, and this VM has more disks than IDE shows: the VM keeps the guest type \"Linux\" for now, so that it starts from VirtIO disks with every disk. After the tools are installed, power it off once and set its guest type on HCI; until then its clock may be off by the time zone at a start"
				d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s (asked: guest type %s; HCI said: %v)", vm.ID, vm.DiskNote, ostype(o.OS), err),
					trace.F{"vmid": vm.ID, "ostype_asked": ostype(o.OS), "ostype": copyOSType, "use_vblk": "yes", "os": o.OS, "error": err.Error()})
			}
		}
		if !held {
			vm.IDEKept = true
			vm.DiskNote = "HCI did not take a VirtIO disk for this Windows guest type before its tools are installed, although the system carries the VirtIO disk driver: the disk is on emulated IDE. It starts all the same, slowly. After the tools are installed, power it off once and turn on \"Support VirtIO\" in the VM's advanced settings on HCI"
			d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s (HCI said: %v)", vm.ID, vm.DiskNote, err),
				trace.F{"vmid": vm.ID, "os": o.OS, "error": err.Error()})
			change["use_vblk"], o.Virtio = "no", false
			if err2 := c.edit(vm.ID, change); err2 != nil {
				return fmt.Errorf("switching to disk boot: %w", err2)
			}
		}
	}
	if o.Virtio {
		// Read back. For a Windows guest type whose tools are not
		// installed HCI's "Support VirtIO" reads "no" whatever the disk is
		// on: it is what the console shows greyed out, not the disk's
		// adapter. Seen on the lab (HCI 6.12, 2026-12-07): a VM switched
		// here from the copy's guest type with VirtIO read "no" and its
		// Windows ran on a VirtIO disk from the first start (device
		// 1af4:1001 in the system; HCI's own change log named the disk's
		// adapter VirtIO); "Support VirtIO" read "yes" by itself once the
		// tools had reported in. An edit that sends that "no" back does
		// move the disk to IDE, and HCI refuses the way back until the
		// tools are installed: every later edit of this VM names the disk
		// type (keepBus), and the operator is told.
		if cfg, cerr := c.config(vm.ID); cerr == nil {
			if got, ok := scalar(cfg["use_vblk"]); ok && got != "yes" {
				gt, _ := scalar(cfg["ostype"])
				tools, _ := scalar(cfg["vtool_installed"])
				if strings.HasPrefix(gt, "w") && tools != "1" && cfg.disksOn() != onIDE {
					vm.DiskHint = "the VM's disks are VirtIO. Until HCI's tools are installed in this Windows, HCI shows \"Support VirtIO\" as off for it all the same: do not save a change to this VM's settings on HCI before the tools are installed (the guest tools line of this machine says when), because HCI then moves its disks to IDE and takes VirtIO back only after the tools are in"
					d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s", vm.ID, vm.DiskHint), trace.F{"vmid": vm.ID, "use_vblk_shown": got, "ostype": gt, "vtool_installed": tools, "os_installed_before": instWas})
				} else {
					vm.IDEKept = true
					vm.DiskNote = "HCI kept the disk on emulated IDE although VirtIO was asked for and the system carries the VirtIO disk driver. It starts slowly there, or does not find its disk. Power it off once and turn on \"Support VirtIO\" in the VM's advanced settings on HCI"
					d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s (\"Support VirtIO\" reads %q, guest type %s)", vm.ID, vm.DiskNote, got, gt),
						trace.F{"vmid": vm.ID, "use_vblk": got, "ostype": gt, "vtool_installed": tools, "os_installed_before": instWas})
					o.Virtio = false
				}
			}
		}
	}
	// keepBus: the disk type every later edit of this switch names, so
	// that none of them sends back what HCI merely shows.
	keepBus := "no"
	if o.Virtio {
		keepBus = "yes"
	}
	if o.Virtio {
		d.tl.Infof("disk of VM %s set to VirtIO (the guest carries the driver).", vm.ID)
	} else if change["use_vblk"] == "yes" {
		// said above
	} else {
		d.tl.Infof("disk of VM %s set to emulated IDE: the migrated system was not found to carry the VirtIO disk driver. Its boot is slow on IDE. \"Support VirtIO\" in the VM's advanced settings can be turned on later, once the system carries the driver (the HCI guest tools bring it, where they support the system).", vm.ID)
	}
	if coresWas > 0 {
		vm.Cores, vm.Sockets = o.CPUs/own, own
		d.tl.Infof("VM %s set to %s, the source's number (it had %d while the boot image copied)", vm.ID, dest.CoresText(o.CPUs, own), coresWas)
	}
	if displayNow != "" {
		d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("VM %s: display adapter set to %s", vm.ID, displayNow), trace.F{"vmid": vm.ID, "display": o.Display})
	}
	if displayWas != "" {
		d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("VM %s: display adapter set to Standard VGA (it was Cirrus). With Cirrus, HCI's UEFI firmware leaves a system no memory below 1 MB and some systems do not start", vm.ID),
			trace.F{"vmid": vm.ID, "display": displayUEFI, "display_was": displayWas})
	}
	d.copyCardOut(c, vm, keepBus, "boot.switch-to-disk")
	d.nicModels(c, vm, o.NICModel, was, keepBus)
	d.sourceMACs(c, vm, o.MACs, was, keepBus)
	d.sourceUUID(c, vm, o.UUID, keepBus)
	d.sourceSerials(c, vm, o.DiskSerials, keepBus)
	// The boot image carries a credential (the new VMs' key): the migrated
	// system must never see it. Confirmed out of every CD drive before the
	// system first starts, emptied again if not; else nothing is started.
	if err := d.imageOut(c, vm, keepBus); err != nil {
		return err
	}
	if o.Disconnect {
		// Read back: a VM that is to start with its cards disconnected (a
		// test copy; a new VM whose source's address answered on its
		// network) is never started with a connected card.
		cfg, err := c.config(vm.ID)
		if err != nil {
			return fmt.Errorf("could not confirm that the VM's network cards are disconnected (%w): it was not started", err)
		}
		for k, v := range cfg {
			if s, ok := v.(string); ok && isSlot(k, "net") && !strings.Contains(s, "connect=off") {
				return fmt.Errorf("HCI did not disconnect the VM's network card %s: it was not started. Disconnect it on HCI (the VM's settings), then start the VM there", k)
			}
		}
	}
	if !start {
		return nil // started by Start, or left off as the job asks
	}
	return d.Start(vm)
}

// aboutVirtio: HCI's refusal names what it does not do for a Windows guest
// type without its tools.
func aboutVirtio(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "virtio") || strings.Contains(m, "vmtool")
}

// cardModel returns a network card's setting (model=MAC,key=value,...)
// with another model; everything after the model (the MAC address, the
// network, connect) is kept. cardModelOf is the model of a setting.
func cardModel(s, model string) string {
	if eq := strings.Index(s, "="); eq > 0 {
		return model + s[eq:]
	}
	return s
}

func cardModelOf(s string) string {
	if eq := strings.Index(s, "="); eq > 0 {
		return s[:eq]
	}
	return ""
}

// netSlots: the VM's network cards (net0, net1, ...) in order.
func netSlots(cfg Config) []string {
	var keys []string
	for k, v := range cfg {
		if _, ok := v.(string); ok && isSlot(k, "net") {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(a, b int) bool {
		x, _ := strconv.Atoi(keys[a][3:])
		y, _ := strconv.Atoi(keys[b][3:])
		return x < y
	})
	return keys
}

// nicModels gives the powered-off VM's network cards the model the
// migrated system gets (BootOptions.NICModel), unless atOnce did (was: the
// settings before that). Each card keeps its address, network and connect
// state. Read back. A refusal never stops
// the cutover: the system starts, and the record says what to set by hand
// (a system without the VirtIO network driver has no network on a VirtIO
// card).
func (d *driver) nicModels(c *Client, vm *dest.VM, model string, was Config, keepBus string) {
	if model == "" {
		return
	}
	cfg, err := c.config(vm.ID)
	if err != nil {
		vm.NICNote = fmt.Sprintf("the VM's network cards could not be read to set their model to %s (%v): check them on HCI (edit the VM, network card, model) before the system is used", model, err)
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s", vm.ID, vm.NICNote), trace.F{"vmid": vm.ID, "nic_model": model, "error": err.Error()})
		return
	}
	ch, had := cardModels(cfg, model)
	vm.NICModel = model
	set := func(cards int, had string) {
		d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("network cards of VM %s set to %s (they were %s while the boot image copied)", vm.ID, model, had),
			trace.F{"vmid": vm.ID, "nic_model": model, "nic_model_was": had, "cards": cards})
	}
	if len(ch) == 0 {
		if done, had := cardModels(was, model); len(done) > 0 {
			set(len(done), had)
		} // else made with that model (the copy's VirtIO, for a system with the driver)
		return
	}
	ch["use_vblk"] = keepBus // see BootDisk's read-back
	if err := c.edit(vm.ID, ch); err != nil {
		vm.NICModel = had
		vm.NICNote = fmt.Sprintf("HCI did not change the network cards to %s (%v): they stay %s. Set the model of each card to %s on HCI (edit the VM, network card; keep its MAC address) before the system is used", model, err, had, model)
		if !refused(err) {
			vm.NICNote = fmt.Sprintf("whether HCI set the network cards to %s is not known (%v). Look at the model of each card on HCI (edit the VM, network card) before the system is used: it must be %s, not %s", model, err, model, had)
		}
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s", vm.ID, vm.NICNote), trace.F{"vmid": vm.ID, "nic_model": model, "nic_model_was": had, "error": err.Error()})
		return
	}
	if cfg2, err := c.config(vm.ID); err == nil {
		var off []string
		for _, k := range netSlots(cfg2) {
			if m := cardModelOf(cfg2[k].(string)); m != model {
				off = append(off, k+" "+m)
				vm.NICModel = m
			}
		}
		if len(off) > 0 {
			vm.NICNote = fmt.Sprintf("HCI kept network cards on another model than %s although it took the change (%s). Set the model of each card to %s on HCI (edit the VM, network card; keep its MAC address) before the system is used", model, strings.Join(off, ", "), model)
			d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s", vm.ID, vm.NICNote), trace.F{"vmid": vm.ID, "nic_model": model, "cards": off})
			return
		}
	}
	set(len(ch)-1, had)
}

// cardConnect returns a network card's setting (model=MAC,key=value,...)
// with connect on or off.
func cardConnect(s string, on bool) string {
	want := "connect=off"
	if on {
		want = "connect=on"
	}
	parts := strings.Split(s, ",")
	found := false
	for i, p := range parts {
		if strings.HasPrefix(p, "connect=") {
			parts[i], found = want, true
		}
	}
	if !found {
		parts = append(parts, want)
	}
	return strings.Join(parts, ",")
}

// SetCards connects or disconnects network cards of the VM ("net0", ...;
// only nil: all of them), off or running (dest.CardSwitcher). Only
// "connect" differs in the edit. The disk type is named in it where HCI
// shows another one than the VM has (see BootDisk's read-back): an edit
// that sends that back moves the disk to IDE.
func (d *driver) SetCards(vm *dest.VM, on bool, only []string) ([]string, error) {
	c, err := d.patient()
	if err != nil {
		return nil, err
	}
	word := "connected"
	if !on {
		word = "disconnected"
	}
	pick := map[string]bool{}
	for _, k := range only {
		pick[k] = true
	}
	// wrong: the cards that are not as asked, as they are to be.
	wrong := func() (Config, map[string]string, []string, error) {
		cfg, err := c.config(vm.ID)
		if err != nil {
			return nil, nil, nil, err
		}
		ch, slots := map[string]string{}, []string(nil)
		extra := copySlot(cfg, vm) // left in by HCI, and none of the system's
		for _, k := range netSlots(cfg) {
			if s := cfg[k].(string); k != extra && (len(pick) == 0 || pick[k]) && strings.Contains(s, "connect=off") == on {
				ch[k], slots = cardConnect(s, on), append(slots, k)
			}
		}
		return cfg, ch, slots, nil
	}
	cfg, ch, slots, err := wrong()
	if err != nil {
		return nil, fmt.Errorf("reading the VM's network cards: %v (nothing was changed)", err)
	}
	if len(slots) == 0 {
		return nil, nil
	}
	sp := d.tl.Step("power.dest-net", trace.F{"vmid": vm.ID, "cards": slots, "connected": on})
	if shown, ok := scalar(cfg["use_vblk"]); ok && shown != "yes" && vm.DiskHint != "" {
		ch["use_vblk"] = "yes"
	}
	if err := c.edit(vm.ID, ch); err != nil {
		return nil, sp.End(fmt.Errorf("HCI did not take the change (network cards %s): %v", word, err))
	}
	_, _, left, err := wrong()
	if err != nil {
		return slots, sp.End(fmt.Errorf("HCI took the change, but the VM's network cards could not be read back: %v", err))
	}
	if len(left) > 0 {
		return slots, sp.End(fmt.Errorf("HCI took the change, but %s of the VM is not %s", strings.Join(left, ", "), word))
	}
	return slots, sp.EndMsg(nil, fmt.Sprintf("network card(s) %s of VM %s %s", strings.Join(slots, ", "), vm.ID, word))
}

// imagesInCD: the CD drives (ide/sata/scsi N, media=cdrom) that hold one of
// hcimig's images. Other images (HCI's tools) are not ours to remove.
func imagesInCD(cfg Config) []string {
	var out []string
	for k, v := range cfg {
		s, ok := v.(string)
		if !ok || !strings.Contains(s, "media=cdrom") || strings.HasPrefix(s, "none") || !strings.Contains(s, "hcimig-") {
			continue
		}
		bus := strings.TrimRight(k, "0123456789")
		if bus != k && (bus == "ide" || bus == "sata" || bus == "scsi") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// imageOut reads the VM's settings back and empties any CD drive that
// still holds an hcimig image (addendum rule 6, round 11).
func (d *driver) imageOut(c *Client, vm *dest.VM, keepBus string) error {
	for try := 0; try < 2; try++ {
		cfg, err := c.config(vm.ID)
		if err != nil {
			return fmt.Errorf("could not confirm that the hcimig boot image is out of the VM's CD drive (%w): the VM was not started; try the cutover again", err)
		}
		left := imagesInCD(cfg)
		if len(left) == 0 {
			return nil
		}
		ch := map[string]string{"use_vblk": keepBus}
		for _, k := range left {
			ch[k] = "none,media=cdrom"
		}
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("the hcimig boot image was still in the VM's CD drive (%s): emptied before the system starts", strings.Join(left, ", ")), trace.F{"vmid": vm.ID, "drives": left})
		if err := c.edit(vm.ID, ch); err != nil {
			return fmt.Errorf("emptying the VM's CD drive: %w (the VM was not started)", err)
		}
	}
	if left := func() []string { cfg, _ := c.config(vm.ID); return imagesInCD(cfg) }(); len(left) > 0 {
		return fmt.Errorf("the hcimig boot image stays in the VM's CD drive (%s) after emptying it twice: the VM was not started. Remove the image from the VM's CD drive on HCI, then start the cutover again", strings.Join(left, ", "))
	}
	return nil
}

// sourceMACs gives the powered-off VM's network cards the source's MAC
// addresses (a job that keeps them), unless atOnce did: was are the settings
// before that.
// Should HCI refuse the addresses, the record says what to set by hand:
// a VM that starts with other addresses can be corrected, a cutover that
// stops at this point cannot go on.
func (d *driver) sourceMACs(c *Client, vm *dest.VM, want []string, was Config, keepBus string) {
	if len(want) == 0 {
		return
	}
	cfg, err := c.config(vm.ID)
	var macs map[string]string
	var said []string
	if err == nil {
		if macs, said = macChanges(cfg, want); len(macs) > 0 {
			// With the disk type named: see BootDisk's read-back.
			macs["use_vblk"] = keepBus
			err = c.edit(vm.ID, macs)
		} else if _, said = macChanges(was, want); len(said) == 0 {
			return // the cards have them already (a VM created with them)
		}
	}
	if err != nil {
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("HCI did not accept the source's MAC addresses for the new VM (%v): the VM keeps the addresses HCI gave it. "+
			"The copied system was adapted for the source's addresses: set them on HCI before you use the VM (edit the VM, network card, MAC address): %s", err, strings.Join(wantedMACs(want, said), "; ")),
			trace.F{"vmid": vm.ID, "macs": want, "error": err.Error()})
		return
	}
	d.tl.Infof("network cards of VM %s given the source's MAC addresses (%s)", vm.ID, strings.Join(said, "; "))
}

// GivesHardwareID: HCI changes the id of a VM that is off (dest.HardwareIDGiver).
func (d *driver) GivesHardwareID() bool { return true }

// sourceUUID gives the powered-off VM the hardware id of its source, unless atOnce did. HCI
// takes one for a stopped VM, and its system then shows it (the
// lab, HCI 6.12, 2026-12-06). Read back: a program whose licence hangs on it must not be
// told that it is there when it is not. A VM that an earlier switch gave it, and that is
// not to have it any more (the source stays on now), gets its own back.
func (d *driver) sourceUUID(c *Client, vm *dest.VM, want, keepBus string) {
	given := vm.GivenUUID
	want, back := uuidFor(vm, want)
	vm.GivenUUID, vm.UUIDNote = "", ""
	if want == "" {
		return
	}
	read := func() (string, error) {
		cfg, err := c.config(vm.ID)
		id, _ := scalar(cfg["uuid"])
		return id, err
	}
	was, err := read()
	if err == nil && !strings.EqualFold(was, want) {
		if vm.OwnUUID == "" {
			vm.OwnUUID = was
		}
		if err = c.edit(vm.ID, map[string]string{"uuid": want, "use_uuid": "1", "use_vblk": keepBus}); err == nil {
			var now string
			if now, err = read(); err == nil && !strings.EqualFold(now, want) {
				err = fmt.Errorf("it still shows %s", now)
			}
		}
	}
	if back {
		if err != nil {
			vm.GivenUUID = given
			d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s still has the hardware id of its source: HCI did not give it its own back (%v)", vm.ID, err), trace.F{"vmid": vm.ID, "uuid": want, "error": err.Error()})
			return
		}
		d.tl.Infof("VM %s has its own hardware id again (%s)", vm.ID, want)
		return
	}
	if err != nil {
		vm.UUIDNote = fmt.Sprintf("HCI did not give the new VM the hardware id of its source (%v): it has one of its own", err)
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s", vm.ID, vm.UUIDNote), trace.F{"vmid": vm.ID, "uuid": want, "error": err.Error()})
		return
	}
	vm.GivenUUID = want
	d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("VM %s has the hardware id of its source (%s)", vm.ID, want), trace.F{"vmid": vm.ID, "uuid": want, "uuid_was": vm.OwnUUID})
}

// sourceSerials gives the disks of the powered-off VM the serial numbers of the source's
// disks, unless atOnce did. HCI takes "serial=" in a disk's line,
// keeps it and starts the VM with it (the lab, HCI 6.12, 2026-12-26); without one it shows
// the system "<VM id>-<number of the disk>". Read back. A disk that an earlier switch gave
// one, and that is to have none any more, gets HCI's again.
func (d *driver) sourceSerials(c *Client, vm *dest.VM, want []string, keepBus string) {
	want = serialsFor(vm, want)
	vm.DiskSerials = nil
	if len(want) == 0 {
		return
	}
	cfg, err := c.config(vm.ID)
	if err == nil {
		if change := serialLines(cfg, want); len(change) > 0 {
			change["use_vblk"] = keepBus
			if err = c.edit(vm.ID, change); err == nil {
				cfg, err = c.config(vm.ID)
			}
		}
	}
	has, said, missing := make([]string, len(want)), []string(nil), []string(nil)
	for i, slot := range diskSlots(len(want)) {
		line, _ := cfg[slot].(string)
		switch now := serialOf(line); {
		case want[i] == "":
		case err == nil && now == want[i]:
			has[i] = now
			said = append(said, fmt.Sprintf("disk %d: %s", i+1, now))
		default:
			missing = append(missing, fmt.Sprintf("disk %d: %s", i+1, want[i]))
		}
	}
	if len(said) > 0 {
		vm.DiskSerials = has
		d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("VM %s: its disks have the serial numbers of the source's disks (%s)", vm.ID, strings.Join(said, "; ")), trace.F{"vmid": vm.ID, "serials": has})
	}
	if len(missing) > 0 {
		if err == nil {
			err = errors.New("it does not show them")
		}
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: HCI did not give its disks the serial numbers of the source's disks (%s): %v", vm.ID, strings.Join(missing, "; "), err), trace.F{"vmid": vm.ID, "missing": missing, "error": err.Error()})
	}
}

// serialLines: the lines of the disks that get another serial number, want[i] for the i-th
// disk ("" for HCI's own).
func serialLines(cfg Config, want []string) map[string]string {
	out := map[string]string{}
	for i, slot := range diskSlots(len(want)) {
		cur, _ := cfg[slot].(string)
		if cur == "" || strings.Contains(cur, "media=cdrom") || serialOf(cur) == want[i] {
			continue
		}
		line, _ := diskBack(cur, true)
		keep := []string{}
		for _, p := range strings.Split(line, ",") {
			if !strings.HasPrefix(p, "serial=") {
				keep = append(keep, p)
			}
		}
		if want[i] != "" {
			keep = append(keep, "serial="+want[i])
		}
		out[slot] = strings.Join(keep, ",")
	}
	return out
}

// serialOf: the serial number that a disk's line gives it; "" for HCI's own.
func serialOf(line string) string {
	for _, p := range strings.Split(line, ",") {
		if p == "" || strings.HasPrefix(p, "id=") { // from here on HCI tells of the disk
			break
		}
		if v := strings.TrimPrefix(p, "serial="); v != p {
			return v
		}
	}
	return ""
}

// wantedMACs is said when there is something, else the bare list.
func wantedMACs(want, said []string) []string {
	if len(said) > 0 {
		return said
	}
	var out []string
	for i, w := range want {
		if w != "" {
			out = append(out, fmt.Sprintf("card %d: %s", i+1, strings.ToUpper(w)))
		}
	}
	return out
}

// Reimage restarts the VM from the manager's current boot image
// (dest.Reimager): the image is uploaded when HCI does not have it, the VM
// is powered off (it runs the boot image, which keeps nothing in memory
// that is not on its disks or with the manager), its CD drive is given the
// image and it is started again. The calls are the ones that create and
// start a new VM and that put the image into an HCI source VM.
// Stop powers the VM off (dest.Stopper): a person went back after a
// cutover. HCI's own power-off, as before a restart from the boot image;
// the VM, its settings and its disks stay as they are.
func (d *driver) Stop(vm *dest.VM) error {
	c, err := d.patient()
	if err != nil {
		return err
	}
	sp := d.tl.Step("power.dest-off", trace.F{"vmid": vm.ID})
	if err := c.PowerOff(vm.ID, 3*time.Minute); err != nil {
		return sp.End(fmt.Errorf("powering off: %v", err))
	}
	return sp.End(nil)
}

func (d *driver) Reimage(vm *dest.VM) error {
	c, err := d.patient()
	if err != nil {
		return err
	}
	st, err := c.pickStorage(d.p["storage"])
	if err != nil {
		return err
	}
	iso, err := d.isoRef(c, st, true)
	if err != nil {
		return err
	}
	copyNet, err := d.copyNet(c)
	if err != nil {
		return err
	}
	sp := d.tl.Step("provision.reimage", trace.F{"vmid": vm.ID, "iso": iso})
	if err := c.PowerOff(vm.ID, 3*time.Minute); err != nil {
		return sp.End(fmt.Errorf("powering off: %v", err))
	}
	// With the settings the boot image runs with, named: a VM that was
	// already switched to a Windows guest type shows "Support VirtIO" as
	// off (see BootDisk), and an edit that sends that back puts its disks
	// on IDE, where the image copies slowly and sees three disks.
	more := map[string]string{"ostype": copyOSType, "use_vblk": "yes"}
	// The boot image reports to the manager over the network: a VM that
	// was started with its cards disconnected (the source's address
	// answered on its network, or a test start) gets them connected again
	// here, in the same edit. Left off, the image never reported in (lab,
	// 2026-12-10: 3 min 40 s of nothing until a person connected the card).
	// A card that is off beside one that is connected was disconnected by
	// a person, and stays so.
	var connected []string
	cfg, err := c.config(vm.ID)
	if err != nil {
		return sp.End(fmt.Errorf("reading its settings: %v (the VM is powered off: try again)", err))
	}
	// The source's MAC addresses, which a cutover gave it (sourceMACs), go with that
	// cutover: the source is on the network with them, and the manager knows the new
	// VM by its own. In the same edit: it never starts with the source's.
	own, macs := macChanges(cfg, vm.MACs)
	for k, v := range own {
		more[k] = v
	}
	// So does its hardware id.
	if id, _ := scalar(cfg["uuid"]); vm.OwnUUID != "" && !strings.EqualFold(id, vm.OwnUUID) {
		more["uuid"], more["use_uuid"] = vm.OwnUUID, "1"
	}
	// And the serial numbers of its disks.
	for k, v := range serialLines(cfg, make([]string, len(vm.DiskSerials))) {
		more[k] = v
	}
	on, extra := 0, copySlot(cfg, vm)
	for k, v := range cfg {
		if s, ok := v.(string); !ok || !isSlot(k, "net") || k == extra {
			continue
		} else if strings.Contains(s, "connect=off") {
			connected = append(connected, k)
		} else {
			on++
		}
	}
	if on > 0 {
		connected = nil
	}
	for _, k := range connected {
		card := own[k]
		if card == "" {
			card = cfg[k].(string)
		}
		more[k] = cardConnect(card, true)
	}
	sort.Strings(connected)
	if err := c.setCDAndBoot(vm.ID, "ide2", iso, "dc", more); err != nil {
		return sp.End(fmt.Errorf("putting the current boot image into the CD drive: %v (the VM is powered off: start it on HCI, or try again)", err))
	}
	vm.DiskSerials = nil
	d.copyCardIn(c, vm, copyNet, "yes", "provision.reimage")
	if vm.GivenUUID = ""; more["uuid"] != "" {
		sp.Set("uuid", vm.OwnUUID)
		d.tl.Infof("VM %s has its own hardware id again while it runs the boot image (%s)", vm.ID, vm.OwnUUID)
	}
	if len(macs) > 0 {
		sp.Set("macs", macs)
		d.tl.Infof("VM %s has its own MAC addresses again while it runs the boot image (%s)", vm.ID, strings.Join(macs, "; "))
	}
	if len(connected) > 0 {
		sp.Set("cards_connected", strings.Join(connected, ","))
		d.tl.Event(trace.Warn, "provision.reimage", fmt.Sprintf("VM %s: its network card(s) %s were disconnected (it was started with its cards disconnected): connected again, because the boot image reports to the manager over the network. The new VM is on its network again, running the boot image, not its own system",
			vm.ID, strings.Join(connected, ", ")), trace.F{"vmid": vm.ID, "cards_connected": connected})
	}
	// A UEFI VM with one core does not start the image (dest.MinCopyCoresUEFI):
	// a VM made before that was known, or one already switched to its
	// system's own number. BootDisk sets the system's number again.
	if cfg, cerr := c.config(vm.ID); cerr == nil && cfg.UEFI() {
		// Made with the Cirrus display (before 2026-12-06, or by hand):
		// Standard VGA, with which the image starts whatever the core count.
		if ch := uefiDisplay(cfg); ch != nil {
			if err := c.edit(vm.ID, ch); err != nil {
				d.tl.Event(trace.Warn, "provision.reimage", fmt.Sprintf("VM %s: its display adapter could not be set to Standard VGA (%v). It stays Cirrus; the boot image then needs two cores to start, which it gets", vm.ID, err),
					trace.F{"vmid": vm.ID, "error": err.Error()})
			} else {
				d.tl.Event(trace.Info, "provision.reimage", fmt.Sprintf("VM %s: display adapter set to Standard VGA (it was Cirrus). With Cirrus, HCI's UEFI firmware leaves no memory below 1 MB", vm.ID),
					trace.F{"vmid": vm.ID, "display": displayUEFI, "display_was": displayBIOS})
			}
		}
		if n, sockets := coresOf(cfg); n*sockets > 0 && n*sockets < dest.MinCopyCoresUEFI {
			if err := c.edit(vm.ID, map[string]string{"cores": fmt.Sprint(dest.MinCopyCoresUEFI)}); err != nil {
				return sp.End(fmt.Errorf("giving the VM %d cores for the boot image (with UEFI firmware and one core it does not start on HCI): %v", dest.MinCopyCoresUEFI, err))
			}
			vm.Cores, vm.Sockets = dest.MinCopyCoresUEFI, 1
			d.tl.Event(trace.Info, "provision.reimage", fmt.Sprintf("VM %s given %d cores while the boot image runs (it had %d; with UEFI firmware and one core the image does not start on HCI). It gets the source's number at the switch to its own disk", vm.ID, dest.MinCopyCoresUEFI, n),
				trace.F{"vmid": vm.ID, "copy_cores": dest.MinCopyCoresUEFI, "cores": n})
		}
	}
	if err := c.PowerOn(vm.ID, 3*time.Minute); err != nil {
		return sp.End(fmt.Errorf("starting: %v (the VM has the current boot image in its CD drive: start it on HCI, or try again)", err))
	}
	return sp.End(nil)
}

// macChanges is the edit that gives the VM's network cards the addresses
// in want (by card; "" = keep), worked out from the VM's present settings,
// and what it changes in words. A card that has the address already, a
// card the VM does not have and an address that is not one are left out.
func macChanges(cfg Config, want []string) (map[string]string, []string) {
	ch := map[string]string{}
	var said []string
	for i, w := range want {
		hw, err := net.ParseMAC(w)
		if w == "" || err != nil || len(hw) != 6 {
			continue
		}
		k := fmt.Sprintf("net%d", i)
		cur, _ := cfg[k].(string)
		eq := strings.Index(cur, "=")
		if eq < 0 {
			continue
		}
		old, tail := cur[eq+1:], ""
		if j := strings.Index(old, ","); j >= 0 {
			old, tail = old[:j], old[j:]
		}
		mac := strings.ToUpper(hw.String())
		if strings.EqualFold(old, mac) {
			continue
		}
		ch[k] = cur[:eq+1] + mac + tail
		ch["ip_"+k] = k + "=" + mac + ",ip=,mask=,gateway=,dns1=,dns2="
		ch["ip6_"+k] = k + "=" + mac + ",ipv6=,prefixlen=,gateway=,dns1=,dns2="
		said = append(said, fmt.Sprintf("card %d: %s instead of %s", i+1, mac, old))
	}
	return ch, said
}

// Power says whether the VM runs, in HCI's words ("running", "stopped")
// (dest.PowerReporter).
// Remove powers off and deletes a new VM the manager created (dest.Remover).
// It may hold a copy, and a person's choice can be a mistake: it goes to
// HCI's Recycle Bin, as SCP's driver sends its VMs to SCP's.
func (d *driver) Remove(vm *dest.VM) error {
	c, err := d.patient()
	if err != nil {
		return err
	}
	sp := d.tl.Step("provision.remove", trace.F{"vmid": vm.ID})
	if _, err := c.Status(vm.ID); VMGone(err) {
		return sp.End(notHere(err)) // somebody deleted it on HCI
	}
	if err := c.PowerOff(vm.ID, 3*time.Minute); err != nil {
		return sp.End(fmt.Errorf("powering off: %v", err))
	}
	return sp.End(c.Recycle(vm.ID))
}

// RemovedNote: where HCI keeps what Remove took away (dest.RemovalNoter).
func (d *driver) RemovedNote() string {
	return "HCI keeps it in its Recycle Bin (Settings, Recycle Bin), where it can be restored until HCI empties the bin; its disks take their space on the datastore until then"
}

// RemoveHalfMade deletes a VM whose creation failed half way, with its
// disks (dest.HalfMadeRemover). HCI's list of VMs says whether the id is
// still there and what it is called: one that is gone is left alone, one
// with another name is refused.
func (d *driver) RemoveHalfMade(id, name string) (bool, error) {
	c, err := d.patient()
	if err != nil {
		return false, err
	}
	vms, err := c.ListVMs()
	if err != nil {
		return false, fmt.Errorf("cannot tell whether VM %s is still on HCI: %v", id, err)
	}
	var found *VMBrief
	for i := range vms {
		if vms[i].ID == id {
			found = &vms[i]
		}
	}
	if found == nil {
		return true, nil
	}
	if found.Name != name {
		return false, fmt.Errorf("the VM with id %s on HCI is called %q, not %q: hcimig does not delete it. Look at it in HCI", id, found.Name, name)
	}
	sp := d.tl.Step("provision.remove", trace.F{"vmid": id, "half_made": true})
	if err := c.PowerOff(id, 3*time.Minute); err != nil {
		return false, sp.End(fmt.Errorf("powering off: %v", err))
	}
	return false, sp.End(c.Delete(id))
}

func (d *driver) Power(vm *dest.VM) (string, error) {
	c, err := d.client()
	if err != nil {
		return "", err
	}
	return c.Status(vm.ID)
}

// Start powers the VM on and waits until HCI shows it running
// (dest.Starter).
func (d *driver) Start(vm *dest.VM) error {
	c, err := d.patient()
	if err != nil {
		return err
	}
	sp := d.tl.Step("power.dest-on", trace.F{"vmid": vm.ID})
	return sp.End(c.PowerOn(vm.ID, 3*time.Minute)) // nothing after a start that did go through
}

// ---------------------------------------------------------------------------
// For the console: what can be chosen on this HCI.

// Options lists the choices offered when a destination is set up.
type Options struct {
	Version  string   `json:"version"`
	Storages []Choice `json:"storages"`
	Networks []string `json:"networks"` // edges ("Edge", "Edge/port group"), then virtual switches
	Switches []string `json:"switches"` // the virtual switches among Networks, for grouping in a picker
	// Carries: what a network of an edge hands to a card. HCI says nothing of a virtual switch.
	Carries map[string]*inventory.Carries `json:"carries,omitempty"`
	ISOs    []string                      `json:"isos"`
}

type edgeSwitch struct{ ID, Name string }

// vlanGroup is a port group of an edge.
type vlanGroup struct {
	Name    string   `json:"name"`
	EvsID   string   `json:"evs_id"`
	Default looseInt `json:"default"`
	Type    string   `json:"type"` // access | trunk
	// VLANs: ["100"], or ["all"]; PVID: the VLAN of a trunk's frames without a number.
	VLANs json.RawMessage `json:"vlan_range"`
	PVID  looseInt        `json:"pvid"`
}

// edgeNets: the networks of the edges as they are chosen, "Edge" (its default port group) and
// "Edge/port group", and what those hand to a card.
func edgeNets(edges []edgeSwitch, groups []vlanGroup) (names []string, carries map[string]*inventory.Carries) {
	carries = map[string]*inventory.Carries{}
	for _, e := range edges {
		for _, g := range groups {
			if g.EvsID != e.ID {
				continue
			}
			n := e.Name
			if g.Default != 1 {
				n += "/" + g.Name
			}
			names = append(names, n)
			if k := inventory.PortGroupCarries(g.Name, g.Type, strings.Trim(strings.ReplaceAll(string(g.VLANs), `"`, ""), "[]"), int(g.PVID)); k != nil {
				carries[n] = k
			}
		}
	}
	sort.Strings(names)
	return names, carries
}

// Choice is a datastore.
type Choice struct {
	Name   string `json:"name"`
	FreeGB int64  `json:"free_gb"`
	Shared bool   `json:"shared"`
	// Kind: "virtual" (aSAN: the one "automatic" picks), or "local",
	// "iscsi", "fc", "nfs": used only when chosen.
	Kind string `json:"kind"`
	// Policies are the storage policies of this datastore (how many copies
	// of a disk are kept: "2_replica", "3_replica", ...); Policy is the one
	// new VMs get when the destination names none.
	Policies []string `json:"policies,omitempty"`
	Policy   string   `json:"policy,omitempty"`
}

// Version returns the HCI release, e.g. "6.12.0".
func (c *Client) Version() string {
	var v struct {
		Version string `json:"version"`
	}
	c.call("GET", "/vapi/json/version", nil, &v)
	return v.Version
}

// Options reads datastores, networks and usable ISO images.
func (c *Client) Options() (*Options, error) {
	o := &Options{Version: c.Version()}
	st, err := c.storages()
	if err != nil {
		return nil, err
	}
	shared := ""
	var best float64
	for _, s := range st {
		ch := Choice{Name: s.Name, FreeGB: int64(s.Free) >> 30, Shared: s.Shared == 1, Kind: s.kind()}
		// The policies of each datastore, for the console's picker (a site
		// with very many datastores gets them for the first twelve).
		if len(o.Storages) < 12 {
			ps, _ := c.policies(s.ID)
			def := pickPolicy(ps, "")
			for _, p := range ps {
				ch.Policies = append(ch.Policies, p.Name)
				if p.ID == def {
					ch.Policy = p.Name
				}
			}
		}
		o.Storages = append(o.Storages, ch)
		if s.virtual() && float64(s.Free) > best {
			shared, best = s.ID, float64(s.Free)
		}
	}
	var ev struct {
		List []edgeSwitch `json:"evswitches"`
	}
	var vg struct {
		List []vlanGroup `json:"vlan_groups"`
	}
	c.call("GET", pathEdges, nil, &ev)
	c.call("GET", pathGroups, nil, &vg)
	o.Networks, o.Carries = edgeNets(ev.List, vg.List)
	// Virtual switches after the edges, by the name people see. Two switches
	// with the same visible name are listed by their full names.
	if sw, err := c.switches(); err == nil {
		seen := map[string]int{}
		for _, s := range sw {
			seen[strings.ToLower(switchLabel(s.Name))]++
		}
		var names []string
		for _, s := range sw {
			n := switchLabel(s.Name)
			if seen[strings.ToLower(n)] > 1 {
				n = s.Name
			}
			names = append(names, n)
		}
		sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
		o.Switches = names
		o.Networks = append(o.Networks, names...)
	}
	if shared != "" {
		var stores []struct {
			Access looseInt `json:"access"`
			ISOs   []struct {
				Name string `json:"name"`
			} `json:"isos"`
		}
		c.call("GET", pathImages, url.Values{"vm_storeid": {shared}}, &stores)
		for _, s := range stores {
			if s.Access != 1 {
				continue
			}
			for _, i := range s.ISOs {
				o.ISOs = append(o.ISOs, i.Name)
			}
		}
		sort.Strings(o.ISOs)
	}
	return o, nil
}
