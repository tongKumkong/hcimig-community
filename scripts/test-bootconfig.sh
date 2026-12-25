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
#   nothing runs by itself; the console menu never runs it as a command.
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
# Typed on the console (key 3): a bad address is not saved; a good one is.
jq -cn '{manager:"https://10.0.0.5:8443"}' > /tmp/menu/cfg.json
( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; mode=shell; title() { :; }; pause() { :; }
  printf '%s\n\n' 'https://a$(touch${IFS}proof9)b' | set_manager ) >/dev/null 2>&1
is "$(jq -r .manager /tmp/menu/cfg.json)" "https://10.0.0.5:8443" "menu: a typed address that is not one is not saved"
( source "$MENU" >/dev/null 2>&1; cfg=/tmp/menu/cfg.json; mode=shell; title() { :; }; pause() { :; }
  printf '%s\n\n' 'https://mgr-2.example.com:8443#sha256=cc' | set_manager ) >/dev/null 2>&1
is "$(jq -r .manager /tmp/menu/cfg.json)" "https://mgr-2.example.com:8443#sha256=cc" "menu: a typed host name is saved"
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

echo
[ "$FAILS" = 0 ] && echo "all checks passed" || echo "$FAILS check(s) failed"
[ "$FAILS" = 0 ]
