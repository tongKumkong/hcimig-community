package manager

// A platform that refuses the sign-in the manager holds.
//
// The password of a connection is entered once and then used by the manager
// by itself. When it is changed on the platform (a rotation), or the account
// is locked or disabled, the platform refuses it. Trying it again and again
// is what locks an account out, so the manager notes the refusal on the
// connection (sign_in_refused, shown on its card with "sign in again"),
// counts the connection as one that needs its sign-in, and does not use that
// sign-in by itself again before signInRetry has passed. One try after that
// either clears the note (the platform takes it again: an identity source
// that was away) or renews it. A person who signs in again clears it at once.
//
// Only a platform's own, unmistakable answer counts (signInRefused): a server
// that does not answer, a certificate or a missing permission never does.

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/dest/hci"
	"hcimig/internal/nutanix"
	"hcimig/internal/scp"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// signInRetry: how long the manager leaves a refused sign-in alone. Account
// lockout rules count failures within a window of minutes: one try in 15
// minutes stays under the usual ones (3 to 10 failures in 15 to 30 minutes).
var signInRetry = 15 * time.Minute

// SignInRefused is the note on a connection.
type SignInRefused struct {
	At   time.Time `json:"at"`       // the first refusal
	Last time.Time `json:"last"`     // the latest
	Next time.Time `json:"retry_at"` // the manager does not try by itself before
	N    int       `json:"n"`
	Text string    `json:"text"` // the platform's words
	// Via: the collector whose readers met the refusal ("": the manager's
	// own sign-in did).
	Via string `json:"via,omitempty"`
}

// collectorSignIn takes what a collector's readers say of their connections'
// sign-ins: a refusal there is noted on the connection exactly as one the
// manager met itself (its card says "sign in again", and the manager's own
// calls leave the old sign-in alone too); the note goes when that
// collector's readers of the connection run again. The collector itself
// holds the sign-in back (collector.Supervisor.RefusedHold). m.mu held.
func (m *Manager) collectorSignIn(n *Node) {
	if n == nil || (n.Kind != "collector" && n.Kind != "hyperv-host") {
		return
	}
	refused, running := map[string]string{}, map[string]bool{}
	for _, v := range collectorStatus(n).VMs {
		if v.SignInRefused {
			if _, ok := refused[v.Connection]; !ok {
				refused[v.Connection] = v.Error
			}
		} else if v.Running {
			running[v.Connection] = true
		}
	}
	now := time.Now().UTC()
	for name, words := range refused {
		c := m.Conns[name]
		if c == nil || c.Collector == nil || c.Collector.NodeID != n.ID {
			continue
		}
		if c.Refused != nil {
			if c.Refused.Via == n.Name {
				c.Refused.Last = now
			}
			continue
		}
		text := trace.Redact(words)
		if len(text) > 300 {
			text = text[:300]
		}
		c.Refused = &SignInRefused{At: now, Last: now, Next: now.Add(signInRetry), N: 1, Text: text, Via: n.Name}
		m.tr.Event(trace.Error, "connection", fmt.Sprintf("%s refused the sign-in that collector %s uses for its readers. Sign in again on the connection's card; the collector tries the old one at most once in %s, so that the account is not locked out", name, n.Name, signInRetry),
			trace.F{"connection": name, "collector": n.Name, "error": text})
		m.save()
	}
	for name := range running {
		if c := m.Conns[name]; c != nil && c.Refused != nil && c.Refused.Via == n.Name && refused[name] == "" {
			m.tr.Event(trace.Info, "connection", fmt.Sprintf("%s takes the sign-in of collector %s's readers again", name, n.Name), trace.F{"connection": name, "collector": n.Name})
			c.Refused = nil
			m.save()
		}
	}
}

// signInRefused: err is the platform's own refusal of the user name and
// password (wrong, locked, disabled, expired).
func signInRefused(err error) bool {
	if err == nil {
		return false
	}
	var h *hci.SignInRefused
	var s *scp.SignInRefused
	return vmware.IsFault(err, "InvalidLogin") || nutanix.IsStatus(err, 401) || errors.As(err, &h) || errors.As(err, &s)
}

// signInHeld: the connection's sign-in was refused and it is not yet time
// to try it again; the error says so. c is read without the lock, as the
// sign-in functions read the password.
func (m *Manager) signInHeld(c *Connection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.needsPin() {
		return errors.New(c.pinText())
	}
	if c.fresh {
		return nil
	}
	cur := m.Conns[c.Name]
	if cur == nil || cur.Refused == nil || cur.password != c.password || !time.Now().Before(cur.Refused.Next) {
		return nil
	}
	return errors.New(cur.signInHoldText())
}

// signInResult notes how a sign-in with the connection's stored password
// ended: a refusal sets or renews the note, a success clears it, anything
// else (no answer, another error) changes nothing. used: the password that
// was tried; a result for a password replaced since is ignored. Takes m.mu.
func (m *Manager) signInResult(name, used string, err error) {
	refused := signInRefused(err)
	if err != nil && !refused {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.Conns[name]
	if c == nil || c.password != used || used == "" {
		return
	}
	m.signInNote(c, err)
}

// signInNote is signInResult for the connection as it is now. m.mu held.
func (m *Manager) signInNote(c *Connection, err error) {
	refused, name := signInRefused(err), c.Name
	if err != nil && !refused {
		return
	}
	now := time.Now().UTC()
	switch {
	case !refused && c.Refused != nil:
		m.tr.Event(trace.Info, "connection", fmt.Sprintf("%s takes the manager's sign-in again (it was refused %d time(s) since %s)", name, c.Refused.N, c.Refused.At.Local().Format("15:04")),
			trace.F{"connection": name})
		c.Refused = nil
		m.save()
	case refused:
		text := trace.Redact(err.Error())
		if len(text) > 300 {
			text = text[:300]
		}
		if c.Refused == nil {
			c.Refused = &SignInRefused{At: now}
			m.tr.Event(trace.Error, "connection", fmt.Sprintf("%s refused the sign-in the manager holds: %s. Sign in again on its card; the manager tries the old one at most once in %s", name, text, signInRetry),
				trace.F{"connection": name, "error": text})
		}
		c.Refused.Last, c.Refused.Next, c.Refused.Text = now, now.Add(signInRetry), text
		c.Refused.N++
		m.save()
	}
}

// signInHoldText: why the connection's sign-in is not used now ("" when it
// may be used): no certificate is pinned for it, or the platform refused
// it a short while ago. m.mu held.
func (c *Connection) signInHoldText() string {
	if c.needsPin() {
		return c.pinText()
	}
	r := c.Refused
	if r == nil || !time.Now().Before(r.Next) {
		return ""
	}
	return fmt.Sprintf("%s refused the sign-in the manager holds (at %s): sign in again on the connection's card. The manager does not try the old sign-in again before %s, so that the account is not locked out",
		c.Name, r.At.Local().Format("15:04"), r.Next.Local().Format("15:04"))
}

// needsSignIn: the manager cannot use this connection until a person signs
// in: it holds no password, or the platform refused the one it holds.
// m.mu held.
func (c *Connection) needsSignIn() bool {
	return c.Kind != "hyperv" && (c.password == "" || c.Refused != nil)
}
