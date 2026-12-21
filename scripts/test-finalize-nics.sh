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
edit_inplace() { local f=$1 t; shift; t=$(mktemp); if sed "$@" "$f" > "$t" && ! cmp -s "$t" "$f"; then cat "$t" > "$f"; fi; rm -f "$t"; }
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
eval "$(sed -n '/^# BEGIN kernels/,/^# END kernels/p' "$FIN")"
eval "$(sed -n '/^# BEGIN nics/,/^# END nics/p' "$FIN")"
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

# 2. VM read through its platform: the label is not an interface name.
guest b; echo '{"machine":{"nics":[{"name":"Network adapter 1","mac":"00:50:56:AA:BB:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:44" fix_nics > "$OUT" 2>&1
lacks 'Network adapter' "$R/etc/udev/rules.d/70-hcimig-net.rules" "a platform label is never written as an interface name"
has 'NAME="ens160"' "$R/etc/udev/rules.d/70-hcimig-net.rules" "the card gets the name the system's own settings use"
has 'fe:fc:fe:11:22:44' "$R/etc/netplan/50-cloud-init.yaml" "the address is still updated in netplan"

# 2b. A label and no settings that name a card: nothing is pinned.
guest b2; rm -f "$R"/etc/netplan/*; echo '{"machine":{"nics":[{"name":"Network adapter 1","mac":"00:50:56:AA:BB:01"}]},"options":{}}' > "$JOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:11:22:44" fix_nics > "$OUT" 2>&1
[ ! -e "$R/etc/udev/rules.d/70-hcimig-net.rules" ] && ok "a label with no settings to go by: no rule written" || fail "wrote a rule without a name to go by"
has "name no network card" "$OUT" "and the record says that the system's own settings name no card"
# The lab case: netplan present but with an empty list of cards.
guest b3; printf 'network:\n    ethernets: {}\n    version: 2\n' > "$R/etc/netplan/50-cloud-init.yaml"; echo '{"machine":{"nics":[{"name":"Network adapter 1","mac":"00:50:56:AA:BB:01"}]},"options":{}}' > "$JOB"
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

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS FAILED"; exit 1; }
