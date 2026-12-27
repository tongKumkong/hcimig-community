#!/bin/sh
# Test how a new VM finds its manager over the network that its destination
# names for the copies (cmd/hcimig/way.go), with the boot image's own network
# program (systemd-networkd of the same Ubuntu) and a real manager:
#   scripts/test-copy-network.sh
# A new VM has two cards here: eth0 in the network of its system, which leads
# nowhere (in one case also to the manager), and eth1 in the network for the
# copies, behind whose router the manager is. What differs is who gives
# addresses in which of them, and whether the system's network has the same
# addresses as the manager's.
# Runs in a container; --privileged for its network namespaces. Nothing
# outside the container is changed.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  mkdir -p "$root/_check"
  GOOS=linux GOARCH=amd64 "$root/scripts/go.sh" build -o _check/hcimig-copynet ./cmd/hcimig
  exec docker run --rm --privileged -v "$root":/src:ro ubuntu:26.04 bash /src/scripts/test-copy-network.sh --inside
fi
export DEBIAN_FRONTEND=noninteractive
{ apt-get update -qq && apt-get install -y -qq --no-install-recommends systemd dbus iproute2 dnsmasq-base jq; } >/tmp/apt.log 2>&1 ||
  { echo "FAIL the test container did not get its programs"; tail -3 /tmp/apt.log; exit 1; }
set +e
H=/src/_check/hcimig-copynet
cp /src/bootimg/rootfs/etc/systemd/network/80-dhcp.network /etc/systemd/network/
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
in_ns() { ip netns exec "$@"; }

# lan NAME ADDRESS/LENGTH [FIRST,LAST]: a network with its router, and DHCP
# for these addresses.
lan() {
  ip netns add "$1"; ip -n "$1" link set lo up
  ip -n "$1" link add name lan0 type bridge; ip -n "$1" link set dev lan0 up; ip -n "$1" addr add "$2" dev lan0
  [ -z "${3:-}" ] || in_ns "$1" dnsmasq --conf-file=/dev/null --port=0 --interface=lan0 --dhcp-range="$3,255.255.255.0,2m" --dhcp-authoritative \
    --dhcp-leasefile=/tmp/$1.leases --pid-file=/tmp/$1.pid --log-facility=/tmp/$1.dhcp
}
# card NETWORK MACHINE NAME: a card of the machine in that network.
card() {
  n=$((${n:-0}+1))
  ip link add "p$n" type veth peer name "q$n"
  ip link set dev "p$n" netns "$1"; ip -n "$1" link set dev "p$n" master lan0 up
  ip link set dev "q$n" netns "$2"; ip -n "$2" link set dev "q$n" name "$3"
}
# manager NAME ADDRESS [ROUTER]: the manager of a case. It leaves its URL and
# the new VMs' key, both made just now, for the settings of the image.
manager() {
  ip -n "$1" link set lo up; ip -n "$1" link set eth0 up; ip -n "$1" addr add "$2/24" dev eth0
  [ -z "${3:-}" ] || ip -n "$1" route add default via "$3"
  in_ns "$1" $H manager --data "/tmp/$1" --advertise "$2" --dist /tmp/none >"/tmp/$1.log" 2>&1 &
  for _ in $(seq 100); do
    [ -s "/tmp/$1/state/index.json" ] && in_ns "$1" sh -c 'ss -ltn | grep -q :8443' && break
    sleep 0.2
  done
  crt=$(grep -rl "BEGIN CERTIFICATE" "/tmp/$1" | head -n 1)
  echo "https://$2:8443#sha256=$(sed '/-----/d' "$crt" | base64 -d | sha256sum | cut -d' ' -f1)" >"/tmp/$1.url"
}
# vm NAME MANAGER [RANGE [GATEWAY]]: a machine with the boot image's network
# program and "hcimig role", which ends when the manager has said what it is.
vm() {
  jq -n --arg m "$(cat /tmp/$2.url)" --arg e "$(jq -r '.receiver_keys[0].key' /tmp/$2/state/index.json)" --arg r "${3:-}" --arg g "${4:-}" \
    '{manager:$m,enroll:$e} + (if $r=="" then {} else {net_range:$r} end) + (if $g=="" then {} else {net_gw:$g} end)' >"/tmp/$1.json"
  in_ns "$1" sh /tmp/vm.sh "$1" $H "$(sed -n 's/^net.ipv4.conf.all.rp_filter = //p' /src/bootimg/rootfs/usr/lib/sysctl.d/90-hcimig-net.conf)" &
}
cat >/tmp/vm.sh <<'EOF'
began=$(date +%s)
mount --make-rprivate /; mount -t tmpfs none /run; mount -t tmpfs none /var/lib/systemd/network
mount -o remount,bind,ro /sys # the network program then does not wait for a udev
echo "$3" >/proc/sys/net/ipv4/conf/all/rp_filter
mkdir -p /run/dbus /run/hcimig /run/systemd/network
# A network card is one with a device behind it, which these virtual ones do
# not have: "hcimig role" is shown one for each.
for c in eth0 eth1; do mkdir -p /run/cards/$c/device; cat /sys/class/net/$c/address >/run/cards/$c/address; echo 1 >/run/cards/$c/carrier; done
dbus-daemon --system --fork --nopidfile
/usr/lib/systemd/systemd-networkd >/tmp/$1.networkd 2>&1 &
unshare -m sh -c "mount --make-rprivate /; mount --bind /run/cards /sys/class/net; exec $2 role --config /tmp/$1.json --out /run/hcimig/role" >/tmp/$1.log 2>&1
ls /run/systemd/network >/tmp/$1.files; echo $(( $(date +%s) - began )) >/tmp/$1.took; cp /run/hcimig/role /tmp/$1.role
sleep 600 # the machine goes on: what it was given has to stay
EOF
two_cards() { ip netns add "$3"; ip -n "$3" link set lo up; card "$1" "$3" eth0; card "$2" "$3" eth1; }
# router NETWORK MANAGER: the network for the copies leads to the manager.
router() {
  ip netns add "$2"
  ip link add "u$2" type veth peer name "m$2"
  ip link set dev "u$2" netns "$1"; ip -n "$1" link set dev "u$2" name wan0; ip -n "$1" link set dev wan0 up; ip -n "$1" addr add 203.0.113.1/24 dev wan0
  ip link set dev "m$2" netns "$2"; ip -n "$2" link set dev "m$2" name eth0
  in_ns "$1" sh -c 'echo 1 >/proc/sys/net/ipv4/ip_forward'
}
addr() { ip -n "$1" -4 -o addr show dev "$2" 2>/dev/null | sed -n 's/.* inet \([0-9./]*\) .*/\1/p'; }
# came NAME SECONDS WHAT: the manager said what this machine is.
came() {
  for _ in $(seq "$2"); do [ -s "/tmp/$1.role" ] && break; sleep 1; done
  sleep 1
  if [ "$(cat /tmp/$1.role 2>/dev/null)" = receiver ]; then ok "$3 ($(cat /tmp/$1.took) s)"; return 0; fi
  fail "$3: the manager was not reached"; sed 's/^/     /' "/tmp/$1.log" "/tmp/$1.networkd"; ip -n "$1" -4 addr; ip -n "$1" route
  return 1
}
# stays NAME MANAGER WHAT: also after the network program read everything anew.
stays() {
  in_ns "$1" timeout 5 bash -c "</dev/tcp/$2/8443" 2>/dev/null && ip -n "$1" route get "$2" | grep -q 'dev eth1' && ok "$3" ||
    { fail "$3"; ip -n "$1" route; ip -n "$1" route get "$2"; }
}

# --- the networks: a closed one, two with DHCP, two with the manager's own addresses, one with the manager in it
lan aP 192.0.2.1/24;                                  lan aC 198.51.100.1/24;                                    router aC aM
lan bP 192.0.2.1/24 192.0.2.100,192.0.2.150;          lan bC 198.51.100.1/24 198.51.100.100,198.51.100.150;       router bC bM
lan cP 203.0.113.129/24 203.0.113.150,203.0.113.180;  lan cC 198.51.100.1/24 198.51.100.100,198.51.100.150;       router cC cM
lan dP 203.0.113.129/24 203.0.113.150,203.0.113.180;  lan dC 198.51.100.1/24;                                    router dC dM
lan eP 192.0.2.1/24 192.0.2.100,192.0.2.150;          lan eC 198.51.100.1/24;                                    ip netns add eM; card eC eM eth0
for c in a b c d; do manager ${c}M 203.0.113.5 203.0.113.1 & done; manager eM 198.51.100.5 & sleep 1
for _ in $(seq 60); do [ "$(ls /tmp/?M.url 2>/dev/null | wc -l)" = 5 ] && break; sleep 0.5; done
for v in 1 2 3; do two_cards aP aC a$v; done
for c in b c d e; do two_cards ${c}P ${c}C ${c}1; done
# One whose networks both lead to the manager, which made this VM and knows
# the card that it has for the copy.
lan fP 192.0.2.1/24 192.0.2.100,192.0.2.150;          lan fC 198.51.100.1/24;                                    lan fW 203.0.113.250/24
two_cards fP fC f1; ip netns add fM; card fW fM eth0
for l in fC,1 fP,2; do
  card fW ${l%,*} wan0; ip -n ${l%,*} link set wan0 up; ip -n ${l%,*} addr add 203.0.113.${l#*,}/24 dev wan0
  in_ns ${l%,*} sh -c 'echo 1 >/proc/sys/net/ipv4/ip_forward'
done
mac() { ip -n "$1" -j link show dev "$2" | jq -r '.[0].address'; }
mkdir -p /tmp/fM
jq -n --arg s "$(mac f1 eth0)" --arg c "$(mac f1 eth1)" '{jobs:{f1:{id:"f1",name:"f1",state:"provisioned",vm:{id:"1",name:"f1",macs:[$s],copy_mac:$c}}}}' >/tmp/fM/state.json
manager fM 203.0.113.5 203.0.113.1; ip -n fM route add 192.0.2.0/24 via 203.0.113.2

R=198.51.100.200-198.51.100.201/24
for v in 1 2 3; do vm a$v aM $R 198.51.100.1; done
vm b1 bM
vm c1 cM
vm d1 dM $R 198.51.100.1
vm e1 eM $R
vm f1 fM $R 198.51.100.1

# --- a: no DHCP anywhere, three new VMs at once, two addresses
for _ in $(seq 90); do [ "$(ls /tmp/a?.role 2>/dev/null | wc -l)" -ge 2 ] && break; sleep 1; done
sleep 2
got=$(for v in 1 2 3; do addr a$v eth1; done | sort | tr '\n' ' ')
[ "$got" = "198.51.100.200/24 198.51.100.201/24 " ] && ok "three new VMs at once, two addresses: two have one each, not the same" || { fail "the addresses taken: $got"; tail -n 5 /tmp/a?.log; }
late=; for v in 1 2 3; do [ -s /tmp/a$v.role ] || late=$late$v; done
[ ${#late} = 1 ] && ok "two reached the manager, one waits ($(cat /tmp/a?.took | tr '\n' ' ')s)" ||
  { fail "waiting: $late"; tail -n 6 /tmp/a?.log; for v in 1 2 3; do ip -n a$v route; done; echo "$FAILS failed"; exit 1; }
for _ in $(seq 30); do grep -q "other machines have every address" /tmp/a$late.log && break; sleep 1; done
grep -q "other machines have every address of $R" /tmp/a$late.log && ok "the third says that every address is taken" || { fail "the third says nothing of it"; cat /tmp/a$late.log; }
[ -z "$(addr a$late eth1)$(addr a$late eth0)" ] && ok "and has none" || fail "the third has $(addr a$late eth1) $(addr a$late eth0)"
gone=; for v in 1 2 3; do [ $v = "$late" ] || gone=$v; done
free=$(addr a$gone eth1); ip -n a$gone link set eth1 down
came a$late 100 "one of the two went: the third goes on by itself" && { [ "$(addr a$late eth1)" = "$free" ] && ok "with the address that came free" || fail "it has $(addr a$late eth1), free was $free"; }
stays a$late 203.0.113.5 "the manager is reached over the network for the copies"

# --- the others
came b1 90 "DHCP in both networks, the system's leads nowhere: the manager is reached" && {
  stays b1 203.0.113.5 "over the network for the copies"
  grep -q "reaches the manager over the network card eth1" /tmp/b1.log && [ "$(cat /tmp/b1.files)" = 10-hcimig-way.network ] && ok "it says so, and wrote one file" || { fail "said and written:"; cat /tmp/b1.log /tmp/b1.files; }
  case "$(addr b1 eth0) $(addr b1 eth1)" in 192.0.2.1??/24" "198.51.100.1??/24) ok "both cards keep the address that DHCP gave" ;; *) fail "addresses: $(addr b1 eth0) $(addr b1 eth1)" ;; esac; }
came c1 90 "the system's network has the manager's addresses, DHCP in both: the manager is reached" && stays c1 203.0.113.5 "over the network for the copies"
came d1 90 "the system's network has the manager's addresses, no DHCP in the other: the manager is reached" && {
  stays d1 203.0.113.5 "over the network for the copies"
  case "$(addr d1 eth1)" in 198.51.100.20[01]/24) ok "with an address of the range" ;; *) fail "eth1 has $(addr d1 eth1)" ;; esac; }
came e1 90 "the manager is in the network for the copies, no gateway there: it is reached" && {
  stays e1 198.51.100.5 "over that network"
  case "$(addr e1 eth0) $(addr e1 eth1)" in 192.0.2.1??/24" "198.51.100.20[01]/24) ok "the system's card keeps its own address" ;; *) fail "addresses: $(addr e1 eth0) $(addr e1 eth1)" ;; esac; }

came f1 90 "both networks lead to the manager, no DHCP in the one for the copies: it is reached" && {
  stays f1 203.0.113.5 "over the network for the copies"
  grep -q "took the address 198.51.100.20[01]/24 for the network card eth1" /tmp/f1.log && ok "with an address of the range on the card that the manager named" || { fail "said:"; cat /tmp/f1.log; ip -n f1 -4 addr; }; }

# --- it stays: the leases (two minutes) are over, and the settings are read anew
sleep 130
for v in a$late b1 c1 d1 f1; do stays $v 203.0.113.5 "$v: two minutes later still"; done
[ $FAILS = 0 ] && echo "all passed" || { echo "$FAILS failed"; exit 1; }
