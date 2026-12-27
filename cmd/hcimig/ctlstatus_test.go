package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ctl status shows the manager's counts. It read the whole state for its tables: 6 MB at 20,000
// machines, and nobody else got an answer from the manager while it was put together.
func TestCtlStatusAsksForTheCountsOnly(t *testing.T) {
	const counts = `"groups":{"problem":12,"ready":40,"to-start":20,"moving":30,"done":310},"copying":25,
		"plans":{"planned":14,"held":1,"waiting":0,"missed":2},"checks":{"look":0,"off":3,"pending":1,"checked":9},"test_vms":0,"unseen_vms":0,
		"problems":[{"cause":"connection-locked:vc-a","text":"The connection vc-a needs its sign-in","count":9,"sample":["db01","db02","db03","db04","db05"]},
			{"cause":"retrying:pass.done","text":"The copy stopped; tried again by itself","count":4,"sample":["app01"]},
			{"cause":"failed:vm.create","text":"Stopped at the step \"create\"","why":"ds1 has 3 GB left","count":1,"sample":["web01"]}],
		"connections_signin":{"count":1,"names":["vc-a"]},"capacity":[{"destination":"hci-a","waiting":10,"fits":3}],
		"app_groups_held":[{"name":"shop","text":"the database did not start"}],"notices":[{"text":"The manager's clock is off."}]}`
	const row = `{"total":1,"machines":[{"id":"j1","kind":"job","name":"web01","status":"copying","group":"moving","percent":33}]}`
	for _, c := range []struct {
		summary, asked, out string
	}{
		{`{"total":412,` + counts, "/api/summary", `Machines: 412 (12 problem, 40 ready, 20 to-start, 30 moving, 310 done)
    25  copying now
    14  cutover planned (--plan planned)
     2  cutover did not start (--plan missed)
     3  new VM left off with its source (--left-off)

What waits for you:
     9  The connection vc-a needs its sign-in (db01, db02, db03, db04, db05 and 4 more) [connection-locked:vc-a]
     1  Stopped at the step "create": ds1 has 3 GB left (web01) [failed:vm.create]
Sign in again on the console, the manager has no password for: vc-a
The cutover of the group shop is held: the database did not start (hcimig ctl app-group show shop)
No room for all new VMs that wait: hci-a (3 of 10 fit)
The manager's clock is off.

To see which: hcimig ctl machines --cause "connection-locked:vc-a" (or --group ready, --plan planned)
`},
		{`{"total":1,"groups":{"moving":1},"copying":1}`, "/api/summary /api/machines", `Machines: 1 (0 problem, 0 ready, 0 to-start, 1 moving, 0 done)
     1  copying now

MACHINE STATUS      GROUP  CLUSTER DESTINATION CAUSE
web01   copying 33% moving
`},
		{`{"total":0,"groups":{}}`, "/api/summary", "Machines: 0\n"},
		{`{"total":900,"problems":[` + strings.Repeat(`{"cause":"vm-late:hci","text":"The new VM is late","count":1,"sample":["a"]},`, 299) + `{}]}`, "/api/summary",
			"Machines: 900 (0 problem, 0 ready, 0 to-start, 0 moving, 0 done)\n\nWhat waits for you:\n" + strings.Repeat("     1  The new VM is late (a) [vm-late:hci]\n", 20) +
				"The other causes (280) are on the page Today.\n\nTo see which: hcimig ctl machines --cause \"vm-late:hci\" (or --group ready, --plan planned)\n"},
	} {
		var asked []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, r.URL.Path)
			io.WriteString(w, map[string]string{"/api/summary": c.summary, "/api/machines": row}[r.URL.Path])
		}))
		var b bytes.Buffer
		(&ctl{base: srv.URL, hc: srv.Client()}).status(&b)
		srv.Close()
		if got := strings.Join(asked, " "); got != c.asked {
			t.Errorf("asked %s, want %s", got, c.asked)
		}
		if got := lineEnds(b.String()); got != c.out {
			t.Errorf("printed\n%s\nwant\n%s", got, c.out)
		}
	}
}

// lineEnds: without the blanks that a table leaves at the end of a line.
func lineEnds(s string) string {
	l := strings.Split(s, "\n")
	for i := range l {
		l[i] = strings.TrimRight(l[i], " ")
	}
	return strings.Join(l, "\n")
}
