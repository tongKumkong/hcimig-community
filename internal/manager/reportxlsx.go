package manager

// The report as one Excel file, for whoever works on with the numbers: the machines,
// what is left to do on them, their network cards, what a firewall has to let through for
// new addresses (reportrules.go), their disks, what a CMDB keeps, and what this file is.
//
// There were two CSV files for that, one line per machine (72 columns) and one line per
// network card, because a CSV holds one table. They were made for scripts: column names
// like "source_bios_uuid", sizes in bytes, times in UTC, states as code words. Whoever
// opened them in Excel had to turn them into something that can be read first, and
// nobody saw why there were two (the owner, 2026-12-25). A workbook holds all of it in
// one file. Both CSVs stay for the scripts that read them (format=csv).
//
// The words, the states and the ticks are those of the page (reportpage.go,
// reportmarks.go): the two never say different things.

import (
	"io"
	"net/netip"
	"strings"
	"time"

	"hcimig/internal/xlsx"
)

const xlsxType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

var xlsxStyle = map[string]xlsx.Style{rsOK: xlsx.Good, rsWarn: xlsx.Warn, rsBad: xlsx.Bad, rsNone: xlsx.Off, rsSeen: xlsx.Good}

// renderReportXLSX writes the workbook. Sheet after sheet goes out, a row at a time.
func renderReportXLSX(out io.Writer, ms []*reportMachine, lang, version string, now time.Time, opt reportOptions) error {
	lang = reportLang(lang)
	w, z := reportWords[lang], opt.zone()
	c := reportCtx{w: w, z: z}
	now = now.In(z)
	font := "Calibri"
	if lang == "th" {
		font = "Tahoma" // has Thai letters, on Windows and on a Mac
	}
	x := xlsx.NewWriter(out, xlsx.Look{Font: font, Size: 10, Title: w["title"], By: "hcimig " + version, Made: now})
	sum := c.summary(ms, opt)
	by := make(map[string]*reportMachine, len(ms))
	for _, r := range ms {
		by[r.ID] = r
	}
	zone := zoneName(now)
	table := func(name string, cols ...interface{}) error { // key, width, key, width ...
		l := make([]xlsx.Column, 0, len(cols)/2)
		for i := 0; i+1 < len(cols); i += 2 {
			l = append(l, xlsx.Column{Head: strings.Replace(w["x.c."+cols[i].(string)], "%s", zone, 1), Width: float64(cols[i+1].(int))})
		}
		return x.Table(w["x.s."+name], l)
	}
	at := func(t time.Time) xlsx.Cell {
		if t.IsZero() {
			return xlsx.Cell{}
		}
		return xlsx.Time(t.In(z))
	}
	// each calls f for every machine, in the order of the report's list: what needs a
	// person first.
	each := func(f func(row *reportSumRow, r *reportMachine) error) error {
		for i := range sum.Rows {
			if r := by[sum.Rows[i].ID]; r != nil {
				if err := f(&sum.Rows[i], r); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if err := table("machines", "machine", 28, "result", 18, "needs", 44, "open", 9, "old", 24, "os", 32, "via", 18, "where", 30, "new", 26, "dest", 22, "store", 20,
		"cpu", 7, "mem", 10, "disks", 8, "size", 10, "limits", 40, "oldip", 24, "newip", 24, "plannedfor", 17, "expected", 11, "cut", 17, "took", 11, "by", 14, "srcnow", 30, "way", 40, "roles", 28, "wave", 16, "group", 16, "tier", 7,
		"checkedby", 14, "checkedat", 17, "note", 34, "owner", 18, "copies", 8, "sent", 11, "verified", 17); err != nil {
		return err
	}
	err := each(func(row *reportSumRow, r *reportMachine) error {
		h := r.Handoff
		if h == nil {
			h = &Handoff{}
		}
		gs := c.checks(r)
		needs, open := c.needsOf(r, gs)
		if r.Done && len(needs) == 0 && row.Note != "" && row.K != rsOK {
			needs = []string{row.Note}
		}
		tier := xlsx.Cell{}
		if r.AppGroup != "" {
			tier = xlsx.Text(tierText(r))
		}
		who, when, note := "", time.Time{}, ""
		switch ck := r.Check; {
		case !r.Done || ck == nil:
		case ck.Person != nil:
			who, when, note = whoText(ck.Person.By, w), ck.Person.At, ck.Person.Note
		case row.K == rsOK && len(ck.Settled) > 0:
			mk := ck.Settled[len(ck.Settled)-1]
			who, when, note = whoText(mk.By, w), mk.At, mk.Note
		case row.K == rsOK:
			who, when = "hcimig", ck.At
		}
		return x.Row(xlsx.Text(r.Name), xlsx.State(xlsxStyle[row.K], row.Word), xlsx.Long(strings.Join(needs, "\n")), countCell(open),
			xlsx.Text(r.Source), xlsx.Text(r.OS), xlsx.Text(row.From), xlsx.Text(joinDot(c.site(h.Source.Site), h.Source.Datacenter, h.Source.Cluster, h.Source.Host)),
			xlsx.Text(r.VMName), xlsx.Text(c.destination(r)), xlsx.Text(r.Storage), countCell(r.CPUs), xlsx.GiB(r.MemoryMB<<20), countCell(len(r.Disks)), xlsx.GiB(r.DiskBytes), xlsx.Long(limitWords(h.Source.Limits, w)),
			xlsx.Long(strings.Join(r.oldAddrs(), "\n")), xlsx.Long(strings.Join(c.newAddrsSaid(r), "\n")), at(r.Ahead.start()), xlsx.Took(r.Ahead.takes()), at(r.CutoverAt), xlsx.Took(r.CutoverSecs), xlsx.Text(whoText(h.CutoverBy, w)), xlsx.Text(row.SrcNow),
			xlsx.Text(c.wayWords(r)), xlsx.Text(r.RoleNames), xlsx.Text(r.Wave), xlsx.Text(r.AppGroup), tier, xlsx.Text(who), at(when), xlsx.Long(note), xlsx.Text(r.PlanOwner),
			countCell(r.copiesMade()), xlsx.GiB(r.Wire), at(r.Verified))
	})
	if err != nil {
		return err
	}

	// One line for each point of each machine: what is open, and what a person marked
	// as done.
	if err := table("todo", "machine", 28, "what", 60, "kind", 18, "state", 10, "markedby", 14, "markedat", 17, "note", 34, "found", 60, "wave", 16, "group", 16, "owner", 18); err != nil {
		return err
	}
	err = each(func(row *reportSumRow, r *reportMachine) error {
		line := func(what string, kind xlsx.Cell, mk *PointMark, why string) error {
			state, who, when, note := xlsx.State(xlsx.Warn, w["x.open"]), "", time.Time{}, ""
			if mk != nil {
				state, who, when, note = xlsx.State(xlsx.Good, w["x.done"]), whoText(mk.By, w), mk.At, mk.Note
			}
			return x.Row(xlsx.Text(r.Name), xlsx.Long(what), kind, state, xlsx.Text(who), at(when), xlsx.Long(note), xlsx.Long(why), xlsx.Text(r.Wave), xlsx.Text(r.AppGroup), xlsx.Text(r.PlanOwner))
		}
		if !r.Done {
			for _, n := range c.needsBefore(r) {
				if err := line(n.T, xlsx.State(xlsx.Bad, w["p.res.problem"]), nil, n.Why); err != nil {
					return err
				}
			}
			return nil
		}
		for _, p := range c.points(r, c.checks(r)) {
			kind := xlsx.State(xlsx.Off, w["x.k.todo"])
			switch {
			case p.Look && p.K == rsBad:
				kind = xlsx.State(xlsx.Bad, w["p.res."+resLook])
			case p.Look:
				kind = xlsx.State(xlsx.Warn, w["p.res."+resPending])
			}
			if err := line(p.T, kind, p.Mark, p.Why); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	if err := table("cards", "machine", 28, "card", 7, "oldcard", 20, "oldmac", 19, "oldnet", 22, "oldip", 24, "newnet", 22, "newmac", 19, "newip", 24, "model", 10, "samemac", 10, "cardstate", 34, "new", 26, "cut", 17, "wave", 16); err != nil {
		return err
	}
	err = each(func(row *reportSumRow, r *reportMachine) error {
		p := &reportPage{reportView: reportViewOf(r, w), W: w}
		c.fromTo(p)
		tail := []xlsx.Cell{xlsx.Text(r.VMName), at(r.CutoverAt), xlsx.Text(r.Wave)}
		var nc []HandoffCard
		var other []string
		if r.Handoff != nil {
			nc, other = r.Handoff.New.Cards, usedAddrs(r.Handoff.New.OtherAddrs)
		}
		for i, k := range p.Cards {
			same := ""
			if r.Done && i < len(nc) {
				same = p.YN(nc[i].MACKept)
			}
			if err := x.Row(append([]xlsx.Cell{xlsx.Text(r.Name), xlsx.Int(int64(k.No)), xlsx.Text(k.SrcName), xlsx.Text(k.SrcMAC), xlsx.Text(k.SrcNet), xlsx.Long(strings.ReplaceAll(k.SrcAddrs, ", ", "\n")),
				xlsx.Text(k.NewNet), xlsx.Text(k.NewMAC), xlsx.Long(strings.ReplaceAll(k.NewAddrs, ", ", "\n")), xlsx.Text(k.NewModel), xlsx.Text(same), xlsx.State(cardStyle(k.K), k.Word)}, tail...)...); err != nil {
				return err
			}
		}
		if len(other) > 0 { // on something that is not a card of the VM: a bond or a bridge of its own
			on := w["x.othercard"]
			if r.Handoff.New.OtherFrom == "adaptation" {
				on = w["p.card.given"]
			}
			return x.Row(append([]xlsx.Cell{xlsx.Text(r.Name), xlsx.Text("—"), {}, {}, {}, {}, {}, {}, xlsx.Long(strings.Join(other, "\n")), {}, {}, xlsx.Text(on)}, tail...)...)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// What a firewall has to let through for the new addresses: a sheet only where there
	// are any.
	sheets := []string{"machines", "todo", "cards", "disks", "ids"}
	for _, r := range ms {
		if len(r.Rules) > 0 {
			sheets = []string{"machines", "todo", "cards", "rules", "disks", "ids"}
			break
		}
	}
	if len(sheets) == 6 {
		if err := table("rules", "machine", 28, "from", 24, "to", 24, "ports", 22, "other", 28, "program", 22, "oldip", 24, "cut", 17, "wave", 16, "group", 16); err != nil {
			return err
		}
		err = each(func(row *reportSumRow, r *reportMachine) error {
			for _, u := range r.Rules {
				mine, peer := addrLines(u.New), c.peerText(u)
				other := u.Name
				if u.Many > 0 && u.Peer != internet {
					other = sprintfWord(w["p.s.machines"], u.Many)
				}
				ports := make([]string, len(u.Ports))
				for i, p := range u.Ports {
					ports[i] = sayPort(p)
				}
				from, to, what := mine, peer, "TCP "
				if !u.Calls {
					from, to = peer, mine
				}
				if u.UDP {
					what = "UDP "
				}
				if err := x.Row(xlsx.Text(r.Name), xlsx.Long(from), xlsx.Long(to), xlsx.Long(what+strings.Join(ports, ", ")), xlsx.Text(other), xlsx.Long(strings.Join(u.By, ", ")), xlsx.Long(addrLines(u.Was)), at(r.CutoverAt), xlsx.Text(r.Wave), xlsx.Text(r.AppGroup)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	if err := table("disks", "machine", 28, "disk", 34, "size", 10, "newbus", 16, "copied", 30, "store", 20, "wave", 16); err != nil {
		return err
	}
	err = each(func(row *reportSumRow, r *reportMachine) error {
		p := &reportPage{reportView: reportViewOf(r, w), W: w}
		c.fromTo(p)
		for _, d := range p.DiskRows {
			if err := x.Row(xlsx.Text(r.Name), xlsx.Text(d.Name), xlsx.GiB(d.Bytes), xlsx.Text(d.Bus), xlsx.State(xlsxStyle[d.K], d.Word), xlsx.Text(r.Storage), xlsx.Text(r.Wave)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	if err := table("ids", "machine", 28, "job", 14, "vmid", 24, "vmuuid", 38, "biosuuid", 38, "conn", 24, "serverid", 38, "site", 16, "dc", 18, "cluster", 18, "host", 20, "folder", 24, "tags", 28, "attrs", 34, "notes", 40, "firmware", 10,
		"hwmaker", 20, "hwmodel", 28, "hwserial", 22, "hwasset", 24,
		"new", 26, "newid", 24, "dest", 22, "store", 20, "pool", 18, "tenant", 18, "vmgroup", 18, "carried", 28); err != nil {
		return err
	}
	err = each(func(row *reportSumRow, r *reportMachine) error {
		h := r.Handoff
		if h == nil {
			h = &Handoff{}
		}
		s := h.Source
		return x.Row(xlsx.Text(r.Name), xlsx.Text(r.ID), xlsx.Text(s.Ref), xlsx.Text(s.VMUUID), xlsx.Text(s.BIOSUUID), xlsx.Text(s.Connection), xlsx.Text(s.ServerID), xlsx.Text(c.site(s.Site)), xlsx.Text(s.Datacenter), xlsx.Text(s.Cluster), xlsx.Text(s.Host),
			xlsx.Text(s.Folder), xlsx.Long(strings.Join(s.Tags, "\n")), xlsx.Long(strings.ReplaceAll(attrsText(s.Attrs), "; ", "\n")), xlsx.Long(s.Notes), xlsx.Text(strings.ToUpper(r.Firmware)),
			xlsx.Text(s.Maker), xlsx.Text(s.Model), xlsx.Text(s.Serial), xlsx.Text(s.Asset),
			xlsx.Text(r.VMName), xlsx.Text(r.VMID), xlsx.Text(r.Destination), xlsx.Text(r.Storage), xlsx.Text(r.Pool), xlsx.Text(r.Tenant), xlsx.Text(r.VMGroup), xlsx.Long(strings.Join(h.New.Carried, "\n")))
	})
	if err != nil {
		return err
	}

	if err := x.Page(w["x.s.about"], 26, 110); err != nil {
		return err
	}
	lines := [][]xlsx.Cell{{xlsx.Title(w["title"])}}
	say := func(k, v string) {
		if v != "" {
			lines = append(lines, []xlsx.Cell{xlsx.Text(k), xlsx.Long(v)})
		}
	}
	say(w["x.a.for"], opt.Customer)
	say(strings.TrimSuffix(w["p.paper.project"], ":"), opt.Paper.Project)
	say(w["p.paper.by"], opt.Paper.PreparedBy)
	say(w["x.a.remark"], opt.Paper.Remark)
	say(w["x.a.what"], joinDot(append([]string{joinDot(opt.Name, sprintfWord(w["p.s.machines"], len(ms)))}, c.onlyWords(opt)...)...))
	say(w["x.a.result"], strings.TrimSpace(sum.H+" "+sum.P+sum.Nums))
	say(w["x.a.made"], reportTime(now))
	say(w["x.a.zone"], c.f("x.a.zone.d", zone))
	say(w["x.a.version"], "hcimig "+version)
	lines = append(lines, nil)
	for _, k := range sheets {
		say(w["x.s."+k], w["x.d."+k])
	}
	lines = append(lines, nil, []xlsx.Cell{{}, xlsx.Long(w["p.foot"])})
	for _, l := range lines {
		if err := x.Row(l...); err != nil {
			return err
		}
	}
	return x.Close()
}

// peerText: the other end of a connection. One that gets another address as well stands
// there with both until its new VM has taken over.
func (c reportCtx) peerText(u *reportRule) string {
	switch {
	case u.UDP:
		return c.w["x.sender"]
	case u.Peer == internet:
		return c.w["x.internet"]
	case !u.Peer.IsSingleIP():
		return u.Peer.String()
	case u.Left:
		return addrLines(u.Now)
	}
	return addrLines(append([]netip.Addr{u.Peer.Addr()}, u.Now...))
}

func addrLines(l []netip.Addr) string {
	out := make([]string, len(l))
	for i, a := range l {
		out[i] = a.String()
	}
	return strings.Join(out, "\n")
}

// countCell: a number of things; empty for none.
func countCell(n int) xlsx.Cell {
	if n == 0 {
		return xlsx.Cell{}
	}
	return xlsx.Int(int64(n))
}

// cardStyle: of a card only a state that hcimig could confirm has a colour: the others
// say what is known.
func cardStyle(k string) xlsx.Style {
	if k == rsOK {
		return xlsx.Good
	}
	return xlsx.Plain
}

// destination: where the new VM is, as the report's list names it.
func (c reportCtx) destination(r *reportMachine) string {
	switch {
	case r.Pool != "":
		return joinDot("SCP", r.Pool, r.Tenant)
	case r.Driver == "manual":
		return c.w["manual"]
	}
	return r.Destination
}

// site: the source's site, by the name the console gives the manager's own.
func (c reportCtx) site(s string) string {
	if s == "local" {
		return c.w["p.f.local"]
	}
	return s
}

// needsOf: what decides the machine's result and is open, in words, and how many of its
// points are open in all. Of one that is not cut over: what it needs from a person, with
// the cause where the words name none.
func (c reportCtx) needsOf(r *reportMachine, gs []reportRowGroup) (look []string, open int) {
	for _, n := range c.needsBefore(r) {
		if n.T == c.w["p.need.failed"] || n.T == c.w["p.need.problem"] {
			n.T = joinSaid(": ", []string{n.T, clip(n.Why, 200)})
		}
		look = append(look, n.T)
		open++
	}
	for _, p := range c.points(r, gs) {
		if p.Mark != nil {
			continue
		}
		if open++; p.Look {
			look = append(look, p.T)
		}
	}
	return look, open
}

// newAddrsSaid: the new VM's addresses; those that the first start was to set and nothing
// has confirmed yet are marked so.
func (c reportCtx) newAddrsSaid(r *reportMachine) []string {
	l := r.newAddrs()
	if len(l) > 0 || r.Handoff == nil || !r.Done {
		return l
	}
	for _, k := range append(append([]HandoffCard(nil), r.Handoff.New.Cards...), HandoffCard{Addrs: r.Handoff.New.OtherAddrs}) {
		for _, a := range usedAddrs(k.Addrs) {
			if !r.answered(a) {
				a += " " + c.w["x.notsure"]
			}
			l = append(l, a)
		}
	}
	return l
}
