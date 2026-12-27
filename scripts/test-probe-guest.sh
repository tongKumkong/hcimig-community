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
# The hcimig program that the script asks is built from this tree.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  work=$(mktemp -d "$HOME/.cache/hcimig-probe.XXXXXX")
  trap 'rm -rf "$work"' EXIT
  docker run --rm -m 2500m --cpus 2 -v "$root":/src:ro -v hcimig-gocache:/root/.cache -v "$work":/out -w /src \
    -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false "${HCIMIG_GO_IMAGE:-golang:alpine}" go build -o /out/hcimig ./cmd/hcimig
  docker run --rm --privileged -v "$root":/src:ro -v "$work":/t:ro -e HCIMIG_BIN=/t/hcimig "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-probe-guest.sh --inside
  exit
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
# The clock that its jobs go by is always said, also where it has none.
bare() { jq -c '(.look // {}) | del(.scheduled) | if . == {} then "none" else . end'; }
is "$(echo "$out" | bare)" '"none"' "a system with no database and no such service has nothing else in its look"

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
is "$(echo "$out" | bare)" '"none"' "an oratab of comments only is not a database"

# 9b. SAP: the user of each system where /usr/sap is a file system of its own
#     (empty here), and not the users of its agents.
R=$T/sap; mkdir -p "$R/etc" "$R/bin" "$R/usr/sap"
printf 'PRETTY_NAME="SUSE Linux Enterprise Server for SAP Applications 15 SP6"\n' > "$R/etc/os-release"; echo "erp-01" > "$R/etc/hostname"; : > "$R/etc/fstab"
printf 'root:x:0:0::/root:/bin/sh\nsapadm:x:900:79::/home/sapadm:/bin/false\nc11adm:x:1001:79::/home/c11adm:/bin/csh\ndaaadm:x:1002:79::/home/daaadm:/bin/csh\n' > "$R/etc/passwd"
printf 'root:x:0:\nsapsys:x:79:\n' > "$R/etc/group"
ext4 "$R" "$T/sap.img"; is "$(probe "$T/sap.img:ext4" | jq -c '.look.sap')" '["C11"]' "SAP: found by the user of its system"
mkdir -p "$R/usr/sap/H01/SYS"; ext4 "$R" "$T/sap.img"; is "$(probe "$T/sap.img:ext4" | jq -c '.look.sap')" '["C11","H01"]' "SAP: found by the folder of its system"
printf 'root:x:0:\n' > "$R/etc/group"; rm -rf "$R/usr/sap"; ext4 "$R" "$T/sap.img"; is "$(probe "$T/sap.img:ext4" | bare)" '"none"' "a user named like one is not an SAP system"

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
# why COMMAND...: the same in a new VM that was started now and does not start (10f)
printf '{"role":"look","look":{"job":"j","code":"c","since":"%s","virtio":true}}' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$T/look.json"
why() { HCIMIG_PROBE_WHY=$T/look.json "$@"; }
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
# Database servers: by the program that a service starts, whatever the service is
# called; and the MyISAM tables of a MySQL that were written lately.
win CLINIC WinNT 'Spooler=2'
cat > "$T/f.reg" <<'EOC'
Windows Registry Editor Version 5.00

[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\MySQL56_HIS]
"Start"=dword:00000002
"ImagePath"=str(2):"\"C:\\Program Files\\MySQL\\MySQL Server 5.6\\bin\\mysqld.exe\" --defaults-file=\"C:\\ProgramData\\MySQL\\My.ini\" MySQL56_HIS"

[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\MySQL56_HIS\Parameters]
"ImagePath"="C:\\other\\mongod.exe"

[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\postgresql-x64-9.2]
"ImagePath"="\"C:/Program Files/PostgreSQL/9.2/bin/pg_ctl.exe\" runservice -N \"postgresql-x64-9.2\" -w"
"Start"=dword:00000002

[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\Pervasive.SQL (relational)]
"Start"=dword:00000003
"ImagePath"=str(2):"C:\\PVSW\\bin\\ntdbsmgr.exe -srde"

[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\OldDB]
"Start"=dword:00000004
"ImagePath"="C:\\Firebird\\bin\\fbserver.exe -s"

[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\Dumper]
"Start"=dword:00000002
"ImagePath"="C:\\Tools\\mysqldump.exe"
EOC
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/f.reg" 2>"$T/err" || fail "database servers seed: $(cat "$T/err")"
D="$R/ProgramData/MySQL/Data 5.6"; mkdir -p "$D/his" "$D/mysql" "$D/old"
printf '[mysqld]\r\nport=3333\r\ndatadir="C:/ProgramData/MySQL/Data 5.6"\r\n' > "$R/ProgramData/MySQL/my.ini"
for f in his/patient his/visit mysql/user old/log; do head -c 1000 /dev/zero > "$D/$f.MYD"; head -c 24 /dev/zero > "$D/$f.MYI"; done
touch -d '3 days ago' "$D/his/visit.MYI" "$D/old/log.MYI" "$D/old/log.MYD"; head -c 5000 /dev/zero > "$D/his/drug.ibd"
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look.engines | sort')" '[{"service":"MySQL56_HIS","program":"mysqld"},{"service":"Pervasive.SQL (relational)","program":"ntdbsmgr"},{"service":"postgresql-x64-9.2","program":"pg_ctl"}]' "database servers: the services that start one and are not disabled"
is "$(echo "$out" | jq -c '[.look.old_tables, .look.old_tables_size]')" '[2,2048]' "MyISAM tables written within the last day, not the server's own and not the old ones"
R=$T/lamp; mkdir -p "$R/etc/mysql/mariadb.conf.d" "$R/bin" "$R/srv/db/shop"; printf 'PRETTY_NAME="Debian GNU/Linux 12 (bookworm)"\n' > "$R/etc/os-release"; : > "$R/etc/fstab"
printf '[mysqld]\ndatadir = /srv/db\n' > "$R/etc/mysql/mariadb.conf.d/50-server.cnf"; echo x > "$R/srv/db/shop/cart.MYI"; echo x > "$R/srv/db/shop/cart.MYD"
is "$(rootprobe "$R" | bare)" '{"old_tables":1,"old_tables_size":4}' "Linux: the same, in the data directory its settings name"
# How a Windows was sold: that one word of its product id, and no more of it. From Vista on
# only whether it is a maker's copy, under a name of its own: an older manager has other
# words for sold_as.
for c in '3790 69712-OEM-0011903-00102 OEM' '2600 55274-335-0011903-22334 335' '2600 55274-640-0011903-23081 640' '3790  none' \
  '6002 89587-OEM-7332157-00204 maker' '9600 00252-80000-00000-AAOEM maker' '19045 00330-50000-00000-AAOEM maker' '17763 00429-70000-00000-AA123 none' '6003  none'; do
  IFS=' ' read -r WIN_BUILD WIN_PID want <<<"$c"; [ -n "$want" ] || { want=$WIN_PID; WIN_PID=""; }
  win SOLD01 WinNT 'Spooler=2'; out=$(rootprobe "$R")
  is "$(echo "$out" | jq -r '.look | .sold_as // (if .oem then "maker" else "none" end)')" "$want" "build $WIN_BUILD, product id ${WIN_PID:-not there}: sold as $want"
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

# Updates (or a role) that wait for a restart, by what the component store keeps on
# the disk for it: since the earliest, and only what is younger than the last time
# Windows was shut down.
waits() { is "$(rootprobe "$R" | jq -r '.restart_wait_since // "none"')" "$1" "waits for a restart: $2"; }
stamp() { # KEY DATE: the time of a key in the SOFTWARE hive of the Windows made last
  perl -MWin::Hivex -e 'my ($f, $k, $t) = @ARGV; my $h = Win::Hivex->open($f); my $n = $h->root; for (split /\\/, $k) { $n = $h->node_get_child($n, $_) or die "no key $_" }
    open my $o, "+<", $f or die; binmode $o; seek $o, $n + 8, 0; print $o pack "Q<", ($t + 11644473600) * 10000000' "$SW" "$1" "$(date -u -d "$2" +%s)" || fail "the time of $1"
}
sdate() { # DATE: when that Windows was last shut down
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Control\\Windows]\r\n"ShutdownTime"=hex:%s\r\n' \
    "$(perl -e 'print join ",", map { sprintf "%02x", $_ } unpack "C8", pack "Q<", ($ARGV[0] + 11644473600) * 10000000' "$(date -u -d "$1" +%s)")" > "$T/f.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/f.reg" 2>"$T/err" || fail "ShutdownTime: $(cat "$T/err")"
}
CBS='Microsoft\Windows\CurrentVersion\Component Based Servicing'
cbs() { # KEY...: keys of the component store in the SOFTWARE hive
  { printf 'Windows Registry Editor Version 5.00\r\n'
    for k in 'Microsoft\Windows' 'Microsoft\Windows\CurrentVersion' "$CBS" "$@"; do printf '\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\%s]\r\n' "$k"; done; } > "$T/f.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/f.reg" 2>"$T/err" || fail "component store: $(cat "$T/err")"
}
win FILE02 ServerNT 'Spooler=2'; waits none "nothing of the kind there"
cbs "$CBS\\PackagesPending"; sdate '2026-12-01 03:00:00'; waits none "an empty list of packages"
cbs "$CBS\\PackagesPending\\Package_for_RollupFix~1" "$CBS\\PackagesPending\\Package_for_RollupFix~2"
stamp "$CBS\\PackagesPending\\Package_for_RollupFix~1" '2026-12-22 07:05:10'; stamp "$CBS\\PackagesPending\\Package_for_RollupFix~2" '2026-12-22 07:20:00'
waits 2026-12-22T07:05:10Z "packages of an update: the first of them"
sdate '2026-12-23 01:00:00'; waits none "it was shut down since: that restart has been"
mkdir -p "$R/Windows/winsxs"; echo '<x/>' > "$R/Windows/winsxs/Pending.xml"; touch -d '2026-12-24 05:00:00 UTC' "$R/Windows/winsxs/Pending.xml"
waits 2026-12-24T05:00:00Z "the list of what is to be done at the restart"
cbs "$CBS\\RebootPending"; stamp "$CBS\\RebootPending" '2026-12-24 04:00:00'; waits 2026-12-24T04:00:00Z "the component store's own mark"
is "$(rootprobe "$R" | jq -r .hostname)" FILE02 "and the rest is still read"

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
is "$(why rootprobe "$R" | jq -c '[.why.found[] | select(.code == "filter") | .args.class + " " + .args.driver] | sort')" '["disks xyzflt","volumes nofile","volumes off"]' "and a new VM that does not start says so of itself"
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

# 10c. Disks on USB that are not the machine's own (the agent says which: here it
#      is made up, as are the tools that list disks). The system on one is not
#      taken for the machine's, though the kernel lists that disk first.
mkdir -p "$T/bin" "$T/dev"; : > "$T/vg.txt"
printf '#!/bin/sh\n[ "$*" != "agent --list" ] || echo "$AGENT_LIST"\n' > "$T/bin/hcimig"
printf '#!/bin/sh\n' | tee "$T/bin/mdadm" "$T/bin/blockdev" > "$T/bin/udevadm"
printf '#!/bin/sh\necho "$*" >> "%s"\n' "$T/vg.txt" > "$T/bin/vgchange"
# The table: DEVICE DISK TYPE FSTYPE PARTUUID, "-" for nothing.
cat > "$T/bin/lsblk" <<'EOC'
#!/bin/sh
how=$1 cols=$2; shift 2
awk -v how="$how" -v cols="$cols" -v of=" $(for d; do printf '%s ' "${d##*/}"; done)" '
  { n = split($1, p, "/"); v["NAME"] = $1; v["TYPE"] = $3; v["FSTYPE"] = $4; v["PARTUUID"] = $5 }
  how == "-dnpo" && $3 != "disk" { next }
  how == "-snlpo" { if (index(of, " " p[n] " ")) print "/dev/" $2, "disk"; next }
  of != " " && !index(of, " " $2 " ") { next }
  { m = split(cols, c, ","); s = ""; for (i = 1; i <= m; i++) if (v[c[i]] != "-") s = s " " v[c[i]]; print substr(s, 2) }' "$LSBLK_TABLE"
EOC
# TAG DEVICE lines.
printf '#!/bin/sh\nawk -v t="$4" \047$1 == t { print $2 }\047 "%s"\n' "$T/tags.txt" > "$T/bin/blkid"
chmod 755 "$T"/bin/*; export LSBLK_TABLE=$T/table.txt
cp "$T/ubuntu.img" "$T/dev/sda1"; cp "$T/sap.img" "$T/dev/nvme0n1p1"
usual() { env -u HCIMIG_PROBE_DEVS -u HCIMIG_PROBE_ROOT PATH="$T/bin:$PATH" AGENT_LIST="$1" bash "$PROBE"; }
disks() { printf '%s\n' "$T/dev/sda sda disk - -" "$T/dev/sda1 sda part $1 -" "$T/dev/nvme0n1 nvme0n1 disk $3 -" "$T/dev/nvme0n1p1 nvme0n1 part $2 -" > "$LSBLK_TABLE"; }
disks ext4 ext4 -
is "$(usual '{"disks":[{"name":"nvme0n1"}],"usb_disks":[{"name":"sda"}]}' | jq -r .hostname)" erp-01 "the machine's own system, not the one on a disk on USB that is listed before it"
is "$(cat "$T/vg.txt")" "-ay --config devices { global_filter = [ \"r|^$T/dev/sda[0-9]*\$|\" ] }
-an" "a volume group on that disk is not put together: it may be a backup of the machine's own"
: > "$T/vg.txt"; is "$(usual '{"disks":[{"name":"sda"},{"name":"nvme0n1"}]}' | jq -r .hostname)" web01 "disks that are all the machine's own: in the kernel's order, as before"
is "$(cat "$T/vg.txt")" "-ay
-an" "and every volume group is looked at"
disks ext4 BitLocker -
is "$(usual '{"usb_disks":[{"name":"sda"}]}')" "{}" "nothing recognised on its own disk: the system on a disk on USB does not stand in for it"
disks isw_raid_member ext4 -; sed -i 's/ part isw/ disk isw/' "$LSBLK_TABLE"
is "$(usual '{"usb_disks":[{"name":"sda"}]}' | jq -c .notes)" null "a disk of a server's RAID set in a USB case is no matter for a note"

# Which shared folders lie on such a disk: Windows, by the drive's letter.
AGENT_LIST='{"disks":[{"name":"nvme0n1"}],"usb_disks":[{"name":"sda"},{"name":"sdc"}]}'
usbprobe() { HCIMIG_PROBE_ROOT="$1" HCIMIG_SYS=$T/usbsys PATH="$T/bin:$PATH" AGENT_LIST="${2-$AGENT_LIST}" bash "$PROBE" | jq -c '.look.usb_shares // "none"'; }
printf '%s\n' "/dev/nvme0n1 nvme0n1 disk - -" "/dev/nvme0n1p1 nvme0n1 part ext4 -" "/dev/nvme0n1p2 nvme0n1 part ext4 -" "/dev/sda sda disk - -" "/dev/sda1 sda part ntfs 12ab00cd-01" \
  "/dev/sdc sdc disk - -" "/dev/sdc1 sdc part - -" "/dev/sdc2 sdc part ntfs 0fc63daf-8483-4772-8e79-3d69d8477de4" > "$LSBLK_TABLE"
for c in "sda1 2048" "sdc2 264192"; do set -- $c; mkdir -p "$T/usbsys/class/block/$1"; echo "$2" > "$T/usbsys/class/block/$1/start"; done
share() { printf '"%s"=hex(7):%s\r\n' "$1" "$(multi CSCFlags=0 MaxUses=4294967295 "Path=$2" Permissions=0 "ShareName=$1" "Type=$3")"; }
shares() { # START
  win PC07 WinNT 'Spooler=2'
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s\\LanmanServer]\r\n"Start"=dword:0000000%s\r\n\r\n[%s\\LanmanServer\\Shares]\r\n' "$SRV" "$1" "$SRV"
    share Scan 'E:\Scan' 0; share Data 'C:\Data' 0; share 'Old jobs 2019' 'f:\old' 0; share 'print$' 'E:\drivers' 0; share Canon 'Canon LBP,LocalsplOnly' 1; share Users 'E:\Users' 0; share 'back$' 'E:\' 0; share งานสแกน 'E:\งาน' 0
    printf '\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\MountedDevices]\r\n"\\\\DosDevices\\\\C:"=hex(3):44,4d,49,4f,3a,49,44,3a,01,02,03,04,05,06,07,08,09,0a,0b,0c,0d,0e,0f,10\r\n'
    printf '"\\\\DosDevices\\\\E:"=hex(3):cd,00,ab,12,00,00,10,00,00,00,00,00\r\n"\\\\DosDevices\\\\F:"=hex(3):44,4d,49,4f,3a,49,44,3a,af,3d,c6,0f,83,84,72,47,8e,79,3d,69,d8,47,7d,e4\r\n'
  } > "$T/f.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/f.reg" 2>"$T/err" || fail "shares: $(cat "$T/err")"
}
shares 2
is "$(usbprobe "$R")" '{"sda":["back$","Scan","งานสแกน"],"sdc":["Old jobs 2019"]}' "Windows: the shared folders on disks on USB, by an MBR and by a GPT disk; no printer, no driver folder, none of drive C:"
is "$(usbprobe "$R" '{"disks":[{"name":"sda"}]}')" '"none"' "Windows: no disk stays aside, nothing is looked for"
shares 4; is "$(usbprobe "$R")" '"none"' "Windows: sharing is switched off"

# Linux: Samba's folders, by /etc/fstab, or by the label a desktop mounts a disk under.
R=$T/smb; mkdir -p "$R/etc/samba" "$R/bin" "$R/usr/sbin" "$R/var/lib/samba/usershares"; echo 'PRETTY_NAME="Example Linux 9"' > "$R/etc/os-release"
printf '%s\n' '# UUID=aaaa /srv ext4' 'UUID=0000 / ext4 defaults 0 1' 'UUID="aaaa" /srv/usb/ ext4 nofail 0 2' 'LABEL=OLD /srv/my\040old ext4 nofail 0 2' '/dev/sda1 /srv/plain ext4 nofail 0 2' > "$R/etc/fstab"
printf '%s\n' "UUID=0000 /dev/nvme0n1p1" "UUID=aaaa /dev/sda1" "LABEL=OLD /dev/nvme0n1p2" "LABEL=OLD /dev/sdc2" "LABEL=BACKUP /dev/sdc2" > "$T/tags.txt"
printf '%s\n' '[global]' '  path = /srv/usb/no' '[homes]' '  path = /srv/usb/home/%U' '# [Gone]' '[ Scan ]' '  comment = [x]' '  Path = "/srv/usb/scan" ' '[Users]' 'directory=/srv/usb/%U' '[Data]' '  path = /srv/usb2' \
  '[Old]' '  path = /srv/my old/x' '[Plain]' '  path = /srv/plain' '[print$]' '  path = /srv/usb/drivers' > "$R/etc/samba/smb.conf"
printf '#VERSION 2\npath=/media/somchai/BACKUP/pics\ncomment=\nsharename=Pictures\n' > "$R/var/lib/samba/usershares/pictures"
is "$(usbprobe "$R")" '"none"' "Samba's settings without its server: nothing is shared"
: > "$R/usr/sbin/smbd"
is "$(usbprobe "$R")" '{"sda":["Scan","Users"],"sdc":["Pictures"]}' "Samba: the folders on disks on USB; none where the machine's own disk has the same file system, or fstab only says which name the disk had"

# 10d. On the new VM a program of the system says whether the VM's CPU is new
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

# 10e. What hangs on the machine, and licences ("hcimig guest-look"). Windows: of the
#      devices in its registry those that were there when it last ran, licence
#      services by what they are called, and what the licence file is bound to.
win PC7 WinNT 'Spooler=2 WINS=2'
ft() { python3 -c 'import struct, sys; print("@=hex:" + ",".join("%02x" % c for c in struct.pack("<Q", int(sys.argv[1]))))' "$1"; } # a time as Windows keeps it
E='HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001'; D='{83da6326-97a6-4088-9453-a1923f573b29}'
{ printf 'Windows Registry Editor Version 5.00\n\n'
  for k in Enum 'Enum\ACPI_HAL' 'Enum\ACPI_HAL\PNP0C08' 'Enum\ACPI_HAL\PNP0C08\0' 'Enum\ACPI_HAL\PNP0C08\0\Properties' "Enum\\ACPI_HAL\\PNP0C08\\0\\Properties\\$D"; do printf '[%s\\%s]\n\n' "$E" "$k"; done
  printf '[%s\\%s]\n%s\n\n[%s\\Enum\\USB]\n\n' "$E" "Enum\\ACPI_HAL\\PNP0C08\\0\\Properties\\$D\\0066" "$(ft 5000)" "$E"
  while read -r id came; do
    printf '[%s\\Enum\\USB\\%s]\n\n[%s\\Enum\\USB\\%s\\1]\n"ClassGUID"="{36fc9e60-c465-11cf-8056-444553540000}"\n"Service"="hardlock"\n"DeviceDesc"="@oem3.inf,%%x%%;Licence key %s"\n\n' "$E" "$id" "$E" "$id" "${id#*PID_}"
    printf '[%s\\Enum\\USB\\%s\\1\\Properties]\n\n[%s\\Enum\\USB\\%s\\1\\Properties\\%s]\n\n[%s\\Enum\\USB\\%s\\1\\Properties\\%s\\0066]\n%s\n\n' "$E" "$id" "$E" "$id" "$D" "$E" "$id" "$D" "$(ft "$came")"
  done <<'EOC'
VID_0529&PID_0001 5009
VID_0529&PID_0602 4000
EOC
  printf '[%s\\Services\\Acme]\n"Start"=dword:00000002\n"DisplayName"="Acme"\n"ImagePath"="\\"C:\\\\Program Files\\\\Acme\\\\lmgrd.exe\\" -c C:\\\\FlexLM\\\\Acme.lic"\n\n' "$E"
  printf '[%s\\Services\\CAD]\n"Start"=dword:00000003\n"DisplayName"="CAD Licensing Service"\n"ImagePath"="C:\\\\CAD\\\\cadlic.exe"\n\n' "$E"
  printf '[%s\\Control\\Terminal Server]\n"fDenyTSConnections"=dword:00000001\n\n' "$E"
  # Two folders that people save files in, one of them hidden, and what is none: a
  # printer's drivers, and a printer.
  printf '[%s\\Services\\LanmanServer]\n"Start"=dword:00000002\n\n[%s\\Services\\LanmanServer\\Shares]\n' "$E" "$E"
  share() { python3 -c 'import sys; print("\"%s\"=hex(7):%s" % (sys.argv[1], ",".join("%02x" % c for c in ("\0".join(sys.argv[2:]) + "\0\0").encode("utf-16-le"))))' "$@"; }
  share data 'Path=D:\Data' 'Type=0'; share 'archive$' 'Path=E:\Archive' 'Type=2147483648'; share 'print$' 'Path=C:\Windows\system32\spool\drivers' 'Type=0'; share HP 'Path=HP,LocalsplOnly' 'Type=1'
} > "$T/dev.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/dev.reg" 2>"$T/err" || fail "devices seed: $(cat "$T/err")"
mkdir -p "$R/flexlm"; printf 'SERVER lic01 001122aabbcc 27000\r\nVENDOR acmelmd\r\n' > "$R/flexlm/acme.LIC"
sum=$(sha256sum "$H" | cut -d' ' -f1)
out=$(HCIMIG_PROBE_DISKS=/dev/null rootprobe "$R")
is "$(echo "$out" | jq -c '.look.attached')" '[{"kind":"licence-key","name":"Licence key 0001 (Aladdin, now Thales)"}]' "Windows, copied disks: the licence key that was there at the last run, not the one of earlier"
is "$(echo "$out" | jq -c '.look.licences')" '{"Acme":"FlexNet","CAD":"CAD Licensing Service"}' "Windows: the services that keep licences, by their program or by what they are called"
is "$(echo "$out" | jq -c '.look.licence_hosts')" '[{"kind":"mac","value":"00:11:22:aa:bb:cc"}]' "Windows: what the licence file is bound to"
is "$(echo "$out" | jq -r '.look.desktop // "-"')" - "Windows, copied disks: a VM is no PC that somebody sits at"
is "$(echo "$out" | jq -r .look.product_type)" WinNT "and the rest of the look is there"
is "$(echo "$out" | jq -c '[.look.shares, .look.services]')" '[2,["WINS","LanmanServer"]]' "Windows: how many folders it shares, and the service that does, beside the others"
out=$(rootprobe "$R")
is "$(echo "$out" | jq -c '.look.attached // "none"')" '"none"' "Windows, its own machine: a key that is not plugged in there now is not told"
is "$(echo "$out" | jq -r .look.desktop)" off "Windows, its own machine: Remote Desktop is switched off"
is "$(sha256sum "$H" | cut -d' ' -f1)" "$sum" "the registry is not written"
is "$(HCIMIG_BIN=/none rootprobe "$R" | jq -c '[.hostname, .look.product_type, .look.licences]')" '["PC7","WinNT",null]' "without the program the rest is told"
#      A program that was set to one of two network cards: its settings name the card, and
#      the new VM has another. One that lists both has chosen none.
python3 - > "$T/cards.reg" <<'EOP'
seen, net = set(), '{4D36E972-E325-11CE-BFC1-08002BE10318}'
prop = r'\{83da6326-97a6-4088-9453-a1923f573b29}'
def key(path, *values):
    parts = path.split('\\')
    for i in range(2, len(parts) + 1):
        up = '\\'.join(parts[:i])
        if up not in seen:
            seen.add(up)
            print('[%s]' % up)
            if i == len(parts):
                print('\n'.join(values))
            print()
def raw(kind, b): return 'hex%s:%s' % (kind, ','.join('%02x' % c for c in b))
print('Windows Registry Editor Version 5.00\n')
sys = r'HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001'
for n, (name, addr) in enumerate([('Office', '192.0.2.10'), ('Machines', '198.51.100.10')], 1):
    guid, dev = '{6F1A2B3C-000%d-4D4E-8F90-A1B2C3D4E5F6}' % n, r'PCI\VEN_15AD&DEV_07B0\FF0%d' % n
    key(sys + r'\Control\Network' + '\\' + net + '\\' + guid + r'\Connection', '"Name"="%s"' % name, '"PnpInstanceID"="%s"' % dev.replace('\\', '\\\\'))
    key(sys + '\\Enum\\' + dev, '"FriendlyName"="vmxnet3 Ethernet Adapter%s"' % ('' if n == 1 else ' #2'))
    key(sys + '\\Enum\\' + dev + r'\Properties' + prop + r'\0066', '@=' + raw('', (5009).to_bytes(8, 'little')))
    key(sys + r'\Services\Tcpip\Parameters\Interfaces' + '\\' + guid, '"IPAddress"=' + raw('(7)', (addr + '\0\0').encode('utf-16-le')))
key(sys + r'\Services\exlock', '"Group"="FSFilter Security Enhancer"', '"Start"=dword:00000001', '"DisplayName"="@oem7.inf,%D%;Example Lock"')
key(sys + r'\Services\exguard', '"Group"="FSFilter Encryption"', '"Start"=dword:00000000')
EOP
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/cards.reg" 2>"$T/err" || fail "network cards seed: $(cat "$T/err")"
{ printf 'Windows Registry Editor Version 5.00\n\n'
  for k in WOW6432Node 'WOW6432Node\Example Automation' 'WOW6432Node\Example Automation\Bus' 'Example Scan' 'Example Scan\Engine'; do printf '[HKEY_LOCAL_MACHINE\\SOFTWARE\\%s]\n\n' "$k"; done
  printf '[HKEY_LOCAL_MACHINE\\SOFTWARE\\%s]\n"Device"="vmxnet3 Ethernet Adapter #2.TCPIP.1"\n\n' 'WOW6432Node\Example Automation\Bus\Online'
  printf '[HKEY_LOCAL_MACHINE\\SOFTWARE\\%s]\n"1"="vmxnet3 Ethernet Adapter"\n"2"="vmxnet3 Ethernet Adapter #2"\n\n' 'Example Scan\Engine\Cards'
  # The kind of its product key, and what Windows writes where it activates others.
  printf '[HKEY_LOCAL_MACHINE\\SOFTWARE\\%s]\n%s\n\n' 'Microsoft\Windows NT\CurrentVersion' "\"DigitalProductId4\"=hex:$(python3 -c 'print((bytes(1016) + "VT:IA".encode("utf-16-le") + bytes(246)).hex(","))')"
  printf '[HKEY_LOCAL_MACHINE\\SOFTWARE\\%s]\n"KeyManagementServiceVersion"="10.0.17763.1"\n\n' 'Microsoft\Windows NT\CurrentVersion\SoftwareProtectionPlatform'
} > "$T/choice.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/choice.reg" 2>"$T/err" || fail "settings seed: $(cat "$T/err")"
sum=$(sha256sum "$SW" | cut -d' ' -f1)
is "$(HCIMIG_PROBE_DISKS=/dev/null rootprobe "$R" | jq -c '[.look.attached[] | select(.kind == "card-choice") | [.name, .on]]')" '[["Example Automation\\Bus","Machines"]]' "Windows: the program whose settings name one of two network cards, and the connection of that card"
is "$(sha256sum "$SW" | cut -d' ' -f1)" "$sum" "its settings are not written"
is "$(HCIMIG_PROBE_DISKS=/dev/null rootprobe "$R" | jq -c '[.look.attached[] | select(.kind | test("encryption|control")) | [.kind, .name, .on]]')" '[["program-control","Example Lock","exlock"]]' "Windows: a driver that lets programs do only what they may; one that can encrypt files is not told of a PC"
is "$(HCIMIG_PROBE_DISKS=/dev/null rootprobe "$R" | jq -c '[.look.key_kind, .look.licences.sppsvc]')" '["VT:IA","KMS"]' "Windows: the kind of its product key, and that it activates others"
#      Linux: units by what they are called, and those of a database once.
R=$T/lic; mkdir -p "$R/etc/systemd/system/multi-user.target.wants" "$R/etc/cups" "$R/opt" "$R/bin"; echo 'PRETTY_NAME="Rocky Linux 9.6 (Blue Onyx)"' > "$R/etc/os-release"; echo lic02 > "$R/etc/hostname"; : > "$R/etc/fstab"
for u in lmgrd acme-license-server mariadb sshd; do ln -s "/etc/systemd/system/$u.service" "$R/etc/systemd/system/multi-user.target.wants/$u.service"; done
printf '[Service]\nExecStart=/opt/lmgrd -c /opt/acme.lic\n' > "$R/etc/systemd/system/lmgrd.service"; printf 'SERVER lic02 ANY\nVENDOR acmelmd\n' > "$R/opt/acme.lic"
printf '<Printer Forms>\nDeviceURI parallel:/dev/lp0\n</Printer>\n' > "$R/etc/cups/printers.conf"
printf 'root:x:0:0::/root:/bin/bash\n' > "$R/etc/passwd"; printf 'root:!!:19000::::::\n' > "$R/etc/shadow"
is "$(rootprobe "$R" | jq -c '.look.no_password')" true "Linux: no account has a password"
is "$(rootprobe "$R" | jq -c '[(.look.units | sort), .look.licence_hosts, .look.attached]')" '[["acme-license-server.service","lmgrd.service","mariadb.service"],[{"kind":"stays"}],[{"kind":"printer","name":"Forms","on":"parallel port"}]]' "Linux: licence services, what the licence is bound to, a printer on a cable"
#      A system that is neither: which cards its settings name. Not what it wrote down as
#      it ran, not beside an encrypted disk, and not of a disk of a Linux.
R=$T/router; mkdir -p "$R/boot/1.4.0/rw/opt/vyatta/etc/config" "$R/boot/1.4.0/rw/var/log"
printf 'interfaces {\n ethernet eth0 {\n  hw-id 00:50:56:00:00:01\n }\n}\n' > "$R/boot/1.4.0/rw/opt/vyatta/etc/config/config.boot"; echo 'eth9 00:50:56:00:00:09' > "$R/boot/1.4.0/rw/var/log/messages"
ext4 "$R" "$T/router.img"
is "$(probe "$T/router.img:ext4" | jq -c .)" '{"look":{"named_macs":[{"mac":"00:50:56:00:00:01","file":"config.boot"}]}}' "a router: the addresses that its settings name"
is "$(probe "$T/none:BitLocker" "$T/router.img:ext4" | jq -c .)" '{}' "beside an encrypted disk nothing is said"
is "$(probe "$T/router.img:ext4" "$T/ubuntu.img:ext4" | jq -c '[.platform, .look.named_macs]')" '["linux",null]' "nor of another disk of a Linux"
is "$(HCIMIG_BIN=/none probe "$T/router.img:ext4" | jq -c .)" '{}' "nor without the program"

# 10f. A new VM that does not start ("hcimig guest-why"; what it reads is tested in
#      cmd/hcimig/guestwhy_test.go): the system's disk is asked while it is mounted.
R=$T/stops; mkdir -p "$R/etc" "$R/usr/lib/systemd" "$R/var/log"; : > "$R/usr/lib/systemd/systemd"
printf 'UUID=11111111-2222-3333-4444-555555555555 /data xfs defaults 0 0\n' > "$R/etc/fstab"; : > "$R/.autorelabel"
ext4 "$R" "$T/stops.img"
is "$(probe "$T/stops.img:ext4" | jq -c 'has("why")')" false "a source is not asked why it does not start"
sum=$(sha256sum "$T/stops.img" | cut -d' ' -f1)
out=$(why probe "$T/stops.img:ext4")
is "$(echo "$out" | jq -c '[.platform, ([.why.found[].code] - ["disks"] | sort)]')" '["linux",["fstab","relabel"]]' "a new VM that does not start: the disk that its fstab wants, and what else keeps it"
is "$(echo "$out" | jq -c '.why.found[] | select(.code == "fstab") | .args')" '{"what":"UUID=11111111-2222-3333-4444-555555555555","where":"/data"}' "with its name and its folder"
is "$(sha256sum "$T/stops.img" | cut -d' ' -f1)" "$sum" "its disk is byte-for-byte unchanged"
is "$(why probe "$T/ubuntu.img:ext4" | jq -c '.why | has("found") | not')" true "nothing says why: that is an answer too"
head -c 4000000 /dev/zero > "$T/broken.img"
is "$(why probe "$T/broken.img:ext4" | jq -c '[.why.found[] | select(.code == "unread") | .args.dev, (.args.why | length > 5)]')" "[\"$T/broken.img\",true]" "a file system that does not open is named, with a reason"
is "$(why probe "$T/none:swap" | jq -c '[.why.found[].code] | contains(["no-system"]) or contains(["luks"]) or contains(["bitlocker"])')" true "no system on the disks: said"
is "$(HCIMIG_BIN=/none why probe "$T/stops.img:ext4" | jq -c 'has("why")')" false "without the program: no answer, and the caller sees that"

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
  # A look that was ended in the middle: a file system stays open as long as something of it reads on.
  left() { # SECONDS: left open for so long
    blockdev --setro "$LOOP"; mkdir -p "$HCIMIG_PROBE_MNT"; mount -o ro,noload "$LOOP" "$HCIMIG_PROBE_MNT"
    sleep "$1" 3< "$HCIMIG_PROBE_MNT/etc" & sleep 0.2
  }
  open_on() { grep -c " $HCIMIG_PROBE_MNT " /proc/mounts; }
  left 2; HCIMIG_PROBE_DISKS="$LOOP" bash "$PROBE" --release
  is "$? $(open_on) $(blockdev --getro "$LOOP")" "0 0 0" "--release waits for what a look that was cut short still reads"
  left 30; hold=$!; HCIMIG_PROBE_DISKS="$LOOP" bash "$PROBE" --release
  is "$? $(open_on) $(blockdev --getro "$LOOP")" "1 1 0" "what does not end is said, and the next copy can write all the same"
  ( sleep 2; kill "$hold" ) & HCIMIG_PROBE_DISKS="$LOOP" bash "$PROBE" --let-go
  is "$? $(open_on)" "0 0" "before the adaptation it is waited for longer"
  printf '#!/bin/sh\necho "$*" >> %s\n' "$T/asked" > "$T/vgchange"; chmod +x "$T/vgchange"
  PATH=$T:$PATH HCIMIG_PROBE_DISKS="$LOOP" bash "$PROBE" --let-go
  is "$? $([ -e "$T/asked" ] && echo asked || echo "not asked")" "0 not asked" "nothing is open: --let-go asks LVM and RAID nothing"
  rm -f "$T/vgchange"
  losetup -d "$LOOP" 2>/dev/null
else
  echo "skip the look at a new VM's disk: this container has no loop device"
fi

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
