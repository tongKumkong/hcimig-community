// Package nutanix is an agentless Nutanix AHV source. It talks to a Prism
// Element cluster through Nutanix's published REST APIs (standard library
// only) and reads a VM's disks without installing anything in the guest:
//
//  1. POST v2.0 /snapshots takes a crash-consistent snapshot of the VM;
//  2. POST v2.0 /images clones each disk of that snapshot into a temporary
//     disk image;
//  3. GET v3 /images/{uuid}/file downloads the image bytes, with HTTP Range
//     requests when the server honours them and as one forward stream with
//     a sliding window when it does not;
//  4. Session.Close deletes the images and the snapshot (DELETE v2.0
//     /images/{uuid} and /snapshots/{uuid}), also after errors and when the
//     context of the session is cancelled.
//
// Disks are read over iSCSI from a volume group cloned from the snapshot
// where the cluster has a Data Services IP (vg.go), through images else.
// What changed between two snapshots is asked where both are those of a
// protection domain (pd.go, changes.go, regions.go); without that every
// pass reads the whole disk, and only blocks that differ are sent.
//
// STATUS: run against one real cluster (AOS 7.3 on Prism Element; the
// versions really run are platform.TestedVersions, every other version
// gets "not tested with this version" in the source check). Written from
// the published OpenAPI specifications of Prism v2.0 and v3 and tested
// against a fake server shaped from them. The points the specifications
// leave open: that an image cloned from a snapshot disk through v2.0 on
// Prism Element can be downloaded through v3 on the same address; whether
// the download
// honours Range (both cases are handled); that the image size equals the
// VM disk size (checked, a mismatch fails); which vmdisk_uuid and
// snapshot_group_uuid an image clone of a snapshot disk needs; the units of
// vm_disk_info[].size and vm_disk_size (bytes assumed); and how a cluster
// formats error bodies (handled defensively).
//
// Point it at a Prism Element (cluster) address, https://<cluster or CVM
// IP>:9440. Prism Central is refused: Connect reads GET v2.0 /cluster and
// stops when cluster_functions contains MULTICLUSTER (which is what Prism
// Central reports), because the v2.0 VM, snapshot and image calls used here
// are Prism Element calls. A cluster that does not list kKvm (AHV) among its
// hypervisor_types is refused too: VMs of Nutanix clusters running ESXi or
// Hyper-V are managed by their hypervisor's own tools.
package nutanix

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hcimig/internal/tlscompat"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
)

// Prefix starts the name of every snapshot and image this package creates.
// The full form is "hcimig-<first 8 characters of the VM uuid>-<UTC time>".
const Prefix = "hcimig-"

// DefaultPort is the Prism port used when the URL names none.
const DefaultPort = "9440"

const (
	// v1Base has what the later versions leave out: a VM's figures (Load).
	v1Base = "/PrismGateway/services/rest/v1"
	v2Base = "/PrismGateway/services/rest/v2.0"
	v3Base = "/api/nutanix/v3"
	// v08Base is the older Prism Element API whose image upload takes the
	// bytes in the request body (collectorvm.go).
	v08Base = "/api/nutanix/v0.8"
)

// Config says how to reach a Prism Element cluster.
type Config struct {
	// URL is https://host, https://host:port or host (port 9440 by default).
	// A path, if any, is ignored. It must not contain a user name or
	// password.
	URL      string
	User     string
	Password string
	// Thumbprint pins the server certificate: the SHA-1 (40 hex digits) or
	// SHA-256 (64 hex digits) fingerprint of the leaf certificate, colons
	// optional.
	Thumbprint string
	// Insecure accepts any certificate when no Thumbprint is given. Without
	// Thumbprint and Insecure the certificate must be valid for the host
	// name under the system's trusted roots.
	Insecure bool
	// Timeout bounds one API request (default 5 minutes). Disk reads have
	// their own idle timeout (ReadTimeout, default 10 minutes without a
	// byte arriving).
	Timeout     time.Duration
	ReadTimeout time.Duration
	// Retries is how often a call that failed with a transport error, HTTP
	// 408, 429 or 5xx is repeated (default 5), with exponential backoff
	// starting at 500 ms (capped at 30 s).
	Retries int
	Logf    func(format string, args ...interface{})
	// Trace, if set, receives one debug event per API call (step
	// api.nutanix), task outcomes, and aggregated statistics of the disk
	// reads every 30 s (step nutanix.read).
	Trace *trace.Logger
	// ProbeDial overrides how Probe tries the iSCSI port (tests).
	ProbeDial func(ctx context.Context, addr string) (net.Conn, error)
}

// About describes the cluster (GET v2.0 /cluster).
type About struct {
	Name            string
	UUID            string
	Version         string
	FullVersion     string
	Hypervisors     []string // hypervisor_types, e.g. kKvm
	Functions       []string // cluster_functions, e.g. NDFS
	RegisteredToPC  bool     // is_registered_to_pc
	ExternalAddress string   // cluster_external_ipaddress
	// DataServices is the iSCSI Data Services IP of the cluster
	// (cluster_external_data_services_ipaddress), where volume groups
	// are reached on port 3260; empty when none is set.
	DataServices string
	// VolumesAddress is the same in a network of its own for iSCSI (network
	// segmentation of Volumes); empty for a cluster without one.
	VolumesAddress string
	Nodes          int // num_nodes: each runs a controller VM
}

// iscsiAddresses: where volume groups may be reached. A cluster with a network
// of its own for iSCSI serves it there, and often no longer at the ordinary
// address.
func (a About) iscsiAddresses() []string {
	var l []string
	for _, x := range []string{a.VolumesAddress, a.DataServices} {
		if x != "" && (len(l) == 0 || l[0] != x) {
			l = append(l, x)
		}
	}
	return l
}

// storage is the cluster as copies take turns by it. One that nobody named is
// called "Unnamed" by Nutanix, like every other one: then its address.
func (c *Client) storage() (name string, nodes int) {
	if name = c.about.Name; name == "" || strings.EqualFold(name, "Unnamed") {
		name = strings.TrimSuffix(strings.TrimPrefix(c.base, "https://"), ":9440")
	}
	return name, c.about.Nodes
}

// Client is a connection to one Prism Element cluster. It is safe for
// concurrent use. Every request carries HTTP basic authentication, and every
// JSON call the session cookies Prism gave (signin.go).
type Client struct {
	cfg   Config
	base  string // https://host:port
	hc    *http.Client
	about About
	sign  signIn

	// Tunables (tests shorten them).
	retries     int
	backoff     time.Duration
	pollMin     time.Duration
	pollMax     time.Duration
	alertGrace  time.Duration // how long a snapshot is waited for although the cluster raised an alert (pdwait.go)
	callTimeout time.Duration
	readTimeout time.Duration
	relogin     time.Duration // how long a lost iSCSI session is signed in to again

	rmu   sync.Mutex
	rstat readStats

	// confirmedSnap: per VM and owner, the uuid of the kept snapshot a
	// pass last asked changed regions since (it was named by the memo of a
	// pass that ended well). A hint for which kept snapshot to keep when
	// nothing better is known; lost when the process ends.
	kmu           sync.Mutex
	confirmedSnap map[string]string
	last          looked // under kmu (look.go)
	iscsiAt       string // under kmu: the iSCSI address that answered (vg.go)
	iscsiReads    bool   // under kmu: the last copy read its disks that way

	// How changed regions are asked for (regions.go); crtDead: the last
	// question ended because Prism answered nothing for its whole patience.
	crt     crtTune
	crtDead atomic.Bool
	// crtWhole: this cluster is asked about a disk in one question (errCrtNoEnd).
	crtWhole atomic.Bool

	// pdDir: "<cluster id>-<incarnation id>", the directory part of a
	// protection-domain snapshot's files (pd.go); "" when the cluster did
	// not say.
	pdDir string

	// pdMade: per VM and owner, the snapshot ids this process asked for in
	// a protection domain hcimig did not make (pd.go); only those are ever
	// deleted there.
	pdMade map[string][]string
	pdr    pdRoute // pdwait.go
}

type readStats struct {
	since    time.Time
	count    int64
	bytes    int64
	failures int64
	reopens  int64
	slowest  time.Duration
	slowOff  int64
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
	return strings.NewReplacer(":", "", " ", "", "-", "").Replace(s)
}

func newClient(cfg Config) (*Client, error) {
	raw := strings.TrimSpace(cfg.URL)
	if raw == "" {
		return nil, errors.New("nutanix: no server URL")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("nutanix: the server URL cannot be parsed")
	}
	if u.User != nil {
		return nil, errors.New("nutanix: the server URL must not contain a user name or password; use User and Password")
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("nutanix: server URL must use https, got scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("nutanix: no host in server URL %q", cfg.URL)
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), DefaultPort)
	}
	if cfg.User == "" || cfg.Password == "" {
		return nil, errors.New("nutanix: user name and password are required")
	}
	want := normThumb(cfg.Thumbprint)
	if want != "" && len(want) != 40 && len(want) != 64 {
		return nil, errors.New("nutanix: thumbprint must be a SHA-1 (40 hex digits) or SHA-256 (64 hex digits) fingerprint")
	}
	if _, err := hex.DecodeString(want); err != nil {
		return nil, errors.New("nutanix: thumbprint is not hexadecimal")
	}
	// The password never appears in any event, error or file.
	trace.Secret(cfg.Password, base64.StdEncoding.EncodeToString([]byte(cfg.User+":"+cfg.Password)))

	tc := &tls.Config{ServerName: u.Hostname()}
	switch {
	case want != "":
		tc.InsecureSkipVerify = true // verified below against the pin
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
	case cfg.Insecure:
		tc.InsecureSkipVerify = true
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     false,
	}
	tlscompat.Transport(tr, tc)
	c := &Client{
		cfg:         cfg,
		base:        "https://" + host,
		hc:          &http.Client{Transport: tr},
		sign:        signIn{waits: []time.Duration{5 * time.Second, 30 * time.Second}},
		retries:     5,
		backoff:     500 * time.Millisecond,
		pollMin:     500 * time.Millisecond,
		pollMax:     5 * time.Second,
		alertGrace:  45 * time.Second,
		callTimeout: 5 * time.Minute,
		readTimeout: 10 * time.Minute,
		relogin:     3 * time.Minute,
		crt:         crtDefaults(),
	}
	if cfg.Retries > 0 {
		c.retries = cfg.Retries
	}
	if cfg.Timeout > 0 {
		c.callTimeout = cfg.Timeout
	}
	if cfg.ReadTimeout > 0 {
		c.readTimeout = cfg.ReadTimeout
	}
	if tune != nil {
		tune(c)
	}
	return c, nil
}

// tune lets tests shorten backoff and polling before the first call.
var tune func(*Client)

// Connect checks the address, the certificate and the credentials with
// GET v2.0 /cluster, and refuses Prism Central and non-AHV clusters.
func Connect(cfg Config) (*Client, error) {
	return ConnectContext(context.Background(), cfg)
}

// ConnectContext is Connect with a context.
func ConnectContext(ctx context.Context, cfg Config) (*Client, error) {
	c, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	if err := c.readCluster(ctx); err != nil {
		c.hc.CloseIdleConnections()
		return nil, err
	}
	c.logf("nutanix: connected to cluster %q at %s (AOS %s)", c.about.Name, c.base, c.about.Version)
	return c, nil
}

type clusterDTO struct {
	Name            string   `json:"name"`
	UUID            string   `json:"uuid"`
	ClusterUUID     string   `json:"cluster_uuid"`
	Version         string   `json:"version"`
	FullVersion     string   `json:"full_version"`
	HypervisorTypes []string `json:"hypervisor_types"`
	Functions       []string `json:"cluster_functions"`
	RegisteredToPC  bool     `json:"is_registered_to_pc"`
	ExternalIP      string   `json:"cluster_external_ipaddress"`
	DataServicesIP  string   `json:"cluster_external_data_services_ipaddress"`
	VolumesAddress  textIf   `json:"segmented_iscsi_data_services_ipaddress"`
	// ID ("<uuid-ish>::<cluster id>") and the incarnation id name the
	// directory of a protection-domain snapshot (pd.go).
	ID          string      `json:"id"`
	Incarnation json.Number `json:"cluster_incarnation_id"`
	Nodes       num         `json:"num_nodes"`
}

func (c *Client) readCluster(ctx context.Context) error {
	var cl clusterDTO
	if _, err := c.call(ctx, "GET", v2Base, "/cluster", nil, nil, &cl); err != nil {
		return fmt.Errorf("nutanix: %s does not answer as a Prism Element cluster: %w", c.base, err)
	}
	c.about = About{Name: cl.Name, UUID: cl.UUID, Version: cl.Version, FullVersion: cl.FullVersion,
		Hypervisors: cl.HypervisorTypes, Functions: cl.Functions, RegisteredToPC: cl.RegisteredToPC, ExternalAddress: cl.ExternalIP,
		DataServices: strings.TrimSpace(cl.DataServicesIP), VolumesAddress: string(cl.VolumesAddress), Nodes: int(cl.Nodes)}
	if c.about.UUID == "" {
		c.about.UUID = cl.ClusterUUID
	}
	c.pdDir = pdDirName(cl.ID, cl.Incarnation)
	if cl.Name == "" && cl.UUID == "" && cl.ClusterUUID == "" && cl.Version == "" {
		return fmt.Errorf("nutanix: GET %s/cluster at %s answered without a cluster name, uuid or version; this is not a Prism Element v2.0 API", v2Base, c.base)
	}
	for _, f := range cl.Functions {
		if strings.EqualFold(f, "MULTICLUSTER") {
			return fmt.Errorf("nutanix: %s is Prism Central (cluster_functions includes MULTICLUSTER); connect to the Prism Element address of the cluster that runs the VM instead", c.base)
		}
	}
	if len(cl.HypervisorTypes) > 0 {
		ahv := false
		for _, h := range cl.HypervisorTypes {
			if strings.EqualFold(h, "kKvm") {
				ahv = true
			}
		}
		if !ahv {
			return fmt.Errorf("nutanix: cluster %q runs %s, not AHV (kKvm); only AHV VMs can be read through Prism. Use the VMware reader for ESXi clusters",
				cl.Name, strings.Join(cl.HypervisorTypes, ", "))
		}
	} else {
		c.logf("nutanix: cluster %q did not report hypervisor_types; assuming AHV", cl.Name)
	}
	return nil
}

// upgrading: an AOS upgrade runs on the cluster now.
func (c *Client) upgrading(ctx context.Context) bool {
	var cl struct {
		Now bool `json:"is_upgrade_in_progress"`
	}
	_, err := c.call(ctx, "GET", v2Base, "/cluster", nil, nil, &cl)
	return err == nil && cl.Now
}

// About returns what the cluster said about itself.
func (c *Client) About() About { return c.about }

// Close drops idle connections and flushes the read statistics.
func (c *Client) Close() error {
	c.hc.CloseIdleConnections()
	c.flushReads(true)
	return nil
}

// APIError is a failed API call: which call, what came back.
type APIError struct {
	Method  string
	Path    string // without query values
	Status  int    // HTTP status, 0 for a transport error
	Message string // Nutanix's error message, or a snippet of the body
	Err     error  // transport error, if any
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString(e.Method + " " + e.Path + ": ")
	switch {
	case e.Err != nil:
		b.WriteString(e.Err.Error())
	default:
		b.WriteString("HTTP " + strconv.Itoa(e.Status))
		if t := http.StatusText(e.Status); t != "" {
			b.WriteString(" " + t)
		}
		switch e.Status {
		case 401:
			b.WriteString(" (user name or password is wrong, or the account is locked)")
		case 403:
			b.WriteString(" (the user is not allowed to do this; a cluster admin role is needed for snapshots and images)")
		}
		if e.Message != "" {
			b.WriteString(": " + e.Message)
		}
	}
	return trace.Redact(b.String())
}

func (e *APIError) Unwrap() error { return e.Err }

// IsStatus reports whether err is an API error with one of the statuses.
func IsStatus(err error, codes ...int) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	for _, c := range codes {
		if ae.Status == c {
			return true
		}
	}
	return false
}

func transientStatus(code int) bool { return code >= 500 || code == 429 || code == 408 }

func transient(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	if ae.Err != nil {
		var tp *ErrThumbprint
		if errors.As(ae.Err, &tp) {
			return false
		}
		var ue x509.UnknownAuthorityError
		var he x509.HostnameError
		var ce x509.CertificateInvalidError
		if errors.As(ae.Err, &ue) || errors.As(ae.Err, &he) || errors.As(ae.Err, &ce) {
			return false
		}
		return true
	}
	return transientStatus(ae.Status)
}

// call makes one JSON API call with retries. Every call this package makes
// is safe to repeat: GETs, DELETEs (documented idempotent) and POSTs that
// carry their own uuid (documented idempotent). The path is the API path
// without query; query values are never logged.
func (c *Client) call(ctx context.Context, method, api, path string, q url.Values, body, out interface{}) (int, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, err
		}
	}
	refused := 0
	for attempt := 0; ; attempt++ {
		asked := time.Now()
		status, err := c.callOnce(ctx, method, api, path, q, payload, out)
		if err == nil {
			return status, nil
		}
		if IsStatus(err, 401) && refused < signInTries && c.signInAgain(ctx, asked) {
			refused++
			attempt--
			continue
		}
		if transient(err) && attempt < c.retries && ctx.Err() == nil {
			c.logf("nutanix: %v (retry %d of %d)", err, attempt+1, c.retries)
			if !sleepCtx(ctx, c.backoff<<uint(attempt)) {
				return status, err
			}
			continue
		}
		if attempt > 0 && transient(err) {
			return status, fmt.Errorf("giving up after %d attempts: %w", attempt+1, err)
		}
		return status, err
	}
}

func apiName(api string) string {
	switch api {
	case v3Base:
		return "v3"
	case v08Base:
		return "v0.8"
	}
	return "v2.0"
}

// callOnce makes one call. When a call with session cookies is refused it is
// repeated at once without them: the session may have ended.
func (c *Client) callOnce(ctx context.Context, method, api, path string, q url.Values, payload []byte, out interface{}) (int, error) {
	status, cookie, err := c.send(ctx, method, api, path, q, payload, out)
	if status == http.StatusUnauthorized && cookie {
		status, _, err = c.send(ctx, method, api, path, q, payload, out)
	}
	if err == nil {
		c.sign.okAt.Store(time.Now().UnixNano())
	}
	return status, err
}

// send is one request; cookie: it carried session cookies. A 401 ends the
// session they are of.
func (c *Client) send(ctx context.Context, method, api, path string, q url.Values, payload []byte, out interface{}) (status int, cookie bool, err error) {
	shown := apiName(api) + path
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()
	u := c.base + api + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, false, &APIError{Method: method, Path: shown, Err: err}
	}
	req.SetBasicAuth(c.cfg.User, c.cfg.Password)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	sent := c.sign.addCookies(req)
	cookie = sent != ""
	start := time.Now()
	resp, err := c.hc.Do(req)
	if err != nil {
		e := &APIError{Method: method, Path: shown, Err: err}
		c.traceCall(method, shown, q, 0, start, e.Error())
		return 0, cookie, e
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.sign.dropCookies(req, sent)
	} else {
		c.sign.keepCookies(req, resp)
	}
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if rerr != nil {
		e := &APIError{Method: method, Path: shown, Status: resp.StatusCode, Err: fmt.Errorf("reading the HTTP %d response: %w", resp.StatusCode, rerr)}
		c.traceCall(method, shown, q, resp.StatusCode, start, e.Error())
		return resp.StatusCode, cookie, e
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := &APIError{Method: method, Path: shown, Status: resp.StatusCode, Message: errorMessage(data)}
		c.traceCall(method, shown, q, resp.StatusCode, start, e.Message)
		return resp.StatusCode, cookie, e
	}
	if out != nil {
		if len(bytes.TrimSpace(data)) == 0 {
			e := &APIError{Method: method, Path: shown, Status: resp.StatusCode, Message: "empty response body where JSON was expected"}
			c.traceCall(method, shown, q, resp.StatusCode, start, e.Message)
			return resp.StatusCode, cookie, e
		}
		if err := json.Unmarshal(data, out); err != nil {
			e := &APIError{Method: method, Path: shown, Status: resp.StatusCode,
				Message: fmt.Sprintf("response is not the expected JSON (%v): %s", err, snippet(data))}
			c.traceCall(method, shown, q, resp.StatusCode, start, e.Message)
			return resp.StatusCode, cookie, e
		}
	}
	c.traceCall(method, shown, q, resp.StatusCode, start, "")
	return resp.StatusCode, cookie, nil
}

// traceCall records one API call: method, path, query parameter names (no
// values), status, duration and Nutanix's error message. Request bodies and
// headers are never recorded.
func (c *Client) traceCall(method, path string, q url.Values, status int, start time.Time, msg string) {
	tl := c.cfg.Trace
	if tl == nil {
		return
	}
	d := time.Since(start)
	f := trace.F{"method": method, "path": path, "status": status, "dur_ms": d.Milliseconds()}
	if len(q) > 0 {
		var keys []string
		for k := range q {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		f["query"] = strings.Join(keys, ",")
	}
	lvl := trace.Debug
	text := fmt.Sprintf("Nutanix %s %s: %d (%dms)", method, path, status, d.Milliseconds())
	if msg != "" {
		f["error"] = trace.Redact(msg)
		text += ": " + trace.Redact(msg)
		lvl = trace.Warn
		if status == 404 && method == "DELETE" {
			lvl = trace.Debug // already gone: expected during cleanup
		}
	}
	tl.Event(lvl, "api.nutanix", text, f)
}

// errorMessage pulls the human part out of a Nutanix error body: v2.0
// answers {"message": ..., "error_code": ...} style objects, v3 answers
// {"state":"ERROR","code":N,"message_list":[{"message":..,"reason":..}]}.
// Anything else is shown as a short snippet.
func errorMessage(data []byte) string {
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return snippet(data)
	}
	var parts []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		for _, p := range parts {
			if strings.Contains(p, s) {
				return
			}
		}
		parts = append(parts, s)
	}
	for _, k := range []string{"message", "detailed_message", "error_detail", "reason"} {
		if s, ok := m[k].(string); ok {
			add(s)
		}
	}
	if l, ok := m["message_list"].([]interface{}); ok {
		for _, it := range l {
			if mm, ok := it.(map[string]interface{}); ok {
				msg, _ := mm["message"].(string)
				rsn, _ := mm["reason"].(string)
				if rsn != "" && msg != "" {
					add(msg + " (" + rsn + ")")
				} else {
					add(msg)
					add(rsn)
				}
			}
		}
	}
	switch ec := m["error_code"].(type) {
	case float64:
		add(fmt.Sprintf("error code %d", int64(ec)))
	case map[string]interface{}:
		if code, ok := ec["code"].(float64); ok {
			add(fmt.Sprintf("error code %d", int64(code)))
		}
	}
	if len(parts) == 0 {
		return snippet(data)
	}
	return strings.Join(parts, "; ")
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	if s == "" {
		s = "(empty body)"
	}
	return trace.Redact(s)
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

// newUUID returns a random (version 4) UUID. Snapshots and images are
// created with a uuid chosen here, which the specification documents as
// making the POST idempotent, so a lost response can be retried and the
// object is known by uuid even when the task result is never seen.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("nutanix: no randomness: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// num accepts a JSON number or a numeric string.
type num int64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return fmt.Errorf("not a number: %s", s)
		}
		v = int64(f)
	}
	*n = num(v)
	return nil
}

// textIf is a text of an answer that hcimig can do without: something else in
// its place is no text, and no reason to refuse the whole answer.
type textIf string

func (t *textIf) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = textIf(strings.TrimSpace(s))
	}
	return nil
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
	if secs <= 0 {
		secs = 0.001
	}
	tl.Event(trace.Debug, "nutanix.read", fmt.Sprintf("disk reads: %d requests, %d bytes, %d failed, %d stream restarts, slowest %dms in %.0fs",
		st.count, st.bytes, st.failures, st.reopens, st.slowest.Milliseconds(), secs),
		trace.F{"requests": st.count, "bytes": st.bytes, "failures": st.failures, "stream_restarts": st.reopens,
			"slowest_ms": st.slowest.Milliseconds(), "slowest_offset": st.slowOff, "seconds": int64(secs),
			"mb_per_s": trace.Round(float64(st.bytes)/secs/1e6, 2)})
}

// noteRead adds one read to the statistics; a failed read is also recorded
// on its own.
func (c *Client) noteRead(image string, off int64, n int, d time.Duration, err error, reopen bool) {
	tl := c.cfg.Trace
	if tl == nil {
		return
	}
	c.rmu.Lock()
	st := &c.rstat
	if st.since.IsZero() {
		st.since = time.Now()
	}
	if reopen {
		st.reopens++
	} else {
		st.count++
		if err != nil {
			st.failures++
		} else {
			st.bytes += int64(n)
		}
		if d > st.slowest {
			st.slowest, st.slowOff = d, off
		}
	}
	c.rmu.Unlock()
	if err != nil {
		tl.Event(trace.Warn, "nutanix.read", fmt.Sprintf("reading %d bytes at offset %d of image %s failed: %v", n, off, image, err),
			trace.F{"offset": off, "length": n, "image": image, "error": trace.Redact(err.Error()), "dur_ms": d.Milliseconds()})
	}
	c.flushReads(false)
}
