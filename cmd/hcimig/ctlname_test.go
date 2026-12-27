package main

import (
	"strings"
	"testing"
)

// The servers of two sites are called SERVER, and the line of one site is down: its server
// is no old entry of the other one, and "hcimig ctl create --source SERVER" took the other.
func TestTheNameOfTwoMachinesIsNotGuessed(t *testing.T) {
	entry := func(id string, on bool, more ...interface{}) map[string]interface{} {
		n := map[string]interface{}{"id": id, "name": "SERVER", "online": on, "remote": "192.0.2.10"}
		for i := 0; i+1 < len(more); i += 2 {
			n[more[i].(string)] = more[i+1]
		}
		return n
	}
	cards := func(macs ...interface{}) []interface{} { return macs }
	for name, c := range map[string]struct {
		hit  []map[string]interface{}
		want string // the id that is meant, or what is said
	}{
		"two machines, one silent":  {[]map[string]interface{}{entry("a", true, "macs", cards("00:50:56:00:00:01")), entry("b", false, "macs", cards("00:50:56:00:00:02"))}, "there are 2 of this name: give the id of the one you mean (a reports from 192.0.2.10, b)"},
		"installed again":           {[]map[string]interface{}{entry("a", false, "macs", cards("00:50:56:00:00:01")), entry("b", true, "macs", cards("00:50:56:00:00:09", "00:50:56:00:00:01"))}, "b"},
		"migrated":                  {[]map[string]interface{}{entry("a", false, "macs", cards("00:50:56:00:00:01"), "migrated", true), entry("b", true, "macs", cards("00:50:56:00:00:02"))}, "b"},
		"a manager that says less":  {[]map[string]interface{}{entry("a", false), entry("b", true)}, "b"},
		"both report":               {[]map[string]interface{}{entry("a", true), entry("b", true)}, "give the id of the one you mean"},
		"none reports":              {[]map[string]interface{}{entry("a", false), entry("b", false)}, "2 entries of this name and none of them is reporting in (ids: a, b)"},
		"items that report nothing": {[]map[string]interface{}{{"id": "a", "name": "SERVER"}, {"id": "b", "name": "SERVER"}}, "there are 2 of this name: give the id of the one you mean (a, b)"},
	} {
		one, why := ofOneName(c.hit)
		if one != nil {
			why = str(one, "id")
		}
		if !strings.Contains(why, c.want) || one == nil == (len(c.want) == 1) {
			t.Errorf("%s: %q, want %q", name, why, c.want)
		}
	}
}
