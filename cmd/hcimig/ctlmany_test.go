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
	printMachines(rows[:3], true, &b)
	f := filepath.Join(t.TempDir(), "m.csv")
	os.WriteFile(f, b.Bytes(), 0o600)
	if ids := readCSVColumn(f, "id"); len(ids) != 3 || ids[2] != "id0002" {
		t.Fatalf("%v\n%s", ids, b.String())
	}
	if refs := readCSVColumnOpt(f, "ref"); refs != nil {
		t.Fatalf("ref column found: %v", refs)
	}
	// The columns of before stay where they were; source_ref is the last
	// one, and a value a spreadsheet would run as a formula is made text.
	head := strings.Split(strings.TrimSpace(strings.SplitN(b.String(), "\n", 2)[0]), ",")
	before := "id,kind,name,source,status,group,cause,site,platform,connection,datacenter,cluster,host,folder,destination,wave,os,ips,percent,created"
	if strings.Join(head[:len(head)-1], ",") != before || head[len(head)-1] != "source_ref" {
		t.Fatalf("columns: %v", head)
	}
	if refs := readCSVColumn(f, "source_ref"); len(refs) != 3 || refs[2] != "'=vm-2" {
		t.Fatalf("source_ref: %v", refs)
	}
}
