#!/bin/sh
# Test where the boot image takes its settings from, and that a manager
# address in them is only data:
#   scripts/test-bootconfig.sh
# - load-config reads the settings only from the boot medium the first stage
#   checked (/etc/hcimig-medium), or, after a compatibility start or a
#   network boot, from the one hcimig CD or USB stick; a volume labelled
#   HCIMIG on any other disk (a disk copied from a source) is not read, and
#   one log line says so, whatever order the devices are listed in;
# - every way the settings arrive still works: the image of a new VM (CD),
#   the manager's own image, a source's image, a collector's image, a USB
#   stick of a physical server, the compatibility start, a network boot,
#   the plain release image;
# - a manager address that is not a host name, an IPv4 address or an IPv6
#   address in brackets with a port is refused at the start, plainly, and
#   nothing runs by itself; the console menu never runs it as a command;
# - a disk on USB of a new machine is left alone until a person chooses it on
#   the console menu.
# Runs in a container without network. Block devices, blkid and mount are
# stand-ins: which device a real machine lists and in what order is only
# seen on a real boot (the emulator cases and the lab).
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --network none -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-bootconfig.sh --inside
fi
command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq >/dev/null 2>&1; }
command -v jq >/dev/null 2>&1 || { echo "FAIL jq is not available in the test container"; exit 1; }
set +e -u
L=/src/bootimg/rootfs/usr/lib/hcimig
MENU=/src/bootimg/rootfs/usr/bin/hcimig-menu
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }

# --- stand-ins ----------------------------------------------------------
F=/tmp/fake; SB=$F/sys/class/block
mkdir -p /usr/lib/hcimig /tmp/bin
printf '#!/bin/sh\nexit 0\n' > /usr/lib/hcimig/data-disk; chmod +x /usr/lib/hcimig/data-disk
printf '#!/bin/sh\nexit 0\n' > /tmp/bin/udevadm
printf '#!/bin/sh\nexit 0\n' > /tmp/bin/sleep
# blkid: the volumes labelled HCIMIG are listed in the order of $F/labelled;
# "blkid -L" gives the first of them, as libblkid gives one of them.
cat > /tmp/bin/blkid <<'EOF'
#!/bin/bash
F=/tmp/fake
case "$*" in
  "-L HCIMIG") d=$(head -1 $F/labelled 2>/dev/null); [ -n "$d" ] && echo "$d" || exit 2 ;;
  "-t LABEL=HCIMIG -o device") [ -s $F/labelled ] && cat $F/labelled || exit 2 ;;
  "-o value -s TYPE /dev/"*) d=${5#/dev/}; cat "$F/media/$d/.type" 2>/dev/null || exit 2 ;;
  *) exit 2 ;;
esac
EOF
# mount: copies what the stand-in volume holds; -t must match its type.
cat > /tmp/bin/mount <<'EOF'
#!/bin/bash
t=""; a=()
while [ $# -gt 0 ]; do case "$1" in -t) t=$2; shift 2 ;; -o) shift 2 ;; *) a+=("$1"); shift ;; esac; done
d=${a[0]##*/}; m=/tmp/fake/media/$d
[ -d "$m" ] && [ ! -e "/tmp/fake/unreadable.$d" ] || exit 32
[ -z "$t" ] || [ "$t" = "$(cat "$m/.type")" ] || exit 32
cp -a "$m/." "${a[1]}/"
EOF
printf '#!/bin/sh\nrm -rf "$1"/* "$1"/.type\n' > /tmp/bin/umount
chmod +x /tmp/bin/*

reset() { rm -rf "$F" /etc/hcimig-medium; mkdir -p "$SB" "$F/media"; : > "$F/labelled"; }
# dev NAME BUS [PARENT]: a block device on a bus (ata, virtio, usb); with a
# parent, a partition of it.
dev() {
  local p
  if [ -n "${3:-}" ]; then p=$(readlink -f "$SB/$3")/$1; mkdir -p "$p"; : > "$p/partition"
  else
    case "$2" in
      usb) p=$F/sys/devices/pci0000:00/0000:00:14.0/usb2/2-1/2-1:1.0/host6/target6:0:0/6:0:0:0/block/$1 ;;
      *) p=$F/sys/devices/pci0000:00/0000:00:1f.2/$2/block/$1 ;;
    esac
    mkdir -p "$p"
  fi
  ln -sfn "$p" "$SB/$1"
}
# vol DEV TYPE [SETTINGS]: a volume labelled HCIMIG (listed by blkid in the
# order vol is called), with the configuration slot of an image.
vol() {
  mkdir -p "$F/media/$1/hcimig"; echo "$2" > "$F/media/$1/.type"; echo "/dev/$1" >> "$F/labelled"
  if [ -n "${3:-}" ]; then
    { printf '#HCIMIG-CONFIG-SLOT-v1#\n%s' "$3"; head -c 200 /dev/zero | tr '\0' ' '; } > "$F/media/$1/hcimig/config.json"
  fi
}
medium() { echo "$1" > /etc/hcimig-medium; }        # what the first stage records
run() { rm -rf /run/hcimig /run/systemd/network; PATH=/tmp/bin:$PATH HCIMIG_SYSBLOCK=$SB HCIMIG_CMDLINE="${1:-}" bash "$L/load-config" > "$F/out" 2>&1; }
get() { jq -r --arg k "$1" '.[$k] // empty' /run/hcimig/config.json 2>/dev/null; }
mode() { cat /run/hcimig/mode 2>/dev/null; }
logged() { grep -c "a volume labelled HCIMIG on /dev/$1 was not used" "$F/out" 2>/dev/null; }
refused() { [ -s /run/hcimig/config-error ] && [ "$(mode)" = shell ]; }

REAL='{"mode":"receiver","manager":"https://10.0.0.5:8443#sha256=aa11","enroll":"k1"}'
DECOY='{"mode":"receiver","manager":"https://decoy.invalid:8443#sha256=bb22","enroll":"x"}'

# --- (a) the real medium wins over a decoy, in either order ------------
for order in decoy-first real-first; do
  reset; dev sr0 ata; dev vda virtio; dev vdb virtio; dev vdb1 virtio vdb
  if [ $order = decoy-first ]; then vol vdb1 ext4 "$DECOY"; vol sr0 iso9660 "$REAL"
  else vol sr0 iso9660 "$REAL"; vol vdb1 ext4 "$DECOY"; fi
  medium sr0; run
  is "$(get manager)" "https://10.0.0.5:8443#sha256=aa11" "new VM, $order: the manager of the boot medium, not of the copied disk"
  is "$(logged vdb1)" 1 "new VM, $order: one log line names the volume that was not used"
  is "$(cat /run/hcimig/medium 2>/dev/null)" /dev/sr0 "new VM, $order: the medium read is noted"
done
# A copied disk that holds a whole hcimig ISO with other settings.
for order in decoy-first real-first; do
  reset; dev sr0 ata; dev vdb virtio
  if [ $order = decoy-first ]; then vol vdb iso9660 "$DECOY"; vol sr0 iso9660 "$REAL"
  else vol sr0 iso9660 "$REAL"; vol vdb iso9660 "$DECOY"; fi
  medium sr0; run
  is "$(get manager)" "https://10.0.0.5:8443#sha256=aa11" "ISO 9660 decoy on a disk, $order: not read"
  rm -f /etc/hcimig-medium; run   # compatibility start: no record of the first stage
  is "$(get manager)" "https://10.0.0.5:8443#sha256=aa11" "compatibility start, ISO 9660 decoy on a disk, $order: the CD is read"
  is "$(logged vdb)" 1 "compatibility start, $order: the disk's volume is named as not used"
done
# Only a decoy and no medium at all: nothing of it is read.
reset; dev vdb virtio; vol vdb iso9660 "$DECOY"; run "hcimig.mode=receiver"
is "$(get manager)" "" "no hcimig CD or stick, a decoy on a disk: its settings are not read"
is "$(logged vdb)" 1 "and it is named as not used"

# --- (b) a manager address that is a command ----------------------------
for m in 'https://a$(touch${IFS}proof2)b' 'https://a`touch proof3`b:8443/x' 'https://10.0.0.5:8443;touch proof4' 'https://-oProxyCommand=x:8443'; do
  reset; dev sr0 ata; vol sr0 iso9660 "$(jq -cn --arg m "$m" '{mode:"receiver",manager:$m}')"; medium sr0
  run
  refused && ok "refused at the start: $m" || fail "not refused at the start: $m (mode $(mode))"
  is "$(get manager)" "" "and no manager is left in the settings: $m"
done
grep -q "not a valid manager address" /run/hcimig/config-error 2>/dev/null && ok "the console is told why" || fail "no reason for the console: $(cat /run/hcimig/config-error 2>/dev/null)"
reset; run 'hcimig.mode=source hcimig.manager=https://a$(id)b'
refused && ok "a command typed on the kernel command line is refused too" || fail "kernel command line not refused"
reset; dev sr0 ata; vol sr0 iso9660 '{"mode":"receiver","manager":"https://10.0.0.5:8443","ip":"192.0.2.9/24\nDNS=203.0.113.66"}'; medium sr0; run
refused && ok "a value with a line break (into a network file) is refused" || fail "a value with a line break was taken"
reset; dev sr0 ata; vol sr0 iso9660 '{"mode":"receiver","manager":["https://10.0.0.5:8443"]}'; medium sr0; run
refused && ok "a value that is not text is refused" || fail "a value that is not text was taken"

# The console menu: the address from the settings is never run.
mkdir -p /tmp/menu; cd /tmp/menu || exit 1
for m in 'https://a$(touch${IFS}proof5)b' 'https://a`touch proof6`b:8443/x' 'https://a$(touch${IFS}proof7):8443'; do
  jq -cn --arg m "$m" '{manager:$m}' > /tmp/menu/cfg.json
  ( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; gather ) >/dev/null 2>&1
done
is "$(ls /tmp/menu | grep -c proof)" 0 "menu: no command in the manager address ran"
jq -cn '{manager:"https://[fd00::5]:9443#sha256=aa"}' > /tmp/menu/cfg.json
got=$( ( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; tcp_open() { echo "$1|$2" > /tmp/menu/asked; }; gather; echo "$MGR" ) 2>/dev/null | tail -1)
is "$(cat /tmp/menu/asked 2>/dev/null)|$got" "[fd00::5]|9443|[fd00::5]:9443" "menu: an IPv6 manager is tested on its own port"
jq -cn '{manager:"https://10.0.0.5:8443#sha256=aa"}' > /tmp/menu/cfg.json
rm -f /tmp/menu/asked
got=$( ( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; tcp_open() { echo "$1|$2" > /tmp/menu/asked; }; gather; echo "$MGR" ) 2>/dev/null | tail -1)
is "$(cat /tmp/menu/asked 2>/dev/null)|$got" "10.0.0.5|8443|10.0.0.5:8443" "menu: the manager's host and port are tested"
( source "$MENU" >/dev/null 2>&1; tcp_open '127.0.0.1/1;touch proof8;' 1 ) >/dev/null 2>&1
[ ! -e /tmp/menu/proof8 ] && ok "menu: tcp_open takes host and port as data" || fail "menu: tcp_open ran its argument"
# Where a card is plugged in: a switch says it. Another machine on the same virtual switch
# (one that calls itself a station) is not it, also when it is heard first or last.
mkdir -p /tmp/lldp; PATH=/tmp/lldp:$PATH
said() { # NAME PORT VLAN STATION BRIDGE [VIA]
  printf 'lldp.eth0.via=%s\nlldp.eth0.rid=1\nlldp.eth0.chassis.name=%s\nlldp.eth0.chassis.mgmt-ip=192.0.2.2\n' "${6:-LLDP}" "$1"
  [ -z "$5" ] || printf 'lldp.eth0.chassis.Bridge.enabled=%s\nlldp.eth0.chassis.Router.enabled=off\n' "$5"
  [ -z "$4" ] || printf 'lldp.eth0.chassis.Station.enabled=%s\n' "$4"
  [ -z "$2" ] || printf 'lldp.eth0.port.ifname=%s\n' "$2"
  printf 'lldp.eth0.port.descr=uplink = 1\n'
  [ -z "$3" ] || printf 'lldp.eth0.vlan.vlan-id=%s\n' "$3"
}
heard() { cat > /tmp/lldp/said; printf '#!/bin/sh\ncat /tmp/lldp/said\n' > /tmp/lldp/lldpcli; chmod +x /tmp/lldp/lldpcli; ( source "$MENU" >/dev/null 2>&1; lldp_of eth0 ); }
is "$(said SW1 Gi1/0/12 20 '' on | heard)" "SW1 port Gi1/0/12 vlan 20" "switch port: name, port and VLAN"
is "$(said localhost '' '' on off | heard)" "" "switch port: another machine on the virtual switch is none"
is "$( (said localhost '' '' on off; said SW1 Gi1/0/12 20 '' on; said vm2 eth0 '' on off) | heard)" "SW1 port Gi1/0/12 vlan 20" "switch port: found among such machines"
is "$(said plain 7 '' '' '' | heard)" "plain port 7" "switch port: one that says nothing of what it is counts"
is "$(said esx1 vmnic2 '' on on | heard)" "esx1 port vmnic2" "switch port: a host that bridges is one"
is "$(said SW-C.example Gi0/3 '' '' on CDPv2 | heard)" "SW-C.example port Gi0/3" "switch port: heard by CDP"
is "$(said SW1 '' '' '' on | heard)" "SW1 port uplink = 1" "switch port: without a name, by its description"
is "$( (source "$MENU" >/dev/null 2>&1; cols() { echo 80; }; echo "11:22:33 $(printf 'word%.0s ' $(seq 1 30))" | under | awk '{ if (length($0) > 78) long++ } NR == 2 { at = match($0, /[^ ]/) } END { print NR, long + 0, at }') )" "3 0 12" "log: long lines go on under their own words"
# Typed on the console (key 3): a bad address is not saved; a good one is.
jq -cn '{manager:"https://10.0.0.5:8443"}' > /tmp/menu/cfg.json
( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; mode=shell; title() { :; }; pause() { :; }
  printf '%s\n\n' 'https://a$(touch${IFS}proof9)b' | set_manager ) >/dev/null 2>&1
is "$(jq -r .manager /tmp/menu/cfg.json)" "https://10.0.0.5:8443" "menu: a typed address that is not one is not saved"
( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; mode=shell; title() { :; }; pause() { :; }
  printf '%s\n\n' 'https://mgr-2.example.com:8443#sha256=cc' | set_manager ) >/dev/null 2>&1
is "$(jq -r .manager /tmp/menu/cfg.json)" "https://mgr-2.example.com:8443#sha256=cc" "menu: a typed host name is saved"
# type3 TYPED [SECRET]: key 3 on a machine whose manager has a name, an IP and a public address.
type3() {
  jq -cn '{manager:"https://hcimig.example.com:9443#sha256=aa",manager_ip:"https://10.0.0.5:9443#sha256=aa",manager_public:"https://mgr.example.com:443#sha256=aa",manager_local:"https://hcimig.example.com:9443#sha256=aa",enroll:"k1"}' > /tmp/menu/cfg.json
  ( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; mode=shell; title() { :; }; pause() { :; }
    printf '%s\n%s\n' "$1" "${2:-}" | set_manager ) >/dev/null 2>&1
  jq -r '[.manager,.manager_ip,.manager_public,.manager_local,.enroll]|map(. // "")|join("|")' /tmp/menu/cfg.json
}
rest="https://10.0.0.5:9443#sha256=aa|https://mgr.example.com:443#sha256=aa|"
is "$(type3 10.0.0.9)" "https://10.0.0.9:9443#sha256=aa|$rest|k1" "menu: the manager's new address alone is enough: its port and its key stay"
is "$(type3 https://10.0.0.9/)" "https://10.0.0.9:9443#sha256=aa|$rest|k1" "menu: also typed as a URL"
is "$(type3 10.0.0.9:443)" "https://10.0.0.9:443#sha256=aa|$rest|k1" "menu: with a port of its own"
is "$(type3 '[fd00::9]')" "https://[fd00::9]:9443#sha256=aa|$rest|k1" "menu: an IPv6 address alone"
is "$(type3 'https://10.0.0.9:8443#sha256=aa' k2)" "https://10.0.0.9:8443#sha256=aa|$rest|k2" "menu: the same manager by its whole URL, with a new secret"
is "$(type3 'https://10.0.0.7:8443#sha256=bb' k3)" "https://10.0.0.7:8443#sha256=bb||||k3" "menu: another manager: nothing of the one before is left"
# The code is asked for only where it can be needed: not of a machine that this manager let in.
is "$(type3 10.0.0.9 k2)" "https://10.0.0.9:9443#sha256=aa|$rest|k2" "menu: a machine that was never let in is asked for the code"
is "$(NODE=app01 type3 10.0.0.9 k2)" "https://10.0.0.9:9443#sha256=aa|$rest|k1" "menu: one that was let in is not"
is "$(NODE=app01 type3 'https://10.0.0.7:8443#sha256=bb' k3)" "https://10.0.0.7:8443#sha256=bb||||k3" "menu: for another manager it is"
is "$(type3 'fd00::9')" "https://hcimig.example.com:9443#sha256=aa|https://10.0.0.5:9443#sha256=aa|https://mgr.example.com:443#sha256=aa|https://hcimig.example.com:9443#sha256=aa|k1" "menu: what is no address changes nothing"
cd / || exit 1

# The address rule itself.
. "$L/config-rules" 2>/dev/null
for good in "https://10.0.0.5:8443#sha256=aa|10.0.0.5 8443" "https://mgr.example.com|mgr.example.com 8443" \
            "https://[fd00::5]:8443#sha256=aa|[fd00::5] 8443" "10.0.0.5:7443|10.0.0.5 7443" \
            "https://mgr.example.com:443/x?y|mgr.example.com 443" "https://dc_01.corp.local:8443|dc_01.corp.local 8443"; do
  is "$(manager_addr "${good%%|*}" 2>/dev/null)" "${good#*|}" "address rule takes ${good%%|*}"
done
for bad in "" "https://" "https://a b:8443" "https://a\$(id)b" "https://a:0" "https://a:65536" "https://a:x" \
           "https://fd00::5:8443" "https://[fd00::5;id]:8443" "https://[]:8443" "https://-x:8443" "https://a:8443:1"; do
  out=$(manager_addr "$bad" 2>/dev/null) && fail "address rule took '$bad' ($out)" || ok "address rule refuses '$bad'"
done

# --- (c) every way the settings legitimately arrive -------------------
# A new VM on HCI or SCP: the manager's image in a CD drive, the copied
# disks beside it (one without any label).
reset; dev sr0 ata; dev vda virtio; vol sr0 iso9660 '{"mode":"receiver","manager":"https://10.0.0.5:8443#sha256=aa","enroll":"k","manager_public":"https://mgr.example.com:443#sha256=aa"}'
medium sr0; run
is "$(mode)|$(get manager)|$(get enroll)|$(get manager_public)" "receiver|https://10.0.0.5:8443#sha256=aa|k|https://mgr.example.com:443#sha256=aa" "new VM: CD settings, public address included"
[ -e /run/hcimig/config-error ] && fail "new VM: refused" || ok "new VM: nothing refused"
# The image of a manager with a name holds its IP too.
reset; dev sr0 ata; dev vda virtio; vol sr0 iso9660 '{"mode":"receiver","manager":"https://hcimig.example.com:8443#sha256=aa","enroll":"k","manager_ip":"https://10.0.0.5:8443#sha256=aa"}'
medium sr0; run
is "$(get manager)|$(get manager_ip)" "https://hcimig.example.com:8443#sha256=aa|https://10.0.0.5:8443#sha256=aa" "new VM: the manager by its name and by its IP"
reset; dev sr0 ata; dev vda virtio; vol sr0 iso9660 '{"mode":"receiver","manager":"https://hcimig.example.com:8443","manager_ip":"https://10.0.0.5:1;id"}'
medium sr0; run
[ -e /run/hcimig/config-error ] && ok "new VM: an IP of the manager that is none is refused" || fail "new VM: a bad manager_ip was taken"
# The manager's own image (hcimig iso ... mode=manager).
reset; dev sr0 ata; dev vda virtio; vol sr0 iso9660 '{"mode":"manager","admin_token":"t0k"}'; medium sr0; run
is "$(mode)|$(get admin_token)" "manager|t0k" "manager's own image"
# A source started from its image (CD) and a collector's image.
reset; dev sr0 ata; dev sda ata; vol sr0 iso9660 '{"mode":"source","manager":"https://10.0.0.5:8443#sha256=aa","enroll":"hj1-x"}'; medium sr0; run
is "$(mode)|$(get manager)" "source|https://10.0.0.5:8443#sha256=aa" "source image"
reset; dev sr0 ata; vol sr0 iso9660 '{"mode":"collector","manager":"https://mgr.example.com:8443#sha256=aa","enroll":"e","name":"col-1"}'; medium sr0; run
is "$(mode)|$(get name)" "collector|col-1" "collector image"
# A physical server started from a USB stick written with the image: the
# stick shows as a whole device and as its first partition.
reset; dev sda ata; dev sdb usb; dev sdb1 usb sdb; vol sdb iso9660 "$REAL"; vol sdb1 iso9660 "$REAL"; medium sdb; run
is "$(get manager)|$(cat /run/hcimig/medium)" "https://10.0.0.5:8443#sha256=aa11|/dev/sdb" "USB stick of a physical server"
is "$(logged sdb1)" 0 "USB stick: its own partition is not reported as a stranger"
# Compatibility start (no first stage): from a CD, from a USB stick.
reset; dev sr0 ata; dev vda virtio; vol sr0 iso9660 "$REAL"; run
is "$(get manager)|$(cat /run/hcimig/medium)" "https://10.0.0.5:8443#sha256=aa11|/dev/sr0" "compatibility start from a CD"
reset; dev sda ata; dev sdb usb; dev sdb1 usb sdb; vol sdb1 iso9660 "$REAL"; vol sdb iso9660 "$REAL"; run
is "$(get manager)|$(cat /run/hcimig/medium)" "https://10.0.0.5:8443#sha256=aa11|/dev/sdb" "compatibility start from a USB stick"
# Network boot: no medium, the kernel command line only (IPv6 manager).
reset; run "hcimig.mode=source hcimig.manager=https://[fd00::5]:8443#sha256=aa"
is "$(mode)|$(get manager)" "source|https://[fd00::5]:8443#sha256=aa" "network boot: the kernel command line"
[ -e /run/hcimig/config-error ] && fail "network boot: refused" || ok "network boot: nothing refused"
# The plain release image: an empty slot.
reset; dev sr0 ata; vol sr0 iso9660 ""; medium sr0; run
is "$(mode)|$(get manager)" "receiver|" "plain release image: a stand-alone new VM"
[ -e /run/hcimig/config-error ] && fail "plain image: refused" || ok "plain image: nothing refused"
# The kernel command line still wins over the medium.
reset; dev sr0 ata; vol sr0 iso9660 "$REAL"; medium sr0; run "hcimig.mode=shell"
is "$(mode)|$(get manager)" "shell|https://10.0.0.5:8443#sha256=aa11" "kernel command line wins over the medium"

# --- what cannot be decided is said, not guessed ------------------------
reset; dev sr0 ata; dev sr1 ata; vol sr0 iso9660 "$REAL"; vol sr1 iso9660 "$DECOY"; run
refused && grep -q "sr0" /run/hcimig/config-error && grep -q "sr1" /run/hcimig/config-error \
  && ok "compatibility start with two hcimig media: refused, both named" || fail "two media: $(mode) $(cat /run/hcimig/config-error 2>/dev/null)"
reset; dev sr0 ata; vol sr0 iso9660 "$REAL"; medium sr0; : > "$F/unreadable.sr0"; run
refused && ok "the checked medium cannot be read any more: refused, said on the console" || fail "unreadable medium: mode $(mode)"
reset; dev sr0 ata; vol sr0 iso9660 "$REAL"; echo '../sda' > /etc/hcimig-medium; run
refused && ok "a record that is not a device name: refused" || fail "odd record taken: mode $(mode)"

# --- a source whose only disk the BIOS hides (Intel RST) ----------------
S=/tmp/sys; mkdir -p "$S/bus/pci/drivers/ahci/0000:00:17.0"; echo '{}' > /tmp/menu/cfg.json; rm -f /run/hcimig/config-error
# shown MODE DISKS: this machine's screen
shown() {
  local disks=$2; echo "$1" > /run/hcimig/mode
  ( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; HCIMIG_SYS=$S; lsblk() { printf '%s' "$disks"; }; gather; verdict; echo "TAG=$V_TAG"; draw ) 2>/dev/null
}
echo 1 > "$S/bus/pci/drivers/ahci/0000:00:17.0/remapped_nvme"
out=$(shown source "")
grep -q '^TAG=DISK NOT READABLE$' <<<"$out" && tr -s ' \n' ' ' <<<"$out" | grep -q 'copy it with the agent. Do not switch the BIOS to AHCI' && ok "a source whose only disk is behind Intel RST says so, before the network" || fail "Intel RST: $out"
out=$(shown source $'sda 1T disk 0 0\n')
! grep -q '^TAG=DISK NOT READABLE$' <<<"$out" && grep -q 'and 1 NVMe behind Intel RST' <<<"$out" && ok "with another disk: the hidden one is on the line below it" || fail "Intel RST beside a disk: $out"
out=$(shown receiver ""); grep -q 'whose disks may be lost, switch the BIOS to AHCI' <<<"$out" && ok "a destination is told to switch the BIOS" || fail "Intel RST on a destination: $out"
[ -z "$(sed 's/\x1b\[[0-9;]*m//g' <<<"$out" | grep 'RST\|AHCI' | awk 'length > 80')" ] && ok "within 80 columns" || fail "too wide: $out"
echo 0 > "$S/bus/pci/drivers/ahci/0000:00:17.0/remapped_nvme"
grep -q 'Intel RST' <<<"$(shown source "")" && fail "Intel RST named where nothing is hidden" || ok "a controller that hides nothing: not a word"

# --- a new machine with somebody's disk on USB --------------------------
reset; dev sda ata; dev sdb usb; rm -f /run/hcimig/config-error; export HCIMIG_SYSBLOCK=$SB
C=/run/hcimig/usb-disks; at=$(readlink -f "$SB/sdb"); two=$'sda 931.5G disk 0 0\nsdb 3.6T disk 0 0\n'
out=$(shown receiver "$two")
grep -q 'sda 931.5G .*will be OVERWRITTEN' <<<"$out" && ! grep 'OVERWRITTEN' <<<"$out" | grep -q sdb && grep -q 'on USB, left alone: sdb 3.6T' <<<"$out" && grep -q 'Use a disk on USB' <<<"$out" \
  && ok "a disk on USB is not among those that are overwritten, and can be chosen" || fail "disk on USB: $out"
grep -q '^TAG=NO DISK FOR THE COPY$' <<<"$(shown receiver $'sdb 3.6T disk 0 0\n')" && ok "no disk but on USB: said, with the key to press" || fail "only a disk on USB: $(shown receiver $'sdb 3.6T disk 0 0\n')"
out=$(shown source "$two")
grep -q 'sda 931.5G   sdb 3.6T .*read only' <<<"$out" && ! grep -q 'Use a disk on USB' <<<"$out" && ok "a source is only read: all its disks on one line" || fail "a source with a disk on USB: $out"
# probe-guest closes a source's disks for writing before it reads them: lsblk shows them as read-only from then on.
out=$(shown source $'sda 931.5G disk 0 1\n')
grep -q 'sda 931.5G .*read only' <<<"$out" && ok "a source's disks are on its screen also when they are closed for writing" || fail "a source whose disks are closed for writing: $out"
grep -q 'sda' <<<"$(shown receiver $'sda 931.5G disk 0 1\n')" && fail "a destination names a disk that cannot be written" || ok "a disk that cannot be written is none for a copy"
# --- a new VM that does not start: its disks are only read --------------
# said MODE LOG: the screen of a VM that is on its network, with what its service wrote
said() {
  local wrote=$2; echo "$1" > /run/hcimig/mode
  ( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; lsblk() { printf 'vda 60G disk 0 1\nvdb 60G disk 0 0\n'; }; journalctl() { echo "$2" > /tmp/menu/unit; printf '%s\n' "$wrote"; }
    gather; NIC_COUNT=1 LINK_UP=1 HAVE_IP=${IP-1} GW="" MGR=192.0.2.9:8443 MGR_OK=${REACHED-1} SVC=active; HCIMIG_MENU_GRACE=0 verdict; draw ) 2>/dev/null | sed 's/\x1b\[[0-9;]*m//g'
}
asked=$'role: asking the manager what this machine is. Nothing is written to its disks before it answers'
for l in "$asked" "$asked"$'\nrole: waiting: the manager cannot be reached yet (timeout); asking again'; do
  out=$(said receiver "$l"); grep -q 'not touched before the manager answers' <<<"$out" && ! grep -q OVERWRITTEN <<<"$out" && ok "nobody is told that disks are overwritten before the manager has answered" || fail "before the answer: $out"
done
grep -q 'vdb 60G .*will be OVERWRITTEN' <<<"$(said receiver "$asked"$'\nrole: the manager says this is a new VM (DESTINATION)\nenrolled with the manager as "x"')" && ok "a new VM says it after the answer" || fail "a new VM after the answer"
# --- a new VM on a network without DHCP: it takes an address by itself (hcimig role) ---
none="$asked"$'\nrole: waiting for an address: other machines have every address of 198.51.100.200-198.51.100.201/24. This one takes the next that is free.'
out=$(IP=0 said receiver "$none"); grep -q 'NO IP ADDRESS' <<<"$out" && grep -q '^ *Other machines have every address of' <<<"$out" && ! grep -q 'Press 1 to ask again' <<<"$out" && ok "no address is left: the screen says so" || fail "no address is left: $out"
out=$(REACHED=0 said receiver "$none"); grep -q 'MANAGER UNREACHABLE' <<<"$out" && grep -q '^ *Other machines have every address of' <<<"$out" && ok "also where the other card has one" || fail "no address is left, the other card has one: $out"
none="$none"$'\nrole: took the address 198.51.100.200/24 for the network card eth0, which got none from DHCP'
out=$(REACHED=0 said receiver "$none"); grep -q 'every address of' <<<"$out" && fail "it has an address: $out" || { grep -q 'Press 4 to test the path' <<<"$out" && ok "it has one: what else can be wrong" || fail "it has an address: $out"; }
grep -q 'Press 1 to ask again' <<<"$(IP=0 said receiver "$asked")" && ok "a network where no address was given to it: what a person can do" || fail "without a range"
out=$(said receiver "$asked"$'\nrole: the manager says this is a new VM (DESTINATION)\nrole: waiting for an address: looking for a free one of 198.51.100.200-198.51.100.201/24, because the network card eth1 got none from DHCP')
grep -q 'has not said what this VM is' <<<"$out" && fail "the manager has answered: $out" || ok "an address that is still looked for after the answer: nobody is told that the manager has said nothing"
reading=$'look: reading the disks of this VM. Nothing is written to them'
out=$(said look "$reading")
grep -q 'NEW VM (its disks are only read)' <<<"$out" && grep -q ' READING .*to see why this VM does not start' <<<"$out" && grep -q 'vda 60G   vdb 60G .*only read, nothing is changed' <<<"$out" && ! grep -qi 'overwritten\|7443\|Copy this' <<<"$out" && [ "$(cat /tmp/menu/unit)" = hcimig-look ] \
  && ok "the screen of a look: what it does, and that nothing is written" || fail "a look: $out"
echo '{"role":"look","look":{"job":"j"}}' > /run/hcimig/look.json
over=$'look: done: the manager has what was found\nlook: waiting: it gets its own disk back. Nothing is done here'
grep -q ' DONE .*in the web console' <<<"$(said look "$over")" && grep -q 'gets its own disk back by itself' <<<"$(said look "$over")" && ok "the disks are read: said, and what comes next" || fail "a look that is over: $(said look "$over")"
echo '{"role":"look","look":{"job":"j","hand":true}}' > /run/hcimig/look.json
grep -q 'Take this boot image out and start the machine from its own disk' <<<"$(said look "$over")" && ok "a machine that a person started from the image: what the person does next" || fail "by hand: $(said look "$over")"
out=$(said look "$reading"$'\nlook: waiting: a person ended it. Nothing is done here'); grep -q ' WAITING .*Nothing more is done here' <<<"$out" && grep -q 'a person ended it' <<<"$out" && ok "a look that was ended: the reason" || fail "ended: $out"
rm -f /run/hcimig/look.json
# choose TYPED...: what is typed on that screen; the list of chosen disks, and whether the service was restarted
choose() {
  rm -f "$C" /tmp/menu/restarted
  ( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; mode=receiver; ACT=${ACT:-}; title() { :; }; pause() { :; }; lsblk() { printf '%s' "$two"; }
    systemctl() { echo "$*" > /tmp/menu/restarted; }; DISKS="sda 931.5G   " USB="sdb 3.6T   "; printf '%s\n' "$@" | use_usb ) >/dev/null 2>&1
  echo "$(cat "$C" 2>/dev/null)|$(cat /tmp/menu/restarted 2>/dev/null)"
}
is "$(choose sda y)" "|" "a disk that is not on USB cannot be typed there"
is "$(choose sdb n)" "|" "no answer but yes chooses a disk"
is "$(ACT=copying choose sdb y)" "|" "not while a copy runs"
is "$(choose /dev/sdb y)" "$at|restart hcimig-receiver" "the chosen disk is kept by its place, and the service starts again with it"
out=$(shown receiver "$two")
grep -q 'sda 931.5G   sdb 3.6T .*will be OVERWRITTEN' <<<"$out" && ! grep -q 'left alone' <<<"$out" && ok "then it is one of the disks that are overwritten" || fail "chosen disk on USB: $out"
# The service hands over what was chosen, and nothing when nothing was.
printf '#!/bin/sh\nprintf "%%s\\n" "$@" > /tmp/menu/args\n' > /usr/bin/hcimig; chmod +x /usr/bin/hcimig
for x in swapoff vgchange mdadm systemd-run; do printf '#!/bin/sh\nexit 0\n' > /tmp/bin/$x; chmod +x /tmp/bin/$x; done
echo '{}' > /run/hcimig/config.json
PATH=/tmp/bin:$PATH bash "$L/run-receiver" >/dev/null 2>&1
is "$(grep -A1 -xF -- --usb-disk /tmp/menu/args | tail -n 1)" "$at" "the service gives the chosen disk to the program"
rm -f "$C"; PATH=/tmp/bin:$PATH bash "$L/run-receiver" >/dev/null 2>&1
is "$(grep -c usb /tmp/menu/args)|$(grep -cxF -- --all-disks /tmp/menu/args)" "0|1" "and none when nothing was chosen"

echo
[ "$FAILS" = 0 ] && echo "all checks passed" || echo "$FAILS check(s) failed"
[ "$FAILS" = 0 ]
