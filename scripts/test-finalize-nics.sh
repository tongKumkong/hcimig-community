#!/bin/sh
# Test the network-card part of bootimg/rootfs/usr/lib/hcimig/finalize.sh in
# a container (the script needs bash 4+ and jq):
#   scripts/test-finalize-nics.sh
# The block between "# BEGIN nics" and "# END nics" runs against a directory
# standing in for the mounted root of a migrated Linux system. The new VM's
# own network cards are given through HCIMIG_LOCAL_MACS. Nothing outside the
# container is written; the repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-nics.sh --inside
fi
command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
command -v jq >/dev/null 2>&1 || { echo "FAIL jq is not available in the test container"; exit 1; }

set +e -u   # as finalize.sh runs: no -e
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/nics-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
OUT=$T/out.txt; FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
WARNINGS=0; CUR=nics
log()  { echo "[finalize] $*"; }
warn() { echo "[finalize] WARN: $*"; WARNINGS=$((WARNINGS+1)); }
mark() { :; }
fact() { local s=$1 k=$2; shift 2; echo "##hcimig step=$s status=fact key=$k msg=$*"; }
label_like() { :; }
eval "$(sed -n '/^edit_inplace() {/,/^}/p; /^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p; /^win_put() {/,/^}/p' "$FIN")"
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
eval "$(sed -n '/^# BEGIN kernels/,/^# END kernels/p' "$FIN")"
eval "$(sed -n '/^# BEGIN nics/,/^# END nics/p' "$FIN")"
eval "$(sed -n '/^# BEGIN guestaddrs/,/^# END guestaddrs/p' "$FIN")"   # what the last line says of the addresses
type fix_nics >/dev/null 2>&1 && ok "the nics block loads on its own" || { fail "block not found"; exit 1; }
has()  { grep -qF -- "$1" "$2" && ok "$3" || fail "$3 (missing: $1)"; }
lacks(){ grep -qF -- "$1" "$2" && fail "$3 (found: $1)" || ok "$3"; }

guest() { # a fresh guest root with a netplan file that pins the old address
  R=$T/root.$1; mkdir -p "$R/etc/udev/rules.d" "$R/etc/netplan"
  printf 'network:\n  ethernets:\n    ens160:\n      match:\n        macaddress: "00:50:56:AA:BB:01"\n      set-name: ens160\n      dhcp4: true\n' > "$R/etc/netplan/50-cloud-init.yaml"
  echo 'SUBSYSTEM=="net", ATTR{address}=="00:50:56:aa:bb:01", NAME="eth0"' > "$R/etc/udev/rules.d/70-persistent-net.rules"
  JOB=$T/job.$1.json
}

# 1. Agent inside the guest: real interface name, one card each side.
guest a; echo '{"machine":{"nics":[{"name":"ens160","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:33" fix_nics > "$OUT" 2>&1
[ -z "$NICS_SKIP" ] && ok "one card: not skipped" || fail "one card: skipped: $NICS_SKIP"
has 'ATTR{address}=="fe:fc:fe:11:22:33"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "the name is pinned to the new VM's address"
has 'NAME="ens160"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "the old interface name is kept"
has 'fe:fc:fe:11:22:33' "$R/etc/netplan/50-cloud-init.yaml" "netplan now matches the new address"
lacks '00:50:56' "$R/etc/netplan/50-cloud-init.yaml" "the old address is gone from netplan"
[ ! -s "$R/etc/udev/rules.d/70-persistent-net.rules" ] && ok "old persistent-net rules cleared" || fail "old persistent-net rules still there"
[ "$WARNINGS" = 0 ] && ok "no warning" || fail "unexpected warning"

# 1b. The new VM has one card more for the time of the copy (option copy_mac), which its
#     system never sees: it is nobody's counterpart, wherever it sits among the cards.
n=0; for macs in "fe:fc:fe:11:22:33 fe:fc:fe:11:22:99" "fe:fc:fe:11:22:99 fe:fc:fe:11:22:33"; do
  n=$((n+1)); guest a$n; echo '{"machine":{"nics":[{"name":"ens160","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
  OPT=([copy_mac]="FE:FC:FE:11:22:99"); HCIMIG_LOCAL_MACS=$macs fix_nics > "$OUT" 2>&1
  has 'ATTR{address}=="fe:fc:fe:11:22:33"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "a card for the copy ($n): the system's own card is pinned"
  has 'fe:fc:fe:11:22:33' "$R/etc/netplan/50-cloud-init.yaml" "a card for the copy ($n): netplan matches the system's own card"
  lacks '11:22:99' "$OUT" "a card for the copy ($n): it is not spoken of"
  ! grep -rq '11:22:99' "$R/etc" && ok "a card for the copy ($n): it is in no file" || fail "a card for the copy ($n): $(grep -r '11:22:99' "$R/etc")"
done
OPT=()

# 2. VM read through its platform: the label is not an interface name.
guest b; echo '{"machine":{"nics":[{"name":"Network adapter 1","mac":"00:50:56:AA:BB:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:44" fix_nics > "$OUT" 2>&1
lacks 'Network adapter' "$R/etc/udev/rules.d/70-hcimig-net.rules" "a platform label is never written as an interface name"
has 'NAME="ens160"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "the card gets the name the system's own settings use"
has 'fe:fc:fe:11:22:44' "$R/etc/netplan/50-cloud-init.yaml" "the address is still updated in netplan"

# 2b. A label and no settings that name a card: nothing is pinned.
guest b2; rm -f "$R"/etc/netplan/* "$R/etc/udev/rules.d/70-persistent-net.rules"; echo '{"machine":{"nics":[{"name":"Network adapter 1","mac":"00:50:56:AA:BB:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:44" fix_nics > "$OUT" 2>&1
[ ! -e "$R/etc/udev/rules.d/70-hcimig-net.rules" ] && ok "a label with no settings to go by: no rule written" || fail "wrote a rule without a name to go by"
has "name no network card" "$OUT" "and the record says that the system's own settings name no card"
# With udev's list of names from before: that is the name the card had.
guest b2l; rm -f "$R"/etc/netplan/*; echo '{"machine":{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:AA:BB:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:44" fix_nics > "$OUT" 2>&1
has 'ATTR{address}=="fe:fc:fe:11:22:44", ATTR{type}=="1", NAME="eth0"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "no settings, but udev's own list knows the card: its name there is kept"
# The lab case: netplan present but with an empty list of cards.
guest b3; rm -f "$R/etc/udev/rules.d/70-persistent-net.rules"; printf 'network:\n    ethernets: {}\n    version: 2\n' > "$R/etc/netplan/50-cloud-init.yaml"; echo '{"machine":{"nics":[{"name":"Network adapter 1","mac":"00:50:56:AA:BB:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:44" fix_nics > "$OUT" 2>&1
[ ! -e "$R/etc/udev/rules.d/70-hcimig-net.rules" ] && ok "empty netplan (ethernets: {}): nothing pinned" || fail "a rule was written from an empty netplan"
has "name no network card" "$OUT" "empty netplan: said in the record"

# 3. Fewer cards on the new VM than on the source: paired in order, warned.
guest c; echo '{"machine":{"nics":[{"name":"eth0","mac":"00:50:56:aa:bb:01"},{"name":"eth1","mac":"00:50:56:aa:bb:02"}]},"options":{}}' > "$JOB"
OPT=(); WARNINGS=0; HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:55" fix_nics > "$OUT" 2>&1
has 'NAME="eth0"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "the first card is paired"
lacks 'eth1' "$R/etc/udev/rules.d/70-hcimig-net.rules" "the card without a partner is left alone"
[ "$WARNINGS" = 1 ] && ok "a different number of cards is a warning" || fail "expected one warning, got $WARNINGS"

# 4. No card on the new VM: nothing to do, said so.
guest d; echo '{"machine":{"nics":[{"name":"eth0","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="" fix_nics > "$OUT" 2>&1
[ -n "$NICS_SKIP" ] && ok "no card: skipped with a reason ($NICS_SKIP)" || fail "no card: not skipped"

# 5. Keep the source's addresses: names pinned to the same addresses.
guest e; echo '{"machine":{"nics":[{"name":"eth0","mac":"00:50:56:aa:bb:01"}]},"options":{"keep_mac":"1"}}' > "$JOB"
OPT=([keep_mac]=1); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:66" fix_nics > "$OUT" 2>&1
has 'ATTR{address}=="00:50:56:aa:bb:01"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "keep-MAC pins the source's own address"

# 6. Powered-off source read from the boot image (seen on the lab): the
#    image called the card ens18, the system's netplan says ens160 and
#    matches by name only. The name from the settings must win.
guest f; printf 'network:\n    ethernets:\n        ens160:\n            dhcp4: true\n    version: 2\n' > "$R/etc/netplan/50-cloud-init.yaml"
echo '{"machine":{"boot_image":true,"nics":[{"name":"ens18","mac":"fe:fc:fe:aa:00:01"}]},"options":{}}' > "$JOB"
OPT=(); WARNINGS=0; HCIMIG_LOCAL_MACS="fe:fc:fe:aa:00:02" fix_nics > "$OUT" 2>&1
has 'NAME="ens160"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "boot-image source: the card keeps the name from the system's settings"
lacks 'ens18' "$R/etc/udev/rules.d/70-hcimig-net.rules" "boot-image source: the image's own name is not pinned"
has 'ATTR{address}=="fe:fc:fe:aa:00:02"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "boot-image source: pinned to the new VM's address"
has 'card 1 is "ens160"' "$OUT" "the change of name is said in the log"
[ "$WARNINGS" = 0 ] && ok "no warning" || fail "unexpected warning"

# 7. Boot-image source on the same kind of hardware: the reported name is
#    already the one in the settings; nothing is swapped.
guest g; printf 'network:\n  ethernets:\n    ens18:\n      dhcp4: true\n' > "$R/etc/netplan/01.yaml"; rm -f "$R/etc/netplan/50-cloud-init.yaml"
echo '{"machine":{"boot_image":true,"nics":[{"name":"ens18","mac":"fe:fc:fe:aa:00:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:aa:00:02" fix_nics > "$OUT" 2>&1
has 'NAME="ens18"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "same name on both sides: kept"
lacks 'own network settings' "$OUT" "and nothing is reported as renamed"

# 8. Agent inside a running system: its name is the truth even when stale
#    settings mention another card.
guest h; printf 'network:\n  ethernets:\n    ens3:\n      dhcp4: true\n' > "$R/etc/netplan/50-cloud-init.yaml"
echo '{"machine":{"nics":[{"name":"eth0","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:77" fix_nics > "$OUT" 2>&1
has 'NAME="eth0"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "running source: the reported name is kept"
lacks 'ens3' "$R/etc/udev/rules.d/70-hcimig-net.rules" "running source: a name from stale settings is not used"

# 9. Two cards read through the platform; the settings list them in the
#    other order and carry a bond: cards pair in natural order.
guest i; cat > "$R/etc/netplan/50-cloud-init.yaml" <<'YAML'
network:
  version: 2
  ethernets:
    ens192:
      dhcp4: false
    ens160:
      dhcp4: false
  bonds:
    bond0:
      interfaces: [ens160, ens192]
      addresses: [192.0.2.10/24]
YAML
echo '{"machine":{"nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:bb:01"},{"name":"Network adapter 2","mac":"00:50:56:aa:bb:02"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" fix_nics > "$OUT" 2>&1
grep -q 'ATTR{address}=="fe:fc:fe:00:00:01".*NAME="ens160"' "$R/etc/udev/rules.d/70-hcimig-net.rules" && ok "first card takes ens160" || fail "first card did not take ens160"
grep -q 'ATTR{address}=="fe:fc:fe:00:00:02".*NAME="ens192"' "$R/etc/udev/rules.d/70-hcimig-net.rules" && ok "second card takes ens192" || fail "second card did not take ens192"
lacks 'bond0' "$R/etc/udev/rules.d/70-hcimig-net.rules" "the bond is not taken for a card"

# 9b. A running server with a bond, read by its agent: each card has the
#     address it was built with (the agent asks the driver: the system shows
#     the bond's for both), and the files that name it follow it.
guest i2; rm -f "$R"/etc/netplan/*; NS=$R/etc/sysconfig/network-scripts; NM=$R/etc/NetworkManager/system-connections; mkdir -p "$NS" "$NM"
printf 'DEVICE=bond0\nTYPE=Bond\nBONDING_MASTER=yes\nIPADDR=192.0.2.10\nPREFIX=24\nBONDING_OPTS="mode=1 miimon=100"\n' > "$NS/ifcfg-bond0"
for c in 0 1; do printf 'NAME=eth%s\nHWADDR=00:50:56:AA:BB:0%s\nMASTER=bond0\nSLAVE=yes\nONBOOT=yes\n' $c $((c+1)) > "$NS/ifcfg-eth$c"
  printf '[connection]\nid=leg%s\ntype=ethernet\nmaster=bond1\nslave-type=bond\n[ethernet]\nmac-address=00:50:56:AA:BB:0%s\n' $c $((c+1)) > "$NM/leg$c.nmconnection"; done
echo '{"machine":{"nics":[{"name":"eth0","mac":"00:50:56:aa:bb:01"},{"name":"eth1","mac":"00:50:56:aa:bb:02","used_mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" fix_nics > "$OUT" 2>&1
for c in 0 1; do has "HWADDR=fe:fc:fe:00:00:0$((c+1))" "$NS/ifcfg-eth$c" "bond, ifcfg: eth$c has its own new address"
  has "mac-address=fe:fc:fe:00:00:0$((c+1))" "$NM/leg$c.nmconnection" "bond, NetworkManager: leg$c has its own new address"; done
OPT=([keep_mac]=1); fix_nics > "$OUT" 2>&1
[ "$(grep -c 'ATTR{address}=="00:50:56:aa:bb:0[12]"' "$R/etc/udev/rules.d/70-hcimig-net.rules")" = 2 ] && ok "bond, same MAC addresses: two cards, two addresses" || fail "bond, same MAC addresses: $(cat "$R/etc/udev/rules.d/70-hcimig-net.rules")"

# 10. Where the names are read from, one settings style at a time.
names() { guest_nic_names | tr '\n' ' ' | sed 's/ $//'; }
guest j; rm -f "$R"/etc/netplan/*
[ -z "$(names)" ] && ok "no settings: no names" || fail "names from nothing: $(names)"
printf 'network:\n  ethernets:\n    lan:\n      match:\n        macaddress: "00:11:22:33:44:55"\n      set-name: eth7\n    "eno1":\n      dhcp4: true\n  vlans:\n    vlan10:\n      id: 10\n      link: eno1\n' > "$R/etc/netplan/a.yaml"
[ "$(names)" = "eno1 eth7" ] && ok "netplan: keys under ethernets, set-name wins, vlans ignored" || fail "netplan names: $(names)"
rm -f "$R"/etc/netplan/*; mkdir -p "$R/etc/sysconfig/network-scripts"
printf 'DEVICE="eth1"\nBOOTPROTO=dhcp\n' > "$R/etc/sysconfig/network-scripts/ifcfg-eth1"
printf 'BOOTPROTO=dhcp\n' > "$R/etc/sysconfig/network-scripts/ifcfg-eth0"
printf 'DEVICE=lo\n' > "$R/etc/sysconfig/network-scripts/ifcfg-lo"
printf 'DEVICE=bond0\n' > "$R/etc/sysconfig/network-scripts/ifcfg-bond0"
printf 'DEVICE=eth0.100\nVLAN=yes\n' > "$R/etc/sysconfig/network-scripts/ifcfg-eth0.100"
printf 'DEVICE=eth9\n' > "$R/etc/sysconfig/network-scripts/ifcfg-eth9.bak"
[ "$(names)" = "eth0 eth1" ] && ok "ifcfg: DEVICE or the file name; loopback, bond, VLAN and backups ignored" || fail "ifcfg names: $(names)"
rm -rf "$R/etc/sysconfig"; mkdir -p "$R/etc/NetworkManager/system-connections" "$R/etc/network" "$R/etc/systemd/network"
printf '[connection]\nid=lan\ntype=ethernet\ninterface-name=enp1s0\n' > "$R/etc/NetworkManager/system-connections/lan.nmconnection"
printf '[connection]\nid=wifi\ntype=wifi\ninterface-name=wlp2s0\n' > "$R/etc/NetworkManager/system-connections/wifi.nmconnection"
[ "$(names)" = "enp1s0" ] && ok "NetworkManager: wired connections only" || fail "NetworkManager names: $(names)"
rm -rf "$R/etc/NetworkManager"
printf 'auto lo\niface lo inet loopback\nauto eth10\niface eth10 inet static\n  address 192.0.2.5/24\niface eth2 inet dhcp\n' > "$R/etc/network/interfaces"
[ "$(names)" = "eth2 eth10" ] && ok "ifupdown: iface lines, natural order (eth2 before eth10)" || fail "ifupdown names: $(names)"
rm -f "$R/etc/network/interfaces"
printf '[Match]\nName=en*\n[Network]\nDHCP=yes\n' > "$R/etc/systemd/network/10-any.network"
printf '[Match]\nName=ens5\n[Network]\nDHCP=yes\n' > "$R/etc/systemd/network/20-ens5.network"
[ "$(names)" = "ens5" ] && ok "systemd-networkd: exact names only, patterns ignored" || fail "networkd names: $(names)"

# 11. An image file was sent (hcimig agent --image): the source reports no
#     cards. A Red Hat 9 keyfile bound to ens192 by name: this VM's card
#     takes that name.
guest k; rm -f "$R"/etc/netplan/* "$R/etc/udev/rules.d/70-persistent-net.rules"; mkdir -p "$R/etc/NetworkManager/system-connections"
printf '[connection]\nid=ens192\ntype=ethernet\ninterface-name=ens192\n\n[ipv4]\naddress1=192.0.2.50/24,192.0.2.1\nmethod=manual\n' > "$R/etc/NetworkManager/system-connections/ens192.nmconnection"
echo '{"machine":{"platform":"image","nics":null},"options":{}}' > "$JOB"
OPT=(); WARNINGS=0; HCIMIG_LOCAL_MACS="fe:fc:fe:5a:0b:01" fix_nics > "$OUT" 2>&1
has 'ATTR{address}=="fe:fc:fe:5a:0b:01", ATTR{type}=="1", NAME="ens192"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "image source: the card takes the keyfile's name"
has 'takes the name "ens192"' "$OUT" "image source: said in the log"
[ "$WARNINGS" = 0 ] && ok "image source: no warning about the number of cards" || { fail "image source: unexpected warning"; cat "$OUT"; }

# 12. The same with a Red Hat 8 ifcfg file that also names the old card's
#     address (HWADDR): the address is moved to this VM's card, or
#     NetworkManager would leave the settings unused.
guest l; rm -f "$R"/etc/netplan/*; mkdir -p "$R/etc/sysconfig/network-scripts"
printf 'TYPE=Ethernet\nBOOTPROTO=none\nNAME=ens192\nDEVICE=ens192\nONBOOT=yes\nIPADDR=192.0.2.50\nPREFIX=24\nHWADDR=00:50:56:A1:B2:C3\n' > "$R/etc/sysconfig/network-scripts/ifcfg-ens192"
printf 'DEVICE=ens224\nHWADDR=00:50:56:a1:b2:c4\n' > "$R/etc/sysconfig/network-scripts/ifcfg-ens224"
echo '{"machine":{"platform":"image"},"options":{}}' > "$JOB"
OPT=(); WARNINGS=0; HCIMIG_LOCAL_MACS="fe:fc:fe:5a:0b:01" fix_nics > "$OUT" 2>&1
has 'NAME="ens192"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "ifcfg: the first card takes ens192"
has 'HWADDR=fe:fc:fe:5a:0b:01' "$R/etc/sysconfig/network-scripts/ifcfg-ens192" "ifcfg: HWADDR now names this VM's card"
lacks '00:50:56:A1:B2:C3' "$R/etc/sysconfig/network-scripts/ifcfg-ens192" "ifcfg: the old address is gone"
has 'HWADDR=00:50:56:a1:b2:c4' "$R/etc/sysconfig/network-scripts/ifcfg-ens224" "ifcfg: a card without a partner here is left alone"
lacks 'ens224' "$R/etc/udev/rules.d/70-hcimig-net.rules" "ifcfg: only as many names as this VM has cards"
[ "$(guest_mac_for ens192)" = "fe:fc:fe:5a:0b:01" ] && ok "guest_mac_for reads HWADDR" || fail "guest_mac_for: $(guest_mac_for ens192)"
mkdir -p "$R/etc/NetworkManager/system-connections"; printf '[connection]\ninterface-name=ens256\ntype=ethernet\n[ethernet]\nmac-address=00:50:56:AA:00:09\n' > "$R/etc/NetworkManager/system-connections/x.nmconnection"
[ "$(guest_mac_for ens256)" = "00:50:56:aa:00:09" ] && ok "guest_mac_for reads a keyfile's mac-address" || fail "guest_mac_for keyfile: $(guest_mac_for ens256)"

# 13. A card list given without old addresses: no "null" is searched for
#     and replaced in the settings.
guest m; printf 'network:\n  ethernets:\n    ens160:\n      dhcp4: true\n# /dev/null\n' > "$R/etc/netplan/50-cloud-init.yaml"
echo '{"machine":{"nics":[]},"options":{}}' > "$JOB"
OPT=([nics]='[{"name":"ens160","mac":"fe:fc:fe:00:00:09"}]'); fix_nics > "$OUT" 2>&1
has '# /dev/null' "$R/etc/netplan/50-cloud-init.yaml" "no old address: nothing else in the settings is replaced"

# 14. Red Hat / CentOS 5 (udev 095, kudzu). Seen on the lab: the naming
#     rule was misread (every device got the name, the loopback device
#     included) and kudzu renamed ifcfg-eth0 to ifcfg-eth0.bak.
oldguest() { # name: a fresh root of an old Red Hat style system with one card
  R=$T/root.$1; mkdir -p "$R/etc/sysconfig/network-scripts" "$R/etc/sysconfig/networking/devices" "$R/sbin" "$R/lib/modules/2.6.18-164.el5"
  printf 'DEVICE=eth0\nBOOTPROTO=static\nHWADDR=00:50:56:AA:BB:01\nIPADDR=192.0.2.10\nONBOOT=yes\n' > "$R/etc/sysconfig/network-scripts/ifcfg-eth0"
  cp "$R/etc/sysconfig/network-scripts/ifcfg-eth0" "$R/etc/sysconfig/networking/devices/ifcfg-eth0"
  printf -- '-\nclass: OTHER\nbus: PCI\ndetached: 0\ndriver: i2c-piix4\ndesc: "Intel Corporation 82371AB/EB/MB PIIX4 ACPI"\n-\nclass: NETWORK\nbus: PCI\ndetached: 0\ndevice: eth0\ndriver: pcnet32\ndesc: "Advanced Micro Devices [AMD] 79c970 [PCnet32 LANCE]"\nnetwork.hwaddr: 00:50:56:aa:bb:01\nvendorId: 1022\ndeviceId: 2000\n-\nclass: VIDEO\nbus: PCI\ndetached: 0\ndriver: vmware\ndesc: "VMware SVGA II Adapter"\n' > "$R/etc/sysconfig/hwconf"
  printf 'alias eth0 pcnet32\nalias scsi_hostadapter mptbase\nalias eth1 pcnet32\n' > "$R/etc/modprobe.conf"
  printf '# pci module         vendor     device     subvendor  subdevice  class      class_mask driver_data\npcnet32              0x00001022 0x00002000 0xffffffff 0xffffffff 0x00000000 0x00000000 0x0\ne1000                0x00008086 0x0000100e 0xffffffff 0xffffffff 0x00000000 0x00000000 0x0\n' > "$R/lib/modules/2.6.18-164.el5/modules.pcimap"
  JOB=$T/job.$1.json; echo '{"machine":{"boot_image":true,"nics":[{"name":"ens18","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
}
oldguest el5; mkdir -p "$R/etc/udev/rules.d"; printf 'udevd 095: KERNEL SUBSYSTEM DRIVER SYSFS{ ENV{ NAME\n' > "$R/sbin/udevd"
guest_udev_old && ok "udev 095 is told apart as too old for the rule" || fail "udev 095 not seen as old"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:b7:da:f9" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:b7:da:f9=8086:100e" fix_nics > "$OUT" 2>&1
[ -z "$NICS_SKIP" ] && ok "old udev: the card is not skipped" || fail "old udev: skipped: $NICS_SKIP"
[ ! -e "$R/etc/udev/rules.d/70-hcimig-net.rules" ] && ok "old udev: no naming rule is written" || fail "old udev: a rule it cannot read was written"
has 'HWADDR=fe:fc:fe:b7:da:f9' "$R/etc/sysconfig/network-scripts/ifcfg-eth0" "old udev: ifcfg-eth0 carries the new address"
has 'IPADDR=192.0.2.10' "$R/etc/sysconfig/network-scripts/ifcfg-eth0" "old udev: the fixed address is still there"
has 'HWADDR=fe:fc:fe:b7:da:f9' "$R/etc/sysconfig/networking/devices/ifcfg-eth0" "the copy under sysconfig/networking carries the new address too"
# kudzu's list: the card's record now describes this VM's card (what kudzu
# compares: name, driver, PCI ids, address), so kudzu neither takes the
# settings away (release 5) nor shows its new-hardware screen at every
# start (releases 3 and 4, seen on CentOS 3.9 with the record taken out).
has 'class: NETWORK' "$R/etc/sysconfig/hwconf" "kudzu's list still has a record for the card"
has 'network.hwaddr: fe:fc:fe:b7:da:f9' "$R/etc/sysconfig/hwconf" "kudzu's list: the record carries the new address"
lacks '00:50:56:aa:bb:01' "$R/etc/sysconfig/hwconf" "kudzu's list: the old address is gone"
has 'driver: e1000' "$R/etc/sysconfig/hwconf" "kudzu's list: the record names the driver of this VM's card"
lacks 'driver: pcnet32' "$R/etc/sysconfig/hwconf" "kudzu's list: the old card's driver is gone"
has 'vendorId: 8086' "$R/etc/sysconfig/hwconf" "kudzu's list: vendor id of this VM's card"
has 'deviceId: 100e' "$R/etc/sysconfig/hwconf" "kudzu's list: device id of this VM's card"
has 'device: eth0' "$R/etc/sysconfig/hwconf" "kudzu's list: the name is kept"
has 'class: OTHER' "$R/etc/sysconfig/hwconf" "kudzu's list keeps its other records (before)"
has 'VMware SVGA II Adapter' "$R/etc/sysconfig/hwconf" "kudzu's list keeps its other records (after)"
[ "$(grep -c '^-$' "$R/etc/sysconfig/hwconf")" = 3 ] && ok "kudzu's list is still well formed" || fail "kudzu's list: $(grep -c '^-$' "$R/etc/sysconfig/hwconf") record separators"
has 'alias eth0 e1000' "$R/etc/modprobe.conf" "the card's driver alias names the driver for this VM's card"
has 'alias eth1 pcnet32' "$R/etc/modprobe.conf" "another card's alias is left alone"
has 'alias scsi_hostadapter mptbase' "$R/etc/modprobe.conf" "other alias lines are left alone"
has 'udev is older than version 098' "$OUT" "the record says why no rule was written"
case "$NICS_DONE" in *"udev older than 098"*) ok "the step's result says so too" ;; *) fail "step result: $NICS_DONE" ;; esac

# 15. Red Hat / CentOS 3: no udev at all. Before, the whole step was skipped
#     and ifcfg-eth0 kept the old card's address.
oldguest el3; mv "$R/etc/modprobe.conf" "$R/etc/modules.conf"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:50:99:1d" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:50:99:1d=8086:100E" fix_nics > "$OUT" 2>&1
[ -z "$NICS_SKIP" ] && ok "no udev: the step is not skipped" || fail "no udev: skipped: $NICS_SKIP"
has 'HWADDR=fe:fc:fe:50:99:1d' "$R/etc/sysconfig/network-scripts/ifcfg-eth0" "no udev: ifcfg-eth0 carries the new address"
has 'alias eth0 e1000' "$R/etc/modules.conf" "no udev: modules.conf names the driver for this VM's card"
has 'network.hwaddr: fe:fc:fe:50:99:1d' "$R/etc/sysconfig/hwconf" "no udev: kudzu's list carries the new address"
[ ! -e "$R/etc/udev" ] && ok "no udev: no udev folder is created" || fail "a udev folder was created in a system without udev"

# 15b. kudzu of releases 3 and 4 writes addresses in capitals and takes a
#      card's driver and description from its own table; a second card of
#      the old machine that this VM does not have leaves the list; a record
#      without an address is found by its name.
oldguest el4k; mkdir -p "$R/usr/share/hwdata"
printf '0x8086\t0x100e\t"e1000"\t"Intel Corp.|82540EM Gigabit Ethernet Controller"\n0x8086\t0x100e\t0x1014\t0x0549\t"e1000"\t"IBM|other"\n' > "$R/usr/share/hwdata/pcitable"
printf -- '-\nclass: NETWORK\nbus: PCI\ndetached: 0\ndevice: eth0\ndriver: pcnet32\ndesc: "Advanced Micro Devices [AMD]|79c970 [PCnet LANCE]"\nnetwork.hwaddr: 00:50:56:AA:BB:01\nvendorId: 1022\ndeviceId: 2000\nsubVendorId: 1022\nsubDeviceId: 2000\npciType: 1\n-\nclass: NETWORK\nbus: PCI\ndetached: 0\ndevice: eth1\ndriver: pcnet32\ndesc: "second card"\nnetwork.hwaddr: 00:50:56:AA:BB:02\nvendorId: 1022\ndeviceId: 2000\n-\nclass: MOUSE\nbus: PSAUX\ndetached: 0\ndevice: psaux\ndriver: generic3ps/2\ndesc: "Generic 3 Button Mouse (PS/2)"\n' > "$R/etc/sysconfig/hwconf"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:49:76:f0" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:49:76:f0=8086:100e:1af4:1100" fix_nics > "$OUT" 2>&1
has 'network.hwaddr: FE:FC:FE:49:76:F0' "$R/etc/sysconfig/hwconf" "kudzu 1.1: the new address is written in capitals, as the list had it"
has 'desc: "Intel Corp.|82540EM Gigabit Ethernet Controller"' "$R/etc/sysconfig/hwconf" "kudzu 1.1: the description comes from kudzu's own table"
has 'subVendorId: 1af4' "$R/etc/sysconfig/hwconf" "kudzu 1.1: subsystem vendor of this VM's card"
has 'subDeviceId: 1100' "$R/etc/sysconfig/hwconf" "kudzu 1.1: subsystem device of this VM's card"
has 'pciType: 1' "$R/etc/sysconfig/hwconf" "kudzu 1.1: the rest of the record is kept"
lacks 'device: eth1' "$R/etc/sysconfig/hwconf" "a card this VM does not have leaves kudzu's list"
lacks 'pcnet32' "$R/etc/sysconfig/hwconf" "nothing of the old cards' driver is left"
has 'Generic 3 Button Mouse' "$R/etc/sysconfig/hwconf" "the other records stay"
[ "$(grep -c '^class: NETWORK' "$R/etc/sysconfig/hwconf")" = 1 ] && ok "one network record for one card" || fail "network records: $(grep -c '^class: NETWORK' "$R/etc/sysconfig/hwconf")"
oldguest el3n; mv "$R/etc/modprobe.conf" "$R/etc/modules.conf"
printf -- '-\nclass: NETWORK\nbus: PCI\ndetached: 0\ndevice: eth0\ndriver: pcnet32\ndesc: "old"\nvendorId: 1022\ndeviceId: 2000\n' > "$R/etc/sysconfig/hwconf"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:31" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:00:00:31=8086:100e" fix_nics > "$OUT" 2>&1
has 'network.hwaddr: fe:fc:fe:00:00:31' "$R/etc/sysconfig/hwconf" "a record without an address is found by its name and gets the address"
has 'driver: e1000' "$R/etc/sysconfig/hwconf" "and the driver of this VM's card"
[ "$(grep -c '^class: NETWORK' "$R/etc/sysconfig/hwconf")" = 1 ] && ok "it is not taken out afterwards" || fail "the rewritten record was taken out"

# 15c. "Same MAC addresses": the address stays, the card is still another
#      model. Its record and its alias line get the new card's driver (the
#      card here still has its temporary address: it is found by its place).
oldguest el5keep; mkdir -p "$R/etc/udev/rules.d"; printf 'KERNEL SYSFS{\n' > "$R/sbin/udevd"
OPT=([keep_mac]=1); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:41" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:00:00:41=8086:100e" fix_nics > "$OUT" 2>&1
has 'network.hwaddr: 00:50:56:aa:bb:01' "$R/etc/sysconfig/hwconf" "same MAC: kudzu's record keeps the address"
has 'driver: e1000' "$R/etc/sysconfig/hwconf" "same MAC: kudzu's record names the new card's driver"
has 'deviceId: 100e' "$R/etc/sysconfig/hwconf" "same MAC: kudzu's record has the new card's id"
has 'alias eth0 e1000' "$R/etc/modprobe.conf" "same MAC: the alias line names the new card's driver"
has 'HWADDR=00:50:56:AA:BB:01' "$R/etc/sysconfig/network-scripts/ifcfg-eth0" "same MAC: ifcfg keeps its address"
OPT=()

# 16. A driver that this system's kernels do not have for the new card
#     (the job asked for rtl8139 cards): the alias is left as it is, and
#     the record says so.
oldguest nodrv; mkdir -p "$R/etc/udev/rules.d"; printf 'KERNEL SYSFS{\n' > "$R/sbin/udevd"
OPT=([nic_model]=rtl8139); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:07" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:00:00:07=10ec:8139" fix_nics > "$OUT" 2>&1
has 'alias eth0 pcnet32' "$R/etc/modprobe.conf" "no driver known for the new card: the alias is not guessed"
has 'left as it is' "$OUT" "and the record says the alias was left"

# 17. The same driver on both sides: nothing to change in the alias file.
oldguest same; mkdir -p "$R/etc/udev/rules.d"; printf 'KERNEL SYSFS{\n' > "$R/sbin/udevd"; sed -i 's/alias eth0 pcnet32/alias eth0 e1000/' "$R/etc/modprobe.conf"; cp "$R/etc/modprobe.conf" "$T/same.before"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:08" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:00:00:08=8086:100e" fix_nics > "$OUT" 2>&1
cmp -s "$T/same.before" "$R/etc/modprobe.conf" && ok "same driver: the alias file is untouched" || fail "same driver: the alias file changed"

# 18. An old udev that keeps its own list of names by address (SUSE 10):
#     the address is updated there, the list is not emptied.
oldguest suse10; mkdir -p "$R/etc/udev/rules.d"; printf 'KERNEL SYSFS{\n' > "$R/sbin/udevd"
echo 'SUBSYSTEM=="net", ACTION=="add", SYSFS{address}=="00:50:56:aa:bb:01", IMPORT="/lib/udev/rename_netiface %k eth0"' > "$R/etc/udev/rules.d/30-net_persistent_names.rules"
echo '# written by hcimig: keep the interface names' > "$R/etc/udev/rules.d/70-hcimig-net.rules"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:0a" HCIMIG_LOCAL_NIC_IDS="" fix_nics > "$OUT" 2>&1
has 'SYSFS{address}=="fe:fc:fe:00:00:0a"' "$R/etc/udev/rules.d/30-net_persistent_names.rules" "old udev: its own list of names gets the new address"
[ ! -e "$R/etc/udev/rules.d/70-hcimig-net.rules" ] && ok "old udev: a rule of an earlier run is removed" || fail "old udev: the earlier rule is still there"

# 19. A udev between 098 and 116 (no udevadm yet) knows ATTR: the rule is written.
guest mid; mkdir -p "$R/sbin"; printf 'KERNEL ATTR{ ATTRS{ DRIVERS\n' > "$R/sbin/udevd"
echo '{"machine":{"nics":[{"name":"ens160","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
guest_udev_old && fail "udev with ATTR taken for an old one" || ok "a udev that knows ATTR is not taken for an old one"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:55" fix_nics > "$OUT" 2>&1
has 'ATTR{address}=="fe:fc:fe:11:22:55"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "and gets the naming rule as before"

# 20. Red Hat's network service: LINKDELAY for cards that ask for an address at start.
guest ld; NS=$R/etc/sysconfig/network-scripts; mkdir -p "$NS"
printf 'check_link_down ()\n{\n delay=10\n [ -n "$LINKDELAY" ] && delay=$(($LINKDELAY * 2))\n}\n' > "$NS/network-functions"
printf 'DEVICE="eth0"\nBOOTPROTO="dhcp"\nONBOOT="yes"' > "$NS/ifcfg-eth0"          # no newline at the end
printf 'DEVICE=eth1\nBOOTPROTO=static\nIPADDR=192.0.2.5\nONBOOT=yes\n' > "$NS/ifcfg-eth1"
printf 'DEVICE=eth2\nBOOTPROTO=dhcp\nONBOOT=yes\nLINKDELAY=12\n' > "$NS/ifcfg-eth2"
printf 'DEVICE=eth3\nBOOTPROTO=dhcp\nONBOOT=no\n' > "$NS/ifcfg-eth3"
printf 'DEVICE=lo\nBOOTPROTO=dhcp\n' > "$NS/ifcfg-lo"
printf 'DEVICE=eth0\nBOOTPROTO=dhcp\nONBOOT=yes\n' > "$NS/ifcfg-eth0.bak"
OPT=(); nic_linkdelay > "$OUT" 2>&1
has 'LINKDELAY=30' "$NS/ifcfg-eth0" "a DHCP card started at boot gets LINKDELAY"
[ "$(grep -c . "$NS/ifcfg-eth0")" = 5 ] && [ "$(sed -n 3p "$NS/ifcfg-eth0")" = 'ONBOOT="yes"' ] && ok "added on lines of its own, after a last line without a newline" || fail "the file's last line was joined: $(cat "$NS/ifcfg-eth0")"
has 'added by hcimig' "$NS/ifcfg-eth0" "with a line that says who added it"
lacks 'LINKDELAY' "$NS/ifcfg-eth1" "a card with a fixed address is left alone"
[ "$(grep -c LINKDELAY "$NS/ifcfg-eth2")" = 1 ] && has 'LINKDELAY=12' "$NS/ifcfg-eth2" "a value that is there stays" || fail "a second LINKDELAY was written"
lacks 'LINKDELAY' "$NS/ifcfg-eth3" "a card not started at boot is left alone"
lacks 'LINKDELAY' "$NS/ifcfg-lo" "the loopback file is left alone"
lacks 'LINKDELAY' "$NS/ifcfg-eth0.bak" "a backup file is left alone"
has 'status=fact key=change msg=/etc/sysconfig/network-scripts/ifcfg-eth0: LINKDELAY=30 added' "$OUT" "the change is in the record"
OPT=(); nic_linkdelay > "$OUT" 2>&1
[ "$(grep -c LINKDELAY= "$NS/ifcfg-eth0")" = 1 ] && ok "a second run adds nothing" || fail "LINKDELAY written twice"
# 20b. Never for a bonding master, a bridge, a member card or an alias: there the setting is a plain sleep.
guest ld3; NS=$R/etc/sysconfig/network-scripts; mkdir -p "$NS"
printf 'LINKDELAY\n' > "$NS/network-functions"
printf 'DEVICE=bond0\nBOOTPROTO=dhcp\nONBOOT=yes\nBONDING_OPTS="mode=1 miimon=100"\n' > "$NS/ifcfg-bond0"
printf 'DEVICE=mgmt\nBOOTPROTO=dhcp\nONBOOT=yes\nBONDING_MASTER=yes\n' > "$NS/ifcfg-mgmt"
printf 'DEVICE=br0\nTYPE=Bridge\nBOOTPROTO=dhcp\nONBOOT=yes\n' > "$NS/ifcfg-br0"
printf 'DEVICE=eth1\nBOOTPROTO=dhcp\nONBOOT=yes\nBRIDGE=br0\n' > "$NS/ifcfg-eth1"
printf 'DEVICE=eth2\nBOOTPROTO=dhcp\nONBOOT=yes\nMASTER=bond0\nSLAVE=yes\n' > "$NS/ifcfg-eth2"
printf 'DEVICE=eth0:1\nBOOTPROTO=dhcp\nONBOOT=yes\n' > "$NS/ifcfg-eth0:1"
printf 'DEVICE=eth0\nBOOTPROTO=dhcp\nONBOOT=yes\n' > "$NS/ifcfg-eth0"
OPT=(); nic_linkdelay > "$OUT" 2>&1
for x in bond0 mgmt br0 eth1 eth2 eth0:1; do lacks 'LINKDELAY' "$NS/ifcfg-$x" "ifcfg-$x (bond, bridge, member or alias) is left alone"; done
has 'LINKDELAY=30' "$NS/ifcfg-eth0" "the plain DHCP card beside them still gets it"

# 20c. A full file system: every file keeps its text, and nothing is said to be done.
oldguest full; NS=$R/etc/sysconfig/network-scripts; printf 'LINKDELAY\n' > "$NS/network-functions"; printf 'DEVICE=eth5\nBOOTPROTO=dhcp\nONBOOT=yes\n' > "$NS/ifcfg-eth5"
cp -r "$R/etc" "$T/full.was"; OPT=()
( free_bytes() { echo 0; }
  HCIMIG_LOCAL_MACS="fe:fc:fe:b7:da:f9" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:b7:da:f9=8086:100e" fix_nics; nic_linkdelay ) > "$OUT" 2>&1
diff -r "$T/full.was" "$R/etc" > "$T/full.diff" && ok "a full file system: the settings keep their text" || fail "a full file system: $(cat "$T/full.diff")"
has 'WARN: /etc/sysconfig/hwconf could not be changed (0 bytes free' "$OUT" "  it is said for kudzu's list"
has 'WARN: /etc/sysconfig/network-scripts/ifcfg-eth5 could not be changed (0 bytes free' "$OUT" "  and for the wait for the link"
lacks 'now describes this VM' "$OUT" "  kudzu's list is not said to be rewritten"; lacks 'LINKDELAY=30 added' "$OUT" "  nor the wait to be added"

# 20d. The rule file does not arrive whole: none is left, and that is said.
guest cut; echo '{"machine":{"nics":[{"name":"ens160","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
cut_short() { ( cp() { local a; for a; do :; done; head -c 40 "$2" > "$a"; return 1; }; HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:33" fix_nics; echo "DONE $NICS_DONE" ) > "$OUT" 2>&1; }
OPT=(); cut_short
[ "$(ls "$R/etc/udev/rules.d")" = 70-persistent-net.rules ] && [ ! -s "$R/etc/udev/rules.d/70-persistent-net.rules" ] && ok "a rule file cut short is not left there" || fail "a rule file cut short: $(ls -l "$R/etc/udev/rules.d")"
has 'WARN: /etc/udev/rules.d/70-hcimig-net.rules could not be written' "$OUT" "  it is said, with the names"; has 'ens160=fe:fc:fe:11:22:33)' "$OUT" "  and the address each belongs to"
has 'names pinned: none' "$OUT" "  the record does not say they are pinned"; has 'DONE the names of the network cards could not be pinned' "$OUT" "  nor does the step"
guest cutmac; echo '{"machine":{"nics":[{"name":"eth0","mac":"00:50:56:aa:bb:01"}]},"options":{"keep_mac":"1"}}' > "$JOB"; OPT=([keep_mac]=1); cut_short
has 'NAME="eth0"' "$R/etc/udev/rules.d/70-persistent-net.rules" "  with the source's own addresses the old rules still fit, and stay"

# 21. A system whose network service does not know the setting, and the switch.
guest ld2; NS=$R/etc/sysconfig/network-scripts; mkdir -p "$NS"
printf 'DEVICE=eth0\nBOOTPROTO=dhcp\nONBOOT=yes\n' > "$NS/ifcfg-eth0"
OPT=(); nic_linkdelay > "$OUT" 2>&1
lacks 'LINKDELAY' "$NS/ifcfg-eth0" "no network-functions with the setting: nothing written"
printf 'LINKDELAY\n' > "$NS/network-functions"
OPT=([fix_linkdelay]=0); nic_linkdelay > "$OUT" 2>&1
lacks 'LINKDELAY' "$NS/ifcfg-eth0" "fix_linkdelay=0: nothing written"
OPT=()

# 22. The VirtIO network driver (check_virtio_net): every kernel the system
#     may start has virtio_net and virtio_pci, built in or as a module.
vnguest() { R=$T/root.vn.$1; rm -rf "$R"; mkdir -p "$R/boot"; }
vnkern() { # kver builtin|module|none
  local d="$R/lib/modules/$1"; mkdir -p "$d/kernel/drivers/net" "$d/kernel/drivers/virtio"; : > "$d/modules.dep"; : > "$R/boot/vmlinuz-$1"
  case "$2" in
    builtin) printf 'kernel/drivers/virtio/virtio_pci.ko\nkernel/drivers/net/virtio_net.ko\n' > "$d/modules.builtin" ;;
    module)  : > "$d/kernel/drivers/net/virtio_net.ko.xz"; : > "$d/kernel/drivers/virtio/virtio_pci.ko" ;;
  esac
}
vnguest a; vnkern 6.8.0-1 module; vnkern 6.8.0-2 builtin
check_virtio_net > "$OUT" 2>&1
[ "$VIRTIO_NET_OK" = 1 ] && ok "virtio_net: a module in one kernel, built into the other: yes" || fail "virtio_net: want yes: $VIRTIO_NET_WHY"
has 'all 2 kernel(s) carry virtio_net' "$OUT" "virtio_net: said in the record"
vnguest b; vnkern 6.8.0-1 module; vnkern 2.6.18-8.el5 none
check_virtio_net > "$OUT" 2>&1
[ "$VIRTIO_NET_OK" = 1 ] && ok "virtio_net: an older kernel without it, not started by default: yes" || fail "virtio_net: want yes: $VIRTIO_NET_WHY"
has 'key=virtio_net_left_out msg=2.6.18-8.el5' "$OUT" "virtio_net: the kernel without it is named in the record"
mkdir -p "$R/etc/default" "$R/boot/grub"; echo 'GRUB_DEFAULT=saved' > "$R/etc/default/grub"; echo 'saved_entry=CentOS (2.6.18-8.el5)' > "$R/boot/grub/grubenv"
check_virtio_net > "$OUT" 2>&1
[ "$VIRTIO_NET_OK" = 0 ] && ok "virtio_net: the saved entry starts the kernel without it: no" || fail "virtio_net: want no"
case "$VIRTIO_NET_WHY" in *2.6.18-8.el5:virtio_net*) ok "virtio_net: the kernel without it is named" ;; *) fail "virtio_net: why: $VIRTIO_NET_WHY" ;; esac
vnguest c; vnkern 6.8.0-1 module; mkdir -p "$R/lib/modules/5.4.0-old"; : > "$R/lib/modules/5.4.0-old/modules.dep"
check_virtio_net > "$OUT" 2>&1
[ "$VIRTIO_NET_OK" = 1 ] && ok "virtio_net: a module tree of a kernel no longer in /boot does not count" || fail "virtio_net: leftover tree counted: $VIRTIO_NET_WHY"
vnguest e; vnkern 5.10.134-16.2.an8 module; mkdir -p "$R/lib/modules/5.10.134-16.an8/extra"; : > "$R/lib/modules/5.10.134-16.an8/modules.dep"; : > "$R/boot/initramfs-5.10.134-16.an8.img"
check_virtio_net > "$OUT" 2>&1
[ "$VIRTIO_NET_OK" = 1 ] && has 'all 1 kernel(s) carry virtio_net' "$OUT" "virtio_net: a third party's driver folder with a ramdisk, but no kernel, does not count" || fail "virtio_net: no kernel, but counted: $VIRTIO_NET_WHY"
vnguest d; check_virtio_net > "$OUT" 2>&1
[ "$VIRTIO_NET_OK" = 0 ] && ok "virtio_net: no kernel found: no" || fail "virtio_net: no kernel: yes"
VIRTIO_NET_OK=0

# 23. kudzu and the driver alias describe the card the system meets at its
#     first start, not the one it copies with: VirtIO while copying, e1000
#     after the cutover for a system without the VirtIO network driver.
oldguest vn1; mkdir -p "$R/etc/udev/rules.d"; printf 'udevd 095: KERNEL SUBSYSTEM DRIVER SYSFS{ ENV{ NAME\n' > "$R/sbin/udevd"
VIRTIO_NET_OK=0; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:51" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:00:00:51=1af4:1000:1af4:0001" fix_nics > "$OUT" 2>&1
has 'driver: e1000' "$R/etc/sysconfig/hwconf" "no VirtIO driver: kudzu's record names e1000, the card it meets"
has 'vendorId: 8086' "$R/etc/sysconfig/hwconf" "no VirtIO driver: kudzu's record has e1000's vendor"
has 'deviceId: 100e' "$R/etc/sysconfig/hwconf" "no VirtIO driver: kudzu's record has e1000's device"
has 'alias eth0 e1000' "$R/etc/modprobe.conf" "no VirtIO driver: the alias names e1000"
oldguest vn2; mkdir -p "$R/etc/udev/rules.d" "$R/lib/modules/2.6.18-164.el5/kernel/drivers/net"; printf 'udevd 095: KERNEL SUBSYSTEM DRIVER SYSFS{ ENV{ NAME\n' > "$R/sbin/udevd"
: > "$R/lib/modules/2.6.18-164.el5/kernel/drivers/net/virtio_net.ko"
VIRTIO_NET_OK=1; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:52" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:00:00:52=1af4:1000:1af4:0001" fix_nics > "$OUT" 2>&1
has 'driver: virtio_net' "$R/etc/sysconfig/hwconf" "with the driver: kudzu's record names virtio_net"
has 'vendorId: 1af4' "$R/etc/sysconfig/hwconf" "with the driver: kudzu's record keeps the VirtIO card"
has 'alias eth0 virtio_net' "$R/etc/modprobe.conf" "with the driver: the alias names virtio_net"
oldguest vn3; mkdir -p "$R/etc/udev/rules.d"; printf 'udevd 095: KERNEL SUBSYSTEM DRIVER SYSFS{ ENV{ NAME\n' > "$R/sbin/udevd"
VIRTIO_NET_OK=0; OPT=([nic_model]=asis); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:53" HCIMIG_LOCAL_NIC_IDS="fe:fc:fe:00:00:53=8086:10d3" fix_nics > "$OUT" 2>&1
has 'deviceId: 10d3' "$R/etc/sysconfig/hwconf" "a physical machine (asis): the card it has is the one it meets"
VIRTIO_NET_OK=1; OPT=([nic_model]=e1000)
[ "$(nic_final_model)" = e1000 ] && ok "the job's model wins over the driver check" || fail "job's model: $(nic_final_model)"
VIRTIO_NET_OK=0; OPT=()

# 24. An entry of netplan with "match:": its label is not the card's name. What
#     counts is what the system's own netplan makes of its files (the program
#     of this container stands in for the guest's).
command -v /usr/libexec/netplan/configure >/dev/null 2>&1 || { [ -d /var/lib/apt/lists ] && apt-get update -qq >/dev/null 2>&1; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends netplan-generator >/dev/null 2>&1; }
[ -x /usr/libexec/netplan/configure ] && ok "netplan's own program is here to judge" || fail "no netplan in the test container"
GUEST_ISO=0; guest_run() { "$2" "$3" "$R$4"; }
NEW1=fe:fc:fe:00:01:01; NEW2=fe:fc:fe:00:01:02
npguest() { # NAME MACHINE-JSON FILE-CONTENT: a system with this netplan file
  R=$T/root.np.$1; rm -rf "$R"; mkdir -p "$R/etc/udev/rules.d" "$R/etc/netplan" "$R/run" "$R/usr/libexec/netplan"
  ln -s /usr/libexec/netplan/configure "$R/usr/libexec/netplan/configure"
  printf '%s\n' "$3" > "$R/etc/netplan/50-cloud-init.yaml"; JOB=$T/job.np.$1.json; echo "{\"machine\":$2,\"options\":{}}" > "$JOB"
  OPT=(); WARNINGS=0; VIRTIO_NET_OK=1
}
pinned() { sed -n "s/.*ATTR{address}==\"$1\".*NAME=\"\([^\"]*\)\".*/\1/p" "$R/etc/udev/rules.d/70-hcimig-net.rules" 2>/dev/null; }
asked() { # NAME MAC DRIVER: the file of networkd or NetworkManager, made by netplan itself, that is for such a card
  local o=$T/np.out f v n; rm -rf "$o"; mkdir -p "$o/etc"; cp -r "$R/etc/netplan" "$o/etc/"; chmod 600 "$o"/etc/netplan/*
  /usr/libexec/netplan/configure --root-dir "$o" 2>/dev/null || { echo "netplan refuses its files"; return; }
  for f in "$o"/run/systemd/network/*.network "$o"/run/NetworkManager/system-connections/*; do
    [ -f "$f" ] || continue; n=1
    v=$(sed -n 's/^\(Name\|interface-name\)=//p' "$f" | head -1); [ -z "$v" ] || [[ $1 == $v ]] || n=0
    v=$(sed -n 's/^\(PermanentMACAddress\|mac-address\)=//p' "$f"); [ -z "$v" ] || [ "${v,,}" = "$2" ] || n=0
    v=$(sed -n 's/^Driver=//p' "$f"); [ -z "$v" ] || { set -f; local p hit=0; for p in $v; do [[ $3 == $p ]] && hit=1; done; set +f; [ "$hit" = 1 ] || n=0; }
    [ "$n" = 0 ] || basename "$f"
  done | head -1
}
VMW='{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:bb:01"}]}'
npcase() { # NAME WHAT MACHINE FILE FILE-MADE: the card is for that entry, without a warning
  npguest "$1" "$3" "$4"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1; local a; a=$(asked "$(pinned $NEW1)" $NEW1 virtio_net)
  [ "$a" = "$5" ] && [ "$WARNINGS" = 0 ] && ok "$2: named \"$(pinned $NEW1)\", $a" || { fail "$2: named \"$(pinned $NEW1)\", netplan has for it: ${a:-nothing}, $WARNINGS warning(s)"; grep -E 'NICs|WARN' "$OUT" | cut -c1-260; }
}
VS=$'network:\n  version: 2\n  ethernets:\n    nics:\n      match:\n        name: "ens*"\n      dhcp4: true'
npcase vsphere "the vSphere example of cloud-init's guide" "$VMW" "$VS" 10-netplan-nics.network
npcase vsfixed "the same with a fixed address" "$VMW" $'network:\n  version: 2\n  ethernets:\n    id0:\n      match:\n        name: "ens*"\n      nameservers:\n        addresses: [192.0.2.53]\n      addresses:\n      - "192.0.2.10/24"\n      routes:\n      - to: "default"\n        via: "192.0.2.1"' 10-netplan-id0.network
npcase debian "Debian's nocloud image" "$VMW" $'network:\n    version: 2\n    ethernets:\n        all-en:\n            match:\n                name: en*\n            dhcp4: true\n        all-eth:\n            match:\n                name: eth*\n            dhcp4: true' 10-netplan-all-en.network
npcase desktop "Ubuntu desktop with a fixed address" "$VMW" $'network:\n  version: 2\n  ethernets:\n    NM-14f59568-5076-387a-aef6-10adfcca2e26:\n      renderer: NetworkManager\n      match:\n        name: "ens33"\n      addresses:\n      - "192.0.2.20/24"\n      networkmanager:\n        uuid: "14f59568-5076-387a-aef6-10adfcca2e26"\n        name: "netplan-ens33"' netplan-NM-14f59568-5076-387a-aef6-10adfcca2e26.nmconnection
[ "$(pinned $NEW1)" = ens33 ] && ok "and the name is the one in match, not NetworkManager's name for the connection" || fail "desktop: $(pinned $NEW1)"
npcase own "a label of its own, match by name" "$VMW" $'network:\n  version: 2\n  ethernets:\n    lan:\n      match:\n        name: ens192\n      addresses: [192.0.2.21/24]' 10-netplan-lan.network
npcase installer "Ubuntu's installer: no match, the word is the name" "$VMW" $'network:\n  ethernets:\n    ens192:\n      addresses:\n      - 192.0.2.22/24\n  version: 2' 10-netplan-ens192.network
npcase braces "written in braces on one line" "$VMW" 'network: {version: 2, ethernets: {ens160: {addresses: [192.0.2.24/24], routes: [{to: default, via: 192.0.2.1}]}}}' 10-netplan-ens160.network
npcase setname "a fixed name for a card found by its address" "$VMW" $'network:\n  version: 2\n  ethernets:\n    lan:\n      match: {macaddress: "00:50:56:AA:BB:01"}\n      set-name: lan0\n      dhcp4: true' 10-netplan-lan.network
npcase maconly "a card found by its address, without a name" "$VMW" $'network:\n  version: 2\n  ethernets:\n    lan:\n      match:\n        macaddress: "00:50:56:AA:BB:01"\n      dhcp4: true' 10-netplan-lan.network
[ -z "$(pinned $NEW1)" ] && ok "no name is made up for it" || fail "a name was made up: $(pinned $NEW1)"
# The labels of Nutanix and SCP look like names of cards; seen on the lab: a card called net0, and settings for ens18.
npcase nutanix "Nutanix: its label nic0 is not the card's name" '{"platform":"nutanix","nics":[{"name":"nic0","mac":"50:6b:8d:00:00:01"}]}' $'network:\n  version: 2\n  ethernets:\n    ens3:\n      dhcp4: true' 10-netplan-ens3.network
npcase scp "SCP: its label net0 is not the card's name" '{"platform":"scp","nics":[{"name":"net0","mac":"fe:fc:fe:aa:00:01"}]}' "$VS" 10-netplan-nics.network
npcase imagefile "an image file: the entry's old address becomes this card's" '{"platform":"image"}' $'network:\n  version: 2\n  ethernets:\n    ens192:\n      match:\n        macaddress: "00:50:56:aa:bb:01"\n      set-name: ens192\n      dhcp4: true' 10-netplan-ens192.network
npcase imagemac "an image file whose entry has only an address" '{"platform":"image"}' $'network:\n  version: 2\n  ethernets:\n    lan:\n      match:\n        macaddress: "00:50:56:aa:bb:01"\n      dhcp4: true' 10-netplan-lan.network
# The driver of the old card: hv_netvsc on Azure and Hyper-V. The agent knows the name there.
AZ='{"platform":"linux","nics":[{"name":"eth0","mac":"00:0d:3a:00:00:01"}]}'
npcase azure "Azure, agent inside: the entry asks for the old driver" "$AZ" $'network:\n    ethernets:\n        eth0:\n            dhcp4: true\n            match:\n                driver: hv_netvsc\n                macaddress: 00:0d:3a:00:00:01\n            set-name: eth0\n    version: 2' 10-netplan-eth0.network
has 'driver: virtio_net' "$R/etc/netplan/50-cloud-init.yaml" "the new card's driver stands in the file"
has '/etc/netplan/50-cloud-init.yaml: driver hv_netvsc -> virtio_net' "$OUT" "and in the record"
npcase drvonly "an entry by the driver alone" "$VMW" $'network:\n  version: 2\n  ethernets:\n    vm:\n      match: {driver: "vmxnet3"}\n      dhcp4: true' 10-netplan-vm.network
npcase drvlist "a list of drivers" "$VMW" $'network:\n  version: 2\n  ethernets:\n    vm:\n      match:\n        driver:\n          - vmxnet3\n          - e1000*\n      dhcp4: true' 10-netplan-vm.network
npguest drvfits "$AZ" $'network:\n  version: 2\n  ethernets:\n    any:\n      match: {driver: "virtio*"}\n      dhcp4: true'; cp -r "$R/etc/netplan" "$T/np.before"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
diff -r "$R/etc/netplan" "$T/np.before" >/dev/null && ok "an entry that the new card fits is left alone" || fail "an entry was changed without need"
# A name that something else in the system uses is taken: a firewall or keepalived goes on working.
npguest used "$VMW" "$VS"; mkdir -p "$R/etc/keepalived"; printf '# interface ens3\nvrrp_instance A {\n  interface ens224\n}\n' > "$R/etc/keepalived/keepalived.conf"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
[ "$(pinned $NEW1)" = ens224 ] && ok "a pattern: the name keepalived uses" || fail "a pattern: named $(pinned $NEW1), keepalived has ens224"
# Two cards, one pattern; and two cards whose addresses tell which is which.
npguest two '{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:bb:01"},{"name":"Network adapter 2","mac":"00:50:56:aa:bb:02"}]}' "$VS"; HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1
[ "$(pinned $NEW1)" != "$(pinned $NEW2)" ] && [[ $(pinned $NEW1) == ens* && $(pinned $NEW2) == ens* ]] && ok "two cards, one pattern: $(pinned $NEW1) and $(pinned $NEW2)" || fail "two cards: $(pinned $NEW1), $(pinned $NEW2)"
npguest swap '{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:bb:01"},{"name":"Network adapter 2","mac":"00:50:56:aa:bb:02"}]}' $'network:\n  version: 2\n  ethernets:\n    ens160:\n      match: {macaddress: "00:50:56:aa:bb:02"}\n      set-name: ens160\n      addresses: [192.0.2.2/24]\n    ens192:\n      match: {macaddress: "00:50:56:aa:bb:01"}\n      set-name: ens192\n      addresses: [198.51.100.2/24]'
HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1
[ "$(pinned $NEW1)/$(pinned $NEW2)" = ens192/ens160 ] && ok "two cards: each gets the name of the entry with its old address, not the next one" || fail "two cards by address: $(pinned $NEW1)/$(pinned $NEW2)"
# The script can run again on the same disks: by then the new addresses stand in the files.
rm -f "$R/etc/udev/rules.d/70-hcimig-net.rules"; HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1
[ "$(pinned $NEW1)/$(pinned $NEW2)" = ens192/ens160 ] && ok "a second run on the same disks: the same names" || fail "second run: $(pinned $NEW1)/$(pinned $NEW2)"
npguest again "$VMW" "$VS"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1; a=$(pinned $NEW1); mkdir -p "$R/etc/keepalived"; echo '  interface ens224' > "$R/etc/keepalived/keepalived.conf"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
[ -n "$a" ] && [ "$(pinned $NEW1)" = "$a" ] && ok "a second run with a pattern: the name of the first run stays ($a)" || fail "second run with a pattern: $a, then $(pinned $NEW1)"
npcase stale "a name tied to an address this machine never had comes after a pattern" "$VMW" $'network:\n  version: 2\n  ethernets:\n    a:\n      match: {macaddress: "00:11:22:33:44:55"}\n      set-name: eth0\n      dhcp4: true\n    b:\n      match: {name: "en*"}\n      dhcp4: true' 10-netplan-b.network
# Nothing fits and nothing can be done: said before the first start, with what the settings ask for.
npguest place "$VMW" $'network:\n  version: 2\n  ethernets:\n    lan:\n      match: {macaddress: "00:11:22:33:44:55"}\n      dhcp4: true'; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
[ "$WARNINGS" = 1 ] && has 'for a card with: address 00:11:22:33:44:55' "$OUT" "settings for no card of this VM: a warning that says what they ask for" || fail "settings for no card: $WARNINGS warning(s)"
lacks 'before the migration' "$OUT" "and nothing is said about the time before the migration"
npguest broken "$VMW" $'network:\n  version: 2\n  ethernets:\n    ens192:\n      dhcp4: maybe'; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
has "own netplan refuses its files" "$OUT" "files that netplan refuses are named"

# 25. The same with systemd-networkd's own files, NetworkManager and ifupdown.
npguest nd "$VMW" ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/etc/systemd/network"; printf '[Match]\nName=en*\n[Network]\nDHCP=yes\n' > "$R/etc/systemd/network/10-en.network"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
[[ $(pinned $NEW1) == en* ]] && [ "$WARNINGS" = 0 ] && ok "systemd-networkd, a pattern: named $(pinned $NEW1)" || fail "systemd-networkd, a pattern: named \"$(pinned $NEW1)\""
printf '[Match]\nDriver=hv_netvsc\n[Network]\nDHCP=yes\n' > "$R/etc/systemd/network/10-en.network"; rm -f "$R"/etc/udev/rules.d/*; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
has 'Driver=virtio_net' "$R/etc/systemd/network/10-en.network" "systemd-networkd, the old driver: the new card's"
npguest nm "$VMW" ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/etc/NetworkManager/system-connections"; printf '[connection]\nid=lan\ntype=ethernet\n[match]\ninterface-name=ens*;\n[ipv4]\nmethod=auto\n' > "$R/etc/NetworkManager/system-connections/lan.nmconnection"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
[[ $(pinned $NEW1) == ens* ]] && [ "$WARNINGS" = 0 ] && ok "NetworkManager, a pattern: named $(pinned $NEW1)" || fail "NetworkManager, a pattern: named \"$(pinned $NEW1)\""
npguest rh "$VMW" ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/etc/sysconfig/network-scripts"; printf 'TYPE=Ethernet\nBOOTPROTO=dhcp\nNAME=office\nONBOOT=yes\n' > "$R/etc/sysconfig/network-scripts/ifcfg-office"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
[ -z "$(pinned $NEW1)" ] && [ "$WARNINGS" = 0 ] && ok "Red Hat: the name of a profile for any card is not taken for the card's" || fail "Red Hat profile: named \"$(pinned $NEW1)\", $WARNINGS warning(s)"
npguest pve '{"boot_image":true,"platform":"linux","nics":[{"name":"ens18","mac":"00:50:56:aa:bb:01"},{"name":"ens19","mac":"00:50:56:aa:bb:02"}]}' ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/etc/network"
printf 'auto lo\niface lo inet loopback\n\niface eno1 inet manual\n\nauto vmbr0\niface vmbr0 inet static\n\taddress 192.0.2.23/24\n\tbridge-ports eno1\n\tbridge-stp off\n' > "$R/etc/network/interfaces"; HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1
[ "$(pinned $NEW1)" = eno1 ] && [ "$(pinned $NEW2)" != vmbr0 ] && ok "ifupdown: a bridge's name is given to no card" || fail "ifupdown: $(pinned $NEW1), $(pinned $NEW2)"
# Older systems keep the names in a list of udev's: the address there says which card is which.
npguest el6 '{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:bb:01"},{"name":"Network adapter 2","mac":"00:50:56:aa:bb:02"}]}' ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/etc/sysconfig/network-scripts"
for i in 0 1; do printf 'DEVICE=eth%s\nBOOTPROTO=static\n' $i > "$R/etc/sysconfig/network-scripts/ifcfg-eth$i"; done
printf 'SUBSYSTEM=="net", ACTION=="add", DRIVERS=="?*", ATTR{address}=="00:50:56:aa:bb:02", ATTR{type}=="1", KERNEL=="eth*", NAME="eth0"\nSUBSYSTEM=="net", ACTION=="add", DRIVERS=="?*", ATTR{address}=="00:50:56:aa:bb:01", ATTR{type}=="1", KERNEL=="eth*", NAME="eth1"\n' > "$R/etc/udev/rules.d/70-persistent-net.rules"
HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1
[ "$(pinned $NEW1)/$(pinned $NEW2)" = eth1/eth0 ] && ok "udev's own list decides which card is eth0" || fail "udev's own list: $(pinned $NEW1)/$(pinned $NEW2)"
HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1
[ "$(pinned $NEW1)/$(pinned $NEW2)" = eth1/eth0 ] && ok "and still after a second run, when that list is empty" || fail "udev's own list, second run: $(pinned $NEW1)/$(pinned $NEW2)"
# Two files that speak of one card, as a second profile and what an upgrade
# leaves behind do: its name is given once, and the next card gets the next one.
VMW2='{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:bb:01"},{"name":"Network adapter 2","mac":"00:50:56:aa:bb:02"}]}'
rhfile() { printf "$2" > "$R/etc/sysconfig/network-scripts/ifcfg-$1"; }
rhtwo() { # NAME: a system with settings of Red Hat's kind for two cards
  npguest "$1" "$VMW2" ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/etc/sysconfig/network-scripts" "$R/etc/NetworkManager/system-connections"
  rhfile ens192 'TYPE=Ethernet\nDEVICE=ens192\n'; rhfile ens224 'TYPE=Ethernet\nDEVICE=ens224\n'
}
names2() { # NAMES WHAT
  HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1
  [ "$(pinned $NEW1)/$(pinned $NEW2)" = "$1" ] && ok "$2: $1" || fail "$2: $(pinned $NEW1)/$(pinned $NEW2), not $1"
}
rhtwo prof2; rhfile ens192-1 'TYPE=Ethernet\nNAME=ens192-1\nDEVICE=ens192\nONBOOT=no\n'; names2 ens192/ens224 "a second profile for the first card"
rhtwo both; for i in ens192 ens224; do printf '[connection]\nid=%s\ntype=ethernet\ninterface-name=%s\n' $i $i > "$R/etc/NetworkManager/system-connections/$i.nmconnection"; done; names2 ens192/ens224 "the same cards in ifcfg files and in NetworkManager's own"
npguest upgraded "$VMW2" $'network:\n  version: 2\n  ethernets:\n    ens160:\n      addresses: [192.0.2.10/24]\n    ens192:\n      dhcp4: true'; mkdir -p "$R/etc/network"; printf 'auto ens160\niface ens160 inet static\n  address 192.0.2.10/24\n' > "$R/etc/network/interfaces"; names2 ens160/ens192 "netplan, and the file of the release before the upgrade"
# More names than cards: what a template or an earlier card left behind. The card
# takes one the system brings up by itself, and of those the one that
# NetworkManager had up last, where it knows them all.
NM=etc/NetworkManager/system-connections
left() { # NAME: Red Hat's kind of settings, one card
  npguest "$1" "$VMW" ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/etc/sysconfig/network-scripts" "$R/$NM" "$R/var/lib/NetworkManager" "$R/etc/systemd/system/multi-user.target.wants"
}
nm_up() { ln -s /usr/lib/systemd/system/NetworkManager.service "$R/etc/systemd/system/multi-user.target.wants/NetworkManager.service"; { echo '[timestamps]'; printf '%s\n' "$@"; } > "$R/var/lib/NetworkManager/timestamps"; }
name1() { # NAME WHAT
  HCIMIG_LOCAL_MACS="$NEW1" fix_nics > "$OUT" 2>&1
  [ "$(pinned $NEW1)" = "$1" ] && [ "$WARNINGS" = 0 ] && ok "$2: $1" || fail "$2: \"$(pinned $NEW1)\", not $1; $WARNINGS warning(s)"
}
left hand; rhfile ens33 'DEVICE=ens33\nONBOOT=no\n'; rhfile ens192 'DEVICE=ens192\nONBOOT=yes\nIPADDR=192.0.2.10\n'; name1 ens192 "a card of long ago that is not brought up"
has 'settings for more cards than this machine has' "$OUT" "and the record says that there are others"; has 'ens33' "$OUT" "with their names"
left keyfile; for i in ens33 ens192; do printf '[connection]\nid=%s\ntype=ethernet\ninterface-name=%s\n' $i $i > "$R/$NM/$i.nmconnection"; done; echo 'autoconnect=false' >> "$R/$NM/ens33.nmconnection"; name1 ens192 "the same in NetworkManager's own files"
left suse; mkdir -p "$R/etc/sysconfig/network"; printf "BOOTPROTO='dhcp'\nSTARTMODE='off'\n" > "$R/etc/sysconfig/network/ifcfg-eth0"; printf "BOOTPROTO='dhcp'\nSTARTMODE='auto'\n" > "$R/etc/sysconfig/network/ifcfg-eth1"; name1 eth1 "the same in SUSE's"
left debian; mkdir -p "$R/etc/network/interfaces.d"; printf 'auto lo\niface lo inet loopback\nallow-hotplug ens192\niface ens33 inet dhcp\n' > "$R/etc/network/interfaces"; printf 'iface ens192 inet dhcp\n' > "$R/etc/network/interfaces.d/lan"; name1 ens192 "the same in Debian's, with the line in another file"
left pattern; mkdir -p "$R/etc/network"; printf 'auto /ens*\niface ens33 inet dhcp\niface ens192 inet dhcp\n' > "$R/etc/network/interfaces"; name1 ens33 "a pattern after auto: none of them counts as left behind"
left proxmox; mkdir -p "$R/etc/network"; printf 'iface ens18 inet manual\niface ens19 inet manual\nauto vmbr0\niface vmbr0 inet static\n  address 192.0.2.10/24\n  bridge-ports ens19\n' > "$R/etc/network/interfaces"; name1 ens19 "Proxmox: the card its bridge takes"
left susebond; mkdir -p "$R/etc/sysconfig/network"; for i in 0 1; do printf "BOOTPROTO='none'\nSTARTMODE='off'\n" > "$R/etc/sysconfig/network/ifcfg-eth$i"; done; printf "BONDING_MASTER='yes'\nTYPE='Bond'\nBONDING_SLAVE_0='eth1'\n" > "$R/etc/sysconfig/network/ifcfg-uplink"; name1 eth1 "SUSE: the card its bond takes"
left rhbond; rhfile ens33 'DEVICE=ens33\nONBOOT=no\n'; rhfile ens192 'DEVICE=ens192\nONBOOT=no\nMASTER=bond0\nSLAVE=yes\n'; name1 ens192 "Red Hat: a member of a bond"
left only; rhfile ens192 'DEVICE=ens192\nONBOOT=no\n'; name1 ens192 "the only one there is, brought up by hand"
left used; for i in ens33:11111111-2222-3333-4444-555555555501 ens192:11111111-2222-3333-4444-555555555502; do rhfile ${i%%:*} "DEVICE=${i%%:*}\nONBOOT=yes\nUUID=${i#*:}\n"; done
nm_up 11111111-2222-3333-4444-555555555501=1700000000 11111111-2222-3333-4444-555555555502=1766000000; name1 ens192 "two that are brought up: the one that was up last"
left byhand; rhfile ens33 'DEVICE=ens33\nONBOOT=yes\nUUID=11111111-2222-3333-4444-555555555501\n'; rhfile ens192 'DEVICE=ens192\nONBOOT=yes\n'
nm_up 11111111-2222-3333-4444-555555555501=1700000000 "$(printf /etc/sysconfig/network-scripts/ifcfg-ens192 | md5sum | sed -E 's/^(.{8})(.{4})(.{4})(.{4})(.{12}).*/\1-\2-\3-\4-\5/')=1766000000"; name1 ens192 "the same where a file has no UUID: NetworkManager makes one of its name"
left blind; rhfile ens160 'DEVICE=ens160\nONBOOT=yes\nNM_CONTROLLED=no\n'; rhfile ens192 'DEVICE=ens192\nONBOOT=yes\nUUID=11111111-2222-3333-4444-555555555502\n'
nm_up 11111111-2222-3333-4444-555555555502=1700000000; name1 ens160 "one that NetworkManager does not look after: its times say nothing"
left unused; rhfile ens192 'DEVICE=ens192\nONBOOT=yes\nUUID=11111111-2222-3333-4444-555555555501\n'; rhfile ens224 'DEVICE=ens224\nONBOOT=yes\nUUID=11111111-2222-3333-4444-555555555502\n'
printf '[timestamps]\n11111111-2222-3333-4444-555555555502=1766000000\n' > "$R/var/lib/NetworkManager/timestamps"; name1 ens192 "NetworkManager is not started in this system: its times are old"
[ "$(R=$R; rhfile c 'DEVICE="ens224" # the second card\nHWADDR=00:50:56:AA:BB:09 # old\n'; ifcfg_rules | grep 'ifcfg-c|')" = "/etc/sysconfig/network-scripts/ifcfg-c|ens224|00:50:56:aa:bb:09|||" ] && ok "a comment behind a value is none of it" || fail "a comment behind a value: $(ifcfg_rules | grep 'ifcfg-c|')"
# As many names as cards: each keeps its place, whatever is brought up.
rhtwo order; rhfile ens192 'DEVICE=ens192\nONBOOT=no\n'; names2 ens192/ens224 "two cards, the first brought up by hand"
# VMware says in which slot a card sits, and Linux names it by that: with more
# than four cards their order is not that of the names.
SLOTS='{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:bb:01","slot":"ens192"},{"name":"Network adapter 2","mac":"00:50:56:aa:bb:02","slot":"ens161"}]}'
VMW2=$SLOTS rhtwo slots; rhfile ens224 'DEVICE=ens161\n'; names2 ens192/ens161 "by the slots, not in the order of the names"
VMW2=$SLOTS rhtwo slotpat; rm -f "$R"/etc/sysconfig/network-scripts/*; for i in 1 2; do printf '[connection]\nid=p%s\ntype=ethernet\n[match]\ninterface-name=ens*;\n' $i > "$R/$NM/p$i.nmconnection"; done; names2 ens192/ens161 "a pattern: the names they had"
VMW2=$SLOTS rhtwo slotold; rhfile ens192 'DEVICE=eth0\n'; rhfile ens224 'DEVICE=eth1\n'; names2 eth0/eth1 "a system that does not name them by the slot"
# A card of the source that the new VM has none for: the others keep their names.
stay() { # NAME "THOSE THAT STAY" "THOSE LEFT OUT" NAME...: the cards by their places on a source read from outside, and the names there are settings for
  local p in="" out=""
  for p in $2; do in="$in${in:+,}{\"name\":\"Network Adapter\",\"mac\":\"00:50:56:aa:bb:0$p\",\"place\":$p}"; done
  for p in $3; do out="$out${out:+,}\"00:50:56:aa:bb:0$p Network Adapter\""; done
  VMW2="{\"platform\":\"hyperv\",\"nics\":[$in]}" rhtwo "$1"; rm -f "$R"/etc/sysconfig/network-scripts/*; OPT=([cards_left]="[$out]")
  shift 3; for p in "$@"; do rhfile "$p" "DEVICE=$p\n"; done
}
stay kept "2 3" 1 ens192 ens224 ens256; names2 ens224/ens256 "the first card was left out"
stay gap "1 3" 2 ens192 ens224 ens256; rhfile ens33 'DEVICE=ens33\nONBOOT=no\n'; names2 ens192/ens256 "the second was, and there is a file of long ago"
stay gapold "1 3" "" ens192 ens224 ens256; names2 ens192/ens256 "the same from a manager that does not say which"
stay last "1 2" 3 ens192 ens224 ens256; rhfile ens224 'DEVICE=ens224\nONBOOT=no\n'; names2 ens192/ens224 "the last was, and the second is brought up by hand"
# Some of the files name the address of their card, others do not.
stay tied "1 3" 2 ens192 ens224 ens256; rhfile ens192 'DEVICE=ens192\nHWADDR=00:50:56:aa:bb:01\n'; names2 ens192/ens256 "the second was, and the file of the first names its address"
stay tiedout "2 3" 1 ens192 ens224 ens256; rhfile ens192 'DEVICE=ens192\nHWADDR=00:50:56:aa:bb:01\n'; names2 ens224/ens256 "the first was, and its file names its address"
stay tiedold "2 3" 1 ens160 ens192 ens224 ens256; rhfile ens160 'DEVICE=ens160\nHWADDR=00:50:56:99:99:99\n'; rhfile ens192 'DEVICE=ens192\nHWADDR=00:50:56:AA:BB:01\n'; names2 ens224/ens256 "the same, and a file for a card that this machine never had"
stay turned "1 3" 2 eth0 eth1 eth2; rhfile eth2 'DEVICE=eth2\nHWADDR=00:50:56:aa:bb:01\n'; names2 eth2/eth1 "the second was, and the first has the last name"
stay onlyout "2 3" 1 ens192 ens224; rhfile ens192 'DEVICE=ens192\nHWADDR=00:50:56:aa:bb:01\n'; HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1
[ "$(pinned $NEW1)/$(pinned $NEW2)" = ens224/ ] && ok "the settings of a card that was left out go to no other" || fail "the settings of a card that was left out: $(pinned $NEW1)/$(pinned $NEW2), not ens224/"
# A card that nobody set up is the likeliest to be left out: no settings speak of it.
stay bare "2 3" 1 ens224 ens256; names2 ens224/ens256 "the first was, and has no settings"
stay bare2 "3 4" "1 2" ens160 ens224 ens256; names2 ens224/ens256 "the first two were, and one of them has no settings"; has 'taken to be card(s) 2 of the source' "$OUT" "and the record says which"
stay bare3 "1 4" "2 3" ens160 ens256; names2 ens160/ens256 "the two in the middle were, without settings"; has 'card(s) 2 3 of the source' "$OUT" "and the record names both"
stay nothing "1 2" 3; HCIMIG_LOCAL_MACS="$NEW1 $NEW2" fix_nics > "$OUT" 2>&1; [ "$(pinned $NEW1)$(pinned $NEW2)$WARNINGS" = 0 ] && ok "no settings for any card: none gets a name" || fail "no settings for any card: $(pinned $NEW1)/$(pinned $NEW2), $WARNINGS warning(s)"
OPT=()
# The cards of a team are cards, though their files say TeamPort; more
# addresses of a card in a file of their own are none.
rhtwo team; rm -f "$R"/etc/sysconfig/network-scripts/*; rhfile team0 'DEVICE=team0\nDEVICETYPE=Team\n'
rhfile team0-port1 'DEVICE=ens192\nDEVICETYPE=TeamPort\nTEAM_MASTER=team0\n'; rhfile team0-port2 'DEVICE=ens224\nDEVICETYPE=TeamPort\nTEAM_MASTER=team0\n'; names2 ens192/ens224 "the cards of a team"
rhtwo range; rhfile ens192-range0 'IPADDR_START=192.0.2.11\nIPADDR_END=192.0.2.20\nCLONENUM_START=0\n'; names2 ens192/ens224 "a range of addresses is no card"
# Debian and Ubuntu: a member of a bond is a card, also when the mode of the
# bond stands with it; the bond itself is none, whatever it is called.
npguest bonded "$VMW2" ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/etc/network"
{ for i in eth0 eth1; do printf 'auto %s\niface %s inet manual\n  bond-mode active-backup\n  bond-master uplink\n' $i $i; done; printf 'auto uplink\niface uplink inet static\n  address 192.0.2.10/24\n  bond-mode active-backup\n  bond-slaves none\n'; } > "$R/etc/network/interfaces"
names2 eth0/eth1 "the cards of a bond in ifupdown's file"
# A card whose driver this system's kernel does not know here: nothing is said against its settings.
npguest unk "$AZ" $'network:\n  version: 2\n  ethernets:\n    any:\n      match: {driver: "hv_netvsc"}\n      dhcp4: true'; OPT=([nic_model]=asis); HCIMIG_LOCAL_NIC_IDS="$NEW1=15b3:1015" HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
[ "$WARNINGS" = 0 ] && has 'driver: "hv_netvsc"' "$R/etc/netplan/50-cloud-init.yaml" "a card with a driver that is not known here: the settings stay, without a warning" || fail "unknown driver: $WARNINGS warning(s)"
OPT=()
# The distribution's own files for networkd, as they are in this container: none of them is for a card.
[ -z "$(R=/; networkd_rules /usr/lib/systemd/network)" ] && ok "systemd's own files are not taken for settings of a card ($(ls /usr/lib/systemd/network/*.network 2>/dev/null | wc -l) files)" || fail "systemd's own files: $(R=/; networkd_rules /usr/lib/systemd/network)"

# 26. Amazon Linux 2023: a file of the distribution asks for Amazon's drivers, and nothing else is there for a card.
npguest al2023 '{"platform":"linux","nics":[{"name":"ens5","mac":"02:00:00:00:00:01"}]}' ''; rm -rf "$R/etc/netplan"; mkdir -p "$R/usr/lib/systemd/network" "$R/etc/systemd/system/multi-user.target.wants"
ln -s /usr/lib/systemd/system/systemd-networkd.service "$R/etc/systemd/system/multi-user.target.wants/systemd-networkd.service"
printf '[Match]\nDriver=ena ixgbevf vif\n\n[Link]\nMTUBytes=9001\n\n[Network]\nDHCP=yes\n' > "$R/usr/lib/systemd/network/80-ec2.network"; printf '[Match]\nKind=veth\nName=ve-*\n[Network]\nDHCP=yes\n' > "$R/usr/lib/systemd/network/80-container-ve.network"
printf '[Match]\nDriver=mlx5_core\n[Link]\nUnmanaged=yes\n' > "$R/usr/lib/systemd/network/yy-sriov.network"
cp -r "$R/usr/lib/systemd/network" "$T/al.before"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
has 'Driver=virtio_net' "$R/etc/systemd/network/80-ec2.network" "Amazon Linux: a copy in /etc is for the new card"
has 'DHCP=yes' "$R/etc/systemd/network/80-ec2.network" "with the network settings of the original"
grep -q '^MTUBytes' "$R/etc/systemd/network/80-ec2.network" && fail "Amazon's packet size of 9001 went along" || ok "without Amazon's packet size"
diff -r "$R/usr/lib/systemd/network" "$T/al.before" >/dev/null && [ "$(ls "$R/etc/systemd/network")" = 80-ec2.network ] && [ "$WARNINGS" = 0 ] && ok "the distribution's files are untouched, one for cards systemd leaves alone is not copied" || fail "Amazon Linux: $(ls "$R/etc/systemd/network"), $WARNINGS warning(s)"
rm -rf "$R/etc/systemd/network"; printf '[Match]\nMACAddress=02:00:00:00:00:01\n[Network]\nDHCP=yes\n' > "$R/usr/lib/systemd/network/70-own.network"; mkdir -p "$R/etc/systemd/network"; mv "$R/usr/lib/systemd/network/70-own.network" "$R/etc/systemd/network/"; HCIMIG_LOCAL_MACS=$NEW1 fix_nics > "$OUT" 2>&1
[ ! -e "$R/etc/systemd/network/80-ec2.network" ] && ok "nothing is added where a file of the system's own fits" || fail "a copy was added without need"

# 27. SUSE 9 and 10: the card's address is in the names of its files.
guest sles10; rm -rf "$R/etc/netplan" "$R"/etc/udev/rules.d/*; N=$R/etc/sysconfig/network; mkdir -p "$N/ifservices-eth-id-00:50:56:AA:BB:01"
printf "BOOTPROTO='static'\nIPADDR='192.0.2.20/24'\nSTARTMODE='auto'\n" | tee "$N/ifcfg-eth-id-00:50:56:AA:BB:01" > "$N/ifcfg-eth-id-00:50:56:aa:bb:09"
echo '192.0.2.128/25 192.0.2.1' > "$N/ifroute-eth-id-00:50:56:AA:BB:01"
echo '{"machine":{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
OPT=(); WARNINGS=0; HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:27" fix_nics > "$OUT" 2>&1
grep -qs 192.0.2.20 "$N/ifcfg-eth-id-fe:fc:fe:11:22:27" && [ -s "$N/ifroute-eth-id-fe:fc:fe:11:22:27" ] && [ -d "$N/ifservices-eth-id-fe:fc:fe:11:22:27" ] && ! ls "$N" | grep -qi 'aa:bb:01' && ok "SUSE 10: the files named after the old address have the new one in their names" || fail "SUSE 10: $(ls "$N" | tr '\n' ' ')"
[ -e "$N/ifcfg-eth-id-00:50:56:aa:bb:09" ] && ok "a file of another card keeps its name" || fail "a file of another card was renamed"
has "settings files updated to the new MAC address: 3" "$OUT" "and the record counts them"
has "ifcfg-eth-id-00:50:56:AA:BB:01: renamed to ifcfg-eth-id-fe:fc:fe:11:22:27" "$OUT" "with both names"
[ "$WARNINGS" = 0 ] && ok "no warning" || fail "unexpected warning: $(grep WARN "$OUT")"

# 28. A settings file that cannot be written: a warning, and the record does not
#     say that it was changed.
guest full; rm -f "$R"/etc/udev/rules.d/*; echo 'alias eth0 pcnet32' > "$R/etc/modprobe.conf"; echo '{"machine":{"nics":[{"name":"eth0","mac":"00:50:56:aa:bb:01"}]},"options":{}}' > "$JOB"
OPT=(); WARNINGS=0; ( put_text() { warn "${2#"$R"} could not be changed"; return 2; }; guest_driver_for() { echo e1000; }; local_nic_id() { echo "8086 100e"; }; HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:28" fix_nics ) > "$OUT" 2>&1
grep -q 'WARN: /etc/netplan/50-cloud-init.yaml could not be changed' "$OUT" && grep -q 'WARN: /etc/modprobe.conf could not be changed' "$OUT" && ok "files that cannot be written: warned of" || fail "no warning: $(cat "$OUT")"
grep -q ' -> ' "$OUT" && fail "the record says that they were changed: $(grep ' -> ' "$OUT")" || ok "and the record does not say that they were changed"

# 29. Which of the source's addresses came from DHCP, and does the new VM get
#     another one there (card), the same (same), or is that open (id)? "-":
#     nothing is said, and an address that answers holds the new VM.
A=00:50:56:aa:bb:01; B=00:50:56:aa:bb:02; NM=etc/NetworkManager
root() { R=$T/root.lease; rm -rf "$R"; mkdir -p "$R/etc/udev/rules.d"; JOB=$T/job.lease.json; OPT=(); MACH='"platform":"linux"'; NICS="{\"name\":\"eth0\",\"mac\":\"$A\",\"addrs\":[\"192.0.2.10/24\",\"fe80::1/64\"]}"; GUEST_ADDRS=; GUEST_LEASES=; LEASES_ASKED=0; HERE=""; }
put() { mkdir -p "$R/$(dirname "$1")"; printf "$2" > "$R/$1"; } # FILE TEXT
lease() { # WANT TITLE
  local got; echo "{\"machine\":{$MACH,\"nics\":[$NICS]},\"options\":{}}" > "$JOB"
  ga_linux "$R"; HCIMIG_LOCAL_NAMES=$HERE HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:01 fe:fc:fe:11:22:02" fix_nics > "$OUT" 2>&1
  got=$(ga_result | sed -n 's/.*RESULT dhcp-addrs=//p'); [ "${got:--}" = "$1" ] && ok "DHCP: $2" || { fail "DHCP: $2 (got: ${got:--}, want: $1)"; cat "$OUT"; }
}
CARD=192.0.2.10=card SAME=192.0.2.10=same MAY=192.0.2.10=id
root; put etc/netplan/01.yaml 'network:\n  version: 2\n  ethernets:\n    eth0:\n      dhcp4: true\n'; lease $MAY "netplan: the machine-id is copied, the card's place is another"
has "192.0.2.10 from DHCP" "$OUT" "and the record says so"
root; put etc/netplan/01.yaml 'network:\n  ethernets:\n    eth0:\n      dhcp4: yes   # by the card\n      dhcp-identifier: mac\n'; lease $CARD "netplan with dhcp-identifier: mac"
root; put etc/netplan/01.yaml 'network:\n  renderer: NetworkManager\n  ethernets:\n    eth0: {dhcp4: true}\n'; lease $CARD "netplan for NetworkManager, which sends the card's address"
root; put etc/netplan/00.yaml 'network:\n  renderer: NetworkManager\n'; put etc/netplan/01.yaml 'network: {ethernets: {eth0: {dhcp4: true, renderer: networkd}}}\n'; lease $MAY "netplan: what one card says counts before what is said for all"
root; put etc/netplan/01.yaml 'network:\n  wifis:\n    wlan0:\n      renderer: NetworkManager\n  ethernets:\n    eth0:\n      dhcp4: true\n'; lease $MAY "netplan: what a wireless card says is not for the others"
root; put etc/netplan/01.yaml 'network:\n  ethernets:\n    eth0:\n      dhcp4: false\n      dhcp6: true\n'; lease - "netplan without DHCP for IPv4: the address is from somewhere else"
root; put etc/netplan/01.yaml 'network:\n  ethernets:\n    eth0:\n      addresses: [192.0.2.10/24]\n'; lease - "netplan with a fixed address"
root; NICS=${NICS//eth0/ens18}; put etc/netplan/01.yaml 'network:\n  ethernets:\n    ens18:\n      dhcp4: true\n'; HERE="fe:fc:fe:11:22:01=ens18"; lease $SAME "netplan, and the new card sits where the old one did: the same identifier"
root; put etc/netplan/01.yaml 'network:\n  ethernets:\n    eth0:\n      dhcp4: true\n'; HERE="fe:fc:fe:11:22:01=eth0"; lease $MAY "a name that says nothing of the place is not taken for one"
root; put etc/netplan/01.yaml 'network:\n  ethernets:\n    a:\n      match: {macaddress: "00:50:56:AA:BB:01"}\n      set-name: eth0\n      addresses: [192.0.2.10/24]\n    b:\n      match: {macaddress: "00:50:56:aa:bb:02"}\n      set-name: eth1\n      dhcp4: true\n      dhcp-identifier: mac\n'
NICS="$NICS,{\"name\":\"eth1\",\"mac\":\"$B\",\"addrs\":[\"198.51.100.7/24\"]}"; lease 198.51.100.7=card "one card with a fixed address, one with DHCP: said of that one only"
root; put etc/systemd/network/a.network '[Match]\nName=eth*\n[Network]\nDHCP=ipv4\n'; lease $MAY "systemd-networkd"
root; put etc/systemd/network/a.network '[Match]\nName=eth*\n[Network]\nDHCP=yes\n[DHCPv4]\nClientIdentifier=mac\n'; lease $CARD "systemd-networkd with ClientIdentifier=mac"
root; put etc/systemd/network/a.network '[Match]\nName=eth*\n[Network]\nDHCP=ipv6\n'; lease - "systemd-networkd with DHCP for IPv6 only"
IF=etc/sysconfig/network-scripts/ifcfg-eth0
root; put $IF 'DEVICE=eth0\nBOOTPROTO="dhcp"\nONBOOT=yes\n'; lease $CARD "Red Hat's ifcfg"
root; put $IF 'DEVICE=eth0\nBOOTPROTO=DHCP\nDHCP_CLIENT_ID=web1\n'; lease $SAME "Red Hat's ifcfg with an identifier of its own"
root; put $IF 'DEVICE=eth0\nBOOTPROTO=none\n'; lease - "Red Hat's ifcfg without DHCP: a script set the address"
root; put $IF 'DEVICE=eth0\nMASTER=bond0\nSLAVE=yes\n'; put etc/sysconfig/network-scripts/ifcfg-bond0 'DEVICE=bond0\nTYPE=Bond\nBOOTPROTO=dhcp\n'; lease - "an address on a bond"
root; put $IF 'DEVICE=eth0\nBOOTPROTO=dhcp\n'; NICS=${NICS/\"fe80/\"192.0.2.99\/24\",\"fe80}; lease - "a second address on the card: one of them may be a cluster's"
root; put $IF 'DEVICE=eth0\nBOOTPROTO=dhcp\n'; put etc/dhcp/dhclient.conf '# send dhcp-client-identifier "a";\nsend dhcp-client-identifier = hardware;\n'; lease $CARD "dhclient told to send the card's address"
root; put $IF 'DEVICE=eth0\nBOOTPROTO=dhcp\n'; put etc/dhclient-eth0.conf 'interface "eth0" { send dhcp-client-identifier "web1"; }\n'; lease $SAME "dhclient told to send a name"
P=$NM/system-connections/a.nmconnection
root; put $P '[connection]\ntype=ethernet\ninterface-name=eth0\n[ipv4]\nmethod=auto\n'; lease $CARD "NetworkManager"
root; put $P '[connection]\ntype=ethernet\ninterface-name=eth0\n[ipv4]\nmethod=auto\ndhcp-client-id=duid\n'; lease $SAME "NetworkManager with an identifier made of the machine-id and the card's name"
root; put $P '[connection]\ntype=ethernet\ninterface-name=eth0\n[ipv4]\nmethod=auto\n'; put $NM/conf.d/a.conf '[connection]\nipv4.dhcp-client-id=stable\n'; lease $SAME "NetworkManager with one set for all connections"
root; put $P '[connection]\ntype=ethernet\ninterface-name=eth0\n[ipv4]\nmethod=auto\ndhcp-client-id=mac\n'; put $NM/conf.d/a.conf '[connection]\nipv4.dhcp-client-id=stable\n'; lease $CARD "the profile's own word counts before that"
root; put $P '[connection]\ntype=ethernet\ninterface-name=eth0\n[ipv4]\nmethod=disabled\n'; lease - "NetworkManager without IPv4"
nm_on() { mkdir -p "$R/etc/systemd/system/multi-user.target.wants"; ln -s /usr/lib/systemd/system/NetworkManager.service "$R/etc/systemd/system/multi-user.target.wants/"; }
root; nm_on; lease $CARD "no settings at all: NetworkManager asks DHCP by itself"
root; nm_on; put usr/lib/NetworkManager/conf.d/00-server.conf '[main]\nno-auto-default=*\n'; lease - "no settings, and NetworkManager is told not to"
root; lease - "no settings, and nothing known that would ask DHCP"
root; put etc/network/interfaces 'auto eth0\niface eth0 inet dhcp\niface eth0 inet6 auto\n'; lease $CARD "Debian's interfaces"
root; put etc/network/interfaces 'auto eth0\niface eth0 inet dhcp\n    client web1\n'; lease $SAME "Debian's interfaces with an identifier"
root; put etc/network/interfaces 'auto eth0\niface eth0 inet manual\n'; lease - "Debian's interfaces without DHCP"
S=etc/sysconfig/network W=var/lib/wicked/lease-eth0-dhcp-ipv4.xml
root; put $S/ifcfg-eth0 "BOOTPROTO='dhcp'\nSTARTMODE='auto'\n"; lease $CARD "SUSE before wicked"
root; put $S/ifcfg-eth0 "BOOTPROTO='dhcp4'\n"; put $W '<lease>\n  <client-id>01:00:50:56:aa:bb:01</client-id>\n</lease>\n'; lease $CARD "wicked that sent the card's address"
root; put $S/ifcfg-eth0 "BOOTPROTO='dhcp'\n"; put $W '<lease>\n  <client-id>ff:00:00:00:01:00:01</client-id>\n</lease>\n'; lease $SAME "wicked that sent its own identifier, kept by the card's name"
root; put $S/ifcfg-eth0 "BOOTPROTO='dhcp'\n"; mkdir -p "$R/var/lib/wicked"; lease $MAY "wicked without a lease to go by"
root; put $S/ifcfg-eth0 "BOOTPROTO='dhcp6'\n"; lease - "SUSE with DHCP for IPv6 only"
root; put $S/ifcfg-eth0 "BOOTPROTO='dhcp'\n"; put $S/dhcp 'DHCLIENT_CLIENT_ID="web1"\n'; lease $SAME "SUSE with an identifier for all cards"
root; put $IF 'DEVICE=eth0\nBOOTPROTO=dhcp\n'; OPT=([keep_mac]=1); lease - "the new VM gets the source's MAC address"
root; put $IF 'DEVICE=eth0\nBOOTPROTO=dhcp\n'; MACH='"boot_image":true'; lease - "started from the boot image: the address is the image's"
root; put etc/netplan/01.yaml 'network:\n  ethernets:\n    ens160:\n      dhcp4: true\n'; MACH='"platform":"vmware"'; NICS=${NICS/eth0/Network adapter 1}; lease $MAY "read through its platform: the card is found by the settings"
root; put $IF 'DEVICE=eth0\nBOOTPROTO=dhcp\n'; lease $CARD "two systems on the disks, the first"
R=$T/root.lease2; mkdir -p "$R/etc/udev/rules.d"; put $IF 'DEVICE=eth0\nBOOTPROTO=static\nIPADDR=192.0.2.10\n'; lease - "and the second fixes the address: which one starts is not known here"

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS FAILED"; exit 1; }
