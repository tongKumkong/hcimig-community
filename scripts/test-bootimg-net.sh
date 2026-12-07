#!/bin/sh
# Test the boot image's own network settings (a fixed address, a VLAN tag,
# a bond of several cards):
#   scripts/test-bootimg-net.sh
# - net-files: the systemd-networkd files it writes
# - load-config: the image's settings and the kernel command line reach it,
#   and a setting that cannot be used leaves DHCP on every card
# - the console menu keeps a manager's VLAN and bond on its data disk
# Runs in a container; --privileged for a mount point standing in for the
# data disk. Nothing outside the container is written. Whether packets pass
# is not tested here: bootimg/test/matrix.sh (net-bond-vlan) makes the
# devices in an emulator, and a real switch is needed for the rest.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-bootimg-net.sh --inside
fi
command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq >/dev/null 2>&1; }
command -v jq >/dev/null 2>&1 || { echo "FAIL jq is not available in the test container"; exit 1; }
set +e -u
L=/src/bootimg/rootfs/usr/lib/hcimig
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
has()  { grep -qxF -- "$1" "$2" 2>/dev/null && ok "$3" || fail "$3 (missing line: $1 in $(cat "$2" 2>/dev/null | tr '\n' '|'))"; }
D=/tmp/net; nf() { rm -rf "$D"; bash "$L/net-files" --dir "$D" "$@"; }
files() { ls "$D" 2>/dev/null | tr '\n' ' '; }

# --- net-files ---------------------------------------------------------
out=$(nf --nic "" --ip 192.0.2.50/24 --gw 192.0.2.1 --dns 192.0.2.53)
is "$(files)" "10-hcimig-static.network " "a fixed address alone: one file, as before"
has "Name=en* eth*" $D/10-hcimig-static.network "no card named: every card"
has "Address=192.0.2.50/24" $D/10-hcimig-static.network "the address"
has "Gateway=192.0.2.1" $D/10-hcimig-static.network "the gateway"
is "$(printf '%s\n' "$out" | sed -n 1p)|$(printf '%s\n' "$out" | sed -n 2p)" "|" "no device is made for it"

out=$(nf --nic fe:fc:fe:00:00:aa --vlan 20)
is "$(files)" "10-hcimig-address.network 10-hcimig-under-vlan.network 10-hcimig-vlan.netdev " "a tag with DHCP: three files, none called static"
has "Id=20" $D/10-hcimig-vlan.netdev "the tag"
has "Name=vlan20" $D/10-hcimig-vlan.netdev "the device is vlan20"
has "MACAddress=fe:fc:fe:00:00:aa" $D/10-hcimig-under-vlan.network "the card under the tag, by its MAC"
has "VLAN=vlan20" $D/10-hcimig-under-vlan.network "carries the VLAN"
has "DHCP=no" $D/10-hcimig-under-vlan.network "and asks for no address of its own"
has "Name=vlan20" $D/10-hcimig-address.network "DHCP is asked on the VLAN"
has "DHCP=yes" $D/10-hcimig-address.network "DHCP on it"
has "ClientIdentifier=mac" $D/10-hcimig-address.network "identified by MAC, as on a plain card"
is "$(printf '%s\n' "$out" | sed -n 1p)|$(printf '%s\n' "$out" | sed -n 2p)" "vlan20|vlan20" "says which device carries the address and what it made"

out=$(nf --bond "eno1,eno2" --bond-mode lacp --vlan 0105 --ip 198.51.100.7/24 --gw 198.51.100.1)
is "$(files)" "10-hcimig-bond-cards.network 10-hcimig-bond.link 10-hcimig-bond.netdev 10-hcimig-static.network 10-hcimig-under-vlan.network 10-hcimig-vlan.netdev " "bond, tag and address: six files"
has "MACAddressPolicy=none" $D/10-hcimig-bond.link "no address made up for the bond"
grep -q "^MACAddress=" $D/10-hcimig-bond.netdev && fail "an address for the bond from cards this machine does not have" || ok "cards not found here: no address written for the bond"
has "Mode=802.3ad" $D/10-hcimig-bond.netdev "LACP"
has "LACPTransmitRate=fast" $D/10-hcimig-bond.netdev "fast LACP"
has "Name=eno1 eno2" $D/10-hcimig-bond-cards.network "both cards"
has "Bond=bond0" $D/10-hcimig-bond-cards.network "go into bond0"
has "Name=bond0" $D/10-hcimig-under-vlan.network "the tag sits on the bond"
has "Id=105" $D/10-hcimig-vlan.netdev "a tag typed with leading zeros is the number"
has "Name=vlan105" $D/10-hcimig-static.network "the address sits on the VLAN"
has "Address=198.51.100.7/24" $D/10-hcimig-static.network "the address"
is "$(printf '%s\n' "$out" | sed -n 2p)" "bond0 vlan105" "made: the bond and the VLAN"
# Stand-in cards: the bond gets the first one's own address, also when that
# card is already in a bond (its own address is then kept aside by the kernel).
S=/tmp/sysnet; rm -rf $S; mkdir -p $S/eno1/device $S/eno1/bonding_slave $S/eno2/device $S/lo
echo 02:00:00:00:00:99 > $S/eno1/address; echo 02:00:00:00:00:01 > $S/eno1/bonding_slave/perm_hwaddr; echo 02:00:00:00:00:02 > $S/eno2/address
rm -rf "$D"; HCIMIG_SYSNET=$S bash "$L/net-files" --dir "$D" --bond "eno2 eno1" >/dev/null
has "MACAddress=02:00:00:00:00:02" $D/10-hcimig-bond.netdev "the bond takes the address of the first card named"
rm -rf "$D"; HCIMIG_SYSNET=$S bash "$L/net-files" --dir "$D" --bond "en* eth*" >/dev/null
has "MACAddress=02:00:00:00:00:01" $D/10-hcimig-bond.netdev "cards by pattern: the first found, by its own address, not the one a bond gave it"

# One pattern can be several cards; one card's name cannot be a bond.
rm -rf "$D"; HCIMIG_SYSNET=$S bash "$L/net-files" --dir "$D" --bond "en*" >/dev/null && has "Name=en*" $D/10-hcimig-bond-cards.network "one pattern as the cards of a bond" || fail "one pattern as the cards of a bond was refused"
rm -rf "$D"; HCIMIG_SYSNET=$S bash "$L/net-files" --dir "$D" --bond "eno1" >/dev/null 2>&1 && fail "a bond of one named card was taken" || ok "a bond of one named card is refused"

out=$(nf --bond "en* eth*" --bond-mode backup)
has "Mode=active-backup" $D/10-hcimig-bond.netdev "active-backup"
has "Name=en* eth*" $D/10-hcimig-bond-cards.network "cards by pattern"
has "Name=bond0" $D/10-hcimig-address.network "DHCP on the bond"
[ ! -e $D/10-hcimig-vlan.netdev ] && ok "no tag: no VLAN device" || fail "a VLAN appeared"

nf --nic eno1 --ip 192.0.2.9/24 >/dev/null; bash "$L/net-files" --dir "$D" >/dev/null
is "$(files)" "" "called with nothing: the files of the call before are gone (plain DHCP again)"

for bad in "--vlan 4095" "--vlan 0" "--vlan x" "--bond eno1" "--bond eno1,eno2 --bond-mode fast"; do
  nf --nic eno1 --ip 192.0.2.9/24 >/dev/null
  if bash "$L/net-files" --dir "$D" $bad >/tmp/bad.out 2>&1; then fail "accepted: $bad"; else
    [ "$(files)" = "10-hcimig-static.network " ] && grep -q "net-files: " /tmp/bad.out && ok "refused with a reason, nothing touched: $bad" || fail "refused $bad but left $(files) / $(cat /tmp/bad.out)"
  fi
done

# --- load-config -------------------------------------------------------
mkdir -p /var/lib/hcimig /usr/lib/hcimig
mount -t tmpfs none /var/lib/hcimig || { echo "FAIL cannot mount a stand-in data disk"; exit 1; }
printf '#!/bin/sh\nexit 0\n' > /usr/lib/hcimig/data-disk; chmod +x /usr/lib/hcimig/data-disk
mkdir -p /tmp/bin; printf '#!/bin/sh\nexit 2\n' > /tmp/bin/blkid; chmod +x /tmp/bin/blkid
printf '#!/bin/sh\nexit 0\n' > /tmp/bin/udevadm; chmod +x /tmp/bin/udevadm
printf '#!/bin/sh\nexit 0\n' > /tmp/bin/sleep; chmod +x /tmp/bin/sleep
run() { rm -rf /run/hcimig /run/systemd/network; PATH=/tmp/bin:$PATH HCIMIG_CMDLINE="$1" bash "$L/load-config"; }
N=/run/systemd/network; saved=/var/lib/hcimig/console-settings.json

run "hcimig.mode=source hcimig.vlan=30 hcimig.nic=eno3"
has "Name=eno3" $N/10-hcimig-under-vlan.network "command line: the tag on the named card"
has "DHCP=yes" $N/10-hcimig-address.network "and DHCP on the VLAN"
is "$(cat /run/hcimig/net-devs)" "vlan30" "the device made is noted for the console"

run "hcimig.mode=receiver hcimig.bond=eno1,eno2 hcimig.vlan=40 hcimig.ip=192.0.2.77/24 hcimig.gw=192.0.2.1 hcimig.dns=192.0.2.53"
has "Mode=802.3ad" $N/10-hcimig-bond.netdev "a bond without a mode named: LACP"
has "Address=192.0.2.77/24" $N/10-hcimig-static.network "the address on top"
has "Name=vlan40" $N/10-hcimig-static.network "on the VLAN"
is "$(cat /run/hcimig/net-devs)" "bond0 vlan40" "both devices noted"
is "$(cat /etc/resolv.conf)" "nameserver 192.0.2.53" "the DNS server is used"

run "hcimig.mode=receiver hcimig.vlan=9999 hcimig.ip=192.0.2.77/24"
is "$(ls $N 2>/dev/null | tr '\n' ' ')" "" "a tag that cannot be: no file at all, DHCP on every card"
grep -q "was not used (the VLAN tag must be a number from 1 to 4094" /run/hcimig/net-from.txt && ok "and the reason is noted" || fail "no reason noted: $(cat /run/hcimig/net-from.txt 2>/dev/null)"

run "hcimig.mode=receiver"
is "$(ls $N 2>/dev/null | tr '\n' ' ')" "" "nothing set: no file (DHCP on every card)"

# A manager: what its console kept comes back, VLAN and bond included.
echo '{"net":"static","ip":"192.0.2.50/24","gw":"192.0.2.1","vlan":"20","bond":"eno1 eno2","bond_mode":"backup"}' > "$saved"
run "hcimig.mode=manager"
has "Mode=active-backup" $N/10-hcimig-bond.netdev "manager: the kept bond and its mode"
has "Id=20" $N/10-hcimig-vlan.netdev "the kept tag"
has "Address=192.0.2.50/24" $N/10-hcimig-static.network "the kept address"
echo '{"net":"dhcp","nic":"fe:fc:fe:00:00:aa","vlan":"20"}' > "$saved"
run "hcimig.mode=manager hcimig.ip=198.51.100.1/24"
is "$(ls $N | tr '\n' ' ')" "10-hcimig-static.network " "the command line's address wins over a kept VLAN: nothing of it is used"
run "hcimig.mode=manager"
has "MACAddress=fe:fc:fe:00:00:aa" $N/10-hcimig-under-vlan.network "manager: DHCP on a kept VLAN, on the card it was set on"
has "DHCP=yes" $N/10-hcimig-address.network "DHCP there"
echo '{"net":"dhcp"}' > "$saved"
run "hcimig.mode=manager"
is "$(ls $N 2>/dev/null | tr '\n' ' ')" "" "manager: plain DHCP kept: no file"

# --- the console menu keeps them ----------------------------------------
( source /src/bootimg/rootfs/usr/bin/hcimig-menu 2>/dev/null; mode=manager; keep_net static 203.0.113.7/24 203.0.113.1 "" "" 20 "eno1 eno2" lacp ) > /tmp/menu.out 2>&1
is "$(jq -c 'del(.set_at)' "$saved")" '{"net":"static","ip":"203.0.113.7/24","gw":"203.0.113.1","vlan":"20","bond":"eno1 eno2","bond_mode":"lacp"}' "menu: address, tag and bond kept"
( source /src/bootimg/rootfs/usr/bin/hcimig-menu 2>/dev/null; mode=manager; keep_net dhcp "" "" "" fe:fc:fe:00:00:aa 30 "" "" ) > /tmp/menu.out 2>&1
is "$(jq -c 'del(.set_at)' "$saved")" '{"net":"dhcp","nic":"fe:fc:fe:00:00:aa","vlan":"30"}' "menu: DHCP on a VLAN kept with its card"
( source /src/bootimg/rootfs/usr/bin/hcimig-menu 2>/dev/null; mode=manager; keep_net dhcp ) > /tmp/menu.out 2>&1
is "$(jq -c 'del(.set_at)' "$saved")" '{"net":"dhcp"}' "menu: plain DHCP kept as before"
( source /src/bootimg/rootfs/usr/bin/hcimig-menu 2>/dev/null; mode=collector; keep_net static 203.0.113.9/24 "" "" "" 20 "" "" ) > /tmp/menu.out 2>&1
grep -q "Not kept" /tmp/menu.out && [ ! -e /run/hcimig/console-net.json ] && ok "menu: a collector says that a VLAN is not kept" || fail "collector: $(cat /tmp/menu.out)"

[ "$FAILS" = 0 ] && echo PASS || { echo "FAILED: $FAILS"; exit 1; }
