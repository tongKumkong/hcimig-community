package manager

import (
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/dest/hci"
)

// silentDriver is a destination that gives no answer while silent is set. hangs: nor does it
// say so before that is closed.
type silentDriver struct {
	*provesOrders
	silent bool
	hangs  chan struct{}
	power  int
	says   error        // its answer to every question
	pin    func() error // the connection to it
}

func (d *silentDriver) none() error {
	return fmt.Errorf("GET /servers/9: %w", dest.ErrNoAnswer)
}

func (d *silentDriver) Power(vm *dest.VM) (string, error) {
	if d.hangs != nil {
		<-d.hangs
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.power++
	if d.silent {
		return "", d.none()
	}
	if d.says != nil {
		return "", d.says
	}
	if d.pin != nil {
		if err := d.pin(); err != nil {
			return "", err
		}
	}
	return "running", nil
}

func (d *silentDriver) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	if d.silent {
		return fmt.Errorf("switching to disk boot: %w", d.none())
	}
	return d.provesOrders.BootDisk(vm, o)
}

func newSilent(t *testing.T) (*stuck, *silentDriver, func()) {
	t.Helper()
	platAsked = true
	s := newStuck(t)
	d := &silentDriver{provesOrders: s.drv, silent: true}
	d.why = nil // it begins orders
	dest.Register(s.kind, func(map[string]string) (dest.Driver, error) { return d, nil })
	s.with(func(m *Manager) {
		m.OrdersStuck, m.platAnswers = nil, nil
		s.j.State, s.j.FailedStep = "synced", ""
	})
	return s, d, func() { platAsked = false }
}

// answersIn waits until no question to a platform is under way.
func (s *stuck) answersIn() {
	s.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		asking := false
		s.with(func(m *Manager) {
			for _, a := range m.platAnswers {
				asking = asking || !a.asked.IsZero()
			}
		})
		if !asking {
			return
		}
	}
	s.t.Fatal("the platform was asked, and nothing came of it")
}

// The platform of three machines, whose cutovers are planned for the night, gives no answer.
// None of their sources goes off: they wait, say what for, and start by themselves when it
// answers. Until 2026-12-27 each cutover found that out at its last step, with its source off.
func TestASilentPlatformIsFoundOutBeforeAnySourceGoesOff(t *testing.T) {
	s, d, over := newSilent(t)
	defer over()
	cut := s.round(0)
	s.answersIn()
	if cut = append(cut, s.round(0)...); len(cut) != 0 || d.power != 1 {
		t.Fatalf("%d of them cut over, asked %d times", len(cut), d.power)
	}
	s.with(func(m *Manager) {
		for _, j := range s.web {
			if j.State != "synced" || !strings.Contains(j.PlanWait, "has not answered since") || len(m.Nodes[j.SourceNode].queue) != 0 {
				t.Errorf("%s: %s, waits for %q, orders %v", j.ID, j.State, j.PlanWait, m.Nodes[j.SourceNode].queue)
			}
		}
		if rs := m.ordersRole(s.web[0]); len(rs) != 1 || rs[0].Kind != "silent" || !strings.Contains(rs[0].Note, "nothing is done to the source before") {
			t.Errorf("the dialog: %+v", rs)
		}
	})
	// Asked again after a moment, as it may have been one dropped line, and then every two minutes.
	if len(s.round(silentAgain)) != 0 || d.power != 2 {
		t.Fatalf("the next question: asked %d times", d.power)
	}
	if len(s.round(silentAgain)) != 0 || d.power != 2 {
		t.Fatalf("asked again at once: %d times", d.power)
	}
	d.silent = false
	if cut = s.round(time.Hour); len(cut) != 3 {
		t.Fatalf("it answers again, and %d of 3 go on", len(cut))
	}
	s.with(func(m *Manager) {
		if len(m.OrdersStuck) != 0 || len(d.asked) != 1 {
			t.Errorf("held: %v, asked for an order %d times", m.OrdersStuck, len(d.asked))
		}
	})
}

// It answers again, and takes orders without beginning them: they go on waiting, for that.
func TestASilentPlatformThatThenBeginsNoOrders(t *testing.T) {
	s, d, over := newSilent(t)
	defer over()
	s.round(0)
	s.answersIn()
	d.silent, d.why = false, &dest.NotBegunError{Err: errors.New("not begun")}
	if len(s.round(time.Hour)) != 0 || !strings.Contains(s.web[0].PlanWait, "takes orders and does not begin them") {
		t.Fatalf("it waits for %q", s.web[0].PlanWait)
	}
	if d.why = nil; len(s.round(2*time.Hour)) != 3 {
		t.Fatalf("it begins them, and they do not go on: %q", s.web[0].PlanWait)
	}
}

// An answer that takes long: nothing starts before it is there, and after some seconds the
// machine says what it waits for. No cutover is lost by it.
func TestACutoverWaitsForASlowAnswer(t *testing.T) {
	was := platSoon
	platSoon = 200 * time.Millisecond
	defer func() { platSoon = was }()
	s, d, over := newSilent(t)
	defer over()
	d.silent, d.hangs = false, make(chan struct{})
	if len(s.round(0)) != 0 || s.web[0].PlanWait != "" {
		t.Fatalf("at once: %q", s.web[0].PlanWait)
	}
	time.Sleep(2 * platSoon)
	if len(s.round(0)) != 0 || !strings.Contains(s.web[0].PlanWait, "has not answered since") {
		t.Fatalf("after a while: %q", s.web[0].PlanWait)
	}
	close(d.hangs)
	s.answersIn()
	if len(s.round(0)) != 3 {
		t.Fatalf("the answer is there, and they do not start: %q", s.web[0].PlanWait)
	}
}

// Ordered for now by a person: the order waits a moment for the answer, so that it knows.
func TestACutoverForNowAsksFirst(t *testing.T) {
	s, d, over := newSilent(t)
	defer over()
	j := s.web[0]
	s.with(func(*Manager) { j.CutoverPlan = nil })
	s.m.platFirst(j.ID)
	if err := s.m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	s.with(func(m *Manager) {
		if j.State != "synced" || !j.orderedNow() || !strings.Contains(j.PlanWait, "has not answered since") || len(m.Nodes[j.SourceNode].queue) != 0 {
			t.Fatalf("%s, waits for %q, orders %v", j.State, j.PlanWait, m.Nodes[j.SourceNode].queue)
		}
	})
	d.silent = false
	if cut := s.round(time.Hour); len(cut) != 3 {
		t.Fatalf("it answers, and %d of 3 go on", len(cut))
	}
	// One that answered a moment ago is not asked again, and one that nobody knows is no trouble.
	n := d.power
	s.m.platFirst(s.j.ID)
	s.m.platFirst("nobody")
	if d.power != n {
		t.Errorf("asked again at once: %d times", d.power-n)
	}
	s.with(func(m *Manager) { m.platOf(m.ordersTo(s.j)).good = time.Now().Add(-platFresh) })
	for i := 0; i < 2; i++ {
		s.m.platFirst(s.j.ID)
	}
	if d.power != n+1 {
		t.Errorf("later on it is asked %d times, want once", d.power-n)
	}
}

// It falls silent while the copies before the final one run, or with the final copy made: the
// others wait in each case, and the one that found it out keeps its source.
func TestAPlatformThatFallsSilentHoldsTheOthers(t *testing.T) {
	s, d, over := newSilent(t)
	defer over()
	j := s.web[0]
	s.behind(j)
	d.silent = false
	s.with(func(m *Manager) {
		s.web[1].CutoverPlan, s.web[2].CutoverPlan = nil, nil
	})
	s.round(0)
	s.answersIn()
	if len(s.round(0)) != 1 || j.State != "syncing" || !j.ThenCutover {
		t.Fatalf("no copy comes first: %s %q", j.State, j.Detail)
	}
	d.silent = true
	s.with(func(m *Manager) {
		for _, a := range m.platAnswers {
			a.good = time.Now().Add(-platFresh)
		}
	})
	s.round(0) // asked again while the copy runs
	s.answersIn()
	s.copied(j.ID, 0)
	s.with(func(m *Manager) {
		if j.State != "synced" || !strings.Contains(j.PlanWait, "has not answered since") || len(m.OrdersStuck) != 1 {
			t.Fatalf("%s %q, waits for %q, held %v", j.State, j.Detail, j.PlanWait, m.OrdersStuck)
		}
		// Found out at the switch.
		at := time.Now().Add(-time.Second)
		m.OrdersStuck, s.web[1].CutoverPlan = nil, &at
		m.ordersDone(s.j, fmt.Errorf("switching to disk boot: %w", d.none()))
		if h := m.OrdersStuck[m.ordersTo(s.j)]; h == nil || !h.Silent {
			t.Fatalf("held: %+v", h)
		}
	})
	if cut := s.round(0); len(cut) != 0 || !strings.Contains(s.web[1].PlanWait, "has not answered since") {
		t.Fatalf("%d cut over, the other one waits for %q", len(cut), s.web[1].PlanWait)
	}
}

// An application group: nothing of it goes off before its platform has answered.
func TestAGroupAsksItsPlatformBeforeItsFirstSource(t *testing.T) {
	s, d, over := newSilent(t)
	defer over()
	names := []string{"shop-db", "shop-web"}
	for i, n := range names {
		s.behind(s.add(n, "shop", i+1, "shutdown", "linux", "host-"+n))
	}
	s.with(func(m *Manager) {
		if _, err := m.startGroupCutover(m.AppGroups["shop"], "test", false); err != nil {
			t.Fatal(err)
		}
	})
	for _, n := range names {
		s.copied(n, 5)
	}
	for i := 0; i < 3; i++ {
		s.tick()
		s.answersIn()
	}
	s.with(func(m *Manager) {
		c := m.AppGroups["shop"].Cut
		if w := m.memberWaits(c, c.Members[names[0]], m.Jobs[names[0]]); c.Phase != "copies-before" || !strings.Contains(w, "has not answered since") {
			t.Fatalf("%s, waits for %q", c.Phase, w)
		}
	})
	d.silent = false
	s.round(time.Hour)
	s.until("it answers, and the group goes on", func(m *Manager) bool { return m.Jobs["shop-web"].State == "cutover" })
}

// Nobody is left there who could be asked (the machine that found it out was removed, others
// have no new VM yet). The next cutover asks before it goes first: with no answer it waits, too.
func TestTheNextCutoverAsksASilentPlatformAgain(t *testing.T) {
	s, d, over := newSilent(t)
	defer over()
	s.with(func(m *Manager) {
		m.ordersHold(m.ordersTo(s.j), s.j, time.Now(), true, true)
		delete(m.Jobs, s.j.ID)
		for _, j := range s.web {
			j.CutoverPlan = nil
			j.busy = "making its new VM"
		}
	})
	s.round(time.Hour)
	s.with(func(m *Manager) {
		if h := m.OrdersStuck[m.ordersTo(s.web[0])]; h == nil || h.Job != "" || d.power != 0 {
			t.Fatalf("held by %+v, asked %d times", h, d.power)
		}
		at := time.Now().Add(-time.Second)
		s.web[0].CutoverPlan, s.web[0].busy = &at, ""
	})
	cut := s.round(0)
	s.answersIn()
	if cut = append(cut, s.round(0)...); len(cut) != 0 || !strings.Contains(s.web[0].PlanWait, "has not answered since") {
		t.Fatalf("%d cut over, it waits for %q", len(cut), s.web[0].PlanWait)
	}
	d.silent = false
	if len(s.round(time.Hour)) != 1 {
		t.Fatalf("it answers, and the cutover does not go on: %q", s.web[0].PlanWait)
	}
}

// locked gives the platform of these machines a connection that hcimig signs in to.
func (s *stuck) locked(url, password string) *Connection {
	c := &Connection{Name: "hci-a", Kind: "hci", URL: url, User: "admin", Thumbprint: "aa", password: password}
	s.with(func(m *Manager) {
		m.Conns["hci-a"] = c
		m.Dests["g"].Params = map[string]string{"connection": "hci-a"}
	})
	return c
}

func (s *stuck) tomorrow(j *Job) {
	s.with(func(*Manager) { at := time.Now().Add(20 * time.Hour); j.CutoverPlan = &at })
}

// The manager was started again, and does not have the platform's password any more: planned
// cutovers wait for the person who signs in, and nothing is done to their sources. It is said
// at once, also for one that is planned for tomorrow, and under one cause for all of them.
// Until 2026-12-27 each cutover found that out at its last step, with its source off.
func TestACutoverWaitsForTheSignInToItsPlatform(t *testing.T) {
	s, d, over := newSilent(t)
	defer over()
	d.silent = false
	c := s.locked("https://hci-a", "")
	s.tomorrow(s.web[2])
	if len(s.round(0)) != 0 || d.power != 0 {
		t.Fatalf("a cutover began without a sign-in (asked %d times)", d.power)
	}
	const why = "hcimig has no sign-in that hci-a takes: sign in again on that connection's card"
	s.with(func(m *Manager) {
		m.plansDue(time.Now())
		for i, j := range s.web {
			r := m.jobRow(j, m.rowContext())
			if j.State != "synced" || len(m.Nodes[j.SourceNode].queue) != 0 || i < 2 && j.PlanWait != why {
				t.Errorf("%s: %s, waits for %q, orders %v", j.ID, j.State, j.PlanWait, m.Nodes[j.SourceNode].queue)
			}
			if j.PlanHeld != why || j.PlanHeldCard != "hci-a" || r.Cause != "connection-locked:hci-a" || r.Turn != "you" || r.Plan != "held" {
				t.Errorf("%s: held by %q (%q), row %s %s %s %s", j.ID, j.PlanHeld, j.PlanHeldCard, r.Group, r.Cause, r.Turn, r.Plan)
			}
			if kind, _ := notifyKind(r); kind != "destination.unusable" {
				t.Errorf("%s: told as %q", j.ID, kind)
			}
		}
		if rs := m.ordersRole(s.web[0]); len(rs) != 1 || rs[0].Kind != "sign-in" || rs[0].Label != "hci-a" {
			t.Errorf("the dialog: %+v", rs)
		}
		c.password = "new"
	})
	s.round(0)
	s.answersIn()
	if cut := s.round(0); len(cut) != 2 {
		t.Fatalf("signed in, and %d of 2 go on: %q", len(cut), s.web[0].PlanWait)
	}
	s.with(func(m *Manager) {
		m.plansDue(time.Now())
		if j := s.web[2]; j.PlanHeld != "" || j.PlanHeldCard != "" {
			t.Errorf("the one planned for tomorrow is still held: %q", j.PlanHeld)
		}
	})
}

// The password was changed on the platform since the last copy: found out by the question, noted
// on the connection, and not tried again and again.
func TestACutoverFindsARefusedSignInBeforeTheSourceGoesOff(t *testing.T) {
	s, d, over := newSilent(t)
	defer over()
	c := s.locked("https://hci-a", "old")
	d.silent, d.says = false, &hci.SignInRefused{Msg: "wrong password"}
	cut := s.round(0)
	s.answersIn()
	for i := 0; i < 3; i++ {
		cut = append(cut, s.round(0)...)
	}
	s.with(func(m *Manager) {
		if len(cut) != 0 || d.power != 1 || c.Refused == nil || !strings.Contains(s.web[0].PlanWait, "sign in again on that connection's card") {
			t.Fatalf("%d cut over, asked %d times, noted %v, waits for %q", len(cut), d.power, c.Refused, s.web[0].PlanWait)
		}
		c.Refused.Next = time.Now().Add(-time.Second) // a quarter of an hour later: one more try
		m.platOf(m.ordersTo(s.j)).locked = time.Now().Add(-platFresh)
	})
	d.says = nil
	s.round(0)
	s.answersIn()
	if cut = s.round(0); len(cut) != 3 || c.Refused != nil {
		t.Fatalf("it takes the sign-in again, and %d of 3 go on (%v)", len(cut), c.Refused)
	}
}

// The platform shows another certificate: one renewed by its certificate authority is taken, and
// the cutovers go on. Any other one waits for an admin.
func TestACutoverFindsAnotherCertificateBeforeTheSourceGoesOff(t *testing.T) {
	certA, fpA := newCert(t, "platform-a")
	certB, fpB := newCert(t, "platform-a")
	defer func() { certRoots = nil }()
	for _, ca := range []bool{true, false} {
		certRoots = x509.NewCertPool()
		if ca {
			certRoots.AddCert(certA.Leaf)
			certRoots.AddCert(certB.Leaf)
		}
		s, d, over := newSilent(t)
		srv := newSwapServer(t, certB)
		c := s.locked(srv.url, "p")
		s.with(func(*Manager) { c.Thumbprint, c.Cert = fpA, &CertPin{SHA256: fpA, CA: ca} })
		d.silent, d.pin = false, func() error {
			if c.Thumbprint != fpB {
				return errors.New("the HCI certificate does not match the configured fingerprint")
			}
			return nil
		}
		cut := s.round(0)
		s.answersIn()
		cut = append(cut, s.round(0)...)
		if ca {
			if len(cut) != 3 || c.Thumbprint != fpB || c.Cert.By != "renewed" {
				t.Errorf("a renewed certificate: %d of 3 go on, %s", len(cut), s.web[0].PlanWait)
			}
			over()
			continue
		}
		n := d.power
		s.round(0)
		if len(cut) != 0 || d.power != n || s.web[0].PlanWait != "hci-a shows another certificate than the one that is trusted: an admin looks at it on that connection's card" {
			t.Fatalf("%d cut over, asked %d times more, waits for %q", len(cut), d.power-n, s.web[0].PlanWait)
		}
		s.with(func(*Manager) { c.Thumbprint, c.CertChanged = fpB, nil }) // accepted (hCertificate)
		s.round(0)
		s.answersIn()
		if cut = s.round(0); len(cut) != 3 {
			t.Errorf("accepted, and %d of 3 go on: %q", len(cut), s.web[0].PlanWait)
		}
		over()
	}
}
