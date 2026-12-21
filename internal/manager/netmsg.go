package manager

import (
	"net"
	"net/url"
	"strings"

	"hcimig/internal/compat"
	"hcimig/internal/trace"
)

// Failures to reach a platform, said in one plain sentence (the raw error
// goes to the log at debug level).

const noDNSText = "this manager cannot look up names (no DNS server is set, or it does not answer): set one in the manager's network settings (Settings > Network, PUT /api/manager/network, hcimig ctl network --dns, or key 2 on the manager's console screen), or use the address instead of the name"

// reachText: the sentence for err, and whether there is one.
func reachText(err error, rawURL string) (string, bool) {
	if err == nil {
		return "", false
	}
	e := err.Error()
	host := rawURL
	if u, perr := url.Parse(rawURL); perr == nil && u.Host != "" {
		host = u.Hostname()
	}
	if strings.Contains(e, "lookup ") {
		switch {
		case strings.Contains(e, "no such host"):
			return "the DNS server of this manager does not know the name " + host + ": check the name, or use the address instead", true
		case strings.Contains(e, ":53"), strings.Contains(e, "connection refused"), strings.Contains(e, "i/o timeout"),
			strings.Contains(e, "server misbehaving"), strings.Contains(e, "no DNS"), strings.Contains(e, "network is unreachable"):
			return noDNSText, true
		}
	}
	if strings.Contains(e, "EOF") || strings.Contains(e, "connection reset") {
		// Port open, then closed at the start of the secure connection,
		// also with the older TLS settings (internal/tlscompat).
		txt := host + " closed the connection as soon as the secure (HTTPS) connection began, also when hcimig offered older TLS settings (RSA cipher suites, TLS 1.0/1.1)."
		if net.ParseIP(host) != nil {
			txt += " If it is behind a proxy it may only answer under its name: use the name (and make sure this manager can look names up), or give the name as server_name on the connection."
		}
		return txt + " Otherwise something between this manager and " + host + " stops HTTPS from it (a firewall or IPS rule): open https://" + host + " in a browser on the same network and compare", true
	}
	return "", false
}

// plainReach: the error's text, or its plain sentence (the raw error then
// goes to the log at debug level).
func (m *Manager) plainReach(err error, rawURL, what string) string {
	if txt, ok := reachText(err, rawURL); ok {
		m.tr.Event(trace.Debug, "connection", what+": the error as the system gave it", trace.F{"error": err.Error()})
		return txt
	}
	return err.Error()
}

// plainReport puts the plain sentence in a check report's failed checks
// whose detail is a failure to reach the platform.
func (m *Manager) plainReport(r *compat.Report, rawURL string) {
	if r == nil {
		return
	}
	for i := range r.Checks {
		c := &r.Checks[i]
		for _, s := range []*string{&c.Detail, &c.Fix} {
			if *s == "" {
				continue
			}
			if txt, ok := reachText(errText(*s), rawURL); ok {
				m.tr.Event(trace.Debug, "check", "check "+c.ID+": the error as the system gave it", trace.F{"error": *s})
				*s = txt
			}
		}
	}
}

type errText string

func (e errText) Error() string { return string(e) }
