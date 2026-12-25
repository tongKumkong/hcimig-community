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

command -v mkfs.btrfs >/dev/null 2>&1 && command -v mkfs.vfat >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends btrfs-progs dosfstools >/dev/null 2>&1; }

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

# 1b. A copy of a running system on Btrfs, SUSE's way (the system in a
#     subvolume that is the default one): after an fsync the file system has
#     a log, and it is replayed at every mount, also a read-only one, which a
#     read-only disk refuses. Nothing of such a machine was recognised.
R=$T/btrfs; mkdir -p "$R"; rm -f "$T/btrfs.img"; truncate -s 300M "$T/btrfs.img"
if mkfs.btrfs -q "$T/btrfs.img" >/dev/null 2>&1 && mount -o loop "$T/btrfs.img" "$R" 2>/dev/null; then
  btrfs -q subvolume create "$R/@" >/dev/null 2>&1; mkdir -p "$R/@/etc" "$R/@/usr/lib" "$R/@/bin"
  printf 'PRETTY_NAME="SUSE Linux Enterprise Server 15 SP6"\n' > "$R/@/usr/lib/os-release"
  ln -s ../usr/lib/os-release "$R/@/etc/os-release"; echo sles15 > "$R/@/etc/hostname"; : > "$R/@/etc/fstab"
  btrfs subvolume set-default "$(btrfs subvolume list "$R" | awk '{print $2; exit}')" "$R" >/dev/null 2>&1; sync -f "$R/@/etc/fstab"
  python3 -c 'import os,sys; f=os.open(sys.argv[1],os.O_CREAT|os.O_WRONLY); os.write(f,b"x"*9000); os.fsync(f)' "$R/@/etc/just-written"
  cp "$T/btrfs.img" "$T/btrfs-copy.img"; umount "$R"
  mount -t btrfs -o ro "$T/btrfs-copy.img" "$R" 2>/dev/null && { umount "$R"; fail "the copy has no log to replay: this tests nothing"; }
  out=$(probe "$T/btrfs-copy.img:btrfs")
  is "$(echo "$out" | jq -r .os)" "SUSE Linux Enterprise Server 15 SP6" "Btrfs copied while it was in use: the system's name"
  is "$(echo "$out" | jq -r .hostname)" sles15 "Btrfs copied while it was in use: the host name"
else
  fail "no Btrfs can be made and mounted in this container"
fi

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

# 5b. An NVMe disk that the BIOS keeps behind Intel RST: named, with what to
#     do. Every SATA controller has the file, mostly with 0 in it.
mkdir -p "$T/sys/bus/pci/drivers/ahci/0000:00:17.0" "$T/sys/bus/pci/drivers/ahci/0000:02:00.0"
echo 0 > "$T/sys/bus/pci/drivers/ahci/0000:02:00.0/remapped_nvme"; echo 0 > "$T/sys/bus/pci/drivers/ahci/0000:00:17.0/remapped_nvme"
is "$(HCIMIG_SYS=$T/sys probe "$T/ubuntu.img:ext4" | jq -r '.notes // "none"')" none "SATA controllers that hide nothing: no note"
echo 1 > "$T/sys/bus/pci/drivers/ahci/0000:00:17.0/remapped_nvme"
out=$(HCIMIG_SYS=$T/sys probe "$T/data.img:ext4" | jq -r '.notes[]?')
case "$out" in "1 NVMe disk(s) of this machine are behind Intel RST"*"copy it with the agent. Do not switch the BIOS to AHCI"*) ok "a disk behind Intel RST is named, with the way that works" ;; *) fail "Intel RST: $out" ;; esac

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
for u in postgresql-15 mariadb etcd sshd nginx hasplmd; do ln -s "/usr/lib/systemd/system/$u.service" "$R/etc/systemd/system/multi-user.target.wants/$u.service"; done
ln -s ../init.d/mongod "$R/etc/rc3.d/S85mongod"; ln -s ../init.d/sshd "$R/etc/rc3.d/S55sshd"; ln -s ../init.d/mysqld "$R/etc/rc3.d/K36mysqld"
printf '# This file is used by ORACLE utilities.\n\nORCL:/u01/app/oracle/product/19c/dbhome_1:Y\n' > "$R/etc/oratab"
ext4 "$R" "$T/dbsrv.img"; out=$(probe "$T/dbsrv.img:ext4")
is "$(echo "$out" | jq -c '.look.units | sort')" '["etcd.service","hasplmd.service","mariadb.service","mongod","postgresql-15.service"]' "Linux: the units of databases and licence services set to start, and nothing else (a K link is not a start)"
is "$(echo "$out" | jq -r '.look.oratab')" true "Linux: /etc/oratab names a database"
is "$(echo "$out" | jq -r .hostname)" db-02 "and the name is still read"
printf '# nothing configured\n' > "$R/etc/oratab"; rm -rf "$R/etc/systemd" "$R/etc/rc3.d"
ext4 "$R" "$T/dbsrv.img"; out=$(probe "$T/dbsrv.img:ext4")
is "$(echo "$out" | jq -c '.look // "none"')" '"none"' "an oratab of comments only is not a database"

# 9b. SAP: the user of each system where /usr/sap is a file system of its own
#     (empty here), and not the users of its agents.
R=$T/sap; mkdir -p "$R/etc" "$R/bin" "$R/usr/sap"
printf 'PRETTY_NAME="SUSE Linux Enterprise Server for SAP Applications 15 SP6"\n' > "$R/etc/os-release"; echo "erp-01" > "$R/etc/hostname"; : > "$R/etc/fstab"
printf 'root:x:0:0::/root:/bin/sh\nsapadm:x:900:79::/home/sapadm:/bin/false\nc11adm:x:1001:79::/home/c11adm:/bin/csh\ndaaadm:x:1002:79::/home/daaadm:/bin/csh\n' > "$R/etc/passwd"
printf 'root:x:0:\nsapsys:x:79:\n' > "$R/etc/group"
ext4 "$R" "$T/sap.img"; is "$(probe "$T/sap.img:ext4" | jq -c '.look.sap')" '["C11"]' "SAP: found by the user of its system"
mkdir -p "$R/usr/sap/H01/SYS"; ext4 "$R" "$T/sap.img"; is "$(probe "$T/sap.img:ext4" | jq -c '.look.sap')" '["C11","H01"]' "SAP: found by the folder of its system"
printf 'root:x:0:\n' > "$R/etc/group"; rm -rf "$R/usr/sap"; ext4 "$R" "$T/sap.img"; is "$(probe "$T/sap.img:ext4" | jq -c '.look // "none"')" '"none"' "a user named like one is not an SAP system"

# 9c. iSCSI storage: the targets the system signs in to by itself, in either
#     place its tools keep them.
for x in "var/lib/iscsi/nodes/iqn.2001-05.com.example:vol1/192.0.2.50,3260,1/default automatic" "etc/iscsi/nodes/iqn.2001-05.com.example:vol2/192.0.2.50,3260,1 onboot" "etc/iscsi/nodes/iqn.2001-05.com.example:vol3/192.0.2.50,3260,1 manual"; do
  set -- $x; mkdir -p "$R/$(dirname "$1")"; printf '# BEGIN RECORD\nnode.startup = %s\n' "$2" > "$R/$1"; done
ext4 "$R" "$T/iscsi.img"; is "$(probe "$T/iscsi.img:ext4" | jq -c '.look.iscsi')" '["iqn.2001-05.com.example:vol1","iqn.2001-05.com.example:vol2"]' "iSCSI: the targets it signs in to by itself"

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
  [ -z "${WIN_PID:-}" ] || itl=$itl'"ProductId"="'"$WIN_PID"'"\r\n'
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
win SQL01 ServerNT 'MSSQLSERVER=2 SQLSERVERAGENT=2 DFSR=2 W3SVC=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -r .look.product_type)" ServerNT "a member server says so"
is "$(echo "$out" | jq -c '.look.services | sort')" '["DFSR","MSSQLSERVER","SQLSERVERAGENT"]' "SQL Server, default instance, with its agent, and DFS Replication"
win EX01 ServerNT 'MSExchangeIS=2 MSExchangeTransport=2 MSExchangeFrontEndTransport=2 ClusSvc=2 MSExchangeADTopology=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look.services | sort')" '["ClusSvc","MSExchangeFrontEndTransport","MSExchangeIS","MSExchangeTransport"]' "Exchange with its transport services, and a cluster service that is not disabled"
win ORA01 ServerNT 'OracleServiceERP=2 OracleVssWriterERP=2 OracleVssWriterOLD=4 Spooler=2'
is "$(rootprobe "$R" | jq -c '.look.services')" '["OracleVssWriterERP"]' "Oracle's shadow copy writer, by its database"
# How an XP or Server 2003 was sold: that one word of its product id, and no
# more of it. From Vista on nothing is read.
for c in '3790 69712-OEM-0011903-00102 OEM' '2600 55274-335-0011903-22334 335' '2600 55274-640-0011903-23081 640' '6002 89587-OEM-7332157-00204 none' '3790  none'; do
  IFS=' ' read -r WIN_BUILD WIN_PID want <<<"$c"; [ -n "$want" ] || { want=$WIN_PID; WIN_PID=""; }
  win SOLD01 WinNT 'Spooler=2'; out=$(rootprobe "$R")
  is "$(echo "$out" | jq -r '.look.sold_as // "none"')" "$want" "build $WIN_BUILD, product id ${WIN_PID:-not there}: sold as $want"
  [ -z "$WIN_PID" ] || { echo "$out" | grep -qF -- "${WIN_PID#*-*-}" && fail "the product id itself went out" || ok "the rest of the id stays on the disk"; }
done
unset WIN_BUILD WIN_PID
# A write filter: named only when it is on, or when it does not say.
filter() { # SERVICE START [SUBKEY VALUE DATA]: into the SYSTEM hive of the Windows made last
  local k="HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services\\$1" p
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s]\r\n"Start"=dword:0000000%s\r\n' "$k" "$2"
    if [ $# = 5 ]; then
      for p in ${3//\\/ }; do k="$k\\$p"; printf '\r\n[%s]\r\n' "$k"; done
      printf '"%s"=dword:0000000%s\r\n' "$4" "$5"
    fi; } > "$T/f.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/f.reg" 2>"$T/err" || fail "write filter seed: $(cat "$T/err")"
}
for c in 'uwf|uwfvol 0 Parameters\Static\copy0 UwfEnabled 1' 'none|uwfvol 0 Parameters\Static\copy0 UwfEnabled 0' 'none|uwfvol 4 Parameters\Static\copy0 UwfEnabled 1' 'ewf|ewf 0 Parameters\Protected\Volume0 Enabled 1' 'none|ewf 0 Parameters\Protected\Volume0 Enabled 0' 'fbwf|fbwf 0' 'none|fbwf 4'; do
  win KIOSK WinNT 'Spooler=2'; set -f; set -- ${c#*|}; set +f; filter "$@"
  is "$(rootprobe "$R" | jq -r '.look.write_filter // "none"')" "${c%%|*}" "write filter: ${c#*|}"
done
# Told not to start without its own hypervisor: only the value 1 says so.
for c in 'true 1' 'false 0'; do
  win CG01 ServerNT 'Spooler=2'; k=$(printf 'HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Control\\DeviceGuard')
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s]\r\n"EnableVirtualizationBasedSecurity"=dword:00000001\r\n"Mandatory"=dword:0000000%s\r\n' "$k" "${c#* }" > "$T/f.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/f.reg" 2>"$T/err" || fail "DeviceGuard seed: $(cat "$T/err")"
  is "$(rootprobe "$R" | jq -r '.look.vbs_must // false')" "${c% *}" "Mandatory of DeviceGuard: ${c#* }"
done
# The kind of disk it last ran on: what it has a device for, and of two kinds
# the one that arrived later. The time is Windows' own form, lowest byte first.
device() { # BUS\DEVICE [TIME]: into the SYSTEM hive of the Windows made last
  local k='HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Enum' p
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s]\r\n' "$k"
    for p in "${1%%\\*}" "${1#*\\}" '3&13c0b0c5&0&28' Properties '{83da6326-97a6-4088-9453-a1923f573b29}' 0066; do
      k="$k\\$p"; printf '\r\n[%s]\r\n' "$k"; [ "$p" != Properties ] || [ -n "${2:-}" ] || break
    done
    [ -z "${2:-}" ] || printf '@=hex(ffff0010):%s\r\n' "$2"; } > "$T/f.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/f.reg" 2>"$T/err" || fail "device seed: $(cat "$T/err")"
}
VD='PCI\VEN_1AF4&DEV_1001&SUBSYS_00021AF4&REV_00' ID='IDE\DiskQEMU_HARDDISK___________________________2.5+____'
T1=ff,00,00,00,1c,0b,db,01 T2=00,01,00,00,1c,0b,db,01 # T2 is later by one, and sorts lower as it stands
lastdisk() { is "$(rootprobe "$R" | jq -r '.look.last_disk // "none"')" "$1" "last disk: $2"; }
win DISK01 ServerNT 'Spooler=2'; device 'PCI\VEN_1AF4&DEV_1000&SUBSYS_00011AF4&REV_00' $T2; device 'IDE\CdRomQEMU_DVD-ROM_____2.5+____' $T2; lastdisk none "a VirtIO network card and a CD drive say nothing"
device "$VD"; lastdisk virtio "only a VirtIO disk controller, no time needed"
device "$ID" $T2; lastdisk none "both kinds and one time: not known"
device "$VD" $T1; lastdisk ide "both, the IDE disk arrived later"
win DISK02 ServerNT 'Spooler=2'; device "$ID"; lastdisk ide "only an IDE disk"
device "$ID" $T1; device "$VD" $T2; lastdisk virtio "both, the VirtIO disk controller arrived later"
# XP can stand on FAT32; a FAT32 of files is passed over.
fat() { rm -f "$1"; truncate -s 100M "$1"; mkfs.vfat -F 32 "$1" >/dev/null 2>&1 && mkdir -p "$T/fat" && mount -o loop "$1" "$T/fat" && cp -r "$2/." "$T/fat/" && umount "$T/fat"; }
export WIN_PRODUCT="Microsoft Windows XP" WIN_BUILD=2600; win XPFAT WinNT 'Spooler=2'; unset WIN_PRODUCT WIN_BUILD
if fat "$T/xp.img" "$R" && fat "$T/files.img" "$T/data"; then
  out=$(probe "$T/files.img:vfat" "$T/xp.img:vfat")
  is "$(echo "$out" | jq -r '"\(.hostname) \(.os) \(.platform)"')" "XPFAT Microsoft Windows XP windows" "a Windows on FAT32 is found, behind a FAT32 of files"
else
  fail "no FAT32 can be made and mounted in this container"
fi
win NET01 ServerNT 'DHCPServer=2 CertSvc=2 WINS=4 ADAM_instance1=2 Dhcp=2 CertPropSvc=3'
is "$(rootprobe "$R" | jq -c '.look.services | sort')" '["ADAM_instance1","CertSvc","DHCPServer"]' "what hands out addresses and certificates, and an AD LDS instance"
win LIC01 ServerNT 'hasplms=2 lmadmin=4 CodeMeter.exe=2'
is "$(rootprobe "$R" | jq -c '.look.services | sort')" '["CodeMeter.exe","hasplms"]' "licence services that are not disabled"
win FILE01 ServerNT 'Spooler=2 LanmanServer=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look | del(.free_mb)')" '{"product_type":"ServerNT"}' "a plain file server: only what Windows calls itself"
# A plain Windows Server has a key NTDS with no values (only "RID Values"):
# no service, so no domain controller (the lab, 2026-12-11).
win WIN-PLAIN ServerNT 'NTDS=- MSSQL$SQLEXPRESS=2'
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look.services')" '["MSSQL$SQLEXPRESS"]' "a service key without its own Start value is not a service (NTDS on a plain server)"

# 10a. What may keep a Windows from its next start: a driver in the filter
#      lists of its disks whose file is gone or whose service is disabled or
#      not there. Drivers that are there are not named, whatever way their
#      path is written.
multi() { python3 -c 'import sys; print(",".join("%02x" % b for b in ("".join(a + "\0" for a in sys.argv[1:]) + "\0").encode("utf-16-le")), end="")' "$@"; }
CLS='HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Control\Class'; SRV='HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services'
win FILTERS ServerNT 'Spooler=2'
mkdir -p "$R/Windows/System32/drivers" "$R/Windows/System32/DriverStore/FileRepository/a b"
for f in partmgr volsnap byroot byletter bynt; do : > "$R/Windows/System32/drivers/$f.SYS"; done; : > "$R/Windows/System32/DriverStore/FileRepository/a b/stored.sys"
svc() { printf '[%s\\%s]\r\n"Start"=dword:0000000%s\r\n%s\r\n' "$SRV" "$1" "$2" "${3:+"\"ImagePath\"=\"$3\"
"}"; }
{ printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s]\r\n\r\n' "$CLS"
  printf '[%s\\{4D36E967-E325-11CE-BFC1-08002BE10318}]\r\n"UpperFilters"=hex(7):%s\r\n"LowerFilters"=hex(7):%s\r\n\r\n' "$CLS" "$(multi partmgr xyzflt)" "$(multi byroot byletter bynt stored elsewhere)"
  printf '[%s\\{71A27CDD-812A-11D0-BEC7-08002BE2092F}]\r\n"UpperFilters"=hex(7):%s\r\n\r\n' "$CLS" "$(multi volsnap nofile off)"
  svc partmgr 0; svc volsnap 0 'System32\\drivers\\volsnap.sys'; svc byroot 0 '\\SystemRoot\\System32\\drivers\\byroot.sys'; svc byletter 0 'C:\\Windows\\System32\\drivers\\byletter.sys'
  svc bynt 0 '\\??\\C:\\WINDOWS\\system32\\drivers\\bynt.sys'; svc stored 0 '\\SystemRoot\\System32\\DriverStore\\FileRepository\\a b\\stored.sys'; svc elsewhere 0 'E:\\tools\\elsewhere.sys'
  svc nofile 0 'system32\\DRIVERS\\nofile.sys'; : > "$R/Windows/System32/drivers/off.sys"; svc off 4
} > "$T/f.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/f.reg" 2>"$T/err" || fail "filters: $(cat "$T/err")"
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look.dead_filters')" '["disks: xyzflt","volumes: nofile","volumes: off"]' "drivers of the disks that are gone or disabled are named, and no other"
is "$(echo "$out" | jq -c '.look.hibernated // "none"')" '"none"' "no hibernation file: nothing said"
head -c 8192 /dev/zero > "$R/hiberfil.sys"; is "$(rootprobe "$R" | jq -c '.look.hibernated // "none"')" '"none"' "a used-up hibernation file: nothing said"
printf 'HIBR' | dd of="$R/HIBERFIL.SYS" conv=notrunc 2>/dev/null; rm -f "$R/hiberfil.sys"; is "$(rootprobe "$R" | jq -c '.look.hibernated')" true "a hibernated Windows says so"
mkdir -p "$T/small"; if mount -t tmpfs -o size=60m tmpfs "$T/small" 2>/dev/null; then
  cp -r "$R/." "$T/small/"; n=$(rootprobe "$T/small" | jq -r '.look.free_mb // "none"')
  case "$n" in [2-5][0-9]) ok "little free room is named ($n MB)" ;; *) fail "free room of a small volume: $n" ;; esac
  umount "$T/small"
else fail "no tmpfs in this container"; fi

# 10b. What a person has to know before the first copy.
out=$(probe "$T/none1:isw_raid_member" "$T/none2:isw_raid_member")
echo "$out" | jq -r '.notes[0]' | grep -q '^the disks none1, none2 belong to a RAID set of the server.s own controller (isw_raid_member)' && ok "members of an on-board RAID set are named, with the ways out" || fail "RAID note: $out"
out=$(probe "$T/none1:linux_raid_member"); is "$(echo "$out" | jq -c .notes)" null "Linux software RAID is none of these"
out=$(probe "$T/none1:reiserfs")
echo "$out" | jq -r '.notes[0]' | grep -q 'no driver in this boot image for what is on none1 (ReiserFS)' && ok "a root this image cannot open is named with its file system" || fail "ReiserFS note: $out"
out=$(probe "$T/ubuntu.img:ext4" "$T/none1:zfs_member"); is "$(echo "$out" | jq -c .notes)" null "a system was found: a data disk with ZFS is no matter for a note"

# 10c. On the new VM a program of the system says whether the VM's CPU is new
#      enough for it; on its own machine nobody asks. It does not run as root.
R=$T/cpu; mkdir -p "$R/etc" "$R/usr/bin"; ln -s usr/bin "$R/bin"; echo 'PRETTY_NAME="Rocky Linux 10.0 (Red Quartz)"' > "$R/etc/os-release"; : > "$R/etc/fstab"; chmod 755 "$R"
s=$(readlink -f "$(command -v sh)"); cp "$s" "$R/usr/bin/sh"; for so in $(ldd "$s" | grep -o '/[^ ]*'); do mkdir -p "$R$(dirname "$so")"; cp -L "$so" "$R$so"; done
cpusays() { printf '#!/bin/sh\n%s\n' "$1" > "$R/usr/bin/true"; chmod 755 "$R/usr/bin/true"; HCIMIG_PROBE_ROOT=$R HCIMIG_PROBE_DISKS=${2-/dev/null} bash "$PROBE" | jq -r '.look.cpu_short // "-"'; }
V3='echo "Fatal glibc error: CPU does not support x86-64-v3" >&2; exit 127'
is "$(cpusays "$V3")" "Fatal glibc error: CPU does not support x86-64-v3" "new VM: a system made for a newer CPU is named with its own words"
is "$(cpusays 'kill -ILL $$')" "Illegal instruction" "new VM: a program that uses what this CPU does not have"
is "$(cpusays 'exit 0')" - "new VM: a CPU that is new enough: nothing said"
is "$(cpusays 'echo "error while loading shared libraries" >&2; exit 127')" - "new VM: a program that fails for another reason: nothing said"
is "$(cpusays '[ -w / ] && echo "CPU does not support root"; exit 0')" - "the program does not run as root"
rm -f "$R/usr/bin/true"; is "$(HCIMIG_PROBE_ROOT=$R HCIMIG_PROBE_DISKS=/dev/null bash "$PROBE" | jq -r '.look.cpu_short // "-"')" - "a system without such a program: nothing said"
is "$(cpusays "$V3" "")" - "on its own machine the CPU is not asked about"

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
