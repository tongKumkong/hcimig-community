package main

import (
	"encoding/json"
	"os"
)

// bootConfig is the JSON the boot image assembles from the config slot on
// the boot medium and from hcimig.<key>=<value> kernel parameters.
type bootConfig struct {
	Manager string `json:"manager"`
	// ManagerPublic is the manager's public address, when it has one: the
	// machine uses whichever of the two answers (pickManager in role.go).
	// ManagerLocal keeps the manager's own address once the public one was
	// chosen and written to Manager.
	ManagerPublic string `json:"manager_public"`
	// ManagerIP is the manager by its IP, where Manager is a name: a network
	// without a DNS server knows no names.
	ManagerIP    string `json:"manager_ip"`
	ManagerLocal string `json:"manager_local"`
	// NetRange and NetGW: the addresses that new VMs may take, and the router there, where
	// the network they copy on has no DHCP (way.go).
	NetRange   string `json:"net_range"`
	NetGW      string `json:"net_gw"`
	Enroll     string `json:"enroll"`
	Name       string `json:"name"`
	Job        string `json:"job"`
	Token      string `json:"token"`
	Relay      string `json:"relay"`
	AfterFinal string `json:"after_final"`
}

// loadConfig fills flags that were not given on the command line from the
// --config file. A missing or empty file is fine: the receiver then runs
// stand-alone and prints a token on the console.
func (r *receiverFlags) loadConfig() {
	if r.configFile == "" {
		return
	}
	b, err := os.ReadFile(r.configFile)
	if err != nil {
		return
	}
	var c bootConfig
	if json.Unmarshal(b, &c) != nil {
		logf("ignoring unreadable config %s", r.configFile)
		return
	}
	set := func(dst *string, v string) {
		if *dst == "" && v != "" {
			*dst = v
		}
	}
	set(&r.manager, c.Manager)
	set(&r.enroll, c.Enroll)
	set(&r.name, c.Name)
	set(&r.token, c.Token)
	set(&r.relay, c.Relay)
	set(&r.afterFinal, c.AfterFinal)
	if c.Job != "" && r.job == "default" {
		r.job = c.Job
	}
}
