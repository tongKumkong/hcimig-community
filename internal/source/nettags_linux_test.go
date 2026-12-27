package source

import (
	"encoding/json"
	"testing"
)

// The VLANs of a Linux that nothing of hcimig runs in, from the settings on its disk.
func TestVLANsInTheSettings(t *testing.T) {
	const none = "null"
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"ifupdown": {map[string]string{"etc/network/interfaces": "auto lo eth0 eth0.20\niface lo inet loopback\niface eth0 inet static\n  address 192.0.2.20/24\n# iface eth0.99 inet manual\niface eth0.20 inet static\n  address 198.51.100.1/24\n",
			"etc/network/interfaces.d/rooms": "iface vlan100 inet static\n  vlan-raw-device eth0\niface room101 inet manual\n  vlan-id 101\n", "etc/network/interfaces.d/rooms.bak": "iface eth0.7 inet manual\n"}, `{"tagged":"20,100-101"}`},
		"Red Hat": {map[string]string{"etc/sysconfig/network-scripts/ifcfg-lo": "DEVICE=lo\nIPADDR=127.0.0.1\n", "etc/sysconfig/network-scripts/ifcfg-eth0": "DEVICE=\"eth0\"\nONBOOT=yes\n", "etc/sysconfig/network-scripts/ifcfg-eth0.20": "DEVICE=\"vlan20\"\nVLAN=yes\nONBOOT=yes\n",
			"etc/sysconfig/network-scripts/ifcfg-rooms": "DEVICE=rooms\nTYPE=Vlan\nPHYSDEV=eth0\nVLAN_ID=\"30\"\n", "etc/sysconfig/network-scripts/ifcfg-eth0.40": "DEVICE=eth0.40\nVLAN=yes\nONBOOT=no\n"}, `{"tagged":"20,30"}`},
		"SUSE":           {map[string]string{"etc/sysconfig/network/ifcfg-eth0": "BOOTPROTO='static'\nSTARTMODE='auto'\n", "etc/sysconfig/network/ifcfg-vlan20": "ETHERDEVICE='eth0'\nSTARTMODE='auto'\n"}, `{"tagged":"20"}`},
		"netplan":        {map[string]string{"etc/netplan/50.yaml": "network:\n  ethernets:\n    ens3: {dhcp4: true}\n  vlans:\n    a: {id: 20, link: ens3}\n    b:\n      id: 21\n      link: ens3\n"}, `{"tagged":"20-21"}`},
		"NetworkManager": {map[string]string{"etc/NetworkManager/system-connections/a.nmconnection": "[connection]\nid=7\ntype=vlan\n\n[vlan]\nflags=1\nid=20\nparent=eth0\n", "etc/NetworkManager/system-connections/b.nmconnection": "[connection]\ntype=vlan\nautoconnect=false\n[vlan]\nid=21\n"}, `{"tagged":"20"}`},
		"systemd":        {map[string]string{"etc/systemd/network/a.netdev": "[NetDev]\nName=rooms\nKind=vlan\n\n[VLAN]\nId=20\n", "etc/systemd/network/b.network": "[Match]\nName=eth0\n\n[Network]\nVLAN=rooms\n"}, `{"tagged":"20"}`},
		"by commands":    {map[string]string{"etc/rc.local": "#!/bin/sh\nvconfig add eth0 20\nip link add link eth0 name x type vlan proto 802.1Q id 21\n"}, `{"tagged":"20-21"}`},
		"none":           {map[string]string{"etc/netplan/50.yaml": "network:\n  ethernets:\n    ens3:\n      dhcp4: true\n"}, `{}`},
		"a host of VMs":  {map[string]string{"etc/network/interfaces": "iface eno1 inet manual\nauto vmbr0\niface vmbr0 inet static\n\tbridge-ports eno1\n\tbridge-vlan-aware yes\n"}, `{"others":true}`},
		"kept elsewhere": {map[string]string{"etc/network/interfaces": "auto lo\niface lo inet loopback\n", "config/config.boot": "vif 20 {}"}, none},
		"nothing":        {map[string]string{"etc/hostname": "gw"}, none},
	} {
		p := procTree{t, t.TempDir()}
		for f, text := range c.files {
			p.file(f, text)
		}
		if b, _ := json.Marshal(settingsWithin(p.root)); string(b) != c.want {
			t.Errorf("%s: %s, not %s", name, b, c.want)
		}
	}
}
