package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hcimig ctl address: the address is sent for the card that is meant, "source" keeps
// the source's, and without an address the present ones are shown and nothing is sent.
func TestCtlAddress(t *testing.T) {
	var sent []string
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		one := `{"card":1,"source":["192.0.2.10"],"network":"198.51.100.0/24","other_network":true}`
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/addresses"):
			var b map[string]interface{}
			json.NewDecoder(r.Body).Decode(&b)
			x, _ := json.Marshal(b)
			sent = append(sent, r.URL.Path+" "+string(x))
			w.Write([]byte(`{"id":"j1","addresses":[{"card":1,"source":["192.0.2.10"],"address":"198.51.100.20/24","chosen":true}]}`))
		case r.URL.Path == "/api/machines":
			asked = r.URL.RawQuery
			w.Write([]byte(`{"machines":[],"total":0,"all":0}`))
		case r.URL.Path == "/api/jobs/j1":
			w.Write([]byte(`{"id":"j1","name":"web01","state":"synced","addresses":[` + one + `]}`))
		case r.URL.Path == "/api/jobs/j2":
			w.Write([]byte(`{"id":"j2","name":"fw01","state":"synced","addresses":[` + one + `,{"card":2}]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctl := func(args ...string) {
		ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok, "--json"}, args...))
	}
	ctl("address", "j1")
	if len(sent) > 0 {
		t.Fatalf("a look sent %q", sent)
	}
	ctl("address", "j1", "198.51.100.20/24", "--gw", "198.51.100.1", "--dns", "198.51.100.53, 198.51.100.54")
	ctl("address", "j2", "--card", "2", "203.0.113.20/24")
	ctl("address", "j1", "source")
	want := []string{
		`/api/jobs/j1/addresses {"cards":[{"address":"198.51.100.20/24","card":1,"dns":["198.51.100.53","198.51.100.54"],"gateway":"198.51.100.1"}]}`,
		`/api/jobs/j2/addresses {"cards":[{"address":"203.0.113.20/24","card":2}]}`,
		`/api/jobs/j1/addresses {"cards":[{"address":"","card":1}]}`,
	}
	if fmt.Sprint(sent) != fmt.Sprint(want) {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(sent, "\n"), strings.Join(want, "\n"))
	}
	ctl("machines", "--other-network")
	if !strings.Contains(asked, "other_network=yes") {
		t.Errorf("machines --other-network asked %q", asked)
	}
}

// What ctl says of a machine's addresses, in its view and before a cutover: nothing for
// one that keeps them, one line for each card with something to know or to do.
func TestCtlAddressLines(t *testing.T) {
	job := func(cards ...map[string]interface{}) map[string]interface{} {
		l := []interface{}{}
		for _, c := range cards {
			l = append(l, c)
		}
		return map[string]interface{}{"id": "j1", "name": "web01", "state": "synced", "addresses": l}
	}
	l := func(s ...interface{}) []interface{} { return s }
	m := func(kv ...interface{}) map[string]interface{} {
		out := map[string]interface{}{"card": float64(1), "source": []interface{}{"192.0.2.10"}, "network": "198.51.100.0/24"}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	for _, c := range []struct {
		what  string
		j     map[string]interface{}
		facts string // "": nothing
		notes string
	}{
		{"as on the source", job(m()), "", ""},
		{"no addresses from an older manager", map[string]interface{}{"id": "j1", "name": "web01", "state": "synced"}, "", ""},
		{"another network", job(m("other_network", true)), "",
			"note: the new VM of web01 is on 198.51.100.0/24, another network than the source: 192.0.2.10 cannot work there. To give it another address: hcimig ctl address web01 ADDRESS/PREFIX. To keep the source's: hcimig ctl address web01 source"},
		{"the second card", job(m(), m("card", float64(2), "other_network", true)), "", "hcimig ctl address web01 --card 2 ADDRESS/PREFIX"},
		{"chosen", job(m("address", "198.51.100.20/24", "gateway", "198.51.100.1", "chosen", true)), "address on the new VM: 198.51.100.20/24 instead of 192.0.2.10, gateway 198.51.100.1", ""},
		{"another card has the default gateway", job(m("address", "198.51.100.20/24", "gateway", "198.51.100.1", "gateway_card", float64(2), "chosen", true)),
			"address on the new VM: 198.51.100.20/24 instead of 192.0.2.10, no default gateway: it stays at card 2, as on the source", ""},
		{"kept", job(m("chosen", true)), "", ""},
		{"one of its own chosen", job(m("address", "192.0.2.10/24", "chosen", true)), "address on the new VM: 192.0.2.10/24", ""},
		{"only the first makes room for it", job(m("source", l("192.0.2.10/24", "192.0.2.11/24"), "address", "192.0.2.20/24", "gone", l("192.0.2.10"))), "address on the new VM: 192.0.2.20/24 instead of 192.0.2.10",
			"note: the new VM of web01 does not get 192.0.2.10. Tell whoever uses it before the cutover"},
		{"SCP chooses", job(m("tenant", true, "gone", l("192.0.2.10"))), "address on the new VM: SCP chooses one in 198.51.100.0/24",
			"note: the new VM of web01 does not get 192.0.2.10. Tell whoever uses it before the cutover. To choose its address: hcimig ctl address web01 ADDRESS"},
		{"SCP chooses for one from DHCP", job(m("tenant", true, "dhcp", true, "gone", l("192.0.2.10"))), "address on the new VM: SCP chooses one in 198.51.100.0/24", ""},
		{"one of several stays", job(m("source", l("198.51.100.10/24", "198.51.100.11/24", "198.51.100.12/24"), "tenant", true, "keeps", "198.51.100.10", "gone", l("198.51.100.11", "198.51.100.12"))), "address on the new VM: 198.51.100.10",
			"does not get 198.51.100.11, 198.51.100.12. Tell whoever uses them before the cutover. To choose its address: hcimig ctl address web01 ADDRESS"},
		{"one that stays", job(m("source", l("198.51.100.10/24", "fe80::1/64"), "tenant", true, "keeps", "198.51.100.10")), "", ""},
		{"in use", job(m("address", "198.51.100.20/24", "chosen", true, "taken_by", "52:54:00:00:00:09")), "address on the new VM: 198.51.100.20/24 instead of 192.0.2.10",
			"note: 198.51.100.20 is in use: 52:54:00:00:00:09 answers there. Choose another address for web01, or take that machine off the network"},
		{"another network now", job(m("address", "203.0.113.20/24", "chosen", true, "outside", true)), "address on the new VM: 203.0.113.20/24 instead of 192.0.2.10",
			"note: the new VM of web01 is on 198.51.100.0/24 now, where 203.0.113.20 does not work. Move its network card to the right network at the cutover"},
		{"an older boot image", job(m("address", "198.51.100.20/24", "chosen", true, "older_image", true)), "address on the new VM: 198.51.100.20/24 instead of 192.0.2.10", "hcimig ctl reimage web01"},
		{"not set", job(m("address", "198.51.100.20/24", "chosen", true, "not_set", "its network file has a form hcimig does not know")), "address on the new VM: 198.51.100.20/24 instead of 192.0.2.10",
			"note: the new address 198.51.100.20 was not set on web01 (its network file has a form hcimig does not know). Set it on the new VM's console"},
	} {
		facts, notes := addressLines(c.j)
		if got := strings.Join(facts, "\n"); (got == "") != (c.facts == "") || got != c.facts {
			t.Errorf("%s: the facts are %q, want %q", c.what, got, c.facts)
		}
		if got := strings.Join(notes, "\n"); (got == "") != (c.notes == "") || !strings.Contains(got, c.notes) {
			t.Errorf("%s: the notes are %q, want %q", c.what, got, c.notes)
		}
	}
	// After the cutover only what did not work is still said.
	j := job(m("address", "198.51.100.20/24", "chosen", true, "older_image", true, "outside", true, "other_network", true))
	j["state"] = "done"
	if _, notes := addressLines(j); len(notes) > 0 {
		t.Errorf("a finished machine has notes: %q", notes)
	}
}
