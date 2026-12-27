package main

import (
	"fmt"
	"strings"
)

// The addresses of a new VM that are not its source's: hcimig ctl address, and what the
// other commands say of them (manager/newaddr.go).

// addressCmd: ctl address <job> [ADDRESS/PREFIX|source] [--card N] [--gw G] [--dns "D1 D2"].
func (c *ctl) addressCmd(j map[string]interface{}, addr string, card int, gw, dns string) {
	name := str(j, "name")
	show := func(j map[string]interface{}) {
		facts, notes := addressLines(j)
		if len(facts) == 0 {
			facts = []string{"address on the new VM: as on the source"}
		}
		for _, l := range append(facts, notes...) {
			fmt.Println(name+":", l)
		}
	}
	if addr == "" {
		if gw != "" || dns != "" {
			fatal("address: give the address too, for example 192.0.2.20/24")
		}
		c.emit(map[string]interface{}{"id": j["id"], "addresses": j["addresses"]}, func() { show(j) })
		return
	}
	if n := len(list(j, "addresses")); card == 0 && n > 1 {
		fatal("the new VM of %s has %d network cards: say which one with --card", name, n)
	}
	if card == 0 {
		card = 1
	}
	one := map[string]interface{}{"card": card, "address": addr}
	if strings.EqualFold(addr, "source") {
		one["address"] = ""
	}
	if gw != "" {
		one["gateway"] = gw
	}
	if l := strings.FieldsFunc(dns, func(r rune) bool { return r == ' ' || r == ',' || r == ';' }); len(l) > 0 {
		one["dns"] = l
	}
	out, err := c.call("POST", "/api/jobs/"+str(j, "id")+"/addresses", map[string]interface{}{"cards": []interface{}{one}})
	if err != nil {
		fatal("%v", err)
	}
	c.emit(out, func() {
		show(map[string]interface{}{"id": j["id"], "name": name, "state": j["state"], "addresses": out["addresses"]})
	})
}

// addressLines: the addresses the new VM of a job gets instead of its source's, and what
// is to be done about them. Nothing for a machine that keeps its addresses.
func addressLines(j map[string]interface{}) (facts, notes []string) {
	name, st := str(j, "name"), str(j, "state")
	over := st == "cutover" || st == "done"
	for _, a := range list(j, "addresses") {
		had, gone := strings.Join(strs(a, "source"), ", "), strs(a, "gone")
		addr, net := str(a, "address"), str(a, "network")
		ip := strings.SplitN(addr, "/", 2)[0]
		var four []string // the source's IPv4 addresses
		for _, x := range strs(a, "source") {
			if strings.Contains(x, ".") {
				four = append(four, x)
			}
		}
		which := ""
		if n := num(a, "card"); n > 1 {
			which = fmt.Sprintf(" --card %d", n)
		}
		switch keeps := str(a, "keeps"); {
		case addr == "" && keeps != "" && len(gone) > 0: // one of several, in a subnet of an SCP tenant
			facts = append(facts, "address on the new VM: "+keeps)
		case addr == "" && keeps == "" && a["tenant"] == true && net != "":
			facts = append(facts, "address on the new VM: SCP chooses one in "+net)
		case addr != "":
			l := "address on the new VM: " + addr
			if len(gone) > 0 {
				l += " instead of " + strings.Join(gone, ", ")
			} else if had != "" && !strings.HasPrefix(had+"/", ip+"/") {
				l += " instead of " + had
			}
			if gw, n := str(a, "gateway"), num(a, "gateway_card"); gw != "" && n > 0 {
				l += fmt.Sprintf(", no default gateway: it stays at card %d, as on the source", n)
			} else if gw != "" {
				l += ", gateway " + gw
			}
			if d := strs(a, "dns"); len(d) > 0 {
				l += ", DNS " + strings.Join(d, " ")
			}
			facts = append(facts, l)
		}
		switch by, why := str(a, "taken_by"), str(a, "not_set"); {
		case why != "":
			notes = append(notes, "note: the new address "+ip+" was not set on "+name+" ("+why+"). Set it on the new VM's console")
		case over:
		case a["other_network"] == true:
			notes = append(notes, "note: the new VM of "+name+" is on "+net+", another network than the source: "+had+" cannot work there. To give it another address: hcimig ctl address "+name+which+" ADDRESS/PREFIX. To keep the source's: hcimig ctl address "+name+which+" source")
		case by != "" && str(a, "taken") != "":
			notes = append(notes, "note: "+str(a, "taken")+", an address of "+name+", is in use on the new VM's network: "+by+" answers there. Take that machine off the network, or give "+name+" another address: hcimig ctl address "+name+which+" ADDRESS/PREFIX. A cutover waits until then")
		case by != "":
			notes = append(notes, "note: "+ip+" is in use: "+by+" answers there. Choose another address for "+name+", or take that machine off the network")
		case a["older_image"] == true:
			notes = append(notes, "note: the boot image of the new VM of "+name+" is too old to set its new address. Before the cutover: hcimig ctl reimage "+name)
		case a["outside"] == true:
			notes = append(notes, "note: the new VM of "+name+" is on "+net+" now, where "+ip+" does not work. Move its network card to the right network at the cutover")
		}
		if !over && len(gone) > 0 && (len(four) > 1 || addr == "" && a["dhcp"] != true) {
			them := "them"
			if len(gone) == 1 {
				them = "it"
			}
			s := "note: the new VM of " + name + " does not get " + strings.Join(gone, ", ") + ". Tell whoever uses " + them + " before the cutover"
			if a["tenant"] == true {
				s += ". To choose its address: hcimig ctl address " + name + which + " ADDRESS"
			}
			notes = append(notes, s)
		}
	}
	return facts, notes
}
