package manager

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// The agent that came over with the disks is not the source, whatever its inventory shows
// (the lab, 2026-12-25: it had read its machine before the card had its driver, was taken for the
// source and took the source's new secret). It guesses nothing: its address is not locked out.
func TestTheCopiedAgentIsNotTheSource(t *testing.T) {
	const srcMAC, newMAC = "00:50:56:00:00:41", "fe:fc:fe:00:00:51"
	for _, c := range []struct {
		what  string
		macs  []string // of the new VM
		cards []string // what the agent says of itself now
		id    string   // its machine's identity
	}{
		{"its card came after its inventory", []string{newMAC}, []string{newMAC}, ""},
		{"it was given the source's address", []string{srcMAC}, []string{srcMAC}, "dmi=2222;mid=1"},
	} {
		m, src, j := copiedWorld(t)
		m.mu.Lock()
		src.Machine.MachineID = "dmi=1111;mid=1"
		id, old := src.ID, src.Secret
		j.State, j.VM = "cutover", &dest.VM{ID: "vm-new", MACs: c.macs}
		m.rekeySource(src)
		fresh := src.NextSecret
		m.mu.Unlock()
		ask := func(secret string) error {
			_, err := m.registerWith(&RegisterReq{ID: id, Secret: secret, Kind: "agent", Name: "app01", Cards: c.cards,
				Machine: &inventory.Machine{Hostname: "app01", MachineID: c.id, NICs: []inventory.NIC{{Name: "Loopback", MAC: "02:00:4c:4f:4f:50"}}}}, "198.51.100.9", "", false)
			return err
		}
		for _, secret := range []string{old, fresh} {
			err := ask(secret)
			if e, ok := err.(errEnrol); !ok || e.reason != "copied-agent" || !strings.Contains(e.msg, "this is the migrated copy of") {
				t.Fatalf("%s: %v", c.what, err)
			}
			if src.Secret != old || src.NextSecret != fresh {
				t.Fatalf("%s: the refused one ended the source's secret", c.what)
			}
		}
		// The source itself is let in, with its own cards and identity.
		if _, err := m.registerWith(&RegisterReq{ID: id, Secret: fresh, Kind: "agent", Name: "app01", Cards: []string{srcMAC}, Knows: []string{KnowsRekey},
			Machine: &inventory.Machine{Hostname: "app01", MachineID: "dmi=1111;mid=1", NICs: []inventory.NIC{{Name: "eth0", MAC: srcMAC}}}}, "192.0.2.41", "", false); err != nil {
			t.Fatalf("%s: the source: %v", c.what, err)
		}
		// From then on what is on the copied disks proves nothing. Through the
		// public door that is seen before a word is read, and never counted.
		m.mu.Lock()
		j.State = "done"
		m.mu.Unlock()
		for i := 0; i < 20; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/node/register", strings.NewReader("{}"))
			req.Header.Set("X-Hcimig-Node", id+":"+old)
			w := httptest.NewRecorder()
			m.hRegisterOn(true)(w, req)
			if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "If it is the new VM, remove the agent there") || src.SetBack != nil {
				t.Fatalf("%s: try %d through the public door: %d %s, %+v", c.what, i+1, w.Code, w.Body.String(), src.SetBack)
			}
		}
	}
}

// A final copy: the source has its new secret before the order to go off. One that is
// off takes none, and what is on the new VM's disks went on counting.
func TestTheNewSecretComesBeforeTheOrderToGoOff(t *testing.T) {
	m, src, j := copiedWorld(t)
	m.mu.Lock()
	j.Destination = "manual" // a person starts the new VM: hcimig need not be able to
	j.State, j.SourceAfter, j.Passes = "cutover", "disconnect", []Pass{{Final: true, Start: time.Now().Add(-time.Minute)}}
	j.VM = &dest.VM{ID: "vm-new", MACs: []string{"fe:fc:fe:00:00:51"}}
	id, secret, from := src.ID, src.Secret, len(src.queue)
	m.mu.Unlock()
	if err := m.report(id, secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Result: &transfer.SendResult{FinalizeOK: true}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var got []string
	for _, c := range src.queue[from:] {
		got = append(got, c.Cmd)
	}
	rekey, off := -1, -1
	for i, c := range got {
		switch c {
		case CmdRekey:
			if rekey >= 0 {
				t.Fatalf("two new secrets: %v", got)
			}
			rekey = i
		case "disconnect-source", "uninstall":
			off = i
		}
	}
	if rekey < 0 || off < rekey {
		t.Fatalf("the source was sent %v", got)
	}
	// The report of the final copy said a second time, while the agent is being removed.
	src.Removal, j.State = &Removal{State: "removing"}, "cutover"
	fresh, n := src.NextSecret, len(src.queue)
	m.mu.Unlock()
	err := m.report(id, secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Result: &transfer.SendResult{FinalizeOK: true}})
	m.mu.Lock()
	if err != nil || src.NextSecret != fresh {
		t.Fatalf("said again: %v; another secret %v", err, src.NextSecret != fresh)
	}
	for _, c := range src.queue[n:] {
		if c.Cmd == CmdRekey {
			t.Fatal("said again: the source is given another secret")
		}
	}
}

// A source that has a new VM already and is set back to a snapshot is told that, and not to
// remove its agent (the lab, 2026-12-25: during its second migration). At the public door,
// where nothing is read of a machine that is refused, both are named.
func TestASourceSetBackAfterACutoverIsNotItsNewVM(t *testing.T) {
	const srcMAC, newMAC = "00:50:56:00:00:41", "fe:fc:fe:00:00:51"
	machine := func(id, mac string) *inventory.Machine {
		return &inventory.Machine{Hostname: "app01", MachineID: id, NICs: []inventory.NIC{{Name: "eth0", MAC: mac}}}
	}
	for _, c := range []struct {
		what        string
		srcID       string
		vm          []string // the cards the manager knows of the new VM
		second      bool     // the source has another migration under way
		asks        *inventory.Machine
		wants       string
		reason      string
		inTheRecord bool
	}{
		{"the source, by its hardware", "dmi=1111;mid=1", []string{newMAC}, true, machine("dmi=1111;mid=1", srcMAC), "this machine is the source app01 as it was", "set-back", true},
		{"the source, by its card", "", []string{newMAC}, true, machine("", srcMAC), "this machine is the source app01 as it was", "set-back", true},
		{"a source that was kept, with nothing under way", "dmi=1111;mid=1", []string{newMAC}, false, machine("dmi=1111;mid=1", srcMAC), "this machine is the source app01 as it was", "set-back", true},
		{"the new VM, by its card", "dmi=1111;mid=1", []string{newMAC}, true, machine("dmi=2222;mid=1", newMAC), "this is the migrated copy of", "copied-agent", false},
		{"the new VM, whose cards are not known", "dmi=1111;mid=1", nil, true, machine("dmi=2222;mid=1", newMAC), "or a clone of the old machine", "copied-agent", false},
		{"a clone of the source", "dmi=1111;mid=1", []string{newMAC}, true, machine("dmi=3333;mid=1", "fe:fc:fe:00:00:99"), "or a clone of the old machine", "copied-agent", false},
		{"one that has the address of both", "", []string{srcMAC}, true, machine("", srcMAC), "this machine is either the source app01 as it was", "set-back", true},
		{"one that has the address of both, with nothing under way", "", []string{srcMAC}, false, machine("", srcMAC), "this machine is either the source app01 as it was", "copied-agent", false},
	} {
		m, src, j := copiedWorld(t)
		m.mu.Lock()
		src.Machine.MachineID = c.srcID
		src.Secret = m.newSecret(src.ID, time.Now().Add(-time.Hour))
		id, old := src.ID, src.Secret
		j.State, j.VM = "done", &dest.VM{ID: "vm-new", MACs: c.vm}
		src.Secret = m.newSecret(src.ID, time.Now())
		j2 := &Job{ID: "j2", Name: "app01-2", SourceNode: id, State: "synced", Created: time.Now()}
		if c.second {
			m.Jobs[j2.ID] = j2
		}
		m.mu.Unlock()
		_, err := m.registerWith(&RegisterReq{ID: id, Secret: old, Kind: "agent", Name: "app01", Machine: c.asks}, "198.51.100.7", "", false)
		e, ok := err.(errEnrol)
		if !ok || e.reason != c.reason || !strings.Contains(e.msg, c.wants) {
			t.Errorf("%s: %v (%s)", c.what, err, e.reason)
		}
		if (src.SetBack != nil) != c.inTheRecord {
			t.Errorf("%s: on the console: %+v", c.what, src.SetBack)
		}
		if said := strings.Contains(strings.Join(j2.Log, "\n"), "a machine that is this source as it was"); said != (c.inTheRecord && c.second) {
			t.Errorf("%s: in the record of its migration: %v", c.what, j2.Log)
		}

		// At the public door.
		m.locked(func() { src.SetBack = nil })
		req := httptest.NewRequest(http.MethodPost, "/api/node/register", strings.NewReader("{}"))
		req.Header.Set("X-Hcimig-Node", id+":"+old)
		w := httptest.NewRecorder()
		m.hRegisterOn(true)(w, req)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "this machine is either the source app01") || (src.SetBack != nil) != c.second {
			t.Errorf("%s: at the public door %d %s, %+v", c.what, w.Code, w.Body.String(), src.SetBack)
		}
	}
}
