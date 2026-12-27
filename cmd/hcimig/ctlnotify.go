package main

// hcimig ctl notify / hooks: who is told when hcimig needs a person, and
// the calls to the customer's own automation around a cutover
// (/api/notifications, /api/hooks; admins only).
//
// An address of a chat webhook, a shared secret, an SMTP password and a LINE
// token are secrets: they are read from a file (--url-file, --secret-file,
// --password-file, --line-token-file), so that they are not in the shell's
// history or in the list of processes. The manager never sends them back.

import (
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

const ctlNotifyHelp = `  notify [list]                  who is told when hcimig needs a person, and each destination's last result
  notify add-webhook --name N --url-file F [--secret-file F] [--fingerprint SHA256] [--events a,b]
                                 a chat tool or any HTTPS address (https only; --url URL also works, but stays
                                 in the shell's history). events: problem, offline, platform, cutover-start,
                                 cutover-done, wave-done (default: all)
  notify add-line --name N --line-token-file F --to ID[,ID] [--events a,b]
                                 LINE: the channel access token of an account made for hcimig, and the id of each
                                 person (U...) or group (C...). events: at first only problem and platform, since LINE
                                 limits the messages of a month and counts each person who gets one
  notify add-email --name N --host RELAY [--port 587] [--tls starttls|tls|none] [--user U --password-file F]
                   --from A --to a,b [--events a,b]
  notify set <name|id> [the flags above] [--on|--off]
                                 change one; what is not given stays
  notify test <name|id>          send a test message now and say what came back
  notify remove <name|id>
  notify limits [--gather SECONDS] [--per-hour N] [--offline-min M]
                                 how often: without flags, what is set (0 = the default)
  hooks [show] [--job J]         the cutover hooks; with --job, which one applies to that machine at each point
  hooks set <point> [--wave W | --job J] --url-file F [--secret-file F] [--fingerprint SHA256]
            [--timeout SECONDS] [--on-silent stop|go]
                                 point: before-cutover, before-start (gates: only 2xx lets the cutover go on),
                                 after-cutover (told, tried three times). Without --wave / --job: for all machines
  hooks none <point> --wave W | --job J
                                 no hook at this point for that wave or machine, even if the wave or the manager has one
  hooks remove <point> [--wave W | --job J]
  hooks test <point> [--wave W | --job J]
                                 call it now with "test": true and say what came back
`

// fileSecret reads a secret from a file ("-": standard input).
func fileSecret(path, what string) string {
	var b []byte
	var err error
	if path == "-" {
		b, err = readAllStdin()
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		fatal("cannot read %s: %v", what, err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		fatal("%s is empty", what)
	}
	return s
}

func readAllStdin() ([]byte, error) { return io.ReadAll(io.LimitReader(os.Stdin, 1<<16)) }

func commaList(s string) []string {
	out := []string{}
	for _, x := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		out = append(out, x)
	}
	return out
}

// notifyCmd: hcimig ctl notify ...
func (c *ctl) notifyCmd(args []string) {
	action := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	fs := newFlags("ctl notify " + action)
	fs.Usage = flagHelp("notify")
	name := fs.String("name", "", "")
	urlF := fs.String("url", "", "")
	urlFile := fs.String("url-file", "", "")
	secretFile := fs.String("secret-file", "", "")
	fp := fs.String("fingerprint", "", "")
	events := fs.String("events", "", "")
	host := fs.String("host", "", "")
	port := fs.Int("port", 0, "")
	tlsF := fs.String("tls", "", "")
	user := fs.String("user", "", "")
	pwFile := fs.String("password-file", "", "")
	tokenFile := fs.String("line-token-file", "", "")
	from := fs.String("from", "", "")
	to := fs.String("to", "", "")
	on := fs.Bool("on", false, "")
	off := fs.Bool("off", false, "")
	gather := fs.Int("gather", -1, "")
	perHour := fs.Int("per-hour", -1, "")
	offlineMin := fs.Int("offline-min", -1, "")
	var pos []string
	for len(args) > 0 {
		if strings.HasPrefix(args[0], "-") {
			fs.Parse(args)
			args = fs.Args()
			continue
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	view := func() map[string]interface{} {
		out, err := c.call("GET", "/api/notifications", nil)
		if err != nil {
			fatal("%v", err)
		}
		return out
	}
	one := func() map[string]interface{} {
		if len(pos) == 0 {
			fatal("which destination? give its name or id (hcimig ctl notify list)")
		}
		var hit []map[string]interface{}
		for _, d := range list(view(), "destinations") {
			if str(d, "id") == pos[0] || str(d, "name") == pos[0] {
				hit = append(hit, d)
			}
		}
		if len(hit) != 1 {
			fatal("%d destinations are called %q: use the id (hcimig ctl notify list)", len(hit), pos[0])
		}
		return hit[0]
	}
	dest := func(d map[string]interface{}) {
		if set["name"] {
			d["name"] = *name
		}
		if *urlFile != "" {
			d["url"] = fileSecret(*urlFile, "the address (--url-file)")
		} else if *urlF != "" {
			d["url"] = *urlF
		}
		if *secretFile != "" {
			d["secret"] = fileSecret(*secretFile, "the shared secret (--secret-file)")
		}
		if *pwFile != "" {
			d["password"] = fileSecret(*pwFile, "the password (--password-file)")
		}
		if *tokenFile != "" {
			d["token"] = fileSecret(*tokenFile, "the channel access token (--line-token-file)")
		}
		if set["fingerprint"] {
			d["fingerprint"] = *fp
		}
		if set["events"] {
			d["events"] = commaList(*events)
		}
		for k, v := range map[string]*string{"host": host, "tls": tlsF, "user": user, "from": from} {
			if set[k] {
				d[k] = *v
			}
		}
		if set["port"] {
			d["port"] = *port
		}
		if set["to"] {
			d["to"] = commaList(*to)
		}
		if *on {
			d["off"] = false
		}
		if *off {
			d["off"] = true
		}
		out, err := c.call("POST", "/api/notifications", map[string]interface{}{"destination": d})
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() { fmt.Println("saved") })
	}
	switch action {
	case "list":
		out := view()
		c.emit(out, func() {
			ds := list(out, "destinations")
			if len(ds) == 0 {
				fmt.Println("nobody is told: hcimig ctl notify add-webhook / add-line / add-email")
			}
			for _, d := range ds {
				where := str(d, "where")
				switch str(d, "kind") {
				case "email":
					where = fmt.Sprintf("%v through %v:%v", d["to"], d["host"], d["port"])
				case "line":
					where = strings.Trim(fmt.Sprint(d["to"]), "[]")
				}
				state := "nothing sent yet"
				if d["off"] == true {
					state = "switched off"
				} else if l, _ := d["last"].(map[string]interface{}); l != nil {
					state = "last sent " + localWhen(l["at"])
					if l["ok"] != true {
						state = "last try failed " + localWhen(l["at"]) + ": " + localTimes(str(l, "error"))
					}
				}
				state += lineMonth(d)
				fmt.Printf("%-8s %-20s %-8s %s\n         tells: %s; %s\n", str(d, "id"), str(d, "name"), str(d, "kind"), where, tellsOf(d, strs(out, "categories")), state)
			}
			if s, _ := out["settings"].(map[string]interface{}); s != nil {
				fmt.Println(notifyLimits(s))
			}
		})
	case "add-webhook":
		dest(map[string]interface{}{"kind": "webhook"})
	case "add-line":
		dest(map[string]interface{}{"kind": "line"})
	case "add-email":
		dest(map[string]interface{}{"kind": "email"})
	case "set":
		dest(map[string]interface{}{"id": str(one(), "id")})
	case "test":
		d := one()
		out, err := c.call("POST", "/api/notifications/"+url.PathEscape(str(d, "id"))+"/test", nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			if out["ok"] == true {
				fmt.Println(testReached(d))
			} else {
				fmt.Printf("the test message did not reach %s: %s\n", str(d, "name"), str(out, "error"))
			}
		})
		if out["ok"] != true {
			os.Exit(1)
		}
	case "remove":
		d := one()
		if _, err := c.call("DELETE", "/api/notifications/"+url.PathEscape(str(d, "id")), nil); err != nil {
			fatal("%v", err)
		}
		c.emit(map[string]string{"removed": str(d, "id")}, func() { fmt.Printf("removed %s\n", str(d, "name")) })
	case "limits":
		st := map[string]interface{}{}
		for k, v := range map[string]*int{"gather_seconds": gather, "per_hour": perHour, "offline_minutes": offlineMin} {
			if *v >= 0 {
				st[k] = *v
			}
		}
		out := map[string]interface{}{}
		if len(st) == 0 {
			out = view()
		} else {
			var err error
			if out, err = c.call("POST", "/api/notifications", map[string]interface{}{"settings": st}); err != nil {
				fatal("%v", err)
			}
		}
		s, _ := out["settings"].(map[string]interface{})
		c.emit(s, func() {
			fmt.Println(notifyLimits(s))
		})
	default:
		fatal("notify: list, add-webhook, add-line, add-email, set, test, remove or limits")
	}
}

// tellsOf: the categories a destination is told, of all there are. A manager of before names none
// where it is all.
func tellsOf(d map[string]interface{}, all []string) string {
	if e := strs(d, "events"); len(e) > 0 && len(e) < len(all) {
		return strings.Join(e, ", ")
	}
	return "everything"
}

// testReached: what an accepted test message means. LINE takes one for a person who has not
// added the account as a friend like any other, and it arrives nowhere.
func testReached(d map[string]interface{}) string {
	if str(d, "kind") == "line" && strings.Contains(fmt.Sprint(d["to"]), "U") {
		return fmt.Sprintf("LINE took the test message for %s. If it does not arrive on the phone, that person must first add the account as a friend", str(d, "name"))
	}
	return "the test message reached " + str(d, "name")
}

// lineMonth: LINE's own count of the month in which it was asked last, "" where there is none.
func lineMonth(d map[string]interface{}) string {
	mo, _ := d["month"].(map[string]interface{})
	if mo == nil {
		return ""
	}
	at, err := time.Parse(time.RFC3339, str(mo, "at"))
	if now := time.Now(); err != nil || at.Local().Format("2006-01") != now.Format("2006-01") {
		return ""
	}
	if mo["limit"] == nil {
		return fmt.Sprintf("; LINE counts %v messages this month", mo["used"])
	}
	return fmt.Sprintf("; LINE counts %v of %v messages this month", mo["used"], mo["limit"])
}

// notifyLimits: how often messages are sent, in one line.
func notifyLimits(s map[string]interface{}) string {
	return fmt.Sprintf("what happens within %v s goes into one message; at most %v messages an hour to each destination; a machine that is not reporting in is told after %v min",
		s["gather_seconds"], s["per_hour"], s["offline_minutes"])
}

// hooksCmd: hcimig ctl hooks ...
func (c *ctl) hooksCmd(args []string) {
	action := "show"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	fs := newFlags("ctl hooks " + action)
	fs.Usage = flagHelp("hooks")
	wave := fs.String("wave", "", "")
	jobF := fs.String("job", "", "")
	urlF := fs.String("url", "", "")
	urlFile := fs.String("url-file", "", "")
	secretFile := fs.String("secret-file", "", "")
	fp := fs.String("fingerprint", "", "")
	timeout := fs.Int("timeout", 0, "")
	onSilent := fs.String("on-silent", "", "")
	var pos []string
	for len(args) > 0 {
		if strings.HasPrefix(args[0], "-") {
			fs.Parse(args)
			args = fs.Args()
			continue
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	scope, name := "global", ""
	switch {
	case *wave != "" && *jobF != "":
		fatal("--wave or --job, not both")
	case *wave != "":
		scope, name = "wave", *wave
	case *jobF != "":
		scope, name = "machine", str(c.jobByRef(*jobF), "id")
	}
	point := func() string {
		if len(pos) == 0 {
			fatal("which point? before-cutover, before-start or after-cutover")
		}
		return pos[0]
	}
	line := func(p string, h map[string]interface{}) string {
		if h == nil {
			return fmt.Sprintf("  %-15s no hook", p)
		}
		if h["off"] == true {
			return fmt.Sprintf("  %-15s no hook here (set so)", p)
		}
		s := fmt.Sprintf("  %-15s %s, waits %v s", p, str(h, "where"), h["timeout_seconds"])
		if os := str(h, "on_silent"); os != "" {
			s += ", no answer: " + os
		}
		if h["has_secret"] == true {
			s += ", signed"
		}
		if str(h, "fingerprint") != "" {
			s += ", certificate pinned"
		}
		if f := str(h, "from"); f != "" {
			s += " (set for: " + f + ")"
		}
		return s
	}
	points := []string{"before-cutover", "before-start", "after-cutover"}
	switch action {
	case "show":
		p := "/api/hooks"
		if scope == "machine" {
			p += "?job=" + url.QueryEscape(name)
		}
		out, err := c.call("GET", p, nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			level := func(title string, m interface{}) {
				set, _ := m.(map[string]interface{})
				fmt.Println(title)
				for _, p := range points {
					h, _ := set[p].(map[string]interface{})
					fmt.Println(line(p, h))
				}
			}
			if eff, ok := out["effective"]; ok {
				level("applies to "+*jobF+":", eff)
				return
			}
			level("all machines:", out["global"])
			for _, kind := range []string{"waves", "machines"} {
				m, _ := out[kind].(map[string]interface{})
				var names []string
				for k := range m {
					names = append(names, k)
				}
				sort.Strings(names)
				for _, k := range names {
					title := strings.TrimSuffix(kind, "s") + " " + k
					if n := str(m[k].(map[string]interface{}), "name"); kind == "machines" && n != "" {
						title = "machine " + n + " (" + k + ")"
					}
					level(title+":", m[k])
				}
			}
		})
	case "set", "none":
		b := map[string]interface{}{"scope": scope, "name": name, "point": point(), "off": action == "none"}
		if action == "set" {
			if *urlFile != "" {
				b["url"] = fileSecret(*urlFile, "the address (--url-file)")
			} else if *urlF != "" {
				b["url"] = *urlF
			}
			if *secretFile != "" {
				b["secret"] = fileSecret(*secretFile, "the shared secret (--secret-file)")
			}
			if set["fingerprint"] {
				b["fingerprint"] = *fp
			}
			if set["timeout"] {
				b["timeout_seconds"] = *timeout
			}
			if set["on-silent"] {
				b["on_silent"] = *onSilent
			}
		}
		out, err := c.call("POST", "/api/hooks", b)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() { fmt.Println("saved") })
	case "remove":
		q := url.Values{"scope": {scope}, "name": {name}, "point": {point()}}
		out, err := c.call("DELETE", "/api/hooks?"+q.Encode(), nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() { fmt.Println("removed") })
	case "test":
		out, err := c.call("POST", "/api/hooks/test", map[string]interface{}{"scope": scope, "name": name, "point": point()})
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			if out["ok"] == true {
				fmt.Printf("the hook at %s answered HTTP %v in %v ms: %s\n", str(out, "where"), out["status"], out["took_ms"], str(out, "answer"))
			} else if s, _ := out["status"].(float64); s > 0 {
				fmt.Printf("the hook at %s did not allow it: HTTP %v: %s\n", str(out, "where"), out["status"], str(out, "answer"))
			} else {
				fmt.Printf("the hook at %s gave no answer: %s\n", str(out, "where"), str(out, "error"))
			}
		})
		if out["ok"] != true {
			os.Exit(1)
		}
	default:
		fatal("hooks: show, set, none, remove or test")
	}
}
