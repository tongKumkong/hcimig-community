// Package vmware is an agentless VMware vSphere source. It talks to vCenter
// or a standalone ESXi host through a small hand-written vim25 SOAP client
// (no third-party modules), takes a temporary snapshot of a running VM, and
// reads the frozen base disks over the host's HTTPS datastore interface
// (/folder) with ranged GET requests.
package vmware

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"hcimig/internal/tlscompat"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/vmware/nfc"
)

// Config says how to reach vCenter or an ESXi host.
type Config struct {
	// URL is https://host, https://host:port or https://host/sdk.
	URL      string
	User     string
	Password string
	// Thumbprint pins the server certificate: the SHA-1 (40 hex digits) or
	// SHA-256 (64 hex digits) fingerprint, colons optional. Empty accepts
	// any certificate (labs use self-signed ones).
	Thumbprint string
	Logf       func(format string, args ...interface{})
	// Trace, if set, receives one debug event per SOAP call and aggregated
	// statistics of the disk reads.
	Trace *trace.Logger
}

// About describes the server.
type About struct {
	Name       string // "VMware vCenter Server" / "VMware ESXi"
	FullName   string
	Version    string
	Build      string
	APIType    string // "VirtualCenter" or "HostAgent"
	APIVersion string
	// InstanceUUID: the server's own id (about.instanceUuid): the same for
	// a vCenter whatever name or address it is reached by. Empty on
	// servers that do not report one.
	InstanceUUID string
}

// IsVCenter reports whether the server is vCenter (not a standalone host).
func (a About) IsVCenter() bool { return a.APIType == "VirtualCenter" }

type serviceContent struct {
	RootFolder        moRef
	PropertyCollector moRef
	ViewManager       moRef
	SessionManager    moRef
	// For the compatibility check (probe.go); empty on servers that do
	// not report them.
	AuthorizationManager moRef
	LicenseManager       moRef
	// CustomFields: the manager of custom attribute names (metadata.go);
	// empty on servers that have none.
	CustomFields moRef
	// EventManager: what happened to a VM (recorddoubt.go).
	EventManager moRef
	// PerfManager: how long a VM's disks take (vmwait.go).
	PerfManager moRef
	About       About
}

// Client is a logged-in vSphere session. It is safe for concurrent use.
type Client struct {
	cfg     Config
	base    string // https://host[:port]
	sdk     string // base + /sdk
	hc      *http.Client
	version string // vim25 version used in SOAPAction
	sc      serviceContent

	cmu     sync.RWMutex
	cookie  string // raw value of vmware_soap_session
	session string // key of the current session (UserSession.key), for HasPrivilegeOnEntity
	gen     int64  // incremented on every successful login
	// tagsNote: how the last listing's reading of the tags went (metadata.go).
	tagsNote string

	lmu      sync.Mutex // serializes logins
	loggedIn bool

	// Tunables (tests shorten them).
	retries     int
	backoff     time.Duration
	pollMin     time.Duration
	pollMax     time.Duration
	readTimeout time.Duration
	// now is this machine's clock (hostclock.go).
	now func() time.Time

	rmu   sync.Mutex // read statistics for the trail
	rstat readStats

	// preferNFC: /folder refused a running VM's disk here (ESXi 7 and
	// later): running disks are opened over NFC at once (nfcread.go).
	preferNFC int32
	// ways: by host name, whether its disks are read over NFC although
	// /folder serves them (a bool, way.go).
	ways sync.Map
	// nfcAddr: by the host name of a ticket, the address that answered
	// (a string, hostaddr.go).
	nfcAddr sync.Map
	// nfcSaid: by host and ESXi build, what its NFC service said when it was
	// asked whether it can be read from (an error or nil, oldhost.go).
	nfcSaid sync.Map
	// nfcSvc: the server's NFC service (a moRef, nfcTicket).
	nfcSvc atomic.Value
	// space: the floor notes of an inventory are held against (SetSpace).
	space atomic.Value
	// asked: when the last question went to the server, in Unix seconds; looked: the
	// last whole inventory (look.go).
	asked  atomic.Int64
	looked atomic.Pointer[looked]
	// countersOf: the server's numbers of its counters (a map[string]string,
	// vmwait.go).
	countersOf atomic.Value
	// noLog: by VM, when its log was of no use (a time.Time, stood.go).
	noLog sync.Map
}

// readStats aggregates ranged disk reads into one event per 30 s.
type readStats struct {
	since    time.Time
	count    int64
	bytes    int64
	failures int64
	slowest  time.Duration
	slowOff  int64
	busy     time.Duration // time spent inside requests, all of them added up
}

func (c *Client) logf(format string, args ...interface{}) {
	if c.cfg.Logf != nil {
		c.cfg.Logf(format, args...)
	}
}

// ErrThumbprint is returned when the server certificate does not match the
// configured thumbprint.
type ErrThumbprint struct{ Want, Got string }

func (e *ErrThumbprint) Error() string {
	return fmt.Sprintf("server certificate thumbprint mismatch: expected %s, server presented %s", e.Want, e.Got)
}

func normThumb(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.NewReplacer(":", "", " ", "", "-", "").Replace(s)
	return s
}

func newClient(cfg Config) (*Client, error) {
	raw := strings.TrimSpace(cfg.URL)
	if raw == "" {
		return nil, errors.New("vmware: no server URL")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("vmware: bad server URL %q: %v", cfg.URL, err)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("vmware: server URL must use https, got %q", cfg.URL)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("vmware: no host in server URL %q", cfg.URL)
	}
	want := normThumb(cfg.Thumbprint)
	if want != "" && len(want) != 40 && len(want) != 64 {
		return nil, fmt.Errorf("vmware: thumbprint must be a SHA-1 (40 hex digits) or SHA-256 (64 hex digits) fingerprint")
	}
	if _, err := hex.DecodeString(want); err != nil {
		return nil, fmt.Errorf("vmware: thumbprint is not hexadecimal")
	}
	tc := &tls.Config{InsecureSkipVerify: true} // verified below when pinned
	if want != "" {
		tc.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return &ErrThumbprint{Want: want, Got: "no certificate"}
			}
			var got string
			if len(want) == 40 {
				h := sha1.Sum(raw[0])
				got = hex.EncodeToString(h[:])
			} else {
				h := sha256.Sum256(raw[0])
				got = hex.EncodeToString(h[:])
			}
			if got != want {
				return &ErrThumbprint{Want: want, Got: got}
			}
			return nil
		}
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
		// Up to ~8 concurrent disk readers plus SOAP calls share the pool;
		// keep their connections alive between ranged requests.
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	tlscompat.Transport(tr, tc)
	c := &Client{
		cfg:         cfg,
		base:        u.Scheme + "://" + u.Host,
		hc:          &http.Client{Transport: tr},
		version:     "6.0",
		retries:     5,
		backoff:     500 * time.Millisecond,
		pollMin:     200 * time.Millisecond,
		pollMax:     2 * time.Second,
		readTimeout: 10 * time.Minute,
		now:         time.Now,
	}
	c.sdk = c.base + "/sdk"
	return c, nil
}

// RetrieveAbout asks the server what it is without logging in. Only the
// read-only RetrieveServiceContent call is made; User and Password are not
// used.
func RetrieveAbout(cfg Config) (About, error) {
	c, err := newClient(cfg)
	if err != nil {
		return About{}, err
	}
	defer c.hc.CloseIdleConnections()
	if err := c.serviceContent(); err != nil {
		return About{}, err
	}
	return c.sc.About, nil
}

// Connect logs in to vCenter or an ESXi host.
func Connect(cfg Config) (*Client, error) {
	c, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	if err := c.serviceContent(); err != nil {
		return nil, err
	}
	if err := c.login(context.Background()); err != nil {
		c.hc.CloseIdleConnections()
		return nil, err
	}
	c.logf("vmware: logged in to %s (%s, API %s)", c.base, c.sc.About.FullName, c.sc.About.APIVersion)
	return c, nil
}

// About returns what the server said about itself.
func (c *Client) About() About { return c.sc.About }

// Close logs out and drops idle connections.
func (c *Client) Close() error {
	c.lmu.Lock()
	was := c.loggedIn
	c.loggedIn = false
	c.lmu.Unlock()
	var err error
	if was {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err = c.callOpt(ctx, "Logout", c.sc.SessionManager.xml("_this"), false)
		cancel()
	}
	c.hc.CloseIdleConnections()
	c.flushReads(true)
	return err
}

// traceSOAP records one SOAP call: method, duration and the fault, if any.
// Request bodies are never logged (the Login body holds the password).
func (c *Client) traceSOAP(method string, start time.Time, err error) {
	tl := c.cfg.Trace
	if tl == nil {
		return
	}
	d := time.Since(start)
	f := trace.F{"method": method, "dur_ms": d.Milliseconds()}
	lvl, msg := trace.Debug, fmt.Sprintf("vSphere %s (%dms)", method, d.Milliseconds())
	if err != nil {
		var ft *Fault
		if errors.As(err, &ft) {
			f["fault"] = ft.Type
		}
		f["error"] = err.Error()
		lvl, msg = trace.Warn, msg+": "+err.Error()
		if method == "Login" || IsFault(err, "NotAuthenticated") || method == "QueryDateTime" {
			lvl = trace.Debug // expected during sign-in and session renewal, and of an account that may not ask for a host's clock
		}
	}
	tl.Event(lvl, "api.vsphere", msg, f)
}

// noteRead adds one ranged read to the statistics. A failed read is also
// recorded on its own (offset and file path, no query values).
func (c *Client) noteRead(u string, off int64, n int, d time.Duration, err error) {
	tl := c.cfg.Trace
	if tl == nil || errors.Is(err, ErrClosed) || errors.Is(err, nfc.ErrOldHost) {
		return // a read ended because its session was closed: a planned end, not a read; or this host has no such way of reading (oldhost.go says so)
	}
	c.rmu.Lock()
	st := &c.rstat
	if st.since.IsZero() {
		st.since = time.Now()
	}
	st.count++
	st.busy += d
	if err != nil {
		st.failures++
	} else {
		st.bytes += int64(n)
	}
	if d > st.slowest {
		st.slowest, st.slowOff = d, off
	}
	c.rmu.Unlock()
	if err != nil {
		path := u
		if i := strings.IndexByte(path, '?'); i >= 0 {
			path = path[:i]
		}
		path = strings.TrimPrefix(path, c.base)
		tl.Event(trace.Warn, "vsphere.read", fmt.Sprintf("reading %d bytes at offset %d of %s failed: %v", n, off, path, err),
			trace.F{"offset": off, "length": n, "path": path, "error": err.Error(), "dur_ms": d.Milliseconds()})
	}
	c.flushReads(false)
}

// flushReads emits the aggregated read statistics every 30 s (or now).
func (c *Client) flushReads(force bool) {
	tl := c.cfg.Trace
	if tl == nil {
		return
	}
	c.rmu.Lock()
	st := c.rstat
	if st.count == 0 || (!force && time.Since(st.since) < trace.ProgressEvery) {
		c.rmu.Unlock()
		return
	}
	c.rstat = readStats{since: time.Now()}
	c.rmu.Unlock()
	secs := time.Since(st.since).Seconds()
	// mb_per_s is what was read in the period (low when the copy asks for
	// little, for example because the destination is the slow side);
	// stream_mb_per_s is what one request delivers while it runs: the
	// number that says how fast this server can be read. busy_pct above
	// 100 means requests ran in parallel.
	avg, stream := int64(0), 0.0
	if st.count > 0 {
		avg = st.busy.Milliseconds() / st.count
	}
	if st.busy > 0 {
		stream = trace.Round(float64(st.bytes)/st.busy.Seconds()/1e6, 2)
	}
	tl.Event(trace.Debug, "vsphere.read", fmt.Sprintf("disk reads: %d requests, %d bytes, %d failed, %d ms each on average (slowest %dms) in %.0fs",
		st.count, st.bytes, st.failures, avg, st.slowest.Milliseconds(), secs),
		trace.F{"requests": st.count, "bytes": st.bytes, "failures": st.failures, "slowest_ms": st.slowest.Milliseconds(),
			"slowest_offset": st.slowOff, "seconds": int64(secs), "mb_per_s": trace.Round(float64(st.bytes)/secs/1e6, 2),
			"avg_ms": avg, "stream_mb_per_s": stream, "busy_pct": int64(st.busy.Seconds() * 100 / (secs + 0.001))})
}

// vimVersion reads the newest vim25 version the server offers, used in the
// SOAPAction header. Old servers without the file get 6.0, which every
// supported release understands.
func (c *Client) vimVersion() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.base+"/sdk/vimServiceVersions.xml", nil)
	resp, err := c.hc.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return
	}
	n, err := parseXML(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return
	}
	for _, ns := range n.children("namespace") {
		if ns.str("name") == "urn:vim25" && ns.str("version") != "" {
			c.version = ns.str("version")
		}
	}
}

func (c *Client) serviceContent() error {
	c.vimVersion()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r, err := c.callOpt(ctx, "RetrieveServiceContent", `<_this type="ServiceInstance">ServiceInstance</_this>`, false)
	if err != nil {
		return fmt.Errorf("vmware: %s does not answer as a vSphere server: %w", c.sdk, err)
	}
	rv := r.child("returnval")
	if rv == nil {
		return fmt.Errorf("vmware: RetrieveServiceContent returned no content")
	}
	c.sc = serviceContent{
		RootFolder:           rv.child("rootFolder").ref(),
		PropertyCollector:    rv.child("propertyCollector").ref(),
		ViewManager:          rv.child("viewManager").ref(),
		SessionManager:       rv.child("sessionManager").ref(),
		AuthorizationManager: rv.child("authorizationManager").ref(),
		LicenseManager:       rv.child("licenseManager").ref(),
		CustomFields:         rv.child("customFieldsManager").ref(),
		EventManager:         rv.child("eventManager").ref(),
		PerfManager:          rv.child("perfManager").ref(),
		About: About{
			Name:       rv.str("about", "name"),
			FullName:   rv.str("about", "fullName"),
			Version:    rv.str("about", "version"),
			Build:      rv.str("about", "build"),
			APIType:    rv.str("about", "apiType"),
			APIVersion: rv.str("about", "apiVersion"),

			InstanceUUID: rv.str("about", "instanceUuid"),
		},
	}
	if c.sc.PropertyCollector.Value == "" || c.sc.SessionManager.Value == "" {
		return fmt.Errorf("vmware: service content is missing the property collector or session manager")
	}
	return nil
}

func (c *Client) generation() int64 {
	c.cmu.RLock()
	defer c.cmu.RUnlock()
	return c.gen
}

func (c *Client) getCookie() string {
	c.cmu.RLock()
	defer c.cmu.RUnlock()
	return c.cookie
}

func (c *Client) login(ctx context.Context) error {
	c.lmu.Lock()
	defer c.lmu.Unlock()
	return c.loginLocked(ctx)
}

func (c *Client) loginLocked(ctx context.Context) error {
	// A fresh login must not present the expired cookie.
	c.cmu.Lock()
	c.cookie = ""
	c.cmu.Unlock()
	body := c.sc.SessionManager.xml("_this") + tag("userName", c.cfg.User) + tag("password", c.cfg.Password)
	r, err := c.callOpt(ctx, "Login", body, false)
	if err != nil {
		return fmt.Errorf("vmware: login as %q failed: %w", c.cfg.User, err)
	}
	if c.getCookie() == "" {
		return errors.New("vmware: login succeeded but the server set no vmware_soap_session cookie")
	}
	c.cmu.Lock()
	c.gen++
	if r != nil {
		c.session = r.str("returnval", "key")
	}
	c.cmu.Unlock()
	c.loggedIn = true
	return nil
}

// relogin logs in again unless another goroutine already did so after the
// caller observed generation gen.
func (c *Client) relogin(ctx context.Context, gen int64) error {
	c.lmu.Lock()
	defer c.lmu.Unlock()
	if !c.loggedIn {
		return errors.New("vmware: client is closed")
	}
	if c.generation() != gen {
		return nil
	}
	c.logf("vmware: session expired, logging in again")
	return c.loginLocked(ctx)
}

// Fault is a vSphere API fault.
type Fault struct {
	Method  string
	Type    string // e.g. NoPermission, InvalidLogin, FileLocked
	Message string
	Detail  map[string]string
}

func (f *Fault) Error() string {
	var b strings.Builder
	if f.Method != "" {
		b.WriteString(f.Method + ": ")
	}
	b.WriteString("vSphere fault " + f.Type)
	if f.Message != "" {
		b.WriteString(": " + f.Message)
	}
	switch f.Type {
	case "NoPermission":
		if p := f.Detail["privilegeId"]; p != "" {
			b.WriteString(" (missing privilege " + p)
			if o := f.Detail["object"]; o != "" {
				b.WriteString(" on " + o)
			}
			b.WriteString(")")
		}
	case "InvalidLogin":
		b.WriteString(" (user name or password is wrong)")
	default:
		var extra []string
		for _, k := range []string{"file", "name", "privilegeId", "object", "reason", "faultMessage"} {
			if v := f.Detail[k]; v != "" && !strings.Contains(f.Message, v) {
				extra = append(extra, k+"="+v)
			}
		}
		if len(extra) > 0 {
			b.WriteString(" (" + strings.Join(extra, ", ") + ")")
		}
	}
	return b.String()
}

// IsFault reports whether err is a vSphere fault of one of the types.
func IsFault(err error, types ...string) bool {
	var f *Fault
	if !errors.As(err, &f) {
		return false
	}
	for _, t := range types {
		if f.Type == t {
			return true
		}
	}
	return false
}

// faultFrom reads a fault object (the element carrying xsi:type) plus the
// message that accompanies it.
func faultFrom(method string, obj *node, msg string) *Fault {
	f := &Fault{Method: method, Message: strings.TrimSpace(msg), Detail: map[string]string{}}
	if obj == nil {
		f.Type = "UnknownFault"
		return f
	}
	f.Type = obj.XsiType
	if f.Type == "" {
		f.Type = strings.TrimSuffix(obj.Name, "Fault")
	}
	var msgs []string
	for _, k := range obj.Kids {
		switch {
		case k.Name == "faultMessage":
			if m := k.str("message"); m != "" {
				msgs = append(msgs, m)
			} else if m := k.str("key"); m != "" {
				msgs = append(msgs, m)
			}
		case k.Name == "object" || k.Attr["type"] != "":
			f.Detail[k.Name] = k.ref().String()
		case len(k.Kids) == 0:
			if _, dup := f.Detail[k.Name]; !dup {
				f.Detail[k.Name] = strings.TrimSpace(k.Text)
			}
		}
	}
	if len(msgs) > 0 {
		f.Detail["faultMessage"] = strings.Join(msgs, "; ")
	}
	if f.Message == "" {
		f.Message = f.Detail["faultMessage"]
	}
	return f
}

// localizedFault reads a LocalizedMethodFault (task errors, missingSet).
func localizedFault(method string, n *node) *Fault {
	if n == nil {
		return &Fault{Method: method, Type: "UnknownFault"}
	}
	return faultFrom(method, n.child("fault"), n.str("localizedMessage"))
}

// idempotent SOAP methods may be repeated after a transport error.
var idempotent = map[string]bool{
	"RetrieveServiceContent":       true,
	"RetrievePropertiesEx":         true,
	"ContinueRetrievePropertiesEx": true,
	"QueryChangedDiskAreas":        true,
	"CurrentTime":                  true,
	"QueryDateTime":                true,
	"QueryEvents":                  true,
	"CreateContainerView":          true,
	"DestroyView":                  true,
}

type transientErr struct{ err error }

func (e *transientErr) Error() string { return e.err.Error() }
func (e *transientErr) Unwrap() error { return e.err }

func (c *Client) call(ctx context.Context, method, body string) (*node, error) {
	return c.callOpt(ctx, method, body, true)
}

func (c *Client) callOpt(ctx context.Context, method, body string, relogin bool) (*node, error) {
	reauthed := false
	for attempt := 0; ; attempt++ {
		gen := c.generation()
		start := time.Now()
		r, err := c.soap(ctx, method, body)
		c.traceSOAP(method, start, err)
		if err == nil {
			return r, nil
		}
		if relogin && !reauthed && IsFault(err, "NotAuthenticated") {
			reauthed = true
			if lerr := c.relogin(ctx, gen); lerr != nil {
				return nil, fmt.Errorf("%v; logging in again failed: %w", err, lerr)
			}
			continue
		}
		var te *transientErr
		if errors.As(err, &te) && idempotent[method] && attempt < c.retries && ctx.Err() == nil {
			c.logf("vmware: %s: %v (retrying)", method, te.err)
			if !sleepCtx(ctx, c.backoff<<uint(attempt)) {
				return nil, err
			}
			continue
		}
		return nil, err
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

const envelopeHead = `<?xml version="1.0" encoding="UTF-8"?>` +
	`<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
	`<soapenv:Body>`

const envelopeTail = `</soapenv:Body></soapenv:Envelope>`

func envelope(method, body string) []byte {
	return []byte(envelopeHead + "<" + method + ` xmlns="urn:vim25">` + body + "</" + method + ">" + envelopeTail)
}

// soap sends one request and returns the <MethodResponse> element.
func (c *Client) soap(ctx context.Context, method, body string) (*node, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.sdk, bytes.NewReader(envelope(method, body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", "urn:vim25/"+c.version)
	if ck := c.getCookie(); ck != "" {
		req.Header.Set("Cookie", "vmware_soap_session="+ck)
	}
	c.asked.Store(time.Now().Unix())
	resp, err := c.hc.Do(req)
	if err != nil {
		var tp *ErrThumbprint
		if errors.As(err, &tp) || ctx.Err() != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		return nil, &transientErr{fmt.Errorf("%s: %w", method, err)}
	}
	defer resp.Body.Close()
	c.takeCookie(resp)
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return nil, &transientErr{fmt.Errorf("%s: reading response: %w", method, err)}
	}
	root, perr := parseXML(bytes.NewReader(data))
	if perr != nil || root.Name != "Envelope" {
		e := fmt.Errorf("%s: HTTP %d from %s: %s", method, resp.StatusCode, c.sdk, snippet(data))
		if resp.StatusCode >= 500 || resp.StatusCode == 429 {
			return nil, &transientErr{e}
		}
		return nil, e
	}
	b := root.child("Body")
	if f := b.child("Fault"); f != nil {
		det := f.child("detail")
		var obj *node
		if det != nil && len(det.Kids) > 0 {
			obj = det.Kids[0]
		}
		ft := faultFrom(method, obj, f.str("faultstring"))
		if obj == nil {
			ft.Type = "SOAPFault"
			if code := f.str("faultcode"); code != "" {
				ft.Type = "SOAPFault(" + stripPrefix(code) + ")"
			}
		}
		return nil, ft
	}
	if b == nil || len(b.Kids) == 0 {
		return nil, fmt.Errorf("%s: empty SOAP body (HTTP %d)", method, resp.StatusCode)
	}
	return b.Kids[0], nil
}

func (c *Client) takeCookie(resp *http.Response) {
	for _, sc := range resp.Header.Values("Set-Cookie") {
		const k = "vmware_soap_session="
		i := strings.Index(sc, k)
		if i < 0 {
			continue
		}
		v := sc[i+len(k):]
		if j := strings.IndexByte(v, ';'); j >= 0 {
			v = v[:j]
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		c.cmu.Lock()
		c.cookie = v
		c.cmu.Unlock()
	}
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	if s == "" {
		s = "(empty body)"
	}
	return s
}
