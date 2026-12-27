#!/bin/sh
# Test hcimig-report announce on real (virtual) cards:
#   scripts/test-announce.sh
# Three machines on one switch: the new VM with several addresses, a router
# that has the source's card for each of them and would keep it for four
# hours, and another machine that has one of the addresses. Before: the
# router reaches the addresses through the old card, that is not at all.
# After: every address that is the new VM's own, at once.
# Runs in a container; --privileged for its network namespaces. Nothing
# outside the container is changed.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro -v hcimig-gocache:/root/.cache -w /src -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
    "${HCIMIG_GO_IMAGE:-docker.io/library/golang:alpine}" sh /src/scripts/test-announce.sh --inside
fi
go build -o /tmp/hcimig-report ./cmd/hcimig-report
command -v bridge >/dev/null 2>&1 || apk add --no-cache -q iproute2 >/dev/null
set +e
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
OLD=00:50:56:00:00:01
ip link add br0 type bridge && ip link set br0 up || { echo "FAIL no bridge here"; exit 1; }
for n in vm router other; do
  ip netns add $n
  ip link add v-$n type veth peer name eth0 netns $n
  ip link set v-$n master br0 up
  ip -n $n link set lo up; ip -n $n link set eth0 up
done
ip -n router addr add 192.0.2.1/24 dev eth0
ip netns exec router sh -c 'echo 14400000 > /proc/sys/net/ipv4/neigh/eth0/base_reachable_time_ms'
# The new VM: two addresses with their network, one alone, one that the other
# machine answers for, and one of a load balancer on a card without ARP.
for a in 10/24 11/24 12/24 13/32; do ip -n vm addr add 192.0.2.$a dev eth0; done
ip -n vm link add dummy0 type dummy; ip -n vm link set dummy0 up; ip -n vm addr add 192.0.2.14/32 dev dummy0
ip -n vm route add default via 192.0.2.1
ip -n other addr add 192.0.2.12/24 dev eth0
VM=$(ip netns exec vm cat /sys/class/net/eth0/address); OTHER=$(ip netns exec other cat /sys/class/net/eth0/address)
entry() { ip -n router neigh show 192.0.2.$1 dev eth0 | sed -n 's/.*lladdr \([0-9a-f:]*\).*/\1/p'; }
reach() { ip netns exec router ping -c 1 -W 1 192.0.2.$1 >/dev/null 2>&1 && echo yes || echo no; }
old() {
  for a in 10 11 13 14; do ip -n router neigh replace 192.0.2.$a lladdr $OLD nud reachable dev eth0; done
  ip -n router neigh replace 192.0.2.12 lladdr $OTHER nud reachable dev eth0
}
check() {
  old
  [ "$(reach 10)$(reach 11)$(reach 13)" = nonono ] && ok "$1: before, no address answers behind this router" || fail "$1: before: $(reach 10)$(reach 11)$(reach 13)"
  ip netns exec vm timeout 8 /tmp/hcimig-report announce > /tmp/log 2>&1
  for a in 10 11 13; do
    [ "$(entry $a)" = "$VM" ] && [ "$(reach $a)" = yes ] && ok "$1: 192.0.2.$a answers" || fail "$1: 192.0.2.$a: the router has $(entry $a), the new VM is $VM"
  done
  [ "$(entry 12)" = "$OTHER" ] && ok "$1: the address that another machine has stays with it" || fail "$1: 192.0.2.12 went to $(entry 12)"
  [ "$(entry 14)" = "$OLD" ] && ok "$1: the address on a card without ARP is not announced" || fail "$1: 192.0.2.14 went to $(entry 14)"
  grep -q "192.0.2.12 is not announced: another machine on this network answers for it ($OTHER)" /tmp/log && [ "$(grep -c hcimig: /tmp/log)" = 2 ] &&
    ok "$1: the log says both" || { fail "$1: the log"; cat /tmp/log; }
}
check "a router that takes announcements"
ip netns exec router sh -c 'echo 1 > /proc/sys/net/ipv4/conf/eth0/drop_gratuitous_arp' && check "a router that ignores them"
[ $FAILS = 0 ] && echo "all passed" || { echo "$FAILS failed"; exit 1; }
