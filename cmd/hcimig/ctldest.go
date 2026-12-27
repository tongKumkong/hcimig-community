package main

import (
	"fmt"
	"sort"
	"strings"
)

// The destinations, and their settings by the names the API gives them: hcimig ctl
// destination (manager/server.go, hDestinations). They are made on the console, which asks
// for the platform's sign-in.

// destinationCmd: ctl destination [<name> [--set KEY=VALUE ...]].
func (c *ctl) destinationCmd(name string, sets []string) {
	p, err := setFlags(sets)
	if err != nil {
		fatal("%v", err)
	}
	if name == "" && p != nil {
		fatal("destination: say which one: hcimig ctl destination <name> --set KEY=VALUE")
	}
	out, err := c.call("GET", "/api/destinations", nil)
	if err != nil {
		fatal("%v", err)
	}
	ds := list(out, "destinations")
	if name == "" {
		c.emit(ds, func() {
			for _, d := range ds {
				fmt.Printf("%-28s %-7s %s\n", str(d, "name"), str(d, "driver"), destinationWords(strMap(obj(d, "params"))))
			}
			if len(ds) == 0 {
				fmt.Println("no destinations: add one on the console, under Destinations")
			}
		})
		return
	}
	var d map[string]interface{}
	var names []string
	for _, x := range ds {
		names = append(names, str(x, "name"))
		if str(x, "name") == name {
			d = x
		}
	}
	if d == nil {
		fatal("destination: there is no destination %q (there are: %s)", name, firstNames(names))
	}
	params := strMap(obj(d, "params"))
	show := func() {
		keys := make([]string, 0, len(params))
		for k := range params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Printf("%s (%s)\n", name, str(d, "driver"))
		for _, k := range keys {
			fmt.Printf("  %-16s %s\n", k, params[k])
		}
	}
	if p == nil {
		c.emit(d, show)
		return
	}
	if v, ok := p["copy_network"]; ok && v == "" { // its addresses go with it
		delete(params, "copy_range")
		delete(params, "copy_gateway")
	}
	for k, v := range p {
		if params[k] = v; v == "" {
			delete(params, k)
		}
	}
	res, err := c.call("POST", "/api/destinations", map[string]interface{}{"name": name, "driver": str(d, "driver"), "params": params})
	if err != nil {
		fatal("%v", err)
	}
	c.emit(res, func() {
		show()
		if res["checking"] == true {
			fmt.Println("saved. The manager checks it with these settings now: hcimig ctl check", name)
		} else {
			fmt.Println("saved")
		}
	})
}

// destinationWords: where the new VMs of a destination go, in one line.
func destinationWords(p map[string]string) string {
	var w []string
	add := func(label string, keys ...string) {
		for _, k := range keys {
			if p[k] != "" {
				w = append(w, label+p[k])
				return
			}
		}
	}
	add("", "connection", "url")
	add("pool ", "pool_name", "pool")
	add("network ", "network_name", "network")
	add("datastore ", "storage_name", "storage")
	add("network while copying ", "copy_network")
	return strings.Join(w, ", ")
}

func strMap(m map[string]interface{}) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}
