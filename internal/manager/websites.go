package manager

// The web sites of a machine, asked for by their names before its cutover and after it.
//
// A web server takes the connections for all of its sites on one port, and chooses by the
// name in the question. So a machine whose ports 80 and 443 accepted was called checked
// while its sixty sites gave an error each: their database was named by an old address,
// or the folder with their files is another server's and was not there yet.
//
// The agent on the source reads the names from the settings of its web server
// (internal/websites). When the cutover starts, the manager asks for the front page of
// each once, and keeps the number of the answer and where it leads. The new VM is asked
// the same, and only for those that have not answered as before yet: what a site says is
// not judged, only that it became worse. Of a machine that no agent reads nothing is
// known, and nothing is said.

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/tlscompat"
	"hcimig/internal/trace"
	"hcimig/internal/websites"
)

// rowWebsites: the web sites of the source answer as before.
const rowWebsites = "websites"

// WebLook is Job.WebLook: the web sites the source served when its cutover started, and
// what is known of them on the new VM.
type WebLook struct {
	At time.Time `json:"at"`
	// Host: the address of the source at which they were asked for.
	Host  string     `json:"host"`
	Sites []SiteLook `json:"sites"`
	// Over: hcimig asks for them no more.
	Over bool `json:"over,omitempty"`
}

// SiteLook is one of them, on one port.
type SiteLook struct {
	inventory.WebSite
	Was SiteAnswer `json:"was"`
	// Now: the last answer of the new VM. Back: it answered as before.
	Now  *SiteAnswer `json:"now,omitempty"`
	Back bool        `json:"back,omitempty"`
	// Say: what is to be said of one that did not work before, or does not answer as
	// before now: "reg.example.org (error 500)".
	Say string `json:"say,omitempty"`
}

// SiteAnswer is what a site said: the number of its answer (0: it gave none), and the
// address to which it leads ("" as well where that was another one each time).
type SiteAnswer struct {
	Status int    `json:"status,omitempty"`
	To     string `json:"to,omitempty"`
}

var (
	webTimeout = 10 * time.Second
	webSem     = make(chan struct{}, 8) // so many machines are asked for their sites at once
	// webAsk asks for one site. Tests replace it.
	webAsk = askSite
)

const (
	webAtOnce = 8   // of one machine
	webPart   = 40  // so many answers are kept together
	webMost   = 300 // of one machine, as its agent sends
)

// What came of a question for a site.
const (
	siteAnswered = "answered"
	siteSilent   = "silent" // the connection was taken, and nothing that can be read came
	siteClosed   = "closed" // nobody took the connection
)

// broken: the site did not work.
func (a SiteAnswer) broken() bool { return a.Status == 0 || a.Status >= 500 }

// worse: a site that gave the answer a and now gives the answer now.
func (a SiteAnswer) worse(now SiteAnswer) bool {
	switch {
	case now.broken():
		return true
	case a.Status >= 400:
		return false
	case now.Status >= 400:
		return true
	case a.Status >= 300 && a.To == "":
		return false
	}
	return now.To != "" && now.To != a.To // to a page that says what is wrong, or that sets it up
}

// webSitesOf: what the look before the cutover asks for: the sites that the agent of src
// read, and the front page where a port of the web has none of those.
func webSitesOf(src *Node) (out []inventory.WebSite) {
	if !agentInside(src) {
		return nil
	}
	ips, has := nodeIPs(src), map[int]bool{}
	for _, s := range src.Machine.WebSites {
		if s.Name != websites.Name(s.Name) || s.Port < 1 || s.Port > 65535 || s.Addr != "" && (mainAddr([]string{s.Addr}) != s.Addr || !contains(ips, s.Addr)) || len(out) == webMost {
			continue
		}
		has[s.Port] = true
		out = append(out, s)
	}
	for _, l := range src.Machine.Listens {
		if (l.Port == 80 || l.Port == 443) && !has[l.Port] {
			out = append(out, inventory.WebSite{Port: l.Port, TLS: l.Port == 443})
		}
	}
	return out
}

// siteURL: the front page of s. host: for one without a name, by which address it is asked.
func siteURL(s inventory.WebSite, host string) string {
	if s.Name != "" {
		host = s.Name
	} else if s.Addr != "" {
		host = s.Addr
	}
	u := url.URL{Scheme: "http", Host: host, Path: "/"}
	usual := 80
	if s.TLS {
		u.Scheme, usual = "https", 443
	}
	if s.Port != usual {
		u.Host = net.JoinHostPort(host, strconv.Itoa(s.Port))
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}
	return u.String()
}

// askSite asks for the front page of s at addr, and reads no more than the head of the
// answer. A site that has none for that kind of question is asked as a browser would.
func askSite(addr string, s inventory.WebSite, host string) (a SiteAnswer, how string) {
	page, end := siteURL(s, host), time.Now().Add(webTimeout)
	how = siteSilent
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		c, open := siteConn(addr, s, end)
		if c == nil {
			if a.Status == 0 && !open {
				how = siteClosed
			}
			break
		}
		if b := pageHead(c, method, page); b.Status != 0 {
			a, how = b, siteAnswered
		}
		c.Close()
		if a.Status != 0 && a.Status < 400 {
			break
		}
	}
	return a, how
}

// siteConn connects to the port of s; open: somebody took the connection. Whose
// certificate it shows is not asked: that is for the site's visitors, and before the
// cutover it was the same one.
func siteConn(addr string, s inventory.WebSite, end time.Time) (conn net.Conn, open bool) {
	for _, l := range []tlscompat.Level{tlscompat.Modern, tlscompat.OlderSuites, tlscompat.OldProtocol} {
		left := time.Until(end)
		if left <= 0 {
			break
		}
		c, err := net.DialTimeout("tcp", net.JoinHostPort(addr, strconv.Itoa(s.Port)), left)
		if err != nil {
			return nil, open
		}
		open = true
		c.SetDeadline(end)
		if !s.TLS {
			return c, open
		}
		t := tls.Client(c, tlscompat.Step(&tls.Config{ServerName: s.Name, InsecureSkipVerify: true}, l))
		if t.Handshake() == nil {
			return t, open
		}
		c.Close()
	}
	return nil, open
}

// pageHead asks for the page over c, and reads the head of the answer.
func pageHead(c net.Conn, method, page string) (a SiteAnswer) {
	req, err := http.NewRequest(method, page, nil)
	if err != nil {
		return a
	}
	req.Close = true
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; hcimig)")
	req.Header.Set("Accept", "*/*")
	if req.Write(c) != nil {
		return a
	}
	for r := bufio.NewReader(io.LimitReader(c, 64<<10)); ; {
		resp, err := http.ReadResponse(r, req)
		if err != nil {
			return a
		}
		if resp.StatusCode < 200 { // the answer itself follows
			continue
		}
		if a.Status = resp.StatusCode; a.Status/100 == 3 {
			a.To = leadsTo(page, resp.Header.Get("Location"))
		}
		return a
	}
}

// leadsTo: the page to which an answer leads, without what is another one each time.
func leadsTo(page, to string) string {
	base, err := url.Parse(page)
	if err != nil || to == "" {
		return ""
	}
	u, err := base.Parse(to)
	if err != nil {
		return ""
	}
	p, _, _ := strings.Cut(u.Path, ";") // a session's number
	if p == "" {
		p = "/"
	}
	host := u.Host
	if port := u.Port(); u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443" {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return clean((&url.URL{Scheme: u.Scheme, Host: host, Path: p}).String(), 200, false)
}

// siteSaid is what came of one question.
type siteSaid struct {
	SiteAnswer
	how string
}

// askSites asks for these at addr, a few at a time: one that is bound to an address of
// its own there. A port that takes no connection is asked once, and not for each of its
// sites.
func askSites(addr, host string, sites []inventory.WebSite) []siteSaid {
	out, closed := make([]siteSaid, len(sites)), map[netPlace]bool{}
	place := func(s inventory.WebSite) netPlace {
		return netPlace{firstOf(s.Addr, addr), s.Port}
	}
	for _, s := range sites {
		if p := place(s); !closed[p] {
			if _, asked := closed[p]; !asked {
				closed[p] = answerDial(p.addr, p.port, answerTimeout) != nil
			}
		}
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, webAtOnce)
	for i, s := range sites {
		p := place(s)
		if closed[p] {
			out[i].how = siteClosed
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func(i int, s inventory.WebSite) {
			defer wg.Done()
			out[i].SiteAnswer, out[i].how = webAsk(p.addr, s, host)
			<-slots
		}(i, s)
	}
	wg.Wait()
	return out
}

type netPlace struct {
	addr string
	port int
}

// askTwice asks the source at addr for its sites, and once more for those of which one
// answer does not say enough: an error can come from a site that was asleep, or from a
// server that lets only so many questions through, and an address to which a site leads
// can have a number in it that is another one each time.
func askTwice(addr string, sites []inventory.WebSite) []siteSaid {
	said := askSites(addr, addr, sites)
	var ask []inventory.WebSite
	var at []int
	for i, a := range said {
		if a.how != siteClosed && (a.broken() || a.To != "") {
			ask, at = append(ask, sites[i]), append(at, i)
		}
	}
	for i, a := range askSites(addr, addr, ask) {
		if s := &said[at[i]]; s.broken() {
			*s = a
		} else if a.how == siteAnswered && a.To != s.To {
			s.To = ""
		}
	}
	return said
}

// webBefore asks the source of a job for its sites while it still serves. look: the look
// at its ports that was just made. stops: services of the source are stopped for the final
// copy. What only the source can have answered is kept, some at a time: the cutover does
// not wait for it. A site that gives no answer is left out: it may be one that answers
// only a proxy before it, or who shows a certificate.
func (m *Manager) webBefore(id string, look *AnswerLook, sites []inventory.WebSite, stops bool) {
	if len(sites) == 0 || look.How == "none" {
		return
	}
	free := time.NewTimer(time.Minute)
	defer free.Stop()
	select {
	case webSem <- struct{}{}:
		defer func() { <-webSem }()
	case <-free.C:
		return
	}
	for none := 0; ; {
		n := len(sites)
		if n > webPart {
			n = webPart
		}
		said, serves := askTwice(look.Addr, sites[:n]), map[netPlace]bool{}
		for i, s := range sites[:n] { // an error is the site's own only while the source is at work
			p := netPlace{firstOf(s.Addr, look.Addr), s.Port}
			if _, asked := serves[p]; !asked && said[i].how == siteAnswered && said[i].broken() {
				serves[p] = !stops && answerDial(p.addr, p.port, answerTimeout) == nil
			}
		}
		m.mu.Lock()
		j := m.Jobs[id]
		if j == nil || j.AnswerBefore != look || j.State == "done" || j.AnswerBetween != nil || j.between != nil {
			m.mu.Unlock()
			return // from here on the new VM may answer
		}
		for i, s := range sites[:n] {
			if a := said[i]; a.how != siteAnswered || a.broken() && (s.Name == "" || !serves[netPlace{firstOf(s.Addr, look.Addr), s.Port}]) {
				none++
				continue
			}
			if j.WebLook == nil {
				j.WebLook = &WebLook{At: time.Now().UTC(), Host: look.Addr}
			}
			j.WebLook.Sites = append(j.WebLook.Sites, SiteLook{WebSite: s, Was: said[i].SiteAnswer})
		}
		if sites = sites[n:]; len(sites) == 0 {
			if w := j.WebLook; w != nil {
				t := w.tally(nil)
				text := fmt.Sprintf("before the cutover the manager asked for the web sites of the source by their names: %d answered", t.all)
				if len(t.broken) > 0 {
					text += fmt.Sprintf(", and %d did not work already: %s", len(t.broken), siteList(w.Host, t.broken, nil))
				}
				if none > 0 {
					text += fmt.Sprintf(". Of %d nothing is known", none)
				}
				j.logStep(trace.Info, "check.websites", trace.PhOK, text+". The new VM is asked for the same, and the answers are compared", trace.F{"sites": t.all, "broken": len(t.broken)})
			}
			m.save()
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
	}
}

// webTally is what the sites come to. Each name counts once, however many ports it has.
type webTally struct {
	all, back int        // those that worked before the cutover, and of them those that answer as before
	first     *SiteLook  // the first of those that worked
	missing   []SiteLook // the others: of each the port where it is worse
	asked     bool       // one of them gave a worse answer, or none
	apart     int        // so many of them are bound to an address that the new VM does not have
	broken    []SiteLook // those that did not work before the cutover
}

// tally: have are the addresses that the new system reported.
func (w *WebLook) tally(have []string) (t webTally) {
	type site struct {
		first, worst *SiteLook
		broken, back bool
	}
	by, order := map[string]*site{}, []string{}
	for i := range w.Sites {
		s := &w.Sites[i]
		k := s.Name
		if k == "" {
			k = ":" + strconv.Itoa(s.Port)
		}
		x := by[k]
		if x == nil {
			x = &site{first: s, back: true}
			by[k], order = x, append(order, k)
		}
		switch {
		case x.broken:
		case s.Was.broken():
			x.broken, x.worst = true, s
		case !s.Back:
			if x.back = false; x.worst == nil || x.worst.Now == nil && s.Now != nil {
				x.worst = s
			}
		}
	}
	for _, k := range order {
		x := by[k]
		if x.broken {
			t.broken = append(t.broken, *x.worst)
			continue
		}
		if t.all++; t.first == nil {
			t.first = x.first
		}
		if x.back {
			t.back++
			continue
		}
		t.missing = append(t.missing, *x.worst)
		if x.worst.apart(have) {
			t.apart++
		}
		t.asked = t.asked || x.worst.Now != nil || x.worst.apart(have)
	}
	return t
}

// at: that is where the site is asked for when the new VM is at addr.
func (s *SiteLook) at(addr string) bool { return s.Addr == "" || s.Addr == addr }

// apart: the site is bound to an address that the new VM does not have.
func (s *SiteLook) apart(have []string) bool {
	return s.Addr != "" && len(have) > 0 && !contains(have, s.Addr)
}

// siteAddrs: the addresses on which the new VM's sites can be: those that its system
// reported, and those that move between it and another server, whoever has them now
// (standin.go). nil: it has not reported.
func siteAddrs(j *Job) []string {
	have := guestAddrs(j)
	if len(have) > 0 {
		have = append(have, inventory.SharedAddrs(j.StandIns)...)
	}
	return have
}

// movedSite: another server has the port of s open since the cutover, so the site is there
// as well (workmoved.go). One on an address that moves between them is asked for at that.
func (j *Job) movedSite(s *SiteLook) bool {
	if j.AnswerBefore == nil || contains(inventory.SharedAddrs(j.StandIns), s.Addr) {
		return false
	}
	for _, p := range j.AnswerBefore.Open {
		if p.Port == s.Port && p.At != "" {
			return true
		}
	}
	return false
}

// called: how a person knows it, or finds it: a site without a name at host.
func (s *SiteLook) called(host string) string {
	switch {
	case s.Name == "":
		return strings.TrimSuffix(siteURL(s.WebSite, host), "/")
	case s.Port != 80 && s.Port != 443:
		return s.Name + ":" + strconv.Itoa(s.Port)
	}
	return s.Name
}

// words: "reg.example.org (error 500)".
func (s *SiteLook) words(host string, have []string) string {
	name, said := s.called(host), s.Was
	if !said.broken() {
		if s.apart(have) {
			return fmt.Sprintf("%s (bound to %s, which the new VM does not have)", name, s.Addr)
		}
		if said = (SiteAnswer{}); s.Now != nil {
			said = *s.Now
		}
	}
	switch {
	case said.Status == 0:
		return name + " (no answer)"
	case said.Status >= 400:
		return fmt.Sprintf("%s (error %d)", name, said.Status)
	case s.Was.To != "":
		return fmt.Sprintf("%s (leads to %s, before to %s)", name, said.To, s.Was.To)
	}
	return fmt.Sprintf("%s (leads to %s)", name, said.To)
}

// siteList names the first of these.
func siteList(host string, sites []SiteLook, have []string) string {
	var l []string
	for i := range sites {
		if i == usersTold {
			l = append(l, fmt.Sprintf("and %d more", len(sites)-i))
			break
		}
		l = append(l, sites[i].words(host, have))
	}
	return strings.Join(l, "; ")
}

// webRowBegin starts the row when the new VM was started. m.mu held.
func (m *Manager) webRowBegin(j *Job, now time.Time) {
	j.Check.WaitsWeb, j.webNext, j.webPause, j.webAsking = "", time.Time{}, 0, false
	w := j.WebLook
	if w == nil {
		return
	}
	for i := range w.Sites {
		w.Sites[i].Now, w.Sites[i].Back = nil, false
	}
	w.Over = false
	m.webJudge(j, now)
}

// webJudge says in the check's row what is known of the sites now. m.mu held.
func (m *Manager) webJudge(j *Job, now time.Time) {
	c, w := j.Check, j.WebLook
	have := siteAddrs(j)
	addr, _ := m.answerTarget(j)
	host := firstOf(addr, w.Host) // where the site is now: with another address of the new VM, the old one leads to the old machine (lab, 2026-12-27)
	here := WebLook{}
	for i := range w.Sites {
		if s := &w.Sites[i]; !j.movedSite(s) {
			here.Sites = append(here.Sites, *s)
		}
	}
	t := here.tally(have)
	// A site has the time to come up from when the system is up.
	from, up := j.newFrom(), c.row(rowUp)
	isUp := up != nil && up.State == rowChecked
	over := now.Sub(from) > checkStopAfter
	if isUp && up.At.After(from) {
		from = up.At
	}
	last := over || isUp && now.Sub(from) >= answerAt[len(answerAt)-1]
	for i := range w.Sites {
		s := &w.Sites[i]
		if s.Say = ""; s.Was.broken() || !s.Back && (s.Now != nil || s.apart(have)) {
			s.Say = s.words(host, have)
		}
	}
	waited := c.WaitsWeb
	c.WaitsWeb = ""
	state, text, wait := rowUnknown, "", false
	switch {
	case t.all == 0: // none of them worked before, or runs here now
		over = true
	case len(t.missing) == 0:
		state, over = rowChecked, true
		if text = fmt.Sprintf("all %d web sites answer as before the cutover", t.all); t.all == 1 {
			text = "the web site answers as before the cutover: " + t.first.called(host)
		}
	case t.asked:
		if text = fmt.Sprintf("%d of %d web sites answer as before the cutover. ", t.back, t.all); last {
			text += "Not: " + siteList(host, t.missing, have)
		} else {
			text += "Not yet: " + siteList(host, t.missing, have)
		}
		if t.all == 1 {
			text = "the web site does not answer as before the cutover: " + siteList(host, t.missing, have)
		}
		switch state = rowLook; {
		case !last:
			state, text = rowUnknown, text+". hcimig asks again"
			if c.State != checkOK { // as with the ports (answerSaid)
				c.WaitsWeb = "its system is up, but not every web site answers as before the cutover yet"
			}
		case t.apart == len(t.missing):
			text += ". Give the new VM that IP address, or change the address in the web server's settings"
		case len(t.missing) == 1:
			text += ". Open it in a browser, and look into the web server's log on the new VM"
		default:
			text += ". Open them in a browser, and look into the web server's log on the new VM"
		}
	case addr == "" || last:
		over = over || last
		switch {
		case t.back > 0:
			text = fmt.Sprintf("%d of %d web sites answer as before the cutover. hcimig could not ask for the others: open them in a browser", t.back, t.all)
		case t.all == 1:
			text = "hcimig could not ask the new VM for its web site. Open it in a browser"
		default:
			text = fmt.Sprintf("hcimig could not ask the new VM for its %d web sites. Open them in a browser", t.all)
		}
	default:
		wait = true
		switch {
		case t.back > 0:
			text = fmt.Sprintf("%d of %d web sites answer as before the cutover. hcimig asks for the others when their port is open", t.back, t.all)
		case t.all == 1:
			text = "hcimig asks for its web site when the new VM answers"
		default:
			text = fmt.Sprintf("hcimig asks for its %d web sites by name when the new VM answers", t.all)
		}
	}
	if wait && c.State != checkOK && (!isUp || now.Sub(up.At) < openWait) {
		c.WaitsWeb = "its system is up. hcimig asks for its web sites, which worked before the cutover"
	}
	w.Over = over
	if len(t.broken) > 0 {
		if text != "" {
			text += ". "
		}
		text += "Broken before the cutover too, and not counted: " + siteList(host, t.broken, nil)
	}
	if text == "" { // they all run on another server now, and the row of the ports says so
		if c.drop(rowWebsites) {
			m.checkJudge(j, now)
		}
		return
	}
	if r := c.row(rowWebsites); r != nil && r.State == state && r.Text == text {
		if c.WaitsWeb != waited {
			m.checkJudge(j, now)
		}
		return
	}
	switch state {
	case rowLook:
		var all []string
		for i := range t.missing {
			all = append(all, t.missing[i].words(host, have))
		}
		j.logStep(trace.Warn, "check.websites", trace.PhFail, text, trace.F{"sites": t.all, "missing": all})
	case rowChecked:
		j.logStep(trace.Info, "check.websites", trace.PhOK, text, trace.F{"sites": t.all})
	}
	m.checkRow(j, rowWebsites, state, text)
}

// webTick asks the new VM for the sites that have not answered as before yet, at longer
// pauses while none of them does. m.mu held.
func (m *Manager) webTick(j *Job, now time.Time) {
	if !j.webOpen() {
		return
	}
	m.webJudge(j, now)
	c, w := j.Check, j.WebLook
	if c.settled(rowWebsites) { // a person has looked at them
		w.Over = true
	}
	addr, _ := m.answerTarget(j)
	if w.Over || addr == "" || j.webAsking || now.Before(j.webNext) || now.Sub(j.looksSince()) < answerAt[0]/3 {
		return
	}
	var ask []inventory.WebSite
	var at []int
	have := siteAddrs(j)
	for i := range w.Sites {
		if s := &w.Sites[i]; !s.Back && !s.Was.broken() && !s.apart(have) && !(s.at(addr) && j.strangersPort(addr, s.Port)) {
			ask, at = append(ask, s.WebSite), append(at, i)
		}
	}
	if len(ask) == 0 {
		return
	}
	select {
	case webSem <- struct{}{}:
	default:
		return // every slot is busy: at the next tick
	}
	j.webAsking = true
	id, since, late := j.ID, c.Since, now.Sub(j.looksSince()) > answerAt[len(answerAt)-1]
	go func() {
		said := askSites(addr, w.Host, ask)
		<-webSem
		m.mu.Lock()
		defer m.mu.Unlock()
		j := m.Jobs[id]
		if j == nil {
			return
		}
		j.webAsking = false
		if j.Check == nil || j.Check.Closed || j.State != "done" || !j.Check.Since.Equal(since) || j.WebLook != w {
			return
		}
		good := false
		for i, a := range said {
			good = good || !w.Sites[at[i]].Was.worse(a.SiteAnswer)
		}
		take := func(j *Job) {
			if j.Check.Closed || j.WebLook != w {
				return
			}
			back, open := false, false
			for i, a := range said {
				s := &w.Sites[at[i]]
				if a.how == siteClosed && s.at(addr) && j.AnswerBefore != nil && j.AnswerBefore.has(s.Port) {
					continue // the row of the ports says it
				}
				got := a.SiteAnswer
				if s.Now, open = &got, true; !s.Was.worse(got) {
					s.Back, back = true, true
				}
			}
			// Each question for a site whose database is away can keep the web server busy for
			// a minute.
			if j.webPause *= 2; back || !open || j.webPause < openAgain/2 {
				j.webPause = openAgain / 2
			} else if j.webPause > openAgainLate {
				j.webPause = openAgainLate
			}
			j.webNext = time.Now().Add(j.webPause)
			m.webJudge(j, time.Now())
		}
		if late && good {
			j.webNext = time.Now().Add(openAgain)
			m.whileOn(j, take)
			return
		}
		take(j)
	}()
}

// webOpen: the tick has still to ask for the sites, or to decide on them.
func (j *Job) webOpen() bool {
	return j.WebLook != nil && !j.WebLook.Over && j.Check.row(rowWebsites) != nil
}
