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
//
// Prism's answer is not unmistakable: it says 401 also when the directory (AD)
// behind it did not answer in time. A sign-in that it took within the last
// hour is therefore tried again by the manager alone, after 30 s and after 2
// minutes (signInSoon); its readers wait, and only when it is refused to the
// end a person is asked.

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

// signInSoon: the waits before the tries of a sign-in that Prism took within
// signInFresh and refuses now.
var signInSoon = []time.Duration{30 * time.Second, 2 * time.Minute}

const signInFresh = time.Hour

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
	// soon: the manager tries it again at Next, and nobody is asked yet.
	soon bool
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
		if now.Sub(c.signedAt) < signInSettle {
			continue // said of the sign-in before the one a person just gave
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
		m.holdReaders(c, nil)
		m.save()
	}
	for name := range running {
		if c := m.Conns[name]; c != nil && c.Refused != nil && c.Refused.Via == n.Name && refused[name] == "" {
			m.tr.Event(trace.Info, "connection", fmt.Sprintf("%s takes the sign-in of collector %s's readers again", name, n.Name), trace.F{"connection": name, "collector": n.Name})
			c.Refused = nil
			m.renewReaders(c, true)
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
	var r *readerRefused // met by a reader the manager runs itself (localreaders.go)
	return vmware.IsFault(err, "InvalidLogin") || nutanix.IsStatus(err, 401) || errors.As(err, &h) || errors.As(err, &s) || errors.As(err, &r)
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
	if !refused {
		c.worked = time.Now()
	}
	switch {
	case !refused && c.Refused != nil:
		m.tr.Event(trace.Info, "connection", fmt.Sprintf("%s takes the manager's sign-in again (it was refused %d time(s) since %s)", name, c.Refused.N, clockAt(c.Refused.At)),
			trace.F{"connection": name})
		c.Refused = nil
		m.renewReaders(c, true)
		go m.ResumeLocal(name) // its own readers that ended with the refusal
		m.save()
	case refused:
		text := trace.Redact(err.Error())
		if len(text) > 300 {
			text = text[:300]
		}
		if m.refusedOnce(c, text, m.signInWorked(c)) {
			m.tr.Event(trace.Error, "connection", fmt.Sprintf("%s refused the sign-in the manager holds: %s. Sign in again on its card; the manager tries the old one at most once in %s", name, text, signInRetry),
				trace.F{"connection": name, "error": text})
		}
		m.holdReaders(c, nil)
		m.save()
	}
}

// refusedOnce notes one refusal of c's sign-in and when it may be tried again.
// worked: it was taken a short while ago. True: from now on a person is asked.
// m.mu held.
func (m *Manager) refusedOnce(c *Connection, text string, worked bool) bool {
	now := time.Now().UTC()
	first := c.Refused == nil
	if first {
		c.Refused = &SignInRefused{At: now, soon: worked && c.Kind == "nutanix"}
	}
	r := c.Refused
	was := r.soon
	r.Last, r.Text = now, text
	r.N++
	if r.soon = was && r.N <= len(signInSoon); r.soon {
		name, wait := c.Name, signInSoon[r.N-1]
		r.Next = now.Add(wait)
		m.tr.Event(trace.Warn, "connection", fmt.Sprintf("%s refused a sign-in that it took before: %s. The manager tries it again in %s; until then none of the connection's readers uses it", name, text, wait),
			trace.F{"connection": name, "error": text, "try": r.N})
		time.AfterFunc(wait, func() { m.trySignIn(name, r) })
		return false
	}
	r.Next = now.Add(signInRetry)
	return first || was
}

// signInWorked: the platform took c's sign-in within signInFresh: from the
// manager, or from a reader, which looks at its VM every few minutes and says a
// refusal at once. m.mu held.
func (m *Manager) signInWorked(c *Connection) bool {
	if time.Since(c.worked) < signInFresh {
		return true
	}
	for _, n := range m.readersOf(c) {
		if n.online() && !n.looksHeld {
			return true
		}
	}
	return false
}

// trySignIn tries a sign-in again that was refused once (refusedOnce).
func (m *Manager) trySignIn(name string, r *SignInRefused) {
	m.mu.Lock()
	c := m.Conns[name]
	if c == nil || c.Refused != r || !r.soon {
		m.mu.Unlock()
		return
	}
	n := r.N
	m.mu.Unlock()
	cl, err := m.nutanixClient(c)
	if err == nil {
		cl.Close()
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Conns[name] == c && c.Refused == r && r.N == n {
		// Not reached. It counts as a try, or a manager whose collector alone
		// reaches Prism would never ask a person.
		m.signInNote(c, &readerRefused{r.Text})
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
	if r.soon {
		return fmt.Sprintf("%s refused a sign-in that it took before (at %s): the manager tries it again at %s", c.Name, r.At.UTC().Format("15:04:05 UTC"), r.Next.UTC().Format("15:04:05 UTC"))
	}
	return fmt.Sprintf("%s refused the sign-in the manager holds (at %s): sign in again on the connection's card. The manager does not try the old sign-in again before %s, so that the account is not locked out",
		c.Name, clockAt(r.At), clockAt(r.Next))
}

// needsSignIn: the manager cannot use this connection until a person signs
// in: it holds no password, or the platform refused the one it holds.
// m.mu held.
func (c *Connection) needsSignIn() bool {
	return c.Kind != "hyperv" && (c.password == "" || c.Refused != nil && !c.Refused.soon)
}

// ---------------------------------------------------------------------------
// The readers of a connection and its sign-in

// Orders to a connection's readers about its sign-in, and the environment
// variable by which a reader the manager started itself knows that it is
// started again when it ends.
const (
	CmdHoldLooks   = "hold-looks"    // refused: no look with this sign-in any more
	CmdRenewSignIn = "renew-sign-in" // signed in again: end when no copy runs, to be started with the new one
	ReaderEnv      = "HCIMIG_READER"
	// ManagerHereEnv gives a reader that this manager starts itself the manager on its
	// own machine: when that machine gets another IP, the reader finds it there.
	ManagerHereEnv = "HCIMIG_MANAGER_HERE"
)

// signInSettle: a refusal reported this soon after a person signed in again
// is one of the sign-in before: a reader or collector that had not got the
// new one yet.
const signInSettle = 90 * time.Second

// readersOf: the machines read through this connection. m.mu held.
func (m *Manager) readersOf(c *Connection) []*Node {
	var out []*Node
	for _, n := range m.Nodes {
		if n.Kind == "agent" && n.Conn == c.Name {
			out = append(out, n)
		}
	}
	return out
}

// holdReaders tells the connection's readers, but the one that reported,
// not to look at their VMs with a sign-in that is refused. m.mu held.
func (m *Manager) holdReaders(c *Connection, said *Node) {
	if c.Kind == "hyperv" {
		return
	}
	for _, n := range m.readersOf(c) {
		if n != said && !n.looksHeld && n.online() {
			m.enqueue(n, Command{Cmd: CmdHoldLooks})
		}
		n.looksHeld = true
	}
}

// renewReaders has the connection's readers started again with its new
// sign-in, each as soon as no copy of it runs. heldOnly: those told to hold
// (the platform takes the same sign-in again). m.mu held.
func (m *Manager) renewReaders(c *Connection, heldOnly bool) {
	if c.Kind == "hyperv" {
		return
	}
	for _, n := range m.readersOf(c) {
		if (n.looksHeld || !heldOnly) && n.online() {
			m.enqueue(n, Command{Cmd: CmdRenewSignIn})
		}
		n.looksHeld = false
	}
	conns.mu.Lock()
	for _, ch := range conns.children {
		if ch.conn == c.Name && !ch.done {
			ch.renew = true // the manager's own: started again when it ends
		}
	}
	conns.mu.Unlock()
}

// noteReaderRefused: a reader looked at its VM and the platform refused the
// sign-in it was started with. The connection says so, as for a refusal the
// manager met itself, and its other readers leave that sign-in alone.
func (m *Manager) noteReaderRefused(id, secret, words string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) || n.Kind != "agent" {
		return
	}
	c := m.Conns[n.Conn]
	if c == nil || c.Kind == "hyperv" {
		return
	}
	n.looksHeld = true
	now := time.Now().UTC()
	if now.Sub(c.signedAt) < signInSettle {
		m.enqueue(n, Command{Cmd: CmdRenewSignIn}) // it still has the one before
		n.looksHeld = false
		return
	}
	if c.Refused == nil {
		// This reader was at work with it: it was taken until now.
		text := clip(trace.Redact(words), 300)
		if m.refusedOnce(c, text, true) {
			m.tr.Event(trace.Error, "connection", fmt.Sprintf("%s refused the sign-in that the reader of %s uses: %s. None of the connection's readers uses it for a look any more. Sign in again on the connection's card; the manager tries the one it holds once in %s", c.Name, n.Name, text, signInRetry),
				trace.F{"connection": c.Name, "node": n.Name, "error": text})
		}
		m.save()
	}
	m.holdReaders(c, n)
}
