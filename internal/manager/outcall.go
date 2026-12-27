package manager

// Calls the manager makes to an address of the customer's: a notification
// webhook (notify.go) and a cutover hook (hooks.go); and to LINE, when an
// admin set that up for notifications (notifyline.go).
//
// The rules are the same for all:
//
//   - HTTPS only. The server's certificate is checked against the system's
//     certificate authorities, or against a pinned SHA-256 fingerprint when
//     one was given (a relay with a certificate of the customer's own
//     authority). Nothing is ever sent to a server that was not checked.
//   - The body is a JSON document; with a shared secret its HMAC-SHA256 is
//     in the header X-Hcimig-Signature ("sha256=<hex>"), so the receiver
//     can tell that the manager sent it and that it was not changed.
//   - A redirect is not followed (the answer counts as it is): a body is
//     never sent on to a place nobody typed.
//   - The whole address is a secret of its own (a chat tool's webhook
//     address carries its token in the path): it is kept with the platform
//     sign-ins (vault.go), never in the state, a log, the audit record or a
//     bundle. What is shown and recorded is outWhere: scheme, host and the
//     last characters.
//   - Every call has a time limit and runs outside the manager's lock.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// outRoots: the certificate authorities outgoing calls trust; nil = the
// system's (tests set their own).
var outRoots *x509.CertPool

// outAnswerMax: how much of an answer's body is read and kept.
const outAnswerMax = 600

// outCall is one call: a POST (postOut), or a question (getOut).
type outCall struct {
	URL         string
	Fingerprint string            // pinned SHA-256 of the server's certificate; "" = the system's authorities
	Secret      string            // signs the body when not ""
	Event       string            // X-Hcimig-Event; "": the other side knows nothing of hcimig, and gets none of its headers
	Header      map[string]string // what the other side asks for; never in a log
	Body        []byte
	Timeout     time.Duration
}

// outResult is what came back.
type outResult struct {
	ID     string // X-Hcimig-Delivery
	Status int    // 0: no HTTP answer
	Answer string // the first characters of the answer's body, one line
	Err    string // why there was no answer, in plain words
	Took   time.Duration
	raw    []byte // the beginning of the answer's body as it came
}

// ok: the server answered 2xx.
func (r outResult) ok() bool { return r.Status >= 200 && r.Status < 300 }

// words: the result as the record says it.
func (r outResult) words() string {
	switch {
	case r.Status == 0:
		return "no answer (" + r.Err + ")"
	case r.Answer != "":
		return fmt.Sprintf("HTTP %d after %s: %q", r.Status, r.Took.Round(time.Millisecond), r.Answer)
	}
	return fmt.Sprintf("HTTP %d after %s", r.Status, r.Took.Round(time.Millisecond))
}

// checkOutURL accepts an address the manager may post to.
func checkOutURL(s string) (*url.URL, error) {
	s = strings.TrimSpace(s)
	if len(s) > 2000 || strings.ContainsAny(s, " \r\n\t") {
		return nil, errors.New("the address must be one line without spaces, 2000 characters at most")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil, errors.New("the address must look like https://host/path")
	}
	if u.Scheme != "https" {
		return nil, errors.New("the address must start with https:// (hcimig sends nothing over a connection it cannot check)")
	}
	if u.User != nil {
		return nil, errors.New("do not put a user name or password into the address: use the shared secret")
	}
	return u, nil
}

// outWhere is how an address is shown and recorded: scheme and host, and
// the last characters of the rest when there is more.
func outWhere(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" {
		return ""
	}
	rest := strings.TrimPrefix(u.RequestURI(), "/")
	out := u.Scheme + "://" + u.Host
	switch {
	case rest == "":
		return out + "/"
	case utf8.RuneCountInString(rest) <= 4:
		return out + "/…"
	}
	r := []rune(rest)
	return out + "/…" + string(r[len(r)-4:])
}

// checkFingerprint accepts a SHA-256 fingerprint (64 hex digits, with or
// without colons) or nothing.
func checkFingerprint(s string) (string, error) {
	p := normFP(s)
	if p == "" {
		return "", nil
	}
	if len(p) != 64 {
		return "", errors.New("the certificate fingerprint must be its SHA-256: 64 hex digits (colons are fine)")
	}
	if _, err := hex.DecodeString(p); err != nil {
		return "", errors.New("the certificate fingerprint must be its SHA-256: 64 hex digits (colons are fine)")
	}
	return p, nil
}

// outTLS is the TLS setting of an outgoing call: the system's authorities
// (outRoots in tests), or exactly the pinned certificate.
func outTLS(serverName, fingerprint string) *tls.Config {
	cfg := &tls.Config{ServerName: serverName, RootCAs: outRoots, MinVersion: tls.VersionTLS12}
	if pin := normFP(fingerprint); pin != "" {
		// Pinned: the certificate itself is named, so its name and its
		// authority are not what is checked; its fingerprint is.
		cfg.InsecureSkipVerify = true
		cfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("the server showed no certificate")
			}
			sum := sha256.Sum256(raw[0])
			if got := hex.EncodeToString(sum[:]); got != pin {
				return fmt.Errorf("the server's certificate (SHA-256 %s) is not the pinned one (%s)", shortFP(got), shortFP(pin))
			}
			return nil
		}
	}
	return cfg
}

// outSign is the X-Hcimig-Signature of a body.
func outSign(secret string, body []byte) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write(body)
	return "sha256=" + hex.EncodeToString(h.Sum(nil))
}

// postOut makes the call. Never under m.mu.
func postOut(c outCall) outResult { return callOut(http.MethodPost, c) }

// getOut asks for a small document. Never under m.mu.
func getOut(c outCall) outResult { return callOut(http.MethodGet, c) }

func callOut(method string, c outCall) outResult {
	res := outResult{ID: proto.NewToken()[:16]}
	t0 := time.Now()
	u, err := checkOutURL(c.URL)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	if c.Timeout <= 0 {
		c.Timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: c.Timeout}).DialContext,
		TLSClientConfig:       outTLS(u.Hostname(), c.Fingerprint),
		TLSHandshakeTimeout:   c.Timeout,
		ResponseHeaderTimeout: c.Timeout,
		DisableKeepAlives:     true,
	}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(c.Body))
	if err != nil {
		res.Err = "the address cannot be used"
		return res
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "hcimig-manager")
	if c.Event != "" {
		req.Header.Set("X-Hcimig-Event", c.Event)
		req.Header.Set("X-Hcimig-Delivery", res.ID)
	}
	for k, v := range c.Header {
		req.Header.Set(k, v)
	}
	if c.Secret != "" {
		req.Header.Set("X-Hcimig-Signature", outSign(c.Secret, c.Body))
	}
	resp, err := cl.Do(req)
	res.Took = time.Since(t0)
	if err != nil {
		res.Err = outErrWords(err, u, c.Timeout)
		return res
	}
	defer resp.Body.Close()
	res.Status = resp.StatusCode
	res.raw, _ = io.ReadAll(io.LimitReader(resp.Body, outAnswerMax))
	res.Answer = outLine(trace.Redact(string(res.raw)), 300)
	res.Took = time.Since(t0)
	return res
}

// outErrWords says why a call got no answer without naming more of the
// address than its host.
func outErrWords(err error, u *url.URL, limit time.Duration) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return fmt.Sprintf("%s did not answer within %s", u.Host, limit.Round(time.Second))
	}
	msg := err.Error()
	// *url.Error carries the whole address: keep what follows it.
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		msg = ue.Err.Error()
	}
	msg = strings.ReplaceAll(msg, u.String(), u.Scheme+"://"+u.Host)
	if p := u.RequestURI(); len(p) > 1 {
		msg = strings.ReplaceAll(msg, p, "/…")
	}
	return u.Host + ": " + outLine(trace.Redact(msg), 200)
}

// oneLine makes text from outside fit a line of the record: no control
// characters, n characters at most.
func outLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	s = strings.Join(strings.Fields(s), " ")
	return truncRunes(s, n)
}

// ---------------------------------------------------------------------------
// Kept secrets (vault.go): an address or a shared secret by name. m.mu held.

func (m *Manager) secretGet(name string) string { return m.secrets[name] }

// secretSet keeps v under name ("" removes it) and writes the vault.
func (m *Manager) secretSet(name, v string) {
	if m.secrets == nil {
		m.secrets = map[string]string{}
	}
	if v == "" {
		if _, ok := m.secrets[name]; !ok {
			return
		}
		delete(m.secrets, name)
	} else {
		if m.secrets[name] == v {
			return
		}
		m.secrets[name] = v
	}
	m.vaultSave()
}

// secretDrop removes every kept secret whose name starts with prefix.
func (m *Manager) secretDrop(prefix string) {
	n := 0
	for k := range m.secrets {
		if strings.HasPrefix(k, prefix) {
			delete(m.secrets, k)
			n++
		}
	}
	if n > 0 {
		m.vaultSave()
	}
}

// secretMove renames every kept secret under one prefix to another.
func (m *Manager) secretMove(from, to string) {
	n := 0
	for k, v := range m.secrets {
		if strings.HasPrefix(k, from) {
			delete(m.secrets, k)
			m.secrets[to+strings.TrimPrefix(k, from)] = v
			n++
		}
	}
	if n > 0 {
		m.vaultSave()
	}
}
