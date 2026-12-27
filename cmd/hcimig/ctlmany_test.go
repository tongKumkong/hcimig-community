package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// ctl machines pages through /api/machines, finds jobs by name without
// /api/state, and its CSV goes back in through --from.
func TestCtlMachinesPagesAndCSV(t *testing.T) {
	const n = 2500
	stateCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/state":
			stateCalls++
			w.Write([]byte(`{}`))
		case r.URL.Path == "/api/machines":
			q := r.URL.Query()
			page, _ := strconv.Atoi(q.Get("page"))
			size, _ := strconv.Atoi(q.Get("page_size"))
			var rows []map[string]interface{}
			for i := (page - 1) * size; i < page*size && i < n; i++ {
				name := fmt.Sprintf("vm%04d", i)
				if q.Get("q") != "" && q.Get("q") != name {
					continue
				}
				row := map[string]interface{}{"id": fmt.Sprintf("id%04d", i), "kind": "job", "name": name, "ips": []string{"10.0.0.1"}, "status": "ready"}
				if q.Get("ref") == "1" {
					// The source platform's reference of the VM, sent when asked.
					row["source_ref"] = fmt.Sprintf("=vm-%d", i)
				}
				rows = append(rows, row)
			}
			total := n
			if q.Get("q") != "" {
				total = 1
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"total": total, "machines": rows})
		case strings.HasPrefix(r.URL.Path, "/api/jobs/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/jobs/")
			if !strings.HasPrefix(id, "id") {
				w.WriteHeader(404)
				w.Write([]byte(`{"error":"no such job"}`))
				return
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"id": id, "state": "synced"})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := &ctl{base: srv.URL, hc: srv.Client()}
	rows, total := c.machines(machineFilter{})
	if total != n || len(rows) != n {
		t.Fatalf("%d of %d", len(rows), total)
	}
	if j := c.jobByRef("vm0042"); str(j, "id") != "id0042" || str(j, "state") != "synced" {
		t.Fatalf("%v", j)
	}
	if stateCalls != 0 {
		t.Fatalf("/api/state fetched %d times", stateCalls)
	}
	var b bytes.Buffer
	printMachines(rows[:3], c.causes, true, &b)
	f := filepath.Join(t.TempDir(), "m.csv")
	os.WriteFile(f, b.Bytes(), 0o600)
	if ids := readCSVColumn(f, "id"); len(ids) != 3 || ids[2] != "id0002" {
		t.Fatalf("%v\n%s", ids, b.String())
	}
	if refs := readCSVColumnOpt(f, "ref"); refs != nil {
		t.Fatalf("ref column found: %v", refs)
	}
	// The columns of before stay where they were, new ones come after them, and a
	// value a spreadsheet would run as a formula is made text.
	head := strings.Split(strings.TrimSpace(strings.SplitN(b.String(), "\n", 2)[0]), ",")
	before := "id,kind,name,source,status,group,cause,site,platform,connection,datacenter,cluster,host,folder,destination,wave,os,ips,percent,created"
	if strings.Join(head, ",") != before+",source_ref,old" {
		t.Fatalf("columns: %v", head)
	}
	if refs := readCSVColumn(f, "source_ref"); len(refs) != 3 || refs[2] != "'=vm-2" {
		t.Fatalf("source_ref: %v", refs)
	}
}

// The list says how far a running copy is and how long it still takes, as the
// manager reckons it, and nothing for a manager that does not.
func TestMachinesSayTheTimeLeft(t *testing.T) {
	row := func(pct, left float64) map[string]interface{} {
		r := map[string]interface{}{"name": "web01", "status": "copying", "group": "moving", "percent": pct}
		if left > 0 {
			r["left_s"] = left
		}
		return r
	}
	for _, c := range []struct {
		pct, left float64
		want      string
	}{{43, 1500, "copying 43%, about 25 min left"}, {5, 7200, "copying 5%, about 2 h left"}, {5, 8100, "copying 5%, about 2 h 15 min left"}, {43, 0, "copying 43% "}, {0, 0, "copying "}} {
		var b bytes.Buffer
		printMachines([]map[string]interface{}{row(c.pct, c.left)}, nil, false, &b)
		if !strings.Contains(b.String(), c.want) {
			t.Errorf("%+v: %q is not in\n%s", c, c.want, b.String())
		}
	}
}

// The table says what stopped a machine in words; CSV and JSON keep the key,
// which scripts filter by.
func TestMachinesSayWhyInWords(t *testing.T) {
	rows := []map[string]interface{}{
		{"name": "web01", "status": "failed", "cause": "failed:pass.done", "why": "read sda at 4096: input/output error"},
		{"name": "web02", "status": "src-offline", "cause": "source-offline:local"},
		{"name": "web03", "status": "failed", "cause": "failed:other"},
	}
	causes := map[string]string{"failed:pass.done": "The copy stopped", "source-offline:local": "The source is not reporting in"}
	var b bytes.Buffer
	printMachines(rows, causes, false, &b)
	for _, want := range []string{"read sda at 4096: input/output error", "The source is not reporting in", "failed:other"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("%q is not in\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "pass.done") {
		t.Errorf("a key in the table:\n%s", b.String())
	}
	b.Reset()
	printMachines(rows, causes, true, &b)
	if !strings.Contains(b.String(), "failed:pass.done") {
		t.Errorf("the CSV lost the key:\n%s", b.String())
	}
}

// A command about one machine or one connection does not ask for the whole state: at 20,000
// machines that is 138 MB, and the manager does nothing else for the time that it takes.
func TestCtlAsksForWhatItNeeds(t *testing.T) {
	var asked []string
	removed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.RequestURI())
		var v interface{} = map[string]interface{}{}
		switch r.URL.Path {
		case "/api/state":
			v = map[string]interface{}{"options": map[string]interface{}{"version": "2026.12.27.0000"},
				"connections": []map[string]interface{}{{"name": "vc", "kind": "vsphere", "collector": map[string]interface{}{"name": "reader-vc", "state": "ready", "online": true}}}}
		case "/api/nodes":
			if r.URL.Query().Get("kind") == "agent" {
				v = map[string]interface{}{"nodes": []map[string]interface{}{{"id": "n1", "name": "web01", "kind": "agent"}}}
			}
		case "/api/nodes/n1":
			if removed {
				w.WriteHeader(404)
				v = map[string]string{"error": "no such node"}
				break
			}
			v = map[string]interface{}{"id": "n1", "machine": map[string]interface{}{"boot_image": true}}
		case "/api/nodes/n1/uninstall":
			removed = true
		case "/api/jobs/j1":
			v = map[string]interface{}{"id": "j1", "name": "web01", "source_node": "n1", "state": "synced"}
		case "/api/connections/vc/check":
			v = map[string]interface{}{"report": map[string]interface{}{"verdict": "ready"}}
		}
		json.NewEncoder(w).Encode(v)
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &ctl{base: srv.URL, hc: srv.Client(), token: "t"}
	if k := c.sourceKind("n1"); k != "image" {
		t.Errorf("the source started from the boot image is %q", k)
	}
	if v := c.managerVersion(); v != "2026.12.27.0000" {
		t.Errorf("the manager's release: %q", v)
	}
	for _, x := range []struct {
		args []string
		want string
	}{
		{[]string{"cutover", "j1", "--yes"}, `"ok"`},
		{[]string{"collector", "status", "vc"}, "reader-vc"},
		{[]string{"check", "vc"}, "ready"},
		{[]string{"node", "uninstall", "web01", "--yes"}, "removed"},
	} {
		if out := stdoutOf(t, func() { ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok, "--json"}, x.args...)) }); !strings.Contains(out, x.want) {
			t.Errorf("%v: %s", x.args, out)
		}
	}
	for _, a := range asked {
		if strings.HasPrefix(a, "GET /api/state") && a != "GET /api/state?jobs=0" {
			t.Errorf("asked for every machine: %v", asked)
			break
		}
	}
}

// "ctl job db1" says the job's status and cause also where the names of more than a page of
// machines have "db1" in them: without a word it left out both.
func TestCtlJobAmongManyOfItsName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query().Get("q"); q == "job-of-db1" {
			w.Write([]byte(`{"machines":[{"id":"job-of-db1","name":"db1","status":"failed","cause":"space"}],"cause_text":{"space":"the datastore is full"}}`))
			return
		}
		w.Write([]byte(`{"machines":[` + strings.Repeat(`{"id":"other","name":"a-db1","status":"done"},`, 49) + `{"id":"other","name":"a-db1","status":"done"}]}`))
	}))
	defer srv.Close()
	c := &ctl{base: srv.URL, hc: srv.Client()}
	row, cause := c.jobRow(map[string]interface{}{"id": "job-of-db1", "name": "db1"})
	if str(row, "status") != "failed" || cause != "the datastore is full (space)" {
		t.Errorf("%v, %q", row, cause)
	}
}
