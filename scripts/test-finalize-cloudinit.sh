#!/bin/sh
# Test what bootimg/rootfs/usr/lib/hcimig/finalize.sh does with cloud-init
# (block "cloudinit"), with the cloud-init of each distribution itself:
#   scripts/test-finalize-cloudinit.sh [image[=data source list] ...]
# In each container cloud-init sets the machine up from a seed folder (its
# cloud), the seed goes away (the move), and it starts again. The fixed
# address, the SSH host key and the password must be the ones from before.
# Default: Ubuntu 16.04 (its first step only reports), 26.04 with one cloud in
# its list and with its own list, Amazon Linux 2023 as Amazon ships it.
# Not with --privileged: the container would see the seed disc of the Docker
# host. The packages come from the distributions' servers.
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd); rc=0
  [ $# -gt 0 ] || set -- "ubuntu:26.04=NoCloud" "ubuntu:26.04" "ubuntu:16.04" "amazonlinux:2023"
  for i in "$@"; do
    list=; case "$i" in *=*) list=${i#*=} ;; esac
    docker run --rm -m 1500m --cpus 2 -v "$root":/src:ro "${i%%=*}" bash /src/scripts/test-finalize-cloudinit.sh --inside "$list" || rc=1
  done
  [ $rc = 0 ] && echo "PASS" || echo "FAILED"
  exit $rc
fi
LIST=$2; FAILS=0; export LC_ALL=C DEBIAN_FRONTEND=noninteractive
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
. /etc/os-release; echo "== $PRETTY_NAME, list: ${LIST:-its own}"
if command -v apt-get >/dev/null; then
  net=netplan.io; [ "$VERSION_ID" != 16.04 ] || net=ifupdown
  apt-get update -qq >/dev/null 2>&1; apt-get install -y -qq --no-install-recommends cloud-init openssh-server iproute2 passwd $net >/tmp/inst.log 2>&1
else dnf install -y -q cloud-init cloud-init-cfg-ec2 openssh-server passwd shadow-utils sudo findutils procps-ng systemd-networkd iproute >/tmp/inst.log 2>&1; fi
for f in /usr/libexec/cloud-init/ds-identify /usr/lib/cloud-init/ds-identify; do [ -x $f ] && DI=$f; done
[ -n "${DI:-}" ] && command -v cloud-init >/dev/null || { echo "FAIL the test container could not install cloud-init: $(tail -n 3 /tmp/inst.log | tr '\n' ' ')"; exit 1; }
# On x86 the first step knows the machine by its DMI data; on the Mac's own kind of container it does not and has another default.
mv /usr/bin/uname /usr/bin/uname.real 2>/dev/null || cp /bin/uname /usr/bin/uname.real
printf '#!/bin/sh\n/usr/bin/uname.real "$@" | sed "s/aarch64/x86_64/g"\n' > /usr/bin/uname; chmod 755 /usr/bin/uname; [ -L /bin ] || cp /usr/bin/uname /bin/uname

R=/; WARNINGS=0; GUEST_ISO=0; OPTS=
log()  { echo "[finalize] $*"; }
warn() { echo "[finalize] WARN: $*"; WARNINGS=$((WARNINGS+1)); }
fact() { :; }
label_like() { :; }
opt() { [ "$1" = "$OPTS" ] && echo 0 || echo "$2"; }
guest_run() { shift; chroot / "$@"; }
eval "$(sed -n '/^# BEGIN cloudinit/,/^# END cloudinit/p' /src/bootimg/rootfs/usr/lib/hcimig/finalize.sh)"

boot() { # one start: the first step decides, as the system's own generator lets it
  rm -rf /run/cloud-init; mkdir -p /run/cloud-init; ON=no
  if [ ! -e /etc/cloud/cloud-init.disabled ] && $DI --force >/dev/null 2>&1; then
    ON=yes; local s; for s in "init --local" "init" "modules --mode=config" "modules --mode=final"; do cloud-init $s >/tmp/ci.log 2>&1; done
  fi
}
G=$(ls /lib/systemd/system-generators/cloud-init-generator /usr/lib/systemd/system-generators/cloud-init-generator 2>/dev/null | head -n 1)
switched_off() { # does the system itself obey the file? Its generator, or a condition in its units
  if [ -z "$G" ]; then grep -q '!/etc/cloud/cloud-init.disabled' /lib/systemd/system/cloud-init*.service /usr/lib/systemd/system/cloud-init*.service 2>/dev/null; return; fi
  rm -rf /tmp/g; mkdir -p /tmp/g/n /tmp/g/e /tmp/g/l; sh "$G" /tmp/g/n /tmp/g/e /tmp/g/l >/dev/null 2>&1; [ -z "$(find /tmp/g -name 'cloud-init*')" ]
}
state() { # what must not change: addresses, host key, password
  cat /etc/netplan/*.yaml /etc/network/interfaces.d/*cloud* /etc/systemd/network/*.network 2>/dev/null | grep -oE '192\.0\.2\.[0-9]+(/[0-9]+)?|dhcp.*true|DHCP=.*' | sort -u | tr '\n' ' '
  ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null | cut -d' ' -f2 | cut -c1-20 | tr '\n' ' '; passwd -S "$U" 2>/dev/null | cut -d' ' -f2
}
U=$(sed -n '/default_user:/,$s/^ *name: *//p' /etc/cloud/cloud.cfg | head -n 1)
[ -z "$LIST" ] || echo "datasource_list: [ $LIST ]" > /etc/cloud/cloud.cfg.d/95-list.cfg
# Only what this test looks at: some of the others install packages.
printf 'cloud_init_modules: [users-groups, ssh]\ncloud_config_modules: [set-passwords]\ncloud_final_modules: []\n' > /etc/cloud/cloud.cfg.d/96-modules.cfg
# The old cloud: a seed folder stands in for it.
rm -rf /var/lib/cloud /etc/ssh/ssh_host_* /etc/netplan/*; mkdir -p /var/lib/cloud/seed/nocloud
printf 'instance-id: i-oldcloud01\nlocal-hostname: shop01\n' > /var/lib/cloud/seed/nocloud/meta-data
printf '#cloud-config\n{}\n' > /var/lib/cloud/seed/nocloud/user-data
printf 'version: 2\nethernets:\n  eth0:\n    match: {macaddress: "%s"}\n    set-name: eth0\n    addresses: [192.0.2.10/24]\n' "$(cat /sys/class/net/eth0/address)" > /var/lib/cloud/seed/nocloud/network-config
echo "datasource_list: [ NoCloud, None ]" > /etc/cloud/cloud.cfg.d/99-old-cloud.cfg
boot; [ $ON = yes ] && ok "cloud-init set the machine up" || fail "cloud-init did not run"
printf '%s:Example-Pass-1\n' "$U" | chpasswd 2>/dev/null; passwd -u "$U" >/dev/null 2>&1
fix_cloud_init > /tmp/out 2>&1; [ ! -e /etc/cloud/cloud-init.disabled ] && ok "its seed is on the machine's own disk: nothing is changed" || fail "switched off although its seed is there"
WAS=$(state); echo "     before: $WAS"
# The move.
rm -rf /var/lib/cloud/seed /etc/cloud/cloud.cfg.d/99-old-cloud.cfg
OPTS=fix_cloud_init; fix_cloud_init > /tmp/out 2>&1; [ ! -e /etc/cloud/cloud-init.disabled ] && grep -q 'fix_cloud_init=0' /tmp/out && ok "fix_cloud_init=0 leaves it alone" || fail "fix_cloud_init=0"
OPTS=; mkdir -p /var/lib/cloud/scripts/per-boot; echo : > /var/lib/cloud/scripts/per-boot/own.sh
fix_cloud_init > /tmp/out 2>&1; cat /tmp/out
[ "$WARNINGS" = 1 ] && grep -q 'WARN.*per-boot' /tmp/out && ok "scripts it ran at every start are named" || fail "scripts of every start: $WARNINGS warning(s)"
if [ "$ID:$LIST" = "ubuntu:" ] && [ "$VERSION_ID" != 16.04 ]; then
  [ ! -e /etc/cloud/cloud-init.disabled ] && ok "it stays off by itself: nothing is written" || fail "switched off without need"
else
  [ -e /etc/cloud/cloud-init.disabled ] && switched_off && ok "it would run: switched off, and the system obeys (${G:-its units})" || fail "left on: it will take this machine for a new one"
fi
t=$(date +%s); boot; t=$(($(date +%s) - t)); NOW=$(state)
[ "$NOW" = "$WAS" ] && ok "the first start on the new platform changes nothing ($t s)" || fail "after the move ($t s): $NOW"
if [ -e /etc/cloud/cloud-init.disabled ]; then # the control: what that file prevents
  rm -f /etc/cloud/cloud-init.disabled; t=$(date +%s); boot; t=$(($(date +%s) - t)); NOW=$(state)
  [ "$NOW" != "$WAS" ] && ok "without that file the same start makes it a new machine ($t s): $NOW" || fail "without that file nothing changes either: this test proves nothing here"
fi
[ "$FAILS" = 0 ]
