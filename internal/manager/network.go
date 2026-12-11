package manager

import (
	"strings"

	"hcimig/internal/trace"
)

// A migrated Windows sees its new network card as new hardware and would
// start with DHCP. The guest adaptation (finalize.sh, block winnet) reads
// the fixed IP settings from the copied system and schedules them for the
// first start when it can tell which card they belong to; it says what it
// did in one line:
//
//	[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)
//	[finalize] RESULT network=dhcp (nothing to restore)
//	[finalize] RESULT network=not-restored (<why>)
//	[finalize] RESULT network=off (switched off in Settings)
//	[finalize] RESULT network=off (switched off for this machine)
//	[finalize] RESULT network=off (a test VM is not given the source's addresses)
//
// The machine's page shows it next to the result of the cutover.

// networkResult is the text after "RESULT network=" in the adaptation's
// log, or "" when there is none (Linux, or an image older than this).
func networkResult(log string) string {
	const key = "RESULT network="
	for _, l := range strings.Split(log, "\n") {
		if i := strings.Index(l, key); i >= 0 {
			return strings.TrimSpace(l[i+len(key):])
		}
	}
	return ""
}

// networkNote adds what happened to the fixed IP settings to the job's
// detail after the cutover, and a line in its log when the engineer has
// to type them. m.mu held.
func (m *Manager) networkNote(j *Job) {
	if len(j.Passes) == 0 {
		return
	}
	r := j.Passes[len(j.Passes)-1].Network
	what, rest := r, ""
	if i := strings.Index(r, " ("); i >= 0 {
		what, rest = r[:i], strings.TrimSuffix(r[i+2:], ")")
	}
	switch what {
	case "scheduled":
		j.Detail += "; " + netScheduled + rest + "), result in %SystemRoot%\\Temp\\hcimig-net.log"
	case "dhcp":
		j.Detail += "; IP settings: DHCP, nothing to give back"
	case "not-restored":
		j.Detail += "; fixed IP settings NOT given back (" + rest + "): type them on the console, the record lists them"
		j.addLog("TYPE THE FIXED IP SETTINGS BY HAND on the new VM's console: " + rest + ". The lines \"network: NOT given back\" above list them")
	case "off":
		if rest == "" {
			rest = "switched off in Settings"
		}
		j.Detail += "; fixed IP settings: not given back (" + rest + ")"
	}
}

// What the job's line says of scheduled settings before and after the new
// system has spoken.
const (
	netScheduled = "fixed IP settings: given back by themselves at the first start ("
	netSetSaid   = "fixed IP settings: set at the first start, as the new system itself reports ("
	netBadSaid   = "fixed IP settings: NOT all set at the first start, as the new system itself reports ("
)

// networkFirstStart: the new Windows said what its first-start script found
// after it gave the cards their fixed settings (the RESULT line of
// hcimig-net.log, sent along with the tools report): "set: 2 of 2 ..." or
// "not all set: 1 of 2 ...". Until then the job's line only says what was
// scheduled (seen on the lab, 2026-12-06: the line went on saying "given
// back by themselves" beside a log that said FAILED). said: untrusted
// text, cleaned by the caller. m.mu held.
func (m *Manager) networkFirstStart(j *Job, said string) {
	ok := strings.HasPrefix(said, "set:")
	to := netBadSaid
	if ok {
		to = netSetSaid
	}
	for _, from := range []string{netScheduled, netSetSaid, netBadSaid} {
		if from != to && strings.Contains(j.Detail, from) {
			j.Detail = strings.Replace(j.Detail, from, to, 1)
			break
		}
	}
	m.checkCardsSaid(j, said) // the row "cards" of the check after the cutover
	if ok {
		j.logStep(trace.Info, "network.first-start", trace.PhOK, "fixed IP settings: the new system reports from its first start: "+said, trace.F{"said": said})
		return
	}
	j.logStep(trace.Warn, "network.first-start", trace.PhFail, "LOOK AT THE FIXED IP SETTINGS on the new VM: its first start reports \""+said+
		"\". Look at its cards (ipconfig /all) and at %SystemRoot%\\Temp\\hcimig-net.log there, which names the card and has netsh's answers; type what is missing by hand, the lines \"network:\" above list the settings", trace.F{"said": said})
}
