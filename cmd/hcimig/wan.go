package main

// Talking to a manager at another site: an outbound proxy (HTTPS_PROXY /
// NO_PROXY, or --proxy), reconnects with jittered backoff, and the data
// dialer that reaches the manager's relay through its public listener.

import (
	"flag"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// proxySetting is --proxy (or HCIMIG_PROXY); "" = HTTPS_PROXY/NO_PROXY.
// Read by every request's transport, from many goroutines: kept in an
// atomic.Value (proxyNow / proxySet).
var proxySetting atomic.Value

func proxyNow() string {
	s, _ := proxySetting.Load().(string)
	return s
}

func proxySet(s string) { proxySetting.Store(s) }

// proxyFlag adds --proxy to a command's flags.
func proxyFlag(fs *flag.FlagSet) *string {
	return fs.String("proxy", envOr("HCIMIG_PROXY", ""), "HTTP proxy for reaching the manager, http://[user:password@]host:port (default: HTTPS_PROXY / NO_PROXY from the environment)")
}

// setProxy validates and remembers the proxy. The password is a secret: it
// is registered for masking and handed to child processes only through the
// environment (HCIMIG_PROXY), never on a command line.
func setProxy(p string) {
	p = strings.TrimSpace(p)
	if p == "" {
		return
	}
	u, err := url.Parse(p)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "") {
		fatal("--proxy: give http://[user:password@]host:port")
	}
	if u.Scheme == "" {
		u.Scheme = "http"
	}
	if u.User != nil {
		if pw, ok := u.User.Password(); ok {
			trace.Secret(pw, url.QueryEscape(pw), u.String(), p)
		}
	}
	proxySet(u.String())
	os.Setenv("HCIMIG_PROXY", proxyNow())
}

// proxyForURL is the http.Transport proxy function of every node.
func proxyForURL(req *http.Request) (*url.URL, error) {
	if p := proxyNow(); p != "" {
		return url.Parse(p)
	}
	return http.ProxyFromEnvironment(req)
}

// proxyForHost is the same decision for a raw https host:port (the relay
// upgrade).
func proxyForHost(hostport string) (*url.URL, error) {
	return proxyForURL(&http.Request{URL: &url.URL{Scheme: "https", Host: hostport}})
}

// jitter returns d plus or minus 20 %.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return d - d/5 + time.Duration(rand.Int63n(int64(d)*2/5+1))
}

// backoff is a growing pause: 1, 2, 4 ... up to max, jittered.
type backoff struct {
	min, max, cur time.Duration
}

func (b *backoff) next() time.Duration {
	if b.cur < b.min {
		b.cur = b.min
	} else {
		b.cur *= 2
		if b.cur > b.max {
			b.cur = b.max
		}
	}
	return jitter(b.cur)
}

func (b *backoff) reset() { b.cur = 0 }

// retryAfter reads a 429 answer's Retry-After (seconds), at most 15 min.
func retryAfter(h http.Header) time.Duration {
	s, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After")))
	if err != nil || s <= 0 {
		return 0
	}
	if s > 900 {
		s = 900
	}
	return time.Duration(s) * time.Second
}

// dataDial opens a data connection (direct to a destination VM, the relay
// port, or the relay on the manager's public listener).
var dataDial = func(addr string, timeout time.Duration) (net.Conn, string, error) {
	return (&proto.Dialer{Proxy: proxyForHost}).Dial(addr, timeout)
}

// dialer is a node's dialer: the relay upgrade carries its credential.
func (c *mgrClient) dialer() *proto.Dialer {
	return &proto.Dialer{Proxy: proxyForHost, Node: func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.id + ":" + c.secret
	}}
}

// childCode asks the manager for a one-time code for a reader this collector
// or Hyper-V host is about to start (it enrolled with a join code that
// cannot be used again).
func (c *mgrClient) childCode(vm string) (string, error) {
	var out struct {
		Code string `json:"code"`
	}
	if err := c.post("/api/node/child-code", map[string]string{"vm": vm}, &out, false); err != nil {
		return "", err
	}
	trace.Secret(out.Code, proto.NormJoinCode(out.Code))
	return out.Code, nil
}
