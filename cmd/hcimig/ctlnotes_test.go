package main

import (
	"strings"
	"testing"
	"time"
)

// "ctl cutover" says before the cutover what happens to the source, for
// every kind of source; for a machine started from the hcimig image it said
// nothing (the lab, 2026-12-05).
func TestCutoverNotes(t *testing.T) {
	for _, c := range []struct {
		after          string
		start, keepMAC bool
		kind           string
		want           []string // a part of each note, in order
	}{
		{"", true, false, "runs", []string{"a source that runs keeps running"}},
		{"keep", true, false, "runs", []string{"a source that runs keeps running"}},
		{"keep", true, false, "image", []string{"started from the boot image, its own system off"}},
		// The new VM may have been given another address: what is said of the two holds then too.
		{"keep", true, false, "runs", []string{"two machines then have one name and, where the new VM keeps it, one address"}},
		{"keep", true, false, "image", []string{"while the new VM is in use: the two are the same machine"}},
		{"", true, true, "image", []string{"started from the boot image", "gets the source's MAC addresses"}},
		{"disconnect", true, true, "image", []string{"gets the source's MAC addresses"}},
		{"disconnect", true, true, "runs", nil},
		{"shutdown", true, true, "runs", nil},
		{"shutdown", true, false, "image", nil},
		{"keep", true, true, "file", nil},
		{"keep", false, true, "runs", nil}, // the new VM is not started
	} {
		got := cutoverNotes("web01", c.after, c.start, c.keepMAC, c.kind, "")
		if len(got) != len(c.want) {
			t.Errorf("%+v: %d note(s), want %d: %q", c, len(got), len(c.want), got)
			continue
		}
		for i, w := range c.want {
			if !strings.HasPrefix(got[i], "note: ") || !strings.Contains(got[i], "web01") || !strings.Contains(got[i], w) {
				t.Errorf("%+v: note %d is %q, want it to say %q", c, i, got[i], w)
			}
		}
	}
}

// A cutover that is ordered on the source itself ends the connection of who ordered it.
func TestTheCommandRunsOnTheMachineToBeMoved(t *testing.T) {
	j := map[string]interface{}{"id": "j7", "name": "pos01"}
	me := func(job, after string) map[string]interface{} {
		return map[string]interface{}{"actor": "admin", "works_on": map[string]interface{}{"job": job, "name": "pos01", "after": after}}
	}
	if got := worksOnNote(me("j7", "shutdown"), j); len(got) != 1 || !strings.Contains(got[0], "you work on pos01, the machine that is about to be moved") {
		t.Errorf("%q", got)
	}
	for _, m := range []map[string]interface{}{me("j8", "shutdown"), me("j7", "keep"), {"actor": "admin"}, nil} {
		if got := worksOnNote(m, j); got != nil {
			t.Errorf("%v: %q", m, got)
		}
	}
}

// What a person can still put right on the source is said before its cutover, and
// only then; a source that shuts down says for how long, and whether it works.
func TestWhatCanBePutRightBeforeTheCutover(t *testing.T) {
	job := func(state, after string, machine map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"name": "fs01", "state": state, "source_after": after, "source_node": "s", "nodes": []interface{}{
			map[string]interface{}{"id": "r", "machine": map[string]interface{}{"restart_wait_since": "2026-12-01T00:00:00Z"}}, map[string]interface{}{"id": "s", "machine": machine}}}
	}
	waits := map[string]interface{}{"platform": "vmware", "restart_wait_since": "2026-12-22T07:05:10Z", "shutdown_needs": "VMware Tools"}
	hyperv := map[string]interface{}{"platform": "hyperv", "shutdown_needs": `integration service "Operating system shutdown"`}
	ends := func(after string, days int) map[string]interface{} {
		j := job("synced", after, nil)
		j["licence_ends"] = map[string]interface{}{"name": "vSphere 8", "at": time.Now().AddDate(0, 0, days).UTC().Format(time.RFC3339)}
		return j
	}
	for _, c := range []struct {
		j    map[string]interface{}
		want []string
	}{
		{job("synced", "shutdown", waits), []string{"Windows on fs01 has been waiting for a restart since 2026-12-22", "cannot be asked to shut down, because VMware Tools does not run in it. Its power is cut at the cutover instead. Start VMware Tools"}},
		{job("synced", "disconnect", waits), []string{"waiting for a restart"}},
		{job("synced", "shutdown", hyperv), []string{`because its integration service "Operating system shutdown" does not answer. Switch that on, or shut the VM down from inside`}},
		{job("synced", "shutdown", nil), nil},
		{map[string]interface{}{"name": "fs01", "state": "synced", "versions": map[string]interface{}{"states": 41.0, "since": "2026-10-03T07:00:00Z"}},
			[]string{`earlier versions of files on fs01 ("Previous Versions": 41, back to 2026-10-03`}},
		{ends("shutdown", 20), []string{"the VMware licence of the host of fs01 ends on "}},
		{ends("shutdown", -3), []string{"the VMware licence of the host of fs01 ended on "}},
		{ends("keep", 20), nil}, // the source runs on
		{job("cutover", "shutdown", waits), nil},
		{job("done", "shutdown", waits), nil},
	} {
		got := aheadNotes(c.j)
		if len(got) != len(c.want) {
			t.Errorf("%v: %q, want %q", c.j["state"], got, c.want)
			continue
		}
		for i, w := range c.want {
			if !strings.HasPrefix(got[i], "note: ") || !strings.Contains(got[i], w) {
				t.Errorf("note %d is %q, want it to say %q", i, got[i], w)
			}
		}
	}
	// What does not come along, and the MAC addresses that the new VM needs.
	with := func(state string, more map[string]interface{}) map[string]interface{} {
		j := job(state, "shutdown", nil)
		j["id"] = "j7"
		for k, v := range more {
			j[k] = v
		}
		return j
	}
	bound := func(why, what, by string, on bool) map[string]interface{} {
		return map[string]interface{}{"keep_mac_for": map[string]interface{}{"why": why, "what": what, "card": "eth1", "mac": "00:50:56:00:00:02", "on": on, "by": by}}
	}
	const how = `hcimig ctl act settings --ids j7 --arg '{"keep_mac":true}' --yes`
	idFor := func(by string, on bool) map[string]interface{} {
		return map[string]interface{}{"keep_uuid_for": map[string]interface{}{"what": "FlexNet", "on": on, "by": by}}
	}
	gets := func(off bool) map[string]interface{} {
		return map[string]interface{}{"gets_uuid": map[string]interface{}{"shown": "42302f7d-0b13-49a5-b3c1-aa5e1f3b0a77", "has": false, "needs_off": off}}
	}
	for _, c := range []struct {
		j    map[string]interface{}
		want string // "": no note
	}{
		{with("synced", map[string]interface{}{"see_to": "USB licence key Sentinel HL; port COM3 (labif.exe); licence (FlexNet)"}), "note: programs and data come along to the new VM of fs01, these do not: USB licence key Sentinel HL; port COM3 (labif.exe); licence (FlexNet). What to do about each is in its log"},
		{with("synced", map[string]interface{}{"attached": []interface{}{map[string]interface{}{"kind": "ups", "name": "Smart-UPS"}}}), ""}, // nothing to do for it
		{with("synced", bound("licence", "FlexNet", "settings", false)), "note: the licence of the FlexNet server on fs01 is bound to the MAC address of its network card eth1 (00:50:56:00:00:02), and the new VM gets an address of its own. To give it this one: " + how},
		{with("synced", bound("licence", "FlexNet", "settings", true)), ""},
		{with("synced", map[string]interface{}{"other_start": map[string]interface{}{"vm": "uefi", "needs": "bios"}}), "note: fs01: the new VM starts with UEFI, this machine with BIOS: a system that is set up for one of them does not start with the other. Before the cutover, power the new VM off, set it to BIOS"},
		{with("synced", map[string]interface{}{"other_start": map[string]interface{}{"vm": "bios", "needs": "uefi", "physical": true}}), "note: fs01: the destination computer was started from the boot image with BIOS, this machine starts with UEFI"},
		{with("synced", bound("licence", "FlexNet", "platform", false)), "To give it this one: set it on the platform, with the new VM switched off"},
		{with("synced", bound("system", "config.boot", "settings", false)), "note: the settings of the system of fs01 (config.boot) name the MAC address of its network card eth1 (00:50:56:00:00:02), and the new VM"},
		{with("synced", bound("system", "", "settings", false)), "note: hcimig does not adapt the system of fs01. A router or a firewall often knows its ports by the MAC address, and the new VM gets an address of its own. To give it the same ones: " + how},
		{with("synced", bound("dhcp", "192.0.2.10", "settings", false)), "note: fs01 has its address 192.0.2.10 from DHCP. With another MAC address the new VM may get another one, and what reaches fs01 by 192.0.2.10 then does not find it. To give it the same MAC addresses: " + how},
		{with("synced", map[string]interface{}{"same_name": map[string]interface{}{"name": "SERVER", "with": []interface{}{"estate-3"}, "network": "Head office"}}),
			"note: fs01: estate-3 has the same computer name (SERVER) and the same network for its new VM (Head office). Only one machine there can use the name. Rename one of the two on its new VM"},
		{with("synced", idFor("settings", false)), `note: the licence of the FlexNet server on fs01 is bound to its hardware id (BIOS UUID), and the new VM gets one of its own. To give it this one: hcimig ctl act settings --ids j7 --arg '{"keep_uuid":true}' --yes`},
		{with("synced", idFor("settings", true)), ""},
		{with("synced", idFor("late", false)), "remove the migration together with its new VM and set it up again with --keep-uuid"},
		{with("synced", idFor("platform", false)), "one of its own. Ask the maker for a licence file for the new VM before the cutover"},
		{with("synced", gets(false)), "note: the new VM of fs01 gets the hardware id of its source (42302f7d-0b13-49a5-b3c1-aa5e1f3b0a77). Leave the source off afterwards"},
		{with("synced", gets(true)), "Have fs01 shut down at the cutover: hcimig ctl act source-after --ids j7 --arg shutdown --yes"},
	} {
		got := strings.Join(aheadNotes(c.j), "\n")
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) || strings.Contains(got, "\n") {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
	now := time.Date(2026, 12, 26, 14, 34, 0, 0, time.UTC)
	for _, c := range []struct {
		w    map[string]interface{}
		want string
	}{
		{map[string]interface{}{"since": "2026-12-26T14:00:00Z", "works": true}, "told to shut down 34 min ago and still on; its system still works"},
		{map[string]interface{}{"since": "2026-12-26T14:31:00.5Z"}, "told to shut down 2 min ago and still on"},
		{map[string]interface{}{"since": "2026-12-26T14:00:00Z", "cut_failed": "permission denied"}, "told to shut down 34 min ago and still on; its power could not be cut: permission denied"},
	} {
		if got := shuttingWords(c.w, now); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
	if got := shuttingWords(map[string]interface{}{"since": "2026-12-26T14:00:00Z", "cut_ordered": "2026-12-26T14:30:00Z", "works": true}, now); !strings.Contains(got, "; its power is being cut, as ordered at 2026-12-26 ") {
		t.Errorf("%q", got)
	}
}

// "ctl sources": of several entries of one name the one that reports comes
// first, the earlier ones are marked and say when they were last seen.
func TestNodeTable(t *testing.T) {
	now := time.Date(2026, 12, 6, 5, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339Nano) }
	ns := []map[string]interface{}{
		{"kind": "agent", "name": "web01", "online": false, "remote": "192.0.2.7", "id": "aaa", "last_seen": at(19 * time.Hour)},
		{"kind": "agent", "name": "db02", "online": false, "remote": "192.0.2.9", "id": "ddd", "last_seen": at(3 * time.Minute)},
		{"kind": "receiver", "name": "mig_web01", "online": true, "remote": "192.0.2.50", "id": "rrr"},
		{"kind": "agent", "name": "web01", "online": true, "remote": "192.0.2.7", "id": "ccc", "last_seen": at(2 * time.Second)},
		{"kind": "agent", "name": "Web01", "online": false, "remote": "192.0.2.7", "id": "bbb", "last_seen": at(72 * time.Hour)},
	}
	got := nodeTable(ns, "agent", now)
	want := []string{"AGENT", "db02 false 192.0.2.9 ddd 3 min ago", "web01 true 192.0.2.7 ccc now", "web01 false 192.0.2.7 aaa 19 h ago earlier entry of this name",
		"Web01 false 192.0.2.7 bbb 3 d ago earlier entry of this name"}
	if len(got) != len(want) {
		t.Fatalf("%d lines: %q", len(got), got)
	}
	for i, w := range want {
		if g := strings.Join(strings.Fields(got[i]), " "); (i == 0 && !strings.HasPrefix(g, w)) || (i > 0 && g != w) {
			t.Errorf("line %d: %q, want %q", i, g, w)
		}
	}
}

// The note follows the machine's address check: with "warn" the new VM is
// started although the address answers (lab r139, ops 9: the note said it
// would not be).
func TestCutoverNoteFollowsTheAddressCheck(t *testing.T) {
	for mode, want := range map[string]string{"": "the new VM is not started", "hold": "the new VM is not started",
		"warn": "the new VM is started all the same", "off": "does not look for the source's address"} {
		got := cutoverNotes("web01", "keep", true, false, "runs", mode)
		if len(got) != 1 || !strings.Contains(got[0], want) || mode == "warn" && strings.Contains(got[0], "is not started") {
			t.Errorf("%q: %q", mode, got)
		}
	}
}
