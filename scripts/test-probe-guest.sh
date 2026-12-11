#!/bin/sh
# Test bootimg/rootfs/usr/lib/hcimig/probe-guest (what a powered-off source
# calls itself) in a container:
#   scripts/test-probe-guest.sh
# Small filesystem images stand in for the source's disks; they are built
# without mounting (mkfs -d) and handed to the script through
# HCIMIG_PROBE_DEVS. Mounting them needs loop devices, hence --privileged.
# What the system is used for (the "look": database units, the services of
# a domain controller, SQL Server, Exchange) is read from the same images
# and, for Windows, from SYSTEM and SOFTWARE hives made on the spot in a
# directory that stands in for the mounted volume (HCIMIG_PROBE_ROOT): the
# NTFS mount itself is not covered here. The look at a new VM's disks
# between two copies (HCIMIG_PROBE_DISKS) runs on a loop device where the
# container has one. No LVM or RAID tools are installed in this container
# on purpose: it is privileged, and they would act on the host's own sets.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-probe-guest.sh --inside
fi
need="jq mkfs.ext4 mkfs.xfs hivexget hivexsh hivexregedit python3"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq jq e2fsprogs xfsprogs libhivex-bin libwin-hivex-perl python3-minimal >/dev/null 2>&1; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u
PROBE=/src/bootimg/rootfs/usr/lib/hcimig/probe-guest
T=$(mktemp -d /tmp/probe-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
export HCIMIG_PROBE_MNT=$T/mnt
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }

ext4() { rm -f "$2"; truncate -s 64M "$2"; mkfs.ext4 -q -F -d "$1" "$2"; }
probe() { HCIMIG_PROBE_DEVS="$*" bash "$PROBE"; }

# 1. Ubuntu: os-release is a relative link into /usr/lib, as shipped.
R=$T/ubuntu; mkdir -p "$R/etc" "$R/usr/lib" "$R/usr/bin"; ln -s usr/bin "$R/bin"
printf 'NAME="Ubuntu"\nPRETTY_NAME="Ubuntu 22.04.4 LTS"\nID=ubuntu\n' > "$R/usr/lib/os-release"
ln -s ../usr/lib/os-release "$R/etc/os-release"
echo "web01" > "$R/etc/hostname"; echo "# fstab" > "$R/etc/fstab"
ext4 "$R" "$T/ubuntu.img"
out=$(probe "$T/ubuntu.img:ext4")
is "$(echo "$out" | jq -r .hostname)" web01 "Ubuntu: host name from /etc/hostname"
is "$(echo "$out" | jq -r .os)" "Ubuntu 22.04.4 LTS" "Ubuntu: system name through the os-release link"
is "$(echo "$out" | jq -r .platform)" linux "Ubuntu: platform"

# 2. An absolute os-release link must be followed inside the disk, not into
#    the running system (the container is Ubuntu 26.04: that would show).
R=$T/abs; mkdir -p "$R/etc" "$R/usr/lib" "$R/bin"
printf 'PRETTY_NAME="Debian GNU/Linux 12 (bookworm)"\n' > "$R/usr/lib/os-release"
ln -s /usr/lib/os-release "$R/etc/os-release"; echo "db-1.example.org" > "$R/etc/hostname"; : > "$R/etc/fstab"
ext4 "$R" "$T/abs.img"
out=$(probe "$T/abs.img:ext4")
is "$(echo "$out" | jq -r .os)" "Debian GNU/Linux 12 (bookworm)" "absolute link is read from the disk, not from the running system"
is "$(echo "$out" | jq -r .hostname)" db-1.example.org "dotted host name kept"

# 3. Old Red Hat style: no os-release, name in sysconfig, on XFS.
R=$T/el6; mkdir -p "$R/etc/sysconfig" "$R/bin"
echo "CentOS release 6.10 (Final)" > "$R/etc/redhat-release"
printf 'NETWORKING=yes\nHOSTNAME="erp-app"\n' > "$R/etc/sysconfig/network"; : > "$R/etc/fstab"
rm -f "$T/el6.img"; truncate -s 400M "$T/el6.img"; mkfs.xfs -q -f -p "$R" "$T/el6.img" 2>/dev/null || mkfs.xfs -q -f "$T/el6.img"
out=$(probe "$T/el6.img:xfs")
if [ "$(echo "$out" | jq -r '.os // empty')" = "" ]; then
  # mkfs.xfs here cannot populate from a directory: use ext4 for the content check.
  ext4 "$R" "$T/el6.img"; out=$(probe "$T/el6.img:ext4")
fi
is "$(echo "$out" | jq -r .os)" "CentOS release 6.10 (Final)" "old Red Hat: system name from redhat-release"
is "$(echo "$out" | jq -r .hostname)" erp-app "old Red Hat: host name from sysconfig/network"

# 4. A data disk first, the system second: the data disk is passed over.
R=$T/data; mkdir -p "$R/backups"; echo x > "$R/backups/file"
ext4 "$R" "$T/data.img"
out=$(probe "$T/data.img:ext4" "$T/ubuntu.img:ext4")
is "$(echo "$out" | jq -r .hostname)" web01 "a data disk is skipped and the system disk found after it"

# 5. Nothing recognisable: an empty object, exit status 0.
out=$(probe "$T/data.img:ext4"); rc=$?
is "$out" "{}" "no system found gives an empty object"
is "$rc" 0 "and does not fail the caller"

# 6. "localhost" is not a name worth showing; odd characters are dropped.
R=$T/lh; mkdir -p "$R/etc" "$R/bin"; printf 'PRETTY_NAME="Rocky Linux 9.3"\n' > "$R/etc/os-release"; echo "localhost.localdomain" > "$R/etc/hostname"; : > "$R/etc/fstab"
ext4 "$R" "$T/lh.img"; out=$(probe "$T/lh.img:ext4")
is "$(echo "$out" | jq -r '.hostname // "none"')" none "localhost is not reported as a name"
is "$(echo "$out" | jq -r .os)" "Rocky Linux 9.3" "the system name still is"
R=$T/odd; mkdir -p "$R/etc" "$R/bin"; printf 'PRETTY_NAME="X"\n' > "$R/etc/os-release"; printf 'my host;rm -rf\n' > "$R/etc/hostname"; : > "$R/etc/fstab"
ext4 "$R" "$T/odd.img"; out=$(probe "$T/odd.img:ext4")
is "$(echo "$out" | jq -r .hostname)" "myhostrm-rf" "characters outside letters, digits, dot, dash and underscore are dropped"

# 7. Nothing was written to an image by probing it.
before=$(sha256sum "$T/ubuntu.img" | cut -d' ' -f1); probe "$T/ubuntu.img:ext4" >/dev/null
is "$(sha256sum "$T/ubuntu.img" | cut -d' ' -f1)" "$before" "the disk is byte-for-byte unchanged after the probe"

# 8. A plain system has no "look" at all.
out=$(probe "$T/ubuntu.img:ext4")
is "$(echo "$out" | jq -c '.look // "none"')" '"none"' "a system with no database and no such service has no look"

# 9. Linux databases: the units the system starts (links, as systemd makes
#    them: their targets are elsewhere), SysV start links, and oratab.
R=$T/dbsrv; mkdir -p "$R/etc/systemd/system/multi-user.target.wants" "$R/etc/rc3.d" "$R/bin"
printf 'PRETTY_NAME="Rocky Linux 9.6 (Blue Onyx)"\n' > "$R/etc/os-release"; echo "db-02" > "$R/etc/hostname"; : > "$R/etc/fstab"
for u in postgresql-15 mariadb sshd nginx; do ln -s "/usr/lib/systemd/system/$u.service" "$R/etc/systemd/system/multi-user.target.wants/$u.service"; done
ln -s ../init.d/mongod "$R/etc/rc3.d/S85mongod"; ln -s ../init.d/sshd "$R/etc/rc3.d/S55sshd"; ln -s ../init.d/mysqld "$R/etc/rc3.d/K36mysqld"
printf '# This file is used by ORACLE utilities.\n\nORCL:/u01/app/oracle/product/19c/dbhome_1:Y\n' > "$R/etc/oratab"
ext4 "$R" "$T/dbsrv.img"; out=$(probe "$T/dbsrv.img:ext4")
is "$(echo "$out" | jq -c '.look.units | sort')" '["mariadb.service","mongod","postgresql-15.service"]' "Linux: the database units set to start, and nothing else (a K link is not a start)"
is "$(echo "$out" | jq -r '.look.oratab')" true "Linux: /etc/oratab names a database"
is "$(echo "$out" | jq -r .hostname)" db-02 "and the name is still read"
printf '# nothing configured\n' > "$R/etc/oratab"; rm -rf "$R/etc/systemd" "$R/etc/rc3.d"
ext4 "$R" "$T/dbsrv.img"; out=$(probe "$T/dbsrv.img:ext4")
is "$(echo "$out" | jq -c '.look // "none"')" '"none"' "an oratab of comments only is not a database"

# 10. Windows, from registry hives: a domain controller with a named SQL
#     Server instance; a disabled service is not a role; other services
#     are not carried along.
sed -n '/^cat > "\$T\/mkhive.py"/,/^PY$/p' /src/scripts/test-finalize-winvirtio.sh | sed '1d;$d' > "$T/mkhive.py"
# win NAME PRODUCTTYPE "service=start ..."
win() {
  R=$T/$1; rm -rf "$R"; mkdir -p "$R/Windows/System32/config"
  H=$R/Windows/System32/config/SYSTEM; SW=$R/Windows/System32/config/SOFTWARE
  python3 "$T/mkhive.py" "$H" || fail "$1: SYSTEM hive not made"
  python3 "$T/mkhive.py" "$SW" || fail "$1: SOFTWARE hive not made"
  {
    printf 'Windows Registry Editor Version 5.00\r\n\r\n'
    printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\Select]\r\n"Current"=dword:00000001\r\n\r\n'
    printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001]\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Control]\r\n\r\n'
    printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Control\\ComputerName]\r\n\r\n'
    printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Control\\ComputerName\\ComputerName]\r\n"ComputerName"="%s"\r\n\r\n' "$1"
    printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Control\\ProductOptions]\r\n"ProductType"="%s"\r\n\r\n' "$2"
    printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services]\r\n\r\n'
    # service=- : the key with no values and one subkey, as a plain Windows
    # Server has for NTDS ("RID Values").
    for s in $3; do
      if [ "${s##*=}" = - ]; then
        printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services\\%s]\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services\\%s\\RID Values]\r\n"x"=dword:00000001\r\n\r\n' "${s%%=*}" "${s%%=*}"
      else
        printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services\\%s]\r\n"Start"=dword:0000000%s\r\n\r\n' "${s%%=*}" "${s##*=}"
      fi
    done
  } > "$T/s.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/s.reg" 2>"$T/err" || fail "$1: SYSTEM seed: $(cat "$T/err")"
  itl=""; [ -z "${WIN_IT:-}" ] || itl='"InstallationType"="'"$WIN_IT"'"\r\n'
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT\\CurrentVersion]\r\n"ProductName"="%s"\r\n"CurrentBuildNumber"="%s"\r\n%b\r\n' "${WIN_PRODUCT:-Windows Server 2019 Standard}" "${WIN_BUILD:-17763}" "$itl" > "$T/sw.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/sw.reg" 2>"$T/err" || fail "$1: SOFTWARE seed: $(cat "$T/err")"
}
rootprobe() { HCIMIG_PROBE_ROOT="$1" bash "$PROBE"; }
win DC01 LanmanNT 'NTDS=2 MSSQL$ERP=2 SQLAgent$ERP=3 MSSQLSERVER=4 ClusSvc=4 Spooler=2 Netlogon=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -r .platform)" windows "Windows: platform"
is "$(echo "$out" | jq -r .hostname)" DC01 "Windows: computer name"
is "$(echo "$out" | jq -r .os)" "Windows Server 2019 Standard" "Windows: system name"
# The year from the build: a Server 2022 whose ProductName says 2016, a 2025 that says 2022, Windows 11 that says 10.
for c in 'Windows Server 2016 Datacenter|20348|Server|Windows Server 2022 Datacenter' 'Windows Server 2022 Standard|26100|Server Core|Windows Server 2025 Standard' 'Windows 10 Pro|22631|Client|Windows 11 Pro' 'Windows Server Datacenter|19042|Server Core|Windows Server Datacenter'; do
  IFS='|' read -r WIN_PRODUCT WIN_BUILD WIN_IT want <<EOC
$c
EOC
  export WIN_PRODUCT WIN_BUILD WIN_IT
  win W1 ServerNT 'Spooler=2'
  is "$(rootprobe "$R" | jq -r .os)" "$want" "Windows: the name from build $WIN_BUILD ($WIN_IT), not from \"$WIN_PRODUCT\""
done
unset WIN_PRODUCT WIN_BUILD WIN_IT
is "$(echo "$out" | jq -r .look.product_type)" LanmanNT "domain controller: Windows calls itself one (ProductType)"
is "$(echo "$out" | jq -c '.look.services | sort')" '["MSSQL$ERP","NTDS","SQLAgent$ERP"]' "the services that matter and are not disabled: the directory, the named SQL Server instance and its agent"
win SQL01 ServerNT 'MSSQLSERVER=2 SQLSERVERAGENT=2 W3SVC=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -r .look.product_type)" ServerNT "a member server says so"
is "$(echo "$out" | jq -c '.look.services | sort')" '["MSSQLSERVER","SQLSERVERAGENT"]' "SQL Server, default instance, with its agent"
win EX01 ServerNT 'MSExchangeIS=2 MSExchangeTransport=2 MSExchangeFrontEndTransport=2 ClusSvc=2 MSExchangeADTopology=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look.services | sort')" '["ClusSvc","MSExchangeFrontEndTransport","MSExchangeIS","MSExchangeTransport"]' "Exchange with its transport services, and a cluster service that is not disabled"
win FILE01 ServerNT 'Spooler=2 LanmanServer=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look')" '{"product_type":"ServerNT"}' "a plain file server: only what Windows calls itself"
# A plain Windows Server has a key NTDS with no values (only "RID Values"):
# no service, so no domain controller (the lab, 2026-12-11).
win WIN-PLAIN ServerNT 'NTDS=- MSSQL$SQLEXPRESS=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look.services')" '["MSSQL$SQLEXPRESS"]' "a service key without its own Start value is not a service (NTDS on a plain server)"

# 11. The look at a new VM's disks between two copies: the disk named is
#     read-only while it is looked at and writable again afterwards,
#     nothing stays mounted, and not a byte of it has changed.
R=$T/dbsrv; mkdir -p "$R/etc/systemd/system/multi-user.target.wants"
ln -s /usr/lib/systemd/system/postgresql.service "$R/etc/systemd/system/multi-user.target.wants/postgresql.service"
ext4 "$R" "$T/newvm.img"
LOOP=$(losetup -f --show "$T/newvm.img" 2>/dev/null)
if [ -n "$LOOP" ] && [ -b "$LOOP" ]; then
  before=$(sha256sum "$T/newvm.img" | cut -d' ' -f1)
  out=$(HCIMIG_PROBE_DISKS="$LOOP" bash "$PROBE")
  is "$(echo "$out" | jq -c '.look.units')" '["postgresql.service"]' "new VM's disk: the look finds the database unit"
  is "$(blockdev --getro "$LOOP")" 0 "the disk is writable again after the look"
  grep -q " $HCIMIG_PROBE_MNT " /proc/mounts && fail "the disk is still mounted after the look" || ok "nothing stays mounted"
  sync; is "$(sha256sum "$T/newvm.img" | cut -d' ' -f1)" "$before" "the new VM's disk is byte-for-byte unchanged after the look"
  blockdev --setro "$LOOP"; HCIMIG_PROBE_DISKS="$LOOP" bash "$PROBE" --release
  is "$(blockdev --getro "$LOOP")" 0 "--release alone gives a disk left read-only back to the copy"
  losetup -d "$LOOP" 2>/dev/null
else
  echo "skip the look at a new VM's disk: this container has no loop device"
fi

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
