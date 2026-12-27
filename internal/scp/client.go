// Package scp is a client for the OpenAPI of Sangfor Cloud Platform (SCP),
// the layer that manages several HCI clusters ("resource pools") and their
// tenants. hcimig uses it at cutover: the VM it made and copied on an HCI
// cluster is handed to an SCP tenant, put into the tenant's VM group and onto
// the tenant's network.
//
// What was run against a real SCP 6.12 (and is reproduced here call by call):
// AK/SK signing, the list calls, tasks, allocation of an HCI-made VM to a
// tenant (POST /janus/20190725/servers/{id}/allocation), one edit that sets
// group and VPC network (PUT /janus/20210725/servers/{id}), group creation,
// start and forced stop, the image list, making a private ISO image and
// uploading its file, and making a VM through SCP that boots from it
// (POST /janus/20210725/servers).
//
// Taken only from Sangfor's 6.10 OpenAPI document, not yet run on a real
// SCP: the user name + password sign-in (/janus/authenticate), putting a card
// on a classic switch (see Card), the rate-limit block answer (HTTP 429),
// UEFI and VirtIO disks in CreateServer, DeleteServer and DeleteImage.
package scp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hcimig/internal/askonce"
	"hcimig/internal/tlscompat"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
)

// Signing constants of the SCP OpenAPI (document §3.1.2, and what the real
// SCP 6.12 accepted).
const (
	signAlgorithm = "AWS4-HMAC-SHA256"
	signRegion    = "cn-south-1"
	signService   = "open-api"
	signedHeaders = "path;x-amz-date"
	amzDateFormat = "20060102T150405Z"
)

// Rate limits of the document (§2.2), per client address and per API: GET
// 600 a minute, every other method 100 a minute. Over it SCP blocks the
// address for about a minute.
const (
	DefaultReadsPerMinute  = 600
	DefaultWritesPerMinute = 100
	defaultBlockWait       = 65 * time.Second
	maxPageSize            = 100
)

// Config says how to reach SCP and how to sign in. Give either AccessKey and
// SecretKey, or User and Password.
type Config struct {
	// URL is https://host or https://host:port (a bare host means https).
	URL string

	// AK/SK (the document's "EC2" sign-in; recommended).
	AccessKey string
	SecretKey string

	// User name and password: the password is encrypted with SCP's public
	// key and exchanged for a token that lasts 24 hours.
	User     string
	Password string

	// Fingerprint pins SCP's certificate: the SHA-256 of the leaf
	// certificate as 64 hex digits, colons optional. This is the way to
	// trust SCP's own self-signed certificate.
	Fingerprint string
	// Insecure accepts any certificate when no Fingerprint is given. It
	// must be asked for: without Fingerprint and Insecure the certificate
	// must be valid for the host name under the system's trusted roots.
	Insecure bool

	// ServerName: the name SCP answers under, when URL gives its address
	// (a site without DNS whose SCP front routes by name): sent as the TLS
	// server name and the Host header; the certificate is checked (or
	// pinned) as for that name.
	ServerName string

	// Timeout bounds one HTTP request (default 60 s). TaskTimeout bounds
	// Wait (default 30 minutes); the context can end both sooner.
	Timeout     time.Duration
	TaskTimeout time.Duration
	// PollEvery is the interval of task polling (default 2 s).
	PollEvery time.Duration

	// ReadsPerMinute and WritesPerMinute pace the calls of this client
	// (defaults: the document's limits). BlockWait is how long to wait
	// when SCP answers that this address is over the limit (default 65 s,
	// SCP blocks "about a minute").
	ReadsPerMinute  int
	WritesPerMinute int
	BlockWait       time.Duration

	// UploadTimeout bounds one image upload (default 2 hours: a 200 MB
	// ISO took 53 s on a LAN, a slow link takes much longer).
	UploadTimeout time.Duration

	// Trace receives one debug event per call (method, path, HTTP status,
	// time, SCP's message). Never query values, bodies, keys or tokens.
	Trace *trace.Logger
}

// Client talks to one SCP. It is safe for concurrent use.
type Client struct {
	base   string
	host   string // Host header (Config.ServerName), "" = from base
	hc     *http.Client
	ak, sk string
	user   string
	pass   string
	tr     *trace.Logger

	timeout     time.Duration
	taskTimeout time.Duration
	pollEvery   time.Duration
	blockWait   time.Duration
	uploadTime  time.Duration

	authMu sync.Mutex
	token  string

	readPace  pacer
	writePace pacer

	// leaves: SCP carried out the last order whose end is known and left its
	// task on "waiting" (follow).
	leaves atomic.Bool
	// looking: so many VMs are looked for by their names now; vmPages: the pages of SCP's last
	// list of VMs (Named).
	looking atomic.Int32
	vmPages atomic.Int32
	// waiting: so many orders wait for their tasks now; tasks is what they share then, and
	// noTasks (Unix time in ns) until when they do without it (taskReader).
	waiting   atomic.Int32
	tasks     askonce.Answers[newestTasks]
	noTasks   atomic.Int64
	tasksSlow atomic.Bool  // the last list took far longer than a task by itself
	taskTook  atomic.Int64 // how long SCP last took to show one task by itself
	// wholeUpload: images go by the documented path (uploadPath): this SCP
	// refused the other one, or an upload by it broke off.
	wholeUpload atomic.Bool
	// placeAlone: SCP refused the group and the networks of a VM in the order that switches it
	// to its own disk (SwitchOptions.Nets).
	placeAlone atomic.Bool

	// portSizes: disks whose port said another size than the platform's
	// record (ports.go), by "<VM>/<disk>".
	portSizes sync.Map

	space  atomic.Value // *spaceguard.Config, for the notes of SourceInventory (space.go)
	seenMu sync.Mutex
	seen   *storesSeen // the datastores as they were read last, for SourceLook

	lately lately                             // the VMs' records as they were last read (lately.go)
	lists  askonce.Answers[[]json.RawMessage] // what creations share (lists.go)
	ahead  chan struct{}                      // a place for each page that is asked for ahead (pages)

	now func() time.Time // the signing clock (tests fix it)
}

// New checks the configuration and prepares a client. It does not contact
// SCP: with a user name and password the sign-in happens on the first call
// (or call SignIn to do it now).
func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if base == "" {
		return nil, errors.New("scp: no SCP address given")
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("scp: %q is not a usable SCP address (expected https://host)", cfg.URL)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("scp: the SCP address must use https, not %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("scp: put the user name and password in their own fields, not in the address")
	}
	base = u.Scheme + "://" + u.Host
	hasKeys := cfg.AccessKey != "" || cfg.SecretKey != ""
	hasUser := cfg.User != "" || cfg.Password != ""
	switch {
	case hasKeys && hasUser:
		return nil, errors.New("scp: give either an access key pair or a user name and password, not both")
	case hasKeys && (cfg.AccessKey == "" || cfg.SecretKey == ""):
		return nil, errors.New("scp: both the access key (AK) and the secret key (SK) are needed")
	case hasUser && (cfg.User == "" || cfg.Password == ""):
		return nil, errors.New("scp: both the user name and the password are needed")
	case !hasKeys && !hasUser:
		return nil, errors.New("scp: no credentials: give an access key pair (AK/SK) or a user name and password")
	}
	// Never in any event, error or file.
	trace.Secret(cfg.SecretKey, cfg.Password)

	sni := u.Hostname()
	if s := strings.TrimSpace(cfg.ServerName); s != "" {
		sni = s
	}
	tc, err := tlsConfig(sni, cfg.Fingerprint, cfg.Insecure)
	if err != nil {
		return nil, err
	}
	c := &Client{
		base: base, host: strings.TrimSpace(cfg.ServerName), ak: cfg.AccessKey, sk: cfg.SecretKey, user: cfg.User, pass: cfg.Password, tr: cfg.Trace,
		timeout:     orDuration(cfg.Timeout, 60*time.Second),
		taskTimeout: orDuration(cfg.TaskTimeout, 30*time.Minute),
		pollEvery:   orDuration(cfg.PollEvery, 2*time.Second),
		blockWait:   orDuration(cfg.BlockWait, defaultBlockWait),
		uploadTime:  orDuration(cfg.UploadTimeout, 2*time.Hour),
		readPace:    newPacer(orInt(cfg.ReadsPerMinute, DefaultReadsPerMinute)),
		writePace:   newPacer(orInt(cfg.WritesPerMinute, DefaultWritesPerMinute)),
		ahead:       make(chan struct{}, pagesAhead),
		now:         time.Now,
	}
	c.hc = &http.Client{Timeout: c.timeout, Transport: tlscompat.Transport(&http.Transport{
		Proxy:               nil, // SCP sits on the management network
		DialContext:         (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 30 * time.Second,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
		// Only an image's upload asks first whether it may be sent.
		ExpectContinueTimeout: 5 * time.Second,
	}, tc)}
	return c, nil
}

func orDuration(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

func orInt(n, def int) int {
	if n <= 0 {
		return def
	}
	return n
}

// tlsConfig pins the certificate when a fingerprint is given, accepts any
// certificate only when Insecure was asked for, and otherwise verifies it
// the ordinary way.
func tlsConfig(host, fingerprint string, insecure bool) (*tls.Config, error) {
	want := strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(fingerprint)))
	tc := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	switch {
	case want != "":
		if b, err := hex.DecodeString(want); err != nil || len(b) != sha256.Size {
			return nil, errors.New("scp: the certificate fingerprint must be a SHA-256 fingerprint (64 hex digits, colons optional)")
		}
		tc.InsecureSkipVerify = true // verified below against the pin
		tc.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("SCP presented no certificate")
			}
			sum := sha256.Sum256(raw[0])
			if got := hex.EncodeToString(sum[:]); got != want {
				return fmt.Errorf("SCP's certificate (SHA-256 %s) does not match the configured fingerprint %s: if SCP's certificate was replaced, check the new one and update the fingerprint", got, want)
			}
			return nil
		}
	case insecure:
		tc.InsecureSkipVerify = true
	}
	return tc, nil
}

// ---------------------------------------------------------------------------
// Errors

// SignInRefused: SCP answered the sign-in with user name and password and
// said no (a wrong password, a locked account, two-factor sign-in). A
// caller that holds the password stops trying it.
type SignInRefused struct{ Err error }

func (e *SignInRefused) Error() string { return e.Err.Error() }
func (e *SignInRefused) Unwrap() error { return e.Err }

// Error is a refusal by SCP: the HTTP status, SCP's code and its message
// kept verbatim (SCP's messages name what is wrong; they are often Chinese).
type Error struct {
	Method, Path string
	Status       int
	Code         int
	Message      string
}

func (e *Error) Error() string {
	msg := e.Message
	if msg == "" {
		msg = "no message"
	}
	hint := ""
	switch e.Status {
	case http.StatusUnauthorized:
		hint = " (SCP did not accept the credentials: check the access key pair or the user name and password, and that this computer's clock is right: a signature is valid for 15 minutes)"
	case http.StatusForbidden:
		hint = " (the account lacks the permission for this operation in SCP)"
	case http.StatusNotFound:
		hint = " (SCP does not know this object or this API: check the id, and that SCP is 6.10 or newer)"
	}
	return fmt.Sprintf("SCP refused %s %s: %s (HTTP %d, code %d)%s", e.Method, e.Path, msg, e.Status, e.Code, hint)
}

// IsNotFound reports whether err is SCP answering 404.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// Refused reports whether SCP said no to what an order asks for: not that it gave no answer,
// that the account may not, or that something else is under way there.
func Refused(err error) bool {
	var e *Error
	return !Later(err) && (errors.As(err, new(*TaskError)) || errors.As(err, &e) && (e.Status == http.StatusBadRequest || e.Status == http.StatusConflict))
}

// notSCP begins what is said of an answer that did not come from SCP itself.
const notSCP = "an answer that is not SCP's JSON"

// noSuch: the 404 is SCP's own word. What stands in front of SCP may answer so for
// everything while SCP starts: without its JSON, or without a code in it.
func noSuch(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound && e.Code != 0 && !strings.HasPrefix(e.Message, notSCP)
}

// notThere: SCP does not have what it was asked for by its id: 404, or as 6.12 says
// it of a disk port that was given back, HTTP 500 to a read and 400 to an order,
// "The disk resource (...) does not exist." (2026-12-25).
func notThere(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	said := strings.ToLower(e.Message)
	return e.Status == http.StatusNotFound || (strings.Contains(said, "does not exist") || strings.Contains(said, "不存在")) && !strings.Contains(said, "matching query") && !busy(said)
}

// ---------------------------------------------------------------------------
// Loosely typed numbers

// num is a number SCP sends as an int, a float or a string ("1", "",
// null). Fractions are kept; empty text and null are 0.
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		*n = 0
		return nil
	}
	s = strings.TrimSpace(strings.Trim(s, `"`))
	if s == "" {
		*n = 0
		return nil
	}
	switch strings.ToLower(s) {
	case "true":
		*n = 1
		return nil
	case "false":
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("expected a number, got %s", trim(s, 40))
	}
	*n = num(f)
	return nil
}

func (n num) Int() int     { return int(n) }
func (n num) Int64() int64 { return int64(n) }

// str is text that SCP may send as a number or null.
type str string

func (s *str) UnmarshalJSON(b []byte) error {
	t := strings.TrimSpace(string(b))
	if t == "null" {
		*s = ""
		return nil
	}
	var v string
	if json.Unmarshal(b, &v) == nil {
		*s = str(v)
		return nil
	}
	*s = str(strings.Trim(t, `"`))
	return nil
}

func trim(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// ---------------------------------------------------------------------------
// Pacing

// pacer spaces calls of one kind so this client stays under SCP's limit.
type pacer struct {
	mu    sync.Mutex
	every time.Duration
	next  time.Time
}

func newPacer(perMinute int) pacer { return pacer{every: time.Minute / time.Duration(perMinute)} }

func (p *pacer) wait(ctx context.Context) error {
	p.mu.Lock()
	now := time.Now()
	at := p.next
	if at.Before(now) {
		at = now
	}
	p.next = at.Add(p.every)
	p.mu.Unlock()
	return sleep(ctx, time.Until(at))
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ---------------------------------------------------------------------------
// Signing

// sign returns the Authorization header for one request, as the document's
// Postman script and the real SCP 6.12 do it: the canonical request holds
// method, path (no query string), an empty query, the x-amz-date header,
// the signed header names "path;x-amz-date" and the SHA-256 of the body.
func sign(ak, sk, method, path string, body []byte, t time.Time) (auth, amzDate string) {
	bodySum := sha256.Sum256(body)
	return signSum(ak, sk, method, path, hex.EncodeToString(bodySum[:]), t)
}

// signSum is sign with the body's SHA-256 (hex) already computed, for a
// body that is streamed (an image upload).
func signSum(ak, sk, method, path, bodySum string, t time.Time) (auth, amzDate string) {
	t = t.UTC()
	amzDate = t.Format(amzDateFormat)
	day := t.Format("20060102")
	canon := strings.Join([]string{method, path, "", "x-amz-date:" + amzDate + "\n", signedHeaders, bodySum}, "\n")
	canonSum := sha256.Sum256([]byte(canon))
	scope := day + "/" + signRegion + "/" + signService + "/aws4_request"
	toSign := strings.Join([]string{signAlgorithm, amzDate, scope, hex.EncodeToString(canonSum[:])}, "\n")
	k := hmacSHA256([]byte("AWS4"+sk), day)
	k = hmacSHA256(k, signRegion)
	k = hmacSHA256(k, signService)
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	return fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s", signAlgorithm, ak, scope, signedHeaders, sig), amzDate
}

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

func newClientToken() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ---------------------------------------------------------------------------
// Calls

// transientUnit: the pause before a call is sent again by itself is this
// times the number of the attempt. Var for tests.
var transientUnit = time.Second

// againUnit is transientUnit, or half a poll where the caller polls faster
// than by default (tests).
func (c *Client) againUnit() time.Duration {
	if u := c.pollEvery / 2; u < transientUnit {
		return u
	}
	return transientUnit
}

// envelope is SCP's common answer {code, message, data}.
type envelope struct {
	Code    num             `json:"code"`
	Message str             `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// call performs one API request and decodes the "data" member into out
// (nil: ignore it). query goes into the URL; body is sent as JSON.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, body, out interface{}) error {
	var raw []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		raw = b
	}
	write := method != http.MethodGet
	if write {
		c.lately.ordered(path)
	}
	clientToken := ""
	if method == http.MethodPost || method == http.MethodPut {
		clientToken = newClientToken()
	}
	reauthed, resent, blocks, transient := false, false, 0, 0
	// How often a read is repeated by itself, and for how long at least.
	repeats, stay, alone := 3, patience(ctx), ctx.Value(singlyKey{}) != nil
	if alone {
		repeats, stay = 0, 0
	}
	asked := time.Now()
	for {
		pace := &c.readPace
		if write {
			pace = &c.writePace
		}
		if err := pace.wait(ctx); err != nil {
			return err
		}
		start := time.Now()
		status, env, err := c.once(ctx, method, path, query, raw, clientToken)
		// An attempt that is sent again by itself is a detail for the
		// diagnostics, not a warning in the job's log: only the last word is.
		// A sign-in that SCP refused is not tried again with the same
		// password: a few more, and SCP locks the account.
		var no *SignInRefused
		refusedUser := errors.As(err, &no)
		waits := !write && time.Since(asked) < stay
		away := err == nil && (status >= 500 || silence(status, env))
		again := ctx.Err() == nil && ((err != nil && !refusedUser && !certificateError(err) && ((!write && transient < repeats) || waits || (write && !resent))) ||
			(away && !write && (transient < repeats || waits && silence(status, env))))
		c.traceCall(method, path, status, env, err, time.Since(start), again || alone && !refusedUser && (err != nil || away))
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// No answer. A read is repeated freely; a write once, with
			// the same X-Client-Token, so SCP refuses it should the first
			// one have arrived after all.
			if refusedUser {
				return err
			}
			if certificateError(err) {
				return fmt.Errorf("SCP's certificate was not accepted for %s: %v", c.base, err)
			}
			if (!write && (transient < repeats || time.Since(asked) < stay)) || (write && !resent) {
				transient++
				resent = resent || write
				if err := sleep(ctx, time.Duration(least(transient, 5))*c.againUnit()); err != nil {
					return err
				}
				continue
			}
			return &NoAnswerError{Msg: fmt.Sprintf("SCP did not answer %s %s: %v", method, path, err)}
		case status == http.StatusTooManyRequests && resent:
			return &NoAnswerError{Msg: fmt.Sprintf("SCP did not answer %s %s and refused its repeat (HTTP 429): the first one may have gone through: look in SCP's operation log before trying again", method, path)}
		case status == http.StatusTooManyRequests:
			// This address is over SCP's limit and blocked for about a
			// minute. Wait it out and send again; a fresh client token
			// because the blocked request was not carried out.
			if blocks >= 3 {
				return c.refusal(method, path, status, env)
			}
			blocks++
			c.tr.Event(trace.Warn, "api.scp", fmt.Sprintf("SCP rate limit reached on %s %s: waiting %s before sending again", method, path, c.blockWait),
				trace.F{"method": method, "path": path, "wait_s": c.blockWait.Seconds()})
			if err := sleep(ctx, c.blockWait); err != nil {
				return err
			}
			if clientToken != "" {
				clientToken = newClientToken()
			}
			continue
		case status == http.StatusUnauthorized && c.user != "" && !reauthed:
			// The token lasts 24 hours: sign in again, once.
			reauthed = true
			c.authMu.Lock()
			c.token = ""
			c.authMu.Unlock()
			continue
		case away && !write && (transient < repeats || silence(status, env) && time.Since(asked) < stay):
			transient++
			if err := sleep(ctx, time.Duration(least(transient, 5))*c.againUnit()); err != nil {
				return err
			}
			continue
		case silence(status, env):
			// A server in front of SCP answers for it: SCP itself did not. Or
			// SCP does not say what became of an order, or cannot say now what
			// it was asked.
			said := trace.Redact(strings.TrimSpace(string(env.Message)))
			msg := strings.TrimSpace(fmt.Sprintf("SCP did not answer %s %s: HTTP %d %s", method, path, status, said))
			if status < 500 {
				msg += " (SCP may be overloaded; when every call ends like this, check this computer's clock: a signature is valid for 15 minutes)"
			}
			return &NoAnswerError{Msg: msg, Own: status >= 500 && (status < 502 || status > 504) && !busy(said)}
		case status >= 300 || env.Code.Int() != 0:
			return c.refusal(method, path, status, env)
		}
		if out == nil || len(env.Data) == 0 || string(env.Data) == "null" {
			return nil
		}
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("SCP answered %s %s in a form this version of hcimig does not understand: %v", method, path, err)
		}
		return nil
	}
}

// NoAnswerError: SCP did not answer a call, which is not its no. Whether a
// change it was asked for was made is not known: a caller that can reads
// the VM back.
type NoAnswerError struct {
	Msg string
	Own bool // see OwnError
}

func (e *NoAnswerError) Error() string { return e.Msg }

// Unanswered: what became of a call or of its task is not known: SCP did
// not answer, or no longer shows the task.
func Unanswered(err error) bool {
	var na *NoAnswerError
	var tl *TaskLostError
	return errors.As(err, &na) || errors.As(err, &tl)
}

// OwnError: SCP answered an order with an error of its own making, most often an
// exception of its program, and does not say that it is busy. It may have begun the
// order. Where it shows nothing of it either, that was its no: the same order gets
// the same answer.
func OwnError(err error) bool {
	var na *NoAnswerError
	return errors.As(err, &na) && na.Own
}

// Unsure: after this error SCP may have done what it was asked to, or may still
// do it. There was no answer, no word on the task, or an error of SCP's own
// making (silence). Only its no, or a call that never reached it, is none.
func Unsure(err error) bool {
	switch {
	case err == nil, errors.As(err, new(*Error)), errors.As(err, new(*TaskError)), errors.As(err, new(*SignInRefused)), certificateError(err):
		return false
	}
	return true
}

// silence: an answer that does not say what became of the call. A server in
// front of SCP says that SCP does not answer it (502 to 504), or the error is of
// SCP's own making. An order may be under way all the same then: SCP 6.12
// answered three power orders with HTTP 500 after half a minute, and their tasks
// had begun before that (2026-12-25). Its text is an exception of its program,
// or "Service is unavailable, possibly because system is busy". Only a text that
// names why SCP will not do it is its no. The same night it answered an order with
// HTTP 403 "Request timed out": no word about a permission either.
func silence(status int, env envelope) bool {
	said := strings.ToLower(string(env.Message))
	if status < 500 {
		// SCP 6.12 answers an error inside itself with HTTP 400 and, in place of the reason,
		// "<attribute 'message' of 'exceptions.BaseException' objects>" (the lab, 2026-12-27).
		return status == http.StatusRequestTimeout || strings.Contains(said, "of 'exceptions.baseexception' objects") ||
			status == http.StatusForbidden && (strings.Contains(said, "timed out") || strings.Contains(said, "timeout") || strings.Contains(said, "超时"))
	}
	for _, no := range []string{"does not exist", "is invalid", "not allowed", "not support", "insufficient", "quota", "不存在", "不允许", "不支持", "不足", "配额"} {
		if strings.Contains(said, no) && !strings.Contains(said, "matching query") {
			return status >= 502 && status <= 504
		}
	}
	return true
}

// busy: SCP says that it has too much to do just now.
func busy(said string) bool {
	said = strings.ToLower(said)
	for _, w := range []string{"busy", "unavailable", "timeout", "timed out", "try again later", "繁忙", "不可用", "超时", "稍后"} {
		if strings.Contains(said, w) {
			return true
		}
	}
	return false
}

type singlyKey struct{}

// singly makes call send a read once instead of repeating it: for who goes on
// asking anyway, and has something else to look at in between.
func singly(ctx context.Context) context.Context {
	return context.WithValue(ctx, singlyKey{}, true)
}

type patienceKey struct{}

// Patient makes the questions asked with the context go on for d while SCP
// does not answer them (its services restart, the line drops): for a step
// that changes a VM, where giving up costs more than waiting.
func Patient(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, patienceKey{}, d)
}

func patience(ctx context.Context) time.Duration {
	d, _ := ctx.Value(patienceKey{}).(time.Duration)
	return d
}

func least(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// certificateError is a TLS refusal: sending again cannot help.
func certificateError(err error) bool {
	s := err.Error()
	return strings.Contains(s, "certificate") || strings.Contains(s, "x509:") || strings.Contains(s, "tls:")
}

func (c *Client) refusal(method, path string, status int, env envelope) error {
	return &Error{Method: method, Path: path, Status: status, Code: env.Code.Int(), Message: trace.Redact(strings.TrimSpace(string(env.Message)))}
}

// once sends one request. A transport error is returned as err; an answer
// (whatever its status) as status and envelope.
func (c *Client) once(ctx context.Context, method, path string, query url.Values, raw []byte, clientToken string) (int, envelope, error) {
	var env envelope
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if raw != nil {
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, env, err
	}
	if c.host != "" {
		req.Host = c.host
	}
	req.Header.Set("Accept", "application/json")
	if raw != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if clientToken != "" {
		req.Header.Set("X-Client-Token", clientToken)
	}
	if c.sk != "" {
		auth, date := sign(c.ak, c.sk, method, req.URL.EscapedPath(), raw, c.now())
		req.Header.Set("Authorization", auth)
		req.Header.Set("X-Amz-Date", date)
	} else if path != "/janus/public-key" && path != "/janus/authenticate" {
		tok, err := c.ensureToken(ctx)
		if err != nil {
			return 0, env, err
		}
		req.Header.Set("Authorization", "Token "+tok)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, env, errors.New(trace.Redact(err.Error()))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return 0, env, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return resp.StatusCode, env, nil // 204 and friends
	}
	if json.Unmarshal(b, &env) != nil {
		env = envelope{Code: -1, Message: str(fmt.Sprintf(notSCP+" (%s): is the address that of SCP's console?", trim(strings.TrimSpace(string(b)), 120)))}
		if resp.StatusCode < 300 {
			return http.StatusBadGateway, env, nil
		}
	}
	return resp.StatusCode, env, nil
}

func (c *Client) traceCall(method, path string, status int, env envelope, err error, d time.Duration, again bool) {
	if c.tr == nil {
		return
	}
	f := trace.F{"method": method, "path": path, "status": status, "dur_ms": d.Milliseconds()}
	if m := strings.TrimSpace(string(env.Message)); m != "" {
		f["scp_message"] = m
	}
	lvl, msg := trace.Debug, fmt.Sprintf("SCP %s %s -> %d (%dms)", method, path, status, d.Milliseconds())
	if err != nil {
		lvl, msg = trace.Warn, msg+": "+err.Error()
		f["error"] = err.Error()
	} else if status >= 300 || env.Code.Int() != 0 {
		lvl = trace.Warn
	}
	if again {
		lvl, msg = trace.Debug, msg+" (asked again)"
		f["again"] = true
	}
	c.tr.Event(lvl, "api.scp", msg, f)
}

// ---------------------------------------------------------------------------
// User name + password sign-in (document §2.6.2)

// SignIn exchanges the user name and password for a token now. With an
// access key pair it does nothing.
func (c *Client) SignIn(ctx context.Context) error {
	if c.sk != "" {
		return nil
	}
	_, err := c.ensureToken(ctx)
	return err
}

func (c *Client) ensureToken(ctx context.Context) (string, error) {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	if c.token != "" {
		return c.token, nil
	}
	tok, err := c.authenticate(ctx)
	if err != nil {
		return "", err
	}
	c.token = tok
	return tok, nil
}

func (c *Client) authenticate(ctx context.Context) (string, error) {
	// The modulus answers without signing in. The document shows it both
	// inside the envelope and bare; accept either.
	status, env, err := c.once(ctx, http.MethodGet, "/janus/public-key", nil, nil, "")
	c.traceCall(http.MethodGet, "/janus/public-key", status, env, err, 0, false)
	if err != nil {
		return "", fmt.Errorf("reading SCP's public key: %v", err)
	}
	if status >= 300 || env.Code.Int() != 0 {
		return "", fmt.Errorf("reading SCP's public key: %v", c.refusal(http.MethodGet, "/janus/public-key", status, env))
	}
	var pk struct {
		PublicKey string `json:"public_key"`
	}
	json.Unmarshal(env.Data, &pk)
	modulus := strings.TrimSpace(strings.ReplaceAll(pk.PublicKey, `\n`, ""))
	n, ok := new(big.Int).SetString(modulus, 16)
	if !ok || n.BitLen() < 512 {
		return "", errors.New("SCP returned a public key this version of hcimig cannot use: sign in with an access key pair (AK/SK) instead")
	}
	enc, err := rsa.EncryptPKCS1v15(rand.Reader, &rsa.PublicKey{N: n, E: 0x10001}, []byte(c.pass))
	if err != nil {
		return "", errors.New("the password is too long for SCP's public key")
	}
	body := map[string]interface{}{"auth": map[string]interface{}{"passwordCredentials": map[string]string{
		"username": c.user, "password": hex.EncodeToString(enc)}}}
	raw, _ := json.Marshal(body)
	status, env, err = c.once(ctx, http.MethodPost, "/janus/authenticate", nil, raw, newClientToken())
	c.traceCall(http.MethodPost, "/janus/authenticate", status, env, err, 0, false)
	if err != nil {
		return "", fmt.Errorf("signing in to SCP: %v", err)
	}
	if status >= 300 || env.Code.Int() != 0 {
		e := fmt.Errorf("SCP refused the sign-in of user %q: %s (HTTP %d): check the user name and password; an account with two-factor sign-in needs an access key pair instead",
			c.user, orText(trace.Redact(strings.TrimSpace(string(env.Message))), "no message"), status)
		if status < 500 {
			return "", &SignInRefused{Err: e} // SCP's own answer, not a server fault
		}
		return "", e
	}
	var a struct {
		Access struct {
			Token struct {
				ID string `json:"id"`
			} `json:"token"`
		} `json:"access"`
	}
	if json.Unmarshal(env.Data, &a) != nil || a.Access.Token.ID == "" {
		return "", errors.New("SCP accepted the sign-in but returned no token in a form this version of hcimig understands")
	}
	trace.Secret(a.Access.Token.ID)
	c.tr.Event(trace.Debug, "api.scp", "signed in to SCP "+c.base+" as "+c.user, trace.F{"user": c.user})
	return a.Access.Token.ID, nil
}

func orText(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}
