package manager

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"hcimig/internal/trace"
)

// A change whose handler writes no audit entry of its own is recorded by
// the server after the handler answered (server.go). It used to be one
// generic entry, "api.post <path>". Now it is named for what it is:
//
//   - a handler that knows more says so with auditAs (the name in the
//     request body, what changed), without writing the entry itself;
//   - otherwise the call's path names it (auditName);
//   - "api.<method>" stays for a path nobody named.
//
// The result of a refused call is the answer's own words, not only its
// HTTP status.

// auditNote: what a handler says its call is, for the entry the server
// writes when the handler is done.
type auditNote struct {
	action, target string
	f              trace.F
}

// auditAs names the call for the audit record: the action, what it
// applies to, and fields worth keeping (never a secret: a password, a
// key, a token). The entry is written once, with the call's result, when
// the handler has answered. A later auditAs replaces an earlier one.
func (m *Manager) auditAs(r *http.Request, action, target string, f trace.F) {
	if ri := reqOf(r); ri != nil {
		ri.as = &auditNote{action: action, target: target, f: f}
	}
}

// auditName: the audit action and target of a change, from its method
// and path. ok is false for a path that has no name here.
func auditName(method, path string) (action, target string, ok bool) {
	p := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/"), "/"), "/")
	seg := func(i int) string {
		if i < len(p) {
			if s, err := url.PathUnescape(p[i]); err == nil {
				return s
			}
			return p[i]
		}
		return ""
	}
	del := method == http.MethodDelete
	switch p[0] {
	case "destinations":
		switch {
		case len(p) == 1:
			return "destination.save", "", true
		case len(p) == 2 && del:
			return "destination.remove", seg(1), true
		case len(p) >= 3:
			return "destination." + seg(2), seg(1), true // check, ...
		}
		return "destination.change", seg(1), true
	case "connections":
		switch {
		case len(p) == 1:
			return "connection.save", "", true
		case len(p) == 2 && del:
			return "connection.remove", seg(1), true
		case len(p) >= 3 && seg(2) == "scp":
			return "scp." + orText(strings.Join(p[3:], "."), "change"), seg(1), true
		case len(p) >= 3:
			return "connection." + strings.Join(p[2:], "."), seg(1), true // check, attach, detach, collector, ...
		}
		return "connection.change", seg(1), true
	case "nodes":
		switch {
		case len(p) == 2 && del:
			return "node.remove", seg(1), true
		case len(p) == 3:
			return "node." + seg(2), seg(1), true // uninstall
		}
	case "options":
		return "settings.change", "", true
	case "times":
		return "times.set", "", true
	case "wan":
		switch {
		case len(p) == 1:
			return "manager.wan", "", true
		case seg(1) == "codes" && del:
			return "wan.code.remove", seg(2), true
		case seg(1) == "codes":
			return "wan.code.add", "", true
		}
	case "tls":
		if del {
			return "manager.certificate.remove", "", true
		}
		return "manager.certificate.set", "", true
	case "report-settings":
		return "report.settings", "", true
	case "migration-report":
		return "report.mark", "", true // (of an order that was refused; each machine has its own line: reportmarks.go)
	case "manager":
		if len(p) == 1 {
			return "manager.change", "", true
		}
	case "mappings":
		if len(p) == 2 && seg(1) == "resolve" {
			// A question asked with POST (where would these machines go):
			// nothing changes.
			return "mappings.preview", "", true
		}
	case "accounts":
		if len(p) >= 3 {
			return "account." + strings.Join(p[2:], "."), seg(1), true // sessions, ...
		}
	case "waves":
		if len(p) == 3 {
			return auditOnMembers("wave", seg(2)), seg(1), true
		}
	case "app-groups":
		if len(p) == 3 {
			return auditOnMembers("app-group", seg(2)), seg(1), true
		}
	}
	return "", "", false
}

// auditOnMembers names an order on a wave or application group. Machines taken
// out of one is another thing than the end of it: until 2026-12-26 both were
// "wave.remove".
func auditOnMembers(kind, action string) string {
	if action == "remove" {
		return kind + ".remove-machines"
	}
	return kind + "." + action
}

// auditFallback writes the entry of a change whose handler wrote none.
func (m *Manager) auditFallback(r *http.Request, ri *reqInfo, sw *statusWriter) {
	res := ""
	if sw.code >= 400 {
		if res = sw.why(); res == "" {
			res = fmt.Sprintf("HTTP %d", sw.code)
		}
	}
	if ri != nil && ri.as != nil {
		m.auditResult(r, ri.as.action, ri.as.target, res, ri.as.f)
		return
	}
	if action, target, ok := auditName(r.Method, r.URL.Path); ok {
		m.auditResult(r, action, target, res, trace.F{"call": r.Method + " " + r.URL.Path})
		return
	}
	m.auditResult(r, "api."+strings.ToLower(r.Method), r.URL.Path, res, nil)
}
