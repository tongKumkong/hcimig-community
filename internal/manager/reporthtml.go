package manager

// The report's HTML: one template, no resource from anywhere else (no font,
// script or picture from the network; the optional logo is a data URL from
// Settings). A4 in print, the state colours printed, a state always a shape
// and a word. The look is the second design of 2026-12-10.

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"regexp"
	"strings"
	"time"

	"hcimig/internal/transfer"
)

var reportKinds = map[string]bool{rsOK: true, rsWarn: true, rsBad: true, rsNone: true, rsSeen: true}

func stHTML(k, word string) template.HTML {
	if !reportKinds[k] {
		k = rsNone
	}
	return template.HTML(`<span class="st ` + k + `"><svg><use href="#i-` + k + `"/></svg>` + template.HTMLEscapeString(word) + `</span>`)
}

func icoHTML(k string) template.HTML {
	if !reportKinds[k] {
		k = rsNone
	}
	return template.HTML(`<svg class="ico ` + k + `"><use href="#i-` + k + `"/></svg>`)
}

// namesHTML: a line of names ("a · b · c and 5 more") that breaks between two names,
// not at the hyphens inside one.
func namesHTML(s string) template.HTML {
	if !strings.Contains(s, " · ") {
		return template.HTML(template.HTMLEscapeString(s))
	}
	l := strings.Split(s, " · ")
	for i, x := range l {
		pre := ""
		if k := strings.LastIndex(x, ": "); k >= 0 { // "3 machines: a"
			pre, x = template.HTMLEscapeString(x[:k+2]), x[k+2:]
		}
		if len(x) <= 48 {
			x = `<span class="nm">` + template.HTMLEscapeString(x) + `</span>`
		} else {
			x = template.HTMLEscapeString(x)
		}
		l[i] = pre + x
	}
	return template.HTML(strings.Join(l, " · "))
}

const reportCSS = `
:root{
  --ink:#16202e; --muted:#5d6978; --line:#dde3ea; --paper:#ffffff; --wash:#f2f5f8; --accent:#1d4f91;
  --ok:#17794a; --ok-bg:#e6f4ec; --warn:#9a5b00; --warn-bg:#fdf2dd; --bad:#b3261e; --bad-bg:#fdebe9; --none:#5d6978; --none-bg:#edf0f4;
  --body:"Segoe UI",-apple-system,"Helvetica Neue","Noto Sans Thai","Leelawadee UI",Thonburi,Tahoma,sans-serif;
  --mono:ui-monospace,"SF Mono","Cascadia Mono",Consolas,Menlo,monospace;
  color-scheme:light;
}
*{box-sizing:border-box}
html{-webkit-print-color-adjust:exact;print-color-adjust:exact}
body{margin:0;background:var(--wash);color:var(--ink);font:15px/1.55 var(--body)}
main{max-width:980px;margin:0 auto;background:var(--paper);padding:40px 48px 56px}
h1,h2,h3,p{margin:0}
h1{font-size:34px;line-height:1.15;letter-spacing:-.01em;font-weight:700;overflow-wrap:anywhere}
h2{font-size:22px;line-height:1.3;font-weight:650;text-wrap:balance}
h3{font-size:17px;font-weight:650;margin:0 0 14px;display:flex;align-items:baseline;gap:10px;flex-wrap:wrap}
h3 small{font-size:13px;font-weight:400;color:var(--muted)}
section{margin-top:40px}
.mono{font-family:var(--mono);font-size:.92em;font-variant-numeric:tabular-nums;overflow-wrap:anywhere}
.muted{color:var(--muted)}
.num{font-variant-numeric:tabular-nums}
.head{display:flex;justify-content:space-between;gap:24px;align-items:flex-end;padding-bottom:20px;border-bottom:3px solid var(--ink)}
.eyebrow{font-size:12.5px;letter-spacing:.09em;text-transform:uppercase;color:var(--accent);font-weight:650;margin-bottom:6px}
.head .sub{color:var(--muted);margin-top:6px;font-size:15px}
.head .made{text-align:right;font-size:13px;color:var(--muted)}
img.logo{max-height:64px;max-width:260px;display:block;margin:0 0 14px}
.mpage{margin-top:56px;padding-top:28px;border-top:3px solid var(--ink)}
.mname{font-size:28px;line-height:1.2;font-weight:700;overflow-wrap:anywhere}
.mblock{margin-top:26px;padding-top:18px;border-top:1px solid var(--line)}
.mblock .mh{display:flex;flex-wrap:wrap;gap:4px 14px;align-items:center;margin-bottom:10px} .mblock .mname{font-size:20px} .mblock ul.todo{margin-top:12px}
.st{display:inline-flex;align-items:center;gap:6px;font-weight:650;font-size:13px;padding:3px 10px 3px 7px;border-radius:999px;white-space:nowrap}
.st svg{width:15px;height:15px;flex:none}
.st.ok{color:var(--ok);background:var(--ok-bg)} .st.warn{color:var(--warn);background:var(--warn-bg)}
.st.bad{color:var(--bad);background:var(--bad-bg)} .st.none{color:var(--none);background:var(--none-bg)} .st.seen{color:var(--accent);background:var(--none-bg)}
.ico{width:20px;height:20px;flex:none} .ico.ok{color:var(--ok)} .ico.warn{color:var(--warn)} .ico.bad{color:var(--bad)} .ico.none{color:var(--none)} .ico.seen{color:var(--accent)}
.verdict{margin-top:28px;padding:22px 24px;border-radius:10px;border-left:8px solid;display:grid;gap:8px}
.verdict.bad{background:var(--bad-bg);border-color:var(--bad)} .verdict.warn{background:var(--warn-bg);border-color:var(--warn)}
.verdict.ok{background:var(--ok-bg);border-color:var(--ok)} .verdict.none{background:var(--none-bg);border-color:var(--none)}
.verdict .st{justify-self:start;background:var(--paper)}
.verdict p{max-width:78ch;overflow-wrap:anywhere}
.tiles{display:grid;grid-template-columns:repeat(4,1fr);gap:12px;margin-top:16px}
.tile{border:1px solid var(--line);border-radius:10px;padding:14px 16px;display:flex;flex-direction:column;gap:2px;min-width:0}
.tile .k{font-size:12.5px;color:var(--muted);letter-spacing:.02em}
.tile .v{font-size:25px;font-weight:700;line-height:1.2;font-variant-numeric:tabular-nums;letter-spacing:-.01em}
.tile .v small{font-size:14px;font-weight:600}
.tile .d{font-size:13px;color:var(--muted);overflow-wrap:anywhere}
.bar{display:flex;height:14px;border-radius:7px;overflow:hidden;gap:2px;margin:6px 0 2px}
.bar i{display:block;min-width:6px} .bar .ok{background:var(--ok)} .bar .warn{background:#d99a2b} .bar .bad{background:var(--bad)} .bar .none{background:#aab3bf}
.counts{display:grid;grid-template-columns:repeat(4,1fr);gap:12px;margin-top:14px} .counts.five{grid-template-columns:repeat(5,1fr)}
.count{display:flex;flex-direction:column;gap:4px;padding:12px 14px;border-radius:10px;border:1px solid var(--line);align-items:flex-start;min-width:0}
.count b{font-size:30px;line-height:1;font-variant-numeric:tabular-nums}
.count span.w{font-size:12.5px;color:var(--muted)}
.need{border:1px solid var(--line);border-left:6px solid var(--bad);border-radius:10px;padding:16px 18px;display:grid;gap:10px}
.need.warn{border-left-color:#d99a2b}
.need + .need{margin-top:12px}
.need.slim{border-width:0 0 0 4px;border-radius:0;padding:2px 14px;gap:3px} .need.slim .t{font-size:15px} .need.slim + .need.slim{margin-top:12px} .need.slim .why{font-size:13.5px;max-width:none}
.need.slim .t .ico{margin-top:2px} .need.slim .chip{background:none;padding:0;border-radius:0} .need.slim .chips,.need.slim .why{padding-left:30px}
.list td:nth-child(1){width:22%} .list td:nth-child(2){width:24%} .list td:nth-child(3){width:16%} .list td:nth-child(5){width:24%}
.nm{white-space:nowrap}
.need .t{font-size:17px;font-weight:650;display:flex;gap:10px;align-items:flex-start}
.need .t .ico{margin-top:3px}
.need .why{color:var(--muted);max-width:78ch;overflow-wrap:anywhere}
.chips{display:flex;flex-wrap:wrap;gap:8px}
.chip{background:var(--wash);border-radius:6px;padding:4px 10px;font-size:13px;display:inline-flex;gap:8px;align-items:baseline;min-width:0}
.chip b{font-weight:600;color:var(--muted);font-size:12px;white-space:nowrap}
ul.todo{list-style:none;margin:16px 0 0;padding:0;display:grid;gap:8px}
ul.todo li{display:grid;grid-template-columns:20px 1fr;gap:10px;align-items:start}
ul.todo li::before{content:"";width:16px;height:16px;border:1.6px solid var(--muted);border-radius:4px;margin-top:3px}
ul.todo small{display:block;color:var(--muted);font-size:13px}
ul.todo.done li::before{content:none} ul.todo.done .ico{width:18px;height:18px;margin-top:2px}
ul.notes,ol.notes{margin:10px 0 0;padding:0 0 0 18px;color:var(--muted);display:grid;gap:5px;max-width:92ch} ul.notes li{overflow-wrap:anywhere}
.plan td:nth-child(1){width:21%} .plan td:nth-child(2){width:24%} .plan td:nth-child(3){width:16%} .plan td:nth-child(4){width:21%}
.pair{display:grid;grid-template-columns:1fr 44px 1fr;align-items:stretch}
.box{border:1px solid var(--line);border-radius:10px;padding:16px 18px;display:grid;gap:6px;align-content:start;min-width:0}
.box .lbl{font-size:12.5px;letter-spacing:.08em;text-transform:uppercase;color:var(--muted);font-weight:650}
.box .name{font-size:19px;font-weight:700;overflow-wrap:anywhere}
.box dl{margin:6px 0 0;display:grid;grid-template-columns:minmax(90px,auto) 1fr;gap:4px 14px;font-size:14px}
.box dt{color:var(--muted)} .box dd{margin:0;overflow-wrap:anywhere;min-width:0}
.arrow{display:flex;align-items:center;justify-content:center;color:var(--accent)}
.arrow svg{width:28px;height:28px}
.tags{display:flex;gap:8px;flex-wrap:wrap;margin-top:12px}
.tag{border:1px solid var(--line);border-radius:14px;padding:3px 12px;font-size:13px;overflow-wrap:anywhere}
.tag b{font-weight:650}
.wrap{overflow-x:auto}
table{border-collapse:collapse;width:100%;font-size:14px}
th{font-size:12px;letter-spacing:.06em;text-transform:uppercase;color:var(--muted);font-weight:650;text-align:left;padding:8px 10px;border-bottom:2px solid var(--line);white-space:nowrap}
td{padding:10px;border-bottom:1px solid var(--line);vertical-align:top;overflow-wrap:break-word}
td.r,th.r{text-align:right} td.nw{white-space:nowrap;overflow-wrap:normal}
tr:last-child td{border-bottom:0}
tr.more td{border-bottom:0;padding-bottom:2px} tr.notes td{padding-top:0}
.sub{font-size:13px;color:var(--muted)}
h4{font-size:13px;letter-spacing:.07em;text-transform:uppercase;color:var(--muted);font-weight:650;margin:22px 0 6px}
td .to{color:var(--accent);padding:0 6px}
.tok{color:var(--ok);font-weight:650} .tbad{color:var(--bad);font-weight:650}
.grpbox{border:1px solid var(--line);border-radius:10px;padding:14px 16px;margin-top:12px}
.legend{display:flex;flex-wrap:wrap;gap:8px 18px;font-size:13px;color:var(--muted);margin:-6px 0 14px}
.legend span{display:inline-flex;gap:6px;align-items:center}
.checks{display:grid;gap:0;border:1px solid var(--line);border-radius:10px;overflow:hidden}
.checks .grp{background:var(--wash);font-size:12.5px;letter-spacing:.07em;text-transform:uppercase;color:var(--muted);font-weight:650;padding:8px 16px}
.check{display:grid;grid-template-columns:22px 1fr auto;gap:12px;padding:11px 16px;border-top:1px solid var(--line);align-items:start}
.check .q{font-weight:600}
.check .ev{color:var(--muted);font-size:13.5px;max-width:78ch;overflow-wrap:anywhere}
.check.bad{background:var(--bad-bg)}
.line{list-style:none;margin:0;padding:0;display:grid;grid-template-columns:repeat(6,1fr);row-gap:18px}
.line li{position:relative;padding-top:22px;font-size:13px;padding-right:10px;min-width:0;overflow-wrap:anywhere}
.line li::before{content:"";position:absolute;top:6px;left:0;right:0;height:2px;background:var(--line)}
.line li::after{content:"";position:absolute;top:1px;left:0;width:12px;height:12px;border-radius:50%;background:var(--accent)}
.line li.bad::after{background:var(--bad)}
.line b{display:block;font-family:var(--mono);font-size:13px;font-variant-numeric:tabular-nums}
.line span{display:block} .line span.s{color:var(--muted);font-size:12.5px}
details{border:1px solid var(--line);border-radius:10px;padding:0 16px;margin-top:10px}
details summary{cursor:pointer;font-weight:600;padding:12px 0}
details[open]{padding-bottom:12px}
pre{font:12px/1.5 var(--mono);white-space:pre-wrap;word-break:break-word;background:var(--wash);padding:10px 12px;border-radius:8px;margin:6px 0 0}
.remark{white-space:pre-line;margin:16px 0 0;max-width:92ch;overflow-wrap:anywhere}
.tests{table-layout:fixed} .tests th:nth-child(1){width:23%} .tests th:nth-child(2){width:20%} .tests th:nth-child(3){width:25%} .tests th:nth-child(4){width:16%} .tests th{white-space:normal}
.tests td{height:58px;border-right:1px solid var(--line)} .tests td:last-child{border-right:0} .tests tr:last-child td{border-bottom:1px solid var(--line)}
.ticks{display:grid;gap:2px}
.ticks span::before{content:"";display:inline-block;width:11px;height:11px;border:1.4px solid var(--muted);border-radius:3px;margin-right:7px;vertical-align:-1px}
.sign{display:grid;grid-template-columns:1fr 1fr;gap:28px;margin-top:8px}
.sign div{border-bottom:1.5px solid var(--ink);height:54px;display:flex;align-items:flex-end;font-size:12.5px;color:var(--muted);padding-bottom:4px}
.foot{margin-top:44px;padding-top:14px;border-top:1px solid var(--line);font-size:12.5px;color:var(--muted);max-width:92ch}
a{color:var(--accent)}
body:lang(th){line-height:1.75}
body:lang(th) h1{line-height:1.3} body:lang(th) .mname{line-height:1.35} body:lang(th) h2{line-height:1.45}
body:lang(th) .tile .v{line-height:1.35} body:lang(th) .count b{line-height:1.2}
body:lang(th) .eyebrow,body:lang(th) th,body:lang(th) h4,body:lang(th) .box .lbl,body:lang(th) .checks .grp{letter-spacing:.02em}
@media screen and (max-width:760px){
  main{padding:24px 16px 40px} .tiles,.counts,.counts.five{grid-template-columns:1fr 1fr}
  .pair{grid-template-columns:1fr} .arrow{transform:rotate(90deg);padding:6px}
  .line{grid-template-columns:1fr 1fr} .head{flex-direction:column;align-items:flex-start} .head .made{text-align:left}
  .check{grid-template-columns:22px 1fr} .check .st{grid-column:2;justify-self:start}
}
@page{size:A4;margin:14mm}
@media print{
  body{background:#fff;font-size:9.5pt;line-height:1.45} body:lang(th){line-height:1.6} main{max-width:none;padding:0}
  h1{font-size:20pt} h2{font-size:14pt} h3{font-size:12pt;margin-bottom:8px} .mname{font-size:16pt} .mblock .mname{font-size:12.5pt}
  section{margin-top:20px} .head{padding-bottom:12px} .head .sub{font-size:9.5pt} .head .made,.sub,.chip,.tag,.legend,.foot{font-size:8.5pt} .foot{margin-top:24px}
  .verdict{margin-top:16px;padding:12px 16px;gap:4px} .st{font-size:8.5pt;padding:1px 8px 1px 5px} .st svg{width:12px;height:12px}
  .tiles,.counts{gap:8px;margin-top:10px} .tile,.count{padding:8px 11px} .tile .v{font-size:15pt} .tile .v small{font-size:9pt} .tile .k,.tile .d,.count span.w{font-size:8.5pt} .count b{font-size:17pt}
  .need{padding:9px 13px;gap:5px} .need .t{font-size:10.5pt} .need.slim{padding:0 10px;gap:1px} .need.slim + .need.slim{margin-top:7px} .need.slim .t{font-size:9.8pt} .need.slim .chips,.need.slim .why{padding-left:26px} .need .why,.need.slim .why,.check .ev,ul.todo small{font-size:8.5pt} .ico{width:16px;height:16px}
  .box{padding:10px 13px} .box .name{font-size:12pt} .box dl{font-size:9pt}
  table{font-size:8.8pt} th{font-size:7.5pt;padding:4px 7px} td{padding:4px 7px} td .st{padding:0 7px 0 4px} h4{font-size:8.5pt;margin:14px 0 4px}
  .checks{display:block} .check{padding:6px 12px;gap:9px} .checks .grp{padding:4px 12px;font-size:8pt} ul.todo{gap:5px;margin-top:10px} ul.todo li::before{width:13px;height:13px}
  .line li{font-size:8.5pt} .line b{font-size:8.5pt} .line span.s{font-size:8pt} pre{font-size:7.5pt;padding:7px 9px} .sign{margin-top:0}
  .need .why,.verdict p,.check .ev,.foot{max-width:none} .grpbox th{white-space:normal}
  .need,.box,.check,.tile,.count,tr,.grpbox,.sign,.legend,ul.todo li{break-inside:avoid} h3,h4,.legend,.checks .grp,.mblock .mh,tr.more{break-after:avoid} thead{display:table-header-group}
  details{border:0;padding:0} details>summary{list-style:none;padding:6px 0}
  .pb{break-before:page} .mpage{break-before:page;border-top:0;margin-top:0;padding-top:0} .mblock{margin-top:16px;padding-top:11px}
  .wrap{overflow:visible}
}
`

const reportSVG = `<svg width="0" height="0" style="position:absolute" aria-hidden="true"><defs>
<symbol id="i-ok" viewBox="0 0 20 20"><circle cx="10" cy="10" r="9" fill="currentColor"/><path d="M5.8 10.4l2.8 2.8 5.6-6" fill="none" stroke="#fff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></symbol>
<symbol id="i-warn" viewBox="0 0 20 20"><circle cx="10" cy="10" r="8" fill="none" stroke="currentColor" stroke-width="2"/><path d="M10 2a8 8 0 0 1 0 16z" fill="currentColor"/></symbol>
<symbol id="i-bad" viewBox="0 0 20 20"><path d="M10 1.6 19 17.4H1z" fill="currentColor"/><path d="M10 7.4v4.6" stroke="#fff" stroke-width="2" stroke-linecap="round"/><circle cx="10" cy="14.7" r="1.1" fill="#fff"/></symbol>
<symbol id="i-seen" viewBox="0 0 20 20"><circle cx="10" cy="10" r="8" fill="none" stroke="currentColor" stroke-width="2"/><path d="M6.2 10.3l2.5 2.5 5-5.4" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></symbol>
<symbol id="i-none" viewBox="0 0 20 20"><circle cx="10" cy="10" r="8" fill="none" stroke="currentColor" stroke-width="2" stroke-dasharray="3 2.6"/></symbol>
<symbol id="i-arrow" viewBox="0 0 28 28"><path d="M4 14h18M15 7l7 7-7 7" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/></symbol>
</defs></svg>`

var reportTmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"size":  func(n int64) string { return transfer.Human(n) },
	"dur":   reportDur,
	"durw":  func(w map[string]string, s float64) string { return durWords(s, w) },
	"when":  reportTime,
	"clock": func(t time.Time) string { return t.Format("15:04:05") },
	"rec":   func(line string) string { return line },
	"join":  func(l []string) string { return strings.Join(l, ", ") },
	"st":    stHTML,
	"ico":   icoHTML,
	"css":   func() template.CSS { return template.CSS(reportCSS) },
	"svg":   func() template.HTML { return template.HTML(reportSVG) },
	"names": namesHTML,
	"wf":    func(w map[string]string, key string, a ...interface{}) string { return sprintfWord(w[key], a...) },
	"dec":   func(d string) string { return d },
	"uphow": func(u string) string { return u },
	"lt":    func(s string) string { return s },
	"gw":    func(s string) string { return s },
	"who":   func(s string) string { return s },
	"holdSecs": func(h GroupHoldSpan) float64 {
		if h.Until == nil {
			return 0
		}
		return h.Until.Sub(h.At).Seconds()
	},
}).Parse(`{{define "head"}}<!DOCTYPE html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} {{.H1}} {{.Stamp}}</title>
<style>{{css}}</style></head>
<body lang="{{.Lang}}">{{svg}}<main>
<header class="head"><div>{{if .Logo}}<img class="logo" src="{{.Logo}}" alt="">{{end}}<p class="eyebrow">{{.Eyebrow}}</p><h1>{{.H1}}</h1>
<p class="sub">{{if .Customer}}{{.W.for}} <b>{{.Customer}}</b> · {{end}}{{.Sub}}</p>{{if .Paper.Project}}<p class="sub">{{index .W "p.paper.project"}} <b>{{.Paper.Project}}</b></p>{{end}}</div>
<p class="made">{{if .Paper.PreparedBy}}{{index .W "p.paper.by"}} <b>{{.Paper.PreparedBy}}</b><br>{{end}}{{.W.made}} {{when .Now}}<br>{{.W.zone}} {{.ZoneName}}<br>{{.W.by}} {{.Version}}</p></header>
{{if .Paper.Remark}}<p class="remark">{{.Paper.Remark}}</p>{{end}}
{{end}}

{{define "top"}}{{template "head" .}}{{with .Sum}}
<div class="verdict {{.K}}">{{st .K .Pill}}<h2>{{.H}}</h2>{{if .P}}<p>{{.P}}</p>{{end}}</div>
{{if .N}}<section style="margin-top:22px"><div class="bar" role="img" aria-label="{{range .Counts}}{{.N}} {{.Word}}. {{end}}">{{range .Counts}}{{if .N}}<i class="{{.K}}" style="flex:{{.N}}"></i>{{end}}{{end}}</div>
<div class="counts{{if gt (len .Counts) 4}} five{{end}}">{{range .Counts}}<div class="count"><b>{{.N}}</b>{{st .K .Word}}<span class="w">{{.Sub}}</span></div>{{end}}</div></section>
{{if .Needs}}<section><h3>{{index $.W "p.s.needs"}}</h3>
{{range .Needs}}<div class="need slim {{.K}}"><div class="t">{{ico .K}}<span>{{.T}}</span></div>{{if .Chips}}<div class="chips">{{range .Chips}}<span class="chip">{{if .K}}<b>{{.K}}</b>{{end}}<span class="mono">{{names .V}}</span></span>{{end}}</div>{{end}}{{if .Why}}<p class="why">{{.Why}}</p>{{end}}</div>
{{end}}{{if .MoreNeeds}}<p class="sub" style="margin-top:10px">{{wf $.W "p.s.moreneeds" .MoreNeeds}}</p>{{end}}</section>{{end}}
<section><h3>{{index $.W "p.s.numbers"}}</h3><div class="tiles">{{range .Tiles}}<div class="tile"><span class="k">{{.K}}</span><span class="v">{{.V}}</span><span class="d">{{.D}}</span></div>{{end}}</div>
{{if .Tags}}<div class="tags">{{range .Tags}}<span class="tag"><span class="muted">{{.K}}</span> <b>{{.V}}</b></span>{{end}}</div>{{end}}</section>
{{if .Todo}}<section><h3>{{index $.W "p.s.todo"}}</h3>{{template "todo" .Todo}}</section>{{end}}
{{if .Notes}}<section><h3>{{index $.W "p.s.notes"}}</h3>{{template "notes" .Notes}}</section>{{end}}
{{if .Ticked}}<section><h3>{{index $.W "p.h.done"}} <small>{{index $.W "p.h.done.small"}}</small></h3>{{template "ticked" .Ticked}}</section>{{end}}
<section><h3>{{index $.W "p.h.sign"}}</h3>{{template "sign" $.Sign}}</section>
{{if $.Groups}}<section><h3>{{$.W.groups}}</h3>
<p class="sub">{{index $.W "g.order"}}</p>
{{range $.Groups}}<div class="grpbox"><p><b>{{.Name}}</b>{{if .Note}} <span class="muted">· {{.Note}}</span>{{end}}<br>
{{if .Asked.IsZero}}<span class="muted">{{index $.W "g.none"}}</span>{{else}}{{index $.W "g.asked"}} {{when .Asked}}{{if .By}} {{index $.W "g.by"}} {{who .By}}{{end}} ·
{{if .Ended.IsZero}}{{index $.W "g.running"}}{{else}}{{index $.W "g.ended"}} {{when .Ended}}{{end}} ·
{{index $.W "g.result"}}: <span class="{{if eq .Result "done"}}tok{{else}}tbad{{end}}">{{if .Skipped}}{{wf $.W "gp.done.skip" (join .Skipped)}}{{else}}{{index $.W (print "gp." .Result)}}{{end}}</span>{{if .Why}} ({{.Why}}){{end}}{{end}}</p>
{{if .Holds}}<p class="sub">{{index $.W "g.holds"}}:{{range .Holds}}<br>{{when .At}}{{if .Until}} – {{clock .Until}} ({{durw $.W (holdSecs .)}}){{else}} – {{index $.W "g.running"}}{{end}}: {{if .Name}}{{.Name}}: {{end}}{{gw .Text}}{{end}}</p>{{end}}
{{if .Decisions}}<p class="sub">{{index $.W "g.decisions"}}:{{range .Decisions}}<br>{{dec .}}{{end}}</p>{{end}}
{{if .Away.Secs}}<p class="sub"><b>{{index $.W "g.away"}}</b>: {{clock .Away.From}} – {{clock .Away.To}} ({{durw $.W .Away.Secs}}){{range .Tiers}}{{if .Away.Secs}} · {{index $.W "g.tier"}} {{.Tier}}: {{clock .Away.From}} – {{clock .Away.To}} ({{durw $.W .Away.Secs}}){{end}}{{end}}<br>{{index $.W "g.away.d"}}</p>{{end}}
<div class="wrap"><table>
<tr><th class="r">{{index $.W "g.tier"}}</th><th>{{$.W.machine}}</th><th>{{$.W.state}}</th><th>{{index $.W "g.part"}}</th><th>{{index $.W "g.moment"}}</th><th>{{index $.W "g.started"}}</th><th>{{index $.W "g.up"}}</th></tr>
{{range .Machines}}<tr><td class="r">{{.Tier}}</td><td><b>{{.Name}}</b></td><td>{{with index $.W (print "st." .State)}}{{.}}{{else}}{{.State}}{{end}}</td><td>{{index $.W (print "gs." .Status)}}{{if .Note}}<div class="sub">{{gw .Note}}</div>{{end}}</td>
<td class="nw">{{if .Moment.IsZero}}—{{else}}{{clock .Moment}}<div class="sub">{{index $.W (print "gm." .MomentHow)}}{{if .PausedSecs}} · {{wf $.W "g.paused" (durw $.W .PausedSecs)}}{{end}}{{with .RanOn}}{{if .Net}} · {{wf $.W "g.netshut" (durw $.W .Seconds)}}{{else if and (not .Kept) .Seconds}} · {{wf $.W "g.ranon" (durw $.W .Seconds)}}{{end}}{{end}}</div>{{end}}</td>
<td class="nw">{{if .Started.IsZero}}—{{else}}{{when .Started}}{{end}}</td><td>{{if .Up.IsZero}}—{{else}}{{when .Up}}{{end}}{{if .UpHow}}<div class="sub">{{uphow .UpHow}}</div>{{end}}</td></tr>
{{end}}</table></div></div>
{{end}}</section>{{end}}
<section{{if gt .N 12}} class="pb"{{end}}><h3>{{wf $.W "p.s.all" .N}} <small>{{index $.W "p.s.all.small"}}</small></h3><div class="wrap"><table class="list">
<thead><tr><th>{{index $.W "p.s.th.machine"}}</th><th>{{$.W.result}}</th><th>{{index $.W "p.s.th.fromto"}}</th><th>{{$.W.cutoverat}}</th><th>{{index $.W "p.s.th.src"}}</th></tr></thead>
{{range .Rows}}<tr><td><b>{{if .Full}}<a href="#m-{{.ID}}">{{.Name}}</a> ▸{{else}}{{.Name}}{{end}}</b>{{if .Sub}}<div class="sub">{{.Sub}}</div>{{end}}</td><td>{{st .K .Word}}{{if .Note}}<div class="sub" style="margin-top:3px">{{.Note}}</div>{{end}}</td>
<td>{{.From}}{{if .Box}}<div class="sub">{{.Box}}</div>{{end}}<div><span class="to" style="padding-left:0">→</span>{{.To}}</div></td><td class="nw"><span class="mono">{{.At}}</span>{{if .Took}}<div class="sub">{{.Took}}</div>{{end}}</td><td>{{.SrcNow}}</td></tr>
{{end}}</table></div><p class="sub" style="margin-top:10px">{{index $.W "p.s.note"}}</p>
{{if .FullCap}}<p class="sub" style="margin-top:6px">{{wf $.W "p.s.fullcap" .FullCap}}</p>{{end}}</section>
{{end}}{{if $.Tests}}<section class="pb"><h3>{{index $.W "p.h.tests"}} <small>{{index $.W "p.h.tests.small"}}</small></h3>{{template "tests" $}}</section>{{end}}{{end}}{{end}}

{{define "machine"}}{{$W := .W}}{{if not .Solo}}<div class="mpage" id="m-{{.M.ID}}"><p class="eyebrow">{{.W.title}} · {{index .W "p.kind.machine"}}</p><h2 class="mname">{{.M.Name}}</h2>{{end}}
<div class="verdict {{.K}}">{{st .K .Pill}}<h2>{{.H}}</h2>{{if .P}}<p>{{.P}}</p>{{end}}</div>
<div class="tiles">{{range .Tiles}}<div class="tile"><span class="k">{{.K}}</span><span class="v">{{.V}}</span><span class="d">{{.D}}</span></div>{{end}}</div>
{{if or .Needs .Todo2 .Ticked .Notes}}<section><h3>{{index .W "p.h.need"}}</h3>
{{range .Needs}}<div class="need {{.K}}"><div class="t">{{ico .K}}<span>{{.T}}</span></div>{{if .Chips}}<div class="chips">{{range .Chips}}<span class="chip">{{if .K}}<b>{{.K}}</b>{{end}}<span class="mono">{{names .V}}</span></span>{{end}}</div>{{end}}{{if .Why}}<p class="why">{{.Why}}</p>{{end}}</div>
{{else}}<p class="muted">{{index .W "p.h.noneed"}}</p>{{end}}
{{if .Todo2}}<h4>{{index .W "p.h.todo"}}</h4>{{template "todo" .Todo2}}{{end}}
{{if .Ticked}}<h4>{{index .W "p.h.done"}} · {{index .W "p.h.done.small"}}</h4>{{template "ticked" .Ticked}}{{end}}
{{if .Notes}}<h4>{{index .W "p.s.notes"}}</h4>{{template "notes" .Notes}}{{end}}
</section>{{end}}
<section><h3>{{index .W "p.h.fromto"}}</h3><div class="pair"><div class="box"><span class="lbl">{{.W.source}}</span><span class="name">{{.M.Source}}</span><dl>{{range .Src}}<dt>{{.K}}</dt><dd>{{.V}}</dd>{{end}}</dl></div>
<div class="arrow"><svg><use href="#i-arrow"/></svg></div>
<div class="box"><span class="lbl">{{.W.to}}</span><span class="name">{{if .M.VMName}}{{.M.VMName}}{{else}}—{{end}}</span><dl>{{range .Dst}}<dt>{{.K}}</dt><dd>{{.V}}</dd>{{end}}</dl></div></div>
<div class="tags">{{range .Tags}}<span class="tag"><span class="muted">{{.K}}</span> <b>{{.V}}</b></span>{{end}}</div>
{{if .Cards}}<h4>{{.W.nics}}</h4><div class="wrap"><table>
<tr><th>{{index .W "p.h.card"}}</th><th>{{.W.source}}</th><th>{{.W.to}}</th><th>{{index .W "p.h.addr"}}</th><th>{{index .W "p.h.state"}}</th></tr>
{{range .Cards}}<tr><td class="nw"><b>{{.No}}</b></td><td>{{if .SrcNet}}{{.SrcNet}}{{else}}{{.SrcName}}{{end}}{{if and .SrcNet .SrcName}} <span class="muted">({{.SrcName}})</span>{{end}}<div class="sub mono nm">{{.SrcMAC}}</div></td>
<td>{{.NewNet}}{{if .NewModel}} <span class="muted">({{.NewModel}})</span>{{end}}<div class="sub mono nm">{{.NewMAC}}</div></td>
<td><span class="mono">{{if .SrcAddrs}}{{.SrcAddrs}}{{else}}—{{end}}</span>{{if .NewAddrs}}<div class="sub">{{if .Given}}{{index $W "p.h.given"}}{{else}}{{index $W "p.h.reported"}}{{end}} <span class="mono">{{.NewAddrs}}</span>{{if .NewAddrsFrom}} ({{.NewAddrsFrom}}){{end}}</div>{{end}}</td><td class="nw">{{st .K .Word}}</td></tr>
{{end}}</table></div>{{if .MACNote}}<p class="sub" style="margin-top:6px">{{.MACNote}}</p>{{end}}
{{else if .M.NICs}}<h4>{{.W.nics}}</h4><p class="mono">{{range .M.NICs}}{{.}}<br>{{end}}</p>{{if .M.VMMACs}}<p class="sub">{{.W.macs}}: <span class="mono">{{join .M.VMMACs}}</span></p>{{end}}{{end}}
{{if .DiskRows}}<h4>{{.W.disks}}</h4><div class="wrap"><table>
<tr><th>{{.W.disks}}</th><th class="r">{{index .W "p.h.sizecol"}}</th><th>{{index .W "p.h.onnew"}}</th><th>{{index .W "p.h.copied"}}</th></tr>
{{range .DiskRows}}<tr><td><b>{{.Name}}</b></td><td class="r nw num">{{.Size}}</td><td>{{if .Bus}}{{.Bus}}{{else}}—{{end}}</td><td class="nw">{{st .K .Word}}</td></tr>
{{end}}</table></div>{{end}}
{{if .IDs}}<h4>{{index .W "p.h.ids"}}</h4><div class="wrap"><table>
<tr><th></th><th>{{.W.source}}</th><th>{{.W.to}}</th></tr>
{{range .IDs}}<tr><td class="nw muted">{{.Label}}</td><td class="mono">{{.Src}}</td><td class="mono">{{.New}}</td></tr>
{{end}}</table></div>{{end}}</section>
{{if .Groups}}<section><h3>{{index .W "p.h.chk"}} <small>{{index .W "p.h.chk.small"}}</small></h3>
<div class="legend">{{range .Legend}}<span>{{ico .K}}{{.V}}</span>{{end}}</div>
<div class="checks">{{range .Groups}}{{if .Rows}}<div class="grp">{{.Title}}</div>
{{range .Rows}}<div class="check{{if eq .K "bad"}} bad{{end}}">{{ico .K}}<div><div class="q">{{.Q}}</div><div class="ev">{{.Ev}}{{if .Said}} <b>{{.Said}}</b>{{end}}</div></div>{{st .K (index $W (print "p.st." .K))}}</div>
{{end}}{{end}}{{end}}</div></section>{{end}}
{{if or .Line .NoSteps}}<section><h3>{{.W.steps}}</h3>{{if .NoSteps}}<p class="muted">{{.NoSteps}}</p>{{end}}
{{if .Line}}<ol class="line">{{range .Line}}<li{{if .Bad}} class="bad"{{end}}><b>{{.T}}</b><span>{{.Name}}</span>{{if .Sub}}<span class="s">{{.Sub}}</span>{{end}}</li>{{end}}</ol>{{end}}</section>{{end}}
{{if .Changes}}<section><h3>{{index .W "p.h.chg"}} <small>{{index .W "p.h.chg.small"}}</small></h3><div class="wrap"><table>
<tr><th>{{index .W "p.h.where"}}</th><th>{{index .W "p.h.what"}}</th><th>{{index .W "p.h.still"}}</th></tr>
{{range .Changes}}<tr><td class="nw"><b>{{.Where}}</b></td><td>{{.What}}</td><td>{{if .Bold}}<b>{{.Still}}</b>{{else}}{{.Still}}{{end}}</td></tr>
{{end}}</table></div><p class="sub" style="margin-top:8px">{{index .W "p.chg.note"}}</p></section>{{end}}
<section><details open><summary>{{index .W "p.h.opts"}}</summary><div class="wrap"><table>
<tr><th>{{index .W "p.h.opt"}}</th><th>{{index .W "p.h.chosen"}}</th><th>{{index .W "p.h.happened"}}</th></tr>
{{range .Opts}}<tr><td>{{.Opt}}</td><td>{{.Chosen}}</td><td>{{.What}}</td></tr>
{{end}}</table></div></details>
{{if .Copies}}<details open><summary>{{index .W "p.h.copies"}}</summary>{{if .MoreCopy}}<p class="sub">{{wf .W "p.h.copies.more" .MoreCopy}}</p>{{end}}<div class="wrap"><table>
<tr><th class="r">{{.W.num}}</th><th>{{.W.started}}</th><th>{{.W.kind}}</th><th class="r">{{.W.took}}</th><th class="r">{{.W.compared}}</th><th class="r">{{.W.changed}}</th><th class="r">{{.W.wire}}</th><th>{{.W.result}}</th></tr>
{{range .Copies}}<tr{{if .Notes}} class="more"{{end}}><td class="r">{{.C.No}}</td><td class="nw">{{when .C.Start}}</td><td>{{.Kind}}</td><td class="r nw">{{durw $W .C.Seconds}}</td><td class="r nw">{{size .C.Compared}}</td><td class="r nw">{{size .C.Changed}}</td><td class="r nw">{{size .C.Wire}}</td>
<td><span class="{{if eq .Class "ok"}}tok{{else if eq .Class "bad"}}tbad{{end}}">{{.Result}}</span></td></tr>
{{if .Notes}}<tr class="notes"><td></td><td colspan="7">{{range .Notes}}<div class="sub">{{.}}</div>{{end}}</td></tr>{{end}}
{{end}}</table></div></details>{{end}}
{{if .RecHead}}<details open><summary>{{index .W "p.h.rec"}} <span class="sub">({{.W.recordclock}})</span></summary>{{with index .W "p.rec.lang"}}<p class="sub">{{.}}</p>{{end}}<pre>{{range .RecHead}}{{rec .}}
{{end}}{{if .RecSkip}}{{wf .W "p.h.rec.skip" .RecSkip}}
{{end}}{{range .RecTail}}{{rec .}}
{{end}}</pre></details>{{end}}</section>
{{if .Solo}}{{if .Tests}}<section><h3>{{index .W "p.h.tests"}} <small>{{index .W "p.h.tests.small"}}</small></h3>{{template "tests" .}}</section>{{end}}
<section><h3>{{index .W "p.h.sign"}}</h3>{{template "sign" .Sign}}</section>{{else}}</div>{{end}}
{{end}}

{{define "sign"}}<div class="sign">{{range .}}<div>{{.}}</div>{{end}}</div>{{end}}
{{define "tests"}}{{$W := .W}}<div class="wrap"><table class="tests">
<thead><tr><th>{{index $W "p.o.machine"}}</th><th>{{index $W "p.o.what"}}</th><th>{{index $W "p.o.result"}}</th><th>{{index $W "p.o.who"}}</th><th>{{index $W "p.o.sign"}}</th></tr></thead>
{{range .Tests}}<tr><td><b>{{.Name}}</b>{{if .VM}}<div class="sub">{{.VM}}</div>{{end}}{{if .Addr}}<div class="sub mono">{{names .Addr}}</div>{{end}}</td>
<td>{{range .What}}<div>{{.}}</div>{{else}}{{index $W "p.o.app"}}{{end}}</td>
<td><div class="ticks"><span>{{index $W "p.o.works"}}</span><span>{{index $W "p.o.some"}}</span><span>{{index $W "p.o.not"}}</span></div></td><td></td><td></td></tr>
{{end}}</table></div>{{end}}

{{define "todo"}}<ul class="todo">{{range .}}<li><div>{{.T}}{{if .Sub}}<small>{{names .Sub}}</small>{{end}}</div></li>{{end}}</ul>{{end}}
{{define "notes"}}<ul class="notes">{{range .}}<li>{{.}}</li>{{end}}</ul>{{end}}
{{define "ticked"}}<ul class="todo done">{{range .}}<li>{{ico "seen"}}<div>{{.T}}<small>{{names .By}}</small></div></li>{{end}}</ul>{{end}}

{{define "blocks"}}<section><h3>{{index .W "p.s.blocks"}} <small>{{index .W "p.s.blocks.small"}}</small></h3></section>{{end}}
{{define "block"}}{{$W := .W}}<div class="mblock" id="m-{{.M.ID}}"><div class="mh"><h2 class="mname">{{.M.Name}}</h2>{{st .K .Pill}}</div>{{if and .P (not .Needs)}}<p class="sub">{{.P}}</p>{{end}}
{{range .Needs}}<div class="need slim {{.K}}"><div class="t">{{ico .K}}<span>{{.T}}</span></div>{{if .Chips}}<div class="chips">{{range .Chips}}<span class="chip">{{if .K}}<b>{{.K}}</b>{{end}}<span class="mono">{{names .V}}</span></span>{{end}}</div>{{end}}{{if .Why}}<p class="why">{{.Why}}</p>{{end}}</div>
{{end}}{{if .Ticked}}{{template "ticked" .Ticked}}{{end}}</div>
{{end}}

{{define "plan"}}{{$W := .W}}{{$Sign := .Sign}}{{with .Plan}}<div class="verdict {{.K}}">{{st .K .Pill}}<h2>{{.H}}</h2>{{if .P}}<p>{{.P}}</p>{{end}}</div>
{{if .Rows}}<div class="tiles">{{range .Tiles}}<div class="tile"><span class="k">{{.K}}</span><span class="v">{{.V}}</span><span class="d">{{.D}}</span></div>{{end}}</div>
<section><h3>{{index $W "pl.s.risks"}}</h3>
{{range .Risks}}<div class="need slim {{.K}}"><div class="t">{{ico .K}}<span>{{.T}}</span></div><div class="chips">{{range .Chips}}<span class="chip"><span class="mono">{{names .K}}</span>{{if .V}}<b>{{.V}}</b>{{end}}</span>{{end}}</div><p class="why">{{.Why}}</p></div>
{{else}}<p class="muted">{{index $W "pl.none"}}</p>{{end}}</section>
<section><h3>{{index $W "pl.s.order"}}</h3><p class="sub">{{index $W "pl.changes"}}</p><div class="wrap"><table class="plan">
<thead><tr><th>{{index $W "pl.th.start"}}</th><th>{{index $W "pl.th.machine"}}</th><th>{{index $W "pl.th.takes"}}</th><th>{{index $W "pl.th.new"}}</th><th>{{index $W "pl.th.old"}}</th></tr></thead>
{{range .Rows}}<tr><td><span class="mono">{{.Start}}{{if .End}}<br>{{.End}}{{end}}</span>{{if .StartSub}}<div class="sub">{{.StartSub}}</div>{{end}}</td><td><b>{{.Name}}</b>{{range .Subs}}<div class="sub">{{.}}</div>{{end}}</td>
<td>{{.Takes}}<div class="sub">{{.TakesSub}}</div></td><td>{{.To}}{{if .New}}<div class="sub">{{.New}}</div>{{end}}{{range .Addrs}}<div class="sub mono">{{.}}</div>{{end}}</td><td>{{.Old}}{{if .OldSub}}<div class="sub">{{.OldSub}}</div>{{end}}</td></tr>
{{end}}</table></div></section>
<section><h3>{{index $W "pl.s.steps"}}</h3><ol class="notes">{{range .Steps}}<li>{{.}}</li>{{end}}</ol></section>
<section><h3>{{index $W "pl.s.back"}}</h3>{{template "notes" .Back}}</section>
<section><h3>{{index $W "pl.s.sign"}}</h3>{{template "sign" $Sign}}</section>{{end}}{{end}}
{{end}}

{{define "bottom"}}<p class="foot">{{.Foot}}{{if .Pages}}<br>{{.W.foot}}{{end}}</p>
</main></body></html>
{{end}}`))

func sprintfWord(format string, a ...interface{}) string {
	if format == "" {
		return ""
	}
	return plainCount(strings.TrimSpace(strings.ReplaceAll(fmt.Sprintf(format, a...), "%!", "")))
}

// plainCount writes "1 machine(s)" as "1 machine" and "3 machine(s)" as
// "3 machines": the report's words carry the number before the noun.
var countNoun = regexp.MustCompile(`(\d+) ((?:more )?)([A-Za-z]+)\(s\)`)

func plainCount(s string) string {
	if !strings.Contains(s, "(s)") {
		return s
	}
	return countNoun.ReplaceAllStringFunc(s, func(x string) string {
		m := countNoun.FindStringSubmatch(x)
		if m[1] == "1" {
			return m[1] + " " + m[2] + m[3]
		}
		return m[1] + " " + m[2] + m[3] + "s"
	})
}

// renderReport makes the HTML page (in memory: tests, and reports that are
// not large).
func renderReport(ms []*reportMachine, lang, version string, now time.Time, opt reportOptions) ([]byte, error) {
	var b bytes.Buffer
	err := renderReportTo(&b, ms, lang, version, now, opt)
	return b.Bytes(), err
}

// renderReportTo writes the page: the head, for a report of several
// machines its first page and the list, then one machine's page after the
// other. A machine's page is built and written before the next is begun, so
// a report of thousands of machines in full holds one page at a time.
// template: the parts of a page, with every time on it in the reader's zone.
func (c reportCtx) template(now time.Time) (*template.Template, error) {
	tmpl, err := reportTmpl.Clone()
	if err != nil {
		return nil, err
	}
	w, z := c.w, c.z
	return tmpl.Funcs(template.FuncMap{
		"when":  c.full,
		"clock": func(t time.Time) string { return t.In(z).Format("15:04:05") },
		"rec":   func(line string) string { return recordLineIn(line, z) },
		"dec":   func(d string) string { return c.days(decisionText(d, w, z)) },
		"uphow": func(u string) string { return c.days(LocalTimes(upHowText(u, w), z, now)) },
		"lt":    func(s string) string { return c.days(LocalTimes(s, z, now)) },
		"gw":    func(s string) string { return c.days(LocalTimes(groupWords(s, w), z, now)) },
		"who":   func(s string) string { return whoText(s, w) },
		"durw":  func(_ map[string]string, s float64) string { return durWords(s, w) },
	}), nil
}

// head: what every page begins and ends with.
func (c reportCtx) head(lang, version string, now time.Time, opt reportOptions) map[string]interface{} {
	now = now.In(c.z)
	return map[string]interface{}{
		"Lang": lang, "W": c.w, "Now": now, "Stamp": now.Format("2006-01-02"), "Version": version, "Title": c.w["title"], "Foot": c.w["p.foot"],
		"Customer": opt.Customer, "Logo": logoURL(opt.Logo), "ZoneName": zoneName(now), "Paper": opt.Paper, "Sign": c.signLines(opt),
	}
}

func renderReportTo(out io.Writer, ms []*reportMachine, lang, version string, now time.Time, opt reportOptions) error {
	lang = reportLang(lang)
	w := reportWords[lang]
	z := opt.zone()
	c := reportCtx{w: w, z: z}
	tmpl, err := c.template(now)
	if err != nil {
		return err
	}
	top := c.head(lang, version, now, opt)
	top["Groups"] = opt.Groups
	solo := opt.Solo && len(ms) == 1
	top["Pages"] = solo || !opt.Brief // there are machines' own pages, with their copies
	var sum *reportSummary
	if solo {
		top["Eyebrow"], top["H1"] = w["title"]+" · "+w["p.kind.machine"], ms[0].Name
		top["Sub"] = joinDot(stateText(ms[0], w), ms[0].Wave)
	} else {
		sum = c.summary(ms, opt)
		if opt.Paper.Tests {
			top["Tests"] = c.testSheet(ms)
		}
		top["Sum"], top["Eyebrow"] = sum, sum.Eyebrow
		top["H1"] = orText(opt.Name, w["p.kind.all"])
		if sum.Kind == "all" {
			top["H1"] = w["title"]
			top["Eyebrow"] = w["p.kind.all"]
		}
		top["Sub"] = joinDot(append([]string{sprintfWord(w["p.s.machines"], len(ms))}, c.onlyWords(opt)...)...)
	}
	if err := tmpl.ExecuteTemplate(out, "top", top); err != nil {
		return err
	}
	if solo {
		p := c.page(reportViewOf(ms[0], w), true)
		p.Sign = c.signLines(opt)
		if opt.Paper.Tests {
			p.Tests = c.testSheet(ms)
		}
		if err := tmpl.ExecuteTemplate(out, "machine", p); err != nil {
			return err
		}
	} else {
		by := make(map[string]*reportMachine, len(ms))
		for _, r := range ms {
			by[r.ID] = r
		}
		part := "machine"
		for _, row := range sum.Rows {
			r := by[row.ID]
			if !row.Full || r == nil {
				continue
			}
			if opt.Brief && part != "block" {
				part = "block"
				if err := tmpl.ExecuteTemplate(out, "blocks", top); err != nil {
					return err
				}
			}
			if err := tmpl.ExecuteTemplate(out, part, c.page(reportViewOf(r, w), false)); err != nil {
				return err
			}
		}
	}
	return tmpl.ExecuteTemplate(out, "bottom", top)
}
