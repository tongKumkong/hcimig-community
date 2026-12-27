package source

import (
	"net"
	"os"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// Who takes over from this Windows when it goes off (inventory/standin.go): from
// the hive of its cluster service, which is there while that runs, from the
// settings of network load balancing, from the domain it is a controller of, and
// from its network cards. Reading only.
func localStandIns() []inventory.StandIn {
	host, _ := os.Hostname()
	out := inventory.WindowsStandIns(liveRegistry{}, host)
	for _, s := range out {
		if s.Kind == inventory.StandCluster {
			return out // it gives its addresses to the cards, and names them
		}
	}
	if run, _ := serviceRunning("ClusSvc"); run == 1 {
		return out
	}
	kept, shared := inventory.KeptAddrs(liveRegistry{}), inventory.SharedAddrs(out)
	ids := adapterIDs()
	cards, _ := net.Interfaces()
	for _, c := range cards {
		a, ok := ids[uint32(c.Index)]
		if !ok || c.Flags&net.FlagUp == 0 {
			continue
		}
		as, _ := c.Addrs()
		var now []string
		for _, x := range as {
			now = append(now, x.String())
		}
		k := `SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\` + a.guid
		fixed := append(append(regMultiString(k, "IPAddress"), kept...), shared...)
		if added := inventory.AddedAddrs(now, fixed, regString(k, "DhcpIPAddress")); len(added) > 0 {
			out = append(out, inventory.StandIn{Kind: inventory.StandAddress, Addrs: added})
		}
	}
	return inventory.CleanStandIns(out)
}

// clusterNode: is this Windows a node of a failover cluster? Where only the role is
// installed, or the node was taken out of its cluster, the service is there and disabled.
func clusterNode() bool {
	start, ok := regDword(`SYSTEM\CurrentControlSet\Services\ClusSvc`, "Start")
	return inventory.ServiceCounts(start, ok)
}

// ownDisksCluster: is this machine a node of a cluster whose nodes share no disks?
func ownDisksCluster() bool {
	for _, s := range inventory.WindowsStandIns(liveRegistry{}, "") {
		if s.Kind == inventory.StandCluster {
			return !s.Disks
		}
	}
	return false
}

// databasePartners puts into f which servers the databases of this Windows
// replicate with, from their connections. procs: all that runs.
func databasePartners(f *inventory.GuestFacts, procs map[uint32]proc) {
	clustered, _ := serviceRunning("ClusSvc") // its settings say who the others are
	of := map[uint32]string{}                 // whose each process is: the key of its role
	const listener = "tnslsnr"                // an Oracle's
	var services map[uint32]string
	rac := false // instances of one database, which their own cluster software looks after
	for _, p := range procs {
		rac = rac || strings.EqualFold(p.name, "ocssd")
	}
	for pid, p := range procs {
		if k := inventory.EngineOf(p.name); k == inventory.RoleMySQL || k == inventory.RoleMongo || k == inventory.RoleOracle && !rac {
			of[pid] = k
		} else if strings.EqualFold(p.name, listener) {
			of[pid] = listener
		} else if strings.EqualFold(p.name, "sqlservr") && clustered != 1 {
			if services == nil {
				services = servicePIDs()
			}
			name := services[pid]
			if i := strings.IndexByte(name, '$'); i >= 0 {
				name = name[i+1:]
			}
			of[pid] = inventory.RoleKey(inventory.Role{Kind: inventory.RoleSQL, Name: name})
		}
	}
	if len(of) == 0 {
		return
	}
	listens, conns := map[uint32]map[int]bool{}, map[uint32][]inventory.Conn{}
	for _, p := range sockets.Ports() {
		if id := uint32(p.Owner); !p.UDP && of[id] != "" {
			if listens[id] == nil {
				listens[id] = map[int]bool{}
			}
			listens[id][p.Port] = true
		}
	}
	sockets.Conns(func(c sockets.Conn) {
		if id := uint32(c.Owner); c.State == sockets.Up && of[id] != "" {
			conns[id] = append(conns[id], inventory.Conn{Own: int(c.Own.Port()), Far: c.Far.Addr().Unmap().String(), Port: int(c.Far.Port())})
		}
	})
	f.Partners, f.Links, f.With = map[string]string{}, map[string]string{}, map[string][]string{}
	oracles := map[int]bool{inventory.OraclePort: true}
	for pid, k := range of {
		for p := range listens[pid] {
			oracles[p] = oracles[p] || k == listener
		}
	}
	for pid, k := range of {
		with := inventory.DialledTo(conns[pid], listens[pid], nil)
		switch k {
		case listener:
		case inventory.RoleOracle:
			if with := inventory.DialledTo(conns[pid], listens[pid], oracles); len(with) > 0 {
				f.With[k] = with
			}
		case inventory.RoleMySQL:
			if len(with) > 0 {
				f.Partners[k], f.Links[k], f.With[k] = "it takes the changes of another server", inventory.LinkFollows, with
			}
		case inventory.RoleMongo:
			if len(with) > 0 {
				f.Partners[k], f.With[k] = "it is connected with other members of its replica set", with
			}
		default:
			clients := sqlClientPorts()
			if with, p := inventory.PartnerPort(conns[pid], listens[pid], clients); len(with) > 0 && len(clients) > 0 {
				f.Partners[k], f.With[k] = "it is connected with another one at port "+strconv.Itoa(p)+", which is not for clients", with
			}
		}
	}
}

// sqlClientPorts: the ports that the SQL Servers of this Windows have for clients and
// for their administrator, from their settings.
func sqlClientPorts() map[int]bool {
	const top = `SOFTWARE\Microsoft\Microsoft SQL Server\`
	out := map[int]bool{}
	for _, inst := range (liveRegistry{}).Names(top + `Instance Names\SQL`) {
		id := regString(top+`Instance Names\SQL`, inst)
		if id == "" {
			continue
		}
		net := top + id + `\MSSQLServer\SuperSocketNetLib\`
		keys := []string{net + `AdminConnection\Tcp`}
		for _, k := range regSubKeys(net + "Tcp") {
			keys = append(keys, net+`Tcp\`+k)
		}
		for _, k := range keys {
			for _, v := range []string{"TcpPort", "TcpDynamicPorts"} { // "1433", "1433,14330"
				for _, p := range strings.Split(regString(k, v), ",") {
					if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n > 0 {
						out[n] = true
					}
				}
			}
		}
	}
	return out
}
