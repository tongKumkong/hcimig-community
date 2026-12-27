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

// hcimig ctl destination: a look sends nothing; --set changes the settings it names and
// keeps every other one; without its network while copying a destination keeps no addresses
// for it either.
func TestCtlDestination(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var b map[string]interface{}
			json.NewDecoder(r.Body).Decode(&b)
			x, _ := json.Marshal(b)
			sent = append(sent, r.URL.Path+" "+string(x))
			w.Write([]byte(`{"ok":true,"checking":true}`))
			return
		}
		w.Write([]byte(`{"destinations":[{"name":"a","driver":"hci","params":{"connection":"h","network":"Edge/lan","cpu":"host"}},` +
			`{"name":"b","driver":"hci","params":{"network":"Edge/lan","copy_network":"Edge/copies","copy_range":"198.51.100.200-198.51.100.220/24","copy_gateway":"198.51.100.1"}}]}`))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctl := func(args ...string) {
		ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...))
	}
	ctl("destination")
	ctl("destination", "a")
	if len(sent) > 0 {
		t.Fatalf("a look sent %q", sent)
	}
	ctl("destination", "a", "--set", "copy_network=Edge/copies", "--set", "copy_range=198.51.100.200-220/24", "--set", "copy_gateway=198.51.100.1")
	ctl("destination", "b", "--set", "copy_network=")
	want := []string{
		`/api/destinations {"driver":"hci","name":"a","params":{"connection":"h","copy_gateway":"198.51.100.1","copy_network":"Edge/copies","copy_range":"198.51.100.200-220/24","cpu":"host","network":"Edge/lan"}}`,
		`/api/destinations {"driver":"hci","name":"b","params":{"network":"Edge/lan"}}`,
	}
	if fmt.Sprint(sent) != fmt.Sprint(want) {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(sent, "\n"), strings.Join(want, "\n"))
	}
	if got := destinationWords(map[string]string{"connection": "h", "network": "Edge/lan", "copy_network": "Edge/copies"}); got != "h, network Edge/lan, network while copying Edge/copies" {
		t.Errorf("in one line: %q", got)
	}
}
