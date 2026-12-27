#!/bin/sh
# Test what bootimg/rootfs/usr/lib/hcimig/finalize.sh does when a person gave a
# card another address for the new VM (block "linuxaddrs"): the network files of
# Linux systems of all six forms, old and new, as their installers write them:
#   scripts/test-finalize-newaddr.sh
# Folders stand in for the mounted systems. What counts is the whole text of
# each file afterwards, and what the system's own programs read in it where they
# run here (netplan, ifquery of ifupdown, the shell for ifcfg files). Nothing
# outside the container is written; the repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-newaddr.sh --inside
fi
need="jq ifquery netplan"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends jq ifupdown netplan.io >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u; export LC_ALL=C
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/newaddr.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0; WARNINGS=0; FULL=
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
has()  { grep -qF -- "$1" "$T/log" && ok "$2" || fail "$2 (missing: $1; the record: $(cat "$T/log"))"; }
lacks(){ grep -qF -- "$1" "$T/log" && fail "$2 (found: $1)" || ok "$2"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; WARNINGS=$((WARNINGS+1)); }
fact() { local s=$1 k=$2; shift 2; echo "##hcimig step=$s status=fact key=$k msg=$*" >> "$T/log"; }
label_like() { echo "label ${1#"$R"} like ${2#"$R"}" >> "$T/log"; }
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
JOB=$T/job.json; echo '{"machine":{},"options":{}}' > "$JOB"
eval "$(sed -n '/^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p' "$FIN")"
eval "$(declare -f put_text | sed '1s/put_text/real_put_text/')"
put_text() { [ -z "$FULL" ] || case "$2" in *"$FULL") warn "${2#"$R"} could not be changed"; return 2 ;; esac; real_put_text "$@"; } # FULL: no room for this one
for b in nics cardaddrs guestaddrs linuxaddrs; do eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"; done
type la_set >/dev/null 2>&1 && ok "the linuxaddrs block loads on its own" || { fail "block not found"; exit 1; }

sys() { R=$T/$1; rm -rf "$R"; mkdir -p "$R/etc"; } # NAME: a system without a file
f()   { mkdir -p "$R/${1%/*}"; cat > "$R/$1"; }     # PATH: a file of it
now() { local want; want=$(cat); [ "$(cat "$R/$1")" = "$want" ] && ok "$2" || { fail "$2:"; diff <(printf '%s\n' "$want") "$R/$1"; }; } # PATH WHAT: its text is now this
sum() { (cd "$R" && find . -type f -exec sha256sum {} + | sort -k2 | sha256sum); }
meta() { stat -c '%i %a %U' "$R/$1"; }
# go [KEY=VALUE...]: card 1 had 192.0.2.10 and gets 198.51.100.20/25, gateway .1
go() {
  local a j='{"set":true,"ip":"198.51.100.20","cidr":"198.51.100.0/25","gw":"198.51.100.1","was":"192.0.2.10"}'
  for a in "$@"; do j=$(jq -c --arg k "${a%%=*}" --arg v "${a#*=}" 'if $v == "" then del(.[$k]) else .[$k] = $v end' <<<"$j"); done
  OPT=([card_addrs]="[$j]"); run
}
run() { : > "$T/log"; WARNINGS=0; GUEST_ADDRS=""; ga_linux "$R"; la_set; ga_result >> "$T/log"; }
keep() { cp -a "$R" "$T/keep-${R##*/}"; } # for "the same network" below
again() { local a; a=$(sum); run; is "$(sum)" "$a" "$1: a second run changes nothing"; has 'RESULT new-addrs=192.0.2.10=198.51.100.20' "$1: and says the same"; }

# ---- Red Hat 5: mask, network and broadcast; the gateway in the system's file
sys rh5
f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
# Intel Corporation 82545EM Gigabit Ethernet Controller (Copper)
DEVICE=eth0
BOOTPROTO=static
BROADCAST=192.0.2.255
HWADDR=00:50:56:AA:00:01
IPADDR=192.0.2.10
NETMASK=255.255.255.0
NETWORK=192.0.2.0
ONBOOT=yes
X
f etc/sysconfig/network <<'X'
NETWORKING=yes
HOSTNAME=shop01.example.com
GATEWAY=192.0.2.1
X
f etc/sysconfig/network-scripts/route-eth0 <<'X'
ADDRESS0=10.0.0.0
NETMASK0=255.0.0.0
GATEWAY0=192.0.2.1
ADDRESS1=10.9.0.0
NETMASK1=255.255.0.0
GATEWAY1=192.0.2.254
ADDRESS2=172.16.0.0
NETMASK2=255.240.0.0
GATEWAY2=192.0.2.1
X
f etc/resolv.conf <<'X'
search example.com
nameserver 192.0.2.53
nameserver 192.0.2.54
X
f etc/hosts <<'X'
127.0.0.1 localhost
192.0.2.10 shop01.example.com shop01
X
f etc/my.cnf <<'X'
# bind-address = 192.0.2.10
bind-address = 0.0.0.0
X
f etc/httpd/conf.d/shop.conf <<'X'
<VirtualHost 192.0.2.10:80>
</VirtualHost>
<VirtualHost 192.0.2.100:80>
</VirtualHost>
X
chmod 640 "$R/etc/sysconfig/network-scripts/ifcfg-eth0"; was=$(meta etc/sysconfig/network-scripts/ifcfg-eth0)
keep; go
now etc/sysconfig/network-scripts/ifcfg-eth0 "Red Hat 5: address, mask, network and broadcast" <<'X'
# Intel Corporation 82545EM Gigabit Ethernet Controller (Copper)
DEVICE=eth0
BOOTPROTO=static
BROADCAST=198.51.100.127
HWADDR=00:50:56:AA:00:01
IPADDR=198.51.100.20
NETMASK=255.255.255.128
NETWORK=198.51.100.0
ONBOOT=yes
X
is "$(meta etc/sysconfig/network-scripts/ifcfg-eth0)" "$was" "the file is the same one, with its owner, mode and label"
now etc/sysconfig/network "the default route in the file for the whole system" <<'X'
NETWORKING=yes
HOSTNAME=shop01.example.com
GATEWAY=198.51.100.1
X
now etc/sysconfig/network-scripts/route-eth0 "routes through the old gateway go through the new one, one through another router goes, and the numbers close up" <<'X'
ADDRESS0=10.0.0.0
NETMASK0=255.0.0.0
GATEWAY0=198.51.100.1
# hcimig, old network: ADDRESS1=10.9.0.0
# hcimig, old network: NETMASK1=255.255.0.0
# hcimig, old network: GATEWAY1=192.0.2.254
ADDRESS1=172.16.0.0
NETMASK1=255.240.0.0
GATEWAY1=198.51.100.1
X
now etc/resolv.conf "no name servers were given: they stay" <<'X'
search example.com
nameserver 192.0.2.53
nameserver 192.0.2.54
X
has 'RESULT new-addrs=192.0.2.10=198.51.100.20' "the line that the boot image and the manager read"
has 'RESULT addrs=198.51.100.20' "and the address the boot image looks for before the start is the new one"
has 'RESULT old-addr-in=/etc/hosts|/etc/httpd/conf.d/shop.conf' "files of programs that name the old address, not one that has it in a comment or has a longer one"
has 'WARN: network: these settings of the old network are not on the new VM: route 10.9.0.0/16 via 192.0.2.254. Set there what the machine still needs' "what nothing takes the place of is named"
is "$WARNINGS" 1 "in one warning"
again "Red Hat 5"
go dns="198.51.100.53 198.51.100.54"; is "$(grep -c . "$R/etc/resolv.conf")" 3 "done already: nothing more is written"

sys rh5dns
f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
DEVICE=eth0
IPADDR=192.0.2.10
GATEWAY=192.0.2.1
X
f etc/resolv.conf <<'X'
search example.com
nameserver 192.0.2.53
options timeout:1
nameserver 192.0.2.54
X
go dns="198.51.100.53,198.51.100.54,198.51.100.55"
now etc/sysconfig/network-scripts/ifcfg-eth0 "no mask in the file: it gets one" <<'X'
DEVICE=eth0
IPADDR=198.51.100.20
NETMASK=255.255.255.128
GATEWAY=198.51.100.1
X
now etc/resolv.conf "name servers where this system keeps them: in resolv.conf" <<'X'
search example.com
nameserver 198.51.100.53
nameserver 198.51.100.54
nameserver 198.51.100.55
options timeout:1
X

# ---- Red Hat 7 and 8: a prefix, name servers, a second address, aliases
sys rh7
f etc/sysconfig/network-scripts/ifcfg-ens192 <<'X'
TYPE="Ethernet"
BOOTPROTO="none"
DEFROUTE="yes"
IPV4_FAILURE_FATAL="no"
IPV6INIT="yes"
IPV6ADDR="2001:db8::10/64"
NAME="ens192"
UUID="0a0a0a0a-1111-2222-3333-444444444444"
DEVICE="ens192"
ONBOOT="yes"
IPADDR="192.0.2.10"
PREFIX="24"
IPADDR1="192.0.2.11"
PREFIX1="24"
GATEWAY="192.0.2.1"
DNS1="192.0.2.10"
DNS2="192.0.2.1"
DOMAIN="example.com"
X
f etc/sysconfig/network-scripts/ifcfg-ens192:1 <<'X'
DEVICE=ens192:1
IPADDR=192.0.2.12
NETMASK=255.255.255.0
X
f etc/sysconfig/network-scripts/ifcfg-ens224 <<'X'
DEVICE=ens224
BOOTPROTO=none
IPADDR=10.20.0.5
PREFIX=24
X
f etc/sysconfig/network-scripts/route-ens192 <<'X'
# to the branches
10.0.0.0/8 via 192.0.2.1 dev ens192
172.16.0.0/12 via 192.0.2.254 dev ens192 metric 100
192.0.2.0/24 dev ens192 src 192.0.2.10 table 100
default via 192.0.2.1 table 100
X
f etc/sysconfig/network-scripts/route-ens224 <<'X'
192.0.2.0/24 via 10.20.0.1
192.0.2.10 via 10.20.0.1
X
f etc/sysconfig/network-scripts/rule-ens192 <<'X'
from 192.0.2.10 table 100
X
f etc/resolv.conf <<'X'
# Generated by NetworkManager
search example.com
nameserver 192.0.2.53
X
keep; go
now etc/sysconfig/network-scripts/ifcfg-ens192 "Red Hat 7: in quotes as before; its own address as a name server follows, the old gateway as one stays" <<'X'
TYPE="Ethernet"
BOOTPROTO="none"
DEFROUTE="yes"
IPV4_FAILURE_FATAL="no"
IPV6INIT="yes"
IPV6ADDR="2001:db8::10/64"
NAME="ens192"
UUID="0a0a0a0a-1111-2222-3333-444444444444"
DEVICE="ens192"
ONBOOT="yes"
IPADDR="198.51.100.20"
PREFIX="25"
# hcimig, old network: IPADDR1="192.0.2.11"
# hcimig, old network: PREFIX1="24"
GATEWAY="198.51.100.1"
DNS1="198.51.100.20"
DNS2="192.0.2.1"
DOMAIN="example.com"
X
now etc/sysconfig/network-scripts/route-ens192 "routes in the words of ip route, with a table of their own for this card" <<'X'
# to the branches
10.0.0.0/8 via 198.51.100.1 dev ens192
# hcimig, old network: 172.16.0.0/12 via 192.0.2.254 dev ens192 metric 100
198.51.100.0/25 dev ens192 src 198.51.100.20 table 100
default via 198.51.100.1 table 100
X
now etc/sysconfig/network-scripts/rule-ens192 "and the rule for it" <<<'from 198.51.100.20 table 100'
now etc/sysconfig/network-scripts/route-ens224 "the other card's routes to the old network stay" <<<$'192.0.2.0/24 via 10.20.0.1\n192.0.2.10 via 10.20.0.1'
[ ! -e "$R/etc/sysconfig/network-scripts/ifcfg-ens192:1" ] && [ -e "$R/etc/sysconfig/network-scripts/ifcfg-ens192:1.hcimig.bak" ] && ok "a further address in a file of its own is set aside" || fail "alias file: $(ls "$R/etc/sysconfig/network-scripts")"
has 'not on the new VM: address 192.0.2.11, route 172.16.0.0/12 via 192.0.2.254 dev ens192 metric 100, address 192.0.2.12. Set there' "both further addresses and the route are named"
has 'IPv6 is as on the source: 2001:db8::10/64. Change it on the new VM' "and the IPv6 address, which is not changed"
has 'RESULT addrs=198.51.100.20 10.20.0.5' "the other card's address stays"
again "Red Hat 7"
sys rh7b; f etc/sysconfig/network-scripts/ifcfg-ens192 <<'X'
DEVICE=ens192
IPADDR0=192.0.2.10
PREFIX0=24
GATEWAY0=192.0.2.1
DNS1=192.0.2.53
BONDING_OPTS="mode=1 arp_interval=1000 arp_ip_target=192.0.2.1"
X
go dns="198.51.100.53 198.51.100.54"
now etc/sysconfig/network-scripts/ifcfg-ens192 "Red Hat: the numbered words; a bond asks the new gateway whether its link is up" <<'X'
DEVICE=ens192
IPADDR0=198.51.100.20
PREFIX0=25
GATEWAY0=198.51.100.1
DNS1=198.51.100.53
DNS2=198.51.100.54
BONDING_OPTS="mode=1 arp_interval=1000 arp_ip_target=198.51.100.1"
X

N=etc/sysconfig/network-scripts
sys rhclass; f $N/ifcfg-eth0 <<'X'
DEVICE=eth0
IPADDR=10.20.0.5   # the till
GATEWAY=10.0.0.1
X
f $N/route-eth0 <<'X'
172.16.0.0/12 via 10.99.0.1
172.20.0.0/16 via 203.0.113.9 dev eth0 onlink
X
go was=10.20.0.5
now $N/ifcfg-eth0 "a comment behind the address stays" <<'X'
DEVICE=eth0
IPADDR=198.51.100.20   # the till
NETMASK=255.255.255.128
GATEWAY=198.51.100.1
X
now $N/route-eth0 "no mask: the class of the address counts; a router in neither network stays" <<'X'
# hcimig, old network: 172.16.0.0/12 via 10.99.0.1
172.20.0.0/16 via 203.0.113.9 dev eth0 onlink
X
sys rhmixed; f $N/ifcfg-shop <<'X'
# Created by cloud-init on instance boot automatically, do not edit.
DEVICE=eth0
IPADDR0=192.0.2.10
NETMASK=255.255.255.0
IPADDR1=198.51.100.77
NETMASK1=255.255.255.128
IPV6INIT=no
IPV6ADDR=2001:db8::10/64
X
f $N/ifcfg-shop.rpmsave <<<'IPADDR=192.0.2.10'; f $N/route-eth0 <<<'default via 192.0.2.1'; f etc/cloud/cloud.cfg <<<'users: [default]'
go
now $N/ifcfg-shop "IPADDR0 with a mask that has no number; a further address that is in the new network stays" <<'X'
# Created by cloud-init on instance boot automatically, do not edit.
DEVICE=eth0
IPADDR0=198.51.100.20
NETMASK=255.255.255.128
IPADDR1=198.51.100.77
NETMASK1=255.255.255.128
IPV6INIT=no
IPV6ADDR=2001:db8::10/64
X
is "$(cat "$R/$N/route-eth0" "$R/$N/ifcfg-shop.rpmsave" | paste -sd '|' -)" "default via 198.51.100.1|IPADDR=192.0.2.10" "the routes are named after the device; a copy that a package kept is not touched"
is "$WARNINGS" 0 "IPv6 is switched off: no word of it"; has 'RESULT addrs=198.51.100.20 198.51.100.77' "both addresses are looked for before the start"
[ -e "$R/etc/cloud/cloud.cfg.d/99-hcimig-network.cfg" ] && ok "cloud-init wrote this file, as its first line says: it is told" || fail "cloud-init was not told"
for c in "etc/cloud/cloud.cfg.d/98-net.cfg|network: {config: disabled}" "etc/cloud/cloud-init.disabled|"; do
  sys cioff; f $N/ifcfg-eth0 <<<$'# Created by cloud-init on instance boot automatically, do not edit.\nIPADDR=192.0.2.10\nPREFIX=24'; f etc/cloud/cloud.cfg <<<'users: [default]'; f "${c%%|*}" <<<"${c#*|}"
  go; [ ! -e "$R/etc/cloud/cloud.cfg.d/99-hcimig-network.cfg" ] && has 'RESULT new-addrs=192.0.2.10=198.51.100.20' "cloud-init is off already (${c%%|*}): nothing more is written" || fail "cloud-init was told twice (${c%%|*})"
done
sys rhnum; f $N/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nPREFIX=24'; f $N/route-eth0 <<'X'
ADDRESS0=0.0.0.0
NETMASK0=0.0.0.0
GATEWAY0=192.0.2.1
ADDRESS1=10.0.0.0
NETMASK1=255.0.0.0
GATEWAY1=192.0.2.1
ADDRESS2=172.16.0.0
NETMASK2=255.240.0.0
GATEWAY2=192.0.2.254
X
go
now $N/ifcfg-eth0 "the default route stands with the routes: no second one" <<<$'DEVICE=eth0\nIPADDR=198.51.100.20\nPREFIX=25'
is "$(grep '^GATEWAY' "$R/$N/route-eth0" | paste -sd ' ' -)" "GATEWAY0=198.51.100.1 GATEWAY1=198.51.100.1" "and what went through its router goes through the new one"
sys rhtwo; f $N/ifcfg-eth1 <<<$'DEVICE=eth1\nIPADDR=192.0.2.10\nPREFIX=24'; f $N/route-eth1 <<<$'10.0.0.0/8 via 192.0.2.253\n172.16.0.0/12 via 192.0.2.254'
go
now $N/route-eth1 "no default route and two routers: the new gateway takes the place of both" <<<$'10.0.0.0/8 via 198.51.100.1\n172.16.0.0/12 via 198.51.100.1'
is "$WARNINGS/$(grep -c GATEWAY "$R/$N/ifcfg-eth1")" "0/0" "nothing is lost, and it becomes no default route"
sys rhnogw; f $N/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nPREFIX=24\nGATEWAY=192.0.2.1'; f $N/route-eth0 <<<'10.0.0.0/8 via 192.0.2.1'
go gw=
is "$(cat "$R/$N/ifcfg-eth0" "$R/$N/route-eth0" | paste -sd '|' -)" "DEVICE=eth0|IPADDR=198.51.100.20|PREFIX=25|# hcimig, old network: GATEWAY=192.0.2.1|# hcimig, old network: 10.0.0.0/8 via 192.0.2.1" "no gateway was given: the old one goes, and what went through it"
has 'not on the new VM: route default via 192.0.2.1, route 10.0.0.0/8 via 192.0.2.1. Set' "and both are named"

# ---- SUSE: the default route in "routes", name servers in "config"
sys suse11
f etc/sysconfig/network/ifcfg-eth0 <<'X'
BOOTPROTO='static'
BROADCAST=''
ETHTOOL_OPTIONS=''
IPADDR='192.0.2.10/24'
MTU=''
NETWORK=''
STARTMODE='auto'
IPADDR_1='192.0.2.11/24'
LABEL_1='web'
X
f etc/sysconfig/network/routes <<'X'
default 192.0.2.1 - -
10.0.0.0/8 192.0.2.1 - eth0
172.16.0.0 192.0.2.254 255.240.0.0 eth0
X
f etc/sysconfig/network/config <<'X'
NETCONFIG_DNS_POLICY="auto"
NETCONFIG_DNS_STATIC_SEARCHLIST="example.com"
NETCONFIG_DNS_STATIC_SERVERS="192.0.2.53 192.0.2.54"
X
f etc/resolv.conf <<'X'
### /etc/resolv.conf file autogenerated by netconfig!
nameserver 192.0.2.53
X
keep; go dns="198.51.100.53 198.51.100.54"
now etc/sysconfig/network/ifcfg-eth0 "SUSE: the address with its prefix" <<'X'
BOOTPROTO='static'
BROADCAST=''
ETHTOOL_OPTIONS=''
IPADDR='198.51.100.20/25'
MTU=''
NETWORK=''
STARTMODE='auto'
# hcimig, old network: IPADDR_1='192.0.2.11/24'
# hcimig, old network: LABEL_1='web'
X
now etc/sysconfig/network/routes "SUSE: its table of routes" <<'X'
default 198.51.100.1 - -
10.0.0.0/8 198.51.100.1 - eth0
# hcimig, old network: 172.16.0.0 192.0.2.254 255.240.0.0 eth0
X
now etc/sysconfig/network/config "SUSE: name servers" <<'X'
NETCONFIG_DNS_POLICY="auto"
NETCONFIG_DNS_STATIC_SEARCHLIST="example.com"
NETCONFIG_DNS_STATIC_SERVERS="198.51.100.53 198.51.100.54"
X
is "$(tail -n 1 "$R/etc/resolv.conf")" "nameserver 192.0.2.53" "a file that a program writes is left to it"
again "SUSE"
sys suse10; f etc/sysconfig/network/ifcfg-eth-id-00:50:56:aa:00:01 <<'X'
BOOTPROTO='static'
BROADCAST='192.0.2.255'
IPADDR='192.0.2.10'
NETMASK='255.255.255.0'
NETWORK='192.0.2.0'
STARTMODE='onboot'
X
go
now etc/sysconfig/network/ifcfg-eth-id-00:50:56:aa:00:01 "SUSE 10: mask, network and broadcast" <<'X'
BOOTPROTO='static'
BROADCAST='198.51.100.127'
IPADDR='198.51.100.20'
NETMASK='255.255.255.128'
NETWORK='198.51.100.0'
STARTMODE='onboot'
X
now etc/sysconfig/network/routes "a gateway where the source had none: a file for it" <<<'default 198.51.100.1 - -'

# ---- /etc/network/interfaces
own() { ifquery --interfaces="$R/etc/network/interfaces" "$1" 2>&1 | tr '\n' ' '; } # what ifupdown itself reads
sys deb6
f etc/network/interfaces <<'X'
auto lo
iface lo inet loopback

# The primary network interface
allow-hotplug eth0
iface eth0 inet static
	address 192.0.2.10
	netmask 255.255.255.0
	network 192.0.2.0
	broadcast 192.0.2.255
	gateway 192.0.2.1
	# dns-* options are implemented by the resolvconf package, if installed
	dns-nameservers 192.0.2.53
	dns-search example.com
	up route add -net 10.0.0.0 netmask 255.0.0.0 gw 192.0.2.1
	up ip route add 172.16.0.0/12 via 192.0.2.254 dev eth0
	up ip addr add 192.0.2.13/24 dev eth0

auto eth0:1
iface eth0:1 inet static
	address 192.0.2.11
	netmask 255.255.255.0

auto eth1
iface eth1 inet static
	address 10.20.0.5
	netmask 255.255.255.0
X
keep; go dns=198.51.100.53
now etc/network/interfaces "Debian: with mask, network and broadcast, routes, further addresses" <<'X'
auto lo
iface lo inet loopback

# The primary network interface
allow-hotplug eth0
iface eth0 inet static
	address 198.51.100.20
	netmask 255.255.255.128
	network 198.51.100.0
	broadcast 198.51.100.127
	gateway 198.51.100.1
	# dns-* options are implemented by the resolvconf package, if installed
	dns-nameservers 198.51.100.53
	dns-search example.com
	up route add -net 10.0.0.0 netmask 255.0.0.0 gw 198.51.100.1
# hcimig, old network: 	up ip route add 172.16.0.0/12 via 192.0.2.254 dev eth0
# hcimig, old network: 	up ip addr add 192.0.2.13/24 dev eth0

auto eth0:1
iface eth0:1 inet manual
# hcimig, old network: 	address 192.0.2.11
# hcimig, old network: 	netmask 255.255.255.0

auto eth1
iface eth1 inet static
	address 10.20.0.5
	netmask 255.255.255.0
X
case "$(own eth0)" in "address: 198.51.100.20 netmask: 255.255.255.128 network: 198.51.100.0 broadcast: 198.51.100.127 gateway: 198.51.100.1 "*) ok "ifupdown reads it so" ;; *) fail "ifquery: $(own eth0)" ;; esac
has 'not on the new VM: route up ip route add 172.16.0.0/12 via 192.0.2.254 dev eth0, address 192.0.2.13, address 192.0.2.11. Set' "what goes is named"
again "Debian"
sys deb12
f etc/network/interfaces <<'X'
source /etc/network/interfaces.d/*
auto lo
iface lo inet loopback
X
f etc/network/interfaces.d/ens192 <<'X'
auto ens192
iface ens192 inet static
    address 192.0.2.10/24
    gateway 192.0.2.1
X
f etc/network/interfaces.d/ens192-more <<'X'
iface ens192 inet static
    address 192.0.2.11/24
iface ens192 inet6 static
    address 2001:db8::10/64
X
ln -s ../run/systemd/resolve/stub-resolv.conf "$R/etc/resolv.conf"
go dns="198.51.100.53 198.51.100.54"
now etc/network/interfaces.d/ens192 "Debian 12: with the prefix; name servers, which stood nowhere" <<'X'
auto ens192
iface ens192 inet static
    address 198.51.100.20/25
    dns-nameservers 198.51.100.53 198.51.100.54
    gateway 198.51.100.1
X
now etc/network/interfaces.d/ens192-more "a second entry for the card, in another file" <<'X'
iface ens192 inet manual
# hcimig, old network:     address 192.0.2.11/24
iface ens192 inet6 static
    address 2001:db8::10/64
X
has 'IPv6 is as on the source: 2001:db8::10/64. Change it on the new VM' "the IPv6 address is named"

sys debswap; f etc/network/interfaces <<'X'
iface eth0 inet static
	address 10.0.2.10
	netmask 24
	gateway 10.0.2.1
	post-up iptables -A INPUT -s 10.0.2.10/24 -j ACCEPT
	post-up iptables -A INPUT -s 110.0.2.10,10.0.2.100 -d 10.0.2.10 -j ACCEPT
	post-up ip route add 172.16.0.0/12 via 198.51.100.9
iface eth0:1 inet static
	address 198.51.100.78
	netmask 25
X
go was=10.0.2.10 gw=
now etc/network/interfaces "Debian: the length as a number; whole addresses only; no gateway given; what is in the new network stays" <<'X'
iface eth0 inet static
	address 198.51.100.20
	netmask 25
# hcimig, old network: 	gateway 10.0.2.1
	post-up iptables -A INPUT -s 198.51.100.20/25 -j ACCEPT
	post-up iptables -A INPUT -s 110.0.2.10,10.0.2.100 -d 198.51.100.20 -j ACCEPT
	post-up ip route add 172.16.0.0/12 via 198.51.100.9
iface eth0:1 inet static
	address 198.51.100.78
	netmask 25
X

# ---- netplan: what the system's own netplan makes of it is looked at as well
plan() { netplan generate --root-dir "$R" 2>"$T/plan" || { fail "$1: netplan refuses it: $(cat "$T/plan")"; return; }; cat "$R"/run/systemd/network/*"$2".network | grep -E '^(Address|Gateway|DNS|Destination|From)=' | paste -sd ' ' -; rm -rf "$R/run/systemd"; } # WHAT CARD
sys np1
f etc/netplan/00-installer-config.yaml <<'X'
# This is the network config written by 'subiquity'
network:
  ethernets:
    ens160:
      addresses:
      - 192.0.2.10/24
      gateway4: 192.0.2.1
      nameservers:
        addresses:
        - 192.0.2.53
        - 192.0.2.54
        search:
        - example.com
    ens192:
      addresses:
      - 10.20.0.5/24
      routes:
      - to: 192.0.2.0/24
        via: 10.20.0.1
  version: 2
X
f etc/cloud/cloud.cfg <<<'users: [default]'
go
now etc/netplan/00-installer-config.yaml "netplan as Ubuntu 20.04 installs it" <<'X'
# This is the network config written by 'subiquity'
network:
  ethernets:
    ens160:
      addresses:
      - 198.51.100.20/25
      gateway4: 198.51.100.1
      nameservers:
        addresses:
        - 192.0.2.53
        - 192.0.2.54
        search:
        - example.com
    ens192:
      addresses:
      - 10.20.0.5/24
      routes:
      - to: 192.0.2.0/24
        via: 10.20.0.1
  version: 2
X
is "$(plan np1 ens160)" "Address=198.51.100.20/25 Gateway=198.51.100.1 DNS=192.0.2.53 DNS=192.0.2.54" "netplan reads it so"
is "$WARNINGS" 0 "nothing to say"
[ ! -e "$R/etc/cloud/cloud.cfg.d" ] && ok "cloud-init, which did not write this file, is told nothing" || fail "cloud-init was told: $(ls "$R/etc/cloud/cloud.cfg.d")"
again "netplan"
sys np1b
f etc/netplan/x.yaml <<'X'
network:
  ethernets:
    ens160:
      gateway4: 192.0.2.1
      addresses:
      - 192.0.2.10/24
      nameservers:
        addresses:
        - 192.0.2.53
        - 192.0.2.54
        - 192.0.2.55
        search:
        - example.com
X
go dns="198.51.100.53 198.51.100.54"
now etc/netplan/x.yaml "netplan with other name servers, fewer than before" <<'X'
network:
  ethernets:
    ens160:
      gateway4: 198.51.100.1
      addresses:
      - 198.51.100.20/25
      nameservers:
        addresses:
        - 198.51.100.53
        - 198.51.100.54
        search:
        - example.com
X
sys np2
f etc/netplan/50-cloud-init.yaml <<'X'
# This file is generated from information provided by the datasource.  Changes
# to it will not persist across an instance reboot.  To disable cloud-init's
# network configuration capabilities, write a file
# /etc/cloud/cloud.cfg.d/99-disable-network-config.cfg with the following:
# network: {config: disabled}
network:
    version: 2
    ethernets:
        ens160:
            addresses:
                - "192.0.2.10/24"
                - 192.0.2.11/24   # the old shop
                - "192.0.2.12/24":
                    label: "ens160:1"
                - "2001:db8::10/64"
            match:
                macaddress: 00:50:56:aa:00:01
            nameservers:
                addresses:
                    - 192.0.2.53
                search: [example.com]
            routes:
                - to: "default"
                  via: "192.0.2.1"
                - to: 10.0.0.0/8
                  metric: 50
                  via: 192.0.2.1
                - to: 172.16.0.0/12
                  via: 192.0.2.254
                  on-link: true
            routing-policy:
                - from: 192.0.2.10
                  table: 100
            set-name: ens160
X
f etc/cloud/cloud.cfg <<<'users: [default]'
keep; go dns="198.51.100.53 198.51.100.54"
now etc/netplan/50-cloud-init.yaml "netplan as cloud-init writes it: further addresses, routes, a rule, name servers" <<'X'
# This file is generated from information provided by the datasource.  Changes
# to it will not persist across an instance reboot.  To disable cloud-init's
# network configuration capabilities, write a file
# /etc/cloud/cloud.cfg.d/99-disable-network-config.cfg with the following:
# network: {config: disabled}
network:
    version: 2
    ethernets:
        ens160:
            addresses:
                - "198.51.100.20/25"
# hcimig, old network:                 - 192.0.2.11/24   # the old shop
# hcimig, old network:                 - "192.0.2.12/24":
# hcimig, old network:                     label: "ens160:1"
                - "2001:db8::10/64"
            match:
                macaddress: 00:50:56:aa:00:01
            nameservers:
                addresses:
                    - 198.51.100.53
                    - 198.51.100.54
                search: [example.com]
            routes:
                - to: "default"
                  via: "198.51.100.1"
                - to: 10.0.0.0/8
                  metric: 50
                  via: 198.51.100.1
# hcimig, old network:                 - to: 172.16.0.0/12
# hcimig, old network:                   via: 192.0.2.254
# hcimig, old network:                   on-link: true
            routing-policy:
                - from: 198.51.100.20
                  table: 100
            set-name: ens160
X
is "$(plan np2 ens160)" "Address=198.51.100.20/25 Address=2001:db8::10/64 DNS=198.51.100.53 DNS=198.51.100.54 Destination=0.0.0.0/0 Gateway=198.51.100.1 Destination=10.0.0.0/8 Gateway=198.51.100.1 From=198.51.100.20" "netplan reads it so"
is "$(grep -v '^#' "$R/etc/cloud/cloud.cfg.d/99-hcimig-network.cfg")" "network: {config: disabled}" "cloud-init, which wrote this file, is told as the file says not to write it again"
has 'label /etc/cloud/cloud.cfg.d/99-hcimig-network.cfg like' "the new file gets a label"
again "netplan with cloud-init"
sys np3
f etc/netplan/01-netcfg.yaml <<'X'
network:
  version: 2
  renderer: networkd
  ethernets:
    eth0:
      dhcp4: no
      addresses: [192.0.2.10/24, '192.0.2.11/24', "2001:db8::10/64"]   # two
      routes: [{to: 0.0.0.0/0, via: 192.0.2.1}, {to: 172.16.0.0/12, via: 192.0.2.254}]
      nameservers: {addresses: [192.0.2.53, 192.0.2.54], search: [example.com]}
X
keep; go dns=198.51.100.53
now etc/netplan/01-netcfg.yaml "netplan with lists in brackets" <<'X'
network:
  version: 2
  renderer: networkd
  ethernets:
    eth0:
      dhcp4: no
      addresses: [198.51.100.20/25, "2001:db8::10/64"]   # two
      routes: [{to: 0.0.0.0/0, via: 198.51.100.1}]
      nameservers: {addresses: [198.51.100.53], search: [example.com]}
X
is "$(plan np3 eth0)" "Address=198.51.100.20/25 Address=2001:db8::10/64 DNS=198.51.100.53 Destination=0.0.0.0/0 Gateway=198.51.100.1" "netplan reads it so"
sys np4
f etc/netplan/01-netcfg.yaml <<'X'
network:
  version: 2
  ethernets:
    eth0: {}
  vlans:
    vlan7:
      id: 7
      link: eth0
      addresses:
        - 192.0.2.10/24
      nameservers:
        search: [example.com]
      routes:
        - to: 172.16.0.0/12
          via: 192.0.2.254
        - to: 172.31.0.0/16
          via: 192.0.2.253
X
f etc/netplan/90-more.yaml <<'X'
network:
  vlans:
    vlan7:
      gateway4: 192.0.2.1
X
go dns="198.51.100.53 198.51.100.54"
now etc/netplan/01-netcfg.yaml "a list of routes of which nothing stays goes with its name; name servers under the word that is there" <<'X'
network:
  version: 2
  ethernets:
    eth0: {}
  vlans:
    vlan7:
      id: 7
      link: eth0
      addresses:
        - 198.51.100.20/25
      nameservers:
        addresses: [198.51.100.53, 198.51.100.54]
        search: [example.com]
# hcimig, old network:       routes:
# hcimig, old network:         - to: 172.16.0.0/12
# hcimig, old network:           via: 192.0.2.254
# hcimig, old network:         - to: 172.31.0.0/16
# hcimig, old network:           via: 192.0.2.253
X
is "$(sed -n 's/ *gateway4: //p' "$R/etc/netplan/90-more.yaml")" "198.51.100.1" "a gateway in another file for the same card"
is "$(plan np4 vlan7)" "Address=198.51.100.20/25 Gateway=198.51.100.1 DNS=198.51.100.53 DNS=198.51.100.54" "netplan reads both so"
sys np5
f etc/netplan/x.yaml <<'X'
network:
  ethernets:
    eth0:
      addresses: [192.0.2.10/24]
X
go dns=198.51.100.53
is "$(plan np5 eth0)" "Address=198.51.100.20/25 Gateway=198.51.100.1 DNS=198.51.100.53" "a gateway and name servers where the source had none"

sys np6
f etc/netplan/90-NM-0a0a0a0a-1111-2222-3333-444444444444.yaml <<'X'
network:
  version: 2
  ethernets:
    NM-0a0a0a0a-1111-2222-3333-444444444444:
      renderer: NetworkManager
      match:
        name: "ens160"
      addresses:
      - "192.0.2.10/24"
      nameservers:
        addresses:
        - 192.0.2.53
      networkmanager:
        uuid: "0a0a0a0a-1111-2222-3333-444444444444"
        name: "Wired"
        passthrough:
          ipv4.address1: "192.0.2.10/24,192.0.2.1"
          ipv4.method: "manual"
X
go
now etc/netplan/90-NM-0a0a0a0a-1111-2222-3333-444444444444.yaml "netplan as NetworkManager writes it: its gateway stands in NetworkManager's own words, and nowhere else" <<'X'
network:
  version: 2
  ethernets:
    NM-0a0a0a0a-1111-2222-3333-444444444444:
      renderer: NetworkManager
      match:
        name: "ens160"
      addresses:
      - "198.51.100.20/25"
      nameservers:
        addresses:
        - 192.0.2.53
      networkmanager:
        uuid: "0a0a0a0a-1111-2222-3333-444444444444"
        name: "Wired"
        passthrough:
          ipv4.address1: "198.51.100.20/25,198.51.100.1"
          ipv4.method: "manual"
X
sys np7
f etc/netplan/x.yaml <<'X'
network:
  ethernets:
    eth0:
      addresses: [192.0.2.10/32]
      routes:
      - to: default
        via: 203.0.113.9
        on-link: true
      nameservers:
        addresses:
        - 192.0.2.53
        - 192.0.2.54
X
go dns="198.51.100.53 198.51.100.54 198.51.100.55"
is "$(plan np7 eth0)" "Address=198.51.100.20/25 DNS=198.51.100.53 DNS=198.51.100.54 DNS=198.51.100.55 Destination=0.0.0.0/0 Gateway=198.51.100.1" "a default route through a router beside its network; three name servers in the place of two"

# ---- NetworkManager's own files
sys nm9
f etc/NetworkManager/system-connections/ens192.nmconnection <<'X'
[connection]
id=ens192
uuid=0a0a0a0a-1111-2222-3333-444444444444
type=ethernet
interface-name=ens192

[ipv4]
address1=192.0.2.10/24,192.0.2.1
address2=192.0.2.11/24
dns=192.0.2.53;192.0.2.54;
dns-search=example.com;
method=manual
route1=10.0.0.0/8,192.0.2.1,50
route2=172.16.0.0/12,192.0.2.254
route2_options=onlink=true
routing-rule1=priority 5 from 192.0.2.10/32 table 100

[ipv6]
address1=2001:db8::10/64
method=manual
X
chmod 600 "$R/etc/NetworkManager/system-connections/ens192.nmconnection"; was=$(meta etc/NetworkManager/system-connections/ens192.nmconnection)
keep; go dns="198.51.100.53 198.51.100.54"
now etc/NetworkManager/system-connections/ens192.nmconnection "NetworkManager, as Red Hat 9 has it" <<'X'
[connection]
id=ens192
uuid=0a0a0a0a-1111-2222-3333-444444444444
type=ethernet
interface-name=ens192

[ipv4]
address1=198.51.100.20/25,198.51.100.1
# hcimig, old network: address2=192.0.2.11/24
dns=198.51.100.53;198.51.100.54;
dns-search=example.com;
method=manual
route1=10.0.0.0/8,198.51.100.1,50
# hcimig, old network: route2=172.16.0.0/12,192.0.2.254
# hcimig, old network: route2_options=onlink=true
routing-rule1=priority 5 from 198.51.100.20/32 table 100

[ipv6]
address1=2001:db8::10/64
method=manual
X
is "$(meta etc/NetworkManager/system-connections/ens192.nmconnection)" "$was" "readable by root only, as before (NetworkManager passes over others)"
has 'not on the new VM: address 192.0.2.11, route 172.16.0.0/12 via 192.0.2.254. Set' "what goes is named"
again "NetworkManager"
sys nm6
f "etc/NetworkManager/system-connections/Wired connection 1" <<'X'
[ipv4]
method=manual
addresses1=192.0.2.10;24;192.0.2.1;
routes1=10.0.0.0;8;192.0.2.1;0;
X
go
now "etc/NetworkManager/system-connections/Wired connection 1" "its old form, in a file with spaces in its name" <<'X'
[ipv4]
method=manual
addresses1=198.51.100.20;25;198.51.100.1;
routes1=10.0.0.0;8;198.51.100.1;0;
X
sys nm7
f etc/NetworkManager/system-connections/a.nmconnection <<'X'
[ipv4]
address1=192.0.2.10/24
gateway=192.0.2.1
method=manual
X
go gw=; is "$(tail -n 3 "$R/etc/NetworkManager/system-connections/a.nmconnection" | head -n 2 | tr '\n' ' ')" "address1=198.51.100.20/25 # hcimig, old network: gateway=192.0.2.1 " "no gateway given: the old one goes"
has 'not on the new VM: route default via 192.0.2.1. Set' "and is named"
sys nm7c; f etc/NetworkManager/system-connections/a.nmconnection <<<$'[vpn]\ngateway=203.0.113.9\n[ipv4]\naddress1=192.0.2.10/24,192.0.2.1\nmethod=manual'
go; is "$(paste -sd ' ' "$R/etc/NetworkManager/system-connections/a.nmconnection")" "[vpn] gateway=203.0.113.9 [ipv4] address1=198.51.100.20/25,198.51.100.1 method=manual" "a gateway in another section is no router of the card"

sys nm7b; f etc/NetworkManager/system-connections/a.nmconnection <<<$'[ipv4]\naddress1=192.0.2.10/24,192.0.2.1\nmethod=manual'
go gw=; is "$(sed -n 2p "$R/etc/NetworkManager/system-connections/a.nmconnection")" "address1=198.51.100.20/25" "nor behind the address"
has 'not on the new VM: route default via 192.0.2.1. Set' "and that one is named"

# ---- systemd-networkd
sys nd
f etc/systemd/network/10-eth0.network <<'X'
[Match]
Name=eth0

[Network]
Address=192.0.2.10/24
Address=192.0.2.11/24
Gateway=192.0.2.1
DNS=192.0.2.53
DNS=192.0.2.54

[Address]
Address=192.0.2.12/24
Label=eth0:1

[Route]
Destination=10.0.0.0/8
Gateway=192.0.2.1

[Route]
Gateway=192.0.2.254
Destination=172.16.0.0/12

[RoutingPolicyRule]
From=192.0.2.10
Table=100
X
keep; go dns="198.51.100.53 198.51.100.54"
now etc/systemd/network/10-eth0.network "systemd-networkd" <<'X'
[Match]
Name=eth0

[Network]
Address=198.51.100.20/25
# hcimig, old network: Address=192.0.2.11/24
Gateway=198.51.100.1
DNS=198.51.100.53
DNS=198.51.100.54

# hcimig, old network: [Address]
# hcimig, old network: Address=192.0.2.12/24
# hcimig, old network: Label=eth0:1

[Route]
Destination=10.0.0.0/8
Gateway=198.51.100.1

# hcimig, old network: [Route]
# hcimig, old network: Gateway=192.0.2.254
# hcimig, old network: Destination=172.16.0.0/12

[RoutingPolicyRule]
From=198.51.100.20
Table=100
X
again "systemd-networkd"
sys nd2
f etc/systemd/network/10-eth0.network <<'X'
[Match]
Name=eth0
[Network]
LinkLocalAddressing=no
[Address]
Address=192.0.2.10/24
Broadcast=192.0.2.255
X
go dns=198.51.100.53
now etc/systemd/network/10-eth0.network "the address in a section of its own" <<'X'
[Match]
Name=eth0
[Network]
Gateway=198.51.100.1
DNS=198.51.100.53
LinkLocalAddressing=no
[Address]
Address=198.51.100.20/25
Broadcast=198.51.100.127
X

sys nd3
f etc/systemd/network/10-eth0.network <<<$'[Match]\nName=eth0\n[Network]\nAddress=192.0.2.10/24'
f etc/systemd/network/10-eth0.network.d/gw.conf <<<$'[Network]\nGateway=192.0.2.1'
f etc/systemd/network/20-eth1.network <<<$'[Match]\nName=eth1\n[Network]\nAddress=10.20.0.5/24'
f etc/systemd/network/20-eth1.network.d/dns.conf <<<$'[Network]\nDNS=192.0.2.10'
go; is "$(cat "$R"/etc/systemd/network/*.d/*.conf | paste -sd ' ' -)" "[Network] Gateway=198.51.100.1 [Network] DNS=192.0.2.10" "what is added to its file goes with it, what is added to another card's stays"

# ---- the same network, only another address: that is all that changes. A further
# address, a route through another router and IPv6 are as right as before.
for n in rh5 rh7 suse11 deb6 np2 np3 nm9 nd; do
  sys "$n"; rm -rf "$R"; cp -a "$T/keep-$n" "$R"
  go ip=192.0.2.30 cidr=192.0.2.0/24 gw=192.0.2.1; w=""
  while IFS= read -r c; do
    case "$n:$c" in rh7:*ens224*|*/resolv.conf|*/sysconfig/network/config) cmp -s "$T/keep-$n/$c" "$R/$c" || w="$w $c" ;;
    *) diff <(sed -E ':a; s/(^|[^0-9.])192\.0\.2\.10([^0-9]|$)/\1192.0.2.30\2/; ta' "$T/keep-$n/$c") "$R/$c" >/dev/null || w="$w $c" ;; esac
  done < <(la_names "$T/keep-$n")
  is "$w/$WARNINGS" "/0" "the same network ($n): only the address is another one, and nothing is named"
  is "$(la_names "$R" | wc -l)" "$(la_names "$T/keep-$n" | wc -l)" "the same network ($n): no file is set aside, none is added"
done
sys same2; f $N/ifcfg-eth0 <<<$'IPADDR=192.0.2.10\nPREFIX=24\nGATEWAY=192.0.2.1'; f $N/route-eth0 <<<'10.0.0.0/8 via 192.0.2.1'
go ip=192.0.2.30 cidr=192.0.2.0/24 gw=; is "$(cat "$R/$N/ifcfg-eth0" "$R/$N/route-eth0" | paste -sd ' ' -)/$WARNINGS" "IPADDR=192.0.2.30 PREFIX=24 GATEWAY=192.0.2.1 10.0.0.0/8 via 192.0.2.1/0" "the same network, no gateway given: it keeps its own"
sed -i 's/^IPADDR=.*/IPADDR=192.0.2.10/' "$R/$N/ifcfg-eth0"
go ip=192.0.2.30 cidr=192.0.2.0/24 gw=192.0.2.254; is "$(cat "$R/$N/ifcfg-eth0" "$R/$N/route-eth0" | paste -sd ' ' -)" "IPADDR=192.0.2.30 PREFIX=24 GATEWAY=192.0.2.254 10.0.0.0/8 via 192.0.2.1" "another gateway: only the default route goes through it"

sys same3; f $N/ifcfg-eth0 <<<$'IPADDR=192.0.2.10\nPREFIX=24\nIPADDR1=172.16.0.5\nPREFIX1=16'
go ip=192.0.2.30 cidr=192.0.2.0/24 gw=; is "$(paste -sd ' ' "$R/$N/ifcfg-eth0")/$WARNINGS" "IPADDR=192.0.2.30 PREFIX=24 IPADDR1=172.16.0.5 PREFIX1=16/0" "the same network: its address in another network stays"

# ---- one of the card's own addresses stays (a tenant's subnet of SCP takes one per card): no
# other makes room for it, and nothing is there twice
for n in "agent was=192.0.2.10\ 192.0.2.11\ 192.0.2.13" "outside was="; do
  sys "own-${n%% *}"; f etc/network/interfaces <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.10/24
	gateway 192.0.2.1
	up ip addr add 192.0.2.13/24 dev eth0

auto eth0:1
iface eth0:1 inet static
	address 192.0.2.11/24
X
  echo '{"machine":{"nics":[{"seen":["192.0.2.10","192.0.2.11","192.0.2.13"]}]},"options":{}}' > "$JOB"
  f etc/shop/pub.conf <<<'listen 192.0.2.13:443'; a=$(sum); eval "go ip=192.0.2.11 cidr=192.0.2.0/24 gw=192.0.2.1 ${n#* }"
  is "$(sum)/$WARNINGS" "$a/0" "one of its own addresses, source ${n%% *}: its settings stay as they are"
  has 'RESULT new-addrs=192.0.2.11=192.0.2.11' "and the manager is told that it is set"
  has 'RESULT addrs=192.0.2.10 192.0.2.11' "with the others"
  has 'written in: nothing, it was there already' "and that nothing was written"
  lacks 'old-addr-in=' "nor is a file listed for an address that stays"
done
echo '{"machine":{},"options":{}}' > "$JOB"

# ---- a further address of the card is chosen, and its first is of another network: the chosen
# one takes the place of the first, with the new router, and is not there twice
mixed() { go ip=192.0.2.10 cidr=192.0.2.0/24 gw=192.0.2.1 "was=203.0.113.5 192.0.2.10" "$@"; } # [KEY=VALUE...]
said() { # WHAT: what the record says of it, and that a second run changes nothing and says the same
  local a; has 'RESULT new-addrs=203.0.113.5=192.0.2.10' "$1: the manager is told what became what"
  has 'not on the new VM: route ' "$1: the route through the old network is named"; lacks 'address 192.0.2.10. Set' "$1: and the chosen address is not"
  a=$(sum); run; is "$(sum)" "$a" "$1: a second run changes nothing"; has 'RESULT new-addrs=203.0.113.5=192.0.2.10' "$1: and says the same"
}
sys own2-if; f etc/network/interfaces <<'X'
auto eth0
iface eth0 inet static
	address 203.0.113.5/24
	gateway 203.0.113.1
	up ip route add 172.16.0.0/12 via 203.0.113.254

auto eth0:1
iface eth0:1 inet static
	address 192.0.2.10/24
X
mixed; now etc/network/interfaces "interfaces, a further address chosen, the first of another network" <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.10/24
	gateway 192.0.2.1
# hcimig, old network: 	up ip route add 172.16.0.0/12 via 203.0.113.254

auto eth0:1
iface eth0:1 inet manual
# hcimig, old network: 	address 192.0.2.10/24
X
is "$(own eth0)" "address: 192.0.2.10 gateway: 192.0.2.1 broadcast: 192.0.2.255 netmask: 255.255.255.0 " "interfaces: ifupdown reads it so"
said interfaces
sys own2-up; f etc/network/interfaces <<'X'
auto eth0
iface eth0 inet static
	address 203.0.113.5/24
	gateway 203.0.113.1
	up ip addr add 192.0.2.10/24 dev eth0
X
mixed; now etc/network/interfaces "interfaces, the further address is in an \"up\" line" <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.10/24
	gateway 192.0.2.1
# hcimig, old network: 	up ip addr add 192.0.2.10/24 dev eth0
X
sys own2-rh; f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
DEVICE=eth0
BOOTPROTO=none
IPADDR0=203.0.113.5
PREFIX0=24
GATEWAY0=203.0.113.1
IPADDR1=192.0.2.10
PREFIX1=24
X
f etc/sysconfig/network-scripts/route-eth0 <<<'172.16.0.0/12 via 203.0.113.254 dev eth0'
mixed; now etc/sysconfig/network-scripts/ifcfg-eth0 "ifcfg, a further address chosen, the first of another network" <<'X'
DEVICE=eth0
BOOTPROTO=none
IPADDR0=192.0.2.10
PREFIX0=24
GATEWAY0=192.0.2.1
# hcimig, old network: IPADDR1=192.0.2.10
# hcimig, old network: PREFIX1=24
X
said ifcfg
sys own2-al; f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
DEVICE=eth0
IPADDR=203.0.113.5
NETMASK=255.255.255.0
GATEWAY=203.0.113.1
X
f etc/sysconfig/network-scripts/ifcfg-eth0:1 <<<$'DEVICE=eth0:1\nIPADDR=192.0.2.10\nNETMASK=255.255.255.0'
mixed; now etc/sysconfig/network-scripts/ifcfg-eth0 "ifcfg, the further address has a file of its own" <<'X'
DEVICE=eth0
IPADDR=192.0.2.10
NETMASK=255.255.255.0
GATEWAY=192.0.2.1
X
is "$(cd "$R/etc/sysconfig/network-scripts" && echo ifcfg-*)/$WARNINGS" "ifcfg-eth0 ifcfg-eth0:1.hcimig.bak/0" "that file is set aside, and nothing is said to be missing"
sys own2-np; f etc/netplan/50.yaml <<'X'
network:
  version: 2
  ethernets:
    ens192:
      addresses: [203.0.113.5/24, 192.0.2.10/24]
      routes:
        - to: default
          via: 203.0.113.1
        - to: 172.16.0.0/12
          via: 203.0.113.254
X
chmod 600 "$R/etc/netplan/50.yaml"
mixed; now etc/netplan/50.yaml "netplan, a further address chosen, the first of another network" <<'X'
network:
  version: 2
  ethernets:
    ens192:
      addresses: [192.0.2.10/24]
      routes:
        - to: default
          via: 192.0.2.1
# hcimig, old network:         - to: 172.16.0.0/12
# hcimig, old network:           via: 203.0.113.254
X
said netplan
sys own2-nl; f etc/netplan/50.yaml <<'X'
network:
  version: 2
  ethernets:
    ens192:
      addresses:
        - 203.0.113.5/24
        - 192.0.2.10/24
      gateway4: 203.0.113.1
X
chmod 600 "$R/etc/netplan/50.yaml"
mixed; now etc/netplan/50.yaml "netplan, the same as a list" <<'X'
network:
  version: 2
  ethernets:
    ens192:
      addresses:
        - 192.0.2.10/24
# hcimig, old network:         - 192.0.2.10/24
      gateway4: 192.0.2.1
X
NM=etc/NetworkManager/system-connections/ens192.nmconnection
sys own2-nm; f $NM <<'X'
[connection]
id=ens192
interface-name=ens192

[ipv4]
method=manual
address1=203.0.113.5/24,203.0.113.1
address2=192.0.2.10/24
route1=172.16.0.0/12,203.0.113.254
X
mixed; now $NM "NetworkManager, a further address chosen, the first of another network" <<'X'
[connection]
id=ens192
interface-name=ens192

[ipv4]
method=manual
address1=192.0.2.10/24,192.0.2.1
# hcimig, old network: address2=192.0.2.10/24
# hcimig, old network: route1=172.16.0.0/12,203.0.113.254
X
said NetworkManager
sys own2-nd; f etc/systemd/network/10.network <<'X'
[Match]
Name=ens192

[Network]
Address=203.0.113.5/24
Address=192.0.2.10/24
Gateway=203.0.113.1

[Route]
Destination=172.16.0.0/12
Gateway=203.0.113.254
X
mixed; now etc/systemd/network/10.network "networkd, a further address chosen, the first of another network" <<'X'
[Match]
Name=ens192

[Network]
Address=192.0.2.10/24
# hcimig, old network: Address=192.0.2.10/24
Gateway=192.0.2.1

# hcimig, old network: [Route]
# hcimig, old network: Destination=172.16.0.0/12
# hcimig, old network: Gateway=203.0.113.254
X
said networkd

# ---- a tenant's subnet of SCP: the chosen address is the card's only one, though its others lie
# in that subnet, too. (The system would speak from its first, which SCP does not know there.)
ten() { f etc/shop/pub.conf <<<'listen 192.0.2.13:443'; go ip=192.0.2.11 cidr=192.0.2.0/24 gw=192.0.2.1 tenant=true "was=192.0.2.10 192.0.2.11 192.0.2.13 203.0.113.5"; }
sys ten-if; f etc/network/interfaces <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.10/24
	gateway 192.0.2.1
	up ip addr add 192.0.2.13/24 dev eth0

auto eth0:1
iface eth0:1 inet static
	address 192.0.2.11/24

auto eth0:2
iface eth0:2 inet static
	address 203.0.113.5/24
X
ten; now etc/network/interfaces "a tenant's subnet, interfaces: the chosen address is the only one" <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.11/24
	gateway 192.0.2.1
# hcimig, old network: 	up ip addr add 192.0.2.13/24 dev eth0

auto eth0:1
iface eth0:1 inet manual
# hcimig, old network: 	address 192.0.2.11/24

auto eth0:2
iface eth0:2 inet manual
# hcimig, old network: 	address 203.0.113.5/24
X
has 'RESULT new-addrs=192.0.2.10=192.0.2.11' "the manager is told"; has 'not on the new VM: address 192.0.2.13, address 203.0.113.5. Set there' "and what goes is named"
has 'RESULT addrs=192.0.2.11' "one address is looked for before the start"; lacks 'RESULT addrs=192.0.2.11 ' "and no other"
has 'RESULT old-addr-in=/etc/shop/pub.conf' "a file that names one that is gone is listed"
run; has 'RESULT new-addrs=192.0.2.10=192.0.2.11' "a second run says the same"; has 'RESULT old-addr-in=/etc/shop/pub.conf' "and lists that file"
sys ten-np; f etc/netplan/50.yaml <<'X'
network:
  version: 2
  ethernets:
    ens192:
      addresses: [192.0.2.10/24, 192.0.2.11/24, 192.0.2.13/24]
      gateway4: 192.0.2.1
X
chmod 600 "$R/etc/netplan/50.yaml"; ten
has 'RESULT addrs=192.0.2.11' "a tenant's subnet, netplan: the only one"; is "$(grep -c '192.0.2.1[03]' "$R/etc/netplan/50.yaml")" 0 "netplan: the others are gone"
sys ten-al; f etc/sysconfig/network-scripts/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nNETMASK=255.255.255.0\nGATEWAY=192.0.2.1'
f etc/sysconfig/network-scripts/ifcfg-eth0:1 <<<$'DEVICE=eth0:1\nIPADDR=192.0.2.11\nNETMASK=255.255.255.0'; f etc/sysconfig/network-scripts/ifcfg-eth0:2 <<<$'DEVICE=eth0:2\nIPADDR=192.0.2.13\nNETMASK=255.255.255.0'
ten; is "$(cd "$R/etc/sysconfig/network-scripts" && echo ifcfg-*)" "ifcfg-eth0 ifcfg-eth0:1.hcimig.bak ifcfg-eth0:2.hcimig.bak" "a tenant's subnet, ifcfg: files of further addresses are set aside"
is "$(grep IPADDR "$R/etc/sysconfig/network-scripts/ifcfg-eth0")" "IPADDR=192.0.2.11" "and the card has the chosen one"

# ---- the same network, one of its own chosen with another router: that stands with the first
# address, and none of them makes room
sys own3-if; f etc/network/interfaces <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.10/24
	gateway 192.0.2.1

auto eth0:1
iface eth0:1 inet static
	address 192.0.2.11/24
X
go ip=192.0.2.11 cidr=192.0.2.0/24 gw=192.0.2.254 "was=192.0.2.10 192.0.2.11"
now etc/network/interfaces "the same network, a further address chosen, another router: interfaces" <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.10/24
	gateway 192.0.2.254

auto eth0:1
iface eth0:1 inet static
	address 192.0.2.11/24
X
has 'RESULT new-addrs=192.0.2.11=192.0.2.11' "and said"
sys own3-nm; f $NM <<<$'[ipv4]\nmethod=manual\naddress1=192.0.2.10/24,192.0.2.1\naddress2=192.0.2.11/24,192.0.2.1'
go ip=192.0.2.11 cidr=192.0.2.0/24 gw=192.0.2.254 "was=192.0.2.10 192.0.2.11"
now $NM "NetworkManager" <<<$'[ipv4]\nmethod=manual\naddress1=192.0.2.10/24,192.0.2.254\naddress2=192.0.2.11/24,192.0.2.254'
sys own3-al; f etc/sysconfig/network-scripts/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nNETMASK=255.255.255.0\nGATEWAY=192.0.2.1'
f etc/sysconfig/network-scripts/ifcfg-eth0:1 <<<$'DEVICE=eth0:1\nIPADDR=192.0.2.11\nNETMASK=255.255.255.0'
go ip=192.0.2.11 cidr=192.0.2.0/24 gw=192.0.2.254 "was=192.0.2.10 192.0.2.11"
is "$(cat "$R"/etc/sysconfig/network-scripts/ifcfg-* | grep 'IPADDR\|GATEWAY' | paste -sd ' ' -)" "IPADDR=192.0.2.10 GATEWAY=192.0.2.254 IPADDR=192.0.2.11" "ifcfg with a file for each"

# ---- what goes with a further address that is not on the new VM: the default route can stand
# with it, and a route can go through a router of its network
gwfar() { sys "$1"; f etc/network/interfaces <<<$'auto eth0\niface eth0 inet static\n\taddress 203.0.113.5/24\n\nauto eth0:1\niface eth0:1 inet static\n\taddress 192.0.2.10/24\n\tgateway 192.0.2.1'; }
gwfar far-if; go "was=203.0.113.5 192.0.2.10"
now etc/network/interfaces "interfaces: the gateway stood with the second address, the new one stands with the new" <<<$'auto eth0\niface eth0 inet static\n\taddress 198.51.100.20/25\n\tgateway 198.51.100.1\n\nauto eth0:1\niface eth0:1 inet manual\n# hcimig, old network: \taddress 192.0.2.10/24\n# hcimig, old network: \tgateway 192.0.2.1'
gwfar far-own; mixed; is "$(own eth0)" "address: 192.0.2.10 gateway: 192.0.2.1 broadcast: 192.0.2.255 netmask: 255.255.255.0 " "interfaces: the second is chosen, and has its gateway"
gwfar far-none; go gw= "was=203.0.113.5 192.0.2.10"; has 'address 192.0.2.10, route default via 192.0.2.1. Set there' "no gateway is given: that the old one is gone is named"
gwfar far-same; go ip=203.0.113.9 cidr=203.0.113.0/24 gw=203.0.113.1 "was=203.0.113.5 192.0.2.10"
is "$(grep -c "^.gateway 203.0.113.1$" "$R/etc/network/interfaces")$(grep -c gateway "$R/etc/network/interfaces")" 11 "interfaces: the second address stays, and there is one gateway, the new one"
gwnm() { sys "$1"; f $NM <<<$'[ipv4]\nmethod=manual\naddress1=203.0.113.5/24\naddress2=192.0.2.10/24,192.0.2.1'; }
gwnm far-nm; go "was=203.0.113.5 192.0.2.10"; is "$(grep ^address "$R/$NM")" "address1=198.51.100.20/25,198.51.100.1" "NetworkManager: the same"
gwnm far-nmown; mixed; is "$(grep ^address "$R/$NM")" "address1=192.0.2.10/24,192.0.2.1" "NetworkManager: the second is chosen"
gwnm far-nmnone; go gw= "was=203.0.113.5 192.0.2.10"; has 'address 192.0.2.10, route default via 192.0.2.1. Set there' "NetworkManager: no gateway is given"
# The route: the job says how long the second network is, where the file does not.
echo '{"machine":{"nics":[{"addrs":["203.0.113.5/24","10.20.0.5/16"]}]},"options":{}}' > "$JOB"
far() { # FILE WHAT: the route through 10.20.9.1 is gone and named, the one of another card stays
  go "was=203.0.113.5 10.20.0.5"; has 'route 172.16.0.0/12 via 10.20.9.1' "$2: the route through the second network is named"
  is "$(grep -v '^#' "$R/$1" | grep -c '10[.]20[.]')" 0 "$2: nothing of that network is set"; is "$(grep -v '^#' "$R/$1" | grep -c '10[.]99[.]0[.]1')" "${3:-1}" "$2: a route that is not of this card's networks stays"
}
sys far-np; f etc/netplan/50.yaml <<<$'network:\n  version: 2\n  ethernets:\n    ens192:\n      addresses: [203.0.113.5/24, 10.20.0.5/16]\n      gateway4: 203.0.113.1\n      routes:\n        - to: 172.16.0.0/12\n          via: 10.20.9.1\n        - to: 10.88.0.0/16\n          via: 10.99.0.1\n          on-link: true'
chmod 600 "$R/etc/netplan/50.yaml"; far etc/netplan/50.yaml netplan
sys far-nd; f etc/systemd/network/10.network <<<$'[Match]\nName=ens192\n\n[Network]\nAddress=203.0.113.5/24\nAddress=10.20.0.5/16\nGateway=203.0.113.1\n\n[Route]\nDestination=172.16.0.0/12\nGateway=10.20.9.1\n\n[Route]\nDestination=10.88.0.0/16\nGateway=10.99.0.1\nGatewayOnLink=yes'
far etc/systemd/network/10.network networkd
sys far-nr; f $NM <<<$'[ipv4]\nmethod=manual\naddress1=203.0.113.5/24,203.0.113.1\naddress2=10.20.0.5/16\nroute1=172.16.0.0/12,10.20.9.1\nroute2=10.88.0.0/16,10.99.0.1'
far $NM NetworkManager
sys far-ir; f etc/network/interfaces <<<$'auto eth0\niface eth0 inet static\n\taddress 203.0.113.5/24\n\tgateway 203.0.113.1\n\tup ip addr add 10.20.0.5/16 dev eth0\n\tup ip route add 172.16.0.0/12 via 10.20.9.1\n\tup ip route add 10.88.0.0/16 via 10.99.0.1 onlink'
go "was=203.0.113.5 10.20.0.5"; is "$(grep -v '^#' "$R/etc/network/interfaces" | grep -c '10[.]20[.]')/$(grep -c '^.up.*10[.]99' "$R/etc/network/interfaces")" 0/1 "interfaces: the second address and its route in \"up\" lines go, the other stays"
has 'address 10.20.0.5, route up ip route add 172.16.0.0/12 via 10.20.9.1. Set there' "interfaces: both are named"
sys far-rh; f etc/sysconfig/network-scripts/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=203.0.113.5\nPREFIX=24\nIPADDR1=10.20.0.5\nPREFIX1=16'
f etc/sysconfig/network-scripts/route-eth0 <<<$'172.16.0.0/12 via 10.20.9.1 dev eth0\n10.88.0.0/16 via 10.99.0.1 dev eth0 onlink'; f etc/sysconfig/network <<<$'NETWORKING=yes\nGATEWAY=10.20.0.1'
far etc/sysconfig/network-scripts/route-eth0 ifcfg
is "$(grep ^GATEWAY "$R/etc/sysconfig/network")" "GATEWAY=198.51.100.1" "ifcfg: the default route was in the second network, too"
# Where the network stays the same the second address stays, and so does its route.
sys far-stay; f etc/sysconfig/network-scripts/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=203.0.113.5\nPREFIX=24\nIPADDR1=10.20.0.5\nPREFIX1=16'
f etc/sysconfig/network-scripts/route-eth0 <<<'172.16.0.0/12 via 10.20.9.1 dev eth0'
go ip=203.0.113.9 cidr=203.0.113.0/24 gw=203.0.113.1 "was=203.0.113.5 10.20.0.5"
is "$(cat "$R/etc/sysconfig/network-scripts/route-eth0")/$WARNINGS" "172.16.0.0/12 via 10.20.9.1 dev eth0/0" "the same network: the route through the second one stays"
echo '{"machine":{},"options":{}}' > "$JOB"

# ---- a VLAN on the same card is a network of its own: its address stays, and is not named
sys vlan; f etc/network/interfaces <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.10/24
	gateway 192.0.2.1

auto eth0:1
iface eth0:1 inet static
	address 192.0.2.11/24

auto eth0.20
iface eth0.20 inet static
	address 203.0.113.1/24
X
f etc/shop/pub.conf <<<'listen 192.0.2.11:443'; f etc/shop/guests.conf <<<'listen 203.0.113.1:80'
go
now etc/network/interfaces "the card's own address is another one, the VLAN's stays" <<'X'
auto eth0
iface eth0 inet static
	address 198.51.100.20/25
	gateway 198.51.100.1

auto eth0:1
iface eth0:1 inet manual
# hcimig, old network: 	address 192.0.2.11/24

auto eth0.20
iface eth0.20 inet static
	address 203.0.113.1/24
X
has 'not on the new VM: address 192.0.2.11. Set there' "what goes is named, and the VLAN is not"
has 'RESULT old-addr-in=/etc/shop/pub.conf' "a program's file that names a further address that is gone is listed, too"

# ---- two cards, both with another address; one with an address, one as on the source
two() { sys two; f etc/netplan/a.yaml <<'X'
network:
  ethernets:
    ens160:
      addresses: [192.0.2.10/24]
      gateway4: 192.0.2.1
    ens192:
      addresses: [10.20.0.5/24]
      routes:
        - to: 10.0.0.0/8
          via: 10.20.0.1
X
}
C1='{"set":true,"ip":"198.51.100.20","cidr":"198.51.100.0/25","gw":"198.51.100.1","was":"192.0.2.10"}'
two; OPT=([card_addrs]="[$C1,{\"set\":true,\"ip\":\"203.0.113.5\",\"cidr\":\"203.0.113.0/24\",\"gw\":\"203.0.113.1\",\"was\":\"10.20.0.5\"}]"); run
is "$(plan two ens160)/$(plan two ens192)" "Address=198.51.100.20/25 Gateway=198.51.100.1/Address=203.0.113.5/24 Destination=10.0.0.0/8 Gateway=203.0.113.1" "two cards, each with its own; the gateway of the second takes its routes and becomes no second default route"
has 'RESULT new-addrs=192.0.2.10=198.51.100.20 10.20.0.5=203.0.113.5' "both are said"
two; OPT=([card_addrs]="[{},{\"set\":true,\"ip\":\"203.0.113.5\",\"cidr\":\"203.0.113.0/24\",\"was\":\"10.20.0.5\"}]"); run
is "$(plan two ens160)/$(plan two ens192)" "Address=192.0.2.10/24 Gateway=192.0.2.1/Address=203.0.113.5/24" "only the second"
two; before=$(sum); OPT=([card_addrs]="[$C1,{\"cidr\":\"203.0.113.0/24\",\"dhcp\":true}]"); run
is "$(plan two ens160)" "Address=198.51.100.20/25 Gateway=198.51.100.1" "a card that nobody gave an address is not touched"

# ---- one card with two addresses, in all six forms
FORMS="ifcfg ifup suse netplan nm networkd"
defs() { # the default routes in the system's files
  grep -rhvE '^[[:space:]]*#' "$R/etc" | grep -iE 'gateway|default|via:|address[0-9]=.*,' | grep -oE '[0-9]+([.][0-9]+){3}$|via:? [0-9.]+|default [0-9.]+' | grep -oE '[0-9.]{7,}' | paste -sd ' ' -
}
pair() { # FORM ADDRESS1 ADDRESS2 ROUTER: the router with the address in whose network it is
  local a=$2 b=$3 g=$4 g1="" g2=""; sys "pair-$1"
  if [ "${g%.*}" = "${b%.*}" ] && [ "${a%.*}" != "${b%.*}" ]; then g2=$g; else g1=$g; fi
  case $1 in
    ifcfg) f etc/sysconfig/network-scripts/ifcfg-eth0 <<<$'DEVICE=eth0\nONBOOT=yes\n'"IPADDR=$a"$'\nPREFIX=24\n'"IPADDR1=$b"$'\nPREFIX1=24'; f etc/sysconfig/network <<<$'NETWORKING=yes\n'"GATEWAY=$g" ;;
    ifup) f etc/network/interfaces <<<$'auto eth0\niface eth0 inet static\n'"	address $a/24"$'\n'"${g1:+	gateway $g1}"$'\n\niface eth0 inet static\n'"	address $b/24"$'\n'"${g2:+	gateway $g2}" ;;
    suse) f etc/sysconfig/network/ifcfg-eth0 <<<"IPADDR='$a/24'"$'\n'"IPADDR_1='$b/24'"$'\nLABEL_1=\'1\''; f etc/sysconfig/network/routes <<<"default $g - -" ;;
    netplan) f etc/netplan/a.yaml <<<$'network:\n  ethernets:\n    eth0:\n'"      addresses: [$a/24, $b/24]"$'\n'"      gateway4: $g" ;;
    nm) f etc/NetworkManager/system-connections/a <<<$'[ipv4]\nmethod=manual\n'"address1=$a/24${g1:+,$g1}"$'\n'"address2=$b/24${g2:+,$g2}" ;;
    networkd) f etc/systemd/network/a.network <<<$'[Match]\nName=eth0\n[Network]\n'"Address=$a/24"$'\n'"Address=$b/24"$'\n'"Gateway=$g" ;;
  esac
}
pairs() { # WHAT WANT(addresses|router) ADDRESS1 ADDRESS2 ROUTER NEW ITS-ROUTER [MORE]: NEW is chosen; WANT is there after it, and after a second run
  local n x y; echo '{"machine":{},"options":{}}' > "$JOB"
  for n in $FORMS; do
    pair "$n" "$3" "$4" "$5"
    OPT=([card_addrs]="[{\"set\":true,\"ip\":\"$6\",\"cidr\":\"${6%.*}.0/24\",\"gw\":\"$7\",\"was\":\"$3 $4\"${8:-}}]"); run
    x="$(grep -o 'RESULT addrs=.*' "$T/log" | cut -d= -f2)|$(defs)"; y=$(sum; grep 'RESULT new-addrs' "$T/log"); run
    [ "$x" = "$2" ] || { fail "$1, $n (got: $x, want: $2)"; continue; }
    [ "$(sum; grep 'RESULT new-addrs' "$T/log")" = "$y" ] || { fail "$1, $n: a second run changes it: $(grep -o 'RESULT .*' "$T/log" | paste -sd ' ' -)"; continue; }
    ok "$1, $n; the same after a second run"
  done
}
TEN=',"tenant":true'
pairs "another address in the same network: the further one stays" "192.0.2.20 192.0.2.11|192.0.2.254" 192.0.2.10 192.0.2.11 192.0.2.1 192.0.2.20 192.0.2.254
pairs "another network: the further one there stays" "198.51.100.20 198.51.100.11|198.51.100.1" 192.0.2.10 198.51.100.11 192.0.2.1 198.51.100.20 198.51.100.1
pairs "its own first address with another router" "192.0.2.10 192.0.2.11|192.0.2.254" 192.0.2.10 192.0.2.11 192.0.2.1 192.0.2.10 192.0.2.254
pairs "its own second address, the same network: both stay" "192.0.2.10 192.0.2.11|192.0.2.254" 192.0.2.10 192.0.2.11 192.0.2.1 192.0.2.11 192.0.2.254
pairs "its own second address, in another network" "203.0.113.5|203.0.113.1" 192.0.2.10 203.0.113.5 192.0.2.1 203.0.113.5 203.0.113.1
pairs "the same, the router stood with it already" "203.0.113.5|203.0.113.1" 192.0.2.10 203.0.113.5 203.0.113.1 203.0.113.5 203.0.113.1
pairs "the same, and no router is named: its own comes along" "203.0.113.5|203.0.113.1" 192.0.2.10 203.0.113.5 203.0.113.1 203.0.113.5 ""
pairs "a tenant's subnet of the same range with another router" "192.0.2.10|192.0.2.254" 192.0.2.10 192.0.2.11 192.0.2.1 192.0.2.10 192.0.2.254 "$TEN"
pairs "a tenant's subnet, the router was in the network of the second" "198.51.100.20|198.51.100.1" 192.0.2.10 203.0.113.5 203.0.113.1 198.51.100.20 198.51.100.1 "$TEN"
# Between two starts from the last copy another address is chosen, and then the source's own again: what
# the run before has set makes room, and not the one that stayed. The manager names it before the source's.
for n in $FORMS; do
  pair "$n" 192.0.2.10 192.0.2.11 192.0.2.1; before=$(sum); x="" was="192.0.2.10 192.0.2.11"
  for a in 192.0.2.20 192.0.2.30 192.0.2.10; do
    OPT=([card_addrs]="[{\"set\":true,\"ip\":\"$a\",\"cidr\":\"192.0.2.0/24\",\"gw\":\"192.0.2.1\",\"was\":\"$was\"}]"); run
    x="$x$(grep -o 'RESULT addrs=.*' "$T/log" | cut -d= -f2);"; was="$a $was"
  done
  is "$x" "192.0.2.20 192.0.2.11;192.0.2.30 192.0.2.11;192.0.2.10 192.0.2.11;" "another address at each start, $n"
  is "$(sum)" "$before" "and at the end its files are the source's, $n"
done
# Addresses and routes of commands in Debian's file.
ups() { sys ups; f etc/network/interfaces <<<$'auto eth0\niface eth0 inet static\n\taddress 192.0.2.10/24\n\tup ip addr add 192.0.2.11/24 dev eth0\n\tdown ip addr del 192.0.2.11/24 dev eth0\n\tup ip route add default via 192.0.2.1 dev eth0\n\tup ip route add 10.0.0.0/8 via 192.0.2.7'; }
U1='{"set":true,"cidr":"192.0.2.0/24","gw":"192.0.2.254","was":"192.0.2.10 192.0.2.11","ip":'
ups; OPT=([card_addrs]="[$U1\"192.0.2.11\"}]"); run; now etc/network/interfaces "an address that a command adds was chosen: both stay, with the new router" <<'X'
auto eth0
iface eth0 inet static
	address 192.0.2.10/24
	up ip addr add 192.0.2.11/24 dev eth0
	down ip addr del 192.0.2.11/24 dev eth0
	up ip route add default via 192.0.2.254 dev eth0
	up ip route add 10.0.0.0/8 via 192.0.2.7
X
has 'RESULT addrs=192.0.2.10 192.0.2.11' "and the manager is told both"
y=$(sum); run; is "$(sum)" "$y" "a second run changes nothing"
ups; OPT=([card_addrs]="[$U1\"192.0.2.20\"}]"); run; has 'RESULT addrs=192.0.2.20 192.0.2.11' "another address in the same network: the one of a command stays"

# A tenant's subnets give every card a gateway. The machine keeps one default route, at the card that had
# it: with two its answers leave by the wrong card (a second one for backups).
cards() { # NAME GATEWAY1 GATEWAY2 GIVEN1 GIVEN2: two cards in each form, addresses kept; prints the default routes
  local n x="" y="" OUT=""
  for n in $FORMS; do
    sys "$1-$n"
    case $n in
      ifcfg) f etc/sysconfig/network-scripts/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nPREFIX=24'"${2:+$'\nGATEWAY='$2}"; f etc/sysconfig/network-scripts/ifcfg-eth1 <<<$'DEVICE=eth1\nIPADDR=10.20.0.5\nPREFIX=16'"${3:+$'\nGATEWAY='$3}" ;;
      ifup) f etc/network/interfaces <<<$'auto eth0\niface eth0 inet static\n\taddress 192.0.2.10/24'"${2:+$'\n\tgateway '$2}"$'\n\nauto eth1\niface eth1 inet static\n\taddress 10.20.0.5/16'"${3:+$'\n\tup ip route add default via '$3}" ;;
      suse) f etc/sysconfig/network/ifcfg-eth0 <<<"IPADDR='192.0.2.10/24'"; f etc/sysconfig/network/ifcfg-eth1 <<<"IPADDR='10.20.0.5/16'"; f etc/sysconfig/network/routes <<<"${2:+default $2 - -}${3:+default $3 - -}" ;;
      netplan) f etc/netplan/a.yaml <<<$'network:\n  ethernets:\n    ens160:\n      addresses: [192.0.2.10/24]'"${2:+$'\n      gateway4: '$2}"$'\n    ens192:\n      addresses: [10.20.0.5/16]'"${3:+$'\n      routes:\n        - to: default\n          via: '$3}" ;;
      nm) f etc/NetworkManager/system-connections/a <<<$'[ipv4]\nmethod=manual\naddress1=192.0.2.10/24'"${2:+,$2}"; f etc/NetworkManager/system-connections/b <<<$'[ipv4]\nmethod=manual\naddress1=10.20.0.5/16'"${3:+$'\ngateway='$3}" ;;
      networkd) f etc/systemd/network/a.network <<<$'[Match]\nName=eth0\n[Network]\nAddress=192.0.2.10/24'"${2:+$'\nGateway='$2}"; f etc/systemd/network/b.network <<<$'[Match]\nName=eth1\n[Network]\nAddress=10.20.0.5/16'"${3:+$'\n[Route]\nGateway='$3}" ;;
    esac
    OPT=([card_addrs]="[{\"set\":true,\"tenant\":true,\"ip\":\"192.0.2.10\",\"cidr\":\"192.0.2.0/24\",\"gw\":\"$4\",\"was\":\"192.0.2.10\"},{\"set\":true,\"tenant\":true,\"ip\":\"10.20.0.5\",\"cidr\":\"10.20.0.0/16\",\"gw\":\"$5\",\"was\":\"10.20.0.5\"}]"); run
    x=$(defs)
    y=$(sum); run; [ "$(sum)" = "$y" ] || x="$x (a second run changes it)"
    has 'RESULT new-addrs=192.0.2.10=192.0.2.10 10.20.0.5=10.20.0.5' "$1, $n: both cards are said, in their order" >> "$T/said"
    case "$OUT" in *"|$x") ;; *) OUT="$OUT$n|$x" ;; esac
  done
  grep '^FAIL' "$T/said"; ! grep -q '^FAIL' "$T/said" || FAILS=$((FAILS+1)); : > "$T/said"
  WAYS=$OUT
}
cards way1 192.0.2.1 "" 192.0.2.1 10.20.0.1; is "$WAYS" "ifcfg|192.0.2.1" "a second card without a default route gets none, in all six forms"
cards way2 "" 10.20.0.254 192.0.2.1 10.20.0.1; is "$WAYS" "ifcfg|10.20.0.1" "the same where the second card has it, which gets its new router"
cards way3 192.0.2.254 "" 192.0.2.1 ""; is "$WAYS" "ifcfg|192.0.2.1" "the first card's router is another one in the same network"
cards way4 "" "" 192.0.2.1 10.20.0.1; is "$WAYS" "ifcfg|192.0.2.1" "no card had one: the first gets it"
cards way5 "" "" "" 10.20.0.1; is "$WAYS" "ifcfg|10.20.0.1" "none is given for the first: the second gets it"
has 'card 2: 10.20.0.5/16 -> 10.20.0.5/16, gateway 10.20.0.1' "and that is said"
# What the files do not say: the source's word that a card which stays as it is has the default route (by DHCP).
sys way6; f etc/network/interfaces <<<$'auto eth0\niface eth0 inet dhcp\n\nauto eth1\niface eth1 inet static\n\taddress 10.20.0.5/16'
echo '{"machine":{"nics":[{"addrs":["192.0.2.10/24"],"gateway":"192.0.2.1","dhcp":"192.0.2.10"},{"addrs":["10.20.0.5/16"]}]},"options":{}}' > "$JOB"
OPT=([card_addrs]='[{},{"set":true,"ip":"203.0.113.5","cidr":"203.0.113.0/24","gw":"203.0.113.1","was":"10.20.0.5"}]'); run
is "$(grep -c gateway "$R/etc/network/interfaces")" 0 "the first card has the default route from DHCP: the second gets none"
has 'card 2: 10.20.0.5/16 -> 203.0.113.5/24, no default gateway (203.0.113.1): the machine has one already' "and that is said"
# The card has it itself, in a tagged VLAN whose settings stay.
sys way7; f etc/network/interfaces <<<$'auto eth0\niface eth0 inet static\n\taddress 192.0.2.10/24\n\nauto eth0.10\niface eth0.10 inet static\n\taddress 10.10.0.5/24\n\tgateway 10.10.0.1'
echo '{"machine":{"nics":[{"addrs":["192.0.2.10/24","10.10.0.5/24"],"gateway":"10.10.0.1","within":{"tagged":"10","on":{"10.10.0.5":10}}}]},"options":{}}' > "$JOB"
go; is "$(grep -h gateway "$R/etc/network/interfaces" | tr -d '\t')" "gateway 10.10.0.1" "the default route is in a VLAN of the card: it stays the only one"
has '192.0.2.10/24 -> 198.51.100.20/25, no default gateway (198.51.100.1): the machine has one already' "and that is said"
# A file of a card that is not used any more says nothing.
echo '{"machine":{},"options":{}}' > "$JOB"
for x in ONBOOT=no ONBOOT=yes; do
  sys way8; f etc/sysconfig/network-scripts/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nPREFIX=24'; f etc/sysconfig/network-scripts/ifcfg-eth5 <<<$'DEVICE=eth5\nIPADDR=203.0.113.5\nPREFIX=24\nGATEWAY=203.0.113.1\n'"$x"
  go; [ "$x" = ONBOOT=yes ] && y="" || y=GATEWAY=198.51.100.1
  is "$(grep GATEWAY "$R/etc/sysconfig/network-scripts/ifcfg-eth0")" "$y" "a second file with a default gateway, $x"
done

# One card gets the address another one had, which moves on.
sys chain; f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
DEVICE=eth0
IPADDR=192.0.2.10
PREFIX=24
X
f etc/sysconfig/network-scripts/ifcfg-eth1 <<'X'
DEVICE=eth1
IPADDR=192.0.2.20
PREFIX=24
X
OPT=([card_addrs]='[{"set":true,"ip":"192.0.2.20","cidr":"192.0.2.0/24","was":"192.0.2.10"},{"set":true,"ip":"192.0.2.30","cidr":"192.0.2.0/24","was":"192.0.2.20"}]'); run
is "$(grep -h IPADDR "$R"/etc/sysconfig/network-scripts/ifcfg-eth? | xargs)" "IPADDR=192.0.2.20 IPADDR=192.0.2.30" "a card gets the address another one had, and that one its own new one"
has 'RESULT new-addrs=192.0.2.10=192.0.2.20 192.0.2.20=192.0.2.30' "and both are said"

# ---- a card that asked DHCP gets the address as a fixed one
card() { CARD_NAME=("$1"); CARD_OLD=(00:50:56:aa:00:01); CARD_NEW=(fe:fc:fe:00:00:01); CARD_DRV=(virtio_net); } # NAME
card eth0
sys dh-rh; f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
DEVICE="eth0"
BOOTPROTO="dhcp"
HWADDR="FE:FC:FE:00:00:01"
ONBOOT="yes"
PEERDNS=yes
X
f etc/sysconfig/network-scripts/ifcfg-eth1 <<'X'
DEVICE=eth1
BOOTPROTO=dhcp
HWADDR=FE:FC:FE:00:00:02
X
other=$(sha256sum < "$R/etc/sysconfig/network-scripts/ifcfg-eth1")
go dns='198.51.100.53 198.51.100.54'
now etc/sysconfig/network-scripts/ifcfg-eth0 "DHCP, Red Hat" <<'X'
DEVICE="eth0"
BOOTPROTO="none"
IPADDR=198.51.100.20
NETMASK=255.255.255.128
GATEWAY=198.51.100.1
DNS1=198.51.100.53
DNS2=198.51.100.54
HWADDR="FE:FC:FE:00:00:01"
ONBOOT="yes"
PEERDNS=yes
X
is "$(sha256sum < "$R/etc/sysconfig/network-scripts/ifcfg-eth1")" "$other" "the other card's file is as it was"
is "$WARNINGS" 0 "and nothing to warn of"
has 'network: card 1: an address from DHCP 192.0.2.10 -> 198.51.100.20/25, gateway 198.51.100.1, name servers 198.51.100.53 198.51.100.54' "the record says where it came from"
again "DHCP, Red Hat"
go was=; has 'RESULT new-addrs=-=198.51.100.20' "nobody knows the address it had: a second run says so"
sys dh-suse; f etc/sysconfig/network/ifcfg-eth0 <<'X'
BOOTPROTO='dhcp'
STARTMODE='auto'
NETMASK=''
X
go
now etc/sysconfig/network/ifcfg-eth0 "DHCP, SUSE" <<'X'
BOOTPROTO='static'
IPADDR=198.51.100.20/25
STARTMODE='auto'
# hcimig, old network: NETMASK=''
X
now etc/sysconfig/network/routes "DHCP, SUSE: its default route" <<'X'
default 198.51.100.1 - -
X
again "DHCP, SUSE"
sys dh-deb; f etc/network/interfaces <<'X'
auto lo
iface lo inet loopback

# The primary network interface
allow-hotplug eth0
iface eth0 inet dhcp
	mtu 1500

iface eth1 inet dhcp
X
go
now etc/network/interfaces "DHCP, Debian" <<'X'
auto lo
iface lo inet loopback

# The primary network interface
allow-hotplug eth0
iface eth0 inet static
	address 198.51.100.20
	netmask 255.255.255.128
	gateway 198.51.100.1
	mtu 1500

iface eth1 inet dhcp
X
is "$(own eth0)" "address: 198.51.100.20 netmask: 255.255.255.128 gateway: 198.51.100.1 mtu: 1500 broadcast: 198.51.100.127 " "DHCP, Debian: ifupdown reads it so"; again "DHCP, Debian"
sys dh-np; f etc/netplan/50-cloud-init.yaml <<'X'
network:
    version: 2
    ethernets:
        eth0:
            dhcp4: true
            dhcp6: false
            match:
                macaddress: fe:fc:fe:00:00:01
            set-name: eth0
        eth1:
            dhcp4: true
X
go dns=198.51.100.53
now etc/netplan/50-cloud-init.yaml "DHCP, netplan" <<'X'
network:
    version: 2
    ethernets:
        eth0:
            addresses: [198.51.100.20/25]
            gateway4: 198.51.100.1
            nameservers:
              addresses: [198.51.100.53]
            dhcp4: false
            dhcp6: false
            match:
                macaddress: fe:fc:fe:00:00:01
            set-name: eth0
        eth1:
            dhcp4: true
X
is "$(plan "DHCP, netplan" eth0)" "Address=198.51.100.20/25 Gateway=198.51.100.1 DNS=198.51.100.53" "DHCP, netplan: netplan reads it so"; again "DHCP, netplan"
sys dh-nm; f "etc/NetworkManager/system-connections/Wired connection 1.nmconnection" <<'X'
[connection]
id=Wired connection 1
type=ethernet
interface-name=eth0

[ipv4]
method=auto

[ipv6]
method=auto
X
go dns='198.51.100.53 198.51.100.54'
now "etc/NetworkManager/system-connections/Wired connection 1.nmconnection" "DHCP, NetworkManager, a name with spaces" <<'X'
[connection]
id=Wired connection 1
type=ethernet
interface-name=eth0

[ipv4]
method=manual
address1=198.51.100.20/25,198.51.100.1
dns=198.51.100.53;198.51.100.54;

[ipv6]
method=auto
X
again "DHCP, NetworkManager"
sys dh-nd; f etc/systemd/network/10-lan.network <<'X'
[Match]
Name=eth0

[Network]
DHCP=yes
X
go dns=198.51.100.53
now etc/systemd/network/10-lan.network "DHCP, systemd-networkd: IPv6 goes on asking" <<'X'
[Match]
Name=eth0

[Network]
DHCP=ipv6
Address=198.51.100.20/25
Gateway=198.51.100.1
DNS=198.51.100.53
X
again "DHCP, systemd-networkd"
# Nobody gave name servers, and the ones of DHCP stay behind.
sys dh-nodns; f etc/systemd/network/10-lan.network <<'X'
[Match]
Name=eth0

[Network]
DHCP=ipv4
X
go; has 'WARN: network: card 1 had its DNS servers from DHCP, and none were given for the new address: set them on the new VM' "no name servers for a card that had them from DHCP: said"
has 'RESULT new-addrs=192.0.2.10=198.51.100.20' "and its address is set"
# A tenant's subnet with DHCP gives this very address to a card that asks.
sys dh-tenant; f etc/systemd/network/10-lan.network <<'X'
[Match]
Name=eth0

[Network]
DHCP=yes
X
before=$(sum); OPT=([card_addrs]='[{"set":true,"tenant":true,"dhcp":true,"ip":"198.51.100.20","cidr":"198.51.100.0/25","was":"192.0.2.10"}]'); run
is "$(sum)/$WARNINGS" "$before/0" "the new network gives the chosen address by DHCP: the card goes on asking"
has 'network: card 1 asks DHCP, and its new network gives it 198.51.100.20' "and that is said"; lacks 'RESULT new-addrs=' "nothing was written, and nothing failed"
f etc/systemd/network/b.network <<<$'[Match]\nName=eth1\n[Network]\nAddress=10.20.0.5/16'
OPT=([card_addrs]='[{"set":true,"tenant":true,"dhcp":true,"ip":"198.51.100.20","cidr":"198.51.100.0/25","was":"192.0.2.10"},{"set":true,"tenant":true,"ip":"203.0.113.5","cidr":"203.0.113.0/24","was":"10.20.0.5"}]'); run
has 'RESULT new-addrs=10.20.0.5=203.0.113.5' "a second card with a fixed address gets its new one"; before=$(sum); run
is "$(sum)" "$before" "a second run changes nothing"; has 'RESULT new-addrs=10.20.0.5=203.0.113.5' "and says the same"; has 'card 1 asks DHCP, and its new network gives it 198.51.100.20' "of both cards"
# Two files that both ask for this card, one of them for every card: nothing says which counts.
sys dh-two; f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
DEVICE=eth0
BOOTPROTO=dhcp
X
f etc/NetworkManager/system-connections/any.nmconnection <<'X'
[connection]
type=ethernet
[ipv4]
method=auto
X
before=$(sum); go; is "$(sum)" "$before" "DHCP in two files for this card: nothing is changed"
sys dh-more; f etc/netplan/a.yaml <<<$'network:\n  ethernets:\n    eth0:\n      dhcp4: true\n      addresses: [192.0.2.77/24]'
before=$(sum); go; dhmore=$(sum)/$before; cp "$T/log" "$T/dhmore"
card ""

# ---- nothing, or all of it
none() { is "$(sum)" "$before" "$1: nothing is changed"; is "$WARNINGS" 1 "$1: one warning"; has "WARN: network: the new address was not set (card 1: 198.51.100.20/25, gateway 198.51.100.1): $2. Set it on the new VM's console after its first start" "$1: why"; has 'RESULT new-addrs=not-set' "$1: the manager is told"; has 'RESULT addrs=' "$1: the boot image looks for the old address"; }
is "$dhmore" "$before/$before" "a card with DHCP and an address beside it: nothing is changed"; grep -qF '/etc/netplan/a.yaml: the card has settings beside DHCP' "$T/dhmore" && ok "and why" || fail "said: $(cat "$T/dhmore")"
sys twice-rh; f $N/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nIPADDR2=192.0.2.10'
before=$(sum); go; none "the address twice in a file of Red Hat" "/$N/ifcfg-eth0: the address stands in it 2 times"
sys twice-np; f etc/netplan/a.yaml <<<$'network:\n  ethernets:\n    eth0:\n      addresses: [192.0.2.10/24]\n    eth1:\n      addresses: [192.0.2.10/24]'
before=$(sum); go; none "the address at two cards of netplan" "/etc/netplan/a.yaml: the address stands in it 2 times"
sys peer; f etc/systemd/network/10-p.network <<<$'[Match]\nName=eth0\n[Address]\nAddress=192.0.2.10/32\nPeer=192.0.2.1/32'
before=$(sum); go; none "a line between two machines" "/etc/systemd/network/10-p.network: the address is one end of a line between two machines (Peer)"
two; before=$(sum); OPT=([card_addrs]="[$C1,{\"set\":true,\"ip\":\"203.0.113.5\",\"cidr\":\"203.0.113.0/24\",\"was\":\"10.20.0.99\"}]"); run
is "$(sum)" "$before" "one card's address is in no file: the other is not changed either"
sys twice; f etc/network/interfaces <<'X'
iface eth0 inet static
  address 192.0.2.10
  netmask 255.255.255.0
iface eth1 inet static
  address 192.0.2.10
  netmask 255.255.255.0
X
before=$(sum); go; none "the address twice" "/etc/network/interfaces: the address stands in it 2 times"
sys lines; f etc/netplan/a.yaml <<'X'
network:
  ethernets:
    eth0:
      addresses: [192.0.2.10/24]
      nameservers: {addresses: [192.0.2.53,
        192.0.2.54]}
X
before=$(sum); go; none "a list over several lines" "/etc/netplan/a.yaml: a setting in it is written over several lines"
sys back; f etc/network/interfaces <<'X'
iface eth0 inet static
  address 192.0.2.10
  netmask 255.255.255.0
  up ip route add \
    10.0.0.0/8 via 192.0.2.1
X
before=$(sum); go; none "a line that goes on" "/etc/network/interfaces: a setting in it goes on in the next line"
sys script; f etc/netplan/a.yaml <<'X'
network:
  ethernets:
    eth0:
      optional: true
X
f etc/rc.local <<<'ip addr add 192.0.2.10/24 dev eth0'
before=$(sum); go; is "$(sum)" "$before" "an address that a script sets: nothing is changed"
has 'none of its network files fixes the address card 1 had (192.0.2.10), and not just one asks DHCP for it' "and that is said"
sys link; mkdir -p "$R/etc/netplan" "$R/opt"; printf 'network:\n  ethernets:\n    eth0:\n      addresses: [192.0.2.10/24]\n' > "$R/opt/n.yaml"; ln -s ../../opt/n.yaml "$R/etc/netplan/n.yaml"
before=$(sum); go; is "$(sum)" "$before" "a file that is a link: nothing is changed"
# The second of two files cannot be written: the first is put back.
sys full; f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
DEVICE=eth0
IPADDR=192.0.2.10
NETMASK=255.255.255.0
X
f etc/sysconfig/network-scripts/ifcfg-eth0:1 <<'X'
DEVICE=eth0:1
IPADDR=192.0.2.11
X
f etc/sysconfig/network-scripts/route-eth0 <<<'10.0.0.0/8 via 192.0.2.1'
before=$(sum); FULL=route-eth0; go; FULL=; is "$(sum)" "$before" "no room for the second file: the first, and one that was renamed, are as they were"
has '): /etc/sysconfig/network-scripts/route-eth0 could not be written' "and that is said"
sys full2; f etc/cloud/cloud.cfg <<<'users: [default]'; f etc/netplan/50-cloud-init.yaml <<<$'network:\n  ethernets:\n    eth0:\n      addresses: [192.0.2.10/24]'
before=$(sum); FULL=50-cloud-init.yaml; go; FULL=; is "$(sum)" "$before" "no room for the file after a new one: that one is not left there"
# The system's own netplan has the last word, when it took the files before the change.
sys npno; f etc/netplan/a.yaml <<<$'network:\n  ethernets:\n    eth0:\n      addresses: [192.0.2.10/24]'
netplan_made() { NETPLAN_MADE=$T/made; ! grep -q 198.51.100.20 "$R/etc/netplan/a.yaml" || { NETPLAN_SAID="/run/hcimig-netplan/etc/netplan/a.yaml:4:9: Error in network definition: no such thing"; return 2; }; }
before=$(sum); go; none "its netplan refuses the change" "this system's own netplan refuses the changed file: /etc/netplan/a.yaml:4:9: Error in network definition: no such thing"
netplan_made() { return 2; }; go; has 'RESULT new-addrs=192.0.2.10=198.51.100.20' "it refused the file before as well: that says nothing of the change"
eval "$(sed -n '/^netplan_made() {/,/^}/p' "$FIN")"
# What was written is read again before it goes into the system.
eval "$(declare -f la_awk | sed '1s/la_awk/real_la_awk/')"
sys reread; f $N/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nPREFIX=24'
la_awk() { if [ "$1" = read ]; then real_la_awk "$@"; else cat "$LA_T/new/$2"; fi; }
before=$(sum); go; none "the new address does not read back" "the change could not be read again"
la_awk() { if [ "$1" = read ]; then real_la_awk "$@"; else cat "$LA_T/new/$2"; echo IPADDR5=198.51.100.20; fi; }
go; none "the old address is still there" "the old address 192.0.2.10 stands in more than one of its settings"
eval "$(declare -f real_la_awk | sed '1s/real_la_awk/la_awk/')"
# What the look before the start knew from elsewhere than these files stays in it.
: > "$T/log"; GUEST_ADDRS=""; ga_linux "$R"; ga_add 203.0.113.77; la_set; ga_result >> "$T/log"; has 'RESULT addrs=198.51.100.20 203.0.113.77' "an address that is set elsewhere is looked for as before"
sys backup; for w in "" .bak '~'; do f "etc/network/interfaces.d/eth0$w" <<<$'iface eth0 inet static\n  address 192.0.2.10/24\n  gateway 192.0.2.1'; done
go; is "$(cat "$R/etc/network/interfaces.d/eth0" "$R/etc/network/interfaces.d/eth0.bak" "$R/etc/network/interfaces.d/eth0~" | grep address | xargs)" "address 198.51.100.20/25 address 192.0.2.10/24 address 192.0.2.10/24" "a backup of the card's file stays as it is"
# The source was read from outside and said no address.
sys outside; f etc/sysconfig/network-scripts/ifcfg-eth0 <<'X'
DEVICE=eth0
IPADDR=192.0.2.10
PREFIX=24
X
go was=; has 'RESULT new-addrs=192.0.2.10=198.51.100.20' "the source did not say which address it had: the only one in its files"
f etc/sysconfig/network-scripts/ifcfg-eth1 <<'X'
DEVICE=eth1
IPADDR=10.20.0.5
X
sed -i 's/198.51.100.20/192.0.2.10/' "$R/etc/sysconfig/network-scripts/ifcfg-eth0"; before=$(sum); go was=
is "$(sum)" "$before" "two of them: nothing is changed"; has 'nothing says which of its cards had the address(es) 192.0.2.10 10.20.0.5' "and that is said"
# Its platform saw which card had which (VMware Tools and the like).
echo '{"machine":{"nics":[{"seen":["10.20.0.5","fe80::1"]},{"seen":["192.0.2.10"]}]},"options":{}}' > "$JOB"
go was=; is "$(grep -h IPADDR "$R"/etc/sysconfig/network-scripts/ifcfg-eth? | xargs)" "IPADDR=192.0.2.10 IPADDR=198.51.100.20" "the platform saw which card had which: that one's file"
has 'RESULT new-addrs=10.20.0.5=198.51.100.20' "and it is said"
echo '{"machine":{"nics":[{"seen":["192.0.2.11","192.0.2.10"]}]},"options":{}}' > "$JOB"
sys outside2; f etc/sysconfig/network-scripts/ifcfg-eth0 <<<$'DEVICE=eth0\nIPADDR=192.0.2.10\nPREFIX=24\nIPADDR1=192.0.2.11\nPREFIX1=24'
go was=; has 'RESULT new-addrs=192.0.2.10=198.51.100.20' "of two addresses that the platform saw on it: the first in the card's file"
R=$T/outside
echo '{"machine":{"nics":[{"seen":["192.0.2.77"]}]},"options":{}}' > "$JOB"
rm "$R/etc/sysconfig/network-scripts/ifcfg-eth1"
go was=; has 'RESULT new-addrs=192.0.2.10=198.51.100.20' "what the platform saw is old: the one address in the files of a machine with one card"
echo '{"machine":{},"options":{}}' > "$JOB"
before=$(sum)
# Nothing was chosen.
OPT=(); run; OPT=([card_addrs]='[{"ip":"198.51.100.20","cidr":"198.51.100.0/25","gw":"198.51.100.1"}]'); run
is "$(sum)/$WARNINGS" "$before/0" "an address that no person chose: left to the platform, as before"
go ip='198.51.100.20;reboot'; is "$(sum)" "$before" "an address that is none"
go cidr=; is "$(sum)" "$before" "one without the length of its network"; has 'the new address is not complete' "and that is said"

# In a tenant's subnet the platform's tools set the address: a line, no warning.
sys tenant; f etc/network/interfaces <<'X'
iface eth0 inet static
  address 192.0.2.10/24
iface eth0 inet static
  address 192.0.2.10/24
X
before=$(sum); C='{"set":true,"tenant":true,"ip":"198.51.100.20","cidr":"198.51.100.0/25","was":"192.0.2.10"}'; OPT=([card_addrs]="[$C]"); run
is "$(sum)/$WARNINGS" "$before/0" "a tenant's subnet, and it cannot be set: no warning"; has 'network: the new address was not set' "only a line"
ca_linux; has "the platform's tools set the network's address" "and who sets it"
OPT=([card_addrs]="[$C]" [guest_tools]=0); run; is "$WARNINGS" 1 "without the tools nobody does: a warning"
OPT=([card_addrs]="[${C/\"tenant\":true,/}]"); : > "$T/log"; ca_linux; lacks "the platform's tools" "on any other network nobody else sets it"

# ---- its place in the script
grep -A3 '^  fix_cloud_init$' "$FIN" | grep -q '^  la_set$' && ok "after the names of the cards and cloud-init, before the record of the platform's addresses" || fail "la_set is not called where it belongs"
bash -n "$FIN" && ok "finalize.sh parses" || fail "finalize.sh has a syntax error"
[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS FAILED"; exit 1; }
