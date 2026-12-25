package manager

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The console's list asks for slim rows: nothing said twice, and of the
// short cutover only what a row shows. Every other caller gets whole rows.
func TestSlimRowsSayNothingTwice(t *testing.T) {
	m, srv := testManager(t)
	lines := map[string]string{
		"shop-one":   "the new VM went silent.",                             // its reason is the whole line
		"shop-two":   "read sda at 4096: input/output error. Tried 3 times", // and here a part of it
		"shop-three": "",
	}
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	for k := range lines {
		mapNode(m, k, k, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	for k, line := range lines {
		j, err := m.CreateJob(&Job{SourceNode: k, Name: k, Destination: "d"})
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if line != "" {
			j.State, j.FailedStep, j.Detail = "failed", "pass.done", line
		}
		switch k {
		case "shop-two":
			j.Params = map[string]string{"change_record": RecordOff}
		case "shop-three":
			j.RecordWrong = &RecordMiss{Missed: 12}
		}
		m.mu.Unlock()
	}
	m.mc.mu.Lock()
	m.mc.set = nil // the rows are kept for a moment
	m.mc.mu.Unlock()

	type row = map[string]interface{}
	rows := func(q string) map[string]row {
		t.Helper()
		var l struct{ Machines []row }
		_, b := apiDo(t, m, "GET", srv.URL+"/api/machines?facets=0"+q, "")
		if err := json.Unmarshal(b, &l); err != nil || len(l.Machines) != len(lines) {
			t.Fatalf("%v %s", err, b)
		}
		out := map[string]row{}
		for _, r := range l.Machines {
			out[r["name"].(string)] = r
		}
		return out
	}
	whole, slim, ref := rows(""), rows("&slim=1"), rows("&slim=1&ref=1")
	for k, line := range lines {
		w, s := whole[k], slim[k]
		short, _ := w["short_cutover"].(row)
		if d, _ := w["detail"].(string); d != line && line != "" || short["how"] == nil || short["record"] == nil {
			t.Errorf("%s: the row is not whole: %v", k, w)
		}
		for f := range w {
			if f != "detail" && f != "short_cutover" && !reflect.DeepEqual(w[f], s[f]) {
				t.Errorf("%s: %s is %v, and slim %v", k, f, w[f], s[f])
			}
		}
		if _, there := s["source_ref"]; there || ref[k]["source_ref"] != "ref-"+k || !reflect.DeepEqual(ref[k]["short_cutover"], s["short_cutover"]) {
			t.Errorf("%s: slim %v, with the reference %v", k, s, ref[k])
		}
	}
	if s := slim["shop-one"]; s["why"] != "the new VM went silent" || s["detail"] != nil || s["short_cutover"] != nil {
		t.Errorf("one sentence, a short cutover: %v", s)
	}
	why := whole["shop-two"]["short_cutover"].(row)["why"]
	if s := slim["shop-two"]; s["why"] != "read sda at 4096: input/output error" || s["detail"] != lines["shop-two"] ||
		why == "" || !reflect.DeepEqual(s["short_cutover"], row{"short": false, "why": why}) {
		t.Errorf("two sentences, a cutover that copies the whole disk: %v", s)
	}
	if c, _ := slim["shop-three"]["short_cutover"].(row); c["short"] != false || c["missed"] != 12.0 || c["how"] != nil {
		t.Errorf("a record that missed blocks: %v", slim["shop-three"])
	}
}
