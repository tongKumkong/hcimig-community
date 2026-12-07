#!/bin/sh
# Test what a manager booted from the image keeps on its data disk:
#   scripts/test-manager-keep.sh
# - load-config: network settings made on the console come back from the
#   data disk; the kernel command line wins over them
# - the console menu writes them (keep_net)
# - keep-syslog: the system log is copied, rotated and masked
# Runs in a container; --privileged for a mount point standing in for the
# data disk. Nothing outside the container is written.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-manager-keep.sh --inside
fi
command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq >/dev/null 2>&1; }
command -v jq >/dev/null 2>&1 || { echo "FAIL jq is not available in the test container"; exit 1; }
set +e -u
L=/src/bootimg/rootfs/usr/lib/hcimig
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
has()  { grep -qF -- "$1" "$2" 2>/dev/null && ok "$3" || fail "$3 (missing: $1)"; }
lacks(){ grep -qF -- "$1" "$2" 2>/dev/null && fail "$3 (found: $1)" || ok "$3"; }

# A stand-in for the data disk and for the script that mounts it.
mkdir -p /var/lib/hcimig /usr/lib/hcimig
mount -t tmpfs none /var/lib/hcimig || { echo "FAIL cannot mount a stand-in data disk"; exit 1; }
printf '#!/bin/sh\necho called >> /tmp/data-disk.calls\nexit 0\n' > /usr/lib/hcimig/data-disk; chmod +x /usr/lib/hcimig/data-disk
# No boot medium in a container: make the search for it quick.
mkdir -p /tmp/bin; printf '#!/bin/sh\nexit 2\n' > /tmp/bin/blkid; chmod +x /tmp/bin/blkid
printf '#!/bin/sh\nexit 0\n' > /tmp/bin/udevadm; chmod +x /tmp/bin/udevadm
printf '#!/bin/sh\nexit 0\n' > /tmp/bin/sleep; chmod +x /tmp/bin/sleep
run() { rm -rf /run/hcimig /run/systemd/network /tmp/data-disk.calls; PATH=/tmp/bin:$PATH HCIMIG_CMDLINE="$1" bash "$L/load-config"; }
cfg=/run/hcimig/config.json; net=/run/systemd/network/10-hcimig-static.network; saved=/var/lib/hcimig/console-settings.json

# 1. Nothing saved: the image's settings (here: the command line) apply.
rm -f "$saved"; run "hcimig.mode=manager"
is "$(cat /run/hcimig/mode)" manager "manager mode read"
[ -s /tmp/data-disk.calls ] && ok "a manager mounts its data disk before the network is set up" || fail "data-disk was not called"
[ ! -e "$net" ] && ok "nothing saved: DHCP" || fail "a static address appeared from nowhere"

# 2. A static address set on the console comes back.
echo '{"net":"static","ip":"192.0.2.50/24","gw":"192.0.2.1","dns":"192.0.2.53","nic":"fe:fc:fe:00:00:aa"}' > "$saved"
run "hcimig.mode=manager"
is "$(jq -r .ip "$cfg")" 192.0.2.50/24 "saved static address is in the settings"
has "Address=192.0.2.50/24" "$net" "network file carries the address"
has "Gateway=192.0.2.1" "$net" "and the gateway"
has "DNS=192.0.2.53" "$net" "and the DNS server"
has "MACAddress=fe:fc:fe:00:00:aa" "$net" "bound to the card it was set on"
has "from the data disk" /run/hcimig/net-from.txt "where the address came from is noted"
is "$(stat -c %a "$cfg")" 600 "settings file stays private"

# 3. The kernel command line wins (the way out of a wrong saved address).
run "hcimig.mode=manager hcimig.ip=198.51.100.9/24"
is "$(jq -r .ip "$cfg")" 198.51.100.9/24 "command line address wins over the saved one"
has "Address=198.51.100.9/24" "$net" "and is the one configured"
lacks "192.0.2.50" "$net" "the saved address is not mixed in"

# 4. "DHCP" chosen on the console is remembered too, and a damaged file is ignored.
echo '{"net":"dhcp"}' > "$saved"; run "hcimig.mode=manager"
[ ! -e "$net" ] && ok "saved DHCP: no static file" || fail "static file written although DHCP was chosen"
echo 'not json' > "$saved"; run "hcimig.mode=manager"
[ ! -e "$net" ] && [ "$(cat /run/hcimig/mode)" = manager ] && ok "a damaged file is ignored" || fail "a damaged file broke the start"

# 5. Other roles never look for a data disk.
echo '{"net":"static","ip":"192.0.2.50/24"}' > "$saved"; run "hcimig.mode=receiver"
[ ! -e /tmp/data-disk.calls ] && [ ! -e "$net" ] && ok "a destination VM does not touch disks for settings" || fail "a non-manager used the data disk"
run "hcimig.mode=source"
[ ! -e /tmp/data-disk.calls ] && ok "nor does a source" || fail "a source looked for a data disk"

# 5b. Settings an image gave the manager are kept for the next image
# (owner, 2026-12-04: a plain release image came up with no address).
kept=/var/lib/hcimig/image-settings.json
rm -f "$saved" "$kept"
run "hcimig.mode=manager hcimig.ip=192.0.2.60/24 hcimig.gw=192.0.2.1 hcimig.dns=192.0.2.53 hcimig.advertise=mgr.example.test hcimig.admin_token=fake-test-value-not-a-token"
is "$(jq -r '.ip + " " + .gw + " " + .dns + " " + .advertise' "$kept" 2>/dev/null)" "192.0.2.60/24 192.0.2.1 192.0.2.53 mgr.example.test" "the image's address, gateway, DNS and name are kept on the data disk"
lacks "fake-test-value" "$kept" "the admin token is not written there (the manager keeps it in its state)"
is "$(stat -c %a "$kept")" 600 "the kept settings are private"
run "hcimig.mode=manager"
is "$(jq -r '.ip + " " + .advertise' "$cfg")" "192.0.2.60/24 mgr.example.test" "a newer image without settings starts with the kept ones"
has "Address=192.0.2.60/24" "$net" "and the kept address is configured"
has "Gateway=192.0.2.1" "$net" "with its gateway"
has "earlier image" /run/hcimig/net-from.txt "where they came from is noted"
run "hcimig.mode=manager hcimig.ip=198.51.100.20/24"
is "$(jq -r '.ip + " " + .gw' "$cfg")" "198.51.100.20/24 192.0.2.1" "a newer image's own address wins, key by key"
is "$(jq -r .ip "$kept")" 198.51.100.20/24 "and is kept from then on"
echo '{"net":"dhcp"}' > "$saved"; run "hcimig.mode=manager"
[ ! -e "$net" ] && ok "DHCP chosen on the console still wins over a kept address" || fail "a kept address overrode DHCP chosen on the console"
is "$(jq -r '.ip // "none"' "$kept")" none "and the kept address is dropped"
rm -f "$saved" "$kept"
run "hcimig.mode=receiver hcimig.ip=192.0.2.70/24"
[ ! -e "$kept" ] && ok "a destination VM keeps nothing" || fail "a non-manager wrote kept settings"

# 6. The console menu writes what load-config reads.
mkdir -p /run/hcimig; echo '{}' > /run/hcimig/config.json; echo manager > /run/hcimig/mode
rm -f "$saved"
( source /src/bootimg/rootfs/usr/bin/hcimig-menu 2>/dev/null; mode=manager; keep_net static 203.0.113.7/24 203.0.113.1 "" fe:fc:fe:00:00:bb ) > /tmp/menu.out 2>&1
is "$(jq -r '.net + " " + .ip + " " + .gw + " " + .nic' "$saved" 2>/dev/null)" "static 203.0.113.7/24 203.0.113.1 fe:fc:fe:00:00:bb" "menu: static address written"
is "$(jq -r '.dns // "none"' "$saved")" none "menu: an empty DNS field is left out"
is "$(stat -c %a "$saved")" 600 "menu: the file is private"
has "Kept on the data disk" /tmp/menu.out "menu: says that it is kept"
run "hcimig.mode=manager"; has "Address=203.0.113.7/24" "$net" "what the menu wrote is used at the next start"
( source /src/bootimg/rootfs/usr/bin/hcimig-menu 2>/dev/null; mode=manager; keep_net dhcp ) > /tmp/menu.out 2>&1
is "$(jq -r .net "$saved")" dhcp "menu: DHCP written"
( source /src/bootimg/rootfs/usr/bin/hcimig-menu 2>/dev/null; mode=manager; MGR_DATA=/tmp/nodisk; mkdir -p /tmp/nodisk; keep_net static 203.0.113.8/24 "" "" "" ) > /tmp/menu.out 2>&1
has "Not kept" /tmp/menu.out "menu: without a data disk it says the address is not kept"
[ ! -e /tmp/nodisk/console-settings.json ] && ok "menu: and writes nothing" || fail "menu wrote settings without a data disk"
( source /src/bootimg/rootfs/usr/bin/hcimig-menu 2>/dev/null; mode=receiver; keep_net static 203.0.113.9/24 "" "" "" ) > /tmp/menu.out 2>&1
is "$(jq -r .net "$saved")" dhcp "menu: a destination VM never writes manager settings"

# 7. The system log is copied, masked and rotated.
D=/var/lib/hcimig/system-log; rm -rf "$D"; echo test-1 > /etc/hcimig-version
src='printf %s\n line-one kernel:\ Command\ line:\ quiet\ hcimig.enroll=TOPSECRETVALUE\ hcimig.mode=manager line-three'
HCIMIG_SYSLOG_SOURCE="$src" bash "$L/keep-syslog"
has "line-one" "$D/system.log" "system log copied to the data disk"
has "hcimig.enroll=***" "$D/system.log" "a secret on the kernel command line is masked"
lacks "TOPSECRETVALUE" "$D/system.log" "and its value is not stored"
has "hcimig.mode=manager" "$D/system.log" "ordinary settings stay readable"
has "==== " "$D/system.log" "each start of the machine is marked"
is "$(stat -c %a "$D")" 700 "the log folder is private"
big='seq 1 3000'
HCIMIG_SYSLOG_SOURCE="$big" HCIMIG_SYSLOG_MAX=2000 bash "$L/keep-syslog"
[ -s "$D/system.log.1" ] && [ -s "$D/system.log.3" ] && [ ! -e "$D/system.log.4" ] && ok "rotated, at most four files kept" || fail "rotation: $(ls "$D" | tr '\n' ' ')"
[ "$(cat "$D"/system.log* | wc -c)" -lt 20000 ] && ok "the kept log stays within its limit" || fail "the kept log grew to $(cat "$D"/system.log* | wc -c) bytes"

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
