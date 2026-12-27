// hcimig-report sends one first-start report of a migrated system to the
// hcimig manager. The adaptation puts it beside the first-start script, and
// it is removed with it. It exists because old systems cannot make the
// connection themselves: PowerShell 2.0 on a Windows 7 without updates never
// asks for TLS 1.2, and an old curl or wget cannot either, or cannot check
// the manager's certificate (lab, 2026-12-15).
//
// Usage: hcimig-report REPORT.CONF BODY.JSON
// (more of it: self.go, later.go, announce.go)
//
// It writes one line per address tried and ends with 0 (sent), 3 (the
// manager refused the report code) or 4 (not sent). Any other status means
// that it could not run here; the script then sends in its older way.
// It must build with the Go release for old systems (scripts/go.sh -legacy),
// and for Vista and Server 2008 with Go 1.10, the last one that runs there
// (bootimg/build.sh): nothing newer than that in here.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	sent    = 0
	refused = 3
	notSent = 4
	// maxURLs: as in the scripts; a first start is not held up for longer.
	maxURLs = 2
	maxFile = 1 << 20
)

func main() {
	if len(os.Args) > 2 && os.Args[1] == "self" {
		selfMain(os.Args[2:], os.Stdout)
		return
	}
	if len(os.Args) > 2 && os.Args[1] == "later" {
		os.Exit(laterMain(os.Args[2:], os.Stdout))
	}
	if len(os.Args) == 2 && os.Args[1] == "announce" {
		os.Exit(announceMain(os.Stdout))
	}
	if len(os.Args) == 4 && os.Args[1] == "look" {
		os.Exit(lookMain(os.Args[2], os.Args[3]))
	}
	if len(os.Args) != 3 {
		fmt.Println("usage: hcimig-report REPORT.CONF BODY.JSON")
		os.Exit(2)
	}
	os.Exit(run(os.Args[1], os.Args[2], os.Stdout))
}

func run(confPath, bodyPath string, out io.Writer) int {
	confText, err := readFile(confPath)
	if err != nil {
		fmt.Fprintln(out, "not sent: the report settings cannot be read")
		return notSent
	}
	body, err := readFile(bodyPath)
	if err != nil {
		fmt.Fprintln(out, "not sent: the report cannot be read")
		return notSent
	}
	rc, _ := deliver(parseConf(confText), body, out)
	return rc
}

// deliver sends body to the addresses of conf, in their order, until one
// has taken or refused it. answer: what the one that took it said.
func deliver(conf map[string]string, body []byte, out io.Writer) (rc int, answer []byte) {
	limit := 15 * time.Second
	if n, err := strconv.Atoi(conf["limit"]); err == nil && n > 0 && n <= 999 {
		limit = time.Duration(n) * time.Second
	}
	pins := map[string]bool{}
	for _, f := range strings.Fields(conf["fp"]) {
		pins[strings.ToLower(f)] = true
	}
	for i, u := range strings.Fields(conf["url"]) {
		if i == maxURLs {
			break
		}
		code, answer, err := post(u, conf["token"], pins, body, limit)
		switch {
		case err != nil:
			fmt.Fprintf(out, "not sent to %s: %s\n", u, oneLine(err.Error()))
		case code >= 200 && code < 300:
			fmt.Fprintf(out, "sent to %s (HTTP %d)\n", u, code)
			return sent, answer
		case code >= 400 && code < 500 && code != http.StatusTooManyRequests:
			fmt.Fprintf(out, "refused by %s (HTTP %d): the report code is not valid there any more\n", u, code)
			return refused, nil
		default:
			fmt.Fprintf(out, "not sent to %s: HTTP %d\n", u, code)
		}
	}
	return notSent, nil
}

func readFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ioutil.ReadAll(io.LimitReader(f, maxFile))
}

func parseConf(b []byte) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if i := strings.IndexByte(l, '='); i > 0 {
			m[l[:i]] = strings.TrimSpace(l[i+1:])
		}
	}
	return m
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// post sends the report over TLS 1.2 or newer. The manager's certificate is
// its own, so it is held to the fingerprints the job was given and to
// nothing else; the report code is written only after that. limit covers the
// whole exchange.
func post(base, token string, pins map[string]bool, body []byte, limit time.Duration) (code int, answer []byte, err error) {
	u, err := url.Parse(base + "/api/tools-report")
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return 0, nil, errors.New("not an https address")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	end := time.Now().Add(limit)
	raw, err := (&net.Dialer{Deadline: end}).Dial("tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return 0, nil, err
	}
	defer raw.Close()
	raw.SetDeadline(end)
	c := tls.Client(raw, &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // replaced by the fingerprint check below
		VerifyPeerCertificate: func(certs [][]byte, _ [][]*x509.Certificate) error {
			if len(certs) > 0 {
				sum := sha256.Sum256(certs[0])
				if pins[hex.EncodeToString(sum[:])] {
					return nil
				}
			}
			return errors.New("this is not the certificate of the manager that did the migration")
		},
	})
	if err := c.Handshake(); err != nil {
		return 0, nil, err
	}
	rq, err := http.NewRequest("POST", u.String(), bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	rq.Header.Set("Content-Type", "application/json")
	rq.Header.Set("Authorization", "HcimigTools "+token)
	rq.Header.Set("X-Hcimig-Time", time.Now().UTC().Format(time.RFC3339Nano)) // what the clock of this system shows
	rq.Close = true
	if err := rq.Write(c); err != nil {
		return 0, nil, err
	}
	rs, err := http.ReadResponse(bufio.NewReader(io.LimitReader(c, 64<<10)), rq)
	if err != nil {
		return 0, nil, err
	}
	defer rs.Body.Close()
	answer, _ = ioutil.ReadAll(rs.Body)
	return rs.StatusCode, answer, nil
}
